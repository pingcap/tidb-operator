# Graceful rolling maintenance for TiCDC

## Summary

TiDB Operator manages TiCDC upgrades and scale-in through a Kubernetes StatefulSet, which replaces or removes pods in reverse ordinal order. Without coordinated owner transfer and workload evacuation before pod termination, in-flight changefeed maintainers and table dispatchers are abruptly disrupted.

This proposal defines the single-pod idempotent maintenance protocol for TiCDC rolling upgrades and scale-in in TiDB Operator. It covers target-pod request routing through TiCDC's server-side owner/coordinator forwarding, resign-then-drain orchestration through a unified `DrainCapture` control path, transient-failure protection, and OpenAPI compatibility across classic (`tiflow`) and new-architecture (`ticdc`) TiCDC releases, including multi-Kubernetes (`across-k8s`) deployments.

## Motivation

Unlike imperative cluster tools such as TiUP—which can query cluster topology up front and defer restarting the TiCDC owner until last—Kubernetes StatefulSet reconciliation drives updates and scale-in strictly from highest ordinal to lowest ordinal. TiDB Operator must therefore evacuate whichever pod sits at the active ordinal, including the current owner/coordinator, wait for its replacement to become healthy and registered before moving to the next ordinal, and handle transient owner-transition windows as well as version differences across TiCDC releases.

### Goals

- Evacuate ownership and all table/maintainer workloads from a TiCDC pod before StatefulSet partition advancement or scale-in deletion.
- Wait until a previously replaced TiCDC pod is both Kubernetes-Ready and registered in `tc.Status.TiCDC.Captures` with a non-empty capture ID before maintaining the next ordinal.
- Route control-plane maintenance API calls through the target pod's deterministic local URL, letting TiCDC's server-side forwarding reach the active owner/coordinator (whether local or in another Kubernetes cluster) instead of trusting `/api/v1/captures` response URLs or maintaining separate cluster-wide owner discovery.
- Distinguish transient failures (`5xx`, `503`, empty capture list, transient single-capture view when multiple ready captures exist) from genuine skip conditions (`404`, `401`/`403` when TiCDC BasicAuth is enabled, true single-node or single-ready-capture cluster, timeout).
- Support both classic TiCDC (`tiflow`) and new-architecture TiCDC (`ticdc`) across versions, degrading naturally to direct restart when drain is unsupported.

### Non-Goals

- Changing Kubernetes StatefulSet reverse-ordinal update or scale-in ordering.
- Altering existing cross-version upgrade gating in `isTiCDCPodSupportGracefulUpgrade` (`< v6.3.0` and cross-two-major-version checks).
- Changing TiCDC's internal table or maintainer scheduling mechanics.
- Introducing new user-facing CRD fields.

## Proposal

### User Stories

#### Story 1: rolling upgrade or restart of a multi-replica TiCDC cluster

A user updates the configuration or version of a 2-replica TiCDC cluster (`ticdc-0` and `ticdc-1`), where `ticdc-0` is initially the owner. TiDB Operator processes `ordinal = 1` first: it sends `GET /api/v1/captures` to `ticdc-1` (forwarded to `ticdc-0` by TiCDC), confirms `ticdc-1` is not owner, sends `PUT /api/v1/captures/drain` for `ticdc-1` to `ticdc-1` (forwarded to `ticdc-0`), and waits until `current_table_count` reaches `0`. It then advances the StatefulSet partition to `1` to recreate `ticdc-1` while leaving `ticdc-0`'s ownership undisturbed.

Once `ticdc-1` is recreated, Kubernetes-Ready, and present in `tc.Status.TiCDC.Captures` with `Ready == true` and a non-empty capture ID, TiDB Operator moves to `ordinal = 0`: it queries `ticdc-0`, observes `ticdc-0` is the owner, sends `POST /api/v1/owner/resign` directly to `ticdc-0`, requeues until `GET /api/v1/captures` shows `ticdc-1` has assumed ownership, drains `ticdc-0` via `ticdc-0` (forwarded to `ticdc-1`) until `current_table_count == 0`, and finally advances the partition to `0`.

In an `across-k8s` deployment where `ticdc-0` in cluster 2 is maintained while the active owner resides in cluster 1, the operator in cluster 2 sends `GET /api/v1/captures` and `PUT /api/v1/captures/drain` to its local `ticdc-0` pod, and TiCDC forwards those requests over the shared cluster mesh to the owner in cluster 1 without requiring cluster 2's status cache to know remote pod names or cluster domains.

