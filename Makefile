# Home weather plugin for Conduit: build, test, install, run it.

BINARY := wx
PKG    := ./cmd/wx
BINDIR ?= $(HOME)/.local/bin

# Version metadata baked into the binary via -ldflags. Override on the
# command line if the git context isn't available (e.g. tarball build).
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

GOFLAGS ?=
LDFLAGS ?= -s -w \
           -X github.com/jefflaplante/wx.Version=$(VERSION) \
           -X github.com/jefflaplante/wx.Commit=$(COMMIT) \
           -X github.com/jefflaplante/wx.BuildDate=$(BUILD_DATE)

.DEFAULT_GOAL := help

.PHONY: help build install uninstall version test test-race vet fmt fmt-check staticcheck ci tidy clean all

help: ## list the targets
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-12s %s\n", $$1, $$2}'

all: build

build: ## build ./wx in the repo root
	go build $(GOFLAGS) -ldflags '$(LDFLAGS)' -o $(BINARY) $(PKG)

install: build ## install into ~/.local/bin (config stanza's path)
	install -d $(BINDIR)
	install -m 0755 $(BINARY) $(BINDIR)/$(BINARY)
	@echo "installed $(BINDIR)/$(BINARY) $(VERSION)"

uninstall: ## remove the binary from $(BINDIR); state in ~/.local/share/wx is left alone
	rm -f $(BINDIR)/$(BINARY)

version: ## print the version the next build bakes
	@echo $(VERSION)

test: ## unit tests (fake wttr.in and tides, no network)
	go test ./...

test-race: ## unit tests with the race detector
	go test ./... -race -count=1

vet: ## go vet
	go vet ./...

fmt: ## gofmt everything
	gofmt -w .

fmt-check: ## fail when any file is not gofmt-formatted
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

STATICCHECK_VERSION := v0.8.2

staticcheck: ## staticcheck (pinned version)
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

ci: build fmt-check vet staticcheck test-race ## everything the CI workflow runs

tidy: ## go mod tidy
	go mod tidy

clean: ## remove the built binary
	rm -f $(BINARY)
