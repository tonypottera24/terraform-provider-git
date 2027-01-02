---
page_title: "Git provider capabilities"
---

# Git provider capabilities

The [alpha.8 release](https://github.com/tonypottera24/terraform-provider-git/releases/tag/v0.1.0-alpha.8)
provides the `git_branch` state store, the
[`branch_ref` function](../functions/branch_ref.md) and management
commands in the provider executable. It has no managed resources or data
sources. See [Terraform CLI support](cli-support.md) for individual commands.

## Select the intended state

Use the short name `state/demo` in HCL and with `-branch`. Use the
function result `refs/heads/state/demo` only where a full Git ref is required.
**Stop if a plan proposes to recreate resources you already manage.**
Confirm the remote, branch and saved snapshot before applying.

Alpha.7 and alpha.8 use the same branch naming and validation rules.

| Input or condition | Alpha.6 | Alpha.7 and alpha.8 |
| --- | --- | --- |
| Both `state/demo` and `team/refs/heads/state/demo` exist | Lookup of `state/demo` can fail. | Selects only `refs/heads/state/demo`. |
| `branch = "refs/heads/state/demo"` | A plan can create `refs/heads/refs/heads/state/demo`. | Rejects the full ref before remote access. |
| `branch = "state/../main"` | Initialization rejects the value. | The provider also rejects the value during state store validation when the CLI requests it. |

For a lookup error on `origin`, inspect the full names returned by
`git ls-remote --refs origin refs/heads/state/demo`. Git can return
[multiple matches](https://git-scm.com/docs/git-ls-remote) for this pattern.
Do not select a commit by row order.

## Validate state store settings

On Terraform `1.17.0-alpha20260827`, [`terraform validate` skips state
store validation](https://github.com/tonypottera24/terraform-provider-git/issues/35).
It passed after the branch changed to `state/../main` or the remote changed
to an empty string. Check the settings during initialization before planning.

The provider checks known values when Terraform calls
`ValidateStateStoreConfig`. It uses local `git check-ref-format` for branch
syntax and rejects an empty or dash-prefixed remote name. This check needs
no checkout, network access or keys. The provider defers checks for any
attribute whose value is still unknown. Omitting `remote` selects `origin`.

Initialization still checks the names, resolves the configured SSH remote
and loads keys for encrypted state. In the test checkout,
`terraform init -reconfigure` called both stages even when validation failed.
This can [report the same input error twice](https://github.com/tonypottera24/terraform-provider-git/issues/36).

## Check branch names before upgrading

Starting with alpha.7, the provider reserves the `refs/` prefix. Use short
names such as `state/demo` in `git_branch`, `branch_ref` and the `-branch`
flag for `doctor`, `import-s3`, `rekey` and `migrate`. Each rejects full
refs before contacting the remote. Neither `require_existing` nor the
presence of a branch with that literal name changes the rule.

**If your configured branch name starts with `refs/`, pause writers before
changing it.** In alpha.6, `branch = "refs/heads/state/demo"` addresses
`refs/heads/refs/heads/state/demo`. Removing the prefix would select
`refs/heads/state/demo`, which may contain a different state or be missing.
The provider never renames a branch or moves its snapshot on upgrade.

Identify the authoritative full ref and record its unlocked commit before
upgrading. If its short name starts with `refs/`, arrange a separate move
to an unused short name first. Before the first plan, run
[`doctor`](../index.md#check-an-existing-branch) on the destination and
compare its commit ID with the one you recorded. Keep writers paused until
a plan matches the expected resources.

## Understand the storage limits

Review the limits of each operation before choosing your
[state store settings](../index.md#state-store-settings).

| Operation | Supported behavior | Limit |
| --- | --- | --- |
| Select a remote | `remote` defaults to `origin`. Git uses SSH with one identical fetch and push URL. | No HTTPS, local path or hosting API. A locking plan needs push access. |
| Separate states | Each dedicated branch has one `default` workspace. | No named workspaces or provider deletion of the state branch. Retire the branch explicitly in Git. |
| Open an existing branch | `require_existing = true` rejects a missing branch. The default is `false`. | A first plan can leave a branch with no saved snapshot. The guard accepts that branch. Check for a snapshot with `doctor`. |
| Choose a format | `encrypt` defaults to `true` for age hybrid recipients. Explicit `false` stores plaintext, including secrets, in Git history. | No in-place conversion. Both formats expose lock metadata and commit history. |
| Read and write | Reads can run without a lock. Writes require this client's lock and the expected remote commit. | Keep locking enabled. An unlocked apply can change resources before the provider rejects the write. |
| Release a lock | `terraform force-unlock` requires the current lock ID. | Confirm the holder has stopped. Locks have no automatic expiry. |

## Use the provider executable

Run these commands with the [installed executable](../index.md#install-the-provider).
They take their own flags and do not read the state store block.
For plaintext, pass `-encrypt=false` to both `doctor` and `import-s3`.

| Command | Purpose | Requirements and limits |
| --- | --- | --- |
| [`doctor`](../index.md#check-an-existing-branch) | Check for an unlocked v4 snapshot, including recipients and decryption for encrypted state. | Compare the printed commit ID yourself. The check cannot reserve the branch or verify push access. |
| [`key init`, `key public`](keys.md) | Create a local identity or print its public recipient. | Devices with the same Git email can use separate keyrings. Add each public recipient to `.age-recipients`. CI can supply `TF_GIT_AGE_IDENTITY`. |
| [`rekey`](keys.md#add-or-remove-recipients) | Change the recipients of an encrypted branch. | Requires an unlocked branch and the reviewed commit via `-expect`. Older commits retain their recipients. |
| [`migrate`](keys.md#migrate-from-010-alpha1) | Replace the alpha.1 shared identity with a recipient list. | Requires the old key, an unlocked branch and `-expect`. This is a one-way change. |
| [`import-s3`](import-s3.md) | Copy the exact bytes of a reviewed current S3 version to an unused branch. | Pause writers throughout. It checks the native `.tflock` but cannot lock S3, check DynamoDB locks or synchronize stores. |

## Track Terraform dependencies

Three operations need changes in Terraform. [Lock conflicts](https://github.com/tonypottera24/terraform-provider-git/issues/8)
can fail before the timeout. [Native migration](https://github.com/tonypottera24/terraform-provider-git/issues/17)
can skip the destination lock. A [first push](https://github.com/tonypottera24/terraform-provider-git/issues/20)
can change lineage and reset the serial. Retest with a released CLI and
compatible provider before relying on these paths.

Plan recovery before editing state.
You can [restore an earlier snapshot](restore-snapshot.md) with Terraform.
Native `state push` [cannot require a specific Git commit](https://github.com/tonypottera24/terraform-provider-git/issues/9)
when it acquires the lock.
State edits can succeed without a [local backup](https://github.com/tonypottera24/terraform-provider-git/issues/18).
Record the unlocked commit before editing and retain the keys for that revision.

For one removed resource, see [Recover a removed resource binding](recover-binding.md).
For a cutover, [compare Git and S3](compare-s3.md) first.

## Test scope

The [provider inventory](https://github.com/tonypottera24/terraform-provider-git/issues/31)
covers Linux amd64, Terraform `1.17.0-alpha20260827` with
`TF_ENABLE_PLUGGABLE_STATE_STORAGE=1` and the alpha.6 ZIP. The tests used
disposable Git repositories, a local SSH transport and a simulated S3
endpoint. The branch checks ran in both encryption modes with mock keyrings
or environment identities.

The [native CI tests](https://github.com/tonypottera24/terraform-provider-git/blob/main/.github/workflows/platforms.yml)
extend the [manual keyring checks](https://github.com/tonypottera24/terraform-provider-git/issues/30).
Each platform tests enrollment, reading the public recipient in a fresh
process, rejecting duplicate enrollment and sharing encrypted state.

| Platform | Accounts and failure case |
| --- | --- |
| Linux amd64 and arm64 | Two isolated GNOME Keyring sessions use the same Git email. An unreachable Secret Service blocks access. |
| macOS amd64 and arm64 | Two Git emails use the runner's Keychain. A third email has no identity. |
| Windows amd64 and arm64 | Two Git emails use the runner's Credential Manager. A third email has no identity. |

Only Linux tests separate sessions and a service outage. The tests do not
cover desktop login or persistence after a reboot. Linux amd64 also runs
the full CLI, OpenSSH and simulated S3 suites. The other five jobs focus on
native key storage and encrypted Git state.
