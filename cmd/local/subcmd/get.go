package subcmd

import (
	"fmt"
	"os"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/longhorn/cli/pkg/consts"
	"github.com/longhorn/cli/pkg/types"
	"github.com/longhorn/cli/pkg/utils"

	local "github.com/longhorn/cli/pkg/local/replica"
)

func NewCmdGet(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   consts.SubCmdGet,
		Short: "Longhorn information gathering operations",
	}

	utils.SetGlobalOptionsLocal(cmd, globalOpts)

	cmd.AddCommand(newCmdGetReplica(globalOpts))

	return cmd
}

func newCmdGetReplica(globalOpts *types.GlobalCmdOptions) *cobra.Command {
	var localGetter = local.Getter{}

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
The v2 replicas, including the orphaned ones, are retrieved from the SPDK target (spdk_tgt) running in the v2 instance manager on the node.`,

		PreRun: func(cmd *cobra.Command, args []string) {
			localGetter.LogLevel = globalOpts.LogLevel

			err := localGetter.Init()
			if err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to initialize replica getter"))
			}
		},

		Run: func(cmd *cobra.Command, args []string) {
			err := localGetter.Run()
			if err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to run replica getter"))
			}

			logrus.Info("Successfully get replica information")
		},

		PostRun: func(cmd *cobra.Command, args []string) {
			err := localGetter.Output()
			if err != nil {
				utils.CheckErr(errors.Wrap(err, "Failed to output replica getter collection"))
			}

			logrus.Info("Successfully output replica getter collection")
		},
	}

	utils.SetGlobalOptionsLocal(cmd, globalOpts)

	cmd.Flags().StringVar(&localGetter.CurrentNodeID, consts.CmdOptNodeId, os.Getenv(consts.EnvCurrentNodeID), "Current node ID.")
	cmd.Flags().StringVarP(&localGetter.OutputFilePath, consts.CmdOptOutputFile, "o", os.Getenv(consts.EnvOutputFilePath), "Output the result to a file, default to stdout.")
	cmd.Flags().StringVar(&localGetter.ReplicaName, consts.CmdOptName, os.Getenv(consts.EnvLonghornReplicaName), "Specify the name of the replica to retrieve information.")
	cmd.Flags().StringVar(&localGetter.VolumeName, consts.CmdOptLonghornVolumeName, os.Getenv(consts.EnvLonghornVolumeName), "Specify the name of the volume to retrieve replica information.")
	cmd.Flags().StringVar(&localGetter.LonghornDataDirectory, consts.CmdOptLonghornDataDirectory, os.Getenv(consts.EnvLonghornDataDirectory), "Specify the Longhorn data directory. If not provided, the default will be attempted, or it will fall back to the directory of longhorn-disk.cfg.")
	cmd.Flags().StringVar(&localGetter.DataEngine, consts.CmdOptLonghornDataEngine, os.Getenv(consts.EnvLonghornDataEngine), fmt.Sprintf("Specify the data engine (%s or %s) of the replicas to retrieve information. If not provided, replicas of all data engines are retrieved.", consts.DataEngineV1, consts.DataEngineV2))

	return cmd
}
