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
	@echo "make gen: not implemented yet — arrives in phase 1 with messages.yaml."
	@exit 1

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

# Local-stack targets arrive with the components they drive. They are declared
# here so the entry point stays discoverable, and they fail loudly rather than
# silently doing nothing.
dev run demo sim:
	@echo "make $@: not implemented yet — arrives in phase 2 with the gateway and simulator."
	@exit 1

## clean: remove build artefacts
clean:
	@rm -rf bin/

.PHONY: help build gen capacity test test-one test-int fuzz bench lint fmt check tidy clean
