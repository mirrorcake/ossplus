GO ?= go
GOOS ?= $(shell $(GO) env GOOS)
GOARCH ?= $(shell $(GO) env GOARCH)
SUFFIX := $(if $(filter windows,$(GOOS)),.exe,)
BUILD ?= build/ossplus-$(GOOS)-$(GOARCH)$(SUFFIX)
VERSION ?= $(shell git rev-parse --short HEAD)

.PHONY: build test
build:
	mkdir -p $(dir $(BUILD))
	GOOS=$(GOOS) GOARCH=$(GOARCH) $(GO) build -trimpath -ldflags "-X main.version=$(VERSION)" -o $(BUILD) ./cmd

test:
	$(GO) test -race ./...
	$(GO) vet ./...