#### Story 2: scaling in a TiCDC cluster

A user scales a 2-replica TiCDC cluster down to `spec.ticdc.replicas: 1`. Before decrementing the StatefulSet replicas and marking PVCs for deferred deletion, `ticdcScaler.ScaleIn` calls `gracefulDrainTiCDC` for `ticdc-1`. Because both `ticdc-0` and `ticdc-1` are still ready with non-empty capture IDs in `tc.Status.TiCDC.Captures`, `expectsMultipleCaptures(tc)` returns `true`, ensuring `ticdc-1` cannot skip drain if the owner's node list briefly shows only one capture. After resign (if `ticdc-1` was owner) and drain complete (`current_table_count == 0`), `ScaleIn` shrinks the StatefulSet to 1 replica.

#### Story 3: single-node cluster or unsupported TiCDC version

A user maintains a single-node TiCDC cluster (`spec.ticdc.replicas: 1` with no extra running captures) or an older TiCDC version that does not support graceful drain. On a true single-node cluster, `DrainCapture` observes one capture with `expectsMultipleCaptures(tc) == false` and returns `current_table_count = 0, retry = false`. On `tiflow < v6.2.0`, cross-version upgrade gating skips graceful shutdown for versions `< v6.3.0`, and `404 Not Found` responses from `/api/v1/captures`, `/api/v1/owner/resign`, or `/api/v1/captures/drain` skip gracefully. On `ticdc` releases with a no-op drain stub, `PUT /api/v1/captures/drain` returns `HTTP 202` with `current_table_count: 0`, proceeding immediately to restart.

### Risks and Mitigations

- **Drain API returns `HTTP 202 Accepted` across all TiCDC versions**: Both `tiflow` and `ticdc` return `202 Accepted` from `PUT /api/v1/captures/drain`. Accept both `http.StatusOK` (`200`) and `http.StatusAccepted` (`202`), decode JSON `{"current_table_count": ...}` into a `*int`, and fail/requeue if the field is missing, `null`, or negative.
- **Transient single-capture response during multi-replica rollout**: A newly restarted peer pod can pass `/status` readiness before the owner's coordinator node manager finishes syncing etcd members, causing `GET /api/v1/captures` to briefly return a single capture. Guard the `len(captures) == 1` skip with `expectsMultipleCaptures(tc)`, which counts entries in `tc.Status.TiCDC.Captures` with `Ready == true && ID != ""` and returns `true` when more than one is ready. Healthy multi-replica clusters retry instead of skipping drain, while degraded clusters with a `Pending`/`CrashLoopBackOff` peer do not stall for `gracefulShutdownTimeout`. (In `across-k8s` topologies where each Kubernetes cluster runs 1 replica, local status tracks at most 1 capture, so `expectsMultipleCaptures` remains `false`.)
- **Authentication mismatch (`security.client-user-required = true`)**: TiDB Operator's HTTP client (`pkg/controller/http_client.go`) configures mTLS only and does not support HTTP BasicAuth. On TiCDC clusters that enforce BasicAuth on OpenAPI endpoints, `GET /api/v1/captures`, `POST /api/v1/owner/resign`, and `PUT /api/v1/captures/drain` return `HTTP 401` (or `403`). Rather than stalling for `gracefulShutdownTimeout` per pod, log a warning and skip graceful drain on `401`/`403`.
- **Transient `500`, `503`, or empty responses immediately after owner resignation**: Forwarded requests to a newly elected owner may fail with `500` (for example, temporary DNS propagation delays in Kubernetes) or `503` while bootstrapping. Never interpret HTTP errors or empty capture arrays (`200 []`) as a single-node cluster; return an error or `retry = true` to requeue, bounded by `gracefulShutdownTimeout`.
- **Narrow resign race across ownership transfer**: TiCDC's `/api/v1/owner/resign` endpoint forwards to the active owner without an expected owner ID precondition. Addressing the target pod URL minimizes extra hops when the target is owner, yet a narrow TOCTOU window remains if ownership changes between `GET /api/v1/captures` and `POST /api/v1/owner/resign`; this self-heals on subsequent reconciliations (eliminating it completely requires a server-side expected-owner-ID check on `/api/v1/owner/resign`).

## Design Details

### TiCDC HTTP API

TiDB Operator interacts with four TiCDC HTTP endpoints:

