# Git provider

Store Terraform state in Git branches with native locking and encryption by default.
No HTTP server or hosting service API required.

The `git_branch` state store keeps one state per dedicated branch over SSH.
The Git host only needs to support fetching and conditional pushes.

!> **Experimental.** Use a disposable private repository. This state store
requires [Terraform 1.17.0-alpha20260827](https://releases.hashicorp.com/terraform/1.17.0-alpha20260827/)
and the [pluggable storage experiment](https://developer.hashicorp.com/terraform/plugin/framework/state-stores/implementation).
The Terraform 1.17.3 stable CLI cannot parse the block.

Check [Git provider capabilities](guides/provider-support.md) before
choosing a branch. See [Terraform CLI support](guides/cli-support.md) before
editing or migrating state. The guide covers encrypted and plaintext
branches, lock behavior and local backup limitations. If an apply loses
its SSH connection, [check which snapshot Git saved](guides/cli-support.md#if-ssh-disconnects-during-apply)
before you retry.
If you accidentally ran `state rm`, see
[Recover a removed resource binding](guides/recover-binding.md).
If you need to replace the entire state on an existing branch, review
the [emergency snapshot restore procedure](guides/restore-snapshot.md).

## Moving from S3

[Compare Git and S3](guides/compare-s3.md) to check your workspace, locking
and recovery requirements. Follow [Import state from S3](guides/import-s3.md)
before the first plan.
The one-time command requires a versioned state object and an unused
Git branch. Routine state operations use Git over SSH.

## Install the provider

If you use alpha.7, follow the [same-branch upgrade procedure](guides/cli-support.md#upgrade-from-alpha7-on-the-same-branch).
Keep the existing remote, branch, encryption mode and recipients.
If you use alpha.6, [check your branch name](guides/provider-support.md#check-branch-names-before-upgrading)
before following the [alpha.7 upgrade guide](https://github.com/tonypottera24/terraform-provider-git/blob/v0.1.0-alpha.7/docs/guides/cli-support.md#upgrade-from-alpha6-on-the-same-branch).

In a private Git checkout, configure a writable SSH remote named `origin`.
Check the host key and configure your Git author and committer. For an existing
alpha.1 branch, follow the [migration guide](guides/keys.md) before running Terraform
against the stored state. For a new root, start with only the provider
requirement in `main.tf`. This lets Terraform create the dependency lock
file before it needs to trust a provider with state.

```hcl
terraform {
  required_providers {
    git = {
      source  = "tonypottera24/git"
      version = "0.1.0-alpha.8"
    }
  }
}
```

For a **new branch**, install the provider first. This example uses Linux
amd64 and the default Terraform data directory. Adjust the platform for
your machine and include the `.exe` extension on Windows.

```sh
export TF_ENABLE_PLUGGABLE_STATE_STORAGE=1
terraform init
tool=.terraform/providers/registry.terraform.io/tonypottera24/git/0.1.0-alpha.8/linux_amd64/terraform-provider-git_v0.1.0-alpha.8
git config --get user.email
```

Review and commit `.terraform.lock.hcl`. Choose the branch format before
the first plan. For plaintext, skip key setup and go directly to
[Configure a new state branch](#configure-a-new-state-branch).

### Set up keys for encrypted state

The default mode uses a separate age hybrid key for each device and CI runner.

```sh
"$tool" key init >> .age-recipients
```

Run `key init` once for each Git email on the device. It saves the private
key in the OS keyring and prints only the public key. If you already have
a key, use `key public` instead. Review and commit `.age-recipients` in the
root module. Add the public keys of teammates and a recovery identity
before the first plan.
See [Manage state keys](guides/keys.md) for membership changes and recovery.

## Configure a new state branch

Add **one** of the following blocks inside the existing `terraform` block.
For the default encrypted mode, use a branch with the recipients you prepared.

```hcl
state_store "git_branch" {
  provider "git" {}
  branch = "state/demo"
}
```

!> **Plaintext exposes all state values, including secrets, to anyone who
can read the repository and its history.** Use a new branch in a private
repository only if every reader may see those values.

For plaintext without age keys, use this block.

```hcl
state_store "git_branch" {
  provider "git" {}
  branch  = "state/demo-plain"
  encrypt = false
}
```

Add a test resource outside the `terraform` block.

```hcl
resource "terraform_data" "example" {
  input = "hello from Git"
}
```

Initialize state and verify the resource.

```sh
terraform init
terraform plan -out=demo.tfplan
terraform apply demo.tfplan
terraform state list
```

## State store settings

* `branch` (required, string) is a short branch name such as `state/demo`.
  Use one dedicated branch per root module. Only the `default` workspace is
  supported. Names starting with `refs/` can select a different branch in
  alpha.6. Alpha.7 and later [reject these names](guides/provider-support.md#check-branch-names-before-upgrading).
* `remote` (optional, string) names a configured Git remote and defaults to
  `origin`. Omit it to use the default. An explicit name cannot be empty
  or start with a dash. Its fetch and push URLs must be identical and use SSH.
* `encrypt` (optional, boolean) defaults to `true`. The provider encrypts
  state with age before handing it to Git. Setting `false` stores plaintext
  and skips all age key setup. The option is available from 0.1.0-alpha.5.
* `require_existing` (optional, boolean) defaults to `false`. Set it to
  `true` for an existing branch to stop state operations if the branch
  is missing. By default a missing branch starts with empty state.

Check both names during initialization. On the tested Terraform alpha,
[`terraform validate` can pass with invalid state store settings](guides/provider-support.md#validate-state-store-settings).

Choose the mode before the first lock or import. A mode mismatch stops
the operation. There is no in-place conversion.

Keep locking enabled. A lock and each state update add commits, including
during plans. Both modes expose lock metadata and Git history. Encrypted
branches also expose the public recipient list. Protect the branch against
deletion and history rewrites, and restrict write access to trusted operators.

Starting with alpha.6, the client reuses temporary Git objects while
holding a lock. It checks the remote branch before each reuse. Allow
local disk space for the checkpoints created during a run. With
`encrypt = false`, temporary Git objects also contain plaintext state.
A forced process termination can leave these files behind.

If an operation stops while holding the lock, confirm that it has exited
before using `terraform force-unlock LOCK_ID`. See the
[recovery guide](https://github.com/tonypottera24/terraform-provider-git#recovery)
for failed writes and uncertain pushes.

## Check an existing branch

Run `doctor` from the Terraform root with the same remote and branch as
your configuration. Use the installed provider executable from the first
step. The command uses the supplied flags and defaults to
`origin`. It does not parse HCL.

```sh
"$tool" doctor -remote origin -branch state/demo
```

For the plaintext example, run the following command. Keep
`encrypt = false` in HCL when adding `require_existing` as well.

```sh
"$tool" doctor -remote origin -branch state/demo-plain -encrypt=false
```

On success, the command prints the inspected commit ID and exits with code
0. It checks SSH read access, the Terraform v4 snapshot structure and lock
status. For encrypted branches, it also checks recipient membership and
decryption. It exits with code 1 for a missing branch, an empty or unreadable
snapshot, a mode or recipient mismatch, or a lock.
It never pushes, acquires a lock or prints state values. A successful check
does not establish push permission or reserve the branch.

Compare the commit with the one you expect. For the encrypted example,
update the existing `state_store` block inside `terraform`.

```hcl
state_store "git_branch" {
  provider "git" {}
  branch           = "state/demo"
  require_existing = true
}
```

If you only added the guard to an initialized checkout and the remote and
branch are unchanged, run `terraform init -reconfigure`. Use a new checkout
for an [S3 import](guides/import-s3.md). The guard checks branch existence.
It cannot detect a different existing branch or a branch initialized by
an earlier plan that has no saved snapshot yet.
