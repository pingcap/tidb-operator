# Label and annotation ownership

<!-- toc -->
- [Upgrading](#upgrading)
<!-- /toc -->

Group controllers copy labels and annotations from `spec.template.metadata` to instances.
Overlays supply labels and annotations for Pods through `pod.metadata` and for
PVCs through `volumeClaims[].volumeClaim.metadata`. The overlay lives at
`spec.template.spec.overlay` on Groups, `spec.overlay` on instances and TiBR,
and `spec.overlay.pods[].overlay` on TiBRGC.

Group templates, Pod overlays and PVC overlays reserve all label and annotation keys
under `pingcap.com/` and its subdomains, including `core.pingcap.com/` and
`pd.core.pingcap.com/`.

For backward compatibility, all three locations allow labels and annotations
with the exact prefixes `infra.pingcap.com/` and `tidb.pingcap.com/`.
Nested domains such as `team.infra.pingcap.com/` and `team.tidb.pingcap.com/`
remain reserved.

The Operator also uses `tidb.pingcap.com/cluster-id`, `tidb.pingcap.com/member-id`
and `tidb.pingcap.com/store-id` for compatibility with v1. Avoid setting these
labels in overlays because they can overwrite the IDs assigned by the Operator.

Only the following annotations have additional exceptions. PVC overlays cannot
override `pingcap.com/volume-name` or set `pingcap.com/ignore-diff`.

| Location | Allowed reserved annotations |
| --- | --- |
| Group template other than TiProxyGroup | `pingcap.com/restartedAt` |
| TiProxyGroup template | `pingcap.com/restartedAt`, `core.pingcap.com/tiproxy-graceful-shutdown-delete-delay-seconds` |
| Pod overlay | `pingcap.com/ignore-diff` |

Labels and annotations outside these domains pass through unchanged.

Annotation keys without a domain in the table use the `core.pingcap.com/` prefix.

| Key | Resource | Writer and purpose |
| --- | --- | --- |
| `defer-delete` | Instance | Operator marks a pending deletion. |
| `selected-to-delete` | TiKV | Cluster controller selects the next store for sequential removal. |
| `store-limits` | TiKV | TiKV controller saves incoming store limits for restoration on cancellation. |
| `worker-group-attachments` | TiKV | TiKV controller tracks which worker groups the running TiKV may still use during scale-in and route changes. |
| `pd.core.pingcap.com/initial-cluster-num` | PD or DM instance | Group controller records the bootstrap size. |
| `last-instance-template` | Pod | Operator records the template used for restart decisions. |
| `features` | Pod | Operator records the active features. |
| `tiproxy-graceful-shutdown-begin-time` | TiProxy Pod | TiProxy controller records when draining started. |
| `tiproxy-hpa-scale-in` | TiProxy | Operator tracks HPA scale-in. |
| `tiproxy-revive-abandoned` | TiProxy | TiProxy controller records an unsupported revival. |
| `priority` | Instance | Users set this directly on an individual instance to influence update and scale-in order. |
| `tiproxy-graceful-shutdown-delete-delay-seconds` | TiProxy | Users set the delay in TiProxyGroup template metadata. |
| `pingcap.com/ignore-diff` | Pod | Users list webhook-managed fields in Pod overlay metadata, for example `spec.dnsPolicy`. |

The rules leave top-level resource metadata available for controller operations
and per-instance priority settings.

With `TiKVWorkerScaleToZero` enabled, the TiKV controller initializes
`core.pingcap.com/worker-group-attachments` only after confirming the running
configuration. A missing or malformed annotation blocks scale-in to zero until
initialization succeeds. An empty JSON object (`{}`) confirms that initialization
completed with no recorded worker groups.

Each entry is keyed by TiKVWorkerGroup name. For example, a TiKV that has
stopped using `wg1` and may still use `wg2` can have this annotation value.

```json
{
  "wg1": {"uid": "u1", "generation": 3, "attached": false},
  "wg2": {"uid": "u2", "generation": 2, "attached": true}
}
```

After initialization, the controller marks new routes as attached before
publishing them in the ConfigMap. It keeps previous attachments until TiKV
confirms the configuration, then removes obsolete entries. An attached entry
blocks scale-in even if the TiKV spec no longer references the group.
For a group still referenced by TiKV, scaling to zero requires `attached: false`
with the group's current UID and generation. Disabling scale-to-zero or hot
reload clears the annotation.

While scale-in to zero waits for confirmation, the TiKVWorkerGroup reports
`Synced=False` with reason `WaitingForTiKVDetach`. The message includes the
total number of pending TiKV instances and up to ten names in sorted order.

## Upgrading

Before installing the new CRDs, remove unsupported keys from templates and
overlays in deployment manifests and live objects. Move custom labels and annotations under
reserved domains to a domain you control. Leave controller state on
instances, Pods and PVCs intact, especially during bootstrap or scale-in.

Each PVC overlay supports up to 512 annotations, matching the existing limit of
512 labels. Check both counts before upgrading.

With Kubernetes validation ratcheting enabled, an existing object can still
change replicas or other fields while the affected label or annotation map
stays unchanged. Editing that map requires removing all unsupported keys in it
in the same update. On clusters without ratcheting, clean up before upgrading
to avoid blocking unrelated writes.

Validation does not clean up existing objects. Controllers continue to copy
legacy labels and annotations to instances, Pods and PVCs. A reserved key in a Group's
Pod or PVC overlay can block creation of new instances when the API server validates
their overlays, even with ratcheting enabled.
