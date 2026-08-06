COMMANDS := copy-missing-files organize-by-date google-uploader media-workflow pick-images images-to-video yt-playlist
BUILD_DIR ?= bin
INSTALL_DIR ?= $(HOME)/.local/bin

.PHONY: build install test

build:
	@mkdir -p "$(BUILD_DIR)"
	@for command in $(COMMANDS); do \
		echo "Building $$command"; \
		go build -o "$(BUILD_DIR)/$$command" "./$$command" || exit 1; \
	done

install:
	@mkdir -p "$(INSTALL_DIR)"
	@for command in $(COMMANDS); do \
		echo "Installing $$command"; \
		go build -o "$(INSTALL_DIR)/$$command" "./$$command" || exit 1; \
	done

test:
	go test ./...
