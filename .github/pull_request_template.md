# Pull Request

## Summary

Brief description of what this PR does and why.

## Changes

- List the key changes in this PR
- Focus on what changed and why, not how

## Contract

- Catalogue items this PR covers (`docs/dev/contract.md` IDs), or "none"
- Mutation table for every MUST NOT item it covers: the mutation that disables the guard, and the test that fails

## Testing

- [ ] Unit tests pass locally (`go test -race ./...`)
- [ ] envtest suites pass locally (`make test-envtest`)
- [ ] Linters pass locally (`make lint`)
- [ ] Contract check passes (`make check-contract`)
- [ ] Markdown linting passes (`make lint-md`)

## Documentation

- [ ] README updated (if needed)
- [ ] CLAUDE.md updated (if workflow/standards changed)

## Checklist

- [ ] Commit messages follow semantic format (`type(scope): description`)
- [ ] Every commit is signed off and discloses AI assistance per [Sign-off and AI Disclosure](https://github.com/aenix-io/go-robotlb/blob/main/CONTRIBUTING.md#sign-off-and-ai-disclosure)
- [ ] No secrets or credentials in code
- [ ] Breaking changes documented (if any)

## Additional Notes

Any additional information reviewers should know.
