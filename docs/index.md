# Git provider

Store encrypted Terraform state in Git branches with native state locking.
No HTTP server or hosting service API required.

The `git_branch` state store keeps one state per dedicated branch over SSH.
The Git host only needs to support fetching and conditional pushes.

!> **Experimental.** Use a disposable private repository. This state store
requires [Terraform 1.17.0-alpha20260827](https://releases.hashicorp.com/terraform/1.17.0-alpha20260827/)
and the [pluggable storage experiment](https://developer.hashicorp.com/terraform/plugin/framework/state-stores/implementation).
The Terraform 1.17.2 stable CLI cannot parse the block.

## Example

In a private Git checkout, configure a writable SSH remote named `origin`.
Check the host key and configure your Git author and committer. Pass a native
[age](https://age-encryption.org/) 1.4 hybrid secret key to the process in
`TF_GIT_AGE_IDENTITY`. Back up this key securely and use the same identity
on each client.

```hcl
terraform {
  required_providers {
    git = {
      source  = "tonypottera24/git"
      version = "0.1.0-alpha.1"
    }
  }

  state_store "git_branch" {
    provider "git" {}
    branch = "state/demo"
  }
}

resource "terraform_data" "example" {
  input = "hello from Git"
}
```

```sh
export TF_ENABLE_PLUGGABLE_STATE_STORAGE=1
terraform init
terraform plan -out=demo.tfplan
terraform apply demo.tfplan
terraform state list
```

## State store settings

* `branch` (required, string) is a short branch name. Use one dedicated
  branch per root module. Only the `default` workspace is supported.
* `remote` (optional, string) names a configured Git remote and defaults to
  `origin`. Its fetch and push URLs must be identical and use SSH.

A missing branch starts with empty state. Check the remote and branch
before applying. Keep locking enabled. A lock and each state update add
commits, including during plans. The branch stores ciphertext and exposes
lock metadata and Git history to readers. Protect it against deletion and
history rewrites, and restrict write access to trusted operators.

If an operation stops while holding the lock, confirm that it has exited
before using `terraform force-unlock LOCK_ID`. See the
[recovery guide](https://github.com/tonypottera24/terraform-provider-git#recovery)
for failed writes and uncertain pushes.
