//go:build linux

package replica

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	stderrors "errors"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"

	spdktypes "github.com/longhorn/go-spdk-helper/pkg/spdk/types"
	helpertypes "github.com/longhorn/go-spdk-helper/pkg/types"
	spdkutil "github.com/longhorn/go-spdk-helper/pkg/util"

	commonexec "github.com/longhorn/go-common-libs/exec"
	commonns "github.com/longhorn/go-common-libs/ns"
	commontypes "github.com/longhorn/go-common-libs/types"

	"github.com/longhorn/cli/pkg/consts"
	"github.com/longhorn/cli/pkg/types"

	utilslonghorn "github.com/longhorn/cli/pkg/utils/longhorn"
)

const (
	exportDeviceWaitInterval = time.Second
	exportDeviceWaitCount    = 30
	exportCommandTimeout     = consts.ReplicaExportOperationTimeoutSeconds * time.Second

	defaultNvmeSysfsRoot = "/sys"
)

var (
	nvmeControllerPattern = regexp.MustCompile(`^nvme\d+$`)
	nvmeNamespacePattern  = regexp.MustCompile(`^nvme\d+n\d+$`)
)

// exportWarning is returned when the replica cannot be exported on this node for an expected reason,
// for example, the replica is not on this node.
type exportWarning struct {
	message string
}

func (w *exportWarning) Error() string {
	return w.message
}

// Exporter provides functions for the v2 replica exporter. It exposes the head lvol of the replica
// through NVMe/TCP on loopback inside the v2 instance manager, connects to it, and mounts the
// filesystem read-only to the target directory on the host.
type Exporter struct {
	types.GlobalCmdOptions

	ReplicaName         string
	HostTargetDirectory string
	ReadyFilePath       string

	logger   *logrus.Entry
	executor *commonns.Executor

	volumeName string
	mountPath  string
	// nqn is unique for each export, so that an exporter only tears down its own export.
	nqn       string
	nqnPrefix string

	exposed bool
	mounted bool
	// devicePath is the NVMe device mounted to mountPath.
	devicePath string

	// deadline, if set, bounds the commands and the spdk_tgt requests.
	deadline time.Time
}

// Validate validates the command options.
func (local *Exporter) Validate() error {
	if local.ReplicaName == "" {
		return errors.New("replica name (--name) is required")
	}

	if utilslonghorn.GetVolumeNameFromV2ReplicaName(local.ReplicaName) == "" {
		return errors.Errorf("invalid v2 replica name %s", local.ReplicaName)
	}

	if local.HostTargetDirectory == "" {
		return errors.New("host target directory (--target-dir) is required")
	}

	if !filepath.IsAbs(local.HostTargetDirectory) {
		return errors.Errorf("host target directory (--target-dir) %s must be an absolute path", local.HostTargetDirectory)
	}

	return nil
}

// Init initializes the Exporter.
func (local *Exporter) Init() error {
	local.logger = logrus.WithField("replica", local.ReplicaName)

	executor, err := spdkutil.NewExecutor(commontypes.HostProcDirectory)
	if err != nil {
		return errors.Wrap(err, "failed to create host namespace executor")
	}
	local.executor = executor

	local.volumeName = utilslonghorn.GetVolumeNameFromV2ReplicaName(local.ReplicaName)
	// Resolve the symlinks in the host mount namespace, since the mount table reports the resolved path.
	mountPath, err := local.executor.Execute(nil, "realpath", []string{"-m", filepath.Join(local.HostTargetDirectory, local.volumeName)}, exportCommandTimeout)
	if err != nil {
		return errors.Wrapf(err, "failed to resolve the target directory %s", local.HostTargetDirectory)
	}
	local.mountPath = strings.TrimSpace(mountPath)
	local.nqnPrefix = getSpdkReplicaExportNQNPrefix(local.ReplicaName)
	local.nqn = newSpdkReplicaExportNQN(local.ReplicaName)

	return nil
}