1. **`GET /status`** (handled locally by each TiCDC node, no owner forwarding):
   - Response (`200 OK`): JSON `{"id": "...", "version": "...", "is_owner": bool}`.
   - Used by `GetStatus` for pod status sync (`syncTiCDCStatus`) and upgrade version gating (`isTiCDCPodSupportGracefulUpgrade`). Note that `/status` reflects node-local state and can become ready slightly earlier than the coordinator's cluster capture list.
2. **`GET /api/v1/captures`** (addressed to target pod, forwarded to owner/coordinator by TiCDC):
   - Response (`200 OK`): JSON array `[{"id": "...", "address": "...", "is_owner": bool}]`.
   - `404 Not Found`: API unsupported; returns `captures = nil, retry = false, err = nil` so callers skip graceful maintenance.
   - `401 Unauthorized` / `403 Forbidden`: BasicAuth is unsupported by TiDB Operator; logs a warning and returns `captures = nil, retry = false, err = nil` to skip graceful drain.
   - `503 Service Unavailable` or `200 OK` with empty list `[]`: transient unavailability; returns `retry = true`.
   - `500 Internal Server Error`, `400 Bad Request`, invalid JSON, or missing capture identity: returns an error (including a truncated response body snippet up to 512 bytes for unexpected HTTP statuses) so the controller requeues with backoff.
3. **`POST /api/v1/owner/resign`** (addressed to target pod, protected by owner/coordinator forwarding middleware in both `tiflow` and `ticdc`):
   - Response: `202 Accepted` across `tiflow` and `ticdc` (`200 OK` also accepted). Returns `retry = true` to confirm ownership transfer in a subsequent reconciliation.
   - `404 Not Found`: skips graceful maintenance (`retry = false, err = nil`).
   - `401 Unauthorized` / `403 Forbidden`: logs a warning and skips graceful drain (`retry = false, err = nil`).
   - `503 Service Unavailable`: retries (`retry = true, err = nil`). Other HTTP status codes return an error with a truncated body snippet (up to 512 bytes).
4. **`PUT /api/v1/captures/drain`** (addressed to target pod, forwarded to owner/coordinator by TiCDC):
   - Request body: `{"capture_id": "<target-id>"}`.
   - Response (`202 Accepted`, with `200 OK` also accepted): JSON `{"current_table_count": N}` (`N >= 0`). `current_table_count` is serialized even when `0`.
   - `404 Not Found`: skips graceful maintenance (`0, false, nil`).
   - `401 Unauthorized` / `403 Forbidden`: logs a warning and skips graceful drain (`0, false, nil`).
   - `503 Service Unavailable`: retries (`0, true, nil`).
   - `400 Bad Request` (e.g. target is owner, capture unknown, or single alive capture in `tiflow`) or `500 Internal Server Error` (e.g. forwarding failure or coordinator unavailable in `ticdc`): returns an error (with a truncated body snippet up to 512 bytes) so the controller retries until ownership/cluster state stabilizes or times out.

### Version compatibility matrix

#### Full drain support

- `tiflow >= v6.2.0` (`v6.3.0+` for cross-version upgrades).
- `ticdc >= v8.5.7` (`release-8.5` line) and `ticdc >= v26.9.0` (`master` line).

#### No-op drain endpoint (degrades to direct restart)

- `ticdc v8.5.4–v8.5.6` and `ticdc v26.3.1–v26.3.7`: register `PUT /api/v1/captures/drain` returning `202 Accepted` with `current_table_count: 0` (returning `10` every tenth call as a counter stub, so a single retry always yields `0`).

#### Unsupported drain endpoint (degrades to direct restart)

- `tiflow < v6.2.0`: returns `HTTP 404 Not Found` on v1 drain/captures endpoints and skips directly to restart.
- Cross-version upgrades where the running pod is `< v6.3.0` or where the target version spans two major versions from the pod version: `isTiCDCPodSupportGracefulUpgrade` bypasses graceful shutdown directly.

### Reconcile flow

#### Upgrade readiness gate

In `ticdcUpgrader.Upgrade` (`pkg/manager/member/ticdc_upgrader.go`):

1. Inspect StatefulSet pods in reverse ordinal order.
2. For any pod already on the update revision, require both `k8s.IsPodReady(pod)` and `capture, exist := tc.Status.TiCDC.Captures[podName]; exist && capture.Ready && capture.ID != ""` before proceeding to any lower ordinal.
3. For the target pod still on the old revision:
   - Check `isTiCDCPodSupportGracefulUpgrade`. If unsupported or timed out, immediately advance the StatefulSet partition to `ordinal`.
   - Call `gracefulDrainTiCDC`. Only when it returns `nil` does `Upgrade` advance the StatefulSet partition to `ordinal`. Never call resign on the next pod ahead of time.

