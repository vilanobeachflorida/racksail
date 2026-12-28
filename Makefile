# Build, check and run Racksail. `make help` lists the targets.
#
# Everything here looks only at files tracked by git or at Go package
# patterns, so other checkouts or worktrees inside the repository directory
# are never picked up.

GO          ?= go
NPM         ?= npm
BIN         := bin

# Where `make dev` listens and keeps its state. Give each checkout its own
# when running several at once.
DEV_ADDR       ?= 127.0.0.1:7070
DEV_EDGE_HTTP  ?= 127.0.0.1:7080
DEV_EDGE_HTTPS ?= 127.0.0.1:7443
DEV_DATA       ?= .dev

# Release builds set these, for example `make cross VERSION=1.2.0 CHANNEL=stable`,
# and then also record the commit and when it was made. A binary carries no
# build time of its own, so building the same commit twice gives the same
# binary. Without VERSION the binary reports 0.0.0-dev on the dev channel, and
# the commit and its time come from Go's own version control stamping.
VERSION     ?=
CHANNEL     ?=
COMMIT      := $(if $(VERSION),$(shell git rev-parse HEAD 2>/dev/null))
COMMIT_TIME := $(if $(VERSION),$(shell TZ=UTC0 git log -1 --date=format-local:%Y-%m-%dT%H:%M:%SZ --format=%cd 2>/dev/null))

# go run builds the pinned version with the current toolchain and caches the
# build, so a Go upgrade never leaves a stale binary behind.
# renovate: datasource=go depName=honnef.co/go/tools
STATICCHECK_VERSION := v0.8.2
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION)

# The first run of a tool downloads its modules, hundreds of them for some,
# and go gives up on all of them when one download breaks off. So a tool is
# fetched before it runs, $(call fetch,$(STATICCHECK)), and again if need be.
fetch = @for wait in 0 5 20 60; do sleep $$wait; GOBIN='$(CURDIR)/build/tools' $(GO) install $(1) && exit 0; done; exit 1

# The product is pure Go, so it cross-compiles anywhere.
export CGO_ENABLED := 0
export PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD := 1
export ASTRO_TELEMETRY_DISABLED := 1

UPDATES     := github.com/vilanobeachflorida/racksail/internal/updates
LDFLAGS     := -s -w $(if $(VERSION),-X $(UPDATES).version=$(VERSION)) $(if $(CHANNEL),-X $(UPDATES).channel=$(CHANNEL)) \
	$(if $(COMMIT),-X $(UPDATES).commit=$(COMMIT)) $(if $(COMMIT_TIME),-X $(UPDATES).commitTime=$(COMMIT_TIME))
GO_FILES     = $(shell git ls-files '*.go')
PLATFORMS   := linux/amd64 linux/arm64

UI_DEPS     := ui/node_modules/.package-lock.json
DOCS_DEPS   := docs/site/node_modules/.package-lock.json

.PHONY: all help build ui cross check fmt-check vet staticcheck build-check lint test go-test \
	ui-test test-race ui-check gen fmt dev docs clean

all: build