// Run exports the replica and keeps it exported until the context is done, then it cleans up the export.
// The export result is printed as the last line of the output, prefixed with consts.LogPrefixWarn or
// consts.LogPrefixError on failure, so that the remote command can collect it from the container log.
func (local *Exporter) Run(ctx context.Context) error {
	err := local.export(ctx)
	if err != nil {
		if cleanupErr := local.Cleanup(); cleanupErr != nil {
			local.logger.WithError(cleanupErr).Error("Failed to clean up the replica export")
		}
		if ctx.Err() != nil {
			return err
		}
	}

	switch {
	case err == nil:
		fmt.Printf("Exported replica %s to %s\n", local.ReplicaName, local.mountPath)
	case errors.As(err, new(*exportWarning)):
		fmt.Println(consts.LogPrefixWarn + err.Error())
	default:
		local.logger.WithError(err).Error("Failed to export replica")
		fmt.Println(consts.LogPrefixError + strings.ReplaceAll(err.Error(), "\n", " "))
	}

	if local.ReadyFilePath == "" {
		if err != nil {
			return err
		}
	} else {
		if err := os.WriteFile(local.ReadyFilePath, nil, 0644); err != nil {
			return stderrors.Join(errors.Wrapf(err, "failed to create ready file %s", local.ReadyFilePath), local.Cleanup())
		}
	}

	<-ctx.Done()

	local.logger.Info("Stopping replica export")
	return local.Cleanup()
}

// export exports the replica. It stops before the next step once ctx is done, so that the cleanup can
// complete within the termination grace period of the exporter pod.
func (local *Exporter) export(ctx context.Context) error {
	target, lvol, err := local.findReplicaLvol(ctx)
	if err != nil {
		return err
	}
	if lvol == nil {
		return &exportWarning{message: fmt.Sprintf("cannot find replica %s on this node.", local.ReplicaName)}
	}
	// Close the JSON-RPC connection once the setup completes rather than holding a slot for the export lifetime.
	defer target.Close()

	if err := local.cleanupLeftover(ctx, target); err != nil {
		return err
	}

	// Get the lvol again since a leftover export subsystem may have claimed it.
	lvols, err := target.getReplicaLvols()
	if err != nil {
		return err
	}
	lvol, ok := lvols[local.ReplicaName]
	if !ok {
		return errors.Errorf("replica %s disappeared", local.ReplicaName)
	}

	subsystems, err := target.getSubsystems()
	if err != nil {
		return errors.Wrap(err, "failed to get NVMe-oF subsystems")
	}
	if isLvolInUse(lvol, subsystems) {
		return &exportWarning{message: fmt.Sprintf("replica %s is in use.", local.ReplicaName)}
	}

	local.logger.Infof("Exposing replica lvol %s through NVMe-oF subsystem %s at %s:%s", lvol.Aliases[0], local.nqn, helpertypes.LocalIP, consts.SpdkReplicaExportPort)
	local.exposed = true
	if err := target.startExposeLvol(local.nqn, lvol, helpertypes.LocalIP, consts.SpdkReplicaExportPort); err != nil {
		return err
	}

	devicePath, err := local.connect(ctx, target.pid)
	if err != nil {
		return err
	}
	if err := checkCanceled(ctx); err != nil {
		return err
	}

	// Set the device read-only so that mounting the filesystem, for example, replaying the ext4 journal,
	// never modifies the replica.
	if err := setBlockDeviceReadOnly(filepath.Join(consts.VolumeMountHostDirectory, devicePath)); err != nil {
		return err
	}

	local.logger.Infof("Mounting %s to %s", devicePath, local.mountPath)
	if _, err := local.executor.Execute(nil, "mkdir", []string{"-p", local.mountPath}, exportCommandTimeout); err != nil {
		return errors.Wrapf(err, "failed to create directory %s", local.mountPath)
	}
	if err := checkCanceled(ctx); err != nil {
		return err
	}
	if err := local.mount(ctx, devicePath); err != nil {
		if ctx.Err() == nil {
			if _, rmErr := local.executor.Execute(nil, "rmdir", []string{local.mountPath}, exportCommandTimeout); rmErr != nil {
				local.logger.WithError(rmErr).Warnf("Failed to remove directory %s", local.mountPath)
			}
		}
		return err
	}
	local.mounted = true
	local.devicePath = devicePath

	return nil
}

