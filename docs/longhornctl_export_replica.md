## longhornctl export replica

Export data from a Longhorn replica

### Synopsis

This command exports the data from a specified Longhorn replica data directory to a directory on the host machine.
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
For a v2 replica, stop forcibly detaches the exported directory even if it is still in use, so that the replica is always released.

```
longhornctl export replica [flags]
```

### Examples

```
$ longhornctl export replica --name=pvc-48a6457d-585e-423b-b530-bbc68a5f948a-0e2603a7 --target-dir=/tmp/export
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
INFO[2025-09-15T13:27:58+08:00] Completed replica exporter. Use 'longhornctl export replica stop' to stop exporting replica.
```

### Options

```
      --data-dir string            Specify the Longhorn data directory. If not provided, the default will be attempted, or it will fall back to the directory of longhorn-disk.cfg. (default "/var/lib/longhorn")
      --data-engine string         Specify the data engine (v1 or v2) of the replica to export. (default "v1")
      --engine-image string        Engine image to use to create volume from the v1 replica. (default "longhornio/longhorn-engine:v1.13.0-dev")
  -h, --help                       help for replica
      --image string               Image containing longhornctl-local (default "longhornio/longhorn-cli:v1.13.0-dev")
      --image-pull-secret string   Secret with registry credentials for pulling images
      --image-registry string      Registry to apply to all images (CLI, engine, pause, BCI, etc.), replacing any registry already specified in those images.
      --kubeconfig string          Kubernetes config (kubeconfig) path. If not set, $KUBECONFIG or ~/.kube/config is used
  -l, --log-level string           Log level (default "info")
      --name string                Specify the replica directory name (v1) or the replica name (v2) to export. The v1 replica data directory name is not the same as the Kubernetes Replica custom resource (CR) object name. To retrieve the replica name, use 'longhornctl get replica'.
      --namespace string           The namespace to run DaemonSet pods. (default "longhorn-system")
      --node-selector string       Comma-separated list of key=value pairs to match against node labels, selecting the nodes the DaemonSet will run on (e.g. env=prod,zone=us-west).
      --target-dir string          Target directory on the host machine where the exported data will be mounted.
```

### Options inherited from parent commands

```
      --tolerations string   Semicolon-separated list of tolerations for DaemonSet pods (e.g. key=value:NoSchedule;:NoExecute).
```

### SEE ALSO

* [longhornctl export](longhornctl_export.md)	 - Export Longhorn resources
* [longhornctl export replica stop](longhornctl_export_replica_stop.md)	 - Stop the replica export process

###### Auto generated by spf13/cobra on 6-Jul-2026
