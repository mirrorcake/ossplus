GO ?= go
.PHONY: all dev mac_prod prod
all: dev
dev:
	$(MAKE) -C .. GO="$(GO)" build
mac_prod:
	$(MAKE) -C .. GO="$(GO)" GOOS=darwin GOARCH=arm64 build
prod:
	$(MAKE) -C .. GO="$(GO)" GOOS=linux GOARCH=amd64 build
