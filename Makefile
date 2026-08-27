SHELL := /bin/bash
MODULE := github.com/gurpreetsingh/jt-protocol-server
BIN    := bin/jt
PKG    ?= ./...
GOFLAGS_TEST := -race -count=1

.DEFAULT_GOAL := help

## help: list targets
help:
	@grep -hE '^## ' $(MAKEFILE_LIST) | sed 's/## //' | awk -F: '{printf "  \033[36m%-22s\033[0m%s\n", $$1, $$2}'

## build: build the jt binary
build:
	@go build -o $(BIN) ./cmd/jt

## gen: regenerate message registry and protocol docs from messages.yaml
gen:
	@go run ./tools/gen

## capacity: regenerate capacity and cost docs
capacity:
	@go run ./tools/capacitymodel -out docs/03-capacity

## test: unit + component tests (must stay under 15s)
test:
	@go test $(GOFLAGS_TEST) -short $(PKG)

## test-one: run a single test by name (NAME=TestFoo)
test-one:
	@go test $(GOFLAGS_TEST) -run '$(NAME)' -v $(PKG)

## test-int: integration tests (requires a container runtime)
test-int:
	@go test $(GOFLAGS_TEST) -tags=integration ./...

## fuzz: fuzz one target for 30s (TARGET=FuzzFramer)
fuzz:
	@test -n "$(TARGET)" || { echo "usage: make fuzz TARGET=FuzzFramer"; exit 1; }
	@go test -run '^$$' -fuzz '^$(TARGET)$$' -fuzztime 30s ./pkg/...

## bench: codec benchmarks
bench:
	@go test -run '^$$' -bench . -benchmem ./pkg/...

## lint: static analysis
lint:
	@golangci-lint run

## fmt: format
fmt:
	@go fmt ./... && go vet ./...

## check: everything CI runs on a commit
check: lint test capacity
	@git diff --exit-code --stat docs/ || { echo "generated docs are stale: run make capacity && make gen"; exit 1; }

## tidy: tidy modules
tidy:
	@go mod tidy

# ── Local stack ──────────────────────────────────────────────────────────────
#
# `make dev` starts the backing services in containers; `make run` runs the Go
# components natively against them. Splitting it that way keeps the edit-run
# loop at the speed of `go build` rather than the speed of an image rebuild.

COMPOSE_DIR := deploy/compose
COMPOSE     := $(COMPOSE_DIR)/docker-compose.yml
COMPOSE_FULL:= $(COMPOSE_DIR)/docker-compose.full.yml
FLEET       ?= 50
SCENARIO    ?= smoke

# Whichever runtime is installed. Failing here with the reason beats failing
# ten lines later with "command not found".
CTR := $(shell command -v docker 2>/dev/null || command -v podman 2>/dev/null)
compose = $(if $(CTR),$(CTR) compose,$(error no container runtime found: install Docker Desktop, Podman, OrbStack or Colima))

# The long-running services. --wait is given these by name because it treats a
# container that has exited as a failure, and the two init containers are
# one-shots that exit 0 by design — so waiting on everything reports failure on
# every successful start. They still run: the services below depend on them
# completing.
DEV_SERVICES := postgres redis kafka clickhouse minio

## dev: start the backing services (Postgres, Redis, Kafka, ClickHouse, MinIO)
dev:
	@$(call compose) -f $(COMPOSE) up -d --wait $(DEV_SERVICES)
	@$(call compose) -f $(COMPOSE) up -d kafka-init minio-init
	@echo "backing services ready. next: make run  (or make demo)"

## dev-down: stop the backing services, keeping their data
dev-down:
	@$(call compose) -f $(COMPOSE) down

## dev-reset: stop the backing services and delete every volume
dev-reset:
	@$(call compose) -f $(COMPOSE) down -v
	@rm -rf var/

## dev-logs: follow the backing services' logs
dev-logs:
	@$(call compose) -f $(COMPOSE) logs -f

## run: run every component locally against make dev's services
run: build
	@$(BIN) stack

## demo: run the platform with a simulated fleet (FLEET=50)
demo: build
	@$(BIN) stack -fleet $(FLEET)

## sim: drive a simulated fleet against an already-running gateway (FLEET=50)
sim: build
	@$(BIN) sim -addr 127.0.0.1:7611 -devices $(FLEET) -duration 60s

## load: run a load scenario (SCENARIO=smoke|load|soak|ramp)
load: build
	@scripts/load.sh $(SCENARIO)

## e2e: drive a fleet through the whole platform and assert the data arrives
e2e: build
	@scripts/e2e-smoke.sh

## images: build the container image and run the whole platform in containers
images:
	@$(call compose) -f $(COMPOSE) -f $(COMPOSE_FULL) up -d --build --wait
	@echo "platform running in containers. console: http://127.0.0.1:8081"

## clean: remove build artefacts
clean:
	@rm -rf bin/

.PHONY: help build gen capacity test test-one test-int fuzz bench lint fmt check tidy clean \
	dev dev-down dev-reset dev-logs run demo sim images load soak
