package replica

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	spdktypes "github.com/longhorn/go-spdk-helper/pkg/spdk/types"

	"github.com/longhorn/cli/pkg/consts"
	"github.com/longhorn/cli/pkg/types"
)

func TestGetReplicaNamesInDirectory(t *testing.T) {
	for _, dataEngine := range []string{"", consts.DataEngineV1} {
		t.Run("missing replicas directory with data engine "+dataEngine, func(t *testing.T) {
			getter := &Getter{logger: logrus.NewEntry(logrus.New()), replicasDirectory: filepath.Join(t.TempDir(), "replicas")}
			getter.DataEngine = dataEngine

			names, err := getter.getReplicaNamesInDirectory()
			require.NoError(t, err)
			assert.Empty(t, names)
		})
	}

	t.Run("filter replicas", func(t *testing.T) {
		replicasDirectory := filepath.Join(t.TempDir(), "replicas")
		for _, name := range []string{"pvc-1-0e2603a7", "pvc-2-1e2603a7"} {
			require.NoError(t, os.MkdirAll(filepath.Join(replicasDirectory, name), 0755))
		}
		require.NoError(t, os.WriteFile(filepath.Join(replicasDirectory, "file"), nil, 0644))

		getter := &Getter{logger: logrus.NewEntry(logrus.New()), replicasDirectory: replicasDirectory}
		names, err := getter.getReplicaNamesInDirectory()
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"pvc-1-0e2603a7", "pvc-2-1e2603a7"}, names)

		getter.VolumeName = "pvc-2"
		names, err = getter.getReplicaNamesInDirectory()
		require.NoError(t, err)
		assert.Equal(t, []string{"pvc-2-1e2603a7"}, names)
	})
}

