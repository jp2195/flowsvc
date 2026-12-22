.PHONY: help check chart-check chart-test generate test build fuzz images go-versions loadtest ui ui-gen ui-test ui-dev e2e

# Default target: an index derived from the recipes, so it cannot fall behind
# the targets it describes.
.DEFAULT_GOAL := help

help: ## Show this help
	@grep -hE '^[a-zA-Z0-9_-]+:.*?##' $(MAKEFILE_LIST) \
	 | awk -F':.*?## ' '{printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

check: ## Go gate: build every package, vet, gofmt, unit tests (RACE=1 for the race detector)
	@./scripts/go-check.sh

# buf and the two Go plugins are pinned to the versions CI installs. Install
# them with:
#   go install github.com/bufbuild/buf/cmd/buf@v1.75.0
#   go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
#   go install github.com/planetscale/vtprotobuf/cmd/protoc-gen-go-vtproto@v0.6.0
GOBIN := $(shell go env GOPATH)/bin

generate: ## Regenerate protobuf code from proto/ (pinned buf and plugins)
	@if [ -z "$$(find proto -name '*.proto' -print -quit)" ]; then \
	  echo "no .proto files under proto/ yet; nothing to generate"; \
	else \
	  PATH="$(GOBIN):$$PATH" $(GOBIN)/buf lint && PATH="$(GOBIN):$$PATH" $(GOBIN)/buf generate; \
	fi

# make check skips the database tests when no ClickHouse answers; make test
# requires one, as CI does. Point it at the dev stack or any server whose
# user can create databases and users.
FLOWSVC_TEST_CLICKHOUSE_ADDR ?= 127.0.0.1:9000

test: ## Full Go gate, as CI runs it: race detector and a live ClickHouse
	FLOWSVC_REQUIRE_CLICKHOUSE=1 FLOWSVC_TEST_CLICKHOUSE_ADDR=$(FLOWSVC_TEST_CLICKHOUSE_ADDR) \
	go test ./... -race -count=1

VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
REVISION ?= $(shell git rev-parse --verify -q HEAD 2>/dev/null || echo unknown)
LDFLAGS  := -X github.com/jp2195/netkit/buildinfo.Version=$(VERSION) -X github.com/jp2195/netkit/buildinfo.Revision=$(REVISION)
COMMANDS := flow-collector flow-writer flow-api flow-events flowctl

build: ## Build every command into bin/, stamped with VERSION
	@for b in $(COMMANDS); do \
	  go build -ldflags "$(LDFLAGS)" -o bin/$$b ./cmd/$$b || exit 1; \
	done
	@echo "built $(COMMANDS) into bin/ at $(VERSION)"

loadtest: ## Run the ingest path under load and check the performance targets (RATE, DURATION)
	@./scripts/loadtest.sh

FUZZTIME ?= 30s

fuzz: ## Run every Fuzz target for FUZZTIME each (default 30s)
	@./scripts/fuzz.sh $(FUZZTIME)

TAG ?= $(shell git rev-parse --short HEAD)
REGISTRY ?= ghcr.io/jp2195
IMAGE_BUILD_ARGS = --build-arg VERSION=$(VERSION) --build-arg REVISION=$(REVISION)

images: ## Build the container images, tagged with the git short SHA
	docker build $(IMAGE_BUILD_ARGS) -f Dockerfile.collector -t $(REGISTRY)/flow-collector:$(TAG) .
	docker build $(IMAGE_BUILD_ARGS) -f Dockerfile.writer    -t $(REGISTRY)/flow-writer:$(TAG) .
	docker build $(IMAGE_BUILD_ARGS) -f Dockerfile.api       -t $(REGISTRY)/flow-api:$(TAG) .
	docker build $(IMAGE_BUILD_ARGS) -f Dockerfile.events    -t $(REGISTRY)/flow-events:$(TAG) .
	docker build $(IMAGE_BUILD_ARGS) -f Dockerfile.flowctl   -t $(REGISTRY)/flowctl:$(TAG) .

chart-check: ## Lint and render the Helm chart, and test the alert rules
	@./scripts/chart-check.sh

chart-test: ## Install the Helm chart in a throwaway k3d cluster and send flows through it
	@./scripts/chart-test.sh

go-versions: ## Fail if anything but go.mod's toolchain line sets the Go version (workflows, Dockerfiles)
	@./scripts/check-go-versions.sh

# The UI is built into webui/dist, which webui/webui.go embeds; build flow-api
# after it. Without it flow-api still builds and serves the API, and answers
# its pages with "the web UI is not built", which is the intended behavior for
# a Go-only checkout.
ui: ## Build the UI into webui/dist (embedded by webui/webui.go)
	cd ui && npm ci && npm run build

# CI regenerates and fails on any difference, so the committed client cannot
# drift from the contract.
ui-gen: ## Regenerate the flows module's typed client from api/openapi.yaml
	cd ui && npm ci && npm run generate

ui-test: ## Run the UI test suite
	cd ui && npm ci && npm test

ui-dev: ## Serve the UI with hot reload, proxying /v1 to the dev stack's flow-api on 9482
	cd ui && npm ci && npm run dev

# Against the dev stack's flow-api on 9482 (FLOWSVC_E2E_URL for another),
# which must be up and serving the UI: docker compose -f
# docker-compose.dev.yml up -d --build. FLOWSVC_E2E_CHROMIUM names a
# Chromium to use instead of the one `npx playwright install chromium` puts
# in place.
e2e: ## Run the Playwright end-to-end tests against the dev compose stack
	cd ui && npm ci && npm run e2e