help:
	@echo "make build       build the UI and bin/racksail for this machine; make all, the default, does the same"
	@echo "make ui          build the UI alone, into internal/webui/dist/app"
	@echo "make cross       build release binaries for $(PLATFORMS)"
	@echo "make check       what a pull request must pass: every target in the next list"
	@echo "make lint        format check, go vet, staticcheck and the UI linters"
	@echo "make test        Go and UI tests"
	@echo "make ui-test     UI tests"
	@echo "make test-race   Go tests with the race detector (needs a C compiler)"
	@echo "make gen         regenerate the OpenAPI documents in spec/ and the UI's generated files"
	@echo "make fmt         format Go and UI code"
	@echo "make dev         run racksail dev on $(DEV_ADDR) and the UI dev server with hot reload;"
	@echo "                 DEV_ADDR, DEV_EDGE_HTTP, DEV_EDGE_HTTPS and DEV_DATA choose where"
	@echo "make docs        build the documentation site"
	@echo "make clean       remove build output"
	@echo "make help        list the targets"
	@echo ""
	@echo "make check runs these, which also run one at a time:"
	@echo "make fmt-check   fail when gofmt would change a Go file"
	@echo "make vet         go vet, for this machine and for Linux"
	@echo "make staticcheck staticcheck, for this machine and for Linux"
	@echo "make build-check build for darwin, linux/amd64 and linux/arm64"
	@echo "make go-test     Go tests"
	@echo "make ui-check    the UI's tests, type check, lint, generated API types and build"
	@echo "make sdk-check   test the add-on SDKs; PYTHON names a Python 3.11 or later"
	@echo "make addons-check  vet, staticcheck and test the official add-ons in addons/"
	@echo "make integrations-check  test the FOSSBilling server manager in integrations/; PHP names a PHP 8.1 or later"
	@echo "make e2e-check   test the end-to-end suites' own tools and sources"
	@echo ""
	@echo "make release     build everything a release publishes into $(DIST)/, the official add-ons included; needs VERSION"
	@echo "make deb         build the Debian packages into $(DIST)/"
	@echo "make notices     write the third-party license notices the Debian packages carry into build/"
	@echo "make sbom        write the software bills of materials of the UI and the Linux binaries into $(DIST)/; run make cross first"
	@echo "make iso         build the installer ISO in a Debian container; ISO_ARCH, ISO_VARIANT"
	@echo "make usb         build the image that runs a server from a USB stick, in a Debian container; USB_FLAGS"
	@echo "make e2e         install the ISO on a QEMU machine and run the end-to-end suites; ISO, E2E_FLAGS"
	@echo "make e2e-local   run the end-to-end suites against racksail dev on $(E2E_ADDR)"
	@echo "make e2e-journeys  run the journeys, each against a racksail dev of its own from port $(E2E_JOURNEY_PORT) up"
	@echo "make budgets     hold racksail dev to the idle memory, start-up and API latency budgets; BUDGETS_FLAGS"
	@echo "make e2e-pseudo  check the UI in the pseudo-locales en-XA and ar-XB, right to left included"
	@echo "make e2e-screenshots  rewrite the browser suite's visual baselines; Linux only, as CI renders them"
	@echo "make cloud-image download Debian's cloud image for the end-to-end tests; CLOUD_ARCH"
	@echo "make catalog     check the catalog and build its index into $(CATALOG_OUT)"
	@echo "make catalog-check  check every item of the official catalog"
	@echo "make catalog-publish  build the catalog's index signed with CATALOG_SIGNING_KEY and verify it, as CI publishes it"
	@echo "make licenses    check that every dependency's license is allowed"
	@echo "make vulncheck   scan the Go code and every lockfile for known vulnerabilities"
	@echo "make debcheck    check that Debian 13 has every package Racksail installs, on amd64 and arm64"
	@echo "make fuzz        run every fuzz target for FUZZ_TIME ($(FUZZ_TIME)) each, or FUZZ_TARGET=dir:FuzzName alone"
	@echo "make fuzz-list   list the fuzz targets as dir:FuzzName, as CI's daily fuzzing runs them"
	@echo "make gen-check   fail when the generated files differ from what make gen writes"
	@echo "make ci-lint     lint the workflows with actionlint and the shell scripts with ShellCheck"
	@echo "make addons      build the official add-ons' release archives into $(DIST)/addons/"
	@echo "make ai-eval     run the assistant's scripted scenarios for each size of model, as every release does"
	@echo "make ai-eval-live  ask a real model the assistant's evaluation questions; AI_EVAL_URL, AI_EVAL_MODEL, AI_EVAL_SIZE"

$(UI_DEPS): ui/package.json ui/package-lock.json
	cd ui && $(NPM) ci --no-audit --no-fund
	@touch $@

$(DOCS_DEPS): docs/site/package.json docs/site/package-lock.json
	cd docs/site && $(NPM) ci --no-audit --no-fund
	@touch $@

ui: $(UI_DEPS)
	cd ui && $(NPM) run build

build: ui
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN)/racksail ./cmd/racksail

cross: ui
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		echo "$(BIN)/racksail-$$os-$$arch"; \
		GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN)/racksail-$$os-$$arch ./cmd/racksail || exit 1; \
	done

check: fmt-check vet staticcheck build-check go-test ui-check

# Files deleted in the working tree are still tracked until committed.
fmt-check:
	@files=$$(for f in $(GO_FILES); do [ -f "$$f" ] && echo "$$f"; done); \
	unformatted=$$([ -z "$$files" ] || gofmt -l $$files); \
	if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi

# Linux-only code sits behind build tags, so vet both sides.
vet:
	$(GO) vet ./...
	GOOS=linux $(GO) vet ./...

# staticcheck is built for this machine either way; for the Linux pass,
# -exec runs it with GOOS=linux so it analyzes the Linux side.
staticcheck:
	$(call fetch,$(STATICCHECK))
	$(GO) run $(STATICCHECK) ./...
	$(GO) run -exec 'env GOOS=linux' $(STATICCHECK) ./...

build-check:
	GOOS=darwin $(GO) build ./...
	GOOS=linux GOARCH=amd64 $(GO) build ./...
	GOOS=linux GOARCH=arm64 $(GO) build ./...

lint: fmt-check vet staticcheck $(UI_DEPS)
	cd ui && $(NPM) run lint && $(NPM) run typecheck

