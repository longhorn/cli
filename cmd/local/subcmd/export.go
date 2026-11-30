package subcmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/longhorn/cli/pkg/consts"
	"github.com/longhorn/cli/pkg/types"
	"github.com/longhorn/cli/pkg/utils"

	local "github.com/longhorn/cli/pkg/local/replica"
)

func NewCmdExport(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   consts.SubCmdExport,
		Short: "Export Longhorn resources",
	}

	utils.SetGlobalOptionsLocal(cmd, globalOpts)

	cmd.AddCommand(newCmdExportReplica(globalOpts))

	return cmd
}

func newCmdExportReplica(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	var localExporter = local.Exporter{}

	cmd := &cobra.Command{
		Use:   consts.SubCmdReplica,
		Short: "Export data from a Longhorn v2 replica",
		Long: `This command exports the data of a Longhorn v2 replica, including an orphaned one, on this node to a directory on the host.
The replica is exposed through NVMe/TCP by the SPDK target (spdk_tgt) of the v2 instance manager and connected on the host,
then its filesystem is mounted read-only to <target-dir>/<volume-name>. The device is set read-only so that the replica is never
modified, and a filesystem that was not cleanly unmounted is mounted without journal recovery.

The command keeps running until it is interrupted or terminated, then it unmounts the filesystem and stops exposing the replica.`,

		PreRun: func(cmd *cobra.Command, args []string) {
			localExporter.LogLevel = globalOpts.LogLevel

			utils.CheckErr(localExporter.Validate())

			if err := localExporter.Init(); err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to initialize replica exporter"))
			}
		},

		Run: func(cmd *cobra.Command, args []string) {
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			if err := localExporter.Run(ctx); err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to run replica exporter"))
			}

			logrus.Info("Completed replica exporter")
		},
	}

	utils.SetGlobalOptionsLocal(cmd, globalOpts)

	cmd.Flags().StringVar(&localExporter.ReplicaName, consts.CmdOptName, os.Getenv(consts.EnvLonghornReplicaName), fmt.Sprintf("Specify the v2 replica name to export. To retrieve the replica name, use '%s %s %s'.", consts.CmdLonghornctlLocal, consts.SubCmdGet, consts.SubCmdReplica))
	cmd.Flags().StringVar(&localExporter.HostTargetDirectory, consts.CmdOptTargetDirectory, os.Getenv(consts.EnvTargetDirectory), "Target directory on the host machine where the exported data will be mounted.")
	cmd.Flags().StringVar(&localExporter.ReadyFilePath, consts.CmdOptReadyFile, "", "Create this file once the export completes or fails, to be used by the container readiness probe.")

	return cmd
}
