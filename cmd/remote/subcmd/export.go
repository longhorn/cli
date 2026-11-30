package subcmd

import (
	"fmt"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	commonlonghorn "github.com/longhorn/go-common-libs/longhorn"

	"github.com/longhorn/cli/pkg/consts"
	"github.com/longhorn/cli/pkg/remote/replica"
	"github.com/longhorn/cli/pkg/types"
	"github.com/longhorn/cli/pkg/utils"
)

func NewCmdExport(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   consts.SubCmdExport,
		Short: "Export Longhorn resources",
	}

	utils.SetGlobalOptionsRemote(cmd, globalOpts)

	cmd.AddCommand(newCmdExportReplica(globalOpts))

	return cmd
}

func newCmdExportReplica(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	var replicaExporter = replica.Exporter{}

	cmd := &cobra.Command{
		Use:   consts.SubCmdReplica,
		Short: "Export data from a Longhorn replica",
		Long: `This command exports the data from a specified Longhorn replica data directory to a directory on the host machine.
It enables data recovery when Longhorn is unavailable, allowing you to access the exported data at the specified location.

To perform an export, provide the name of the replica data directory using the --name option.

To export a v2 replica, including an orphaned one, specify --data-engine=v2 and provide the replica name (the Replica CR name) using the --name option.
The v2 replica is exposed through NVMe/TCP by the SPDK target (spdk_tgt) of the v2 instance manager on the node, connected on the host,
and its filesystem is mounted read-only to the target directory. The v2 instance manager must be running on the node.
The replica is never modified: the device is set read-only, and a filesystem that was not cleanly unmounted is mounted
without journal recovery, so the most recently written data may be missing.

To find available replica data directory names (v1) and replica names (v2), run:
  $ longhornctl get replica

After the export, you can access the exported data at the location specified in the output.

To terminate the replica exporter and stop the replica export process, use the 'stop' subcommand with the original command. For example:
  $ longhornctl export replica <options> stop
For a v2 replica, stop forcibly detaches the exported directory even if it is still in use, so that the replica is always released.`,
		Example: `$ longhornctl export replica --name=pvc-48a6457d-585e-423b-b530-bbc68a5f948a-0e2603a7 --target-dir=/tmp/export
INFO[2024-07-16T17:26:53+08:00] Initializing replica exporter
INFO[2024-07-16T17:26:53+08:00] Running replica exporter
INFO[2024-07-16T17:27:15+08:00] Exported replica:
 volumes:
    pvc-48a6457d-585e-423b-b530-bbc68a5f948a:
        - replicas:
            - node: ip-10-0-2-217
              warn: cannot find replica pvc-48a6457d-585e-423b-b530-bbc68a5f948a-0e2603a7 on this node.
            - node: ip-10-0-2-142
              warn: cannot find replica pvc-48a6457d-585e-423b-b530-bbc68a5f948a-0e2603a7 on this node.
            - node: ip-10-0-2-123
              exportedDirectory: /tmp/export/pvc-48a6457d-585e-423b-b530-bbc68a5f948a
INFO[2024-07-16T17:27:15+08:00] Completed replica exporter. Use 'longhornctl export replica stop' to stop exporting replica.

$ ssh user@10.0.2.123
$ ls /tmp/export/pvc-48a6457d-585e-423b-b530-bbc68a5f948a
lost+found

$ longhornctl export replica --data-engine=v2 --name=test-1-r-b877a664 --target-dir=/tmp/export
INFO[2025-09-15T13:27:43+08:00] Initializing replica exporter
INFO[2025-09-15T13:27:43+08:00] Running replica exporter
INFO[2025-09-15T13:27:58+08:00] Exported replica:
 volumes:
    test-1:
        - replicas:
            - node: ip-10-0-1-100
              warn: cannot find replica test-1-r-b877a664 on this node.
            - node: ip-10-0-1-181
              warn: cannot find replica test-1-r-b877a664 on this node.
            - node: ip-10-0-1-183
              exportedDirectory: /tmp/export/test-1
INFO[2025-09-15T13:27:58+08:00] Completed replica exporter. Use 'longhornctl export replica stop' to stop exporting replica.`,

		PreRun: func(cmd *cobra.Command, args []string) {
			replicaExporter.Image = globalOpts.Image
			replicaExporter.ImageRegistry = globalOpts.ImageRegistry
			replicaExporter.ImagePullSecret = globalOpts.ImagePullSecret
			replicaExporter.KubeConfigPath = globalOpts.KubeConfigPath
			replicaExporter.NodeSelector = globalOpts.NodeSelector
			replicaExporter.Tolerations = globalOpts.Tolerations
			replicaExporter.Namespace = globalOpts.Namespace

			utils.CheckErr(replicaExporter.Validate())

			if _, err := commonlonghorn.GetVolumeNameFromReplicaCRName(replicaExporter.ReplicaName); err == nil && !cmd.Flags().Changed(consts.CmdOptLonghornDataEngine) {
				logrus.Warnf("Exporting %s as a v1 replica data directory. If it is a v2 replica, specify --%s=%s", replicaExporter.ReplicaName, consts.CmdOptLonghornDataEngine, consts.DataEngineV2)
			}

			logrus.Info("Initializing replica exporter")
			if err := replicaExporter.Init(); err != nil {
				utils.CheckErr(errors.Wrapf(err, "Failed to initialize replica exporter"))
			}
		},

		Run: func(cmd *cobra.Command, args []string) {
			logrus.Info("Running replica exporter")
			result, err := replicaExporter.Run()
			if err != nil {
				utils.CheckErr(errors.Wrapf(err, "Failed to run replica exporter"))
			}

			logrus.Infof("Exported replica:\n %v", result)
		},

		PostRun: func(cmd *cobra.Command, args []string) {
			logrus.Infof("Completed replica exporter. Use '%s %s %s %s' to stop exporting replica.", consts.CmdLonghornctlRemote, consts.SubCmdExport, consts.SubCmdReplica, consts.SubCmdStop)
		},
	}

	cmd.AddCommand(newCmdExportReplicaStop(globalOpts))

	utils.SetGlobalOptionsRemote(cmd, globalOpts)

	// Use SetFlagHidden to include these option flags in the child subcommand.
	// This allows the user to use `export replica --<option> <value> stop` without
	// having to remove the irrelevant (--<option> <value>) option flags.
	// Note: cmd.PersistentFlags() is not used because the options won't display
	// in this command's help menu.
	cmd.Flags().StringVar(&replicaExporter.EngineImage, consts.CmdOptLonghornEngineImage, consts.ImageEngine, "Engine image to use to create volume from the v1 replica.")
	cmd.Flags().StringVar(&replicaExporter.ReplicaName, consts.CmdOptName, "", fmt.Sprintf("Specify the replica directory name (v1) or the replica name (v2) to export. The v1 replica data directory name is not the same as the Kubernetes Replica custom resource (CR) object name. To retrieve the replica name, use '%s %s %s'.", consts.CmdLonghornctlRemote, consts.SubCmdGet, consts.SubCmdReplica))
	cmd.Flags().StringVar(&replicaExporter.DataEngine, consts.CmdOptLonghornDataEngine, consts.DataEngineV1, fmt.Sprintf("Specify the data engine (%s or %s) of the replica to export.", consts.DataEngineV1, consts.DataEngineV2))
	cmd.Flags().StringVar(&replicaExporter.LonghornDataDirectory, consts.CmdOptLonghornDataDirectory, "/var/lib/longhorn", "Specify the Longhorn data directory. If not provided, the default will be attempted, or it will fall back to the directory of longhorn-disk.cfg.")
	cmd.Flags().StringVar(&replicaExporter.HostTargetDirectory, consts.CmdOptTargetDirectory, "", "Target directory on the host machine where the exported data will be mounted.")

	return cmd
}

