# y2-remote

[English](README.md)

GNOME（Wayland）のデスクトップを、ブラウザだけで操作するリモートデスクトップです。

- クライアントは Chrome・Firefox・iPhone や iPad の Safari（専用のアプリは不要）
- 映像は WebRTC（H.264）、入力は DataChannel。VA-API があればハードウェアでエンコードする
- ログインはパスキー（WebAuthn）だけ。パスワードはない
- 日本語などの入力は、手元の IME やソフトウェアキーボードで変換・確定した文字列を、IBus でホストに入れる
- ホストのカーソルを手元で描く（遅れの少ない表示）。タッチ操作、拡大、HUD
- 画面と入力の権限はヘルパーだけが持ち、ネットワークに出るゲートウェイは持たない
- GDM のヘッドレスセッションの中で動かせる（機械の前の画面に操作が映らない。任意）
- 操作のない接続は自動で切る（既定 30 分）

Tailscale などの閉じたネットワークの中で、ホストの持ち主 1 人が使うことを前提にしています。

言語：ブラウザのクライアント、設定のアプリ、`y2-remotectl` は、英語を既定とし、ブラウザやロケールが日本語なら日本語で表示します
（ブラウザのクライアントは HUD の「設定」のタブでも切り替えられます。[docs/SETTINGS.ja.md](docs/SETTINGS.ja.md)）。ログと監査ログは常に英語です。

## セキュリティ上の注意

- **公開のインターネットには出さないでください。** Tailscale の tailnet などの閉じたネットワークの中で使います
- 境界はパスキー（WebAuthn）と TLS です。ログインにパスワードはなく、ループバック以外の待ち受けでは TLS が必須です
- ホストで**同じユーザーとして動くプロセスは、画面の取得と入力の注入ができます**（ヘルパーの IPC のソケットはユーザーだけが使え、同じユーザーのプロセスは信頼の境界の内側です）。信頼できないプログラムを同じユーザーで動かさないでください
- 詳しくは [SECURITY.ja.md](SECURITY.ja.md)（脅威モデルと、脆弱性の非公開の報告の方法）

## 対応する環境

| | 状態 |
|---|---|
| Ubuntu 26.04 LTS（GNOME 50、GDM 50、PipeWire 1.6、GStreamer 1.28） | **対応**（開発と確認に使っている環境。.deb を配布） |
| Fedora の現行版（GNOME） | **試験中（未確認）**（.rpm を作るが、動作は確かめていない。H.264 のエンコーダが Fedora の公式のリポジトリにないため、RPM Fusion の `gstreamer1-plugin-x264`、または VA-API の H.264 エンコードに対応したドライバが要る） |
| ほかの GNOME（Wayland）の配布 | ソースから作れば動く見込み（未確認）。Mutter の ScreenCast / RemoteDesktop の API、PipeWire、GStreamer を使う |
| ヘッドレスセッション | GDM の `gnome-headless-session@.service` が要る（GDM 50 で確認）。このユニットがない版では使えない。普段のデスクトップでの共有はできる |
| GNOME 以外（KDE Plasma、wlroots 系など）、X11 のセッション | **対応しない**（Mutter の API を直接使うため） |
| macOS のホスト | 未実装 |
| クライアント | Chrome・Edge・Firefox（デスクトップ）、iPhone・iPad の Safari。パスキーが使えること |

## 導入（パッケージ）

