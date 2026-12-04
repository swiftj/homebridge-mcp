SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c

GO      ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
DIST    := dist
BINARY  := homebridge-mcp
TARGETS := linux/amd64 linux/arm64 darwin/arm64
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build release lint test test-race clean

all: lint test build

build: ## Static binary for this machine in dist/
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(DIST)/$(BINARY) ./cmd/$(BINARY)

release: ## Static binaries for every release target in dist/
	@for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; \
		echo "building $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags '$(LDFLAGS)' \
			-o $(DIST)/$(BINARY)-$$os-$$arch ./cmd/$(BINARY); \
	done

lint: ## gofmt, go vet, golangci-lint
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	$(GO) vet ./...
	golangci-lint run ./...

test: ## Unit tests, cgo disabled
	CGO_ENABLED=0 $(GO) test -count=1 ./...

test-race: ## Unit tests with the race detector (needs cgo; tests only)
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

clean:
	rm -rf $(DIST)