#### Single-pod resign and drain

`gracefulDrainTiCDC` (`pkg/manager/member/ticdc_scaler.go`) coordinates pod evacuation:

1. Check `checkTiCDCGracefulShutdownTimeout`: initialize `tidb.pingcap.com/ticdc-graceful-shutdown-begin-time` on the pod if unset; if `time.Now()` exceeds `beginTime + tc.TiCDCGracefulShutdownTimeout()`, return `nil` immediately to proceed with pod replacement or deletion.
2. Call `cdcCtl.DrainCapture(tc, ordinal)`:
   - Build the deterministic local target pod URL via `baseURL := c.getBaseURL(tc, ordinal)`.
   - Fetch `captures` once via `GET <baseURL>/api/v1/captures` (forwarded to the active owner/coordinator by TiCDC if the target pod is non-owner). Return requeue on `retry == true` or error; return `0, false, nil` when `len(captures) == 0` (`404` unsupported or `401`/`403` authentication mismatch).
   - If `len(captures) == 1`: return `0, true, nil` when `expectsMultipleCaptures(tc)` is `true`, otherwise `0, false, nil` (true single-node cluster).
   - Look up `this` (target `ordinal`) and `owner` in `captures`. If either is missing, return an error.
   - If `owner.ID == this.ID`: send `POST <baseURL>/api/v1/owner/resign` and return `0, true, nil` (or `0, false, nil` on `404`) so the next reconciliation confirms the new owner before draining. Note that because TiCDC forwards `/api/v1/owner/resign` without an owner ID precondition, a narrow TOCTOU transfer between `getCaptures` and the POST can resign the new owner and self-heal on subsequent reconciliations.
   - Otherwise, send `PUT <baseURL>/api/v1/captures/drain` with `{"capture_id": this.ID}`, accepting `200` and `202`, and return `*resp.CurrentTableCount, false, nil`.
3. Requeue with `controller.RequeueErrorf` whenever `DrainCapture` returns `retry == true` or `tableCount != 0`; proceed once `tableCount == 0` and `retry == false`.

### Controller API

`TiCDCControlInterface` exposes two methods for maintenance and upgrade checks (`pkg/controller/ticdc_control.go`):

```go
type TiCDCControlInterface interface {
	GetStatus(tc *v1alpha1.TidbCluster, ordinal int32) (*CaptureStatus, error)
	DrainCapture(tc *v1alpha1.TidbCluster, ordinal int32) (tableCount int, retry bool, err error)
}
```

`defaultTiCDCControl` implements both using the cluster TLS-aware HTTP client and deterministic pod URLs (`<pod>.<peer-service>.<namespace>[.svc.<clusterDomain>]:8301`). `FakeTiCDCControl` provides injectable `GetStatusFn` and `DrainCaptureFn` hooks for unit tests.

### Test Plan

#### Unit tests

- `pkg/controller/ticdc_control_test.go`:
  - `DrainCapture` routes `GET /api/v1/captures`, `POST /api/v1/owner/resign`, and `PUT /api/v1/captures/drain` to the deterministic target pod URL (`<pod>.<peer-service>...:8301`), tolerating stale `Status.TiCDC.Captures` owner flags, ignoring `AdvertiseAddr` from API payloads, and supporting `across-k8s` clusters whose active owner lives on a different Kubernetes cluster domain.
  - `DrainCapture` accepts both `202 Accepted` and `200 OK` from `/api/v1/captures/drain`, executes a single `GET /api/v1/captures` call per reconciliation, sends `POST /api/v1/owner/resign` when target pod is owner (retrying on `202`/`503`, skipping on `404`, failing on `500`), and blocks advancement on invalid `captures`/`drain` responses (`500`, `400`, invalid JSON, empty `[]`, `null`, missing/negative `current_table_count`).
  - Single-capture responses skip when `expectsMultipleCaptures(tc)` is `false` (including degraded multi-replica clusters whose peer capture is unready or missing an ID) and retry when more than one capture in `tc.Status.TiCDC.Captures` is ready with a non-empty ID.
  - `HTTP 401` and `403` responses on `captures`, `resign`, and `drain` skip graceful drain; unexpected HTTP error statuses include a truncated response body snippet (up to 512 bytes).
- `pkg/manager/member/ticdc_scaler_test.go`:
  - `gracefulDrainTiCDC` retries on `DrainCapture` `retry == true` or `tableCount > 0`, completes on `tableCount == 0`, and bypasses on timeout or malformed timeout annotations.
