.PHONY: upgrade-go
upgrade-go:
	@echo "Upgrading Go using Homebrew..."
	brew update
	brew upgrade go
	@echo "Go upgrade complete. Run 'go version' to verify."

.PHONY: get-branch
get-branch:
	@BRANCH=$(shell git rev-parse --abbrev-ref HEAD | sed 's/\./-/g'); echo $$BRANCH

.PHONY: build
build:
	@mkdir -p versions
	BRANCH=$(shell git rev-parse --abbrev-ref HEAD | sed 's/\./-/g'); \
	cd api && go build -o ../versions/coco-iam-$$BRANCH .

# Linux target architecture for the deploy build. Override if
# the server is x86_64:
#   make build-linux DEPLOY_GOARCH=amd64   (x86_64)
#   make build-linux DEPLOY_GOARCH=arm64   (aarch64, default)
DEPLOY_GOARCH ?= arm64

# Map GOARCH to the zig cc target triple.
ifeq ($(DEPLOY_GOARCH),amd64)
  ZIG_TARGET := x86_64-linux-gnu
else ifeq ($(DEPLOY_GOARCH),arm64)
  ZIG_TARGET := aarch64-linux-gnu
else
  $(error Unsupported DEPLOY_GOARCH "$(DEPLOY_GOARCH)" — use amd64 or arm64)
endif

# zig is the C compiler for the Linux builds. It is downloaded once into
# versions/tools, so nobody has to install it. For a new version, take the
# checksums from https://ziglang.org/download/index.json
ZIG_VERSION := 0.17.1
ZIG_SHA_aarch64-macos := 75f1bc7a1e9852f17ec9a0c1895f767c4ec56d46bc8a834920eece1d0359dd8d
ZIG_SHA_x86_64-macos := 9af07b20319fbd0c92ee46ad23e81d6a782b1aaea2cfb8dcbff35f1d2c7ddbb7
ZIG_SHA_aarch64-linux := a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795
ZIG_SHA_x86_64-linux := 3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a
ZIG_HOST := $(subst arm64,aarch64,$(shell uname -m))-$(subst Darwin,macos,$(subst Linux,linux,$(shell uname -s)))
ZIG_NAME := zig-$(ZIG_HOST)-$(ZIG_VERSION)
ZIG := versions/tools/$(ZIG_NAME)/zig

$(ZIG):
	@[ -n "$(ZIG_SHA_$(ZIG_HOST))" ] || { echo "No zig download for $(ZIG_HOST)."; exit 1; }
	@mkdir -p versions/tools
	@echo "Downloading zig $(ZIG_VERSION) (about 55 MB, only the first time)..."
	@curl -fsSL -o versions/tools/$(ZIG_NAME).tar.xz https://ziglang.org/download/$(ZIG_VERSION)/$(ZIG_NAME).tar.xz
	@cd versions/tools && echo "$(ZIG_SHA_$(ZIG_HOST))  $(ZIG_NAME).tar.xz" | \
	    { if command -v sha256sum >/dev/null 2>&1; then sha256sum -c -; else shasum -a 256 -c -; fi; } || \
	    { rm -f $(ZIG_NAME).tar.xz; echo "The checksum of the zig download is wrong."; exit 1; }
	@cd versions/tools && tar -xf $(ZIG_NAME).tar.xz && rm $(ZIG_NAME).tar.xz

.PHONY: swag-gen
swag-gen:
	# swag is a tool in api/go.mod, so Go downloads it by itself.
	cd api && go tool swag init -g doc.go -o docs --parseDependency --parseInternal
	cp api/docs/swagger.json api/src/swagger/static/swagger.json

.PHONY: build-linux
build-linux: swag-gen $(ZIG)
	@mkdir -p versions
	# Cross-compile to linux/$(DEPLOY_GOARCH). mattn/go-sqlite3
	# needs CGO, so we need a Linux C compiler on the Mac host.
	# `zig cc` supplies one, with a self-contained clang + libc for
	# every target.
	cd api && PATH="$(CURDIR)/versions/tools/$(ZIG_NAME):$$PATH" CGO_ENABLED=1 GOOS=linux GOARCH=$(DEPLOY_GOARCH) \
	    CC="zig cc -target $(ZIG_TARGET)" \
	    CXX="zig c++ -target $(ZIG_TARGET)" \
	    go build -o ../versions/coco-iam-deploy .

