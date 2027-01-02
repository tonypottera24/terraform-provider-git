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
| Control access | AWS permissions apply to objects and prefixes. | Git controls repository access. Encrypted state also requires an enrolled age identity. With plaintext state, every repository reader can read the snapshot and its history. |
| Choose encryption | `encrypt` controls a request for server-side encryption. Amazon S3 applies bucket defaults even when the option is off. | `encrypt` controls client-side age encryption. It defaults to `true`. Setting it to `false` stores plaintext in Git. |
| Acquire a lock | Enable `use_lockfile` for conditional creation of a separate lock object. | A conditional push commits the lock on the state branch. An unlocked client cannot write. A plan can add commits even with no resource changes. |
| Resolve contention | Terraform can retry a recognized lock conflict until the CLI timeout. | A conflicting lock can fail immediately on the tested alpha. Keep locking enabled and retry after the current operation finishes. |
| Recover a snapshot | HashiCorp recommends enabling S3 versioning. | Retain Git history and any historical decryption keys. An older commit alone cannot restore infrastructure. There is no automated restore command. |
| Check an existing state | Check the object version and lock using AWS tools. | Run `doctor` for a read-only check. Compare the reported commit with the one you intended to use. |

## What `encrypt` controls

Terraform's S3 client uses the setting when writing the
[state object](https://github.com/hashicorp/terraform/blob/v1.17.2/internal/backend/remote-state/s3/client.go#L216-L227)
and [lock object](https://github.com/hashicorp/terraform/blob/v1.17.2/internal/backend/remote-state/s3/client.go#L369-L380).
With `encrypt = false`, the client omits that request. Amazon S3 still
[encrypts new objects by default](https://docs.aws.amazon.com/AmazonS3/latest/userguide/UsingServerSideEncryption.html).
Check other S3-compatible services separately.

Git always transports state over SSH. By default the provider encrypts the
snapshot locally and publishes the public recipients alongside it. Lock
metadata and commit history remain visible. With `encrypt = false` the
snapshot itself is readable, including any secrets. Changing the setting
cannot convert a branch or remove plaintext from its history. See the
[version and setup requirements](../index.md#state-store-settings).

## Map the S3 settings

This inventory covers the 45 top-level attributes in the
[Terraform 1.17.2 S3 schema](https://github.com/hashicorp/terraform/blob/v1.17.2/internal/backend/remote-state/s3/backend.go#L56-L295),
including deprecated names. Nested objects count once. The comparison
covers normal state operations. The one-time importer uses the AWS SDK
separately and does not read the S3 backend block.

| S3 attributes | Corresponding Git behavior or limitation |
| --- | --- |
| `bucket`, `key` | Select a configured SSH `remote` and dedicated `branch`. |
| `workspace_key_prefix` | Only the default workspace is supported. Use separate branches for separate states. |
| `encrypt` | Same option name, different protection and defaults. See above. |
| `kms_key_id`, `sse_customer_key` | No KMS or customer-provided S3 key option. The encrypted format uses age recipients. |
| `use_lockfile`, `dynamodb_table` | Git locking is built in. Writes require lock ownership. No DynamoDB integration. |
| `acl`, `allowed_account_ids`, `forbidden_account_ids` | Set repository permissions at the Git host. No account allowlist or denylist. `require_existing` checks branch existence only. |
| `access_key`, `secret_key`, `token`, `profile`, `shared_config_files`, `shared_credentials_file`, `shared_credentials_files`, `assume_role`, `assume_role_with_web_identity` | Git uses the local SSH configuration. AWS credentials and roles do not apply. |
| `region`, `sts_region`, `endpoint`, `endpoints`, `iam_endpoint`, `sts_endpoint`, `dynamodb_endpoint`, `ec2_metadata_service_endpoint`, `ec2_metadata_service_endpoint_mode` | The Git remote selects the host. No AWS region or service endpoints. |
| `force_path_style`, `use_path_style`, `use_fips_endpoint`, `use_dualstack_endpoint` | These AWS endpoint and bucket addressing settings do not apply to SSH. |
| `custom_ca_bundle`, `http_proxy`, `https_proxy`, `no_proxy`, `insecure` | Configure host verification and network routing in SSH. No HTTP transport options. |
| `skip_credentials_validation`, `skip_requesting_account_id`, `skip_metadata_api_check`, `skip_region_validation`, `skip_s3_checksum` | AWS validation switches do not apply. Git operations check the branch format and expected remote commit. |
| `retry_mode`, `max_retries` | No configurable SDK retries. A failed conditional update cannot be retried against a different parent. |

## Plan a cutover

The pinned Terraform CLI attempts to write without a destination lock during
`state migrate` into Git. The provider rejects that write. A
[first `state push` to a new branch](cli-support.md#first-push-to-a-new-branch)
can succeed while changing the lineage and resetting the serial.

The [read-only S3 importer](import-s3.md) copies the current, reviewed
version of one default-workspace snapshot. It checks the native S3 lock
object. It cannot check DynamoDB locks, reserve the S3 source, copy object
history or keep the two stores synchronized. Pause all writers until
verification is complete.

Use separate private repositories when teams need different Git access.
Protect the branch against deletion and history rewrites while permitting
ordinary pushes. For encrypted state, keep an independent recovery identity.
Test recovery and measure plan time, Git traffic and repository growth
with representative snapshots. The [local benchmark](https://github.com/tonypottera24/terraform-provider-git/blob/main/benchmarks/state-size.md)
shows how these costs varied with payload size in both encryption modes.

## Understand the locking difference

On Terraform 1.17.0-alpha20260827, `plan` and `apply` can fail on the first
lock conflict even with `-lock-timeout=8s`. This affects both encrypted and
plaintext branches. A conflict leaves the owner's lock intact. Keep locking
enabled, wait for the owner to finish and run a fresh plan. Avoid concurrent
jobs that use the same repository and state branch.

Terraform's [retry loop](https://github.com/hashicorp/terraform/blob/v1.17.0-alpha20260827/internal/states/statemgr/locker.go#L75-L108)
requires a `LockError` with the current lock ID. The
[S3 client](https://github.com/hashicorp/terraform/blob/v1.17.0-alpha20260827/internal/backend/remote-state/s3/client.go#L352-L395)
can return that error. The [state store protocol](https://github.com/hashicorp/terraform-plugin-go/blob/v0.31.0/tfprotov6/state_store.go#L282-L307)
has no timeout field or separate signal for a lock conflict. The
[pluggable client](https://github.com/hashicorp/terraform/blob/v1.17.0-alpha20260827/internal/states/remote/remote_grpc.go#L122-L130)
returns a diagnostic error, so Terraform stops after one attempt. See
[the two-client tests](https://github.com/tonypottera24/terraform-provider-git/issues/8)
for the observed behavior across CLI versions.

The [framework contract](https://github.com/hashicorp/terraform-plugin-framework/blob/v1.19.0/statestore/statestore.go)
covers listing, deletion, locking, reading and writing. HashiCorp's
[filesystem test provider](https://github.com/hashicorp/terraform/blob/v1.17.0-alpha20260827/internal/provider-simple-v6/state_store_fs.go#L93-L111)
returns warnings for locking. The Git provider enforces exclusive writes
using the expected remote commit and lock ownership. This requires a
single authoritative Git remote with consistent reads.
