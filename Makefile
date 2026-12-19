# y2-remote のビルド・試験・パッケージ。
#
#   make            bin/ にビルドする（gateway・y2-remotectl・helper-linux・mockhelper、作れれば y2-capture）
#   make test       単体テスト（Go の -race、web、設定の GUI の Python、capture の make check、スクリプトの試験）
#   make selftest   ヘッドレス Chrome とモックヘルパーの通しの試験（scripts/selftest-chrome.sh）
#   make deb        dist/ に .deb を作る（nfpm が要る：go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2）
#   make rpm        dist/ に .rpm を作る（y2-capture は、そのディストリビューションの上でビルドすること）
#   make licenses   THIRD_PARTY_LICENSES.md を作り直す
#   make clean
#
# パッケージの版は VERSION（既定 0.0.0-dev）。y2-capture を作れない環境では、パッケージは作らない（make deb が失敗する）。

VERSION ?= 0.0.0-dev
RELEASE ?= 1
ARCH ?= amd64
NFPM ?= $(shell command -v nfpm 2>/dev/null || echo $(HOME)/go/bin/nfpm)
GOFLAGS_BUILD := -trimpath -buildvcs=false
LDFLAGS := -s -w

PKG_WEB := /usr/share/y2-remote/web
ROOT := dist/root

.PHONY: all build capture test test-go test-web test-gui test-capture test-scripts selftest stage deb rpm licenses clean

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
		echo "注意：y2-capture のビルドに要る開発用のパッケージがありません（README）。helper はカーソルを映像に描き込む方式で動きます" >&2; \
	fi

capture:
	$(MAKE) -C capture out/y2-capture
	install -m 0755 capture/out/y2-capture bin/y2-capture

test: test-go test-web test-gui test-capture test-scripts

test-go:
	for m in ipc gateway helper-linux mockhelper; do (cd $$m && go vet ./... && go test -race -count=1 ./...) || exit 1; done

test-web:
	for f in web/test/*.test.js; do node --test "$$f" || exit 1; done

# 設定の GUI（y2-remote-settings）の GTK に依存しない部分。標準ライブラリだけで動く
test-gui:
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s settings-gui/tests -p 'test_*.py'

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

# パッケージの中身を dist/root/ に並べる
stage:
	rm -rf dist/root
	install -d $(ROOT)/usr/bin $(ROOT)/usr/libexec/y2-remote $(ROOT)/usr/share/y2-remote \
		$(ROOT)/usr/lib/systemd/user $(ROOT)/usr/share/doc/y2-remote $(ROOT)/usr/share/y2-remote/contrib/system/systemd \
		$(ROOT)/usr/share/y2-remote/settings/y2remote_settings $(ROOT)/usr/share/applications
	cd gateway && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) \
		-ldflags '$(LDFLAGS) -X main.defaultWebDir=$(PKG_WEB) -X main.version=$(VERSION)' -o ../$(ROOT)/usr/bin/y2-remote-gateway ./cmd/gateway
	cd gateway && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -ldflags '$(LDFLAGS)' -o ../$(ROOT)/usr/bin/y2-remotectl ./cmd/y2-remotectl
	# 設定の GUI（Python と GTK4・libadwaita）
	install -m 0755 settings-gui/y2-remote-settings $(ROOT)/usr/bin/y2-remote-settings
	install -m 0644 settings-gui/y2remote_settings/*.py $(ROOT)/usr/share/y2-remote/settings/y2remote_settings/
	install -m 0644 settings-gui/io.github.jyz002xyz.Y2RemoteSettings.desktop $(ROOT)/usr/share/applications/
	cd helper-linux && CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -ldflags '$(LDFLAGS)' \
		-o ../$(ROOT)/usr/libexec/y2-remote/helper-linux ./cmd/helper-linux
	$(MAKE) -C capture out/y2-capture
	install -m 0755 capture/out/y2-capture $(ROOT)/usr/libexec/y2-remote/y2-capture
	install -m 0755 scripts/is-headless-session.sh $(ROOT)/usr/libexec/y2-remote/is-headless-session
	cp -r web $(ROOT)/usr/share/y2-remote/web
	rm -rf $(ROOT)/usr/share/y2-remote/web/test
	for f in contrib/system/*.sh contrib/system/README.md contrib/system/README.ja.md; do install -m 0644 "$$f" $(ROOT)/usr/share/y2-remote/contrib/system/; done
	install -m 0644 contrib/system/systemd/* $(ROOT)/usr/share/y2-remote/contrib/system/systemd/
	for u in y2-remote-gateway y2-remote-helper; do \
		sed -e 's|@WORKDIR@|%h|g' -e 's|@GATEWAY@|/usr/bin/y2-remote-gateway|g' \
			-e 's|@HELPER@|/usr/libexec/y2-remote/helper-linux|g' \
			-e 's|@IS_HEADLESS@|/usr/libexec/y2-remote/is-headless-session|g' \
			deploy/systemd-user/$$u.service > $(ROOT)/usr/lib/systemd/user/$$u.service; \
	done
	install -m 0644 README.md README.ja.md SECURITY.md SECURITY.ja.md LICENSE NOTICE THIRD_PARTY_LICENSES.md \
		docs/CONFIGURATION.md docs/CONFIGURATION.ja.md docs/ARCHITECTURE.md docs/ARCHITECTURE.ja.md \
		docs/IPC.md docs/IPC.ja.md docs/SETTINGS.md docs/SETTINGS.ja.md $(ROOT)/usr/share/doc/y2-remote/
	# 作業ディレクトリの umask によらず、root の所有で 0755（ディレクトリと実行ファイル）・0644 にする
	chmod -R u=rwX,go=rX $(ROOT)

deb: stage
	VERSION=$(VERSION) RELEASE=$(RELEASE) ARCH=$(ARCH) $(NFPM) package -f packaging/nfpm.yaml -p deb -t dist/

rpm: stage
	VERSION=$(VERSION) RELEASE=$(RELEASE) ARCH=$(ARCH) $(NFPM) package -f packaging/nfpm.yaml -p rpm -t dist/

licenses:
	./scripts/gen-third-party-licenses.sh > THIRD_PARTY_LICENSES.md

clean:
	rm -rf bin dist
	$(MAKE) -C capture clean
