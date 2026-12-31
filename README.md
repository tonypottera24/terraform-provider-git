# Terraform Git state store

Store one encrypted Terraform state per Git branch over SSH. Terraform calls the
provider directly. You can run `terraform init`, `plan` and `apply` without a
wrapper, a local HTTP server, or a hosting service API.

**Experimental.** Use a disposable private repository for evaluation. This
provider requires Terraform's [pluggable state storage experiment](https://developer.hashicorp.com/terraform/plugin/framework/state-stores/implementation).
The tested CLI is [1.17.0-alpha20260827](https://releases.hashicorp.com/terraform/1.17.0-alpha20260827/).
Terraform 1.17.2 stable cannot load this block. The development build is
installed locally from source.

```hcl
terraform {
  required_providers {
    git = {
      source  = "tonypottera24/git"
      version = "0.1.0-dev"
    }
  }

  state_store "git_branch" {
    provider "git" {}
    branch = "state/network"
  }
}
```

| Setting | Meaning |
| --- | --- |
| `branch` | Required short branch name. Choose a dedicated branch per root module. |
| `remote` | Git remote name in the current checkout. Defaults to `origin`. Set it to e.g. `states` for a separate private repository. |
| `TF_GIT_AGE_IDENTITY` | One native hybrid secret key from [age](https://age-encryption.org/) 1.4. Supply the key string through your secret manager. |

Only the `default` Terraform workspace is supported. Moving a directory does
not change the configured branch. Changing the remote or branch selects a
different state. A missing branch starts empty, so verify both before applying.

## Installing a prerelease

For a [Registry](https://registry.terraform.io/providers/tonypottera24/git)
installation, use the [pinned alpha example](docs/index.md) and set
`TF_ENABLE_PLUGGABLE_STATE_STORAGE=1`. Prereleases require an explicit
version. The [branch_ref function](docs/functions/branch_ref.md) returns the
full reference for a short branch name.

The local example below uses the development version. Keep its filesystem
mirror separate from Registry installations.

## Try it locally

Use Go 1.26, Git, the pinned Terraform alpha, and an SSH identity with access
to a private test repository. Verify the Git host key and configure a Git
author and committer. The named remote must have a single SSH URL shared by
fetch and push.

From the provider checkout, build a [filesystem mirror](https://developer.hashicorp.com/terraform/cli/config/config-file#filesystem_mirror)
for the current platform. Use a dedicated shell for the demo.

```sh
mirror="$PWD/.local/mirror"
target="$mirror/registry.terraform.io/tonypottera24/git/0.1.0-dev/$(go env GOOS)_$(go env GOARCH)"
mkdir -p "$target"
go build -o "$target/terraform-provider-git_v0.1.0-dev" .
export TF_CLI_CONFIG_FILE="$PWD/.local/terraform.rc"
cat > "$TF_CLI_CONFIG_FILE" <<EOF
provider_installation {
  filesystem_mirror {
    path = "$mirror"
  }
}
EOF
export TF_ENABLE_PLUGGABLE_STATE_STORAGE=1
```

Copy [the example](examples/basic/main.tf) into a **separate private Git
checkout** with a writable SSH `origin`. Do not run it against this public
repository. The example uses the built-in `terraform_data` resource and needs
no cloud account. Inject `TF_GIT_AGE_IDENTITY` into the shell before running
these commands in the example directory.

```sh
git remote get-url origin
terraform init
terraform plan -out=demo.tfplan
terraform apply demo.tfplan
terraform state list
terraform plan -detailed-exitcode
```

In a second checkout, use the same key, mirror and Terraform version.
Run `terraform init` and `terraform plan -detailed-exitcode`. Expect exit
code 0. The remote `state/demo` branch contains `terraform.tfstate.age`.
A plan that acquires a lock adds commits even if no resources change.

## State and locks

- The first lock creates an independent branch with an encrypted empty
  snapshot. Each lock, checkpoint and unlock appends a commit. The provider
  uses a temporary bare Git repository and keeps plaintext state in memory.
- The branch contains an encrypted snapshot and, while locked, a
  `terraform.tflock` file with a lock ID, operation and timestamp. Git history
  also exposes author metadata and approximate snapshot sizes.
- Each update builds a direct child of the observed commit and [checks the
  expected remote tip](https://git-scm.com/docs/git-push).
  Competing clients cannot both publish children of the same tip. A client
  that loses its lock cannot write over a successor's state. An unconfirmed
  push is checked against the exact proposed commit.
- Use a single authoritative remote with consistent reads and conditional
  reference updates. Restrict write access to trusted operators, prevent
  branch deletion and history rewrites, and allow ordinary direct updates.
  Exclude state branches from deployment triggers. Branches in one repository
  share access permissions. Anyone with write access could alter stored data.
- Keep the age identity backed up separately. All clients for one branch use
  the same identity. Keep secrets out of HCL and Git. Treat saved plans,
  crash files and recovery state as sensitive even when the remote is encrypted.

## Recovery

Leave Terraform locking enabled. An apply with `-lock=false` can change real
resources before the provider rejects the state write. Locks have no timeout.
After a crash, verify the branch, confirm the original process has stopped and
inspect the recorded lock ID before using `terraform force-unlock LOCK_ID`.
A forced unlock cannot cancel a running apply.

If saving state fails, preserve any local recovery state securely. Check the
remote commit and the resources actually created before attempting recovery.
Do not reset the branch, merge competing snapshots or blindly repeat an apply.
The provider rejects workspace deletion and unexpected files in a state branch.

## Development

```sh
go test -race ./...
TF_ACC=1 go test -race -v ./...
```

The second command also builds the provider and runs the pinned Terraform CLI
from `PATH`. Tests use disposable local Git repositories, synthetic identities
and a transport shim that runs Git's upload and receive programs locally.

## Publishing an alpha

Run the **Test** workflow from the protected `main` branch with an existing
alpha tag. Both refs must point to the same reviewed commit. For example,
after verifying the merged revision and updating the version in
[the Registry docs](docs/index.md), run these commands from a clean,
up-to-date `main` checkout. Use a new version for every release.

```sh
tag=v0.1.0-alpha.1
git tag "$tag"
git push origin "refs/tags/$tag"
gh workflow run test.yml --ref main -f tag="$tag"
```

The workflow packages Linux, macOS and Windows for amd64 and arm64,
verifies the archives and installs the Linux amd64 ZIP for the Terraform
acceptance test. The signing job uses the `release` environment, which
must allow only `main`. Its `GPG_PRIVATE_KEY` and `GPG_PASSPHRASE` secrets
must match the [release public key](.github/release-key.asc). Only that
job can publish a GitHub prerelease. Never replace a published archive.

For initial [Registry publication](https://developer.hashicorp.com/terraform/registry/providers/publishing),
add the public key under the publisher's namespace and select the repository.
Verify that a clean checkout installs the exact signed version without a
filesystem mirror. Later releases use the Registry webhook.

## License

The original provider code is available under the [MIT License](LICENSE).
Dependencies retain their respective licenses.
