# branch_ref function

Validate a short branch name using the same rules as the `git_branch`
state store and return its full Git reference. This is useful when a CI
condition or repository policy expects a ref starting with `refs/heads/`.

```hcl
output "state_ref" {
  value = provider::git::branch_ref("state/network")
}
```

The result is `refs/heads/state/network`.

## Signature

```text
branch_ref(branch string) string
```

Use the same short name in `branch_ref`, `git_branch` and the provider's
`-branch` flag. The result is a full Git ref. Passing that result back
as a branch name in alpha.6 adds the prefix a second time.

Starting with alpha.7, the function rejects inputs starting with `refs/`,
including branch, tag and remote-tracking refs. A name such as `team/refs/heads/demo`
still works because the prefix occurs inside the name.

An empty name, a leading dash or a name rejected by `git check-ref-format`
produces an error. This function requires the Git executable. It does
not contact a remote or check whether the branch exists.
