GO ?= go
PKGS := ./...
RACE_PKGS := ./internal/core/... ./internal/ipc/... ./internal/takeover/... ./internal/orchestrator/... ./internal/agent/... ./internal/hexapi/... ./internal/tools/... ./internal/mcp/...

.PHONY: check fmt vet test race build run-demo

check: fmt vet test race build

fmt:
	@out=$$(gofmt -l cmd internal); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

vet:
	$(GO) vet $(PKGS)

test:
	$(GO) test -count=1 $(PKGS)

race:
	@pk=$$($(GO) list $(RACE_PKGS) 2>/dev/null); if [ -n "$$pk" ]; then CGO_ENABLED=1 $(GO) test -race -count=1 $$pk; fi

build:
	$(GO) build -trimpath -ldflags "-s -w -X main.version=$$(git describe --tags --always --dirty 2>/dev/null || echo dev)" -o bin/fazai ./cmd/fazai

run-demo: build
	./bin/fazai --demo
