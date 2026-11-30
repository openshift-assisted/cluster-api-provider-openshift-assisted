# KubeVirt Tenant Etcd Quorum Recovery

This runbook recovers a three-control-plane-node KubeVirt tenant cluster when all control-plane VMs restart at the same time and the etcd cluster loses quorum. This can happen when pod-network IP changes affect all master VMs at once.

Use this procedure only as a disaster-recovery fallback. The normal single-master IP-change case is handled automatically by the etcd membership reconciliation logic.

## Prerequisites

- `virtctl` and `oc` are installed and configured.
- You have access to the management cluster that hosts the tenant VMs.
- You have console or SSH access to at least one tenant master VM.
- The tenant cluster has three control-plane nodes.

## Select a recovery master

Select the master with the most recent committed data on its own local etcd member. Do not select it by `maxRaftIndex`: that value is the highest raft index seen from any reachable endpoint and can be present in the marker of a locally lagging member.

1. Open a console or SSH session to each master VM.
2. Query that VM's own etcd endpoint from its local `etcdctl` container:
   ```bash
   sudo crictl exec "$(sudo crictl ps -q --name '^etcdctl$')" sh -c '
     ETCDCTL_ENDPOINTS=https://127.0.0.1:2379 etcdctl \
       --command-timeout=5s \
       endpoint status -w table
   '
   ```
3. Select the master whose local endpoint reports the highest `RAFT INDEX`.
4. If a master's local `etcdctl` command fails, returns no `RAFT INDEX`, or its etcd init container cannot start, inspect its persisted revision marker directly:
   ```bash
   sudo jq '{raftIndex, maxRaftIndex, created}' /var/lib/etcd/revision.json
   ```
   Use the `raftIndex` entry whose endpoint key matches that master's pre-restart local etcd endpoint; recover the endpoint key from its old static-pod resources. The marker is periodically sampled, so a missing entry, stale `created` timestamp, or incomparable timestamps provide no trustworthy evidence—they do not prove that the member is behind.
5. Select the highest local raft index only when every master returns a direct local endpoint result. If any master cannot return a result, do not infer that it is behind: stop and obtain a trusted backup or expert support instead of guessing which data is newest. Use marker contents only as diagnostic evidence for that escalation, never as the sole basis for choosing the recovery master.

The `maxRaftIndex` field is not used to choose or rank the recovery master. The quorum-restore utility uses it only to calculate the revision bump after the selected member restores the cluster.

## Stop the other two masters

Stop the two non-recovery VMs from the management cluster to prevent a split-brain cluster while the recovery host forms a new single-member etcd cluster:

```bash
virtctl stop <non-recovery-master-1> -n <tenant-namespace>
virtctl stop <non-recovery-master-2> -n <tenant-namespace>
```

Wait until both VMIs are stopped:

```bash
oc get vmi -n <tenant-namespace>
```

If stopping the VMs is not possible, stop only their local etcd static pods from inside the guest. Use this fallback only while you can guarantee that no new etcd static-pod revision will roll out to either stopped member before it is returned. For example, do not upgrade the tenant or force an etcd redeployment during recovery. Moving the manifest alone is not a durable stop because the static-pod installer can rewrite it with a new revision:

```bash
sudo mkdir -p /home/core/assets/manifests-stopped
sudo mv /etc/kubernetes/manifests/etcd-pod.yaml /home/core/assets/manifests-stopped/
sudo crictl ps --name '^etcd$'
```

Repeat this on both non-recovery masters and wait until `crictl` no longer reports a running etcd container.

## Restore quorum on the recovery master

Open a console or SSH session to the selected recovery master:

```bash
virtctl console <recovery-master> -n <tenant-namespace>
```

Run the supported quorum-restore script as root:

```bash
sudo -E /usr/local/bin/quorum-restore.sh
```

Wait for the recovery etcd container to start:

```bash
sudo crictl ps --name '^etcd$'
```

The etcd container should be reported as running.

The quorum-restore pod does not contain an `etcdctl` sidecar. Its `etcd` container uses the etcd image and provides `etcdctl`, so use that container for membership checks while the restore pod is active.
The pod inherits `ETCDCTL_ENDPOINTS` containing every member endpoint, which can include stale pod-network IPs after the restart. Override that variable for the command with the recovery master's local endpoint, and let the inherited `ETCDCTL_CERT`, `ETCDCTL_KEY`, and `ETCDCTL_CACERT` variables supply TLS settings.

## Return to three voting members

Return the two non-recovery masters, one at a time.

For a master that was stopped with `virtctl stop`, start it:

```bash
virtctl start <non-recovery-master-1> -n <tenant-namespace>
```

For a master whose local etcd static pod was stopped by moving its manifest, restore the manifest before returning it:

```bash
sudo mv /home/core/assets/manifests-stopped/etcd-pod.yaml /etc/kubernetes/manifests/etcd-pod.yaml
```

On every returned master, wait until the local etcd container is running:

```bash
sudo crictl ps --name '^etcd$'
```

From the recovery master, wait until `etcdctl member list -w table` shows the returned master:

```bash
sudo crictl exec "$(sudo crictl ps -q --name '^etcd$')" sh -c '
  ETCDCTL_ENDPOINTS=https://127.0.0.1:2379 etcdctl \
    member list -w table
'
```

Then return the second master. If it was stopped with `virtctl stop`, start it; if its etcd manifest was moved, restore that manifest first:

```bash
virtctl start <non-recovery-master-2> -n <tenant-namespace>
```

The cluster-etcd operator should automatically re-add each master as a learner and promote it to a voting member after it catches up.

## Verify recovery

From a system with access to the tenant cluster:

```bash
oc adm wait-for-stable-cluster
oc get co etcd
oc get nodes
```

Confirm that the tenant returns to three ready control-plane nodes and that the etcd cluster operator reports healthy.

## If etcd static pods do not roll out

Force an etcd redeployment after the tenant API is reachable:

First select and verify the tenant context explicitly. Do not run this patch with a management-cluster kubeconfig:

```bash
TENANT_KUBECONFIG=/path/to/tenant/kubeconfig
oc --kubeconfig "$TENANT_KUBECONFIG" get clusterversion version
oc --kubeconfig "$TENANT_KUBECONFIG" get nodes \
  -l node-role.kubernetes.io/control-plane=
```

```bash
oc --kubeconfig "$TENANT_KUBECONFIG" patch etcd cluster \
  -p='{"spec":{"forceRedeploymentReason":"recovery-'"$(date --rfc-3339=ns)"'"}}' \
  --type=merge
```

Then wait again for the cluster to stabilize:

```bash
oc adm wait-for-stable-cluster
```

## Important notes

- Do not permanently run the tenant with a single etcd member.
- Do not delete or replace the recovery master.
- If a non-recovery master cannot rejoin, delete and re-create that master, not the recovery master.
- Data loss is possible if the selected recovery master was behind the other masters before the outage.
