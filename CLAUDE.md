# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Feature delivery workflow

Every feature/fix follows the gates below. No shortcuts: each gate must close before the next opens.

1. **Branch.** Create `feat/...`, `fix/...`, etc. from a freshly pulled `main`. Never work on `main` directly.
2. **Contract first.** A change in behaviour starts in `docs/dev/contract.md`: a new or changed `M-` (must) or `N-` (must not) item, then a test that pins it.
3. **TDD implementation.** Red → Green → Refactor, strictly. Write a failing test FIRST, run it, watch it fail by assertion (not by a compile error), then write the minimum code to pass. No implementation lands without a test that fails without it and passes with it.
4. **Mutation proof for every `N-` item.** Disable the guard the item relies on, confirm `git diff` is non-empty and the code compiles, run the pinning test in isolation (`go test -run '^TestName$' ./pkg/`, or `helm unittest --file tests/<suite>_test.yaml charts/robotlb` for a chart case), see it fail, restore. The pull request body carries the table of mutation → failing test.
5. **Local CI gates.** Run every check from `Pull Request Guidelines → Local CI Checks` for the files you touched; everything must pass before the next step.
6. **Double pre-merge review LGTM.** Run the pre-merge review pass against the branch until it returns LGTM twice in a row on the same pushed SHA. Any new commit resets the counter to zero.
7. **Open PR as draft.** `gh pr create --draft` with the body filled per `.github/pull_request_template.md`. Wait for CI green.
8. **Merge.** Only with the maintainer's explicit approval, with a merge commit: `gh pr merge --merge --delete-branch`. Never `--squash` (it collapses the curated commit history) and never `--rebase` (GitHub rewrites the commits and drops their signatures).

**User-facing docs are part of the change, not a follow-up.** Any PR that changes something a user can observe (a flag, an environment variable, an annotation, a default, a chart value, an install step) MUST update `README.md` and the relevant `docs/` pages in the same PR. `README.md` describes only the product's current behaviour: no "changed in vX" narration, that belongs in release notes and git history.

## Project Overview

go-robotlb implements `Service` type `LoadBalancer` with Hetzner Cloud Load Balancers that target bare-metal (Robot) node IPs. The goal is that existing installations switch to it by swapping the image and keep their balancers.

**The external interface is load-bearing.** Users swap the image and keep their configuration, so these never change without a migration story: the 15 `ROBOTLB_*` environment variables and their defaults, the `robotlb/*` annotation keys, the `robotlb/finalizer` finalizer, the `robotlb/service-uid` label on Hetzner balancers, balancer names (`<cluster>.<service>.<namespace>`, cut with a `-%016x` FNV-1a 64 suffix), the class `robotlb`, and the `SyncLoadBalancerFailed` event.

## Build and Development Commands

```bash
# Build binary
make build

# Run unit tests with the race detector
go test -race ./...

# Run a single test
go test -run '^TestName$' ./internal/config/

# Run every test including the envtest suites (downloads a control plane)
make test-envtest

# Run the end-to-end tests: the chart on kind against the fake Hetzner Cloud API
make test-e2e

# Check the contract catalogue against the tests
make check-contract

# Run linter (all errors must be fixed before committing)
make lint

# Lint markdown files
make lint-md

# Build container
make container
```

## Architecture

| Package | Responsibility |
| --- | --- |
| `cmd/robotlb`, `cmd/robotlb/cmd` | cobra root command; version via ldflags |
| `internal/config` | flags and `ROBOTLB_*` environment variables through viper, parsing and validation |
| `internal/logging` | slog handler setup, log level parsing, and the token redaction that every log line, every event and every error the reconciler returns go through |
| `internal/controller` | controller-runtime manager and the Service reconciler: which Services it serves, the finalizer, the status and events, and the Node and EndpointSlice watches that enqueue the Services they affect |
| `internal/hetzner` | the `Balancers` interface the reconciler drives Hetzner Cloud through, and its hcloud-go client: find, adopt or create, converge and release balancers with their services, certificates, Primary IPs and reverse DNS, with the retry policy and request metrics |
| `internal/naming` | default and legacy names of balancers |
| `internal/ratelimit` | the gate that holds every Hetzner request back after a 429 |
| `internal/targets` | which nodes and addresses a balancer targets |
| `internal/annotations` | the `robotlb/*` annotations and ports of a Service, read over the configured defaults into balancer settings |
| `internal/memo` | the fingerprint of each service's last successful reconcile, so an unchanged service costs no Hetzner request until its resync |
| `test/fakehcloud` | in-memory Hetzner Cloud API for tests: a request journal, seeding, scripted faults, and a manual clock, also driven over HTTP under `/_fake/` |
| `cmd/fakehcloud` | serves `test/fakehcloud` as its own process; image built from `Containerfile.fakehcloud` |
| `test/e2e` | end-to-end tests with the `e2e` build tag: the chart on kind against `cmd/fakehcloud` in the same cluster, run through `make test-e2e` |

