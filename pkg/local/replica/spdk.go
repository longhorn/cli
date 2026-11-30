package replica

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/longhorn/go-spdk-helper/pkg/jsonrpc"

	spdktypes "github.com/longhorn/go-spdk-helper/pkg/spdk/types"
	helpertypes "github.com/longhorn/go-spdk-helper/pkg/types"

	commonlonghorn "github.com/longhorn/go-common-libs/longhorn"

	"github.com/longhorn/cli/pkg/consts"
)

const spdkRPCTimeout = consts.ReplicaExportOperationTimeoutSeconds * time.Second

// spdkTarget is a connection to the JSON-RPC server of an spdk_tgt process running on the host,
// typically inside the v2 instance manager pod. The requests are sent one at a time.
type spdkTarget struct {
	pid int
	// ctx cancels the requests not sent yet.
	ctx context.Context
	// deadline, if set, bounds the connection and all the requests.
	deadline time.Time
	conn     net.Conn
	encoder  *json.Encoder
	decoder  *json.Decoder
	id       uint32
}

// spdkRPCResponse is the JSON-RPC response of spdk_tgt.
type spdkRPCResponse struct {
	ID     uint32                 `json:"id"`
	Result json.RawMessage        `json:"result,omitempty"`
	Error  *jsonrpc.ResponseError `json:"error,omitempty"`
}

// findSpdkTargetPIDs returns the PIDs of the spdk_tgt processes found in the proc directory.
func findSpdkTargetPIDs(procDirectory string) ([]int, error) {
	entries, err := os.ReadDir(procDirectory)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to read %s", procDirectory)
	}

	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		cmdline, err := os.ReadFile(filepath.Join(procDirectory, entry.Name(), "cmdline"))
		if err != nil {
			continue
		}

		args := strings.Split(string(cmdline), "\x00")
		if filepath.Base(args[0]) == consts.SpdkTgtBinaryName {
			pids = append(pids, pid)
		}
	}

	return pids, nil
}

// newSpdkTarget connects to the RPC socket of the spdk_tgt process. The socket is reached through
// the root directory of the process, so it works even if the process runs in another container.
// A non-zero deadline bounds the connection and all the requests.
func newSpdkTarget(ctx context.Context, procDirectory string, pid int, deadline time.Time) (*spdkTarget, error) {
	socketPath := filepath.Join(procDirectory, strconv.Itoa(pid), "root", helpertypes.DefaultUnixDomainSocketPath)

	t := &spdkTarget{pid: pid, ctx: ctx, deadline: deadline}
	conn, err := net.DialTimeout(helpertypes.DefaultJSONServerNetwork, socketPath, time.Until(t.requestDeadline()))
	if err != nil {
		return nil, errors.Wrapf(err, "failed to connect to spdk_tgt (pid %d) socket %s", pid, socketPath)
	}

	t.conn = conn
	t.encoder = json.NewEncoder(conn)
	t.decoder = json.NewDecoder(conn)
	return t, nil
}

func (t *spdkTarget) requestDeadline() time.Time {
	now := time.Now()
	deadline := now.Add(spdkRPCTimeout)
	if !t.deadline.IsZero() && t.deadline.Before(deadline) {
		// Still give the request a chance to complete after the deadline is exceeded.
		deadline = t.deadline
		if minDeadline := now.Add(time.Second); deadline.Before(minDeadline) {
			deadline = minDeadline
		}
	}
	return deadline
}

// Close closes the connection.
func (t *spdkTarget) Close() {
	_ = t.conn.Close()
}

