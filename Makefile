COMMANDS := copy-missing-files organize-by-date google-uploader media-workflow pick-images images-to-video yt-playlist
BUILD_DIR ?= bin
INSTALL_DIR ?= $(HOME)/.local/bin
# Bake a Google OAuth client into the binaries so users only have to sign in:
#   make build CLIENT_JSON=/path/to/client_secret.json
# (the client JSON is never stored in the repo)
CLIENT_JSON ?=
ifneq ($(CLIENT_JSON),)
LDFLAGS := -ldflags "-X github.com/searleser97/media_workflow_tools/internal/gauth.embeddedClient=$(shell base64 -w0 $(CLIENT_JSON))"
endif

.PHONY: build install test

build:
	@mkdir -p "$(BUILD_DIR)"
	@for command in $(COMMANDS); do \
		echo "Building $$command"; \
		go build $(LDFLAGS) -o "$(BUILD_DIR)/$$command" "./$$command" || exit 1; \
	done

install:
	@mkdir -p "$(INSTALL_DIR)"
	@for command in $(COMMANDS); do \
		echo "Installing $$command"; \
		go build $(LDFLAGS) -o "$(INSTALL_DIR)/$$command" "./$$command" || exit 1; \
	done

test:
	go test ./...