### Configuration

Every setting is a flag whose default lives only on the flag. viper reads the flag, else `ROBOTLB_<FLAG>` with `-` as `_` (`--default-lb-type` ↔ `ROBOTLB_DEFAULT_LB_TYPE`). Values are read as strings and parsed strictly by `internal/config`: viper's own `GetInt` parses `010` as octal and `GetBool` turns `yes` into `false` without an error. Never read a setting with viper's typed getters.

### Errors

`github.com/cockroachdb/errors` only (the linter rejects the standard `errors` package and `github.com/pkg/errors`): sentinels as `var ErrX = errors.New(...)`, wrapping with `errors.Wrap(err, "failed to <verb> <noun>")`, classes with `errors.Mark` and `errors.Is`. The Hetzner token never appears literally in an error, log line or event, within the limits N-H5 names, and one shorter than 16 characters is refused at start; `config.Secret` formats, marshals and logs as `[redacted]`.

## Testing Standards

- **Tests are the specification.** Test names state the contract as a sentence (`TestServiceOfAnotherClassGetsNoFinalizer`). Each catalogue item in `docs/dev/contract.md` lists the tests that pin it.
- `github.com/stretchr/testify` (`require` for preconditions, `assert` for checks); table-driven where cases share a shape.
- `t.Parallel()` everywhere except tests that call `t.Setenv`, `internal/controller/e2e_envtest_test.go`, `test/e2e` and `TestServeStopsCleanlyOnSIGTERM`: the suites run one after another because they share one control plane or one cluster and the fake behind it, and that test sends SIGTERM to its own process.
- Kubernetes: `sigs.k8s.io/controller-runtime/pkg/client/fake` with `interceptor.Funcs` for unit tests; envtest suites carry the `envtest` build tag and run through `make test-envtest`.
- A stub ships with a test that pins what the stub does: its `ErrNotImplemented`, with the test name stating what the real implementation must do. The implementing PR replaces that test.

## Linting Configuration

golangci-lint v2 config in `.golangci.yaml` (`default: all` with a short disable list): `funlen` 60 lines/statements, `gocyclo`/`cyclop` 15, `depguard` rejects the standard `errors` package. Test files have relaxed rules for length, duplication and complexity.

**`nolint` policy:** `nolint` directives are last resort. Fix the root cause: extract a helper, hoist a constant, refactor. Only legitimately unfixable cases earn a `nolint`, and each one needs a comment explaining why the linter is wrong for this call site.

## Pull Request Guidelines

### Local CI Checks

Run CI-equivalent checks locally before each push, not just before PR creation. The checks for each kind of changed file are in the table in [CONTRIBUTING.md](CONTRIBUTING.md#local-ci-checks); keep that table the only copy.

### PR Creation

- Use the template from `.github/pull_request_template.md`, fill all sections, and check only the boxes that are actually done
- List the catalogue IDs the PR covers and the mutation table for its `N-` items
- PR text, commit messages and code comments are public: English only, no internal tool names, no infrastructure details

## GitHub Labels

The authoritative source is `.github/labels.yml`, synced by `.github/workflows/labels.yaml`. PRs are labelled automatically by `.github/workflows/pr-labels.yaml`: `kind/*` and `area/*` from the Conventional Commit title, `size/*` from the changed line count. The mapping lives in `.github/scripts/pr-labels.js` (unit-tested with `node --test` in `pr.yaml`); update it together with `.github/labels.yml` when the taxonomy changes. The labeller adds `area/uncategorized` only while the PR carries no `size/*` label, that is until its first completed run, so removing it later sticks while a `size/*` label stays on the PR. It removes a `size/*` label other than the derived one and `area/uncategorized` once the title maps to a real area, and never removes any other label.
