package replica

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"

	lhmgrutil "github.com/longhorn/longhorn-manager/util"

	commonio "github.com/longhorn/go-common-libs/io"
	commonlonghorn "github.com/longhorn/go-common-libs/longhorn"
	commontypes "github.com/longhorn/go-common-libs/types"

	"github.com/longhorn/cli/pkg/consts"
	"github.com/longhorn/cli/pkg/types"
	"github.com/longhorn/cli/pkg/utils"

	remote "github.com/longhorn/cli/pkg/remote/replica"
	utilslonghorn "github.com/longhorn/cli/pkg/utils/longhorn"
)

// Getter provide functions for the replica getter.
// The v1 replicas are collected from the replica directories in the Longhorn data directory, and the
// v2 replicas are collected from the lvols of the spdk_tgt running in the v2 instance manager.
type Getter struct {
	remote.GetterCmdOptions

	logger *logrus.Entry

	OutputFilePath string
	CurrentNodeID  string

	replicasDirectory string
	replicaNames      []string
	skipV1            bool
	procDirectory     string

	collection types.ReplicaCollection
}

// Init initializes the Getter.
func (local *Getter) Init() error {
	var err error

	if len(local.OutputFilePath) != 0 {
		local.logger = logrus.WithField("output", local.OutputFilePath)
	} else {
		local.logger = logrus.WithField("output", "stdout")
	}

	local.collection.Replicas = make(map[string][]*types.ReplicaInfo)

	switch local.DataEngine {
	case "", consts.DataEngineV1:
	case consts.DataEngineV2:
		// The Longhorn data directory is only required for v1 replicas.
		return nil
	default:
		return errors.Errorf("invalid data engine %q", local.DataEngine)
	}

	local.LonghornDataDirectory, err = utilslonghorn.GetDataDirectory(local.logger, consts.VolumeMountHostDirectory, local.LonghornDataDirectory)
	if err != nil {
		if local.DataEngine == "" {
			// Nodes with only v2 disks may not have the Longhorn data directory.
			local.addError(errors.Wrap(err, "failed to get Longhorn data directory, skipping v1 replicas"))
			local.skipV1 = true
			return nil
		}
		return errors.Wrap(err, "failed to get Longhorn data directory")
	}

	local.logger = local.logger.WithField("data-dir", local.LonghornDataDirectory)

	local.replicasDirectory = filepath.Join(local.LonghornDataDirectory, "replicas")

	return nil
}

// Run collects the replica information and outputs the result to stdout or a file.
func (local *Getter) Run() error {
	if (local.DataEngine == "" || local.DataEngine == consts.DataEngineV1) && !local.skipV1 {
		if err := local.collectV1Replicas(); err != nil {
			if local.DataEngine == consts.DataEngineV1 {
				return err
			}
			local.addError(errors.Wrap(err, "failed to get v1 replicas"))
		}
	}

	if local.DataEngine == "" || local.DataEngine == consts.DataEngineV2 {
		local.collectV2Replicas()
	}

	return nil
}

func (local *Getter) collectV1Replicas() error {
	var err error

	local.replicaNames, err = local.getReplicaNamesInDirectory()
	if err != nil {
		return err
	}

	for _, replicaName := range local.replicaNames {
		replicaInfo, err := local.getReplicaInfo(replicaName)
		if err != nil {
			return errors.Wrapf(err, "failed to get replica info for %s", replicaName)
		}

		if replicaInfo == nil {
			continue
		}

		local.collection.Replicas[replicaName] = append(local.collection.Replicas[replicaName], replicaInfo)
	}

	return nil
}

// collectV2Replicas collects the v2 replicas, including the orphaned ones, from the spdk_tgt processes
// running on the node. Failures are reported in the errors of the result rather than returned, so that
// the other replicas are still reported.
func (local *Getter) collectV2Replicas() {
	pids, err := findSpdkTargetPIDs(local.getProcDirectory())
	if err != nil {
		local.addError(errors.Wrap(err, "failed to find spdk_tgt processes"))
		return
	}
	if len(pids) == 0 {
		local.logger.Debug("No spdk_tgt process found, skipping v2 replicas")
		return
	}

	for _, pid := range pids {
		if err := local.collectV2ReplicasFromSpdkTarget(pid); err != nil {
			local.addError(errors.Wrapf(err, "failed to get v2 replicas from spdk_tgt (pid %d)", pid))
		}
	}
}

