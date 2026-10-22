SHELL := /usr/bin/env bash -o pipefail
.DEFAULT_GOAL := help

GO ?= go
PKG := github.com/Kamalesh-Seervi/hangar-labs
BIN_DIR := bin

GOLANGCI_LINT_VERSION ?= v2.14.0
GOVULNCHECK_VERSION ?= v1.9.0

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --verify -q HEAD 2>/dev/null || echo unknown)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X $(PKG)/internal/version.version=$(VERSION) \
	-X $(PKG)/internal/version.commit=$(COMMIT) \
	-X $(PKG)/internal/version.date=$(DATE)

.PHONY: help
help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_-]+:.*##/ {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: build
build: ## Build bin/hangar for the host platform
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/hangar ./cmd/hangar

.PHONY: install
install: ## Install hangar into GOBIN
	CGO_ENABLED=0 $(GO) install -trimpath -ldflags '$(LDFLAGS)' ./cmd/hangar

.PHONY: test
test: ## Run unit tests with the race detector
	$(GO) test -race -shuffle=on -count=1 ./...

.PHONY: cover
cover: ## Run unit tests with coverage report
	$(GO) test -race -count=1 -covermode=atomic -coverprofile=coverage.out ./...
	$(GO) tool cover -func=coverage.out | tail -1

.PHONY: fuzz
fuzz: ## Run each fuzz target briefly (FUZZTIME=30s)
	@for pkg in $$($(GO) list ./...); do \
		for f in $$($(GO) test -list '^Fuzz' $$pkg | grep '^Fuzz' || true); do \
			echo "==> $$pkg $$f"; $(GO) test -run=^$$ -fuzz=^$$f$$ -fuzztime=$${FUZZTIME:-30s} $$pkg || exit 1; \
		done; \
	done

.PHONY: lint
lint: ## Run golangci-lint
	$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...

.PHONY: fmt
fmt: ## Format code (gofumpt + goimports via golangci-lint)
	$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) fmt ./...

.PHONY: vuln
vuln: ## Scan for known vulnerabilities
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: generate
generate: ## Regenerate code and assets
	$(GO) generate ./...

.PHONY: check-generated
check-generated: generate ## Fail if generated files are out of date (templ views, JSON schema, CLI, catalog and dashboard docs)
	@if [ -n "$$(git status --porcelain -- . ':(exclude)go.sum')" ]; then \
		git status --porcelain -- . ':(exclude)go.sum'; git --no-pager diff --stat; \
		echo "generated files are stale: run 'make generate' and commit the result"; exit 1; \
	fi

.PHONY: e2e
e2e: build ## Run end-to-end tests against a real kind cluster
	$(GO) test -tags e2e -count=1 -timeout 60m ./test/e2e/...

.PHONY: snapshot
snapshot: ## Build a local release snapshot with GoReleaser
	goreleaser release --snapshot --clean --skip=sign,sbom,publish

.PHONY: tidy
tidy: ## Tidy go.mod/go.sum
	$(GO) mod tidy

.PHONY: clean
clean: ## Remove build artifacts
	rm -rf $(BIN_DIR) dist completions manpages coverage.out
