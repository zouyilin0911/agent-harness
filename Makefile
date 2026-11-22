SHELL := /bin/bash
export PATH := /usr/local/go/bin:$(PATH)

GO ?= go
PKGS := ./cmd/... ./internal/...

.PHONY: build test fmt vet clean

build:
	$(GO) build $(PKGS)

test:
	$(GO) test $(PKGS) -count=1

fmt:
	gofmt -w cmd internal

vet:
	$(GO) vet $(PKGS)

clean:
	rm -rf bin var
