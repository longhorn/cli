package consts

const SpdkPath = "/tmp/longhorn-spdk"

const (
	// SpdkTgtBinaryName is the name of the SPDK target binary run by the v2 instance manager.
	SpdkTgtBinaryName = "spdk_tgt"

	// SpdkReplicaExportPort is the NVMe/TCP port used to expose a v2 replica for exporting.
	// It is outside of the instance manager SPDK port range (20001-30000).
	SpdkReplicaExportPort = "30001"

	// SpdkReplicaExportNQNSuffix is appended to the replica name to build the NQN
	// of the NVMe-oF subsystem exposing the replica for exporting.
	SpdkReplicaExportNQNSuffix = "export"
)
