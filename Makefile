# Build, test and package y2-remote.
#
#   make            build into bin/ (gateway, y2-remotectl, helper-linux, mockhelper, and y2-capture when it can be built)
#   make test       unit tests (Go with -race, web, the settings GUI's Python, capture's make check, the script tests)
#   make selftest   end-to-end tests with headless Chrome and the mock helper (scripts/selftest-chrome.sh)
#   make deb        build a .deb in dist/ (needs nfpm: go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2)
#   make rpm        build an .rpm in dist/ (build y2-capture on that distribution)
#   make licenses   regenerate THIRD_PARTY_LICENSES.md
#   make clean
#
# The package version is VERSION (default 0.0.0-dev). Where y2-capture cannot be built, no package is built (make deb fails).

VERSION ?= 0.0.0-dev
# VERSION goes into shell commands and package names (in the release workflow it comes from the tag), so only plain
# version characters are accepted. A dollar sign is refused here, before anything expands it; the rest in check-version
ifneq (,$(findstring $$,$(value VERSION)))
$(error VERSION must not contain a dollar sign)
endif
export VERSION
RELEASE ?= 1
ARCH ?= amd64
NFPM ?= $(shell command -v nfpm 2>/dev/null || echo $(HOME)/go/bin/nfpm)
GOFLAGS_BUILD := -trimpath -buildvcs=false
LDFLAGS := -s -w

PKG_WEB := /usr/share/y2-remote/web
PKG_DOC := /usr/share/doc/y2-remote
ROOT := dist/root

.PHONY: all build capture test test-runner test-go test-web test-gui test-capture test-scripts selftest check-version stage deb deb-terminal rpm licenses clean

all: build

build:
	mkdir -p bin
	cd gateway && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -ldflags '$(LDFLAGS)' -o ../bin/gateway ./cmd/gateway
	cd gateway && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -ldflags '$(LDFLAGS)' -o ../bin/y2-remotectl ./cmd/y2-remotectl
	cd helper-linux && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -ldflags '$(LDFLAGS)' -o ../bin/helper-linux ./cmd/helper-linux
	cd mockhelper && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -ldflags '$(LDFLAGS)' -o ../bin/mockhelper .
	@if pkg-config --exists libpipewire-0.3 gstreamer-app-1.0 gstreamer-allocators-1.0 gstreamer-video-1.0 2>/dev/null; then \
		$(MAKE) -s capture; \
	else \
		echo "note: the development packages needed to build y2-capture are missing (see README); the helper draws the cursor into the video" >&2; \
	fi

capture:
	$(MAKE) -C capture out/y2-capture
	install -m 0755 capture/out/y2-capture bin/y2-capture

test: test-runner test-go test-web test-gui test-capture test-scripts

# Runs go test, node --test or unittest, and names each skipped test in a line "SKIP <kind>/<name>: <reason>"
RUN_TESTS := python3 $(CURDIR)/scripts/run-tests.py

test-runner:
	PYTHONDONTWRITEBYTECODE=1 python3 scripts/test_run_tests.py

# Go tests run with temporary XDG_RUNTIME_DIR, XDG_CONFIG_HOME and XDG_STATE_HOME, so that no test can reach the
# resident gateway's or helper's sockets, configuration or state (the test binaries also refuse to: ipc.GuardDefaultPath).
# GOENV keeps go's own settings file, which lives under the real XDG_CONFIG_HOME
test-go:
	t=$$(mktemp -d) && mkdir -m 700 "$$t/run" "$$t/config" "$$t/state" && GOENV=$$(go env GOENV) && \
	for m in ipc gateway helper-linux helper-windows mockhelper; do \
		(cd $$m && export GOENV XDG_RUNTIME_DIR="$$t/run" XDG_CONFIG_HOME="$$t/config" XDG_STATE_HOME="$$t/state" && \
			go vet ./... && $(RUN_TESTS) go -race -count=1 ./...) || { rm -rf "$$t"; exit 1; }; \
	done; \
	rm -rf "$$t"

