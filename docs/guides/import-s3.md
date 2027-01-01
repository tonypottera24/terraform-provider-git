---
page_title: "Import state from S3"
---

# Import state from S3

Use `import-s3` once to copy the current version of one S3 state object to
a **new branch in a private Git repository**. The command preserves the
snapshot byte for byte, including its lineage, serial, outputs and provider
data. By default it encrypts the snapshot in memory. On success it prints
the verified Git commit ID.

!> **Pause all writers before selecting the version.** The importer only
reads from S3. It checks for a lock but cannot prevent a new
writer from starting. Keep automation paused until you have verified the
copy and retired the old configuration.

## Check prerequisites

- Use the [pinned Terraform alpha and provider](../index.md) in a fresh
  checkout. Keep the existing S3 checkout available for verification. Use
  the same Terraform configuration, input variables and resource provider
  versions in both. Discard plans saved before the switch.
- The source must be a Terraform v4 snapshot for the default workspace
  with a current, non-null [S3 version ID](https://docs.aws.amazon.com/AmazonS3/latest/userguide/versioning-workflows.html).
  Use the exact object key from the S3 configuration. The command checks
  the [native S3 lock file](https://developer.hashicorp.com/terraform/language/backend/s3#state-locking)
  at `<key>.tflock`. It cannot check DynamoDB locks.
- Configure the AWS SDK's [region and credential chain](https://docs.aws.amazon.com/sdk-for-go/v2/developer-guide/configure-gosdk.html)
  for the source account. The importer does not read backend HCL or assume
  a role specified there. Grant `s3:GetObject` for the state and lock objects
  and `s3:ListBucket` to distinguish a missing lock from denied access.
  Grant `kms:Decrypt` for the source key if required. No S3 write or delete
  permission is needed.
- Follow the [installation instructions](../index.md) to install the
  provider and set `$tool` in the new checkout. Remove the S3 backend block
  from that checkout before the first init. Add the Git state store only
  after import. Keep the existing dependency locks for all other providers.
  For encrypted state, prepare and review [the recipient list](keys.md) in
  the new root module. Check that Git can read and write the intended
  private SSH remote.

## Choose the Git storage format

The examples below use age. To import plaintext, use a [build with the
encryption option](../index.md#state-store-settings) and skip age setup.
Append `-encrypt=false` to **both** `import-s3` and `doctor`, and set
`encrypt = false` in the destination `state_store` block. The flag has no
effect on S3 permissions, version checks, locks or source encryption.

!> **The first push of a plaintext import exposes all state values to every
repository reader.** Even a failed post-import check can leave that commit
in Git history. Verify repository access before starting the import.

## Copy the snapshot

After the last S3 operation completes, confirm that the original checkout
has the expected resources and a clean plan. Review the current object
version using the AWS CLI or S3 console. This example uses a Git remote
named `states` and an unused branch named `state/network`.

```sh
aws s3api head-object --bucket example-state --key network/terraform.tfstate \
  --query VersionId --output text
git remote get-url states
git ls-remote --refs states refs/heads/state/network
```

Verify the bucket and key. The Git lookup must succeed and return no ref.
Replace `REVIEWED_VERSION_ID` with the exact S3 version you reviewed. Run
the following command from the new checkout **before** any plan or apply
against the new branch. Even a plan can create an empty state branch.

```sh
"$tool" import-s3 -bucket example-state -key network/terraform.tfstate \
  -version-id REVIEWED_VERSION_ID -remote states -branch state/network
```

The importer checks the current object version and lock before reading,
before publishing and after reading the commit back. One conditional push
creates the snapshot and, for encrypted state, its public recipient list. An
existing branch, even an empty state, stops the import. The command leaves
the S3 object and its history in place. It copies only the selected current
snapshot.

## Verify and switch

Add this block **inside** `terraform` in the new checkout. Match the
import command exactly. The remote defaults to
`origin` when omitted.

```hcl
state_store "git_branch" {
  provider "git" {}
  remote           = "states"
  branch           = "state/network"
  require_existing = true
}
```

```sh
"$tool" doctor -remote states -branch state/network
```

Compare the commit reported by `doctor` with the commit printed by
`import-s3`. Stop if they differ. If they match, initialize the checkout
and verify the imported state.

```sh
terraform init
terraform state list
terraform plan -detailed-exitcode
```

Compare the resource addresses with the original checkout and require exit code
0 from the plan. Verify access from a second checkout. Review and commit
the new configuration, dependency lock and any public recipient list. Only
resume writers using that revision. Keep the old S3 state protected and
disable writes through the old configuration.

## If a check fails

Keep writers paused. Check the exact remote ref and the S3 version and
lock. If the command reports a published or unconfirmed commit ID, inspect
it before retrying. A failed verification can leave a valid
commit on Git. The importer never deletes or overwrites that branch.
When the source changes, review it again and choose a new, unused branch.
If Git has already accepted an infrastructure change, reconcile that change
before considering the older S3 snapshot. Never apply against both copies.