[Releases](https://github.com/jyz002xyz/y2-remote/releases) から .deb（Ubuntu 26.04）を取得して入れます。

```sh
sha256sum --check --ignore-missing SHA256SUMS                     # リリースに添えたチェックサム
gh attestation verify y2-remote_<版>_amd64.deb --repo jyz002xyz/y2-remote   # このリポジトリのリリースの workflow で作られたか
sudo apt install ./y2-remote_<版>_amd64.deb
```

入るもの：

- `/usr/bin/y2-remote-gateway`（ゲートウェイ）、`/usr/libexec/y2-remote/`（helper-linux、y2-capture）
- ユーザーユニット `/usr/lib/systemd/user/y2-remote-{gateway,helper}.service`（**有効にはしない**）
- 設定の見本 `/etc/y2-remote/gateway.conf`・`helper.conf`（すべてコメント）
- システムグループ `y2-remote-tls` と、証明書の置き場所 `/etc/y2-remote/tls/`（0750）
- システムの設定を変える任意のスクリプト `/usr/share/y2-remote/contrib/system/`（**実行はしない**）

apt・dnf で更新できる署名つきのリポジトリは、今後用意する予定です。それまでは Releases から入れ直してください。

## 初期設定

詳しくは [docs/CONFIGURATION.ja.md](docs/CONFIGURATION.ja.md) にあります。

1. 構成を選び、必要なら `~/.config/y2-remote/gateway.conf`（または `/etc/y2-remote/gateway.conf`）に書きます
   - **ローカル構成**（同じマシンのブラウザから）：設定は不要。`http://localhost:8443/` で開きます
   - **serve 構成**：`tailscale serve` が TLS を終端します。MagicDNS 名を `rp-id` と `allow-host` に書きます
   - **直接 TLS 構成**：`listen = tailscale:8443` とし、自分のドメインの証明書を `/etc/y2-remote/tls/` に置きます
2. ユーザーユニットを有効にします

   ```sh
   systemctl --user enable --now y2-remote-gateway.service
   systemctl --user enable --now y2-remote-helper.service
   loginctl enable-linger      # ログインしていない間も動かすとき
   ```

   ヘルパーは、既定では GDM のヘッドレスセッションの中でだけ動きます。普段のデスクトップで使うときは、
   [docs/CONFIGURATION.ja.md](docs/CONFIGURATION.ja.md) の手順で条件を外します

## パスキーの登録

```sh
y2-remote-gateway enroll --admin --label phone
```

表示された `https://…/enroll#token=…`（1 回限り・10 分）を、登録する端末のブラウザで開いてパスキーを作ります。
以後はその URL のホストを開いてログインします。管理者は `/admin` でパスキーの一覧・削除ができます。

## ソースから作る

Go 1.26 以降が要ります。y2-capture（カーソルを手元で描く経路）には C の開発用のパッケージが要ります（なければその経路なしで動きます）。

```sh
# Ubuntu 26.04
sudo apt install golang-go gcc make pkg-config libpipewire-0.3-dev libspa-0.2-dev \
  libgstreamer1.0-dev libgstreamer-plugins-base1.0-dev \
  gstreamer1.0-tools gstreamer1.0-plugins-base gstreamer1.0-plugins-bad gstreamer1.0-pipewire gstreamer1.0-plugins-ugly ibus
make                    # bin/ に作る
./scripts/run-dev.sh    # モックヘルパーで試す（http://localhost:8443/）
./scripts/install-user-units.sh   # 常駐させる（ユーザーユニット）
./scripts/check-deployed.sh       # ソースを更新した後に、bin/ の作り直しが要るかを見る（読み取りだけ）
```

常駐のゲートウェイは `web/` をそのまま配りますが、配るのは自分の知っているファイルだけです。ソースを更新したら
`check-deployed.sh` を実行し、作り直しが要ると出たら `install-user-units.sh` で作り直してください。web ページより
古いゲートウェイでは、画面の代わりに知らせが出ます。

試験：

```sh
make test               # Go（-race）、web（node）、capture（サニタイザ、fuzz）、スクリプト
make selftest           # ヘッドレス Chrome とモックヘルパーの通しの試験（Chrome か Chromium と ffmpeg が要る）
./scripts/selftest-helper-linux.sh   # 実際の GNOME のセッションで helper-linux を試す（入力は送らない）
```

パッケージ：`make deb VERSION=0.1.0`（[nfpm](https://nfpm.goreleaser.com/) が要る）。リリースの .deb と .rpm は GitHub Actions で、
それぞれの配布のコンテナの中で作ります（[.github/workflows/release.yml](.github/workflows/release.yml)）。

## 文書

- [docs/ARCHITECTURE.ja.md](docs/ARCHITECTURE.ja.md)：設計
- [docs/CONFIGURATION.ja.md](docs/CONFIGURATION.ja.md)：設定と使い方
- [docs/SETTINGS.ja.md](docs/SETTINGS.ja.md)：起動したまま設定を変える（CLI の `y2-remotectl` と GUI の `y2-remote-settings`）
- [docs/IPC.ja.md](docs/IPC.ja.md)：ゲートウェイとヘルパーの間の IPC の仕様
- macOS と Windows（作業中、まだ使えません）：[docs/PLATFORMS.ja.md](docs/PLATFORMS.ja.md)（決定事項と OS ごとの差）、
  [docs/HELPER-MACOS.ja.md](docs/HELPER-MACOS.ja.md)、[docs/HELPER-WINDOWS.ja.md](docs/HELPER-WINDOWS.ja.md)
- [docs/CLIPBOARD.ja.md](docs/CLIPBOARD.ja.md)：クリップボードの共有（Linux は実装済み、macOS と Windows は設計のみ）
- [docs/SECURE-INPUT.ja.md](docs/SECURE-INPUT.ja.md)：ロック画面とパスワードの欄での安全な入力（Linux は実装済み、macOS と
  Windows は設計のみ）
- [SECURITY.ja.md](SECURITY.ja.md)：脅威モデルと、脆弱性の報告の方法
- [contrib/system/README.ja.md](contrib/system/README.ja.md)：ヘッドレスセッションなど、システムの設定を変える任意の手順

## ライセンス

Apache License 2.0（[LICENSE](LICENSE)）。依存するもののライセンスは [NOTICE](NOTICE) と [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) にあります。