func (local *Getter) getProcDirectory() string {
	if local.procDirectory == "" {
		return commontypes.HostProcDirectory
	}
	return local.procDirectory
}

// addError records the error of this node in the result.
func (local *Getter) addError(err error) {
	local.logger.WithError(err).Warn("Failed to get replicas")

	node := local.CurrentNodeID
	if node == "" {
		node, _ = os.Hostname()
	}
	if local.collection.Errors == nil {
		local.collection.Errors = map[string]string{}
	}
	if existing := local.collection.Errors[node]; existing != "" {
		local.collection.Errors[node] = existing + "; " + err.Error()
	} else {
		local.collection.Errors[node] = err.Error()
	}
}

func (local *Getter) collectV2ReplicasFromSpdkTarget(pid int) error {
	target, err := newSpdkTarget(context.Background(), local.getProcDirectory(), pid, time.Time{})
	if err != nil {
		return err
	}
	defer target.Close()

	lvols, err := target.getReplicaLvols()
	if err != nil {
		return err
	}

	subsystems, err := target.getSubsystems()
	if err != nil {
		return errors.Wrap(err, "failed to get NVMe-oF subsystems")
	}

	for replicaName, lvol := range lvols {
		isInUse := isLvolInUse(lvol, subsystems)
		local.addV2Replica(replicaName, &types.ReplicaInfo{
			DiskName: getDiskNameFromLvol(lvol),
			Size:     lvol.NumBlocks * uint64(lvol.BlockSize),
			IsInUse:  &isInUse,
		})
	}

	// Report the degraded replicas, which have no bdev, with an error instead of omitting them.
	degradedLvols, err := target.getDegradedReplicaLvols()
	if err != nil {
		return errors.Wrap(err, "failed to get degraded replicas")
	}

	for replicaName, lvol := range degradedLvols {
		if _, ok := lvols[replicaName]; ok {
			continue
		}
		local.addV2Replica(replicaName, &types.ReplicaInfo{
			DiskName: lvol.Lvs.Name,
			Error:    fmt.Sprintf("replica %s is degraded and cannot be exported", replicaName),
		})
	}

	return nil
}

// addV2Replica adds the v2 replica to the result if it matches the requested replica and volume names.
func (local *Getter) addV2Replica(replicaName string, replicaInfo *types.ReplicaInfo) {
	if local.ReplicaName != "" && local.ReplicaName != replicaName {
		return
	}

	volumeName, err := commonlonghorn.GetVolumeNameFromReplicaCRName(replicaName)
	if err != nil {
		// Not expected, since only the lvols with a valid replica name are collected.
		local.addError(err)
		return
	}
	if local.VolumeName != "" && local.VolumeName != volumeName {
		return
	}

	local.logger.Infof("Getting v2 replica info for %s", replicaName)

	replicaInfo.Node = local.CurrentNodeID
	replicaInfo.DataEngine = consts.DataEngineV2
	replicaInfo.VolumeName = volumeName
	local.collection.Replicas[replicaName] = append(local.collection.Replicas[replicaName], replicaInfo)
}

// Output converts the collection to JSON and output to stdout or the output file.
func (local *Getter) Output() error {
	local.logger.Tracef("Outputting replica getter results")

	jsonBytes, err := json.Marshal(local.collection)
	if err != nil {
		return errors.Wrap(err, "failed to convert replica collections to JSON")
	}

	return utils.HandleResult(jsonBytes, local.OutputFilePath, local.logger)
}

