---
page_title: "Restore a historical state snapshot"
---

# Restore a historical state snapshot

Use this emergency procedure only when you need to replace **all** state
on an existing `git_branch` branch. If you removed one address by mistake,
[import that object into current state](recover-binding.md) instead.
Restoring state leaves real infrastructure unchanged. A later apply could
recreate, replace or destroy resources if the snapshot no longer matches them.

Terraform normally rejects an older snapshot. HashiCorp [discourages
`state push -force`](https://developer.hashicorp.com/terraform/cli/commands/state/push)
because it bypasses both lineage and serial checks. It can also reuse an
earlier serial. In a drill with Terraform `1.17.0-alpha20260827` and
`tonypottera24/git` `0.1.0-alpha.8`, restoring serial 1 over serial 3
produced serial 2 in both storage modes.

## Stop writers and verify the destination

1. Pause CI, scheduled jobs and other operators. Let active operations
   finish. Discard all saved plans, including queued runs. Keep writers
   paused through verification. **Stop if you cannot exclude other writers.**
   Terraform locks the push but cannot require that the branch still points
   to the commit you reviewed when it acquires the lock.
2. Use an initialized checkout with the current configuration, dependency
   lock, encryption mode and recipients. Confirm the account, root module,
   default workspace, SSH remote and branch. Set
   [`require_existing = true`](../index.md#check-an-existing-branch) and
   finish initialization before recording the tip. Require an unlocked
   branch with a readable snapshot. Stop if a previous write has an
   [unknown outcome](cli-support.md#if-ssh-disconnects-during-apply).
3. Use one private Bash session with tracing and logging disabled. All
   local snapshots can contain plaintext secrets even on encrypted branches.
   Set `backup_dir` to the absolute path of a protected directory outside
   any checkout or synced folder. Use the installed provider executable as
   [`$tool`](../index.md#install-the-provider). Stop on any error.

The example uses Git, jq, GNU `sha256sum` and, for encrypted state, age
1.4.0. Match the example remote `origin`, branch `state/demo` and
`encrypt` to your HCL. The `doctor` command reads its arguments independently
of Terraform. Use `encrypt=false` for plaintext. Protect the checkout before
fetching a plaintext branch. Git copies the state history into its local
object database.

```bash
set -euo pipefail
umask 077
remote=origin
branch=state/demo
encrypt=true
ref="refs/heads/$branch"
work=$(mktemp -d "${backup_dir:?Set backup_dir first}/restore.XXXXXXXX")
"$tool" doctor -remote "$remote" -branch "$branch" -encrypt="$encrypt"
read -r -p 'Full unlocked commit ID from doctor: ' reviewed
test -n "$reviewed"
git fetch --no-tags "$remote" "$ref"
test "$(git rev-parse --verify 'FETCH_HEAD^{commit}')" = "$reviewed"
terraform state pull > "$work/before.tfstate"
test -s "$work/before.tfstate"
git log --first-parent --format='%H %s' "$reviewed"
```

Keep the [pulled backup](https://developer.hashicorp.com/terraform/cli/commands/state/pull)
and record the reviewed commit, remote and branch. The file
`.terraform/terraform.tfstate` contains initialization metadata.

## Read the historical snapshot

Choose a trusted, unlocked commit before the unwanted edit. Lock and
unlock operations also create commits. Check the actual snapshot at the
chosen commit before writing anything. Never reset or force-push the Git branch.

For encrypted state, set `identity` to a protected age identity file that
can decrypt the historical snapshot. The age CLI cannot read the provider's
OS keyring. If no historical key is available, stop and contact the
[recovery key holder](keys.md). Keep the current `.age-recipients` file.

```bash
read -r -p 'Full earlier unlocked commit ID: ' prior
verified=$(git rev-parse --verify --end-of-options "$prior^{commit}")
test "$verified" = "$prior"
git merge-base --is-ancestor "$prior" "$reviewed"
lock=$(git ls-tree --name-only "$prior" -- terraform.tflock)
test -z "$lock"
if [[ "$encrypt" == true ]]; then
  git cat-file blob "$prior:terraform.tfstate.age" |
    age --decrypt -i "${identity:?Set the historical identity file}" > "$work/earlier.tfstate"
else
  git cat-file blob "$prior:terraform.tfstate" > "$work/earlier.tfstate"
fi
(cd "$work" && sha256sum before.tfstate earlier.tfstate > SHA256SUMS)
jq -s -e '
  length == 2 and
  all(.[]; .version == 4 and (.lineage | type == "string" and length > 0)
    and (.serial | type == "number" and . >= 0)
    and (.resources | type == "array") and (.outputs | type == "object")) and
  .[0].lineage == .[1].lineage and .[0].serial > .[1].serial
' "$work/before.tfstate" "$work/earlier.tfstate"
```

Require `true`. Review both files privately. Match resource addresses,
IDs, provider configurations and outputs to the actual deployment.
Account for every change since the earlier commit. Stop if a newer binding
must survive, an object changed ownership, or you cannot reconcile the
differences. Do not edit the serial or lineage to pass a check.

## Write the reviewed snapshot once

Proceed only after approving the entire replacement and confirming the
backup is readable. The final tip check catches changes during review.
It cannot close the gap between that check and lock acquisition.
Keep Terraform locking enabled.

```bash
read -r -p 'Confirm full replacement by typing the earlier commit ID: ' confirm
test "$confirm" = "$prior"
(cd "$work" && sha256sum --check --strict SHA256SUMS)
current=$(git ls-remote --exit-code --refs "$remote" "$ref" | cut -f1)
if [[ -n "$reviewed" && "$current" == "$reviewed" ]]; then
  terraform state push -lock=true -force "$work/earlier.tfstate"
else
  echo 'Stop. Review the new tip and take a fresh backup.' >&2
  exit 1
fi
```

If the push fails or the connection drops, keep writers paused. Check
the remote commits, lock and latest readable snapshot before deciding
what happened. A write may already have succeeded. Do not repeat the push
or force-unlock on the strength of a client error.

## Verify before resuming

```bash
"$tool" doctor -remote "$remote" -branch "$branch" -encrypt="$encrypt"
git fetch --no-tags "$remote" "$ref"
restored=$(git rev-parse --verify 'FETCH_HEAD^{commit}')
test "$restored" != "$reviewed"
git merge-base --is-ancestor "$reviewed" "$restored"
git diff --quiet "$reviewed" "$restored" -- .age-recipients
terraform state pull > "$work/after.tfstate"
jq -s -e '
  length == 2 and .[0].lineage == .[1].lineage and
  .[0].resources == .[1].resources and .[0].outputs == .[1].outputs
' "$work/earlier.tfstate" "$work/after.tfstate"
jq '{lineage, serial}' "$work/after.tfstate"
```

Require `true` and record the new commit and serial. Verify the same
bindings from a second initialized checkout. Run a fresh
[`terraform plan -detailed-exitcode`](https://developer.hashicorp.com/terraform/cli/commands/plan)
there. Exit 0 means no changes, 1 means an error and 2 means changes
need review. Keep writers paused if any check fails or the plan shows
unexplained changes. Never apply a saved plan from before the recovery.

Retain the protected backup according to your recovery policy. Remove
temporary plaintext copies when you finish the review.