# One file per node --test run (node 22 does not accept a directory)
test-web:
	for f in web/test/*.test.js; do $(RUN_TESTS) js "$$f" || exit 1; done

# The parts of the settings GUI (y2-remote-settings) that do not depend on GTK, including the translations (test_i18n.py).
# Standard library only
test-gui:
	PYTHONDONTWRITEBYTECODE=1 $(RUN_TESTS) python discover -s settings-gui/tests -p 'test_*.py'

test-capture:
	$(MAKE) -C capture check

test-scripts:
	./contrib/system/test-root-scripts.sh
	./contrib/system/test-headless-resume.sh
	./scripts/test-packaging.sh
	./scripts/test-settings.sh
	./scripts/test-try-settings-gui.sh

selftest:
	./scripts/selftest-chrome.sh
	./scripts/test-settings-chrome.sh

check-version:
	@case "$$VERSION" in [0-9]*) ;; *) echo "VERSION must start with a digit" >&2; exit 1 ;; esac
	@case "$$VERSION" in *[!0-9A-Za-z.+~-]*) echo "VERSION may contain only letters, digits and . + ~ -" >&2; exit 1 ;; esac

# Lay out the package contents in dist/root/
stage: check-version
	rm -rf dist/root
	install -d $(ROOT)/usr/bin $(ROOT)/usr/libexec/y2-remote $(ROOT)/usr/share/y2-remote \
		$(ROOT)/usr/lib/systemd/user $(ROOT)/usr/share/doc/y2-remote $(ROOT)/usr/share/y2-remote/contrib/system/systemd \
		$(ROOT)/usr/share/y2-remote/settings/y2remote_settings $(ROOT)/usr/share/applications \
		$(ROOT)/usr/share/locale/ja/LC_MESSAGES
	cd gateway && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) \
		-ldflags '$(LDFLAGS) -X main.defaultWebDir=$(PKG_WEB) -X main.version=$(VERSION)' -o ../$(ROOT)/usr/bin/y2-remote-gateway ./cmd/gateway
	cd gateway && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -ldflags '$(LDFLAGS)' -o ../$(ROOT)/usr/bin/y2-remotectl ./cmd/y2-remotectl
	# The settings GUI (Python with GTK4 and libadwaita) and its Japanese translation (compiled without gettext-tools)
	install -m 0755 settings-gui/y2-remote-settings $(ROOT)/usr/bin/y2-remote-settings
	install -m 0644 settings-gui/y2remote_settings/*.py $(ROOT)/usr/share/y2-remote/settings/y2remote_settings/
	install -m 0644 settings-gui/io.github.jyz002xyz.Y2RemoteSettings.desktop $(ROOT)/usr/share/applications/
	python3 settings-gui/tools/msgfmt.py -o $(ROOT)/usr/share/locale/ja/LC_MESSAGES/y2-remote-settings.mo settings-gui/po/ja.po
	cd helper-linux && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -ldflags '$(LDFLAGS)' \
		-o ../$(ROOT)/usr/libexec/y2-remote/helper-linux ./cmd/helper-linux
	$(MAKE) -C capture out/y2-capture
	install -m 0755 capture/out/y2-capture $(ROOT)/usr/libexec/y2-remote/y2-capture
	install -m 0755 scripts/is-headless-session.sh $(ROOT)/usr/libexec/y2-remote/is-headless-session
	cp -r web $(ROOT)/usr/share/y2-remote/web
	rm -rf $(ROOT)/usr/share/y2-remote/web/test
	for f in contrib/system/*.sh contrib/system/README.md contrib/system/README.ja.md; do \
		case $$f in */test-*) ;; *) install -m 0644 "$$f" $(ROOT)/usr/share/y2-remote/contrib/system/ ;; esac; done
	install -m 0644 contrib/system/systemd/* $(ROOT)/usr/share/y2-remote/contrib/system/systemd/
	for u in y2-remote-gateway y2-remote-helper y2-remote-shell; do \
		sed -e 's|@WORKDIR@|%h|g' -e 's|@GATEWAY@|/usr/bin/y2-remote-gateway|g' -e 's|@GATEWAYBIN@|/usr/bin/y2-remote-gateway|g' \
			-e 's|@HELPER@|/usr/libexec/y2-remote/helper-linux|g' \
			-e 's|@IS_HEADLESS@|/usr/libexec/y2-remote/is-headless-session|g' \
			deploy/systemd-user/$$u.service > $(ROOT)/usr/lib/systemd/user/$$u.service; \
	done
	# The documents keep the layout of the repository, so that the links between them and the commands in them work
	install -m 0644 README.md README.ja.md SECURITY.md SECURITY.ja.md CHANGELOG.md CHANGELOG.ja.md LICENSE NOTICE THIRD_PARTY_LICENSES.md $(ROOT)$(PKG_DOC)/
	install -d $(ROOT)$(PKG_DOC)/docs $(ROOT)$(PKG_DOC)/contrib/system $(ROOT)$(PKG_DOC)/deploy/systemd-user
	for f in docs/*.md; do case $$f in docs/upstream-report-*) ;; *) install -m 0644 "$$f" $(ROOT)$(PKG_DOC)/docs/ ;; esac; done
	install -m 0644 contrib/system/README.md contrib/system/README.ja.md $(ROOT)$(PKG_DOC)/contrib/system/
	install -m 0644 deploy/systemd-user/*-sandbox.conf $(ROOT)$(PKG_DOC)/deploy/systemd-user/
	# Owned by root with 0755 (directories and executables) and 0644, whatever the umask of the working directory
	chmod -R u=rwX,go=rX $(ROOT)

# The file is named after VERSION as it is: nfpm's own name has a ~ for a pre-release (0.1.0~rc.1-1), which GitHub
# Releases replaces, and then the names in SHA256SUMS do not match the downloaded files
deb: stage
	VERSION=$(VERSION) RELEASE=$(RELEASE) ARCH=$(ARCH) $(NFPM) package -f packaging/nfpm.yaml -p deb \
		-t dist/y2-remote_$(VERSION)_$(ARCH).deb

# Only the gateway and the terminals, for a server without a desktop (docs/TERMINAL.md)
deb-terminal: stage
	VERSION=$(VERSION) RELEASE=$(RELEASE) ARCH=$(ARCH) $(NFPM) package -f packaging/nfpm-terminal.yaml -p deb \
		-t dist/y2-remote-terminal_$(VERSION)_$(ARCH).deb

rpm: stage
	VERSION=$(VERSION) RELEASE=$(RELEASE) ARCH=$(ARCH) $(NFPM) package -f packaging/nfpm.yaml -p rpm -t dist/

licenses:
	./scripts/gen-third-party-licenses.sh > THIRD_PARTY_LICENSES.md

clean:
	rm -rf bin dist
	$(MAKE) -C capture clean