func newCmdExportReplicaStop(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	var replicaExporter = replica.Exporter{}

	cmd := &cobra.Command{
		Use:   consts.SubCmdStop,
		Short: "Stop the replica export process",
		Long:  `This command terminates the ongoing replica export process and stops the replica exporter.`,
		Example: `$ longhornctl export replica --name=pvc-48a6457d-585e-423b-b530-bbc68a5f948a-0e2603a7 --target-dir=/tmp/export stop
INFO[2024-07-16T17:29:14+08:00] Stopping replica exporter
INFO[2024-07-16T17:29:14+08:00] Successfully stopped exporting replica`,

		PreRun: func(cmd *cobra.Command, args []string) {
			replicaExporter.KubeConfigPath = globalOpts.KubeConfigPath
			replicaExporter.Namespace = globalOpts.Namespace

			if err := replicaExporter.Init(); err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to initialize replica exporter"))
			}
		},

		Run: func(cmd *cobra.Command, args []string) {
			logrus.Info("Stopping replica exporter")

			err := replicaExporter.Cleanup()
			if err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to stop replica exporter"))
			}

			logrus.Info("Successfully stopped exporting replica")
		},
	}

	utils.SetGlobalOptionsRemote(cmd, globalOpts)

	// Include flags from the parent command for user convenience. This allows
	// the `stop` subcommand to be appended directly to the `export replica` command
	// without having to remove the irrelevant option flags.
	utils.SetFlagHidden(cmd, consts.CmdOptLonghornEngineImage)
	utils.SetFlagHidden(cmd, consts.CmdOptName)
	utils.SetFlagHidden(cmd, consts.CmdOptLonghornDataEngine)
	utils.SetFlagHidden(cmd, consts.CmdOptLonghornDataDirectory)
	utils.SetFlagHidden(cmd, consts.CmdOptTargetDirectory)

	return cmd
}
