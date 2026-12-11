package consts

type OperatingSystem string

const (
	OperatingSystemContainerOptimizedOS OperatingSystem = "cos"
)

const (
	EnvCurrentNodeID  = "CURRENT_NODE_ID"
	EnvLogLevel       = "LOG_LEVEL"
	EnvOutputFilePath = "OUTPUT_FILE_PATH"

	EnvLonghornDataDirectory = "LONGHORN_DATA_DIRECTORY"
	EnvLonghornDataEngine    = "DATA_ENGINE"
	EnvLonghornNamespace     = "LONGHORN_NAMESPACE"
	EnvLonghornReplicaName   = "REPLICA_NAME"
	EnvLonghornVolumeName    = "VOLUME_NAME"
	EnvTargetDirectory       = "TARGET_DIRECTORY"
)

// SPDK related environment variables
const (
	EnvDriverOverride       = "DRIVER_OVERRIDE"
	EnvEnableSpdk           = "ENABLE_SPDK"
	EnvEnableRdma           = "ENABLE_RDMA"
	EnvRdmaInterface        = "RDMA_INTERFACE"
	EnvHugePageSize         = "HUGEMEM"
	EnvPciAllowed           = "PCI_ALLOWED"
	EnvUserspaceDriver      = "USERSPACE_DRIVER"
	EnvUpdatePackageList    = "UPDATE_PACKAGE_LIST"
	EnvSpdkOptions          = "SPDK_OPTIONS"
	EnvRestartKubelet       = "RESTART_KUBELET"
	EnvRestartKubeletWindow = "RESTART_KUBELET_WINDOW"
)
