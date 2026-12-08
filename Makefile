GO ?= go
HALIGWARD ?= haligward
MODULE := tools/swarma-board
BUILD_DIR ?= bin
SPEC_SOURCE ?= /tmp/swarma-board-spec
SPEC_DEST ?= spec
SPEC_FILES := axiom-001.md axiom-detail.json spec-001.md conf-001.md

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
	mkdir -p "$(SPEC_DEST)"
	for file in $(SPEC_FILES); do cp "$(SPEC_SOURCE)/$$file" "$(SPEC_DEST)/$$file" || exit; done