// mount mounts the read-only device. A filesystem that was not cleanly unmounted cannot be recovered on
// a read-only device, so it is mounted without the journal or log recovery (norecovery for ext4 and XFS).
func (local *Exporter) mount(ctx context.Context, devicePath string) error {
	options := "ro"
	// An XFS replica shares the filesystem UUID with the other copies of the volume, which may be mounted.
	if fsType, _ := local.executor.Execute(nil, "blkid", []string{"-o", "value", "-s", "TYPE", devicePath}, exportCommandTimeout); strings.TrimSpace(fsType) == "xfs" {
		options += ",nouuid"
	}
	if err := checkCanceled(ctx); err != nil {
		return err
	}

	_, err := local.executor.Execute(nil, "mount", []string{"-o", options, devicePath, local.mountPath}, exportCommandTimeout)
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return errors.Wrapf(stderrors.Join(err, ctxErr), "failed to mount %s to %s", devicePath, local.mountPath)
	}

	if _, norecoveryErr := local.executor.Execute(nil, "mount", []string{"-o", options + ",norecovery", devicePath, local.mountPath}, exportCommandTimeout); norecoveryErr != nil {
		return errors.Wrapf(stderrors.Join(err, norecoveryErr), "failed to mount %s to %s", devicePath, local.mountPath)
	}
	local.logger.WithError(err).Warnf("Mounted %s without recovering the filesystem journal since it was not cleanly unmounted. The most recently written data may be missing or inconsistent", devicePath)
	return nil
}

// checkCanceled returns an error if ctx is done, so that no further setup step is started after the exporter
// is terminated.
func checkCanceled(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "canceled exporting replica")
	}
	return nil
}

func setBlockDeviceReadOnly(devicePath string) error {
	device, err := os.Open(devicePath)
	if err != nil {
		return errors.Wrapf(err, "failed to open %s", devicePath)
	}
	defer func() {
		_ = device.Close()
	}()

	if err := unix.IoctlSetPointerInt(int(device.Fd()), unix.BLKROSET, 1); err != nil {
		return errors.Wrapf(err, "failed to set %s read-only", devicePath)
	}
	return nil
}

// cleanupLeftover cleans up the leftovers of the previous exports of the replica that were not stopped gracefully.
// Only the mount points of the devices of those export NVMe-oF targets are unmounted.
func (local *Exporter) cleanupLeftover(ctx context.Context, target *spdkTarget) error {
	nqns, err := listNvmeSubsystemNQNs(defaultNvmeSysfsRoot, local.nqnPrefix)
	if err != nil {
		return err
	}
	subsystems, err := target.getSubsystems()
	if err != nil {
		return errors.Wrap(err, "failed to get NVMe-oF subsystems")
	}
	for _, subsystem := range subsystems {
		if strings.HasPrefix(subsystem.Nqn, local.nqnPrefix) && !slices.Contains(nqns, subsystem.Nqn) {
			nqns = append(nqns, subsystem.Nqn)
		}
	}

	for _, nqn := range nqns {
		if err := checkCanceled(ctx); err != nil {
			return err
		}
		local.logger.Infof("Cleaning up the leftover export NVMe-oF target %s", nqn)
		subsysInfo, err := getNvmeSubsystemInfo(defaultNvmeSysfsRoot, nqn)
		if err != nil {
			return err
		}
		mounts, err := local.getMounts()
		if err != nil {
			return err
		}
		for _, mount := range mounts {
			if !slices.Contains(subsysInfo.devices, mount.source) {
				continue
			}
			if err := checkCanceled(ctx); err != nil {
				return err
			}
			if err := checkNotCovered(mounts, mount); err != nil {
				return err
			}
			local.logger.Infof("Unmounting the leftover mount point %s of %s", mount.target, mount.source)
			if err := local.unmount(mount.target); err != nil {
				return errors.Wrap(err, "failed to unmount the leftover mount point")
			}
		}

		if err := checkCanceled(ctx); err != nil {
			return err
		}
		if err := local.disconnect(nqn); err != nil {
			return errors.Wrapf(err, "failed to disconnect the leftover NVMe-oF target %s", nqn)
		}
		if err := target.stopExposeLvol(nqn); err != nil {
			return err
		}
	}

	mounts, err := local.getMounts()
	if err != nil {
		return err
	}
	if mount := findMount(mounts, local.mountPath); mount != nil {
		return errors.Errorf("%s is already a mount point of %s", local.mountPath, mount.source)
	}
	return nil
}

