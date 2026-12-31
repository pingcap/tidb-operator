# Hyper-V PTP access for TiKV on Azure

TiKV can compare its local clock with the Hyper-V PTP clock to detect a VM
pause and revoke leader leases that may have expired during the pause.
The Operator controls device access. TiKV controls lease fencing. Both
settings are off by default.

## Give new TiKV Pods read-only access

Check that the Azure Linux nodes hosting TiKV expose `/dev/ptp_hyperv` and
that the TiKV user has permission to read it. To opt in, add the following
to the `tidb-operator` Helm values.

```yaml
azureHypervPTP:
  enabled: true
```

The device plugin advertises 16 shares of the same clock on each eligible
node. When Kubernetes creates a TiKV Pod managed by the Operator, the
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
