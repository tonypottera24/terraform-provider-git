---
page_title: "Terraform CLI support"
---

# Terraform CLI support

Use Terraform `1.17.0-alpha20260827` with
`TF_ENABLE_PLUGGABLE_STATE_STORAGE=1`. These results cover the Linux amd64
[0.1.0-alpha.5 package](https://github.com/tonypottera24/terraform-provider-git/releases/tag/v0.1.0-alpha.5)
and local source builds. The tests used the `default` workspace,
disposable Git repositories and `terraform_data`.
Each result applies to **both** default age encryption and `encrypt = false`.

**Keep locking enabled.** A write with `-lock=false` can leave real resources
ahead of the saved state. **Do not use native migration to populate a new
Git branch** on this Terraform build.

The tables list the tested forms of each `terraform` command. A pass covers
only the indicated operation. The
[CLI tests](https://github.com/tonypottera24/terraform-provider-git/blob/main/native_cli_test.go)
and [workflow tests](https://github.com/tonypottera24/terraform-provider-git/blob/main/terraform_test.go)
check both successful operations and expected failures. We checked version
changes, local backups and a successful resource query in separate manual
drills.

## Initialization and migration

| Command | Result | Scope |
| --- | --- | --- |
| `init`, `init -reconfigure` | Pass | Initialize a fresh checkout or reuse the same branch. Reconfiguring alone does not copy state. |
| `init -migrate-state` | Limited | Succeeds with unchanged settings. Changing branches requires a separate migration or reconfiguration. |
| `init -upgrade` | Limited | Works with the existing pin. Changing the state provider version directs you to `state migrate -upgrade`. |
| `state migrate` from Git to local | Pass | Copies the snapshot, including lineage and serial. Stop writers first. The source was read without a Git lock and the local copy is plaintext. |
| `state migrate` from local or another Git branch into new Git state | Blocked | The CLI attempts a write without acquiring the destination lock. The provider rejects it. The source stays intact and the destination branch is absent. [Issue #17](https://github.com/tonypottera24/terraform-provider-git/issues/17) |
| `state migrate -upgrade` | Limited | Reusing an identical snapshot on the same branch succeeds. Copying into a new Git branch hits the same lock failure. |

For a one-time S3 copy, see [Import state from S3](import-s3.md).

### Upgrade from alpha.6 on the same branch

[Check your branch name](provider-support.md#check-branch-names-before-upgrading)
before changing the version. Alpha.7 rejects names starting with `refs/`.
Removing the prefix can select a different state. If you still use alpha.5,
follow the [alpha.6 guide](https://github.com/tonypottera24/terraform-provider-git/blob/v0.1.0-alpha.6/docs/guides/cli-support.md#upgrade-from-alpha5-on-the-same-branch)
first.

The [upgrade test](https://github.com/tonypottera24/terraform-provider-git/blob/main/upgrade_linux_test.go)
passed with both signed Linux amd64 packages in encrypted and plaintext
mode. The Git tip and state bytes stayed unchanged through the upgrade.
Both `state migrate -upgrade` and the following `init` preserved the
`hashicorp/random` 3.9.1 selection and all 14 checksums in the test project.
The next plan reported no changes. A competing plan identified the held
lock. After unlock, an update advanced the serial from 1 to 2 and preserved
the lineage and both resource IDs.

Pause all writers. Record the remote tip and protect the output of
`terraform state pull` as plaintext. Keep the same SSH remote, branch,
encryption mode and recipients throughout the upgrade.

1. Save a copy of your existing `.terraform.lock.hcl`. Leave the original
   in place. In an empty directory such as `../alpha7`, create `main.tf`
   with only the [alpha.7 provider requirement](../index.md#install-the-provider).
   Run `terraform init` there and review the new dependency lock file.
2. Return to the original root and change the Git provider version pin
   to `0.1.0-alpha.7`. Add `from.tfmigrate.hcl` describing the existing
   alpha.6 store. This example uses the default remote and encryption.
   Match your actual settings, including `encrypt = false` for a plaintext
   branch.

   ```hcl
   state_store_provider {
     git = {
       source  = "tonypottera24/git"
       version = "0.1.0-alpha.6"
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
     -destination-provider-lock-file=../alpha7/.terraform.lock.hcl
   ```

4. Verify that the tip is unchanged and the resulting lock file selects
   alpha.7. Compare the versions and checksums of other providers with your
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
alpha.7 package and a source build. Both storage modes behaved the same.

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
the keys for that revision. After `state mv`, `state rm` and
`state replace-provider`, the snapshot at that commit matched the
pre-edit `state pull`. Only the local backend wrote a timestamped backup.
On Git, `.terraform/terraform.tfstate` holds configuration metadata.

In [separate tests](https://github.com/tonypottera24/terraform-provider-git/issues/18),
`state rm` and `state replace-provider` accepted `-backup=manual.backup`
and modified state without writing that file. `state mv` with the same
option failed before changing state.

For a mistaken removal, [recover the binding](recover-binding.md) with
the original import ID. Neither `import` nor `state push` can require a
specific Git tip. Keep writers paused and avoid `state push -force`.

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
| `query` | Pass | A manual query returned the expected resource without changing Git refs. CI checks the errors for an unavailable remote and for a configuration with no resources to query. |

For the successful query we used Terraform's
[test provider](https://github.com/hashicorp/terraform/tree/ff79b3b490ca06ec4acc0003212f46a0e89c9008/internal/provider-simple-v6)
and [list block](https://github.com/hashicorp/terraform/blob/ff79b3b490ca06ec4acc0003212f46a0e89c9008/internal/command/e2etest/testdata/query-provider/main.tfquery.hcl)
from a local mirror. The query returned `static_id`.

Local formatting, module and plugin distribution, version information,
authentication and HCP operations are outside this state store matrix.
The provider's management commands, such as `doctor` and `import-s3`,
are separate from Terraform's native CLI. See the
[coverage tracker](https://github.com/tonypottera24/terraform-provider-git/issues/16)
for the inventory and follow-up work.
