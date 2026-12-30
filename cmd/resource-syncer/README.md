# Resource Syncer

This binary is designed for syncing resources(secrets, configmap, etc...) of kubernetes into pods

## Secret access and upgrades

The syncer owns the `secrets` directory, each Secret directory and all files
inside, including the resource version marker. Directories use 0700 and files
use 0600. Run TiCDC and the syncer as the same UID (the syncer image uses
1000), or grant a dedicated group read access when the two containers must
use different UIDs.

For example, set the Pod security context's `runAsGroup` to 2000, use UID 1000
for the syncer and 1001 for TiCDC, and append `--secret-group=2000` to the
resource-syncer init container's args in the Pod overlay. The writer must be a
member of that group. This selects 0750 directories and 0640 files. Reserve
the group and volume for these containers. An fsGroup alone does not enable
group access. Ensure the writer can create directories on the volume.

Before rolling out the new image, check effective IDs and configure both
containers together in the Pod template. Use a fresh emptyDir per Pod.
For reused volumes, stop old writers and transfer ownership of the managed
tree to the syncer UID first. Reconciliation repairs modes even for unchanged
Secrets. Check the syncer startup probe and TiCDC credential access before
continuing the rollout.
