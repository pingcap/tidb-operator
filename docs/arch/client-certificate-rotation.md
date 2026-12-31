# Operator client certificate rotation

<!-- toc -->
<!-- /toc -->

Renew the client identity in the Secret named by
`Cluster.spec.security.tls.client.certKeyPair.name` in the cluster namespace.
The default name is `<cluster>-cluster-client-secret`. Publish `tls.crt`
and `tls.key` in one Secret update. Keep the issuing CA trusted by servers
throughout the rollout and leave server certificate verification enabled.

The Operator checks the pair at client creation. Each subsequent TLS handshake
that requests a client certificate reads both keys from the same Secret
snapshot. This includes cached PD HTTP clients and new PD etcd connections.
Reload takes effect at the next such handshake after the Kubernetes client
sees the update. There is no separate polling interval. An incomplete or
mismatched pair fails that handshake. Inspect `tls.crt` and `tls.key` in the
Secret named in the client error. Correct the Secret and retry. No restart
or cluster registration is required.

By default, HTTP clients with TLS and keep-alive use a pool for 27 to 30
minutes. Set `--tls-transport-max-lifetime` to a positive duration to adjust
the upper bound. The flag overrides `TLS_TRANSPORT_MAX_LIFETIME`. The Operator
shortens each lifetime by up to 10% to stagger reconnects.
The first request after expiry uses a fresh pool and performs a new TLS
handshake. Requests already using the old pool can finish. Idle connections
close after 90 seconds by default. No background task opens connections.

The Operator reports Cluster Events for HTTPS requests to PD, TiKV, TiFlash,
TiDB, TiCDC, TiProxy, TSO, Resource Manager, DM-Master and DM-Worker.
It tracks each Cluster UID, component and endpoint across reconciles.
The initial connection, repeated polling and pool changes using the same
certificate are silent. After a response, the first client identity load error,
certificate verification failure or TLS protocol error raises a `TLSFailed`
Warning. Another response re-arms failure reporting. TCP dial errors, EOF and
connection resets during pod restarts are ignored.
A response with a changed client leaf raises a `TLSRotated`
Normal Event with its SHA-256 fingerprint. Any HTTP status confirms connectivity.
The history is bounded and resets on Operator restart. Kubernetes may aggregate
or drop Events under load.

This rotation does not cover PD etcd connections. Established connections
retain their negotiated identity until closed by the client, peer or network.
To verify a rotation, check the client certificate serial in server-side
TLS diagnostics on a fresh connection and monitor PD polling errors. For
urgent retirement, drain old connections at the server. Issuance, revocation
and enforcement are the responsibility of the configured PKI and servers.
Changing CA bundles or Secret names is outside this in-place renewal procedure.