# geoipupdater is the separate, always-running executable from
# plan/geoip-enrichment/plan.md — never launched via cron, kept
# running by the same kind of process supervisor as the main server.
.PHONY: build-geoipupdater
build-geoipupdater:
	@mkdir -p versions
	cd api && go build -o ../versions/geoipupdater ./cmd/geoipupdater

.PHONY: build-geoipupdater-linux
build-geoipupdater-linux: $(ZIG)
	@mkdir -p versions
	cd api && PATH="$(CURDIR)/versions/tools/$(ZIG_NAME):$$PATH" CGO_ENABLED=1 GOOS=linux GOARCH=$(DEPLOY_GOARCH) \
	    CC="zig cc -target $(ZIG_TARGET)" \
	    CXX="zig c++ -target $(ZIG_TARGET)" \
	    go build -o ../versions/geoipupdater-deploy ./cmd/geoipupdater

.PHONY: run-dev
run-dev:
	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
	cd api && go run main.go start &

.PHONY: run-dev-app
run-dev-app: run-dev
	cd app && npm install && npm run dev

.PHONY: stop-dev
stop-dev:
	cd api && go run main.go shutdown

.PHONY: run-locally
run-locally: run-dev run-dev-app

.PHONY: run
run:
	BRANCH=$(shell git rev-parse --abbrev-ref HEAD | sed 's/\./-/g'); \
	./versions/coco-iam-$$BRANCH start &

.PHONY: stop
stop:
	BRANCH=$(shell git rev-parse --abbrev-ref HEAD | sed 's/\./-/g'); \
	./versions/coco-iam-$$BRANCH shutdown

.PHONY: check-port
check-port:
	@if [ -z "$(PORT)" ]; then \
		echo "Usage: make check-port PORT=xxxx"; \
		exit 1; \
	fi; \
	if lsof -i :$(PORT) | grep LISTEN > /dev/null; then \
		echo "Port $(PORT) is busy."; \
	else \
		echo "Port $(PORT) is free."; \
	fi

.PHONY: lint-fix
lint-fix:
	cd app && npx eslint . --ext .js,.jsx,.ts,.tsx --fix

.PHONY: test-api
test-api:
	cd api && go test ./...

.PHONY: test-api-verbose
test-api-verbose:
	cd api && go test ./... -v

.PHONY: test-api-cover
test-api-cover:
	cd api && go test ./... -cover

.PHONY: test-backend
test-backend:
	cd api && go test -v $(if $(PKG),$(PKG),./...) $(if $(RUN),-run $(RUN))

.PHONY: test-app
test-app:
	cd app && npm test

.PHONY: test-app-watch
test-app-watch:
	cd app && npm run test:watch

.PHONY: test-smoke
test-smoke:
	cd api && go test -tags smoke ./tests/smoke/... -v

.PHONY: test
test: test-api test-app

define ENSURE_ADMIN_ENV
if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
if [ -z "$$ADMIN_USERNAME" ]; then printf 'Admin username: '; read ADMIN_USERNAME; fi; \
if [ -z "$$ADMIN_EMAIL" ]; then printf 'Admin email: '; read ADMIN_EMAIL; fi; \
if [ -z "$$ADMIN_PASSWORD" ]; then \
	printf 'Admin password: '; \
	stty -echo 2>/dev/null; \
	trap 'stty echo 2>/dev/null' EXIT INT TERM; \
	read ADMIN_PASSWORD; \
	stty echo 2>/dev/null; \
	trap - EXIT INT TERM; \
	printf '\n'; \
fi; \
if [ -z "$$ADMIN_USERNAME" ] || [ -z "$$ADMIN_EMAIL" ] || [ -z "$$ADMIN_PASSWORD" ]; then \
	echo 'Error: admin username, email, and password are all required'; \
	exit 1; \
fi; \
export ADMIN_USERNAME ADMIN_EMAIL ADMIN_PASSWORD
endef

.PHONY: create-admin
create-admin:
	@$(ENSURE_ADMIN_ENV); \
	BRANCH=$$(git rev-parse --abbrev-ref HEAD | sed 's/\./-/g'); \
	./versions/coco-iam-$$BRANCH create-admin "$$ADMIN_USERNAME" "$$ADMIN_EMAIL" "$$ADMIN_PASSWORD"

.PHONY: create-admin-dev
create-admin-dev:
	@$(ENSURE_ADMIN_ENV); \
	cd api && go run main.go create-admin "$$ADMIN_USERNAME" "$$ADMIN_EMAIL" "$$ADMIN_PASSWORD"

.PHONY: api-mod-tidy-vendor
api-mod-tidy-vendor:
	cd api && go mod tidy && go mod vendor