// call sends a JSON-RPC request and decodes the result of the response into result if it is not nil.
func (t *spdkTarget) call(method string, params, result interface{}) error {
	if err := t.ctx.Err(); err != nil {
		return errors.Wrapf(err, "canceled %s request to spdk_tgt", method)
	}

	t.id++

	if err := t.conn.SetDeadline(t.requestDeadline()); err != nil {
		return errors.Wrap(err, "failed to set deadline for spdk_tgt connection")
	}

	// Omit empty params like go-spdk-helper, since some methods do not accept params.
	if data, err := json.Marshal(params); err == nil && string(data) == "{}" {
		params = nil
	}

	if err := t.encoder.Encode(jsonrpc.NewMessage(t.id, method, params)); err != nil {
		return errors.Wrapf(err, "failed to send %s request to spdk_tgt", method)
	}

	var resp spdkRPCResponse
	if err := t.decoder.Decode(&resp); err != nil {
		return errors.Wrapf(err, "failed to receive %s response from spdk_tgt", method)
	}
	if resp.ID != t.id {
		return errors.Errorf("received response id %d for %s request id %d from spdk_tgt", resp.ID, method, t.id)
	}
	if resp.Error != nil {
		return errors.Wrapf(resp.Error, "failed to call %s", method)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(resp.Result, result)
}

func (t *spdkTarget) getBdevs() ([]spdktypes.BdevInfo, error) {
	var bdevs []spdktypes.BdevInfo
	return bdevs, t.call("bdev_get_bdevs", spdktypes.BdevGetBdevsRequest{}, &bdevs)
}

func (t *spdkTarget) getSubsystems() ([]spdktypes.NvmfSubsystem, error) {
	var subsystems []spdktypes.NvmfSubsystem
	return subsystems, t.call("nvmf_get_subsystems", spdktypes.NvmfGetSubsystemsRequest{}, &subsystems)
}

// getReplicaLvols returns the v2 replica head lvols, including orphaned ones, mapped by the replica name.
func (t *spdkTarget) getReplicaLvols() (map[string]*spdktypes.BdevInfo, error) {
	bdevs, err := t.getBdevs()
	if err != nil {
		return nil, errors.Wrap(err, "failed to get bdevs")
	}

	lvols := map[string]*spdktypes.BdevInfo{}
	for i := range bdevs {
		bdev := &bdevs[i]
		if spdktypes.GetBdevType(bdev) != spdktypes.BdevTypeLvol || bdev.DriverSpecific.Lvol.Snapshot || len(bdev.Aliases) != 1 {
			continue
		}

		lvolName := spdktypes.GetLvolNameFromAlias(bdev.Aliases[0])
		if _, err := commonlonghorn.GetVolumeNameFromReplicaCRName(lvolName); err != nil {
			continue
		}
		lvols[lvolName] = bdev
	}
	return lvols, nil
}

// getDegradedReplicaLvols returns the degraded v2 replica head lvols mapped by the replica name. An lvol is degraded,
// for example, when its external snapshot is missing. SPDK does not register a bdev for such an lvol, so it is not
// returned by getReplicaLvols.
func (t *spdkTarget) getDegradedReplicaLvols() (map[string]*spdktypes.LvolInfo, error) {
	var lvols []spdktypes.LvolInfo
	if err := t.call("bdev_lvol_get_lvols", spdktypes.BdevLvolGetLvstoreRequest{}, &lvols); err != nil {
		return nil, errors.Wrap(err, "failed to get lvols")
	}

	degradedLvols := map[string]*spdktypes.LvolInfo{}
	for i := range lvols {
		lvol := &lvols[i]
		if !lvol.IsDegraded || lvol.IsSnapshot {
			continue
		}
		if _, err := commonlonghorn.GetVolumeNameFromReplicaCRName(lvol.Name); err != nil {
			continue
		}
		degradedLvols[lvol.Name] = lvol
	}
	return degradedLvols, nil
}

// isLvolInUse checks if the lvol is claimed by another bdev (e.g. the raid bdev of a local engine)
// or exposed by an NVMe-oF subsystem (e.g. a running replica).
func isLvolInUse(lvol *spdktypes.BdevInfo, subsystems []spdktypes.NvmfSubsystem) bool {
	if lvol.Claimed {
		return true
	}

	for _, subsystem := range subsystems {
		for _, ns := range subsystem.Namespaces {
			if ns.BdevName == lvol.Name || ns.BdevName == lvol.UUID {
				return true
			}
			for _, alias := range lvol.Aliases {
				if ns.BdevName == alias {
					return true
				}
			}
		}
	}
	return false
}

// getDiskNameFromLvol returns the lvstore name, which is the Longhorn disk name, of the lvol.
func getDiskNameFromLvol(lvol *spdktypes.BdevInfo) string {
	if len(lvol.Aliases) == 0 {
		return ""
	}
	return spdktypes.GetLvsNameFromAlias(lvol.Aliases[0])
}

// startExposeLvol exposes the lvol through an NVMe/TCP subsystem with the given NQN.
func (t *spdkTarget) startExposeLvol(nqn string, lvol *spdktypes.BdevInfo, ip, port string) error {
	hasTCPTransport, err := t.hasTCPTransport()
	if err != nil {
		return err
	}
	if !hasTCPTransport {
		if err := t.call("nvmf_create_transport", spdktypes.NvmfCreateTransportRequest{Trtype: spdktypes.NvmeTransportTypeTCP}, nil); err != nil {
			// The transport may be created concurrently by the instance manager.
			if created, _ := t.hasTCPTransport(); !created {
				return errors.Wrap(err, "failed to create NVMe-oF TCP transport")
			}
		}
	}

	if err := t.call("nvmf_create_subsystem", spdktypes.NvmfCreateSubsystemRequest{Nqn: nqn, AllowAnyHost: true}, nil); err != nil {
		return errors.Wrapf(err, "failed to create NVMe-oF subsystem %s", nqn)
	}

	addNsRequest := spdktypes.NvmfSubsystemAddNsRequest{
		Nqn:       nqn,
		Namespace: spdktypes.NvmfSubsystemNamespace{BdevName: lvol.UUID},
	}
	if err := t.call("nvmf_subsystem_add_ns", addNsRequest, nil); err != nil {
		return errors.Wrapf(err, "failed to add lvol %s to NVMe-oF subsystem %s", lvol.UUID, nqn)
	}

	addListenerRequest := spdktypes.NvmfSubsystemAddListenerRequest{
		Nqn: nqn,
		ListenAddress: spdktypes.NvmfSubsystemListenAddress{
			Trtype:  spdktypes.NvmeTransportTypeTCP,
			Adrfam:  spdktypes.NvmeAddressFamilyIPv4,
			Traddr:  ip,
			Trsvcid: port,
		},
	}
	if err := t.call("nvmf_subsystem_add_listener", addListenerRequest, nil); err != nil {
		return errors.Wrapf(err, "failed to add listener %s:%s to NVMe-oF subsystem %s", ip, port, nqn)
	}

	return nil
}

func (t *spdkTarget) hasTCPTransport() (bool, error) {
	var transports []spdktypes.NvmfTransport
	if err := t.call("nvmf_get_transports", spdktypes.NvmfGetTransportRequest{}, &transports); err != nil {
		return false, errors.Wrap(err, "failed to get NVMe-oF transports")
	}
	for _, transport := range transports {
		if strings.EqualFold(string(transport.Trtype), string(spdktypes.NvmeTransportTypeTCP)) {
			return true, nil
		}
	}
	return false, nil
}

// stopExposeLvol deletes the NVMe-oF subsystem with the given NQN if it exists.
func (t *spdkTarget) stopExposeLvol(nqn string) error {
	subsystems, err := t.getSubsystems()
	if err != nil {
		return errors.Wrap(err, "failed to get NVMe-oF subsystems")
	}

	for _, subsystem := range subsystems {
		if subsystem.Nqn != nqn {
			continue
		}
		if err := t.call("nvmf_delete_subsystem", spdktypes.NvmfDeleteSubsystemRequest{Nqn: nqn}, nil); err != nil {
			return errors.Wrapf(err, "failed to delete NVMe-oF subsystem %s", nqn)
		}
	}
	return nil
}

// getSpdkReplicaExportNQNPrefix returns the NQN prefix of the NVMe-oF subsystems exposing the replica for exporting.
func getSpdkReplicaExportNQNPrefix(replicaName string) string {
	return helpertypes.GetNQN(replicaName + "-" + consts.SpdkReplicaExportNQNSuffix + "-")
}

// newSpdkReplicaExportNQN returns a unique NQN of the NVMe-oF subsystem exposing the replica for exporting.
func newSpdkReplicaExportNQN(replicaName string) string {
	return fmt.Sprintf("%s%08x", getSpdkReplicaExportNQNPrefix(replicaName), rand.Uint32())
}
