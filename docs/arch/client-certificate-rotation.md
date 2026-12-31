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
mismatched pair fails that handshake. Check the Secret name and key names in
the client error, correct the Secret and retry. No restart or cluster
registration is required.

By default, HTTP clients with TLS and keep-alive use a pool for 27 to 30
minutes. Set `--tls-transport-max-lifetime` to a positive duration to adjust
the upper bound. The flag overrides `TLS_TRANSPORT_MAX_LIFETIME`. The Operator
shortens each lifetime by up to 10% to stagger reconnects.
The first request after expiry uses a fresh pool and performs a new TLS
handshake. Requests already using the old pool can finish. Idle connections
close after 90 seconds by default. No background task opens connections.

For PD HTTPS clients, the Operator reports Events on the Cluster. After
the first response, transport failures produce a `PDConnectionFailed` Warning.
The first HTTP response on each replacement pool produces a
`PDTransportRotated` Normal Event regardless of the HTTP status code.
This confirms TLS connectivity. Kubernetes can combine repeated Events
or drop them under load. Check the last occurrence time and count.

This rotation does not cover PD etcd connections. Established connections
retain their negotiated identity until closed by the client, peer or network.
To verify a rotation, check the client certificate serial in server-side
TLS diagnostics on a fresh connection and monitor PD polling errors. For
urgent retirement, drain old connections at the server. Issuance, revocation
and enforcement are the responsibility of the configured PKI and servers.
Changing CA bundles or Secret names is outside this in-place renewal procedure.
