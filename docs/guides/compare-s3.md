---
page_title: "Compare Git and S3 state storage"
---

# Compare Git and S3 state storage

Keep the built-in [S3 backend](https://developer.hashicorp.com/terraform/language/backend/s3)
if you need the stable Terraform CLI. The Git provider uses the experimental
[state store interface](https://developer.hashicorp.com/terraform/plugin/framework/state-stores/implementation).
Terraform 1.17.3 stable rejects the block. The examples use
[1.17.0-alpha20260827](https://releases.hashicorp.com/terraform/1.17.0-alpha20260827/)
with `TF_ENABLE_PLUGGABLE_STATE_STORAGE=1`.

## Choose a storage model

| Operation | Built-in S3 backend | Git branch state store |
| --- | --- | --- |
| Select a state | A bucket and key identify the default workspace. Named workspaces use separate keys. | A remote and a dedicated branch identify one state. Each branch supports only `default`. |
| Start a new state | Terraform can initialize a missing workspace. | The first lock can create a branch. Set `require_existing = true` after provisioning or importing it. |
| Control access | AWS permissions apply to objects and prefixes. S3 supports server-side encryption with KMS. | Git permissions control repository access. Each reader needs an enrolled age identity. Branch names, recipients and commit history remain visible. |
| Acquire a lock | Enable `use_lockfile` for conditional creation of a separate lock object. | A conditional push commits the lock on the state branch. An unlocked client cannot write. A plan can add commits even with no resource changes. |
| Resolve contention | Terraform can retry a recognized lock conflict until the CLI timeout. | A conflicting lock can fail immediately on the tested alpha. Keep locking enabled and retry after the current operation finishes. |
| Recover a snapshot | HashiCorp recommends enabling S3 versioning. | Retain Git history and historical decryption keys. An older commit alone cannot restore infrastructure. There is no automated restore command. |
| Check an existing state | Check the object version and lock using AWS tools. | Run `doctor` for a read-only check. Compare the reported commit with the one you intended to use. |

## Plan a cutover

The [read-only S3 importer](import-s3.md) copies the current, reviewed
version of one default-workspace snapshot. It checks the native S3 lock
object. It cannot check DynamoDB locks, reserve the S3 source, copy object
history or keep the two stores synchronized. Pause all writers until
verification is complete.

Use separate private repositories when teams need different Git access.
Protect the branch against deletion and history rewrites while permitting
ordinary pushes. Keep an independent recovery identity. Test recovery
and measure plan time and repository growth with representative snapshots
before relying on a large state.

## Understand the locking difference

Terraform's [S3 client](https://github.com/hashicorp/terraform/blob/v1.17.0-alpha20260827/internal/backend/remote-state/s3/client.go#L352-L395)
can return a typed lock error. The [pluggable client](https://github.com/hashicorp/terraform/blob/v1.17.0-alpha20260827/internal/states/remote/remote_grpc.go#L122-L130)
returns provider diagnostics. Terraform's [retry loop](https://github.com/hashicorp/terraform/blob/v1.17.0-alpha20260827/internal/states/statemgr/locker.go#L75-L100)
requires a typed lock error. In a local contention test, the pinned CLI
reported the existing lock before `-lock-timeout=8s` elapsed.

The [framework contract](https://github.com/hashicorp/terraform-plugin-framework/blob/v1.19.0/statestore/statestore.go)
covers listing, deletion, locking, reading and writing. HashiCorp's
[filesystem test provider](https://github.com/hashicorp/terraform/blob/v1.17.0-alpha20260827/internal/provider-simple-v6/state_store_fs.go#L93-L111)
returns warnings for locking. The Git provider enforces exclusive writes
using the expected remote commit and lock ownership. This requires a
single authoritative Git remote with consistent reads.
