# Terraform Git state store

Store one Terraform state per Git branch over SSH. Snapshots are encrypted
by default. Terraform calls the provider directly. You can run `terraform init`,
`plan` and `apply` without a wrapper, a local HTTP server, or a hosting service API.

**Experimental.** Use a disposable private repository for evaluation. This
provider requires Terraform's [pluggable state storage experiment](https://developer.hashicorp.com/terraform/plugin/framework/state-stores/implementation).
The tested CLI is [1.17.0-alpha20260827](https://releases.hashicorp.com/terraform/1.17.0-alpha20260827/).
Terraform 1.17.3 stable cannot load this block. The development build is
installed locally from source.

Check [Git provider capabilities](docs/guides/provider-support.md) for
branch selection, locking, key management and known provider issues.
See [Terraform CLI support](docs/guides/cli-support.md) for tested
commands and flags in both encryption modes.
The pinned CLI cannot migrate state **into** a new Git branch. A first
`state push` to a new branch can change the lineage and reset the serial.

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

Set `branch` to a dedicated short branch name for each root module.
Use `state/network` in HCL and with `-branch`. Starting with alpha.7, the
provider rejects names starting with `refs/`. If you already use one,
[check the stored state before upgrading](docs/guides/provider-support.md#check-branch-names-before-upgrading).

The optional `remote` selects a Git remote in the checkout and defaults to
`origin`. Use a separate remote such as `states` for a private state repository.

By default, each device and CI job uses its own [age](https://age-encryption.org/)
hybrid identity. Commit the public keys in `.age-recipients` beside the
root module. See [key setup and membership changes](docs/guides/keys.md).
Existing encrypted branches must already contain `.age-recipients`.
If yours still uses the alpha.1 shared key, see
[the upgrade note](docs/guides/keys.md#existing-encrypted-branches) first.

Only the `default` Terraform workspace is supported. Moving a directory does
not change the configured branch. Changing the remote or branch selects a
different state. For an imported or established branch, set
`require_existing = true` inside `state_store` to reject a missing branch.
[Check the existing snapshot](docs/index.md#check-an-existing-branch)
with `doctor` before running Terraform.

## Choose encryption before the first plan

Omit `encrypt` or set it to `true` to use age. Missing keys stop the operation.
To use Git permissions alone, [install the provider](docs/index.md#install-the-provider)
and use this block inside `terraform` with an unused branch in a private
repository. The `encrypt` option and CLI flag require 0.1.0-alpha.5 or later.

```hcl
state_store "git_branch" {
  provider "git" {}
  branch  = "state/demo-plain"
  encrypt = false
}
```

**Anyone who can read the repository can read the entire state, including
sensitive values, in Git history.** Clones and backups can retain copies.
Use this mode only if every repository reader may see those values.

Skip `key init` and `.age-recipients` in both checkouts. Each device can use
its own SSH key. Plans that lock state still need push access. Pass
`-encrypt=false` separately to `doctor` and `import-s3`. They do not read
the HCL setting.

The first lock or import establishes the branch format. A different setting
on an existing branch stops the operation. Changing the flag cannot convert
existing snapshots or erase earlier commits.

## Import from S3

[Compare Git and S3](docs/guides/compare-s3.md) before planning a move.
The [S3 import guide](docs/guides/import-s3.md) covers a one-time, read-only
copy to an unused Git branch. Pause writers first. The `import-s3` command
requires the current S3 version ID, checks the native lock file and preserves
the exact snapshot, including lineage and serial. It uses the AWS SDK for
this command only. After cutover, Terraform reads and writes state through Git.

## Installing a prerelease

For a [Registry](https://registry.terraform.io/providers/tonypottera24/git)
installation, use the [pinned alpha example](docs/index.md) and set
`TF_ENABLE_PLUGGABLE_STATE_STORAGE=1`. Prereleases require an explicit
version. The [branch_ref function](docs/functions/branch_ref.md) returns the
full reference for a short branch name.

To upgrade from alpha.7, use the [same-branch procedure](docs/guides/cli-support.md#upgrade-from-alpha7-on-the-same-branch).
Alpha.8 keeps the state format and encryption settings unchanged. See
[how to check a write after an SSH outage](docs/guides/cli-support.md#if-the-writer-cannot-reconnect)
before retrying an interrupted apply.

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
no cloud account. The following steps use the default encryption setting.
In the example directory, check `git config user.email`.
For a new account, run `key init` once. For an existing account, use
`key public` to retrieve its public key. Start with a new state branch and
an empty project directory apart from the example.

```sh
git remote get-url origin
tool="$target/terraform-provider-git_v0.1.0-dev"
"$tool" key init >> .age-recipients
terraform init
terraform plan -out=demo.tfplan
terraform apply demo.tfplan
terraform state list
terraform plan -detailed-exitcode
```

In a second checkout, use the same reviewed `.age-recipients` file, mirror
and Terraform version. The local identity must be on the list.
Run `terraform init` and `terraform plan -detailed-exitcode`. Expect exit
code 0. The remote `state/demo` branch contains `terraform.tfstate.age`.
A plan that acquires a lock adds commits even if no resources change.

## State and locks

See the [state size benchmark](benchmarks/state-size.md) for the time,
memory, Git traffic and storage growth of repeated plans and writes.
The report includes measurements for both encryption modes and a local
reproduction procedure.

- By default the first lock creates an independent branch. Each lock,
  checkpoint and unlock appends a commit. While locked, the branch contains
  `terraform.tflock` with a lock ID, operation and timestamp. Git history
  also exposes author metadata and approximate snapshot sizes.
- With encryption enabled, the provider encrypts the snapshot in memory.
  Git stores `terraform.tfstate.age` and a sorted copy of the public keys.
  With `encrypt = false`, Git stores `terraform.tfstate.empty` until the
  first write replaces it with `terraform.tfstate`. The temporary bare
  repository on disk also contains the plaintext Git objects.
- Starting with alpha.6, a client keeps its private temporary repository
  while it holds the lock. Each operation checks the remote tip before
  reusing local objects. Allow temporary disk space for all checkpoints
  made under the lock. The provider removes the repository on unlock,
  operation failure or cancellation, and cleans up on normal shutdown.
  A forced process termination can leave temporary files behind.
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
- Enroll an independent recovery recipient for each encrypted branch.
  Losing all enrolled private keys makes encrypted state unrecoverable.
  Treat saved plans, crash files and recovery state as sensitive even when
  the remote is encrypted.

## Recovery

Record the full branch tip before editing state. With this CLI, `state mv`,
`state rm` and `state replace-provider` retained Git history but produced no
timestamped local backup in our tests. Keep the keys for older snapshots.
If you accidentally removed a binding, [recover its ID from the earlier
commit and import the existing object](docs/guides/recover-binding.md).
For a [full snapshot restore](docs/guides/restore-snapshot.md), pause all
writers, back up the current state and discard saved plans. Restoring an
older snapshot can reuse a serial and leaves infrastructure unchanged.

Leave Terraform locking enabled. A lock conflict can fail immediately
even with `-lock-timeout` on the pinned Terraform alpha. An apply with
`-lock=false` can change real resources before the provider rejects the
state write. Locks do not expire.
After a crash, verify the branch, confirm the original process has stopped and
inspect the recorded lock ID before using `terraform force-unlock LOCK_ID`.
A forced unlock cannot cancel a running apply.

If saving state fails, protect any local `errored.tfstate` as plaintext
even with Git encryption enabled. If [SSH disconnects during apply](docs/guides/cli-support.md#if-ssh-disconnects-during-apply),
Git may already have saved the new snapshot. Check the remote history and
the resources that changed before attempting recovery.
Do not reset the branch, merge competing snapshots or blindly repeat an apply.
The provider rejects workspace deletion and unexpected files in a state branch.

## Development

Run `go test -race ./...` for the Go tests alone. For the full Linux CI
suite, put the pinned Terraform alpha on `PATH` and install GNU `timeout`,
the OpenSSH client and server (`ssh`, `ssh-keygen`, and `/usr/sbin/sshd`),
D-Bus and GNOME Keyring (`dbus-daemon` and `gnome-keyring` on Ubuntu).

Start a disposable Moto server in a separate terminal. Stop it with Ctrl+C
after the tests finish.

```sh
docker run --rm -p 127.0.0.1:5000:5000 motoserver/moto:5.2.7
```

Run the following commands from the module root as a regular user. If you
omit `TF_ACC_MOTO_PORT`, the local suite skips the Moto test.

```sh
profile=$(mktemp)
TF_ACC=1 TF_ACC_MOTO_PORT=5000 go test -count=1 -race -v -coverprofile="$profile" ./...
go tool cover -func="$profile"
rm "$profile"
```

CI requires at least 85% statement coverage. The total includes the in-process
Terraform protocol tests. The separately built provider used by the Terraform
CLI runs outside that measurement. Failures in either suite fail the job.

The [query test](query_test.go) uses Go to download the Terraform source
module at the version in [`.terraform-version`](.terraform-version) and
build its test provider in a temporary filesystem mirror. The first run
needs access to the Go module proxy and the fixture's dependencies.
The query uses synthetic data and needs no cloud account.

The [Test workflow](.github/workflows/test.yml) runs the
[native tests](.github/workflows/platforms.yml) on all six release platforms.
Pull requests and pushes to `main` build the provider from source. Release
runs install the exact ZIP for each runner. The required `Git state provider`
check passes only when all six jobs succeed.

| Runner | Native store | Test scope |
| --- | --- | --- |
| Linux amd64 | Secret Service | Full suite with the race detector, coverage, upgrades, OpenSSH and Moto |
| Linux arm64 | Secret Service | Native key enrollment and encrypted Git state over OpenSSH |
| macOS amd64 and arm64 | Keychain | Native key enrollment and encrypted Git state |
| Windows amd64 and arm64 | Credential Manager | Native key enrollment and encrypted Git state |

On Linux amd64, `TestTerraformS3Import` uses Terraform's S3 backend with
Moto. It checks that `import-s3` rejects stale versions and active locks.
In both Git storage modes, the test verifies the exact imported snapshot
and a clean plan with `require_existing = true`, then applies an in-place
change. A second checkout must see the new value, the original lineage
and resource ID, a higher serial and a clean plan. The test also checks
that Git retains the import commit and releases the lock, while the S3
state, version ID and full version and lock history stay unchanged.
The in-process S3 fixture tests races and incomplete downloads.

The Linux import, keyring and OpenSSH tests use disposable Git repositories
and start OpenSSH on loopback with temporary keys. They need no cloud
credentials, hosted state repository or running SSH service.

Run the Linux keyring test alone with the following command.

```sh
TF_ACC=1 go test -count=1 -race -run '^TestLinuxKeyring$' .
```

`TestLinuxKeyring` simulates two devices with the same Git email. Each gets a
temporary home, private D-Bus session and separate GNOME Keyring. Both devices
create their own identity and take turns reading and updating encrypted state.
The test also checks that repeated initialization preserves the original key
and that commands fail when the keyring is unavailable. It leaves the desktop
login keyring untouched.

On macOS and Windows, `TestDesktopKeyring` runs only on disposable
GitHub-hosted runners. Each job uses two random Git emails under one OS
login. It checks that an unenrolled account cannot read the identity or
change the branch, then removes both test entries and verifies their absence.
These jobs use local Git upload and receive processes for transport.

All six platforms check `key init`, `key public` in a fresh process,
duplicate enrollment and encrypted state updates from both checkouts.

In both encryption modes, `TestTerraformOpenSSH` uses separate SSH keys for
two writers contending for a lock. A read-only client can pull state but
cannot publish a lock. A Git `pre-receive` hook rejects updates to the state
branch while allowing a push to another branch. The suite also checks host
and client authentication. It interrupts lock and state pushes before and
after Git updates the branch.

When changing the Terraform pin, provider SDKs or release package, compare
`terraform -help`, `terraform state -help`, `terraform workspace -help` and
`terraform providers -help` with the [CLI matrix](docs/guides/cli-support.md).
Run `TestTerraform` in both modes and update the relevant rows and linked
issues. Record source and release ZIP results separately. Distinguish
expected rejections from successful operations.

### Test a provider upgrade

On Linux amd64, [`TestProviderUpgrade`](upgrade_linux_test.go) creates a
branch with a signed provider ZIP and runs `terraform state migrate -upgrade`
on that same branch. It checks both encrypted and plaintext state. The
upgrade must preserve the Git tip and snapshot, select the new provider
and produce a clean plan. A second checkout tests lock contention and
reads the next update. The serial must increase while the lineage and
both resource IDs stay the same.

The working configuration includes a [`random_id` resource](testdata/upgrade/random.tf).
The destination lock contains only the new Git provider. The test compares
the [locked Random version and checksums](testdata/upgrade/.terraform.lock.hcl)
immediately after `state migrate -upgrade` and again after `init`. It needs
network access to the Terraform Registry and GitHub releases. No cloud
account is required.

Source CI starts from the highest [supported provider version](#publishing-a-provider-release)
published on GitHub. Before signing a release, CI selects the highest
version strictly below the candidate in [SemVer order](https://semver.org/#spec-item-11).
For example, given `v0.1.0-alpha.10`, `v0.1.0-beta.1` and `v0.1.0-beta.2`,
the first beta upgrades from alpha.10, beta.2 upgrades from beta.1 and
`v0.1.0` upgrades from beta.2.

Both runs install the unpublished build through a temporary filesystem
mirror. Drafts and tags without a GitHub release do not qualify. If no
earlier version qualifies, its package is missing or verification of its
signature or checksum fails, publication stops.

To test a source build locally, use the pinned Terraform CLI with Git, Go,
`gpg` and `gpgv` on `PATH`. Choose a published starting tag.

```sh
TF_ACC=1 TF_ACC_UPGRADE_FROM=v0.1.0-alpha.7 go test -count=1 -v -run '^TestProviderUpgrade$' .
```

### Test release packages without publishing

On pull requests and pushes to `main`, [the release fixture test](release_linux_test.go)
builds the same checkout as an alpha, two betas and a regular release.
GoReleaser runs in snapshot mode. Each build goes through the release
checks for six ZIPs, the manifest and checksums. A recording stand-in for
`gh` checks the release arguments without contacting GitHub.

On Linux amd64, Terraform installs the ZIPs from a temporary mirror and
tests each consecutive upgrade in encrypted and plaintext modes. The job
creates no tags, uses no signing key and uploads no packages. It runs
alongside the [signed predecessor test](#test-a-provider-upgrade).

To run it locally, use Linux amd64 with the pinned Terraform CLI, Go,
Git, Bash, `curl`, `tar`, `unzip` and `sha256sum`. Leave `dist` absent so
the test can link it to temporary storage. The test downloads GoReleaser
and the locked Random provider.

```sh
TF_ACC=1 TF_ACC_RELEASE_FIXTURES=1 go test -count=1 -v -run '^TestReleaseFixtures$' .
```

## Publishing a provider release

Use a full version with a leading `v`. GitHub marks `vX.Y.Z-alpha.N` and
`vX.Y.Z-beta.N` as prereleases and publishes `vX.Y.Z` as a regular release.
Use decimal numbers without leading zeros. Other suffixes and build
metadata are unsupported. The provider version does not change the
experimental status of pluggable state storage or the required Terraform CLI.

Run the **Test** workflow from the protected `main` branch with an existing
provider tag. Both refs must point to the same reviewed commit. For example,
after verifying the merged revision and updating the version in
[the Registry docs](docs/index.md), run these commands from a clean,
up-to-date `main` checkout. Set `tag` to a new version for every release.

```sh
go run ./.github/scripts/release-tag "$tag" >/dev/null &&
  git tag "$tag" &&
  git push origin "refs/tags/$tag" &&
  gh workflow run test.yml --ref main -f tag="$tag"
```

The workflow builds all six archives once. Each native runner installs its
ZIP from that build and exercises encrypted state with the OS keyring.
After all six jobs pass, the signing job downloads the same artifact by ID
and verifies the checksums. It uses the `release` environment, which
must allow only `main`. Its `GPG_PRIVATE_KEY` and `GPG_PASSPHRASE` secrets
must match the [release public key](.github/release-key.asc). Only that
job can publish a GitHub release. Never replace a published archive.

For initial [Registry publication](https://developer.hashicorp.com/terraform/registry/providers/publishing),
add the public key under the publisher's namespace and select the repository.
Verify that a clean checkout installs the exact signed version without a
filesystem mirror. The Terraform Cloud GitHub App delivers later release
events to the Registry.

### Verify Registry publication

Run [Verify Registry publication](.github/workflows/verify-registry.yml)
from `main` with a published provider tag. For example, to check alpha.8, run

```sh
gh workflow run verify-registry.yml --ref main -f tag=v0.1.0-alpha.8
```

The workflow checks public data once. It has read access to repository
contents and does not publish, resync or use signing credentials. The run
log records the time, tag commit, HTTP status and result for each check.

- Check the [version list](https://registry.terraform.io/v1/providers/tonypottera24/git/versions)
  and the exact version separately. Compare each Registry document with its
  contents at the tag.
- Verify the release signature against the checked-in public key, then check
  the manifest, all six ZIPs and the Registry download metadata.
- Run `terraform init -backend=false` with an exact version pin in a fresh
  Linux amd64 directory. Compare the installed executable with the signed
  archive. No provider mirror, plugin cache or existing state is used.

For a failed version check, compare the first two Registry responses in the log.

| Version list | Exact version | Interpretation |
| --- | --- | --- |
| No entry | HTTP 404 | Neither endpoint shows the release yet. |
| No entry | Matching version, tag and repository | The list may be delayed. Check the download records and direct install separately. |
| Entry with incomplete or duplicate platform records | Any result | The log names missing platforms and counts extra or duplicate records. |

Each Registry response includes the available cache details in the log.
`Age` is in seconds, `Last-Modified` is in UTC and `X-Cache` reports a
recognized cache result. A dash means unavailable. These values can help
compare responses, but cannot establish why delivery failed. A successful
direct install does not override a failed version check.

To run the native tests against a published version, add `-f native=true`.

```sh
gh workflow run verify-registry.yml --ref main -f tag=v0.1.0-alpha.8 -f native=true
```

Once verification passes, the workflow shares the six verified ZIPs with
the same runners used for releases. Each runner installs its ZIP through a
temporary filesystem mirror. These tests use the current test suite, so an
older release may lack a feature it exercises.

To replay a [same-branch upgrade](#test-a-provider-upgrade) between two
published versions, specify the old tag in `upgrade_from` and the new tag
in `tag`. Use `-f upgrade_from=previous` to select the preceding release automatically.
This enables the native tests and runs the upgrade on Linux amd64.

```sh
gh workflow run verify-registry.yml --ref main -f tag=v0.1.0-alpha.8 -f upgrade_from=v0.1.0-alpha.7
```

The upgrade installs both versions directly from the public Registry in
isolated directories with no plugin cache. It prepares the dependency lock
before enabling the state store and compares installed executables with the
signed GitHub ZIPs. If either version is missing from the Registry, the
upgrade fails. To run this check locally with the pinned Terraform CLI,
Git, Go, `gpg` and `gpgv` on Linux amd64, use

```sh
TF_ACC=1 TF_ACC_UPGRADE_DIRECT=1 TF_ACC_UPGRADE_FROM=v0.1.0-alpha.7 \
  TF_ACC_RELEASE=0.1.0-alpha.8 go test -count=1 -v -run '^TestProviderUpgrade$' .
```

To run the Registry checks locally on Linux amd64, fetch the tag and put the
pinned Terraform CLI, Go, Git, `gpg` and `gpgv` on `PATH`.

```sh
TF_REGISTRY_TAG=v0.1.0-alpha.8 go test -count=1 -v -run '^TestRegistryPublication$' .
```

Save the run link before any manual resync. A later passing run confirms
availability at that time. It cannot establish automatic delivery.

If a version is missing, check the GitHub tag, release assets and signature
first. Record any delivery error in the HCP version history before a
resync. Use **Resync provider** only if the preview adds the intended tag
at the reviewed commit with no other changes. Then repeat the checks.
See [issue #11](https://github.com/tonypottera24/terraform-provider-git/issues/11)
for previous publication checks.

## License

The original provider code is available under the [MIT License](LICENSE).
Dependencies retain their respective licenses.
