# Makefile for go-robotlb
# Run `make help` to list all available targets.

VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
GITSHA      := $(shell git rev-parse HEAD 2>/dev/null || echo "unknown")
LDFLAGS     := -X main.Version=$(VERSION) -X main.Gitsha=$(GITSHA)
BIN_DIR     := bin
CHART_PATH  := charts/robotlb

# renovate: datasource=go depName=github.com/norwoodj/helm-docs
HELM_DOCS_VERSION ?= v1.15.1

# The control plane the envtest suites run against. Keep it on the minor of
# the k8s.io/* modules in go.mod.
ENVTEST_K8S_VERSION ?= 1.37.0
# renovate: datasource=go depName=sigs.k8s.io/controller-runtime/tools/setup-envtest
SETUP_ENVTEST_VERSION ?= v0.25.3
# renovate: datasource=go depName=sigs.k8s.io/kind
KIND_VERSION ?= v0.33.0

E2E_CLUSTER  ?= robotlb-e2e
E2E_CONTEXT  := kind-$(E2E_CLUSTER)
# The cluster's own kubeconfig: kind, kubectl, helm and the tests use this
# file and never ~/.kube/config.
E2E_KUBECONFIG := $(CURDIR)/tmp/$(E2E_CLUSTER).kubeconfig
E2E_KUBECTL    := kubectl --kubeconfig "$(E2E_KUBECONFIG)" --context $(E2E_CONTEXT)
# The tag of both images. It follows the cluster by default, so runs on
# different clusters do not build over each other's images on the host.
E2E_TAG      ?= $(E2E_CLUSTER)
# Empty means the host port kind published for the fake's NodePort.
E2E_FAKE_URL ?=
E2E_LOCK     ?= /tmp/go-robotlb-$(E2E_CLUSTER).lock

.PHONY: all build test test-race test-coverage test-envtest test-scripts lint lint-fix lint-md lint-zizmor \
        check-contract container container-fakehcloud ci-go helm-lint helm-test helm-schema helm-docs ci-helm check-deps help \
        e2e-cluster test-e2e e2e-run e2e-down e2e-teardown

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
	GOBIN="$(CURDIR)/$(BIN_DIR)" go install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(SETUP_ENVTEST_VERSION)
	KUBEBUILDER_ASSETS="$$($(BIN_DIR)/setup-envtest use -p path $(ENVTEST_K8S_VERSION))" && \
		export KUBEBUILDER_ASSETS && \
		go test -race -tags envtest ./...

test-scripts: ## Run the tests of the hack/ scripts
	./hack/check-contract_test.sh
	./hack/package-chart_test.sh
	./hack/check-kubeconfig_test.sh
	./hack/e2e-lock_test.sh
	./hack/e2e-isolation_test.sh

##@ End-to-end

# The kubeconfig holds the cluster's admin credentials, so the file the
# redirect creates is private whatever the umask.
e2e-cluster: ## Create the kind cluster of the end-to-end tests unless it exists
	GOBIN="$(CURDIR)/$(BIN_DIR)" go install sigs.k8s.io/kind@$(KIND_VERSION)
	mkdir -p "$$(dirname "$(E2E_KUBECONFIG)")"
	$(BIN_DIR)/kind get clusters | grep --quiet --line-regexp --fixed-strings '$(E2E_CLUSTER)' || \
		$(BIN_DIR)/kind create cluster --name $(E2E_CLUSTER) --config test/e2e/kind.yaml \
			--kubeconfig "$(E2E_KUBECONFIG)" --wait 2m
	umask 077; $(BIN_DIR)/kind get kubeconfig --name $(E2E_CLUSTER) > "$(E2E_KUBECONFIG)"

