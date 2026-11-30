package replica

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	spdktypes "github.com/longhorn/go-spdk-helper/pkg/spdk/types"
	helpertypes "github.com/longhorn/go-spdk-helper/pkg/types"
)

// fakeSpdkTarget is a fake JSON-RPC server of spdk_tgt listening on the socket under the fake proc directory.
type fakeSpdkTarget struct {
	sync.Mutex

	listener net.Listener
	results  map[string]interface{}
	calls    []fakeSpdkCall
}

// fakeSpdkError is returned as the JSON-RPC error of the method.
type fakeSpdkError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type fakeSpdkCall struct {
	Method string          `json:"method"`
	ID     uint32          `json:"id"`
	Params json.RawMessage `json:"params"`
}

func newFakeSpdkTarget(t *testing.T, procDirectory string, pid int, environ string, results map[string]interface{}) *fakeSpdkTarget {
	pidDirectory := filepath.Join(procDirectory, strconv.Itoa(pid))
	socketPath := filepath.Join(pidDirectory, "root", helpertypes.DefaultUnixDomainSocketPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(socketPath), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(pidDirectory, "cmdline"), []byte("spdk_tgt\x00-m\x000x1\x00"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(pidDirectory, "environ"), []byte(environ), 0644))

	listener, err := net.Listen("unix", socketPath)
	require.NoError(t, err)

	fake := &fakeSpdkTarget{listener: listener, results: results}
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go fake.serve(conn)
		}
	}()

	return fake
}

func (f *fakeSpdkTarget) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	decoder := json.NewDecoder(conn)
	encoder := json.NewEncoder(conn)
	for {
		var call fakeSpdkCall
		if err := decoder.Decode(&call); err != nil {
			return
		}

		f.Lock()
		f.calls = append(f.calls, call)
		result, ok := f.results[call.Method]
		f.Unlock()
		if !ok {
			result = true
		}
		if resultFunc, ok := result.(func() interface{}); ok {
			result = resultFunc()
		}

		resp := map[string]interface{}{"jsonrpc": "2.0", "id": call.ID, "result": result}
		if rpcErr, ok := result.(fakeSpdkError); ok {
			resp = map[string]interface{}{"jsonrpc": "2.0", "id": call.ID, "error": rpcErr}
		}
		if err := encoder.Encode(resp); err != nil {
			return
		}
	}
}

func (f *fakeSpdkTarget) getCalls() []fakeSpdkCall {
	f.Lock()
	defer f.Unlock()
	return append([]fakeSpdkCall{}, f.calls...)
}

func newLvolBdev(alias, uuid string, snapshot, claimed bool) spdktypes.BdevInfo {
	return spdktypes.BdevInfo{
		BdevInfoBasic: spdktypes.BdevInfoBasic{
			Name:        uuid,
			UUID:        uuid,
			Aliases:     []string{alias},
			ProductName: spdktypes.BdevProductNameLvol,
			BlockSize:   4096,
			NumBlocks:   262144,
			Claimed:     claimed,
		},
		DriverSpecific: &spdktypes.BdevDriverSpecific{
			Lvol: &spdktypes.BdevDriverSpecificLvol{Snapshot: snapshot},
		},
	}
}

func TestFindSpdkTargetPIDs(t *testing.T) {
	procDirectory := t.TempDir()
	for pid, cmdline := range map[string]string{
		"1":    "/sbin/init\x00",
		"100":  "spdk_tgt\x00-m\x000x1\x00",
		"200":  "/usr/local/bin/spdk_tgt\x00",
		"300":  "longhorn-instance-manager\x00--spdk-enabled\x00",
		"self": "spdk_tgt\x00",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(procDirectory, pid), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(procDirectory, pid, "cmdline"), []byte(cmdline), 0644))
	}
	// A process without cmdline, e.g. exited during the scan.
	require.NoError(t, os.MkdirAll(filepath.Join(procDirectory, "400"), 0755))

	pids, err := findSpdkTargetPIDs(procDirectory)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{100, 200}, pids)
}