test: go-test ui-test

# go test reuses a package's last result while its code and the files its
# tests read stay the same, and what git answers from isn't among them. The
# docs' tests ask git which commits aren't pushed yet and which files it
# tracks, so they run afresh, or a commit made since their last run would
# go unchecked.
go-test:
	$(GO) test ./...
	$(GO) test -count=1 ./docs/architecture

ui-test: $(UI_DEPS)
	cd ui && $(NPM) test

# The race detector slows tests several times over: cmd/racksail's alone
# take 16 to more than 30 minutes, depending on the runner CI gets.
test-race:
	CGO_ENABLED=1 $(GO) test -race -timeout 60m ./...

ui-check: ui-test
	cd ui && $(NPM) run typecheck
	cd ui && $(NPM) run lint
	cd ui && $(NPM) run check:api
	cd ui && $(NPM) run build

# Generated files are committed; tests fail when they drift from the code.
gen: $(UI_DEPS)
	$(GO) run ./cmd/racksail openapi > spec/openapi.json.tmp && mv spec/openapi.json.tmp spec/openapi.json
	$(GO) run ./cmd/racksail openapi --agent > spec/agent-protocol.json.tmp && mv spec/agent-protocol.json.tmp spec/agent-protocol.json
	$(GO) run ./cmd/racksail openapi --addon > spec/addon-protocol.json.tmp && mv spec/addon-protocol.json.tmp spec/addon-protocol.json
	$(GO) run ./cmd/racksail openapi --kinds > spec/kinds.json.tmp && mv spec/kinds.json.tmp spec/kinds.json
	$(GO) run ./cmd/racksail theme css > ui/src/design/theme.css.tmp && mv ui/src/design/theme.css.tmp ui/src/design/theme.css
	$(GO) run ./cmd/racksail theme spec > ui/src/design/themes.json.tmp && mv ui/src/design/themes.json.tmp ui/src/design/themes.json
	cp spec/schemas/theme.schema.json ui/src/design/theme.schema.json
	@for id in racksail high-contrast compact; do \
		echo "$(GO) run ./cmd/racksail theme export $$id > catalog/themes/$$id/theme.yaml"; \
		$(GO) run ./cmd/racksail theme export $$id > catalog/themes/$$id/theme.yaml.tmp && \
			mv catalog/themes/$$id/theme.yaml.tmp catalog/themes/$$id/theme.yaml || exit 1; \
	done
	$(GO) run ./brand/gen
	cd ui && $(NPM) run gen:api

fmt: $(UI_DEPS)
	@files=$$(for f in $(GO_FILES); do [ -f "$$f" ] && echo "$$f"; done); [ -z "$$files" ] || gofmt -w $$files
	cd ui && $(NPM) run format

# Stopping make stops both servers.
dev: $(UI_DEPS)
	@trap 'kill 0' EXIT INT TERM; \
	$(GO) run ./cmd/racksail dev --addr $(DEV_ADDR) --edge-http $(DEV_EDGE_HTTP) --edge-https $(DEV_EDGE_HTTPS) --data $(DEV_DATA) & \
	RACKSAIL_DEV_ADDR=$(DEV_ADDR) $(NPM) --prefix ui run dev & \
	wait

docs: $(DOCS_DEPS)
	cd docs/site && $(NPM) run build

clean:
	rm -rf $(BIN) internal/webui/dist/app docs/site/dist docs/site/.astro
	rm -rf $(DIST) build sdk/ts/dist test/e2e/test-results test/e2e/playwright-report

# Delivery: release artifacts, the Debian packages, the installer ISO, the
# end-to-end tests, the catalog, and the checks CI runs beside make check.
# Tools are run with go run at pinned versions, which Renovate keeps current.

# renovate: datasource=go depName=golang.org/x/vuln
GOVULNCHECK_VERSION := v1.11.0
# renovate: datasource=go depName=github.com/google/osv-scanner/v2
OSV_SCANNER_VERSION := v2.8.1
# renovate: datasource=go depName=github.com/goreleaser/nfpm/v2
NFPM_VERSION        := v2.49.2
# renovate: datasource=go depName=github.com/anchore/syft
SYFT_VERSION        := v1.58.0
# renovate: datasource=go depName=github.com/rhysd/actionlint
ACTIONLINT_VERSION  := v1.7.12
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
OSV_SCANNER := github.com/google/osv-scanner/v2/cmd/osv-scanner@$(OSV_SCANNER_VERSION)
NFPM        := github.com/goreleaser/nfpm/v2/cmd/nfpm@$(NFPM_VERSION)
SYFT        := github.com/anchore/syft/cmd/syft@$(SYFT_VERSION)
ACTIONLINT  := github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)

