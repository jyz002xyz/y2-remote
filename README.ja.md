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

閉じたネットワークの中で、ホストの持ち主 1 人が使うことを前提にしています。

## 端末からホストへの届き方

- **考え方**：y2-remote は、リモートデスクトップそのものに専念します。端末からホストへネットワークで届くようにすることは、そのための
  ほかのソフトウェアに任せます（代表は Tailscale）。端末からホストへ直接届く環境なら、y2-remote だけで使えるのがあるべき姿です
- **今の版**：ゲートウェイが待ち受けるのは、その機械自身（ループバック）と、その機械の Tailscale のアドレスだけです。
  **ほかの端末から使えるのは、Tailscale を通したときだけです。** 普通の LAN やほかの VPN では、端末からホストへ届いても使えません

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
| Fedora の現行版（GNOME） | **未確認**。パッケージは配布しない（ソースから `make rpm` で .rpm を作れるが、動作は誰も確かめていない。H.264 のエンコーダが Fedora の公式のリポジトリにないため、RPM Fusion の `gstreamer1-plugin-x264`、または VA-API の H.264 エンコードに対応したドライバが要る） |
| ほかの GNOME（Wayland）の配布 | ソースから作れば動く見込み（未確認）。Mutter の ScreenCast / RemoteDesktop の API、PipeWire、GStreamer を使う |
| ヘッドレスセッション | GDM の `gnome-headless-session@.service` が要る（GDM 50 で確認）。このユニットがない版では使えない。普段のデスクトップでの共有はできる |
| GNOME 以外（KDE Plasma、wlroots 系など）、X11 のセッション | **対応しない**（Mutter の API を直接使うため） |
| macOS のホスト | 動作は 1 台の実機（macOS 27.3）で確認。署名のあるパッケージはまだない |
| Windows のホスト | 作業中。パッケージはまだない |
| クライアント | Chrome・Edge・Firefox（デスクトップ）、iPhone・iPad の Safari。パスキーが使えること |

## 導入（パッケージ）

