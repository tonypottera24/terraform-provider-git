---
page_title: "Recover a removed resource binding"
---

# Recover a removed resource binding

If [`terraform state rm`](https://developer.hashicorp.com/terraform/cli/commands/state/rm)
removed an address by mistake, you can use Git history to identify the
object and [import](https://developer.hashicorp.com/terraform/cli/commands/import)
it into **current** state. This recovers one binding. It cannot undo changes
to infrastructure. To replace all bindings, see
[Restore a historical state snapshot](restore-snapshot.md).

Use this procedure only if the object still exists, its resource supports
import and no other address or state manages it. If the address was moved,
investigate the move before importing anything. Stop if the object was
deleted, replaced or reassigned.

## Preserve the recovery point

**Before editing state**, run [`doctor`](../index.md#check-an-existing-branch)
and save the full unlocked commit ID with the remote and branch name.
Retain access to the decryption keys enrolled at that commit. On the
[pinned CLI](cli-support.md#backups-and-recovery), a successful edit
can leave no local backup.

**During recovery**, pause all writers, including automation. Discard
outstanding plans. Use the current reviewed configuration and recipients
in an initialized checkout with `require_existing = true`. Run `doctor`
again. Stop on any error, including a lock. Record this second commit ID
as the current tip.

The examples use Bash, Git, jq, the `origin` remote and the
`terraform_data.example` resource from the [setup guide](../index.md).
Use one private Bash session with tracing and log capture disabled.
Stop if any step fails. Fetching a plaintext branch puts its state history
in your local Git object database. Protect the checkout and its backups.

## Read the earlier commit

Fetch the branch without switching your working tree. Compare the printed
tip with the current commit from `doctor`. Stop if they differ.

```bash
set -euo pipefail
ref=refs/heads/state/demo
git fetch --no-tags origin "$ref"
reviewed=$(git rev-parse --verify 'FETCH_HEAD^{commit}')
printf '%s\n' "$reviewed"
git log --first-parent --format='%H %s' "$reviewed"
```

Use the full pre-edit commit ID. If you missed recording it, inspect the
history for the last unlocked snapshot before the unwanted change.
Locking and unlocking also create commits, so counting back one commit
can select the wrong state. Verify the earlier commit belongs to this
branch and has a snapshot with no `terraform.tflock`.

```bash
read -r -p 'Earlier unlocked commit ID: ' prior
test "$(git rev-parse --verify --end-of-options "$prior^{commit}")" = "$prior"
git merge-base --is-ancestor "$prior" "$reviewed"
lock=$(git ls-tree --name-only "$prior" -- terraform.tflock)
test -z "$lock"
git ls-tree --name-only "$prior"
terraform state pull | jq -e '{lineage, serial}'
terraform state list
summary='. as $state | .resources[]
  | select(.module == null and .mode == "managed" and .type == "terraform_data" and .name == "example")
  | select((.instances | length) == 1 and .instances[0].index_key == null)
  | {lineage: $state.lineage, serial: $state.serial, id: .instances[0].attributes.id}'
```

Choose one command below. Both show only the historical lineage, serial
and ID for this single, unindexed example. Adapt the lookup for your
resource address and instance. Keep the current `.age-recipients` intact.

For **encrypted state**, use an authorized recovery identity that could
read that earlier snapshot. Set `identity` to the path of its protected
identity file outside the checkout. These commands use age 1.4.0. The age
CLI cannot use the provider's OS keyring entry directly. If no such file
is available, stop and involve the recovery key holder. Do not export a
device key or add a new recipient to recover old ciphertext.

```bash
git cat-file blob "$prior:terraform.tfstate.age" |
  age --decrypt -i "$identity" |
  jq -e "$summary"
```

For **plaintext state** (`encrypt = false`), use the unencrypted blob.

```bash
git cat-file blob "$prior:terraform.tfstate" |
  jq -e "$summary"
```

## Reattach the object

Require one result with a nonempty ID. Check that the lineage matches,
the earlier serial is lower and the address is absent from current state.
Verify the historical ID against the actual object and its account or
project. Consult the resource provider for the import ID format. Some
resources require a composite ID.

Keep writers paused. The last tip comparison catches changes during review.
Terraform takes a lock during import but cannot pin the reviewed Git commit.
If you cannot exclude other writers between those steps, stop here.

```bash
read -r -p 'Verified import ID: ' id
current=$(git ls-remote --exit-code --refs origin "$ref" | cut -f1)
if [[ -n "$id" && -n "$reviewed" && "$current" == "$reviewed" ]]; then
  terraform import terraform_data.example "$id"
else
  echo 'Stop and review the branch and import ID again.' >&2
  exit 1
fi
```

If another writer acquired the lock or already restored the address,
inspect the latest state before taking any further action. Never force
a push or reset the branch to the old commit.

## Verify the result

```bash
terraform state list -id="$id"
result=0
terraform plan -detailed-exitcode || result=$?
printf 'Plan exit code %s\n' "$result"
```

Confirm the address, unchanged lineage, increased serial and unrelated
bindings from a second checkout. Verify the current recipients and run
`doctor` again. Resume writers only after reviewing the plan. Exit 0 means
no changes, 1 means an error and 2 means there are changes to review.

In the example, import recovered the ID but left the configured `input`
unset. The plan proposed one in-place update. After applying only that
reviewed change in the test environment, a fresh plan returned 0. Stop
and investigate any unexpected creation, replacement or deletion.