// findReplicaLvol finds the replica head lvol in the spdk_tgt processes running on the node.
// It returns nil if the replica is not found.
func (local *Exporter) findReplicaLvol(ctx context.Context) (*spdkTarget, *spdktypes.BdevInfo, error) {
	pids, err := findSpdkTargetPIDs(commontypes.HostProcDirectory)
	if err != nil {
		return nil, nil, err
	}

	var errs []error
	for _, pid := range pids {
		target, err := newSpdkTarget(ctx, commontypes.HostProcDirectory, pid, local.deadline)
		if err != nil {
			errs = append(errs, err)
			continue
		}

		lvols, err := target.getReplicaLvols()
		if err != nil {
			target.Close()
			errs = append(errs, err)
			continue
		}

		if lvol, ok := lvols[local.ReplicaName]; ok {
			return target, lvol, nil
		}
		target.Close()
	}

	return nil, nil, stderrors.Join(errs...)
}

// executeNvmeWithPID runs nvme-cli in the mount and network namespaces of the spdk_tgt process, which is the
// v2 instance manager container, like the v2 engine frontend does. Hence, nvme-cli is not required on the host.
func executeNvmeWithPID(pid int, timeout time.Duration, args ...string) (string, error) {
	nsDirectory := filepath.Join(commontypes.HostProcDirectory, strconv.Itoa(pid), "ns")
	nsenterArgs := append([]string{
		"--mount=" + filepath.Join(nsDirectory, "mnt"),
		"--net=" + filepath.Join(nsDirectory, "net"),
		"nvme",
	}, args...)
	return commonexec.NewExecutor().Execute(nil, "nsenter", nsenterArgs, timeout)
}

func (local *Exporter) disconnectWithPID(pid int, nqn string) error {
	_, err := executeNvmeWithPID(pid, local.timeout(helpertypes.NvmeDisconnectTimeout), "disconnect", "-n", nqn)
	if helpertypes.ErrorIsTimeoutExecuting(err) {
		local.logger.WithError(err).Warnf("Timed out waiting for NVMe-oF target %s to disconnect, leaving it to the kernel", nqn)
		return nil
	}
	return err
}

// disconnect disconnects the NVMe-oF target exposing the replica. It falls back to sysfs controller deletion
// if nvme-cli cannot disconnect the controller (for example, when spdk_tgt is no longer running).
func (local *Exporter) disconnect(nqn string) error {
	subsysInfo, err := getNvmeSubsystemInfo(defaultNvmeSysfsRoot, nqn)
	if err != nil {
		return err
	}
	if len(subsysInfo.controllers) == 0 {
		return nil
	}

	pids, _ := findSpdkTargetPIDs(commontypes.HostProcDirectory)
	for _, pid := range pids {
		if err := local.disconnectWithPID(pid, nqn); err == nil {
			break
		}
	}

	subsysInfo, err = getNvmeSubsystemInfo(defaultNvmeSysfsRoot, nqn)
	if err != nil {
		return err
	}

	var errs []error
	for _, ctrl := range subsysInfo.controllers {
		if strings.HasPrefix(ctrl.state, "deleting") {
			continue
		}
		if err := local.deleteController(ctrl.name); err != nil {
			errs = append(errs, err)
		}
	}
	return stderrors.Join(errs...)
}

// deleteController deletes the NVMe controller through sysfs. The deletion is synchronous and may block on a
// stuck controller, so it is not waited for beyond the timeout and is left to the kernel.
func (local *Exporter) deleteController(name string) error {
	deletePath := filepath.Join(defaultNvmeSysfsRoot, "class", "nvme", name, "delete_controller")
	done := make(chan error, 1)
	go func() {
		done <- os.WriteFile(deletePath, []byte("1"), 0200)
	}()

	select {
	case err := <-done:
		if err != nil && !isSysfsGone(err) && !errors.Is(err, syscall.EBUSY) {
			return errors.Wrapf(err, "failed to delete NVMe controller %s", name)
		}
	case <-time.After(local.timeout(helpertypes.NvmeDisconnectTimeout)):
		local.logger.Warnf("Timed out waiting for NVMe controller %s to be deleted, leaving it to the kernel", name)
	}
	return nil
}

