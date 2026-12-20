SHELL := /bin/sh
GO ?= go
BUILD_DIR ?= dist

# local.mk is intentionally git-ignored. It can set DEFAULT_SERVER_ADDRESS for
# local builds without putting a private server address in tracked files.
-include local.mk
DEFAULT_SERVER_ADDRESS ?=

LDFLAGS := -s -w
CLIENT_LDFLAGS := $(LDFLAGS)
ifneq ($(strip $(DEFAULT_SERVER_ADDRESS)),)
CLIENT_LDFLAGS += -X 'main.defaultServerAddress=$(DEFAULT_SERVER_ADDRESS)'
endif

.PHONY: all test vet release server client-windows client-linux client-macos client-macos-arm64 client-macos-amd64 client-macos-universal clean

all: release

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

release: server client-windows client-linux client-macos-arm64 client-macos-amd64

server:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/game-tunnel-server ./cmd/game-tunnel-server

client-windows:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(CLIENT_LDFLAGS)" -o $(BUILD_DIR)/game-tunnel-client.exe ./cmd/game-tunnel-client

# Linux client is not a release target; it is handy for testing on the LAN.
client-linux:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(CLIENT_LDFLAGS)" -o $(BUILD_DIR)/game-tunnel-client-linux-amd64 ./cmd/game-tunnel-client

client-macos-arm64:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -ldflags "$(CLIENT_LDFLAGS)" -o $(BUILD_DIR)/game-tunnel-client-macos-arm64 ./cmd/game-tunnel-client

client-macos-amd64:
	mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 $(GO) build -trimpath -ldflags "$(CLIENT_LDFLAGS)" -o $(BUILD_DIR)/game-tunnel-client-macos-amd64 ./cmd/game-tunnel-client

client-macos: client-macos-arm64 client-macos-amd64

# Run this target on macOS (it needs lipo and codesign).
client-macos-universal: client-macos
	lipo -create $(BUILD_DIR)/game-tunnel-client-macos-arm64 $(BUILD_DIR)/game-tunnel-client-macos-amd64 -output $(BUILD_DIR)/game-tunnel-client-macos-universal
	codesign --force --sign - $(BUILD_DIR)/game-tunnel-client-macos-universal

clean:
	rm -rf $(BUILD_DIR)