# The run must leave the user's kubeconfig alone. It does not start while
# ~/.kube/config holds the e2e cluster, and fails when the cluster appears
# there during the run, whoever wrote it. One shell line, so the check
# after the run only follows a check that passed before it.
test-e2e: ## Run the end-to-end tests: the chart on kind against the fake Hetzner Cloud API
	@./hack/check-kubeconfig.sh $(E2E_CONTEXT) || { echo "nothing was run" >&2; exit 1; }; \
		./hack/e2e-lock.sh "$(E2E_LOCK)" $(MAKE) --no-print-directory e2e-run; status=$$?; \
		./hack/check-kubeconfig.sh $(E2E_CONTEXT) || { [ $$? -ne 1 ] || echo "they appeared there during the run" >&2; exit 1; }; \
		exit $$status

# Both images carry the tag E2E_TAG and are never pulled; the fake restarts
# on every run, so the tests start from an empty fake.
e2e-run: e2e-cluster
	docker build --tag robotlb:$(E2E_TAG) --file Containerfile .
	docker build --tag fakehcloud:$(E2E_TAG) --file Containerfile.fakehcloud .
	$(BIN_DIR)/kind load docker-image --name $(E2E_CLUSTER) robotlb:$(E2E_TAG) fakehcloud:$(E2E_TAG)
	sed 's|image: fakehcloud:e2e$$|image: fakehcloud:$(E2E_TAG)|' test/e2e/fakehcloud.yaml | $(E2E_KUBECTL) apply --filename -
	$(E2E_KUBECTL) --namespace fakehcloud rollout restart deployment/fakehcloud
	$(E2E_KUBECTL) --namespace fakehcloud rollout status deployment/fakehcloud --timeout 2m
	url='$(E2E_FAKE_URL)'; \
		if [ -z "$$url" ]; then \
			address="$$(docker port $(E2E_CLUSTER)-control-plane 30080/tcp | head -n 1)"; \
			[ -n "$$address" ] || { echo "$(E2E_CLUSTER)-control-plane publishes no host port for the fake's NodePort 30080" >&2; exit 1; }; \
			url="http://$$address"; \
		fi; \
		E2E_KUBECONFIG="$(E2E_KUBECONFIG)" E2E_CONTEXT=$(E2E_CONTEXT) E2E_FAKE_URL="$$url" E2E_IMAGE_TAG=$(E2E_TAG) \
			go test -tags e2e -count=1 -timeout 30m -v ./test/e2e/

e2e-down: ## Delete the kind cluster of the end-to-end tests, its kubeconfig and its images
	./hack/e2e-lock.sh "$(E2E_LOCK)" $(MAKE) --no-print-directory e2e-teardown

# Under the lock, so a run that starts once the cluster is gone cannot lose
# the images it has just built. An image that is already gone is no error.
e2e-teardown:
	$(BIN_DIR)/kind delete cluster --name $(E2E_CLUSTER) --kubeconfig "$(E2E_KUBECONFIG)"
	rm -f "$(E2E_KUBECONFIG)"
	for image in robotlb:$(E2E_TAG) fakehcloud:$(E2E_TAG); do \
		if docker image inspect "$$image" > /dev/null 2>&1; then docker image rm "$$image" || exit 1; fi; \
	done

##@ Contract

# The revision a test listed in the contract must stay listed against:
# where the branch left main, so a branch behind main is not blamed for
# what main added since. Empty skips that rule.
CONTRACT_BASE ?= $(shell git merge-base HEAD origin/main 2>/dev/null)

check-contract: ## Check docs/dev/contract.md against the tests (CONTRACT_STRICT=1 fails on pending items)
	CONTRACT_BASE="$(CONTRACT_BASE)" ./hack/check-contract.sh

##@ Linting

GOLANGCI_LINT := GOMEMLIMIT=8GiB golangci-lint run --timeout=15m --build-tags envtest

lint: ## Run golangci-lint
	$(GOLANGCI_LINT)

lint-fix: ## Run golangci-lint with auto-fix
	$(GOLANGCI_LINT) --fix

lint-md: ## Lint all Markdown files
	markdownlint-cli2 '**/*.md'