// getReplicaNamesInDirectory returns a list of replica names in the given directory that match the given volume name.
// If the volume name is empty, it returns all replica names in the given directory.
func (local *Getter) getReplicaNamesInDirectory() ([]string, error) {
	log := local.logger
	replicasDirectory := local.replicasDirectory

	if local.VolumeName != "" {
		log = log.WithField("volume", local.VolumeName)
	}
	if local.ReplicaName != "" {
		log = log.WithField("replica", local.ReplicaName)
	}

	if _, err := os.Stat(replicasDirectory); err != nil {
		// A disk without any replica yet, or a node with only v2 disks, has no replicas directory.
		if os.IsNotExist(err) {
			log.Debugf("Replicas directory %s does not exist, skipping v1 replicas", replicasDirectory)
			return nil, nil
		}
		return nil, errors.Wrapf(err, "failed to check replicas directory %s", replicasDirectory)
	}

	log.Infof("Searching for replicas in %s", replicasDirectory)

	filePaths, err := commonio.FindFiles(replicasDirectory, "", 1)
	if err != nil {
		return nil, err
	}

	var replicaNames []string

	for _, filePath := range filePaths {
		fileInfo, err := os.Stat(filePath)
		if err != nil {
			return nil, err
		}

		if !fileInfo.IsDir() {
			continue
		}

		replicaName := filepath.Base(filePath)

		// Skip the replicas directory itself.
		if filePath == replicasDirectory {
			continue
		}

		if local.ReplicaName != "" && local.ReplicaName != replicaName {
			continue
		}

		volumeName := replicaName[:strings.LastIndex(replicaName, "-")]
		if local.VolumeName != "" && local.VolumeName != volumeName {
			continue
		}

		replicaNames = append(replicaNames, replicaName)
	}

	return replicaNames, nil
}

func (local *Getter) getReplicaInfo(replicaName string) (replicaInfo *types.ReplicaInfo, err error) {
	log := local.logger

	log.Infof("Getting replica info for %s", replicaName)

	replicaInfo = &types.ReplicaInfo{}
	replicaInfo.Node = local.CurrentNodeID
	replicaInfo.DataEngine = consts.DataEngineV1

	replicaDirectory := filepath.Join(local.replicasDirectory, replicaName)
	replicaInfo.Directory = strings.TrimPrefix(replicaDirectory, consts.VolumeMountHostDirectory)

	isEmpty, err := commonio.IsDirectoryEmpty(replicaDirectory)
	if err != nil {
		replicaInfo.Error = errors.Wrapf(err, "failed to check if directory %s is empty", replicaInfo.Directory).Error()
		return replicaInfo, nil
	}

	if isEmpty {
		log.Warnf("Replica directory %s is empty", replicaInfo.Directory)
		return nil, nil
	}

	replicaInfo.VolumeName = replicaName[:strings.LastIndex(replicaName, "-")]
	replicaInfo.Metadata, err = lhmgrutil.GetVolumeMeta(filepath.Join(replicaInfo.Directory, "volume.meta"))
	if err != nil {
		replicaInfo.Error = errors.Wrapf(err, "failed to get volume metadata for %s", replicaName).Error()
		return replicaInfo, nil
	}

	isReplicaInUse, err := local.isReplicaInUse(replicaName)
	if err != nil {
		replicaInfo.Error = errors.Wrapf(err, "failed to check if replica %s is in use", replicaName).Error()
		return replicaInfo, nil
	}
	replicaInfo.IsInUse = &isReplicaInUse

	return replicaInfo, nil
}

func (local *Getter) isReplicaInUse(name string) (bool, error) {
	replicaDirectory := filepath.Join(local.replicasDirectory, name)

	// Check if replica path exists
	if _, err := os.Stat(replicaDirectory); os.IsNotExist(err) {
		return false, errors.Wrapf(err, "replica directory %s does not exist", replicaDirectory)
	}

	logrus.Tracef("Listing open files in %s", replicaDirectory)

	openedFiles, err := commonio.ListOpenFiles(commontypes.HostProcDirectory, replicaDirectory)
	if err != nil {
		return false, errors.Wrapf(err, "failed to list open files in %s", replicaDirectory)
	}

	return len(openedFiles) != 0, nil
}
