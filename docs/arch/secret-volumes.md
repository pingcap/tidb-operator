# TLS and JWKS Secret volumes

<!-- toc -->
<!-- /toc -->

Each generated volume projects the required keys below under their original
file names at the configured mount directory. Other keys can be absent and
are never projected by these volumes. A certificate pair means `tls.crt`
and `tls.key`. A CA bundle means `ca.crt`.

| Consumer | Required keys |
| --- | --- |
| Cluster TLS on component Pods | CA bundle and certificate pair |
| TiDB MySQL, TiProxy MySQL and HTTP listeners | Certificate pair, plus CA bundle unless client authentication is `NoClientCert` |
| TiProxy backend with peer verification | CA bundle, plus certificate pair for mutual TLS |
| TiProxy backend with verification disabled | Certificate pair for mutual TLS, otherwise no volume |
| TiDB session token signing | Certificate pair |
| TiDB token authentication | `tidb_auth_token_jwks.json` |
| BR client jobs, TiBR and TiBRGC with TLS | CA bundle and certificate pair |

For separate CA and identity Secrets, place the CA bundle in the CA Secret
and the pair in the identity Secret. A single combined Secret also works.
Kubernetes prevents the container from starting if a required key is missing.
Check the Pod's `FailedMount` events for the missing key and volume, then
correct the referenced Secret. Avoid printing Secret data during diagnosis.

Before upgrading, move any extra files used by custom containers into their
own explicitly mapped volumes. Check mount paths and the required keys before
rolling Pods. Existing Pods keep their original mounts until replaced.
The generated mounts use directories without `subPath` so kubelet can refresh
files after Secret rotation. Application reload behavior depends on the
component. Verify the new certificate or JWKS is active before retiring the old one.