lint-zizmor: ## Audit GitHub Actions workflows with zizmor
	zizmor --persona=regular --collect=default --strict-collection --no-online-audits --color=never --config=.github/zizmor.yml -- .github/workflows

##@ Helm

# The chart version is stamped at release, so ct does not look for an
# increment.
helm-lint: ## Lint the chart with helm and chart-testing
	helm lint $(CHART_PATH)
	ct lint --charts $(CHART_PATH) --check-version-increment=false

helm-test: ## Run the chart's helm-unittest suites
	helm unittest $(CHART_PATH)

helm-schema: ## Validate the chart's values.yaml against values.schema.json
	check-jsonschema --schemafile $(CHART_PATH)/values.schema.json $(CHART_PATH)/values.yaml

helm-docs: ## Regenerate the chart README with the pinned helm-docs
	go run github.com/norwoodj/helm-docs/cmd/helm-docs@$(HELM_DOCS_VERSION) --chart-search-root $(CHART_PATH)

##@ Container

container: ## Build the container image
	podman build --tag robotlb:dev --file Containerfile .

container-fakehcloud: ## Build the image of the fake Hetzner Cloud API for end-to-end tests
	podman build --tag fakehcloud:dev --file Containerfile.fakehcloud .

##@ CI

ci-go: ## Run all Go CI gates (tests, contract check, lint)
	go test -race ./... && CONTRACT_BASE="$(CONTRACT_BASE)" ./hack/check-contract.sh && $(GOLANGCI_LINT)

ci-helm: helm-docs helm-test helm-lint helm-schema ## Run all chart CI gates (README up to date, tests, lint, schema)
	git diff --exit-code $(CHART_PATH)/README.md

##@ Misc

check-deps: ## Check all required tools are installed
	@which go > /dev/null 2>&1 && echo "OK: go" || echo "MISSING: go           https://go.dev/dl/"
	@which golangci-lint > /dev/null 2>&1 && echo "OK: golangci-lint" || echo "MISSING: golangci-lint  https://golangci-lint.run/usage/install/"
	@which podman > /dev/null 2>&1 && echo "OK: podman" || echo "MISSING: podman        https://podman.io/getting-started/installation"
	@which markdownlint-cli2 > /dev/null 2>&1 && echo "OK: markdownlint-cli2" || echo "MISSING: markdownlint-cli2  npm install -g markdownlint-cli2"
	@which zizmor > /dev/null 2>&1 && echo "OK: zizmor" || echo "MISSING: zizmor        pipx install zizmor"
	@which helm > /dev/null 2>&1 && echo "OK: helm" || echo "MISSING: helm          https://helm.sh/docs/intro/install/"
	@helm plugin list 2>/dev/null | grep -q unittest && echo "OK: helm-unittest" || echo "MISSING: helm-unittest  helm plugin install https://github.com/helm-unittest/helm-unittest.git --verify=false"
	@which ct > /dev/null 2>&1 && echo "OK: ct" || echo "MISSING: ct            https://github.com/helm/chart-testing#installation"
	@which yamllint > /dev/null 2>&1 && echo "OK: yamllint" || echo "MISSING: yamllint      pipx install yamllint (ct lint runs it)"
	@which yamale > /dev/null 2>&1 && echo "OK: yamale" || echo "MISSING: yamale        pipx install yamale (ct lint runs it)"
	@which check-jsonschema > /dev/null 2>&1 && echo "OK: check-jsonschema" || echo "MISSING: check-jsonschema  pipx install check-jsonschema"
	@which docker > /dev/null 2>&1 && echo "OK: docker" || echo "MISSING: docker        https://docs.docker.com/engine/install/ (make test-e2e builds and loads images with it)"
	@which kubectl > /dev/null 2>&1 && echo "OK: kubectl" || echo "MISSING: kubectl       https://kubernetes.io/docs/tasks/tools/"

help: ## Print this help message
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} \
		/^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2 } \
		/^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)
