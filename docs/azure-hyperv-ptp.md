# Hyper-V PTP access for TiKV on Azure

TiKV can compare its local clock with the Hyper-V PTP clock to detect a VM
pause and revoke leader leases that may have expired during the pause.
The Operator controls device access. TiKV controls lease fencing. Both
settings are off by default.

## Choose the Operator release

Enable `azureHypervPTP` in **one Helm release per Kubernetes cluster**.
It owns the device plugin and the cluster-wide admission resources. If an
Operator release already owns `v1alpha1.admission.tidb.pingcap.com`, use
that release. Leave PTP disabled in the other releases.

Use an Operator image whose admission webhook supports `--azure-hyperv-ptp`.
The chart rejects release tags through v1.6.6 when PTP is enabled. For a
source checkout or a pinned `operatorImage`, set the image explicitly to a
build with PTP support. For custom tags or digests, check the binary before
upgrading. This command should print the version and exit successfully.

```sh
docker run --rm --entrypoint /usr/local/bin/tidb-admission-webhook \
  "$OPERATOR_IMAGE" --azure-hyperv-ptp --version
```

When upgrading from a chart without PTP, `helm upgrade --reuse-values`
retains the old Operator image and can omit the new device plugin image.
Use `--reset-then-reuse-values` to load the new chart defaults and reapply
your overrides. Update any explicit image pin at the same time.

## Give new TiKV Pods read-only access

Check that the target Linux nodes expose `/dev/ptp_hyperv` and the TiKV
user can read it. For example, if the `tikv` node pool has the clock and
the `blue` and `green` namespaces each run an Operator, add these values
to the release that owns the webhook.

```yaml
azureHypervPTP:
  enabled: true
  nodeSelector:
    agentpool: tikv
  namespaces: [blue, green]
```

Replace the example labels and namespace names with your own.
`nodeSelector` restricts the plugin to matching Linux nodes. Omitting it
targets every Linux node, including tainted nodes. A missing clock on any
target node can stall plugin updates. Check that TiKV can schedule onto
the selected nodes.

`namespaces` limits PTP injection to the listed namespaces. With an empty
list, a cluster-scoped release covers all namespaces and a namespace-scoped
release covers only its own. The Operator's reconciliation scope stays the
same.

The device plugin advertises 16 shares of the same clock on each eligible
node. Check the node's `status.allocatable` for
`devices.pingcap.com/hyperv-ptp` before rolling TiKV.
When Kubernetes creates a managed TiKV Pod in scope, the
webhook requests one share for the `tikv` container by default. A Pod with
this request stays Pending until a suitable node has a free share.

Enabling the chart setting leaves running TiKV Pods in place. They pick up
the device on their next rollout or replacement. If the webhook times out
or is unavailable, Kubernetes can admit a Pod without the request. Check
the `tikv` container's resource limits for `devices.pingcap.com/hyperv-ptp`.
If the limit is missing, recreate the Pod after the webhook recovers.

## Enable lease fencing in TiKV

Use a TiKV build that supports [PTP lease fencing](https://github.com/tikv/tikv/pull/20462)
with the `raft-kv` engine. Merge these settings into the existing
`TidbCluster` configuration. Use a TOML string (`config: |`) because the
legacy YAML object format drops both fields.

```yaml
spec:
  tikv:
    config: |
      [raftstore]
      enable-ptp-lease-fence = true
      ptp-device-path = "/dev/ptp_hyperv"
```

TiKV reads these settings at startup. Enabling fencing with an empty
device path or with `raft-kv2` fails startup validation.

## Verify sampling on each TiKV instance

After the rollout, check that `tikv_raftstore_ptp_comparisons_total` keeps
increasing. If TiKV cannot open or read the configured device, it retries
and increments `tikv_raftstore_ptp_read_errors_total` on each failure.
Check the Pod's device allocation, the configured path and read permissions.

While the device is unavailable, TiKV can miss a VM pause. Regions can
still acquire leader leases after quorum confirmation, so
`tikv_raftstore_ptp_lease_window_open` can be `1` even when sampling fails.
