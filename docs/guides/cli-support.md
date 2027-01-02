---
page_title: "Terraform CLI support"
---

# Terraform CLI support

Use Terraform `1.17.0-alpha20260827` with
`TF_ENABLE_PLUGGABLE_STATE_STORAGE=1`. The command tables cover Linux amd64,
the `default` workspace and both storage modes (default age encryption and
`encrypt = false`). A pass covers only the operation and flags shown.

**Keep locking enabled.** A write with `-lock=false` can leave real resources
ahead of the saved state. **Do not use native migration to populate a new
Git branch** on this Terraform build.

## Test scope

The [CLI tests](https://github.com/tonypottera24/terraform-provider-git/blob/main/native_cli_test.go)
use disposable Git repositories and `terraform_data`. They check successful
operations and verify that rejected writes leave the snapshot intact.
For example, a passing migration test can confirm that Terraform **cannot**
write to an unlocked destination.

- **Published package.** The [alpha.8 Linux amd64 job](https://github.com/tonypottera24/terraform-provider-git/actions/runs/53291257909/job/165036177950)
  ran the full CLI suite with the verified ZIP. The other five jobs in the
  [six-platform run](https://github.com/tonypottera24/terraform-provider-git/actions/runs/53291257909)
  tested native key storage and encrypted Git updates.
- **Source builds.** Pull requests and pushes to `main` build the provider
  from source. The new backup and query tests passed locally with both a
  source build and the [published alpha.8 ZIP](https://github.com/tonypottera24/terraform-provider-git/releases/tag/v0.1.0-alpha.8).
- **Earlier manual checks.** During the [alpha.5 checks](https://github.com/tonypottera24/terraform-provider-git/issues/16),
  changing the provider pin with `init -upgrade` failed. The
  [two-client drill](https://github.com/tonypottera24/terraform-provider-git/issues/8#issuecomment-8294153078)
  measured how long the CLI waited for a lock.

## Initialization and migration

| Command | Result | Scope |
| --- | --- | --- |
| `init`, `init -reconfigure` | Pass | Initialize a fresh checkout or reuse the same branch. Reconfiguring alone does not copy state. |
| `init -migrate-state` | Limited | Succeeds with unchanged settings. Changing branches requires a separate migration or reconfiguration. |
| `init -upgrade` | Limited | Works with the existing pin. Changing the state provider version directs you to `state migrate -upgrade`. |
| `state migrate` from Git to local | Pass | Copies the snapshot, including lineage and serial. Stop writers first. The source was read without a Git lock and the local copy is plaintext. |
| `state migrate` from local or another Git branch into new Git state | Blocked | The CLI attempts a write without acquiring the destination lock. The provider rejects it. The source stays intact and the destination branch is absent. [Issue #17](https://github.com/tonypottera24/terraform-provider-git/issues/17) |
| `state migrate -upgrade` | Limited | Upgrading from alpha.7 to alpha.8 on the same branch preserves the snapshot. Copying into a new Git branch hits the same lock failure. |

For a one-time S3 copy, see [Import state from S3](import-s3.md).

### Upgrade from alpha.7 on the same branch

Alpha.8 keeps the state format and branch naming rules from alpha.7.
If you still use alpha.6, [check your branch name](provider-support.md#check-branch-names-before-upgrading)
and see the [alpha.7 guide](https://github.com/tonypottera24/terraform-provider-git/blob/v0.1.0-alpha.7/docs/guides/cli-support.md#upgrade-from-alpha6-on-the-same-branch).
Removing a leading `refs/` can select a different state.

The [direct installation check](https://github.com/tonypottera24/terraform-provider-git/actions/runs/53291257909/job/165035993764)
compared a clean Linux amd64 installation with the signed alpha.8 ZIP.
The [upgrade test](https://github.com/tonypottera24/terraform-provider-git/blob/main/upgrade_linux_test.go)
installed alpha.7 and alpha.8 directly from the Registry. It verified that
the Git tip, snapshot and other provider selections and checksums stayed
unchanged. After a clean plan, it checked lock contention and confirmed that
a second checkout saw the next update with the same lineage and resource IDs.

Pause all writers. Record the remote tip and protect the output of
`terraform state pull` as plaintext. Keep the same SSH remote, branch,
encryption mode and recipients throughout the upgrade.

1. Save a copy of your existing `.terraform.lock.hcl`. Leave the original
   in place. In an empty directory such as `../alpha8`, create `main.tf`
   with only the [alpha.8 provider requirement](../index.md#install-the-provider).
   Run `terraform init` there and review the new dependency lock file.
2. Return to the original root and change the Git provider version pin
   to `0.1.0-alpha.8`. Add `from.tfmigrate.hcl` describing the existing
   alpha.7 store. This example uses the default remote and encryption.
   Match your actual settings, including `encrypt = false` for a plaintext
   branch.

   ```hcl
   state_store_provider {
     git = {
       source  = "tonypottera24/git"
       version = "0.1.0-alpha.7"
     }
   }
   from {
     state_store "git_branch" {
       provider "git" {}
       branch = "state/demo"
     }
   }
   ```

3. From the original root, supply the old and new dependency lock files.
   Adjust the destination path if you chose another directory.

   ```sh
   terraform state migrate -upgrade -input=false \
     -source-provider-lock-file=.terraform.lock.hcl \
     -destination-provider-lock-file=../alpha8/.terraform.lock.hcl
   ```

4. Verify that the tip is unchanged and the resulting lock file selects
   alpha.8. Compare the versions and checksums of other providers with your
   saved lock file. Remove `from.tfmigrate.hcl`, run `terraform init` and
   repeat the comparison. Investigate unexpected changes before applying.
5. Compare `terraform state pull` with the original snapshot and run
   `terraform plan -detailed-exitcode`. In an unchanged environment,
   expect exit code 0. The plan adds lock and unlock commits.
   Investigate any unexpected difference before resuming writers.
   Commit the reviewed version pin and dependency lock file together.

## Plans and resource changes

| Command | Result | Scope |
| --- | --- | --- |
| `plan`, `apply` | Pass | Direct apply, saved plan, no-change plan and stale plan rejection after a state edit. |
| `plan -target`, `plan -replace`, `plan -destroy` | Pass | Plan creation only. Inspect proposed replacements and deletions before applying. |
| `plan -refresh-only`, `apply -refresh-only`, `refresh` | Pass | The no-drift fixture preserved the snapshot. |
| `import`, `taint`, `untaint`, `destroy` | Pass | A second checkout saw the recovered ID, taint changes and final empty state. Import stopped on a held lock or an occupied address. |
| `plan -lock-timeout`, `apply -lock-timeout` | Limited | A busy lock can fail immediately. The holder keeps its lock. [Issue #8](https://github.com/tonypottera24/terraform-provider-git/issues/8) |
| `plan -lock=false`, `apply -lock=false` | Unsafe for writes | An unlocked plan can read. An unlocked apply created test resources, failed to persist and left a local `errored.tfstate`. Secure that file and reconcile actual resources before retrying. |
| `force-unlock` | Pass | A matching ID clears an abandoned lock. Wrong and stale IDs leave the current lock intact. Confirm the holder has stopped first. |

### If SSH disconnects during apply

Check the remote history before retrying. A lost response can mean that
Git has already saved the new state. If Terraform reports a save failure,
pause other writers and secure any local `errored.tfstate`. **This file
contains plaintext even when the Git branch uses encryption.** Compare
the remote snapshot, the recovery file and the actual resources before
deciding how to reconcile them.

The [OpenSSH tests](https://github.com/tonypottera24/terraform-provider-git/blob/main/openssh_linux_test.go)
interrupted the state push during a locked, in-place update with the
alpha.8 package and a source build. Both storage modes behaved the same.

| Simulated failure | Result |
| --- | --- |
| SSH disconnected and Git rejected the pending update | The apply failed. Git retained the previous snapshot. Terraform saved the new value and higher serial in `errored.tfstate`. |
| SSH disconnected after Git updated the branch but before the client received confirmation | The provider confirmed the proposed commit by reading the remote tip. The apply succeeded with one state update. A second checkout read the new value and produced a clean plan. |

Both tests allowed immediate reconnection and the lock was released.

#### If the writer cannot reconnect

When SSH remained unavailable until Terraform exited, **both applies
failed**, including the one that saved the update in Git. Both left a lock
and a local `errored.tfstate` with the new value. The error identified the
proposed Git commit. [The lock ID was missing from the CLI output](https://github.com/tonypottera24/terraform-provider-git/issues/63).

Keep writers paused. Once connectivity returns, use a protected second
checkout with the same remote, branch and storage settings. Fetching a
plaintext branch stores its state history in the local Git object database.

1. Fetch the exact state branch and record its tip. For example, run
   `git fetch --no-tags origin refs/heads/state/demo` and then
   `git rev-parse --verify FETCH_HEAD`. Substitute your remote and branch.
2. Compare the proposed commit ID with the tip and its history. If the
   commit is present, Git accepted the write. Check for later changes.
   If the branch still points to the failed writer's lock acquisition
   and the snapshot matches the pre-apply state, Git retained the old
   snapshot. A missing local commit alone cannot establish rejection.
3. Compare the lineage, serial, resource IDs and values in the remote
   snapshot and recovery file with the actual resources. In the committed
   case the two snapshots agreed. In the rejected case only the recovery
   file contained the change. Stop if you cannot account for a difference.
4. Confirm that your writer stopped and that the current `terraform.tflock`
   belongs to that operation. Check the lock ID against the writer's lock
   acquisition commit. Only then use [`terraform force-unlock LOCK_ID`](https://developer.hashicorp.com/terraform/language/state/locking#force-unlock)
   on your abandoned lock. Never substitute a commit ID for the lock ID.
5. Verify that unlocking removed only the lock. Review a fresh plan against
   the reconciled state before resuming writers. Unlocking does not restore
   an unsaved change. Do not blindly repeat the apply or push the recovery file.

## State inspection and edits

| Command | Result | Scope |
| --- | --- | --- |
| `state list`, `state show` | Pass | List addresses, filter by address and inspect the selected instance. |
| `state identities -json` | Pass | Without a stored identity the CLI returned an empty object. A separate snapshot with a synthetic identity returned the expected ID with and without an address filter. |
| `state pull` | Pass | Reads an existing snapshot or returns empty state for a new unguarded branch. An unavailable remote or malformed snapshot fails. Output contains plaintext. |
| `state push` to an existing snapshot | Pass | Standard input with matching lineage and a newer serial succeeds. Stale serial, unrelated lineage and an active lock are rejected for a populated destination. |
| `state push` to a new branch | Limited | Terraform accepted the copy and preserved resource IDs and outputs, but assigned a new lineage and reset the serial from 2 to 1. Repeating the same push failed the lineage check. [Issue #20](https://github.com/tonypottera24/terraform-provider-git/issues/20) |
| `state mv`, `state rm` | Pass | Move or remove a binding while preserving an unrelated resource. |
| `state replace-provider` | Pass | Rewrite a provider address and restore it. This tests address changes only. |
| `workspace list`, `workspace show`, `workspace select default` | Pass | One workspace per state branch. |
| `workspace new`, named `workspace select`, `workspace delete` | Restricted | Named workspaces and workspace deletion are unavailable. Use a separate state branch for another root. |

### Backups and recovery

**Record the full unlocked branch tip before editing state** and retain
the keys for that revision. In both Git modes, the snapshot at that commit
matched the pre-edit `state pull`. The file `.terraform/terraform.tfstate`
holds configuration metadata. Do not use it as a backup.

The [backup tests](https://github.com/tonypottera24/terraform-provider-git/blob/main/backup_test.go)
compare each backup with the pre-edit snapshot. The local backend wrote
a timestamped backup by default and used the requested path with
`-backup=manual.backup`. The same commands on Git showed the
[backup limitation](https://github.com/tonypottera24/terraform-provider-git/issues/18)
in both modes.

| Command on Git | Default | With `-backup=manual.backup` |
| --- | --- | --- |
| `state mv` | Moved the binding without a local backup. | Rejected the move. The snapshot stayed unchanged. |
| `state rm`, `state replace-provider` | Edited state without a local backup. | Edited state without writing the requested file. |

For a mistaken removal, [recover the binding](recover-binding.md) with
the original import ID. For a [full snapshot restore](restore-snapshot.md),
review the risk of bypassing Terraform's lineage and serial checks.
Neither `import` nor `state push` can require a specific Git tip when
acquiring the lock. Keep writers paused throughout recovery.

### First push to a new branch

On the pinned CLI, a successful first push does not establish that the
destination belongs to the same state history. Keep writers paused and
compare the source with a fresh `state pull` from the destination. Check
`lineage` and `serial` alongside resource IDs and outputs. Protect both
snapshots as plaintext. If the metadata differs, keep the source authoritative
and investigate before proceeding. For a reviewed S3 snapshot, use the
[read-only S3 importer](import-s3.md) to copy the original bytes.

## Other CLI commands

| Command | Result | Scope |
| --- | --- | --- |
| `output`, `show` | Pass | `output` returned default, raw and JSON values. `show` displayed current state and saved plans in text and JSON. |
| `console`, `providers`, `providers schema -json`, `graph` | Pass | Reads work with the configured store. These commands failed when the state remote was unavailable. |
| `validate`, `test` | Independent in this fixture | Configuration validation and a plan-only test succeeded with the state remote unavailable. [`validate` also accepted invalid state store settings](provider-support.md#validate-state-store-settings). |
| `query`, `query -json` | Pass | With Terraform's [test provider](https://github.com/hashicorp/terraform/tree/v1.17.0-alpha20260827/internal/provider-simple-v6), the [JSON query](https://github.com/tonypottera24/terraform-provider-git/blob/main/query_test.go) returned one resource with ID `static_id` and left the snapshot and Git refs unchanged. The CLI also detected an unavailable remote and a missing list block. |

Local formatting, module and plugin distribution, version information,
authentication and HCP operations are outside this state store matrix.
The provider's management commands, such as `doctor` and `import-s3`,
are separate from Terraform's native CLI. See the
[coverage tracker](https://github.com/tonypottera24/terraform-provider-git/issues/16)
for the inventory and follow-up work.
