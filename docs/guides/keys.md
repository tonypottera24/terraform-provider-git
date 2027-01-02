---
page_title: "Manage state keys"
---

# Manage state keys

This guide applies to encrypted branches. For [plaintext branches](../index.md#state-store-settings),
skip key setup and recipient changes.

Git uses SSH for repository access. Each person, device, and CI environment
uses a separate [age hybrid identity](https://age-encryption.org/) to decrypt
state. Anyone with an enrolled private key and a copy of the ciphertext can
read that snapshot. Git access alone does not grant decryption.

## Existing encrypted branches

The state branch must contain `.age-recipients` alongside the encrypted
snapshot. If the list is missing, stop. Check the branch and its history
before attempting a write. `rekey` requires an existing list.

If you still use the alpha.1 shared key format, complete the
[alpha.8 conversion procedure](https://github.com/tonypottera24/terraform-provider-git/blob/v0.1.0-alpha.8/docs/guides/keys.md#migrate-from-010-alpha1)
with the alpha.8 executable before upgrading. Terraform's
`state migrate` cannot convert encryption formats.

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

Use `-remote states` if the configured remote is `states`. The `rekey`
command takes the branch and remote explicitly and does not read your HCL.
A changed tip, active lock, or unchanged list stops the operation. A single
conditional Git push updates the ciphertext and public list together.
The command prints the new commit ID. If a push cannot be confirmed,
inspect the remote before retrying.

Update all checkouts and verify access from a second authorized identity
with `terraform state list`. Resume writers after verifying the new tip.
Previous commits retain their original recipients. Removing a key does
not revoke access to historical snapshots or previously copied data.
Rotate any credentials a former reader should no longer have.
