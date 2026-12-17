# Contributing

Thank you for your interest in contributing to go-robotlb!

## Code of Conduct

Be respectful and constructive in all interactions. We welcome contributors of all experience levels.

## How to Contribute

### Reporting Issues

- Search existing issues before creating a new one
- Use the issue templates for bug reports and feature requests
- Provide as much detail as possible (versions, logs, reproduction steps)

### Submitting Pull Requests

1. Fork the repository
2. Create a feature branch from `main`
3. Make your changes, tests first
4. Ensure tests pass and linting is clean
5. Submit a pull request

## Development Setup

```bash
git clone https://github.com/aenix-io/go-robotlb.git
cd go-robotlb
make check-deps  # verify required tools are installed
make build       # build the controller binary
make test        # run unit tests
make lint        # run linter
```

Run `make help` to see all available targets.

## End-to-end tests

`make test-e2e` reuses the kind cluster named by `E2E_CLUSTER` (`robotlb-e2e` by default). By default, runs using the same cluster are serialized by `/tmp/go-robotlb-<cluster>.lock`; a waiting run names the lock's owner PID. If that PID is not running or now belongs to another process, the run refuses the stale lock and prints the recovery command `rm -r /tmp/go-robotlb-<cluster>.lock`. It does the same when the pid file holds something other than a PID. A lock without an owner PID waits and prints the same command for recovery after an interrupted run, also when the lock loses its owner while a run waits. Other users can read the lock whatever the umask, so their runs name its owner too. Where /proc hides other users' processes (hidepid), a run cannot tell whether another user's PID was reused, and keeps waiting for it. Only its owner or root can remove another user's lock, and the printed command says so. Runs on different `E2E_CLUSTER` names share nothing that collides: by default each cluster gets its own image tags (`robotlb:<cluster>` and `fakehcloud:<cluster>`, set by `E2E_TAG`), its own kubeconfig in `tmp/<cluster>.kubeconfig`, and its own host port for the fake. Running several kind clusters at once may need a higher `fs.inotify.max_user_instances` on the host or VM, see [kind's known issues](https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files). `make test-e2e` reads the fake's address with `docker port`, as the host port the control plane publishes for NodePort 30080; `E2E_FAKE_URL` overrides it. A new cluster gets a free port that kind picks, and a cluster that was created with host port 30080 keeps using that port without being recreated. `make e2e-down` takes the same lock, deletes the cluster and its kubeconfig, and then removes its two images, so clusters that run side by side need different `E2E_TAG` values, as they have by default.

## Local CI Checks

Before pushing, run the checks for the files you changed. Each command, or the workflow step it names, runs exactly the check on its row.

| Changed files | Check | Command |
| --- | --- | --- |
| `*.go`, `go.mod`, `go.sum`, `.golangci.yaml`, `docs/dev/contract.md`, `docs/configuration.md`, `docs/annotations.md`, `charts/robotlb/tests/*_test.yaml` | unit tests with the race detector, the configuration reference against the flags, the annotation reference against the annotation keys, the contract check and golangci-lint | `make ci-go` |
| `*.go`, `go.mod`, `go.sum` | `go.mod` and `go.sum` are tidy | `go mod tidy -diff` |
| `docs/dev/contract.md`, `*_test.go`, `charts/robotlb/tests/*_test.yaml` | the contract check | `make check-contract` |
| `*.go`, `go.mod`, `go.sum` | every test, the envtest suites included, against a control plane `setup-envtest` downloads | `make test-envtest` |
| `*.go`, `go.mod`, `go.sum`, `charts/robotlb/**`, `test/e2e/**`, `hack/check-kubeconfig.sh`, `hack/e2e-lock.sh`, `Makefile`, `Containerfile`, `Containerfile.fakehcloud`, `.containerignore` | the chart on a kind cluster against the fake Hetzner Cloud API, with both images built from the tree; needs docker, kubectl and helm | `make test-e2e` |
| `hack/*.sh`, `charts/robotlb/**`, `Makefile` | the `*_test.sh` next to each script | `make test-scripts` |
| `hack/*.sh` | shellcheck | `shellcheck hack/*.sh` |
| `charts/robotlb/**` | the helm-unittest suites | `make helm-test` |
| `charts/robotlb/**` | helm lint and chart-testing lint | `make helm-lint` |
| `charts/robotlb/values.yaml`, `charts/robotlb/values.schema.json` | `values.yaml` is valid against the schema | `make helm-schema` |
| `charts/robotlb/**` | `README.md` is what helm-docs generates | `make helm-docs && git diff --exit-code charts/robotlb/README.md` |
| `.github/workflows/**` | actionlint | `actionlint` |
| `.github/workflows/**`, `.github/zizmor.yml` | zizmor in the regular persona, with online audits disabled | `make lint-zizmor` |
| `.github/workflows/**` | every job that runs steps carries `timeout-minutes` | the "Every workflow job carries a timeout" step of `.github/workflows/pr.yaml` |
| `.github/scripts/**`, `.github/workflows/**`, `.github/labels.yml`, `renovate.json`, `Makefile`, `go.mod` | the PR labeller tests and Renovate pin checks over the workflows and the Makefile. Every pin needs a `# renovate: datasource=... depName=...` comment on the line directly above it, except `go-version` and `python-version`. Supported shapes are an indented `version:`, `<name>-version:` or `<name>_version:` input with an unquoted or single-quoted value on the same line, an uppercase `*_VERSION="..."` assignment at the start of a line, an uppercase `*_VERSION ?= value` assignment at the start of a Makefile line, and a digest-pinned `*_IMAGE="..."` assignment. Uppercase `*_VERSION:` and `*_IMAGE:` env keys cannot be tracked and need an entry in `envVersionExemptions`, which exempts a name in every form. It holds only `ENVTEST_K8S_VERSION`, which follows `k8s.io/api` in `go.mod` instead of a release feed, so every literal `ENVTEST_K8S_VERSION` must be on the `k8s.io/api` minor. Values containing `$` are skipped as dynamic. A name directly after `${` or `$(` is a reference unless a default or an assignment with a literal follows it; a name elsewhere inside an expansion may be read as a pin and then fails the test, so rewrite the line or add an exemption. Quoted lowercase keys, values on the next line and lowercase shell variables are not scanned, so the test does not flag them; block-scalar values are not supported. The fixtures in `.github/scripts/renovate.test.js` are the reference | `node --test .github/scripts/*.test.js` |
| `**/*.md`, `.markdownlint-cli2.yaml` | markdownlint | `make lint-md` |
| `Containerfile`, `.containerignore`, `*.go`, `go.mod`, `go.sum` | the image builds for the local architecture; CI builds amd64 and arm64 | `make container` |
| `Containerfile.fakehcloud`, `cmd/fakehcloud/**`, `test/fakehcloud/**`, `.containerignore`, `go.mod`, `go.sum` | the image of the fake Hetzner Cloud API builds for the local architecture | `make container-fakehcloud` |
| `renovate.json` | the Renovate config validator in strict mode | the "Run renovate-config-validator" step of `.github/workflows/renovate-config.yaml` |
| `.github/labels.yml` | description length, colour format, and names and aliases used once | the "Validate labels.yml" step of `.github/workflows/labels.yaml` |
| any file | Trivy finds no CRITICAL or HIGH secret and no fixed CRITICAL or HIGH vulnerability | the "Run Trivy vulnerability scanner (filesystem)" step of `.github/workflows/pr.yaml` |

## The Contract

Tests are the specification. [docs/dev/contract.md](docs/dev/contract.md) lists every behaviour the controller and its chart must have (`M-` items) and every thing they must never do (`N-` items), each with the Go tests or chart test cases that pin it. On a pull request, a test the base branch lists must stay listed under some item for as long as it exists, and every item of the base branch must stay in the contract. `hack/check-contract.sh` checks the catalogue against the tests; its header lists every way the check fails. A new behaviour gets a catalogue item and a failing test before its implementation.

A test that pins a `N-` item must be shown to fail when the guard it protects is removed: the pull request carries a table of each mutation and the test that went red.

## Commit Message Format

We use [Conventional Commits](https://www.conventionalcommits.org/):

```text
type(scope): brief description

Optional longer explanation.

Signed-off-by: Your Name <your@email.com>
```

### Sign-off

- **Sign off every commit** with `git commit --signoff`, which adds the `Signed-off-by` line. The sign-off certifies the [Developer Certificate of Origin](https://developercertificate.org/): you have the right to submit the change under the project license. Maintainers do not merge commits without it.

### Types

| Type | Description |
| --- | --- |
| `feat` | New feature |
| `fix` | Bug fix |
| `docs` | Documentation changes |
| `refactor` | Code refactoring |
| `test` | Adding or updating tests |
| `chore` | Maintenance tasks |
| `ci` | CI/CD changes |
| `perf` | Performance improvements |
| `build` | Build system changes |

### Examples

```text
feat(controller): release balancers of services that change class

fix(hetzner): retry a locked balancer before giving up

test(config): pin the ROBOTLB_* environment variable names
```

## Pull Request Process

1. **Title**: Use conventional commit format
2. **Description**: Fill out the PR template completely
3. **Tests**: Add tests for new functionality, and catalogue items for new behaviour
4. **Linting**: Ensure `make lint` passes with no errors
5. **Merging**: Pull requests are merged with a merge commit, never squashed or rebased, so signed commits land unchanged

## Code Style

- Follow standard Go conventions; `golangci-lint` enforces the rest (config in `.golangci.yaml`)
- Errors come from `github.com/cockroachdb/errors`: sentinels with `errors.New`, wrapping with `errors.Wrap`, classes with `errors.Mark` and `errors.Is`; the standard `errors` package is rejected by the linter
- Logging uses `log/slog`
- Tests use `testify`, are table-driven where cases share a shape, and call `t.Parallel()` unless they set environment variables

If you must disable a linter, always provide an explanation:

```go
//nolint:funlen // controller setup requires multiple initialization steps
func Run(ctx context.Context, cfg *Config) error {
```

## License

By contributing, you agree that your contributions will be licensed under the Apache License 2.0.