DIST            := dist
RELEASE_VERSION  = $(or $(VERSION),0.0.0-dev)
RELEASE_CHANNEL  = $(or $(CHANNEL),$(shell $(GO) run ./packaging/release channel $(VERSION) 2>/dev/null))
DEB_MAINTAINER  ?= Racksail maintainers <vilanobeachflorida@users.noreply.github.com>

ISO_ARCH    ?= amd64
ISO_VARIANT ?= standard
ISO_BUILDER ?= iso/in-container.sh
USB_BUILDER ?= iso/in-container.sh --usb
USB_FLAGS   ?=
ISO         ?= $(DIST)/racksail-$(RELEASE_VERSION)-$(ISO_ARCH)$(if $(filter firmware,$(ISO_VARIANT)),-firmware).iso

# Where make e2e-local runs racksail dev, apart from make dev's instance.
E2E_ADDR  ?= 127.0.0.1:7170
E2E_DATA  ?= .dev-e2e
# The first port the journeys' panels listen on, one port per worker.
E2E_JOURNEY_PORT ?= 7370
E2E_FLAGS ?=
E2E_DEPS  := test/e2e/node_modules/.package-lock.json
SDK_TS_DEPS := sdk/ts/node_modules/.package-lock.json

# The Python SDK needs Python 3.11 or later, and macOS comes with 3.9.
# PYTHON names the interpreter its tests run on; without it, the newest
# python3.x on the PATH that is new enough, or else one that uv or pyenv
# installed, which they keep off the PATH unless asked to.
PYTHON_INSTALLED = $(shell uv python find '>=3.11' 2>/dev/null) \
	$(wildcard $(or $(UV_PYTHON_INSTALL_DIR),$(or $(XDG_DATA_HOME),$(HOME)/.local/share)/uv/python)/cpython-3.*/bin/python3) \
	$(wildcard $(or $(PYENV_ROOT),$(HOME)/.pyenv)/versions/3.*/bin/python3)
PYTHON ?= $(firstword $(foreach p,$(foreach v,20 19 18 17 16 15 14 13 12 11,python3.$(v)) python3 $(PYTHON_INSTALLED),\
	$(shell command -v $(p) >/dev/null 2>&1 && $(p) -c 'import sys; sys.exit(sys.version_info < (3, 11))' 2>/dev/null && echo $(p))))

# Debian's cloud image, which the end-to-end tests convert or install the
# Debian package on, checked against the checksums Debian publishes beside it.
CLOUD_ARCH  ?= amd64
CLOUD_URL   ?= https://cloud.debian.org/images/cloud/trixie/latest
CLOUD_IMAGE := build/cloud/debian-13-genericcloud-$(CLOUD_ARCH).qcow2
SHA512SUM   := $(if $(shell command -v sha512sum),sha512sum,shasum -a 512)

CATALOG_OUT    ?= $(BIN)/catalog
# CI signs the index with the key in the CATALOG_SIGNING_KEY environment
# variable, which must belong to CATALOG_PUBLIC. Only the shell reads the
# key: the secret holds a whole key file, newlines included, and make would
# split a recipe it was expanded into.
CATALOG_PUBLIC ?= catalog/keys/official.pub

FUZZ_TIME ?= 1m

.PHONY: release deb sbom notices iso usb e2e e2e-local e2e-journeys e2e-pseudo e2e-screenshots e2e-check cloud-image catalog \
	catalog-check catalog-publish licenses vulncheck debcheck fuzz fuzz-list gen-check sdk-check ci-lint

check: sdk-check e2e-check

$(E2E_DEPS): test/e2e/package.json test/e2e/package-lock.json
	cd test/e2e && $(NPM) ci --no-audit --no-fund
	@touch $@

$(SDK_TS_DEPS): sdk/ts/package.json sdk/ts/package-lock.json
	cd sdk/ts && $(NPM) ci --no-audit --no-fund
	@touch $@

