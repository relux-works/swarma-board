GO ?= go
HALIGWARD ?= haligward
AXILOOM ?= axiloom
MODULE := tools/swarma-board
BUILD_DIR ?= bin

.PHONY: build test vet skill-check spec-sync

build:
	mkdir -p "$(BUILD_DIR)"
	cd "$(MODULE)" && $(GO) build -mod=readonly -o "$(abspath $(BUILD_DIR))/swarma-board" ./cmd/swarma-board
	cd "$(MODULE)" && $(GO) build -mod=readonly -o "$(abspath $(BUILD_DIR))/swarma-board-server" ./cmd/swarma-board-server

test:
	cd "$(MODULE)" && $(GO) test -race -count=1 ./...

vet:
	cd "$(MODULE)" && $(GO) vet ./...

skill-check:
	$(HALIGWARD) skill check .

spec-sync:
	$(AXILOOM) spec sync --commit