func TestIsLvolInUse(t *testing.T) {
	lvol := newLvolBdev("disk-1/test-1-r-b877a664", "uuid-1", false, false)
	claimedLvol := newLvolBdev("disk-1/test-1-r-b877a664", "uuid-1", false, true)

	for testName, testCase := range map[string]struct {
		lvol       spdktypes.BdevInfo
		subsystems []spdktypes.NvmfSubsystem
		expected   bool
	}{
		"not in use": {
			lvol:       lvol,
			subsystems: []spdktypes.NvmfSubsystem{{Nqn: "nqn-1", Namespaces: []spdktypes.NvmfSubsystemNamespace{{BdevName: "uuid-2"}}}},
			expected:   false,
		},
		"claimed by local engine": {
			lvol:     claimedLvol,
			expected: true,
		},
		"exposed by UUID": {
			lvol:       lvol,
			subsystems: []spdktypes.NvmfSubsystem{{Nqn: "nqn-1", Namespaces: []spdktypes.NvmfSubsystemNamespace{{BdevName: "uuid-1"}}}},
			expected:   true,
		},
		"exposed by alias": {
			lvol:       lvol,
			subsystems: []spdktypes.NvmfSubsystem{{Nqn: "nqn-1", Namespaces: []spdktypes.NvmfSubsystemNamespace{{BdevName: "disk-1/test-1-r-b877a664"}}}},
			expected:   true,
		},
	} {
		t.Run(testName, func(t *testing.T) {
			assert.Equal(t, testCase.expected, isLvolInUse(&testCase.lvol, testCase.subsystems))
		})
	}
}

func TestSpdkTargetGetReplicaLvols(t *testing.T) {
	procDirectory := t.TempDir()
	bdevs := []spdktypes.BdevInfo{
		newLvolBdev("disk-1/test-1-r-b877a664", "uuid-1", false, false),
		newLvolBdev("disk-1/test-1-r-b877a664-snap-snap1", "uuid-2", true, false),
		newLvolBdev("disk-1/test-1-r-b877a664-rebuilding", "uuid-3", false, false),
		newLvolBdev("disk-2/orphan-r-0e2603a7", "uuid-4", false, true),
		newLvolBdev("disk-1/bi-image-disk-uuid", "uuid-5", true, false),
		{
			BdevInfoBasic:  spdktypes.BdevInfoBasic{Name: "disk-1", ProductName: spdktypes.BdevProductNameAio},
			DriverSpecific: &spdktypes.BdevDriverSpecific{Aio: &spdktypes.BdevDriverSpecificAio{}},
		},
	}
	newFakeSpdkTarget(t, procDirectory, 100, "PATH=/usr/bin\x00POD_IP=10.42.0.10\x00", map[string]interface{}{
		"bdev_get_bdevs": bdevs,
	})

	target, err := newSpdkTarget(context.Background(), procDirectory, 100, time.Time{})
	require.NoError(t, err)
	defer target.Close()

	lvols, err := target.getReplicaLvols()
	require.NoError(t, err)
	require.Len(t, lvols, 2)
	assert.Equal(t, "uuid-1", lvols["test-1-r-b877a664"].UUID)
	assert.Equal(t, "disk-1", getDiskNameFromLvol(lvols["test-1-r-b877a664"]))
	assert.Equal(t, "uuid-4", lvols["orphan-r-0e2603a7"].UUID)
	assert.Equal(t, "disk-2", getDiskNameFromLvol(lvols["orphan-r-0e2603a7"]))
}

func TestSpdkTargetExposeLvol(t *testing.T) {
	procDirectory := t.TempDir()
	nqn := getSpdkReplicaExportNQNPrefix("test-1-r-b877a664") + "0a1b2c3d"
	fake := newFakeSpdkTarget(t, procDirectory, 100, "", map[string]interface{}{
		"nvmf_get_transports": []spdktypes.NvmfTransport{},
		"nvmf_get_subsystems": []spdktypes.NvmfSubsystem{{Nqn: nqn}},
	})

	target, err := newSpdkTarget(context.Background(), procDirectory, 100, time.Time{})
	require.NoError(t, err)
	defer target.Close()

	lvol := newLvolBdev("disk-1/test-1-r-b877a664", "uuid-1", false, false)
	require.NoError(t, target.startExposeLvol(nqn, &lvol, "127.0.0.1", "30001"))
	require.NoError(t, target.stopExposeLvol(nqn))

	var methods []string
	for _, call := range fake.getCalls() {
		methods = append(methods, call.Method)
	}
	assert.Equal(t, []string{
		"nvmf_get_transports",
		"nvmf_create_transport",
		"nvmf_create_subsystem",
		"nvmf_subsystem_add_ns",
		"nvmf_subsystem_add_listener",
		"nvmf_get_subsystems",
		"nvmf_delete_subsystem",
	}, methods)

	calls := fake.getCalls()
	assert.JSONEq(t, `{"nqn":"nqn.2023-01.io.longhorn.spdk:test-1-r-b877a664-export-0a1b2c3d","allow_any_host":true}`, string(calls[2].Params))
	assert.JSONEq(t, `{"nqn":"nqn.2023-01.io.longhorn.spdk:test-1-r-b877a664-export-0a1b2c3d","namespace":{"bdev_name":"uuid-1"}}`, string(calls[3].Params))
	assert.JSONEq(t, `{"nqn":"nqn.2023-01.io.longhorn.spdk:test-1-r-b877a664-export-0a1b2c3d","listen_address":{"trtype":"tcp","adrfam":"ipv4","traddr":"127.0.0.1","trsvcid":"30001"}}`, string(calls[4].Params))
}