release:
	@test -n "$(VERSION)" || { echo "make release needs VERSION, such as make release VERSION=1.2.3"; exit 1; }
	@test -n "$(RELEASE_CHANNEL)" || { echo "$(VERSION) isn't a release version"; exit 1; }
	rm -rf $(DIST)
	$(MAKE) cross VERSION=$(VERSION) CHANNEL=$(RELEASE_CHANNEL)
	$(MAKE) deb sbom VERSION=$(VERSION) CHANNEL=$(RELEASE_CHANNEL)
	@# The official add-ons' archives go out with the release, checksummed and
	@# signed with the rest, which is where the catalog's recipes pin them.
	$(MAKE) addons
	mv $(DIST)/addons/*.tar.gz $(DIST)/ && rm -r $(DIST)/addons
	cp $(BIN)/racksail-linux-amd64 $(BIN)/racksail-linux-arm64 packaging/install.sh $(DIST)/
	cp build/deb/third-party-licenses.txt $(DIST)/
	$(GO) run ./packaging/release checksums -dir $(DIST)
	@echo "$(DIST)/ holds Racksail $(VERSION) on the $(RELEASE_CHANNEL) channel, unsigned; CI signs and publishes it"

# The Debian packages, from the binaries make cross builds.
deb: notices
	@for p in $(PLATFORMS); do test -f $(BIN)/racksail-linux-$${p#*/} || { echo "run make cross first"; exit 1; }; done
	rm -rf build/deb.new
	$(GO) run ./packaging/deb -out build/deb.new -license LICENSE
	mkdir -p build/deb.new/completions
	$(GO) run ./cmd/racksail completion bash > build/deb.new/completions/racksail.bash
	$(GO) run ./cmd/racksail completion zsh > build/deb.new/completions/racksail.zsh
	$(GO) run ./cmd/racksail completion fish > build/deb.new/completions/racksail.fish
	mv build/third-party-licenses.txt build/deb.new/
	rm -rf build/deb && mv build/deb.new build/deb
	mkdir -p $(DIST)
	$(call fetch,$(NFPM))
	@# The file name keeps the release's version as it is; inside, Debian's
	@# version puts a ~ before pre-releases so they sort first.
	@for p in $(PLATFORMS); do arch=$${p#*/}; \
		echo "$(DIST)/racksail_$(RELEASE_VERSION)_$$arch.deb"; \
		VERSION=$(RELEASE_VERSION) DEB_ARCH=$$arch BINARY=$(BIN)/racksail-linux-$$arch NOTICES=build/deb/third-party-licenses.txt \
		DEB_MAINTAINER="$(DEB_MAINTAINER)" $(GO) run $(NFPM) package --config packaging/nfpm.yaml --packager deb \
			--target $(DIST)/racksail_$(RELEASE_VERSION)_$$arch.deb || exit 1; \
	done

notices: $(UI_DEPS)
	mkdir -p build
	$(GO) run ./packaging/licenses notices -out build/third-party-licenses.txt

# Software bills of materials: the Go modules in each binary, and the npm
# packages bundled into the web UI.
sbom:
	mkdir -p $(DIST)
	$(call fetch,$(SYFT))
	@for p in $(PLATFORMS); do arch=$${p#*/}; \
		$(GO) run $(SYFT) scan file:$(BIN)/racksail-linux-$$arch --source-name racksail --source-version $(RELEASE_VERSION) \
			-o spdx-json=$(DIST)/racksail-linux-$$arch.spdx.json || exit 1; \
	done
	$(GO) run $(SYFT) scan dir:ui --exclude './node_modules/**' --source-name racksail-ui --source-version $(RELEASE_VERSION) \
		-o spdx-json=$(DIST)/racksail-ui.spdx.json

# The installer ISO. Docker or Podman runs live-build in a Debian 13
# container; on Debian 13 itself, ISO_BUILDER="sudo iso/build.sh" builds
# without one.
iso:
	@test -f $(BIN)/racksail-linux-$(ISO_ARCH) || { echo "run make cross first"; exit 1; }
	$(ISO_BUILDER) --arch $(ISO_ARCH) --variant $(ISO_VARIANT) --binary $(BIN)/racksail-linux-$(ISO_ARCH) \
		--version $(RELEASE_VERSION) --out $(DIST)

# The image that runs a server from a USB stick, for amd64, built the same
# way; on Debian 13 itself, USB_BUILDER="sudo iso/usb/build.sh" builds
# without a container. USB_FLAGS=--firmware makes the one with non-free
# firmware too.
usb:
	@test -f $(BIN)/racksail-linux-amd64 || { echo "run make cross first"; exit 1; }
	$(USB_BUILDER) --binary $(BIN)/racksail-linux-amd64 --version $(RELEASE_VERSION) --out $(DIST) $(USB_FLAGS)

# Installs the ISO on a QEMU machine and runs the suites against it; see
# test/README.md for E2E_FLAGS, such as -firmware secureboot or -disks 2.
e2e: $(E2E_DEPS)
	@test -f $(ISO) || { echo "$(ISO) doesn't exist; run make iso, or give ISO=path"; exit 1; }
	$(GO) run ./test/qemu -iso $(ISO) -version $(RELEASE_VERSION) $(E2E_FLAGS)

e2e-local: build $(E2E_DEPS)
	E2E_ADDR=$(E2E_ADDR) E2E_DATA=$(E2E_DATA) test/e2e/local.sh $(BIN)/racksail

# What people do with the panel from start to finish, each journey against a
# racksail dev of its own that starts afresh for it. Playwright's report goes
# to build/e2e-journeys.
e2e-journeys: build $(E2E_DEPS)
	cd test/e2e && GO=$(GO) RACKSAIL_E2E_BINARY=$(CURDIR)/$(BIN)/racksail RACKSAIL_E2E_JOURNEY_PORT=$(E2E_JOURNEY_PORT) \
		RACKSAIL_E2E_REPORT=$(CURDIR)/build/e2e-journeys/playwright-report \
		RACKSAIL_E2E_RESULTS=$(CURDIR)/build/e2e-journeys/playwright-results npx playwright test --config journeys.config.ts

# Measures racksail dev in the core, web hosting and everything-on scenarios,
# filled with realistic data: start-up, the API's list and get operations at
# the 95th percentile, and idle memory, which only Linux's measurement is
# held to (test/README.md). The report and racksail dev's logs go to
# build/budgets. The UI's bundle budgets are held by its build.
BUDGETS_FLAGS ?=

.PHONY: budgets

budgets: build
	$(GO) run ./test/budgets -binary $(BIN)/racksail -out build/budgets $(BUDGETS_FLAGS)

# The browser suite compares every screen with the baselines in
# test/e2e/specs/__screenshots__ when RACKSAIL_E2E_VISUAL is set, as CI sets
# it. This rewrites them from this machine's rendering; CI's are Linux's, so
# its Screenshots workflow runs this and commits the result.
e2e-screenshots: build $(E2E_DEPS)
	@test "$$(uname -s)" = Linux || { echo "the visual baselines are rendered on Linux; run the Screenshots workflow on your branch instead"; exit 1; }
	E2E_ADDR=$(E2E_ADDR) E2E_DATA=$(E2E_DATA) RACKSAIL_E2E_VISUAL=1 test/e2e/local.sh $(BIN)/racksail --update-snapshots=all specs/visual.spec.ts

# Builds the UI with the pseudo-locales and checks every screen in them on a
# desktop and a phone: text that skipped the message catalogs, layouts that
# don't fit text a third longer, and right-to-left layouts that don't mirror.
# Playwright's report, with a screenshot of every screen, goes to
# build/e2e-pseudo. The panel behind the UI is built first, so compiling it
# doesn't count against the time Playwright gives it to start.
e2e-pseudo: $(UI_DEPS) $(E2E_DEPS)
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN)/racksail-pseudo ./cmd/racksail
	cd test/e2e && RACKSAIL_E2E_BINARY=$(CURDIR)/$(BIN)/racksail-pseudo \
		RACKSAIL_E2E_REPORT=$(CURDIR)/build/e2e-pseudo/playwright-report \
		RACKSAIL_E2E_RESULTS=$(CURDIR)/build/e2e-pseudo/playwright-results npx playwright test --config pseudo.config.ts

# The end-to-end suites' own tools and sources.
e2e-check: $(E2E_DEPS)
	cd test/e2e && node --test '*.test.mjs' 'pseudo/*.test.mjs' 'journeys/*.test.mjs'

cloud-image:
	mkdir -p $(dir $(CLOUD_IMAGE))
	curl --fail --silent --show-error --location --output $(dir $(CLOUD_IMAGE))SHA512SUMS $(CLOUD_URL)/SHA512SUMS
	curl --fail --silent --show-error --location --output $(CLOUD_IMAGE) $(CLOUD_URL)/$(notdir $(CLOUD_IMAGE))
	cd $(dir $(CLOUD_IMAGE)) && grep ' $(notdir $(CLOUD_IMAGE))$$' SHA512SUMS | $(SHA512SUM) --check

catalog-check:
	$(GO) run ./catalog/tool validate -dir catalog

catalog:
	rm -rf $(CATALOG_OUT) $(BIN)/catalog.tar.gz
	$(GO) run ./catalog/tool index -dir catalog -out $(CATALOG_OUT) -archive $(BIN)/catalog.tar.gz \
		$$(test -z "$$CATALOG_SIGNING_KEY" || echo -key-env CATALOG_SIGNING_KEY -public $(CATALOG_PUBLIC))

catalog-publish:
	@test -n "$$CATALOG_SIGNING_KEY" || { echo "publishing signs the index with CATALOG_SIGNING_KEY, which isn't set"; exit 1; }
	@test -f $(CATALOG_PUBLIC) || { echo "$(CATALOG_PUBLIC) is missing; see catalog/keys/README.md"; exit 1; }
	$(MAKE) catalog
	$(GO) run ./catalog/tool verify -dir $(CATALOG_OUT) -public $(CATALOG_PUBLIC)

licenses:
	$(GO) run ./packaging/licenses check

# Advisories that don't affect Racksail are listed, with their reasons, in
# packaging/osv-scanner.toml. govulncheck can't read it, so it runs through
# packaging/vulncheck, which can.
vulncheck:
	$(call fetch,$(GOVULNCHECK))
	$(call fetch,$(OSV_SCANNER))
	$(GO) run ./packaging/vulncheck -govulncheck $(GOVULNCHECK) -config packaging/osv-scanner.toml . sdk/go addons
	$(GO) run $(OSV_SCANNER) scan source --config packaging/osv-scanner.toml $(foreach f,$(shell git ls-files '*go.mod' '*package-lock.json' | grep -v '^\.'),--lockfile $(f))

# Reads the package lists of Debian and of the repositories beside it, over
# the network. make check holds the same packages to what
# internal/system/debian records of Debian's lists, without it.
debcheck:
	$(GO) run ./packaging/debcheck check

# Every fuzz target in the code, as its package's directory and its name,
# such as catalog/tool:FuzzCheckSVG; a nested module's targets count too.
FUZZ_TARGETS = $(shell git grep -l '^func Fuzz' -- '*_test.go' | grep -v '^\.' | xargs -n 1 dirname | sort -u | \
	while read -r dir; do sed -n "s|^func \(Fuzz[A-Za-z0-9_]*\).*|$$dir:\1|p" "$$dir"/*_test.go; done)
FUZZ_TARGET ?=

fuzz-list:
	@printf '%s\n' $(FUZZ_TARGETS)

# Runs every fuzz target, or FUZZ_TARGET alone, for FUZZ_TIME each, from its
# package's directory so a nested module's targets run too. CI fuzzes every
# target every day, each in a job of its own. An input that fails is saved in
# the package's testdata/fuzz, from where go test replays it on every run:
# commit it with the fix.
fuzz:
	@for t in $(or $(FUZZ_TARGET),$(FUZZ_TARGETS)); do \
		dir=$${t%%:*}; target=$${t#*:}; \
		echo "fuzzing $$target in $$dir for $(FUZZ_TIME)"; \
		(cd "$$dir" && $(GO) test -run '^$$' -fuzz "^$$target\$$" -fuzztime $(FUZZ_TIME) .) || exit 1; \
	done

# make gen rewrites the generated files, which docs/architecture/internals.md
# lists; any difference, or a file it adds, means they were committed out of
# date.
GENERATED :=spec ui/src/lib/api/schema.d.ts ui/src/design/theme.css ui/src/design/themes.json ui/src/design/theme.schema.json ui/src/design/brand.ts \
	'catalog/themes/*/theme.yaml' brand/logo brand/icons brand/terminal ui/public docs/site/src/assets/mark-light.svg \
	docs/site/src/assets/mark-dark.svg docs/site/public/favicon.svg internal/theme/mark_grid.go

gen-check: gen
	@git diff --exit-code -- $(GENERATED) && test -z "$$(git status --porcelain -- $(GENERATED))" || \
		{ git status --short -- $(GENERATED); echo "the generated files above are out of date; run make gen and commit them"; exit 1; }

sdk-check: $(SDK_TS_DEPS)
	$(call fetch,$(STATICCHECK))
	cd sdk/go && $(GO) vet ./... && $(GO) run $(STATICCHECK) ./... && $(GO) test ./...
	cd sdk/ts && $(NPM) run typecheck && $(NPM) test
	@test -n "$(PYTHON)" || { echo "the Python SDK's tests need Python 3.11 or later, and neither the PATH nor uv or pyenv has one (python3 is $$(python3 --version 2>&1)); install one, or name it with PYTHON=/path/to/python3"; exit 1; }
	cd sdk/python && PYTHONPATH=src $(PYTHON) -B -m unittest discover -s tests

# Every shell script in the repository, found by its first line whatever
# its name, such as iso/auto/config, the live system's hooks and the build
# scripts the builder's golden files keep, which its own test checks for
# every popular build too. The fixtures' synthetic servers are left out:
# their scripts are data, what a migrated server happens to hold. The
# number sign is written \043 because make versions disagree on escaping it.
SHELL_SCRIPTS = $(shell git ls-files | grep -v -e '^\.' -e '^test/fixtures/' | \
	xargs awk 'FNR == 1 { if (substr($$0, 1, 2) == "\043!" && $$0 ~ /^..(\/usr\/bin\/env |\/bin\/)(ba|da)?sh( |$$)/) print FILENAME; nextfile }')

# Lints the workflows and the shell scripts; CI runs it. actionlint also
# runs ShellCheck on the workflows' run steps, and the Debian package's
# maintainer scripts are checked as the package renders them.
ci-lint:
	@command -v shellcheck >/dev/null || { echo "make ci-lint needs ShellCheck: apt-get install shellcheck, or brew install shellcheck"; exit 1; }
	$(call fetch,$(ACTIONLINT))
	$(GO) run $(ACTIONLINT)
	shellcheck $(SHELL_SCRIPTS)
	rm -rf build/lint/deb
	$(GO) run ./packaging/deb -out build/lint/deb -license LICENSE
	shellcheck build/lint/deb/scripts/*

# The official add-ons in addons/, a Go module of their own built with the
# Go SDK: the LDAP and OpenID Connect sign-ins, Cloudflare DNS, the deploy
# guard and the chat notifier. Each add-on's version is its catalog
# manifest's, and its archive holds its program, called addon, as the panel
# unpacks it.
ADDONS = $(shell git ls-files 'addons/*/main.go' | grep -v '^addons/internal/' | xargs -n 1 dirname | xargs -n 1 basename)

.PHONY: addons addons-check

check: addons-check

addons-check:
	$(call fetch,$(STATICCHECK))
	cd addons && $(GO) vet ./... && GOOS=linux $(GO) vet ./...
	cd addons && $(GO) run $(STATICCHECK) ./... && $(GO) run -exec 'env GOOS=linux' $(STATICCHECK) ./...
	cd addons && $(GO) test ./...

addons:
	rm -rf $(DIST)/addons && mkdir -p $(DIST)/addons && : > $(DIST)/addons/SHA256SUMS
	@for id in $(ADDONS); do \
		version=$$(sed -n 's/^version: *//p' catalog/addons/$$id/addon.yaml); \
		test -n "$$version" || { echo "catalog/addons/$$id/addon.yaml has no version"; exit 1; }; \
		for p in $(PLATFORMS); do arch=$${p#*/}; \
			(cd addons && GOOS=linux GOARCH=$$arch $(GO) build -trimpath -ldflags "-s -w -X main.version=$$version" \
				-o ../build/addons/$$id-$$arch/addon ./$$id) || exit 1; \
			(cd addons && $(GO) run ./internal/pack -program ../build/addons/$$id-$$arch/addon \
				-out $(abspath $(DIST))/addons/$$id-$$version-linux-$$arch.tar.gz) >> $(DIST)/addons/SHA256SUMS || exit 1; \
		done; \
	done
	@sed 's|  .*/|  |' $(DIST)/addons/SHA256SUMS > $(DIST)/addons/SHA256SUMS.tmp && mv $(DIST)/addons/SHA256SUMS.tmp $(DIST)/addons/SHA256SUMS
	@cat $(DIST)/addons/SHA256SUMS

# The FOSSBilling server manager in integrations/fossbilling is PHP; its
# tests run it against a fake panel with PHP 8.1 or later and nothing else.
PHP ?= php

.PHONY: integrations-check

check: integrations-check

integrations-check:
	@command -v $(PHP) >/dev/null || { echo "the FOSSBilling server manager's tests need PHP 8.1 or later, and there is no $(PHP) on the PATH; install it, or name it with PHP=/path/to/php"; exit 1; }
	cd integrations/fossbilling && $(PHP) tests/run.php

# The assistant's evaluation suites. ai-eval runs the scripted scenarios of
# what models of each size do, which make check runs too and every release
# runs on their own. ai-eval-live asks a real model: AI_EVAL_URL is a chat
# completions API, such as llama.cpp's server at http://127.0.0.1:8080/v1
# running a model from catalog/models, AI_EVAL_MODEL the model it
# serves and AI_EVAL_SIZE its size: small, medium or large. A key the API
# needs is read from RACKSAIL_AI_EVAL_KEY in the environment, so it never
# shows in the log.
AI_EVAL_URL   ?=
AI_EVAL_MODEL ?=
AI_EVAL_SIZE  ?= small

.PHONY: ai-eval ai-eval-live

ai-eval:
	$(GO) test ./modules/ai -run '^TestEval' -count=1 -v

ai-eval-live:
	@test -n "$(AI_EVAL_URL)" && test -n "$(AI_EVAL_MODEL)" || { echo "make ai-eval-live needs AI_EVAL_URL, the model's chat completions API, and AI_EVAL_MODEL, the model it serves"; exit 1; }
	RACKSAIL_AI_EVAL_URL="$(AI_EVAL_URL)" RACKSAIL_AI_EVAL_MODEL="$(AI_EVAL_MODEL)" RACKSAIL_AI_EVAL_SIZE="$(AI_EVAL_SIZE)" \
		$(GO) test ./modules/ai -run TestLiveEval -count=1 -v -timeout 60m
