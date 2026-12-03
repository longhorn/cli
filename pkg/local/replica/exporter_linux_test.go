//go:build linux

package replica

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExporterValidate(t *testing.T) {
	for testName, testCase := range map[string]struct {
		exporter    Exporter
		expectedErr bool
	}{
		"valid": {
			exporter: Exporter{ReplicaName: "test-1-r-b877a664", HostTargetDirectory: "/tmp/export"},
		},
		"missing replica name": {
			exporter:    Exporter{HostTargetDirectory: "/tmp/export"},
			expectedErr: true,
		},
		"invalid replica name": {
			exporter:    Exporter{ReplicaName: "pvc-1-0e2603a7", HostTargetDirectory: "/tmp/export"},
			expectedErr: true,
		},
		"missing target directory": {
			exporter:    Exporter{ReplicaName: "test-1-r-b877a664"},
			expectedErr: true,
		},
		"relative target directory": {
			exporter:    Exporter{ReplicaName: "test-1-r-b877a664", HostTargetDirectory: "tmp/export"},
			expectedErr: true,
		},
	} {
		t.Run(testName, func(t *testing.T) {
			if testCase.expectedErr {
				assert.Error(t, testCase.exporter.Validate())
			} else {
				assert.NoError(t, testCase.exporter.Validate())
			}
		})
	}
}