func TestCollectV2ReplicasErrors(t *testing.T) {
	procDirectory := t.TempDir()
	newFakeSpdkTarget(t, procDirectory, 100, "", map[string]interface{}{
		"bdev_get_bdevs":      []spdktypes.BdevInfo{newLvolBdev("disk-1/test-1-r-b877a664", "uuid-1", false, false)},
		"nvmf_get_subsystems": []spdktypes.NvmfSubsystem{},
		"bdev_lvol_get_lvols": []spdktypes.LvolInfo{},
	})
	// An spdk_tgt whose RPC socket cannot be connected.
	require.NoError(t, os.MkdirAll(filepath.Join(procDirectory, "200"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(procDirectory, "200", "cmdline"), []byte("spdk_tgt\x00"), 0644))

	getter := &Getter{logger: logrus.NewEntry(logrus.New()), CurrentNodeID: "node-1", procDirectory: procDirectory}
	getter.collection.Replicas = map[string][]*types.ReplicaInfo{}
	getter.collectV2Replicas()

	require.Len(t, getter.collection.Replicas["test-1-r-b877a664"], 1)
	assert.Equal(t, "node-1", getter.collection.Replicas["test-1-r-b877a664"][0].Node)
	require.Contains(t, getter.collection.Errors, "node-1")
	assert.Contains(t, getter.collection.Errors["node-1"], "spdk_tgt (pid 200)")
	assert.NotContains(t, getter.collection.Errors["node-1"], "pid 100")

	output, err := json.Marshal(getter.collection)
	require.NoError(t, err)
	assert.Contains(t, string(output), `"errors":{"node-1":`)

	// A v1 failure is reported in the errors and the v2 replicas are still collected for all engines,
	// but it fails the explicit v1 request.
	replicasDirectory := filepath.Join(t.TempDir(), "replicas")
	require.NoError(t, os.MkdirAll(replicasDirectory, 0755))
	require.NoError(t, os.Symlink(filepath.Join(replicasDirectory, "missing"), filepath.Join(replicasDirectory, "pvc-1-0e2603a7")))
	for _, dataEngine := range []string{"", consts.DataEngineV1} {
		getter = &Getter{logger: logrus.NewEntry(logrus.New()), CurrentNodeID: "node-1", procDirectory: procDirectory, replicasDirectory: replicasDirectory}
		getter.DataEngine = dataEngine
		getter.collection.Replicas = map[string][]*types.ReplicaInfo{}
		err = getter.Run()
		if dataEngine == consts.DataEngineV1 {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		require.Len(t, getter.collection.Replicas["test-1-r-b877a664"], 1)
		assert.Contains(t, getter.collection.Errors["node-1"], "failed to get v1 replicas")
	}

	// No error is reported without any spdk_tgt.
	getter = &Getter{logger: logrus.NewEntry(logrus.New()), procDirectory: t.TempDir()}
	getter.collectV2Replicas()
	assert.Empty(t, getter.collection.Errors)
}

func TestCollectV2DegradedReplicas(t *testing.T) {
	const (
		healthyReplica  = "test-1-r-b877a664"
		degradedReplica = "test-2-r-0e2603a7"
	)

	newLvol := func(name string, degraded, snapshot bool) spdktypes.LvolInfo {
		lvol := spdktypes.LvolInfo{Name: name, IsDegraded: degraded, IsSnapshot: snapshot}
		lvol.Lvs.Name = "disk-1"
		return lvol
	}
	lvols := []spdktypes.LvolInfo{
		newLvol(healthyReplica, false, false),
		newLvol(degradedReplica, true, false),
		newLvol(degradedReplica+"-snap-snap1", true, true),
		newLvol("not-a-replica", true, false),
	}

	for testName, testCase := range map[string]struct {
		replicaName      string
		volumeName       string
		lvols            interface{}
		expectedReplicas []string
		expectedErr      string
	}{
		"all":                       {lvols: lvols, expectedReplicas: []string{healthyReplica, degradedReplica}},
		"degraded by replica name":  {replicaName: degradedReplica, lvols: lvols, expectedReplicas: []string{degradedReplica}},
		"degraded by volume name":   {volumeName: "test-2", lvols: lvols, expectedReplicas: []string{degradedReplica}},
		"degraded is filtered out":  {volumeName: "test-1", lvols: lvols, expectedReplicas: []string{healthyReplica}},
		"healthy is not duplicated": {lvols: []spdktypes.LvolInfo{newLvol(healthyReplica, true, false)}, expectedReplicas: []string{healthyReplica}},
		"healthy kept on RPC failure": {
			lvols:            fakeSpdkError{Code: -32603, Message: "Internal error"},
			expectedReplicas: []string{healthyReplica},
			expectedErr:      "failed to get degraded replicas",
		},
	} {
		t.Run(testName, func(t *testing.T) {
			procDirectory := t.TempDir()
			newFakeSpdkTarget(t, procDirectory, 100, "", map[string]interface{}{
				"bdev_get_bdevs":      []spdktypes.BdevInfo{newLvolBdev("disk-1/"+healthyReplica, "uuid-1", false, false)},
				"nvmf_get_subsystems": []spdktypes.NvmfSubsystem{},
				"bdev_lvol_get_lvols": testCase.lvols,
			})

			getter := &Getter{logger: logrus.NewEntry(logrus.New()), CurrentNodeID: "node-1", procDirectory: procDirectory}
			getter.ReplicaName = testCase.replicaName
			getter.VolumeName = testCase.volumeName
			getter.collection.Replicas = map[string][]*types.ReplicaInfo{}
			getter.collectV2Replicas()

			if testCase.expectedErr == "" {
				assert.Empty(t, getter.collection.Errors)
			} else {
				assert.Contains(t, getter.collection.Errors["node-1"], testCase.expectedErr)
			}

			require.Len(t, getter.collection.Replicas, len(testCase.expectedReplicas))
			for _, name := range testCase.expectedReplicas {
				require.Len(t, getter.collection.Replicas[name], 1)
				info := getter.collection.Replicas[name][0]
				if name == healthyReplica {
					assert.Empty(t, info.Error)
					assert.NotNil(t, info.IsInUse)
					continue
				}
				assert.Equal(t, &types.ReplicaInfo{
					Node:       "node-1",
					DataEngine: consts.DataEngineV2,
					DiskName:   "disk-1",
					VolumeName: "test-2",
					Error:      "replica " + degradedReplica + " is degraded and cannot be exported",
				}, info)
			}
		})
	}
}
