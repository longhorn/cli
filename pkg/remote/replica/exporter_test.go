package replica

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/longhorn/cli/pkg/consts"
	"github.com/longhorn/cli/pkg/types"
)

func TestExporterValidate(t *testing.T) {
	for testName, testCase := range map[string]struct {
		options     ExporterCmdOptions
		expectedErr bool
	}{
		"v1": {
			options: ExporterCmdOptions{ReplicaName: "pvc-1-0e2603a7", EngineImage: "engine", HostTargetDirectory: "/tmp/export", DataEngine: consts.DataEngineV1},
		},
		"v1 without engine image": {
			options:     ExporterCmdOptions{ReplicaName: "pvc-1-0e2603a7", HostTargetDirectory: "/tmp/export", DataEngine: consts.DataEngineV1},
			expectedErr: true,
		},
		"v2 without engine image": {
			options: ExporterCmdOptions{ReplicaName: "test-1-r-b877a664", HostTargetDirectory: "/tmp/export", DataEngine: consts.DataEngineV2},
		},
		"v2 with v1 replica directory name": {
			options:     ExporterCmdOptions{ReplicaName: "pvc-1-0e2603a7", HostTargetDirectory: "/tmp/export", DataEngine: consts.DataEngineV2},
			expectedErr: true,
		},
		"relative target directory": {
			options:     ExporterCmdOptions{ReplicaName: "test-1-r-b877a664", HostTargetDirectory: "tmp/export", DataEngine: consts.DataEngineV2},
			expectedErr: true,
		},
		"invalid data engine": {
			options:     ExporterCmdOptions{ReplicaName: "test-1-r-b877a664", EngineImage: "engine", HostTargetDirectory: "/tmp/export", DataEngine: "v3"},
			expectedErr: true,
		},
	} {
		t.Run(testName, func(t *testing.T) {
			exporter := &Exporter{ExporterCmdOptions: testCase.options}
			if testCase.expectedErr {
				assert.Error(t, exporter.Validate())
			} else {
				assert.NoError(t, exporter.Validate())
			}
		})
	}
}

func TestExporterRunUnsupportedDataEngine(t *testing.T) {
	exporter := &Exporter{ExporterCmdOptions: ExporterCmdOptions{DataEngine: "local"}}
	_, err := exporter.Run()
	require.ErrorContains(t, err, `unsupported data engine "local"`)
}

func TestExporterNewDaemonSetForV2(t *testing.T) {
	exporter := &Exporter{
		ExporterCmdOptions: ExporterCmdOptions{
			GlobalCmdOptions:    types.GlobalCmdOptions{Image: "longhornio/longhorn-cli:test", Namespace: "longhorn-system"},
			ReplicaName:         "test-1-r-b877a664",
			HostTargetDirectory: "/tmp/export",
			DataEngine:          consts.DataEngineV2,
		},
		appName: consts.AppNameReplicaExporter,
	}

	daemonSet := exporter.newDaemonSetForV2()
	podSpec := daemonSet.Spec.Template.Spec
	require.NotNil(t, podSpec.TerminationGracePeriodSeconds)
	assert.Equal(t, int64(150), *podSpec.TerminationGracePeriodSeconds)
	require.Len(t, podSpec.Containers, 1)
	assert.Empty(t, podSpec.InitContainers)

	container := podSpec.Containers[0]
	assert.Equal(t, consts.ContainerName, container.Name)
	assert.Equal(t, "longhornio/longhorn-cli:test", container.Image)
	assert.Equal(t, []string{consts.CmdLonghornctlLocal, consts.SubCmdExport, consts.SubCmdReplica, "--ready-file", "/tmp/ready"}, container.Command)
	assert.Equal(t, []string{"cat", "/tmp/ready"}, container.ReadinessProbe.Exec.Command)
	assert.True(t, *container.SecurityContext.Privileged)

	env := map[string]string{}
	for _, e := range container.Env {
		env[e.Name] = e.Value
	}
	assert.Equal(t, "test-1-r-b877a664", env[consts.EnvLonghornReplicaName])
	assert.Equal(t, "/tmp/export", env[consts.EnvTargetDirectory])
}

func TestExporterCollectExportResult(t *testing.T) {
	exporter := &Exporter{
		ExporterCmdOptions: ExporterCmdOptions{HostTargetDirectory: "/tmp/export"},
		volumeName:         "test-1",
	}

	podCollections := &types.PodCollections{
		Pods: map[string]*types.PodInfo{
			"pod-1": {Node: "node-1", Log: "time=\"...\" level=info msg=\"Mounting\"\nExported replica test-1-r-b877a664 to /tmp/export/test-1\n"},
			"pod-2": {Node: "node-2", Log: "WARN: cannot find replica test-1-r-b877a664 on this node.\n"},
			"pod-3": {Node: "node-3", Log: "ERROR: failed to mount\ntime=\"...\" level=error msg=\"Failed to export replica\"\nstderr line 1\nstderr line 2\n"},
		},
	}

	output, err := exporter.collectExportResult(&appsv1.DaemonSet{}, podCollections)
	require.NoError(t, err)

	var result types.VolumeCollection
	require.NoError(t, yaml.Unmarshal([]byte(output), &result))
	require.Len(t, result.Volumes["test-1"], 1)

	replicas := map[string]*types.ReplicaInfo{}
	for _, replica := range result.Volumes["test-1"][0].Replicas {
		replicas[replica.Node] = replica
	}
	assert.Equal(t, "/tmp/export/test-1", replicas["node-1"].ExportedDirectory)
	assert.Empty(t, replicas["node-1"].Warn+replicas["node-1"].Error)
	assert.Equal(t, "cannot find replica test-1-r-b877a664 on this node.", replicas["node-2"].Warn)
	assert.Empty(t, replicas["node-2"].ExportedDirectory)
	assert.Equal(t, "failed to mount", replicas["node-3"].Error)
	assert.Empty(t, replicas["node-3"].ExportedDirectory)
}
