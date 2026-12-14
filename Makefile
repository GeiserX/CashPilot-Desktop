WAILS ?= $(shell go env GOPATH)/bin/wails

.PHONY: dev build shim test test-race e2e check generate catalog-sync catalog-check lint-deps

dev:
	$(WAILS) dev

build: shim
	$(WAILS) build

# The earner start program of CASHPILOT_EARNER_SECRETS=file, built for linux/amd64
# and linux/arm64 and embedded in the app (internal/shimbin).
shim:
	go generate ./internal/shimbin

test:
	go test ./...

test-race:
	go test -race ./...

# The end-to-end suite: the real app engine against a fake Docker daemon and fake
# earning platforms, over loopback TCP. No container runtime, no accounts, no
# network, and the same run on linux, macOS and windows. The root package is
# included because the App-level tests live there -- package main cannot be
# imported, so they cannot move under e2e/.
e2e:
	go test -count=1 ./e2e/... .

# Everything CI checks on a platform, in one command.
check:
	go build ./...
	go vet ./...
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then echo "not gofmt'd:"; echo "$$unformatted"; exit 1; fi
	go test -race ./...
	go test -tags winvmlab ./internal/winvm/

generate:
	$(WAILS) generate module

# services/ is a vendored copy of the CashPilot web catalog; catalog-overlay/ holds
# the Desktop-only deltas. Set SRC=../CashPilot to use a local checkout.
# Both then run the referral text lint (vendored from the web repository) on
# services/: beside a referral link the catalog names no other way to the provider.
PYTHON ?= python3

# The lint needs PyYAML. Check for it first, so catalog-sync never rewrites
# services/ and then stops at "import yaml".
lint-deps:
	@$(PYTHON) -c 'import yaml' 2>/dev/null || { \
		echo "The referral text lint needs PyYAML: $(PYTHON) -m pip install pyyaml==6.0.3"; exit 1; }

catalog-sync: lint-deps
	@# Also vendors app/procnet.py, app/importers/sources.yml and
	@# scripts/referral_text_lint.py byte for byte.
	go run ./cmd/catalogsync $(if $(SRC),-src $(SRC),)
	$(PYTHON) scripts/referral_text_lint.py services

catalog-check: lint-deps
	go run ./cmd/catalogsync -check $(if $(SRC),-src $(SRC),)
	$(PYTHON) scripts/referral_text_lint.py services
