# Hyper-V PTP access for TiKV on Azure

TiKV can use the host clock to detect VM pauses and revoke stale leader
leases. Device access and lease fencing are separate options, both off by default.

## Enable device access

Enable PTP in **one Helm release per cluster**. If a release already owns
`v1alpha1.admission.tidb.pingcap.com`, use it. Other releases leave PTP off.

Use an `operatorImage` that supports `--azure-hyperv-ptp`. The chart rejects
release tags through v1.6.6 when PTP is enabled. On upgrade, use
`--reset-then-reuse-values` to pick up the new image defaults and update any
explicit pins. For custom tags or digests, verify that this command succeeds.

```sh
docker run --rm --entrypoint /usr/local/bin/tidb-admission-webhook \
  "$OPERATOR_IMAGE" --azure-hyperv-ptp --version
```

For example, one release can serve two namespaces from the `tikv` node pool.

```yaml
azureHypervPTP:
  enabled: true
  nodeSelector:
    agentpool: tikv
  namespaces: [blue, green]
```

- `nodeSelector` limits the plugin to matching Linux nodes. By default it
  targets all Linux nodes, including tainted ones. Each must expose
  `/dev/ptp_hyperv` or plugin updates can stall.
- `namespaces` limits webhook injection to the listed namespaces. An empty
  list covers all namespaces for a cluster-scoped release and only the
  release namespace otherwise.

Before rolling TiKV, check that eligible nodes advertise 16 shares of
`devices.pingcap.com/hyperv-ptp` in `status.allocatable`. The webhook adds
one share by default to the `tikv` container's limits when a managed Pod is
created. Running Pods keep their current allocation until replacement.
Pods requesting a share wait for a free slot. If the webhook times out or
is unavailable, a Pod can start without the limit. Recreate that Pod after
the webhook recovers.

## Enable and verify lease fencing

Use a [PTP-capable TiKV build](https://github.com/tikv/tikv/pull/20462) with
`raft-kv`. Merge these settings into the `TidbCluster` as a TOML string.
The legacy YAML object format drops both fields.

```yaml
spec:
  tikv:
    config: |
      [raftstore]
      enable-ptp-lease-fence = true
      ptp-device-path = "/dev/ptp_hyperv"
```

With fencing enabled, TiKV rejects an empty path or `raft-kv2` at startup.
After rollout, check that `tikv_raftstore_ptp_comparisons_total` increases
on each Store. If `tikv_raftstore_ptp_read_errors_total` rises, check the
allocation, device path and TiKV user's read permissions. TiKV retries
failed reads and can miss a pause meanwhile. Quorum confirmation still
allows new leases, so `tikv_raftstore_ptp_lease_window_open` can stay at 1.
