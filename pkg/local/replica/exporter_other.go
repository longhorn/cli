//go:build !linux

package replica

import (
	"context"
	"fmt"
	"runtime"

	"github.com/longhorn/cli/pkg/types"
)

// Exporter is a no-op stand-in on non-Linux platforms. Exporting a v2 replica
// requires connecting to an NVMe-oF target and mounting the filesystem on a
// Linux host, so this command is Linux-only.
type Exporter struct {
	types.GlobalCmdOptions

	ReplicaName         string
	HostTargetDirectory string
	ReadyFilePath       string
}

func (local *Exporter) Validate() error {
	return fmt.Errorf("replica export is only supported on Linux (current platform: %s/%s)", runtime.GOOS, runtime.GOARCH)
}

func (local *Exporter) Init() error {
	return nil
}

func (local *Exporter) Run(ctx context.Context) error {
	return nil
}
