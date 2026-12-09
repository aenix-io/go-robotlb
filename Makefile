# Makefile for go-robotlb
# Run `make help` to list all available targets.

VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
GITSHA      := $(shell git rev-parse HEAD 2>/dev/null || echo "unknown")
LDFLAGS     := -X main.Version=$(VERSION) -X main.Gitsha=$(GITSHA)
BIN_DIR     := bin

# The control plane the envtest suites run against. Keep it on the minor of
# the k8s.io/* modules in go.mod.
ENVTEST_K8S_VERSION ?= 1.37.0
# renovate: datasource=go depName=sigs.k8s.io/controller-runtime/tools/setup-envtest
SETUP_ENVTEST_VERSION ?= v0.25.3

.PHONY: all build test test-race test-coverage test-envtest test-scripts lint lint-fix lint-md \
        check-contract container ci-go check-deps help

all: build

##@ Build

build: ## Build the controller binary
	go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/robotlb ./cmd/robotlb

##@ Testing

test: ## Run unit tests
	go test ./...

test-race: ## Run unit tests with race detector
	go test -race ./...

test-coverage: ## Run unit tests with coverage report (coverage.out)
	go test -coverprofile=coverage.out ./...

test-envtest: ## Run every test, envtest suites included, against a local control plane
	GOBIN=$(CURDIR)/$(BIN_DIR) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(SETUP_ENVTEST_VERSION)
	KUBEBUILDER_ASSETS="$$($(BIN_DIR)/setup-envtest use -p path $(ENVTEST_K8S_VERSION))" && \
		export KUBEBUILDER_ASSETS && \
		go test -race -tags envtest ./...

test-scripts: ## Run the tests of the hack/ scripts
	./hack/check-contract_test.sh

##@ Contract

check-contract: ## Check docs/dev/contract.md against the Go tests (CONTRACT_STRICT=1 fails on pending items)
	./hack/check-contract.sh

##@ Linting

GOLANGCI_LINT := GOMEMLIMIT=8GiB golangci-lint run --timeout=15m --build-tags envtest

lint: ## Run golangci-lint
	$(GOLANGCI_LINT)

lint-fix: ## Run golangci-lint with auto-fix
	$(GOLANGCI_LINT) --fix

lint-md: ## Lint all Markdown files
	markdownlint-cli2 '**/*.md'

##@ Container

container: ## Build the container image
	podman build --tag robotlb:dev --file Containerfile .

##@ CI

ci-go: ## Run all Go CI gates (tests, contract check, lint)
	go test -race ./... && ./hack/check-contract.sh && $(GOLANGCI_LINT)

##@ Misc

check-deps: ## Check all required tools are installed
	@which go > /dev/null 2>&1 && echo "OK: go" || echo "MISSING: go           https://go.dev/dl/"
	@which golangci-lint > /dev/null 2>&1 && echo "OK: golangci-lint" || echo "MISSING: golangci-lint  https://golangci-lint.run/usage/install/"
	@which podman > /dev/null 2>&1 && echo "OK: podman" || echo "MISSING: podman        https://podman.io/getting-started/installation"
	@which markdownlint-cli2 > /dev/null 2>&1 && echo "OK: markdownlint-cli2" || echo "MISSING: markdownlint-cli2  npm install -g markdownlint-cli2"

help: ## Print this help message
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} \
		/^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2 } \
		/^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)
