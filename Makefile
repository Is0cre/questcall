SHELL := /usr/bin/env bash
.DEFAULT_GOAL := help

GO ?= go
BINARY_NAME := questcall
BUILD_DIR := build
DIST_DIR := dist
ARM64_BIN := $(BUILD_DIR)/$(BINARY_NAME)-arm64
HOST_BIN := $(BUILD_DIR)/$(BINARY_NAME)-host
QEMU_AARCH64 ?= qemu-aarch64
PORTRAIT ?=
BG_DIR ?=

.PHONY: help unpack build-arm64 build-host test test-qemu run-host run-qemu-vm splash package package-portmaster clean distclean

help:
	@echo "QuestCall Build & Packaging Targets:"
	@echo "  make build-arm64         Cross-compile static linux/arm64 Go binary (CGO_ENABLED=0)"
	@echo "  make build-host          Build host SDL2 desktop preview binary (-tags sdl2)"
	@echo "  make test                Run Go unit tests"
	@echo "  make test-qemu           Run static arm64 binary self-test + preview PNG under qemu-aarch64"
	@echo "  make run-host            Launch 1280x720 SDL2 mock preview window on host"
	@echo "  make package-portmaster  Build PortMaster Ready-to-Run package into ./dist/"
	@echo "  make clean               Remove build/ and dist/"

unpack:
	./scripts/unpack_image.sh

build-arm64:
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags="-s -w" -o $(ARM64_BIN) ./cmd/questcall

build-host:
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=1 $(GO) build -tags sdl2 -o $(HOST_BIN) ./cmd/questcall

test:
	$(GO) test -v ./cmd/questcall/...

test-qemu: build-arm64
	$(QEMU_AARCH64) ./$(ARM64_BIN) --self-test --bg-dir "$(BG_DIR)" --preview-state talking --render-preview $(BUILD_DIR)/preview-arm64.png

run-host: build-host
	./$(HOST_BIN) --mock --bg-dir "$(BG_DIR)"

run-qemu-vm: build-arm64 splash
	./scripts/run_qemu_vm.sh

splash:
	./scripts/make_splash.sh "$(PORTRAIT)"

package: build-arm64 splash
	./scripts/package_overlay.sh $(ARM64_BIN)

package-portmaster: build-arm64
	./scripts/package_portmaster.sh $(ARM64_BIN)

clean:
	rm -rf $(BUILD_DIR) $(DIST_DIR) \
	  overlay/storage/bin/questcall \
	  overlay/storage/.config/questcall/questcall \
	  overlay/storage/roms/ports/questcall/questcall

distclean: clean
	rm -rf work