- `pkg/manager/member/ticdc_upgrader_test.go`:
  - Rolling upgrades across initial owner ordinals (`0` and `1`) never resign the next pod early, wait for both pod readiness and non-empty `Status.TiCDC.Captures[podName].ID`, and recover cleanly from `HTTP 500` on `GET /api/v1/captures`.

#### Integration or manual tests

1. Deploy a multi-replica TiCDC cluster (covering both `tiflow` and `ticdc` releases) with active changefeeds under steady upstream write load.
2. Trigger a TiCDC rolling upgrade or config reload. Verify each non-owner pod drains before pod deletion, owner pods resign first and drain on the subsequent reconciliation, no pod stalls waiting for graceful shutdown timeout unless genuinely stuck, and replication lag remains flat.
3. Repeat with TiCDC scale-in (including 2-to-1 scale-in) and with single-node / unsupported `< v6.2.0` clusters to verify expected skip behavior.

## Drawbacks

- Reverse-ordinal StatefulSet maintenance can trigger one extra owner transfer compared to TiUP whenever the owner is upgraded prior to the final ordinal pod.
- When `expectsMultipleCaptures(tc)` is `true` (two or more ready captures in `tc.Status.TiCDC.Captures`) while a peer capture has just become unreachable before status refreshes, draining a surviving pod retries until status updates or `gracefulShutdownTimeout` elapses before proceeding.

## Alternatives

### Gate maintenance with `GET /api/v1/health`

In new-architecture `ticdc`, `/api/v1/health` only checks coordinator process liveness (`CaptureAlive`), omitting coordinator bootstrap and scheduler readiness that `co.DrainNode` already enforces. In classic `tiflow` (`release-6.5`–`8.5`), `version.CheckTiCDCVersion` allows up to 2 valid semantic versions within `[MinTiCDCVersion, MaxTiCDCVersion)` to support standard rolling upgrades, and fails only when 3 or more versions coexist, versions fall outside the supported range, or non-standard/dev version tags fail semver parsing. While classic `tiflow`'s `ownerImpl.Tick()` runs `o.handleJobs()` before `clusterVersionConsistent(o.captures)` and before `o.changefeeds` is populated—meaning `PUT /api/v1/captures/drain` can return `202 {"current_table_count": 0}` in the rare case where `clusterVersionConsistent` fails (whereas `IsHealthy` previously caught `!o.changefeedTicked` and `!o.clusterVersionConsistent`)—standard 2-version rolling upgrades remain protected because both `GET /api/v1/captures` and drain go through `ownerJobQueue` and `schedulerv3` returns `1` while uninitialized. Relying directly on `GET /api/v1/captures` and `PUT /api/v1/captures/drain` (`503`, error codes, and `current_table_count`) avoids false stalls on non-standard dev version tags and keeps one protocol across both `tiflow` and `ticdc`.

### Client-side owner discovery via `/status`

Probing `/status` across `tc.Status.TiCDC.Captures` ordinals works only when all cluster captures belong to the local Kubernetes StatefulSet and share the local `spec.clusterDomain`. In an `across-k8s` multi-cluster topology, `tc.Status.TiCDC.Captures` records only pods in the local cluster, so whenever the active owner sits in another Kubernetes cluster, local `/status` discovery fails with `owner not found` until `gracefulShutdownTimeout` expires. Serial `/status` probing can also stall reconciliation for up to `N * 5s` when multiple peer pods are temporarily unreachable. Relying on TiCDC's built-in forwarding middleware via the local target pod URL handles both single-cluster and `across-k8s` deployments uniformly without extra `/status` fan-out or trusting arbitrary `AdvertiseAddr` values from API responses.

### Keep separate `ResignOwner` and `DrainCapture` methods on `TiCDCControlInterface`

Calling `ResignOwner` and `DrainCapture` separately within `gracefulDrainTiCDC` runs `GET /api/v1/captures` twice per reconciliation. Merging both phases into one `DrainCapture` pass halves control-plane API queries without adding mutable cross-call caches inside `defaultTiCDCControl`.

### Migrate maintenance calls to TiCDC OpenAPI v2

OpenAPI v2 targets newer TiCDC builds and diverges from pre-`v6.3` / `v6.2` `tiflow` endpoints. Reusing OpenAPI v1 while accepting `202 Accepted` covers both `tiflow` and `ticdc` uniformly through a single code path.