[Releases](https://github.com/jyz002xyz/y2-remote/releases) から .deb（Ubuntu 26.04）を取得して入れます。

```sh
sha256sum --check --ignore-missing SHA256SUMS   # 最後まで取れているか
# このリポジトリのリリースの workflow で作られたか（入れ替えを見つけるのはこちら）。
# gh は GitHub のコマンドの道具（入れた後に gh auth login）。Ubuntu 26.04 に付属の版（2.46）は古くて使えないので、
# GitHub の案内で入れる：https://github.com/cli/cli/blob/trunk/docs/install_linux.md
gh attestation verify y2-remote_<版>_amd64.deb --repo jyz002xyz/y2-remote \
  --signer-workflow jyz002xyz/y2-remote/.github/workflows/release.yml --source-ref refs/tags/v<版>
sudo apt install ./y2-remote_<版>_amd64.deb
```

入るもの：

- `/usr/bin/y2-remote-gateway`（ゲートウェイ）、`/usr/libexec/y2-remote/`（helper-linux、y2-capture）
- ユーザーユニット `/usr/lib/systemd/user/y2-remote-{gateway,helper}.service`（**有効にはしない**）
- 設定の見本 `/etc/y2-remote/gateway.conf`・`helper.conf`（すべてコメント）
- システムグループ `y2-remote-tls` と、証明書の置き場所 `/etc/y2-remote/tls/`（0750）
- システムの設定を変える任意のスクリプト `/usr/share/y2-remote/contrib/system/`（**実行はしない**）

更新するときは、新しい版の .deb を同じ手順で入れてから、自分のユーザーでサービスを起動し直します（接続中の端末は切れます）：

```sh
systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service
```

y2-remote が何をどこに置くかと、削除の手順：[docs/CONFIGURATION.ja.md の 7 章](docs/CONFIGURATION.ja.md#7-ファイルの場所更新削除)

## 最初の手順

普段使っているデスクトップを、スマートフォンやほかのパソコンから操作するまでの、いちばん短い道です。この機械と端末の両方に Tailscale が要ります
（[入れ方](https://tailscale.com/download)。先に両方でログインしておきます）。tailnet では [MagicDNS と HTTPS の証明書](https://tailscale.com/kb/1153/enabling-https)を有効にしておきます。

**HTTPS の証明書を取ると、この機械の名前と tailnet の名前が公開されます**。証明書はすべて、誰でも見られる記録（Certificate Transparency）に残り、消せません。
人に見られて困る名前なら、手順 4 の前に Tailscale で機械の名前を変えてください。

どの手順も、root ではなく自分のユーザーで行います。`host1.tailnet-example.ts.net` は、この機械の名前に置き換えます（`tailscale status --peers=false --json | grep DNSName` で出る名前から、最後の点を除いたもの）。

1. 設定ファイルを作ります。ほかの人が書けるファイルはゲートウェイが拒否するので、自分だけのものにします

   ```sh
   mkdir -p ~/.config/y2-remote && touch ~/.config/y2-remote/gateway.conf
   chmod 0700 ~/.config/y2-remote && chmod 0600 ~/.config/y2-remote/gateway.conf
   ```

   中身はこう書きます：

   ```ini
   ice-ip = tailscale
   rp-id = host1.tailnet-example.ts.net
   allow-host = host1.tailnet-example.ts.net
   ```

2. どの画面を共有するかを決めます。この手順を飛ばすと、ヘルパーは GDM のヘッドレスセッションの中でしか動かず、映像が出ません
   - **普段のデスクトップ**：遠隔での操作は、機械の前の画面にも映ります。**その画面がロックされている間は、GNOME が共有を断ります**。
     映像は出ず、端末からロックを解くこともできません。GNOME は、しばらく操作がないと自動でロックします（設定 → プライバシーとセキュリティ → 画面ロック）。
     接続中にロックされると、共有は終わり、そのまま止まります。ロックを解いた後に、端末の状態の画面で「再接続」を押してください（ページの読み込み直しでは戻りません）。
     機械から離れているときに使うなら、ヘッドレスセッションを選びます

     ```sh
     mkdir -p ~/.config/systemd/user/y2-remote-helper.service.d
     printf '[Service]\nExecCondition=\n' > ~/.config/systemd/user/y2-remote-helper.service.d/seat0.conf
     systemctl --user daemon-reload
     ```

   - **ヘッドレスセッション**（機械の前の画面には映らず、端末からロックを解ける）：ヘルパーはそのままにして、[contrib/system/README.ja.md](contrib/system/README.ja.md) の手順に進みます
3. サービスを起動します

   ```sh
   systemctl --user enable --now y2-remote-gateway.service y2-remote-helper.service
   ```

4. Tailscale に HTTPS を任せます。届くのは tailnet の中だけです（`tailscale funnel` はインターネットに公開するので使いません）

   ```sh
   sudo tailscale serve --bg --https=443 http://127.0.0.1:8443
   ```

5. パスキーを登録します

   ```sh
   y2-remote-gateway enroll --admin --label phone
   ```

   表示された `https://…/enroll#token=…`（1 回限り・10 分）を、登録する端末のブラウザで開いてパスキーを作ります。
   初めてのときは、Tailscale が証明書を取るため、開くまでに 1 分ほどかかることがあります
6. 以後は `https://host1.tailnet-example.ts.net/` を開いてログインします。管理者は `/admin` でパスキーの一覧・削除ができます

うまく動かないときは `journalctl --user -u y2-remote-gateway -u y2-remote-helper` を見ます。
ログインしていない間もゲートウェイを動かすには、`loginctl enable-linger` を実行します。

ほかの構成（Tailscale なしで同じ機械のブラウザから使う、自分のドメインの証明書を使う）とすべての設定は、[docs/CONFIGURATION.ja.md](docs/CONFIGURATION.ja.md) にあります。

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

パッケージ：`make deb VERSION=0.1.0`（[nfpm](https://nfpm.goreleaser.com/) が要る）。リリースの .deb は GitHub Actions で、
Ubuntu のコンテナの中で作ります（[release.yml](https://github.com/jyz002xyz/y2-remote/blob/main/.github/workflows/release.yml)）。

## 文書

- [docs/ARCHITECTURE.ja.md](docs/ARCHITECTURE.ja.md)：設計
- [docs/CONFIGURATION.ja.md](docs/CONFIGURATION.ja.md)：設定と使い方
- [docs/SETTINGS.ja.md](docs/SETTINGS.ja.md)：起動したまま設定を変える（CLI の `y2-remotectl` と GUI の `y2-remote-settings`）
- [docs/IPC.ja.md](docs/IPC.ja.md)：ゲートウェイとヘルパーの間の IPC の仕様
- macOS と Windows（作業中、まだ使えません）：[docs/PLATFORMS.ja.md](docs/PLATFORMS.ja.md)（決定事項と OS ごとの差）、
  [docs/HELPER-MACOS.ja.md](docs/HELPER-MACOS.ja.md)、[docs/HELPER-WINDOWS.ja.md](docs/HELPER-WINDOWS.ja.md)
- [docs/CLIPBOARD.ja.md](docs/CLIPBOARD.ja.md)：クリップボードの共有（Linux、macOS。Windows は文字と画像）
- [docs/SECURE-INPUT.ja.md](docs/SECURE-INPUT.ja.md)：ロック画面とパスワードの欄での安全な入力（Linux は実装済み、macOS と
  Windows は設計のみ）
- [SECURITY.ja.md](SECURITY.ja.md)：脅威モデルと、脆弱性の報告の方法
- [CHANGELOG.ja.md](CHANGELOG.ja.md)：版ごとの変更と、分かっている制限
- [contrib/system/README.ja.md](contrib/system/README.ja.md)：ヘッドレスセッションなど、システムの設定を変える任意の手順

## ライセンス

Apache License 2.0（[LICENSE](LICENSE)）。依存するもののライセンスは [NOTICE](NOTICE) と [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) にあります。
