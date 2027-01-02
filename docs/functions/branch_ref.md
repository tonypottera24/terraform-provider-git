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

Pass the short name without a `refs/heads/` prefix. Use the same short
name in `git_branch`. Passing the function result back as a branch name
adds the prefix a second time and selects a different branch.

An empty name, a leading dash or a name rejected by `git check-ref-format`
produces an error. This function requires the Git executable. It does
not contact a remote or check whether the branch exists.
