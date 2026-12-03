package types

import (
	lhmgrutil "github.com/longhorn/longhorn-manager/util"
)

// ReplicaCollection represents a collection of replicas.
type ReplicaCollection struct {
	Replicas map[string][]*ReplicaInfo `json:"replicas" yaml:"replicas"`
	// Errors holds the errors of the nodes whose replicas cannot be completely retrieved, keyed by the node name.
	Errors map[string]string `json:"errors,omitempty" yaml:"errors,omitempty"`
}

// ReplicaInfo holds information about a replica.
type ReplicaInfo struct {
	Node              string                `json:"node,omitempty" yaml:"node,omitempty"`
	DataEngine        string                `json:"dataEngine,omitempty" yaml:"dataEngine,omitempty"`
	Directory         string                `json:"directory,omitempty" yaml:"directory,omitempty"`
	DiskName          string                `json:"diskName,omitempty" yaml:"diskName,omitempty"` // v2 only: lvstore name of the disk
	Size              uint64                `json:"size,omitempty" yaml:"size,omitempty"`         // v2 only: replica (head lvol) size in bytes
	IsInUse           *bool                 `json:"isInUse,omitempty" yaml:"isInUse,omitempty"`
	VolumeName        string                `json:"volumeName,omitempty" yaml:"volumeName,omitempty"`
	Metadata          *lhmgrutil.VolumeMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	ExportedDirectory string                `json:"exportedDirectory,omitempty" yaml:"exportedDirectory,omitempty"`

	Error string `json:"error,omitempty" yaml:"error,omitempty"`
	Warn  string `json:"warn,omitempty" yaml:"warn,omitempty"`
}
