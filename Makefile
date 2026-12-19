# hivemind — LAN command center for Claude Code agents
#
# Lint/security tools are not required to be installed: they run via
# `go run <module>@<version>`, pinned below.

HIVEMIND_TOKEN ?= test
DATA_DIR       ?= ./data
BIN_DIR        := bin

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w -X main.version=$(VERSION)

STATICCHECK_VERSION := v0.8.2
GOVULNCHECK_VERSION := v1.11.0
GOSEC_VERSION       := v2.30.0
GOSEC_EXCLUDE       := G124,G202,G204,G304,G702,G703,G704,G705

RELEASE_PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64

.DEFAULT_GOAL := help

# ---------------------------------------------------------------- setup

.PHONY: tools
tools: ## Pre-download the pinned lint/security tools
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) -version
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) -version
	go run github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION) -version

# ---------------------------------------------------------------- app

.PHONY: run
run: ## Run the server locally on :7833
	HIVEMIND_TOKEN=$(HIVEMIND_TOKEN) DATA_DIR=$(DATA_DIR) go run ./src serve

.PHONY: run-agent
run-agent: build ## Run a worker daemon against a local server
	HIVEMIND_URL=http://localhost:7833 HIVEMIND_TOKEN=$(HIVEMIND_TOKEN) $(BIN_DIR)/hivemind agent

.PHONY: build
build: ## Build a static binary into bin/hivemind
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/hivemind ./src

.PHONY: release
release: ## Cross-compile static binaries for all LAN platforms into bin/
	@for p in $(RELEASE_PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=""; \
		[ "$$os" = "windows" ] && ext=".exe"; \
		echo "building bin/hivemind-$$os-$$arch$$ext"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch \
			go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/hivemind-$$os-$$arch$$ext ./src || exit 1; \
	done

.PHONY: upgrade
upgrade: ## Publish latest to this machine's server install: pull, build, install, restart, verify
	deploy/upgrade-server.sh

.PHONY: docker-up
docker-up: ## Build and start via docker compose (requires .env with HIVEMIND_TOKEN)
	docker compose up --build -d

.PHONY: docker-down
docker-down: ## Stop the docker compose stack
	docker compose down

# ---------------------------------------------------------------- tests

.PHONY: test
test: ## Run unit + integration tests
	go test ./...

# ----------------------------------------------------- format / lint

.PHONY: fmt
fmt: ## Format Go sources in place (gofmt)
	gofmt -w src

.PHONY: fmt-check
fmt-check: ## Fail if any Go source is not gofmt-formatted
	@out=$$(gofmt -l src); if [ -n "$$out" ]; then \
		echo "gofmt needed on:"; echo "$$out"; exit 1; \
	fi

.PHONY: vet
vet: ## Run go vet
	go vet ./...

.PHONY: lint
lint: ## Run staticcheck
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

# ------------------------------------------------- quality / security

.PHONY: vuln
vuln: ## Scan dependencies for known vulnerabilities (govulncheck)
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: sec
sec: ## Run gosec static security analysis
	go run github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION) -quiet -conf .gosec.json -exclude=$(GOSEC_EXCLUDE) ./...

.PHONY: tidy-check
tidy-check: ## Fail if go.mod/go.sum are not tidy
	go mod tidy -diff

# ---------------------------------------------------------- bundles

.PHONY: check
check: fmt-check vet lint tidy-check test ## Fast pre-commit gate: format, vet, lint, tidy, tests

.PHONY: audit
audit: vuln sec ## Security checks: govulncheck + gosec

.PHONY: ci
ci: check audit ## Everything

.PHONY: help
help: ## Show this help
	@grep -hE '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "} {printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2}'