func (local *Exporter) stopExpose() error {
	pids, err := findSpdkTargetPIDs(commontypes.HostProcDirectory)
	if err != nil {
		return err
	}

	var errs []error
	for _, pid := range pids {
		target, err := newSpdkTarget(context.Background(), commontypes.HostProcDirectory, pid, local.deadline)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		err = target.stopExposeLvol(local.nqn)
		target.Close()
		if err != nil {
			errs = append(errs, err)
		}
	}
	return stderrors.Join(errs...)
}

// connect connects to the NVMe-oF target exposing the replica and returns the device path on the host.
// Only widely supported nvme-cli options are used to remain compatible across nvme-cli versions.
func (local *Exporter) connect(ctx context.Context, pid int) (string, error) {
	if err := checkCanceled(ctx); err != nil {
		return "", err
	}
	local.logger.Infof("Connecting to NVMe-oF target %s at %s:%s", local.nqn, helpertypes.LocalIP, consts.SpdkReplicaExportPort)
	_, err := executeNvmeWithPID(pid, exportCommandTimeout,
		"connect", "-t", "tcp",
		"-a", helpertypes.LocalIP,
		"-s", consts.SpdkReplicaExportPort,
		"-n", local.nqn,
		"-c", strconv.Itoa(helpertypes.DefaultReconnectDelaySec),
		"-l", strconv.Itoa(helpertypes.DefaultCtrlrLossTimeoutSec),
	)
	if err != nil {
		return "", errors.Wrapf(err, "failed to connect to NVMe-oF target %s", local.nqn)
	}

	for range exportDeviceWaitCount {
		var subsysInfo nvmeSubsystemInfo
		subsysInfo, err = getNvmeSubsystemInfo(defaultNvmeSysfsRoot, local.nqn)
		if err == nil && subsysInfo.hasLiveController() && len(subsysInfo.devices) > 0 {
			devicePath := subsysInfo.devices[0]
			if _, statErr := os.Stat(filepath.Join(consts.VolumeMountHostDirectory, devicePath)); statErr == nil {
				return devicePath, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", errors.Wrapf(ctx.Err(), "canceled waiting for the NVMe device of target %s", local.nqn)
		case <-time.After(exportDeviceWaitInterval):
		}
	}

	if err != nil {
		return "", errors.Wrapf(err, "timed out waiting for the NVMe device of target %s", local.nqn)
	}
	return "", errors.Errorf("timed out waiting for the NVMe device of target %s", local.nqn)
}

// Cleanup unmounts the filesystem, disconnects the NVMe-oF target, and stops exposing the replica.
// It does nothing if the replica was not exported on this node.
func (local *Exporter) Cleanup() error {
	if !local.mounted && !local.exposed {
		return nil
	}

	// Bound the whole cleanup, so that it completes within the termination grace period of the exporter pod.
	local.deadline = time.Now().Add(consts.ReplicaExportCleanupTimeoutSeconds * time.Second)
	defer func() {
		local.deadline = time.Time{}
	}()

	if local.mounted {
		// The device must not be disconnected while it is still mounted.
		isOwnMount, err := local.isOwnMount()
		if err != nil {
			return err
		}
		if isOwnMount {
			local.logger.Infof("Unmounting %s", local.mountPath)
			if err := local.unmount(local.mountPath); err != nil {
				return err
			}
		} else {
			// Another exporter of the replica cleaned up this export as a leftover and may have mounted its own.
			local.logger.Infof("Skipped unmounting %s since it is no longer mounted from this export", local.mountPath)
		}
		local.mounted = false
	}

	var errs []error
	if local.exposed {
		local.logger.Infof("Disconnecting NVMe-oF target %s", local.nqn)
		if err := local.disconnect(local.nqn); err != nil {
			errs = append(errs, errors.Wrapf(err, "failed to disconnect NVMe-oF target %s", local.nqn))
		}

		local.logger.Infof("Stopping exposing replica through NVMe-oF subsystem %s", local.nqn)
		if err := local.stopExpose(); err != nil {
			errs = append(errs, err)
		}

		// Keep the state on failure so that the cleanup can be retried.
		if len(errs) == 0 {
			local.exposed = false
		}
	}

	return stderrors.Join(errs...)
}

// isOwnMount checks if the mount point is mounted from the device of this export.
func (local *Exporter) isOwnMount() (bool, error) {
	mounts, err := local.getMounts()
	if err != nil {
		return false, err
	}
	subsysInfo, err := getNvmeSubsystemInfo(defaultNvmeSysfsRoot, local.nqn)
	if err != nil {
		return false, err
	}

	for _, mount := range mounts {
		if mount.target != local.mountPath || !local.isOwnDevice(subsysInfo, mount.source) {
			continue
		}
		if err := checkNotCovered(mounts, mount); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func (local *Exporter) isOwnDevice(subsysInfo nvmeSubsystemInfo, devicePath string) bool {
	if slices.Contains(subsysInfo.devices, devicePath) {
		return true
	}
	// The device is removed after the controller is lost, for example, when the instance manager exits, while
	// the filesystem remains mounted. The device name cannot be reused until the filesystem is unmounted.
	if devicePath == local.devicePath {
		if _, err := os.Stat(filepath.Join(defaultNvmeSysfsRoot, "class", "block", filepath.Base(devicePath))); os.IsNotExist(err) {
			return true
		}
	}
	return false
}

// checkNotCovered returns an error if the mount is covered by another mount on the same mount point, including
// a bind mount of the same filesystem, since unmounting the mount point would remove the covering mount instead.
// The export is kept as it is.
func checkNotCovered(mounts []mountEntry, mount mountEntry) error {
	matchingMounts := 0
	for _, entry := range mounts {
		if entry.target == mount.target && entry.source == mount.source {
			matchingMounts++
		}
	}
	if matchingMounts > 1 {
		return errors.Errorf("%s has multiple mounts of %s, unmount the covering mounts first", mount.target, mount.source)
	}
	if top := findMount(mounts, mount.target); top != nil && top.source != mount.source {
		return errors.Errorf("%s of %s is covered by another mount of %s, unmount it first", mount.target, mount.source, top.source)
	}
	return nil
}

// timeout returns the timeout of a command or a request, which does not exceed the deadline if it is set.
func (local *Exporter) timeout(timeout time.Duration) time.Duration {
	if local.deadline.IsZero() {
		return timeout
	}
	// Still give the command a chance to complete after the deadline is exceeded.
	return max(min(timeout, time.Until(local.deadline)), time.Second)
}

type mountEntry struct {
	source string
	target string
}

// getMounts returns the mounts of the host. Unlike findmnt, a failure to read the mount table is
// distinguishable from no matching mount.
func (local *Exporter) getMounts() ([]mountEntry, error) {
	output, err := local.executor.Execute(nil, "cat", []string{"/proc/self/mountinfo"}, local.timeout(exportCommandTimeout))
	if err != nil {
		return nil, errors.Wrap(err, "failed to read the mount table of the host")
	}
	return parseMountInfo(output), nil
}

// findMount returns the topmost mount on the mount point, or nil if nothing is mounted on it.
func findMount(mounts []mountEntry, mountPoint string) *mountEntry {
	var found *mountEntry
	for i := range mounts {
		if mounts[i].target == mountPoint {
			found = &mounts[i]
		}
	}
	return found
}

// parseMountInfo parses the content of /proc/<pid>/mountinfo. See proc_pid_mountinfo(5).
func parseMountInfo(content string) []mountEntry {
	var mounts []mountEntry
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		separator := slices.Index(fields, "-")
		if separator < 6 || len(fields) < separator+3 {
			continue
		}
		mounts = append(mounts, mountEntry{
			source: unescapeMountInfoField(fields[separator+2]),
			target: unescapeMountInfoField(fields[4]),
		})
	}
	return mounts
}

// unescapeMountInfoField unescapes the octal escapes, such as \040 for a space, in a mountinfo field.
func unescapeMountInfoField(field string) string {
	var b strings.Builder
	for i := 0; i < len(field); i++ {
		if field[i] == '\\' && i+3 < len(field) {
			if v, err := strconv.ParseUint(field[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(field[i])
	}
	return b.String()
}

// unmount unmounts the export mount point and removes the directory. If the mount point is busy, for example,
// a shell is still in the directory, it is lazily unmounted so that the replica is always released on stop.
// The filesystem is mounted read-only, so the remaining users only get I/O errors after the disconnection.
func (local *Exporter) unmount(mountPath string) error {
	if _, err := local.executor.Execute(nil, "umount", []string{mountPath}, local.timeout(exportCommandTimeout)); err != nil {
		local.logger.WithError(err).Warnf("Failed to unmount %s, lazily unmounting it", mountPath)
		if _, err := local.executor.Execute(nil, "umount", []string{"-l", mountPath}, local.timeout(exportCommandTimeout)); err != nil {
			return errors.Wrapf(err, "failed to lazily unmount %s", mountPath)
		}
	}

	if _, err := local.executor.Execute(nil, "rmdir", []string{mountPath}, local.timeout(exportCommandTimeout)); err != nil {
		local.logger.WithError(err).Warnf("Failed to remove directory %s", mountPath)
	}
	return nil
}

type nvmeSubsystemInfo struct {
	controllers []nvmeControllerInfo
	devices     []string
}

type nvmeControllerInfo struct {
	name  string
	state string
}

func (s nvmeSubsystemInfo) hasLiveController() bool {
	for _, ctrl := range s.controllers {
		if ctrl.state == "live" {
			return true
		}
	}
	return false
}

// listNvmeSubsystemNQNs returns the NQNs of the NVMe subsystems in sysfs with the given prefix.
func listNvmeSubsystemNQNs(sysRoot, prefix string) ([]string, error) {
	classDir := filepath.Join(sysRoot, "class", "nvme-subsystem")
	entries, err := os.ReadDir(classDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, errors.Wrapf(err, "failed to read %s", classDir)
	}

	var nqns []string
	for _, entry := range entries {
		subsysNQN, err := os.ReadFile(filepath.Join(classDir, entry.Name(), "subsysnqn"))
		if err != nil {
			if isSysfsGone(err) {
				continue
			}
			return nil, err
		}
		if nqn := strings.TrimSpace(string(subsysNQN)); strings.HasPrefix(nqn, prefix) && !slices.Contains(nqns, nqn) {
			nqns = append(nqns, nqn)
		}
	}
	return nqns, nil
}

// getNvmeSubsystemInfo reads the controllers and namespace block devices (/dev/nvmeXnY) of the NVMe
// subsystem matching nqn directly from sysfs, regardless of whether the controllers are live,
// reconnecting, or dead.
func getNvmeSubsystemInfo(sysRoot, nqn string) (nvmeSubsystemInfo, error) {
	classDir := filepath.Join(sysRoot, "class", "nvme-subsystem")
	entries, err := os.ReadDir(classDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nvmeSubsystemInfo{}, nil
		}
		return nvmeSubsystemInfo{}, errors.Wrapf(err, "failed to read %s", classDir)
	}

	var info nvmeSubsystemInfo
	addDevice := func(name string) {
		dev := filepath.Join("/dev", name)
		if !slices.Contains(info.devices, dev) {
			info.devices = append(info.devices, dev)
		}
	}

	for _, entry := range entries {
		subsysDir := filepath.Join(classDir, entry.Name())
		subsysNQN, err := os.ReadFile(filepath.Join(subsysDir, "subsysnqn"))
		if err != nil {
			if isSysfsGone(err) {
				continue
			}
			return nvmeSubsystemInfo{}, err
		}
		if strings.TrimSpace(string(subsysNQN)) != nqn {
			continue
		}

		subEntries, err := os.ReadDir(subsysDir)
		if err != nil {
			if isSysfsGone(err) {
				continue
			}
			return nvmeSubsystemInfo{}, err
		}
		for _, subEntry := range subEntries {
			name := subEntry.Name()
			switch {
			case nvmeNamespacePattern.MatchString(name):
				addDevice(name)
			case nvmeControllerPattern.MatchString(name):
				ctrlDir := filepath.Join(subsysDir, name)
				stateBytes, err := os.ReadFile(filepath.Join(ctrlDir, "state"))
				if err != nil {
					if isSysfsGone(err) {
						continue
					}
					return nvmeSubsystemInfo{}, err
				}
				info.controllers = append(info.controllers, nvmeControllerInfo{
					name:  name,
					state: strings.TrimSpace(string(stateBytes)),
				})

				ctrlEntries, err := os.ReadDir(ctrlDir)
				if err != nil {
					if isSysfsGone(err) {
						continue
					}
					return nvmeSubsystemInfo{}, err
				}
				for _, ctrlEntry := range ctrlEntries {
					if nvmeNamespacePattern.MatchString(ctrlEntry.Name()) {
						addDevice(ctrlEntry.Name())
					}
				}
			}
		}
	}

	return info, nil
}

func isSysfsGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENODEV)
}
