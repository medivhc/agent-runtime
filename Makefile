SHELL := /bin/sh

VERSION ?= $(shell cat VERSION)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
GO ?= go
BIN_DIR ?= bin
BINARY ?= $(BIN_DIR)/agent-runtime
LDFLAGS := -s -w \
	-X github.com/medivhc/agent-runtime/internal/buildinfo.Version=$(VERSION) \
	-X github.com/medivhc/agent-runtime/internal/buildinfo.Commit=$(COMMIT) \
	-X github.com/medivhc/agent-runtime/internal/buildinfo.BuildDate=$(BUILD_DATE)

.PHONY: help build test contract contract-surface contract-surface-update contract-errors contract-errors-update contract-errors-boundaries contract-errors-boundaries-update contract-cli contract-cli-update contract-cli-boundaries contract-cli-boundaries-update contract-snapshots vet fmt check cross quickstart acceptance soak release-demo release release-gate release-gate-fast clean

help:
	@echo "targets: build test contract contract-surface contract-surface-update contract-errors contract-errors-update contract-errors-boundaries contract-errors-boundaries-update contract-cli contract-cli-update contract-cli-boundaries contract-cli-boundaries-update contract-snapshots vet fmt check cross quickstart acceptance soak release-demo release release-gate release-gate-fast clean"

build:
	@mkdir -p $(dir $(BINARY))
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/agent-runtime

test:
	$(GO) test ./... -count=1

contract:
	AGENT_RUNTIME_CONTRACT_STRICT=1 $(GO) test ./... -count=1

# Compare the wire-level API surface against the committed golden snapshot.
# Drift writes out/contract-surface/api-surface-report.{json,md} and fails.
contract-surface:
	$(GO) test ./internal/api -run TestP38ContractAPISurfaceSnapshot -count=1

# Accept an intentional API surface change after reviewing the diff report.
contract-surface-update:
	UPDATE_API_SURFACE=1 $(GO) test ./internal/api -run TestP38ContractAPISurfaceSnapshot -count=1

# Compare the HTTP error-code/boundary snapshot and the CLI exit-code snapshot
# against their committed golden files.
contract-errors:
	$(GO) test ./internal/api -run TestP42ContractErrorSnapshot -count=1

contract-errors-update:
	UPDATE_ERROR_CONTRACT=1 $(GO) test ./internal/api -run TestP42ContractErrorSnapshot -count=1

contract-cli:
	$(GO) test ./cmd/agent-runtime -run TestP42ContractCLIExitSnapshot -count=1

contract-cli-update:
	UPDATE_CLI_EXIT_CONTRACT=1 $(GO) test ./cmd/agent-runtime -run TestP42ContractCLIExitSnapshot -count=1

# P43 boundary snapshots: the adjacent edges of the P42 error/exit contract.
contract-errors-boundaries:
	$(GO) test ./internal/api -run TestP43ContractErrorBoundarySnapshot -count=1

contract-errors-boundaries-update:
	UPDATE_ERROR_BOUNDARIES=1 $(GO) test ./internal/api -run TestP43ContractErrorBoundarySnapshot -count=1

contract-cli-boundaries:
	$(GO) test ./cmd/agent-runtime -run TestP43ContractCLIExitBoundarySnapshot -count=1

contract-cli-boundaries-update:
	UPDATE_CLI_BOUNDARIES=1 $(GO) test ./cmd/agent-runtime -run TestP43ContractCLIExitBoundarySnapshot -count=1

contract-snapshots: contract-surface contract-errors contract-errors-boundaries contract-cli contract-cli-boundaries

vet:
	$(GO) vet ./...

fmt:
	@files="$$(gofmt -l $$(find . -name '*.go' -not -path './out/*' -not -path './dist/*'))"; \
	if [ -n "$$files" ]; then echo "gofmt needed:"; echo "$$files"; exit 1; fi

check: fmt vet test

# Cross-compile the same targets as the CI matrix. Android arm64 is the
# gomobile/NDK target; Termux runs the linux/arm64 archive.
cross:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build ./...
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 $(GO) build ./...
	CGO_ENABLED=0 GOOS=android GOARCH=arm64 $(GO) build ./...
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build ./...

quickstart:
	bash scripts/quickstart.sh

acceptance:
	bash examples/acceptance/run.sh

# Bounded endurance smoke: endpoint turns, RSS/DB/WAL sampling, audit verify,
# graceful shutdown. Tune with SOAK_* env vars (see bench/soak/README.md).
soak:
	bash scripts/soak-smoke.sh

release-demo:
	bash examples/release-demo/run.sh --check

release:
	bash scripts/release.sh

# Full release gate: fmt/build/vet/test/contract/modules, quickstart,
# acceptance, release demo and archive verification.
release-gate:
	bash scripts/release-gate.sh

# Fast pre-commit gate: skip acceptance, demo and archive stages.
release-gate-fast:
	RELEASE_GATE_FAST=1 bash scripts/release-gate.sh

clean:
	rm -rf bin dist
