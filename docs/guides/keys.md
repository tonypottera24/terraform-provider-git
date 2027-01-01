---
page_title: "Manage state keys"
---

# Manage state keys

This guide applies to encrypted branches. For [plaintext branches](../index.md#state-store-settings),
skip key setup. The `migrate` and `rekey` commands only operate on encrypted state.

Git uses SSH for repository access. Each person, device, and CI environment
uses a separate [age hybrid identity](https://age-encryption.org/) to decrypt
state. Anyone with an enrolled private key and a copy of the ciphertext can
read that snapshot. Git access alone does not grant decryption.

## Set up a device

Run the commands in the Terraform root module. Use the provider executable
from the [installation example](../index.md) as `$tool`. You can also use the
verified executable from the same GitHub release. Check the selected
`user.email` before creating a key.

```sh
git config --get user.email
"$tool" key init
```

The command stores the private key in Linux Secret Service, macOS Keychain,
or Windows Credential Manager. The service is
`registry.terraform.io/tonypottera24/git/age` and the account is the configured
Git email. Two devices with the same email and independent keyrings can
have different keys. Git email selects a local entry and grants no access
by itself.

Only the public key appears on stdout. Use `"$tool" key public` to retrieve
it later. If the keyring is locked or unavailable, unlock it before retrying.
Initialization refuses to replace an existing entry. A normal Terraform
command never creates a key.

## Create the public list

For a new state branch, add each authorized public key to `.age-recipients`
in your Terraform root. Each key occupies one line starting with `age1pq1`.
Blank lines and lines starting with `#` are allowed. Duplicate keys, classic
age keys, SSH keys, and missing or empty lists are rejected.

Review the keys with their owners and commit this file with the module.
Protect changes to the list through review. Enroll a recovery key under
separate custody and verify that its holder can read the state. Keep all
private keys out of HCL, Git, logs, and command arguments.

The first lock records a sorted public list without comments alongside
`terraform.tfstate.age` on the state branch. Terraform checks the local
list against that copy. An outdated checkout cannot silently restore an
old list. Changing comments or reordering keys has no effect.

## Configure CI

Provision a separate native hybrid identity for each trusted CI environment
through a secret manager. Give the Terraform step the single secret key line
in `TF_GIT_AGE_IDENTITY`. Use `"$tool" key public` with the same secret to
obtain its public key. Enroll that public key before granting the job access.
Keep the Git SSH credential separate and configure the Git committer.

If this variable is set, the provider uses it exclusively. An empty or
invalid value stops the operation. Leave it unset on local machines that
use the OS keyring. Restrict secrets to trusted jobs and reviewed inputs.

## Add or remove recipients

1. Pause writers and check that no lock remains. Resolve an abandoned lock
   with the current list before changing membership. Revoke departing
   users' Git and CI access separately.
2. Review the new `.age-recipients` in the root module. Run the change as
   someone listed in both sets. For a sole operator changing devices, add
   the new key first, verify access, then remove the old key from the new
   device.
3. Inspect the remote state branch and record its full tip commit ID.
   For the example branch, run
   `git ls-remote --refs origin refs/heads/state/demo`.
4. Replace `REVIEWED_COMMIT_ID` with that exact ID and run the command once.

```sh
"$tool" rekey -branch state/demo -expect REVIEWED_COMMIT_ID
```

Use `-remote states` if the configured remote is `states`. These maintenance
commands take the branch and remote explicitly and do not read your HCL.
A changed tip, active lock, or unchanged list stops the operation. A single
conditional Git push updates the ciphertext and public list together.
The command prints the new commit ID. If a push cannot be confirmed,
inspect the remote before retrying.

Update all checkouts and verify access from a second authorized identity
with `terraform state list`. Resume writers after verifying the new tip.
Previous commits retain their original recipients. Removing a key does
not revoke access to historical snapshots or previously copied data.
Rotate any credentials a former reader should no longer have.

## Migrate from 0.1.0-alpha.1

The old branch has no public list. Migration is a one-way operation.
Keep a secure backup of the old identity and record the old commit ID.
Stop all writers and resolve outstanding locks with the old provider first.

1. Prepare a **fresh checkout** and a new dependency lock entry. This
   Terraform alpha excludes the state provider from `terraform init -upgrade`.
   Use the [installation example](../index.md) in an empty directory to
   install only the new provider. Review the provider source, version, and
   signing key. Replace only the `registry.terraform.io/tonypottera24/git`
   block in the checkout's `.terraform.lock.hcl` with that generated entry.
   Keep unrelated locks intact. Update the version in `required_providers`
   to match. Keep the same SSH remote and branch.
2. In the fresh checkout, use the new executable to enroll new identities.
   Exclude the old shared key from the list. Select the operator's new
   identity in the OS keyring or through the CI secret.
3. For the migration command only, supply the old shared secret line as
   `TF_GIT_PREVIOUS_AGE_IDENTITY` from a secret manager. Use the reviewed
   branch, remote, and full commit ID from the previous procedure.

```sh
"$tool" migrate -branch state/demo -expect REVIEWED_COMMIT_ID
```

4. Remove the migration secret from the process environment. Commit the
   reviewed configuration, lock file, and public list together. Use clean
   checkouts with that revision. Run `terraform init`, `terraform state list`,
   and `terraform plan` with the new identities. Confirm the expected
   resources before allowing any apply.

Migration decrypts the old snapshot in memory, re-encrypts it for the team,
and verifies the bytes with the new operator key before publishing.
The old provider rejects the new branch layout. If every identity capable
of decrypting a snapshot is lost, its Git history alone cannot recover it.