func TestSpdkTargetCallError(t *testing.T) {
	procDirectory := t.TempDir()
	nqn := getSpdkReplicaExportNQNPrefix("test-1-r-b877a664") + "0a1b2c3d"
	lvol := newLvolBdev("disk-1/test-1-r-b877a664", "uuid-1", false, false)

	// The transport created concurrently by the instance manager is tolerated.
	getTransportsCount := 0
	newFakeSpdkTarget(t, procDirectory, 100, "", map[string]interface{}{
		"nvmf_get_transports": func() interface{} {
			getTransportsCount++
			if getTransportsCount == 1 {
				return []spdktypes.NvmfTransport{}
			}
			return []spdktypes.NvmfTransport{{Trtype: "TCP"}}
		},
		"nvmf_create_transport": fakeSpdkError{Code: -32603, Message: "Failed to add transport to tgt.(-17)"},
	})
	target, err := newSpdkTarget(context.Background(), procDirectory, 100, time.Time{})
	require.NoError(t, err)
	defer target.Close()
	require.NoError(t, target.startExposeLvol(nqn, &lvol, "10.42.0.10", "30001"))

	// Other errors are returned.
	newFakeSpdkTarget(t, procDirectory, 200, "", map[string]interface{}{
		"nvmf_get_transports":   []spdktypes.NvmfTransport{{Trtype: "TCP"}},
		"nvmf_create_subsystem": fakeSpdkError{Code: -32603, Message: "Unable to create subsystem"},
		"nvmf_get_subsystems":   []spdktypes.NvmfSubsystem{},
	})
	target2, err := newSpdkTarget(context.Background(), procDirectory, 200, time.Time{})
	require.NoError(t, err)
	defer target2.Close()
	err = target2.startExposeLvol(nqn, &lvol, "10.42.0.10", "30001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Unable to create subsystem")

	// The connection is still usable after an error response.
	_, err = target2.getSubsystems()
	require.NoError(t, err)
}

func TestNewSpdkReplicaExportNQN(t *testing.T) {
	prefix := getSpdkReplicaExportNQNPrefix("test-1-r-b877a664")
	assert.Equal(t, "nqn.2023-01.io.longhorn.spdk:test-1-r-b877a664-export-", prefix)

	nqn1 := newSpdkReplicaExportNQN("test-1-r-b877a664")
	nqn2 := newSpdkReplicaExportNQN("test-1-r-b877a664")
	assert.Regexp(t, "^"+regexp.QuoteMeta(prefix)+"[0-9a-f]{8}$", nqn1)
	assert.NotEqual(t, nqn1, nqn2)
}

func TestSpdkTargetDeadline(t *testing.T) {
	procDirectory := t.TempDir()
	pidDirectory := filepath.Join(procDirectory, "100")
	socketPath := filepath.Join(pidDirectory, "root", helpertypes.DefaultUnixDomainSocketPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(socketPath), 0755))

	// A hanging spdk_tgt that never responds.
	listener, err := net.Listen("unix", socketPath)
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
		}
	}()

	target, err := newSpdkTarget(context.Background(), procDirectory, 100, time.Now().Add(1500*time.Millisecond))
	require.NoError(t, err)
	defer target.Close()

	start := time.Now()
	_, err = target.getSubsystems()
	require.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestSpdkTargetCanceled(t *testing.T) {
	procDirectory := t.TempDir()
	newFakeSpdkTarget(t, procDirectory, 100, "", map[string]interface{}{
		"nvmf_get_subsystems": []spdktypes.NvmfSubsystem{},
	})

	ctx, cancel := context.WithCancel(context.Background())
	target, err := newSpdkTarget(ctx, procDirectory, 100, time.Time{})
	require.NoError(t, err)
	defer target.Close()

	_, err = target.getSubsystems()
	require.NoError(t, err)

	cancel()
	_, err = target.getSubsystems()
	require.ErrorIs(t, err, context.Canceled)
}
