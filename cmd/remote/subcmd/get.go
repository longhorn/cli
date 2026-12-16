package subcmd

import (
	"fmt"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/longhorn/cli/pkg/consts"
	"github.com/longhorn/cli/pkg/remote/replica"
	"github.com/longhorn/cli/pkg/types"
	"github.com/longhorn/cli/pkg/utils"
)

func NewCmdGet(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   consts.SubCmdGet,
		Short: "Longhorn information gathering operations",
	}

	utils.SetGlobalOptionsRemote(cmd, globalOpts)

	cmd.AddCommand(newCmdGetReplica(globalOpts))

	return cmd
}

func newCmdGetReplica(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	var replicaGetter = replica.Getter{}

	cmd := &cobra.Command{
		Use:   consts.SubCmdReplica,
		Short: "Retrieve Longhorn replica information",
		Long: `This command retrieves detailed information about Longhorn replicas, which is useful for troubleshooting and understanding their state.
The v1 replica information is presented by the replica data directory names, not the actual Custom Resource (CR) names.
The v2 replica information is presented by the replica lvol names, which are the same as the Replica CR names.

By default, this command retrieves information for all Longhorn replicas.
You can narrow down the results by using the following options:
- --name: Specify the replica data directory name (v1) or the replica name (v2) to retrieve details for a specific replica.
- --volume-name: Filter replicas by the volume they belong to.
- --data-engine: Filter replicas by the data engine (v1 or v2).

The v1 replicas are retrieved from the replica directories in the Longhorn data directory.
The v2 replicas, including the orphaned ones, are retrieved from the SPDK target (spdk_tgt) running in the v2 instance manager on each node.
The v2 instance manager must be running on the node to retrieve its v2 replicas.
If the replicas on a node cannot be completely retrieved, the error is reported under errors in the result.`,
		Example: `$ longhornctl get replica
INFO[2024-07-16T17:23:47+08:00] Initializing replica getter
INFO[2024-07-16T17:23:47+08:00] Cleaning up replica getter
INFO[2024-07-16T17:23:47+08:00] Running replica getter
INFO[2024-07-16T17:23:51+08:00] Retrieved replica information:
 replicas:
    pvc-48a6457d-585e-423b-b530-bbc68a5f948a-0e2603a7:
        - node: ip-10-0-2-123
          dataEngine: v1
          directory: /var/lib/longhorn/replicas/pvc-48a6457d-585e-423b-b530-bbc68a5f948a-0e2603a7
          isInUse: true
          volumeName: pvc-48a6457d-585e-423b-b530-bbc68a5f948a
          metadata:
            size: 10737418240
            head: volume-head-000.img
            dirty: true
            rebuilding: false
            error: ""
            parent: ""
            sectorsize: 512
            backingfilepath: ""
            backingfile: null
    test-1-r-b877a664:
        - node: ip-10-0-2-123
          dataEngine: v2
          diskName: block-disk
          size: 1073741824
          isInUse: false
          volumeName: test-1
INFO[2024-07-16T17:23:51+08:00] Cleaning up replica getter
INFO[2024-07-16T17:23:51+08:00] Completed replica getter`,

		PreRun: func(cmd *cobra.Command, args []string) {
			replicaGetter.Image = globalOpts.Image
			replicaGetter.ImageRegistry = globalOpts.ImageRegistry
			replicaGetter.ImagePullSecret = globalOpts.ImagePullSecret
			replicaGetter.KubeConfigPath = globalOpts.KubeConfigPath
			replicaGetter.NodeSelector = globalOpts.NodeSelector
			replicaGetter.Tolerations = globalOpts.Tolerations
			replicaGetter.Namespace = globalOpts.Namespace

			logrus.Info("Initializing replica getter")
			if err := replicaGetter.Init(); err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to initialize replica getter"))
			}

			logrus.Info("Cleaning up replica getter")
			if err := replicaGetter.Cleanup(); err != nil {
				utils.CheckErr(errors.Wrapf(err, "Failed to cleanup replica getter"))
			}
		},

		Run: func(cmd *cobra.Command, args []string) {
			logrus.Info("Running replica getter")
			output, err := replicaGetter.Run()
			if err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to run replica getter"))
			}

			logrus.Infof("Retrieved replica information:\n %v", output)
		},

		PostRun: func(cmd *cobra.Command, args []string) {
			logrus.Info("Cleaning up replica getter")
			if err := replicaGetter.Cleanup(); err != nil {
				utils.CheckErr(errors.Wrapf(err, "Failed to cleanup replica getter"))
			}

			logrus.Info("Completed replica getter")
		},
	}

	cmd.AddCommand(newCmdGetReplicaStop(globalOpts))

	utils.SetGlobalOptionsRemote(cmd, globalOpts)

	cmd.Flags().StringVar(&replicaGetter.ReplicaName, consts.CmdOptName, "", "Specify the name of the replica to retrieve information.")
	cmd.Flags().StringVar(&replicaGetter.VolumeName, consts.CmdOptLonghornVolumeName, "", "Specify the name of the volume to retrieve replica information.")
	cmd.Flags().StringVar(&replicaGetter.LonghornDataDirectory, consts.CmdOptLonghornDataDirectory, "/var/lib/longhorn", "Specify the Longhorn data directory. If not provided, the default will be attempted, or it will fall back to the directory of longhorn-disk.cfg.")
	cmd.Flags().StringVar(&replicaGetter.DataEngine, consts.CmdOptLonghornDataEngine, "", fmt.Sprintf("Specify the data engine (%s or %s) of the replicas to retrieve information. If not provided, replicas of all data engines are retrieved.", consts.DataEngineV1, consts.DataEngineV2))

	return cmd
}

func newCmdGetReplicaStop(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	var replicaGetter = replica.Getter{}

	cmd := &cobra.Command{
		Use:   consts.SubCmdStop,
		Short: "Stop the replica getter",
		Long:  `This command terminates the ongoing replica information retrieval and stops the replica getter.`,
		Example: `$ longhornctl get replica stop
INFO[2024-07-16T17:29:14+08:00] Stopping replica getter
INFO[2024-07-16T17:29:14+08:00] Successfully stopped replica getter`,

		PreRun: func(cmd *cobra.Command, args []string) {
			replicaGetter.KubeConfigPath = globalOpts.KubeConfigPath
			replicaGetter.Namespace = globalOpts.Namespace

			if err := replicaGetter.Init(); err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to initialize replica getter"))
			}
		},

		Run: func(cmd *cobra.Command, args []string) {
			logrus.Info("Stopping replica getter")

			err := replicaGetter.Cleanup()
			if err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to stop replica getter"))
			}

			logrus.Info("Successfully stopped replica getter")
		},
	}

	utils.SetGlobalOptionsRemote(cmd, globalOpts)

	// Hidden, not removed, so `stop` can be appended to the parent command as-is.
	utils.SetFlagHidden(cmd, consts.CmdOptName)
	utils.SetFlagHidden(cmd, consts.CmdOptLonghornVolumeName)
	utils.SetFlagHidden(cmd, consts.CmdOptLonghornDataDirectory)

	return cmd
}