DEPLOY_CONFIG        ?= deploy/prod/deploy.yaml
DEPLOY_BIN           ?= deploy/app/bin/deploy
DEPLOY_SERVICE_FILE  ?= deploy/prod/coco-iam.service
DEPLOY_SSH_PW_FILE   ?= deploy/secrets/ssh-password
DEPLOY_SSH_TARGET    ?= $(shell awk '/^  user:/ {u=$$2} /^  host:/ {h=$$2} END {print u "@" h}' $(DEPLOY_CONFIG))

.PHONY: deploy-tool-build
deploy-tool-build:
	cd deploy/app && go build -o bin/deploy ./cmd/deploy

.PHONY: deploy-build
deploy-build: build-linux build-geoipupdater-linux
	cd app && npm install && npm run build

# Asks for the SSH password only if the file is missing or empty. Git ignores
# the file. After a typing mistake, delete it and run make deploy again.
.PHONY: deploy-ask-password
deploy-ask-password:
	@[ -s $(DEPLOY_SSH_PW_FILE) ] || { \
	    [ -t 0 ] || { echo "$(DEPLOY_SSH_PW_FILE) is missing."; exit 1; }; \
	    trap 'stty echo' EXIT; trap 'exit 1' INT TERM; \
	    printf 'SSH password for $(DEPLOY_SSH_TARGET): '; \
	    stty -echo; IFS= read -r pw; echo; \
	    [ -n "$$pw" ] || { echo "No password entered."; exit 1; }; \
	    umask 077; printf '%s' "$$pw" > $(DEPLOY_SSH_PW_FILE); \
	    echo "Saved in $(DEPLOY_SSH_PW_FILE)."; \
	}

.PHONY: deploy
deploy: deploy-ask-password deploy-tool-build deploy-build
	./$(DEPLOY_BIN) deploy --config $(DEPLOY_CONFIG) $(FLAGS)

.PHONY: deploy-api
deploy-api: deploy-tool-build build-linux
	./$(DEPLOY_BIN) deploy --config $(DEPLOY_CONFIG) --artifact backend-binary $(FLAGS)

.PHONY: deploy-geoipupdater
deploy-geoipupdater: deploy-tool-build build-geoipupdater-linux
	./$(DEPLOY_BIN) deploy --config $(DEPLOY_CONFIG) --artifact geoipupdater-binary $(FLAGS)

.PHONY: deploy-frontend
deploy-frontend: deploy-tool-build
	cd app && npm install && npm run build
	./$(DEPLOY_BIN) deploy --config $(DEPLOY_CONFIG) --artifact frontend-bundle $(FLAGS)

.PHONY: deploy-validate
deploy-validate: deploy-tool-build
	./$(DEPLOY_BIN) validate --config $(DEPLOY_CONFIG) $(FLAGS)

.PHONY: deploy-status
deploy-status: deploy-tool-build
	./$(DEPLOY_BIN) status --config $(DEPLOY_CONFIG) $(FLAGS)

.PHONY: deploy-rollback
deploy-rollback: deploy-tool-build
	./$(DEPLOY_BIN) rollback --config $(DEPLOY_CONFIG) $(FLAGS)

.PHONY: deploy-install-service
deploy-install-service:
	@command -v sshpass >/dev/null 2>&1 || { \
	    echo "sshpass not found. Install with: brew install hudochenkov/sshpass/sshpass"; \
	    exit 1; \
	}
	@[ -s $(DEPLOY_SSH_PW_FILE) ] || { \
	    echo "Password file $(DEPLOY_SSH_PW_FILE) is empty. Run: printf '%s' 'yourpw' > $(DEPLOY_SSH_PW_FILE)"; \
	    exit 1; \
	}
	@echo "Installing systemd unit on $(DEPLOY_SSH_TARGET)..."
	SSHPASS=$$(cat $(DEPLOY_SSH_PW_FILE)) sshpass -e \
	    scp -o StrictHostKeyChecking=accept-new \
	    $(DEPLOY_SERVICE_FILE) \
	    $(DEPLOY_SSH_TARGET):/etc/systemd/system/coco-iam.service
	SSHPASS=$$(cat $(DEPLOY_SSH_PW_FILE)) sshpass -e \
	    ssh -o StrictHostKeyChecking=accept-new $(DEPLOY_SSH_TARGET) \
	    'systemctl daemon-reload && systemctl enable coco-iam'
	@echo "Systemd unit installed and enabled. Now run: make deploy"