func TestGetNvmeSubsystemInfo(t *testing.T) {
	nqn := getSpdkReplicaExportNQNPrefix("test-1-r-b877a664") + "0a1b2c3d"

	t.Run("missing sysfs", func(t *testing.T) {
		info, err := getNvmeSubsystemInfo(t.TempDir(), nqn)
		require.NoError(t, err)
		assert.Empty(t, info.controllers)
		assert.Empty(t, info.devices)
		assert.False(t, info.hasLiveController())
	})

	t.Run("multipath live and unrelated subsystems", func(t *testing.T) {
		sysRoot := t.TempDir()
		otherDir := filepath.Join(sysRoot, "class", "nvme-subsystem", "nvme-subsys0")
		require.NoError(t, os.MkdirAll(otherDir, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(otherDir, "subsysnqn"), []byte("nqn.other\n"), 0644))

		subsysDir := filepath.Join(sysRoot, "class", "nvme-subsystem", "nvme-subsys1")
		ctrlDir := filepath.Join(subsysDir, "nvme1", "nvme1c1n1")
		require.NoError(t, os.MkdirAll(ctrlDir, 0755))
		require.NoError(t, os.MkdirAll(filepath.Join(subsysDir, "nvme1n1"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(subsysDir, "subsysnqn"), []byte(nqn+"\n"), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(subsysDir, "nvme1", "state"), []byte("live\n"), 0644))

		info, err := getNvmeSubsystemInfo(sysRoot, nqn)
		require.NoError(t, err)
		assert.True(t, info.hasLiveController())
		assert.Equal(t, []nvmeControllerInfo{{name: "nvme1", state: "live"}}, info.controllers)
		assert.Equal(t, []string{"/dev/nvme1n1"}, info.devices)
	})

	t.Run("dead or connecting controller still reports device for leftover cleanup", func(t *testing.T) {
		sysRoot := t.TempDir()
		subsysDir := filepath.Join(sysRoot, "class", "nvme-subsystem", "nvme-subsys2")
		require.NoError(t, os.MkdirAll(filepath.Join(subsysDir, "nvme2"), 0755))
		require.NoError(t, os.MkdirAll(filepath.Join(subsysDir, "nvme2n1"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(subsysDir, "subsysnqn"), []byte(nqn+"\n"), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(subsysDir, "nvme2", "state"), []byte("connecting\n"), 0644))

		info, err := getNvmeSubsystemInfo(sysRoot, nqn)
		require.NoError(t, err)
		assert.False(t, info.hasLiveController())
		assert.Equal(t, []nvmeControllerInfo{{name: "nvme2", state: "connecting"}}, info.controllers)
		assert.Equal(t, []string{"/dev/nvme2n1"}, info.devices)
	})

	t.Run("non-multipath namespace under controller", func(t *testing.T) {
		sysRoot := t.TempDir()
		subsysDir := filepath.Join(sysRoot, "class", "nvme-subsystem", "nvme-subsys3")
		require.NoError(t, os.MkdirAll(filepath.Join(subsysDir, "nvme3", "nvme3n1"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(subsysDir, "subsysnqn"), []byte(nqn+"\n"), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(subsysDir, "nvme3", "state"), []byte("dead\n"), 0644))

		info, err := getNvmeSubsystemInfo(sysRoot, nqn)
		require.NoError(t, err)
		assert.False(t, info.hasLiveController())
		assert.Equal(t, []string{"/dev/nvme3n1"}, info.devices)
	})
}

func TestListNvmeSubsystemNQNs(t *testing.T) {
	prefix := getSpdkReplicaExportNQNPrefix("test-1-r-b877a664")
	sysRoot := t.TempDir()
	for name, nqn := range map[string]string{
		"nvme-subsys0": prefix + "0a1b2c3d",
		"nvme-subsys1": prefix + "1a1b2c3d",
		"nvme-subsys2": getSpdkReplicaExportNQNPrefix("test-1-r-c877a664") + "0a1b2c3d",
		"nvme-subsys3": "nqn.2023-01.io.longhorn.spdk:test-1-r-b877a664",
	} {
		dir := filepath.Join(sysRoot, "class", "nvme-subsystem", name)
		require.NoError(t, os.MkdirAll(dir, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "subsysnqn"), []byte(nqn+"\n"), 0644))
	}

	nqns, err := listNvmeSubsystemNQNs(sysRoot, prefix)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{prefix + "0a1b2c3d", prefix + "1a1b2c3d"}, nqns)

	nqns, err = listNvmeSubsystemNQNs(t.TempDir(), prefix)
	require.NoError(t, err)
	assert.Empty(t, nqns)
}

func TestParseMountInfo(t *testing.T) {
	content := `22 1 259:2 / / rw,relatime shared:1 - ext4 /dev/nvme0n1p1 rw
36 22 0:5 / /dev rw,nosuid shared:2 - devtmpfs udev rw,size=1k
100 22 259:68 / /tmp/export/vol\0401 ro,relatime shared:3 master:1 - ext4 /dev/nvme68n1 ro,norecovery
101 22 0:60 / /tmp/export/vol\0401 rw - tmpfs tmpfs rw
malformed line
`
	mounts := parseMountInfo(content)
	require.Len(t, mounts, 4)
	assert.Equal(t, mountEntry{source: "/dev/nvme0n1p1", target: "/"}, mounts[0])
	assert.Equal(t, mountEntry{source: "/dev/nvme68n1", target: "/tmp/export/vol 1"}, mounts[2])

	// The topmost mount is returned.
	assert.Equal(t, &mountEntry{source: "tmpfs", target: "/tmp/export/vol 1"}, findMount(mounts, "/tmp/export/vol 1"))
	assert.Nil(t, findMount(mounts, "/tmp/export/vol"))

	covered := []mountEntry{{source: "/dev/nvme1n1", target: "/tmp/export/vol"}, {source: "tmpfs", target: "/tmp/export/vol"}}
	require.Error(t, checkNotCovered(covered, covered[0]))
	require.NoError(t, checkNotCovered(covered, covered[1]))
	require.NoError(t, checkNotCovered(covered[:1], covered[0]))

	// A bind mount of the export onto the same mount point.
	bound := []mountEntry{{source: "/dev/nvme1n1", target: "/tmp/export/vol"}, {source: "/dev/nvme1n1", target: "/tmp/export/vol"}}
	require.Error(t, checkNotCovered(bound, bound[0]))
	assert.Equal(t, `/a\b`, unescapeMountInfoField(`/a\134b`))
}

func TestExporterTimeout(t *testing.T) {
	exporter := &Exporter{}
	assert.Equal(t, time.Minute, exporter.timeout(time.Minute))

	exporter.deadline = time.Now().Add(10 * time.Second)
	assert.LessOrEqual(t, exporter.timeout(time.Minute), 10*time.Second)
	assert.Equal(t, 5*time.Second, exporter.timeout(5*time.Second))

	exporter.deadline = time.Now().Add(-time.Second)
	assert.Equal(t, time.Second, exporter.timeout(time.Minute))
}
