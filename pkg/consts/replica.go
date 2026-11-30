package consts

const (
	AppNameReplicaExporter = "longhorn-replica-exporter"
	AppNameReplicaGetter   = "longhorn-replica-getter"
)

const (
	// ReplicaExportOperationTimeoutSeconds bounds a single command or spdk_tgt request of a v2 replica export.
	ReplicaExportOperationTimeoutSeconds = 60
	// ReplicaExportCleanupTimeoutSeconds bounds the cleanup of a v2 replica export.
	ReplicaExportCleanupTimeoutSeconds = 75
	// ReplicaExportTerminationGracePeriodSeconds allows the exporter pod terminated during the export setup
	// to complete the ongoing operation and then the cleanup.
	ReplicaExportTerminationGracePeriodSeconds = ReplicaExportOperationTimeoutSeconds + ReplicaExportCleanupTimeoutSeconds + 15
)
