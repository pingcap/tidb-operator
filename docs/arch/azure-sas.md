# Azure Blob SAS credentials for BR

<!-- toc -->
- [BR image prerequisite](#br-image-prerequisite)
- [Configure a backup or restore](#configure-a-backup-or-restore)
- [Migration and rotation](#migration-and-rotation)
<!-- /toc -->

## BR image prerequisite

The reference mode requires both an updated backup manager and a BR binary
that supports `--azblob.enable-sas-env` and resolves `sas-token-env` separately
for each storage URL. Stock BR at the revision below lacks this interface.
Use the [companion patch](br-azure-sas.patch) with the exact TiDB revision
shown here. Run these commands from the root of a clean TiDB checkout with
`OPERATOR` set to the absolute path of this Operator checkout.

```sh
git switch --detach 0ed06d820b4ab731f2ef5f2ad289b92e0f237887
git apply --unidiff-zero "$OPERATOR/docs/arch/br-azure-sas.patch"
CGO_ENABLED=0 go test ./pkg/objstore -run TestAzureSASFromEnv
CGO_ENABLED=0 go build -o br-bin ./br/cmd/br
./br-bin restore point --help | grep azblob.enable-sas-env
```

Package the binary at `/br` in a compatible BR tool image with a shell and
`cp`. Set `spec.toolImage` to the tagged image. Verify compatibility with
your TiDB version before deployment. An older binary fails on the new flag.
No fallback puts the token in the URL or process arguments.

## Configure a backup or restore

Create a Secret in the Backup or Restore namespace using a protected file
containing only the SAS token. Avoid trailing newlines.

```sh
kubectl create secret generic log-auth --from-file=AZURE_STORAGE_SAS_TOKEN=/secure/log-token
```

For snapshot backup or restore, use the following fields under `spec`.

```yaml
azblob:
  storageAccount: account
  container: backups
  prefix: weekly
  sasTokenSecretName: log-auth
```

For point-in-time recovery, use `spec.azblob` for logs. Configure the
snapshot independently under `spec.pitrFullBackupStorageProvider.azblob`
with its own account, container, prefix and `sasTokenSecretName` (for example
`full-auth`). Each Secret uses the same key. The Job uses required
`secretKeyRef` entries for `BR_AZURE_SAS_TOKEN` and, for PITR with a full
backup reference, `BR_AZURE_FULL_BACKUP_SAS_TOKEN`. Do not override these
variables in `spec.env`. Only the manager container and its child processes
need these values. Restrict access to Pod exec and diagnostics accordingly.

## Migration and rotation

Set `storageAccount` explicitly. Do not combine `sasTokenSecretName` with
`secretName` or the deprecated inline `sasToken` on the same storage provider.
The existing inline mode still exposes tokens in specs and arguments. Upgrade
CRDs, the Operator and the manager before creating new objects with the
compatible tool image. Remove legacy credentials from annotations, saved
manifests and BR options. Rotate any previously exposed credentials.

A missing Secret or key prevents Pod startup. Check Pod events and correct the
Secret. An empty token fails authentication setup. New Pods read the current
Secret at startup. Running processes retain their original environment.
Allow in-flight jobs to finish before revoking old tokens or stop and recreate
them with new credentials. For long-running log backups, follow BR's log task
stop and restart procedure and verify checkpoint continuity before revocation.
