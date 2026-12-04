.DEFAULT_GOAL := help
SHELL := /bin/bash

SHA ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
# The version of the binary: X.Y.Z for a release, the short commit otherwise.
VERSION ?= $(SHA)
LDFLAGS = -s -w -X github.com/hubloo/colony/pkg/version.Version=$(VERSION) -X github.com/hubloo/colony/pkg/version.Commit=$(SHA)
# The tools CI installs prebuilt replace the `go tool` builds of go.mod there.
BUF ?= go tool buf
GOLANGCI_LINT ?= go tool golangci-lint

.PHONY: help
help: ## List targets
	@grep -hE '^[a-zA-Z0-9_-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}'

.PHONY: install
install: ## Install the JS dependencies and the git hooks
	pnpm install

# mockery reads the packages as they compile for macOS, the one system of Colony, on the Linux of
# CI too: built for the machine that runs it (`go tool -n` builds it and prints its path), then run
# with GOOS=darwin, which `go tool mockery` would build it for.
.PHONY: generate
generate: ## Regenerate the code of proto/, when there is one, and the mocks
ifneq ($(wildcard proto),)
	$(BUF) lint
	$(BUF) generate
endif
	GOOS=darwin "$$(go tool -n mockery)"

.PHONY: build
build: ## Build colony into bin/
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/colony .

.PHONY: lint
lint: lint-go ## Lint everything and check the formatting
	pnpm exec oxfmt --check

.PHONY: lint-go
lint-go: ## Lint and check the formatting of Go
	$(GOLANGCI_LINT) run ./...
	$(GOLANGCI_LINT) fmt --diff ./...

.PHONY: fmt
fmt: ## Format everything
	$(GOLANGCI_LINT) fmt ./...
	pnpm exec oxfmt

.PHONY: test
test: ## Run the tests with the race detector and the coverage threshold
	scripts/coverage.sh

# The mocks and the code generated from proto/, wherever their packages are.
GENERATED := '**/mocks/**' '**/gen/**'

.PHONY: drift
drift: generate ## Fail when the generated code differs from what is committed
	@if [ -n "$$(git status --porcelain -- $(GENERATED))" ]; then git status --short -- $(GENERATED); echo "generated files drifted: run make generate and commit" >&2; exit 1; fi
