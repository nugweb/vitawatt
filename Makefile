GO       ?= go
BIN      := vitawatt
MODULE   := $(shell $(GO) list -m 2>/dev/null)
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT   ?= $(shell git rev-parse HEAD 2>/dev/null)
LDFLAGS  := -s -w -X $(MODULE)/internal/version.Version=$(VERSION) -X $(MODULE)/internal/version.Commit=$(COMMIT)

.PHONY: build test vet lint run tidy clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/vitawatt

# Full test suite. This is the command the plan session runs at the end.
test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

lint:
	golangci-lint run

run:
	$(GO) run ./cmd/vitawatt serve

tidy:
	$(GO) mod tidy

clean:
	rm -f $(BIN)
