# y2-remote

[English](README.md)

y2-remote は、Linux の GNOME（Wayland）デスクトップを、別のデバイスの Web ブラウザから操作するためのリモートデスクトップです。

このドキュメントでは、操作されるコンピューターを「ホスト」、操作に使うスマートフォンやコンピューターを「デバイス」と呼びます。

- デバイスに専用のアプリは必要ありません。Chrome、Firefox、iPhone・iPad の Safari で使用できます
- ログイン方法はパスキー（WebAuthn）のみです。パスワードによるログインはありません
- 日本語などの文字は、デバイスの IME やソフトウェアキーボードで変換し、確定した文字列をホストの IBus 経由で入力します
- 映像は WebRTC（H.264）、操作は WebRTC の DataChannel で送信します。VA-API を使用できるホストでは、ハードウェアでエンコードします
- ホストのカーソルをデバイス側で描画するため、操作の遅延を感じにくくなっています。タッチ操作、拡大表示、操作パネル（HUD）にも対応しています
- 画面の取得と入力の権限を持つのは「ヘルパー」だけです。ネットワークからの接続を受け付ける「ゲートウェイ」は、これらの権限を持ちません
- GDM のヘッドレスセッションでも動作します。ヘッドレスセッションでは、操作の内容がホストの画面に表示されません（任意）
- 操作のない状態が続くと、自動的に切断されます（既定では 30 分）

ホストの所有者 1 人が、閉じたネットワークの中で使用することを想定しています。

## デバイスからホストへの接続方法

y2-remote が提供するのは、リモートデスクトップの機能だけです。デバイスからホストまでのネットワーク接続には、Tailscale などの専用のソフトウェアか、自分のネットワークを使用します。
既定の設定では、ゲートウェイが接続を待ち受けるのは、ホスト自身（ループバック）か、ホストの Tailscale のアドレスだけです。

接続方法は 2 つあります。**どちらを選べばよいか分からない場合は、Tailscale を使用してください。**

| | Tailscale を使用する（標準） | 自分のネットワークを使用する |
|---|---|---|
| 適している人 | ほとんどの人。外出先からも接続できます | Tailscale を使用したくない人。自宅の LAN の中で使用するか、自分で運用する WireGuard の VPN を使って外から接続します |
| 証明書 | Tailscale の証明書を使用できます | [自分で用意します](#証明書の選び方) |
| ログイン画面にアクセスできるデバイス | 自分の tailnet のデバイス | **そのネットワークのすべてのデバイス** |
| 設定方法 | このドキュメントの手順 | [自分の VPN で使う](docs/CONFIGURATION.ja.md#自分の-vpn-で使うwireguard)、[自分の LAN で使う](docs/CONFIGURATION.ja.md#自分の-lan-で使うwi-fi有線)（Linux のみ） |

Linux では、両方を同時に使用することもできます（[家では LAN、外では Tailscale で使う](docs/CONFIGURATION.ja.md#家では-lan外では-tailscale-で使う)）。

## 表示言語

ブラウザの画面、設定アプリ、`y2-remotectl` は、ブラウザやシステムの言語が日本語の場合は日本語で、それ以外の場合は英語で表示されます。
ブラウザの画面の言語は、HUD の「設定」タブで変更できます（[docs/SETTINGS.ja.md](docs/SETTINGS.ja.md)）。ログと監査ログは、常に英語です。

## セキュリティ上の注意

- **インターネットに公開しないでください。** Tailscale の tailnet など、閉じたネットワークの中で使用してください
- 外部からの不正な接続は、パスキー（WebAuthn）と TLS によって防いでいます。パスワードによるログインはありません。ループバック以外のアドレスで待ち受ける場合は、TLS が必須です
- **ホスト上で同じユーザーとして動作するプログラムは、画面の内容を取得することも、入力を送信することもできます。** ヘルパーのソケットにアクセスできるのはそのユーザーだけですが、
  同じユーザーのプログラムどうしは区別されません。信頼できないプログラムを、同じユーザーで実行しないでください
- デバイスの紛失、ホスト名の公開、tailnet への侵入など、起こりうる問題とその対策：[使用時のリスクと対策](SECURITY.ja.md#使用時のリスクと対策)
- 想定している脅威と、脆弱性の報告方法：[SECURITY.ja.md](SECURITY.ja.md)

## 対応環境

| | 状況 |
|---|---|
| Ubuntu 26.04 LTS（GNOME 50、GDM 50、PipeWire 1.6、GStreamer 1.28） | **対応**。開発とテストに使用している環境です。.deb パッケージを提供しています |
| Debian 13（GNOME 48、GDM 48、PipeWire 1.4、GStreamer 1.26） | 同じ .deb パッケージをインストールして使用できます（1 台の仮想マシンで、x264 の映像、入力、文字を確認しました）。GDM 48 はヘッドレスセッションに対応していないため、共有できるのは普段使用しているデスクトップだけです。Chromium では、日本語などの確定した文字列が入力されないことがありました。クリップボードを使って貼り付ける方式では、毎回入力できました（「入力」タブの「文字」で切り替えられます） |
| 現行の Fedora（GNOME） | **未確認**。パッケージは提供していません。`make rpm` でソースコードから .rpm パッケージを作成できますが、動作は確認されていません。Fedora の公式リポジトリには H.264 のエンコーダーがないため、RPM Fusion の `gstreamer1-plugin-x264` か、H.264 のエンコードに対応した VA-API ドライバーが必要です |
| GNOME（Wayland）を使用するほかのディストリビューション | 未確認。ソースコードからビルドすれば動作する見込みです。Mutter の ScreenCast / RemoteDesktop API、PipeWire、GStreamer を使用します |
| ヘッドレスセッション | GDM の `gnome-headless-session@.service` が必要です（GDM 50 で確認）。このユニットがない GDM では使用できませんが、普段使用しているデスクトップは共有できます |
| GNOME 以外のデスクトップ（KDE Plasma、wlroots 系など）、X11 のセッション | **非対応**。Mutter の API を直接使用しているためです |
| macOS のホスト | 1 台の Mac（macOS 27.3）で動作を確認しました。パッケージは、まだ提供していません |
| Windows のホスト | Windows 11（x64）の試用版があります。Tailscale 経由の接続にのみ対応しています。インストーラーには署名がありません。使用する前に [docs/WINDOWS.ja.md](docs/WINDOWS.ja.md) をお読みください |
| デバイス | コンピューターの Chrome・Edge・Firefox、iPhone・iPad の Safari。パスキーに対応している必要があります |

## インストール（パッケージ）

[Releases](https://github.com/jyz002xyz/y2-remote/releases) から、Ubuntu 26.04 用の .deb パッケージと `SHA256SUMS` をダウンロードします。
次のコマンドでファイルを検証してから、インストールします。`<version>` は、ダウンロードしたバージョンの番号に置き換えてください。

```sh
# ファイルを最後までダウンロードできたことを確認する
sha256sum --check --ignore-missing SHA256SUMS
# このリポジトリのリリース用ワークフローでビルドされたファイルであることを検証する（すり替えられたファイルは、ここで検出される）
gh attestation verify y2-remote_<version>_amd64.deb --repo jyz002xyz/y2-remote \
  --signer-workflow jyz002xyz/y2-remote/.github/workflows/release.yml --source-ref refs/tags/v<version>
sudo apt install ./y2-remote_<version>_amd64.deb
```

`gh` は、GitHub のコマンドラインツールです。Ubuntu 26.04 に付属するバージョン（2.46）は古く、この検証に対応していません。
[GitHub のドキュメント](https://github.com/cli/cli/blob/trunk/docs/install_linux.md)に従って新しいバージョンをインストールし、先に `gh auth login` を実行してください。

次のものがインストールされます。

- `/usr/bin/y2-remote-gateway`（ゲートウェイ）と `/usr/libexec/y2-remote/`（helper-linux と y2-capture）
- ユーザーユニット `/usr/lib/systemd/user/y2-remote-{gateway,helper,shell}.service`。**自動では有効になりません**
- 設定ファイルのサンプル `/etc/y2-remote/gateway.conf` と `helper.conf`。すべての行がコメントアウトされています
- システムグループ `y2-remote-tls` と、証明書用のディレクトリ `/etc/y2-remote/tls/`（0750）
- 準備中の apt リポジトリの公開鍵 `/usr/share/keyrings/y2-remote.asc`（自分でリポジトリを追加するまで**使用しません**）
- システムの設定を変更するスクリプト `/usr/share/y2-remote/contrib/system/`。使用は任意で、**自動では実行されません**

新しいバージョンにアップデートする場合も、同じ手順で .deb パッケージをインストールします。その後、y2-remote を使用しているユーザーでサービスを再起動します。接続中のデバイスは切断されます。

```sh
systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service y2-remote-shell.service
```

ファイルの場所とアンインストールの手順は、[docs/CONFIGURATION.ja.md の 7 章](docs/CONFIGURATION.ja.md#7-ファイルの場所アップデートアンインストール)に記載しています。

## 最初の手順

**案内を使用する場合**：パッケージをインストールした後、「y2-remote の設定」を開いて「y2-remote を使い始める」を押すか、`y2-remote-settings --guide` を実行します。
不足しているものを調べ、作成するファイルの内容をすべて表示してから書き込み、最後にデバイス用の QR コードを表示します。root 権限が必要なコマンドは、画面に表示するだけで、案内が実行することはありません。
以下は、同じ設定を手動で行う手順です。

普段使用しているデスクトップを、スマートフォンや別のコンピューターから操作できるようにするための、最も短い手順です。

始める前に、次の準備をします。

- ホストとデバイスの両方に Tailscale をインストールし（[インストール方法](https://tailscale.com/download)）、ログインします
- tailnet で、[MagicDNS と HTTPS 証明書](https://tailscale.com/kb/1153/enabling-https)を有効にします
- ホストの名前を確認します。`tailscale status --peers=false --json | grep DNSName` を実行し、表示された名前から末尾のピリオドを除きます。
  以下の `host1.tailnet-example.ts.net` は、この名前に置き換えてください

**HTTPS 証明書を取得すると、ホストの名前と tailnet の名前が公開されます。** 発行された証明書は、誰でも閲覧できるログ（Certificate Transparency）に記録され、
後から削除できません。公開したくない情報が名前に含まれている場合は、始める前に Tailscale で名前を変更するか、[別の証明書](#証明書の選び方)を使用してください。

**ほかの人のアカウントもあるコンピューターでは、以下の構成をそのまま使用しないでください。** 自分で用意した証明書を使って、[直接 TLS 構成](docs/CONFIGURATION.ja.md#直接-tls-構成ゲートウェイが-tls-を終端する)にします。
手順 1 では、直接 TLS 構成の設定を使用します。手順 4 は実行しません。ブラウザで開く URL には、末尾に `:8443` が付きます。

コマンドは、root ではなく、y2-remote を使用するユーザーで実行します。

1. 設定ファイルを作成します。ほかのユーザーが書き込める設定ファイルがあると、ゲートウェイは起動しません。自分だけが読み書きできるように、アクセス権を設定します

   ```sh
   mkdir -p ~/.config/y2-remote && touch ~/.config/y2-remote/gateway.conf
   chmod 0700 ~/.config/y2-remote && chmod 0600 ~/.config/y2-remote/gateway.conf
   ```

   ファイルに、次の 3 行を記述します。

   ```ini
   ice-ip = tailscale
   rp-id = host1.tailnet-example.ts.net
   allow-host = host1.tailnet-example.ts.net
   ```

2. 共有する画面を選択します。この手順を省略すると、ヘルパーはヘッドレスセッションの中でしか動作せず、映像が表示されません
   - **普段使用しているデスクトップ**：操作の内容は、ホストの画面にも表示されます。次のコマンドを実行します

     ```sh
     mkdir -p ~/.config/systemd/user/y2-remote-helper.service.d
     printf '[Service]\nExecCondition=\n' > ~/.config/systemd/user/y2-remote-helper.service.d/seat0.conf
     systemctl --user daemon-reload
     ```

     **ホストの画面がロックされている間は使用できません。** GNOME が画面の共有を停止するため、映像は表示されず、デバイスからロックを解除することもできません。
     GNOME は、操作のない状態が数分続くと、自動的に画面をロックします（設定 → プライバシーとセキュリティ → 画面ロック）。
     接続中にロックされた場合は、ホストでロックを解除してから、デバイスの HUD の「状態」タブで「再接続」を押してください。ページを再読み込みしても、映像は表示されません

   - **ヘッドレスセッション**：操作の内容はホストの画面に表示されません。デバイスからロックを解除することもできます。ホストから離れた場所で使用する場合は、こちらを選択してください。
     上のコマンドは実行せず、[contrib/system/README.ja.md](contrib/system/README.ja.md) の手順に進みます
3. サービスを起動します

   ```sh
   systemctl --user enable --now y2-remote-gateway.service y2-remote-helper.service
   ```

4. Tailscale で HTTPS を有効にします。アクセスできるのは tailnet の中からだけです。`tailscale funnel` はインターネットに公開する機能なので、使用しないでください

   ```sh
   sudo tailscale serve --bg --https=443 http://127.0.0.1:8443
   ```

5. パスキーを登録します

   ```sh
   y2-remote-gateway enroll --admin --label phone
   ```

   表示された `https://…/enroll#token=…` の URL を、登録するデバイスのブラウザで開き、パスキーを作成します。この URL は 1 回だけ使用でき、10 分で無効になります。
   初めて開くときは、Tailscale が証明書を取得するため、ページが表示されるまでに 1 分ほどかかることがあります
6. 次回からは、`https://host1.tailnet-example.ts.net/` を開いてログインします。管理者のパスキーでログインすると、`/admin` で登録済みのパスキーの確認と削除ができます

正常に動作しない場合は、`journalctl --user -u y2-remote-gateway -u y2-remote-helper` でログを確認してください。
ログやコマンドの出力には、自分のネットワークの名前やアドレスが含まれています。ほかの人に見せる前に、別の値に置き換えてください。
ホストからログアウトしている間もゲートウェイを動作させるには、`loginctl enable-linger` を実行します。

## 証明書の選び方

ブラウザでは、パスキーとクリップボードを使用できるのは HTTPS のページだけです。そのため、デバイスが信頼する証明書が必要です。
Tailscale も通信を暗号化していますが、ブラウザはそのことを認識できないため、証明書の代わりにはなりません。
ただし、`localhost` は例外です。ホスト自身のブラウザからのみ使用する場合、証明書は必要ありません。

| 方法 | 適している人 | デバイスごとの設定 | 公開のログに記録される名前 |
|---|---|---|---|
| Tailscale の証明書（標準。上の手順で使用） | ほとんどの人 | 不要 | ホストの名前と tailnet の名前 |
| 自分のドメインと公的な認証局 | ドメインを所有している人 | 不要 | 証明書に記載した名前。ワイルドカード証明書（`*.rd.example.net`）の場合はドメインだけで、ホストの名前は記録されません。ただし、秘密鍵が漏えいすると、そのドメインのすべてのホストになりすまされる可能性があります |
| 自分で運用する認証局 | 名前を公開したくなく、自分で管理できる人 | **すべてのデバイスで、認証局を信頼する設定が必要** | なし |

- 公開のログに記録された名前は削除できません。ホストには、本名、会社名、用途が分かる名前を付けないでください
- 証明書を変更しても、ゲートウェイにアクセスできる範囲は変わりません。アクセスできる範囲は、待ち受けるアドレスによって決まります（[デバイスからホストへの接続方法](#デバイスからホストへの接続方法)）
- 表の下の 2 つの方法で必要な名前、ファイル、アクセス権と、証明書を更新したときの動作は、[直接 TLS 構成](docs/CONFIGURATION.ja.md#直接-tls-構成ゲートウェイが-tls-を終端する)に記載しています

### 自前の認証局を使うとき

Linux の Chrome 159 で、登録、ログイン、映像、クリップボードの共有が動作することを確認しました。**iPhone と iPad、ほかのブラウザでは確認していません。**
認証局を信頼していない場合、Chrome の警告画面で先に進んでも、パスキーは使用できません。警告を無視して y2-remote を使用することはできません。

- **認証局の秘密鍵を入手した人は、その認証局を信頼するデバイスに対して、ほかのあらゆるサイトになりすますことができます。** 秘密鍵はホストに置かず、使用しないときはオフラインで保管してください。
  使用するツールが対応している場合は、認証局が証明書を発行できる名前も制限してください（name constraints）
- 同じ理由で、自己署名証明書をデバイスに信頼させないでください。自己署名証明書の秘密鍵は、ホストに置く必要があります。また、一般的な方法（`openssl req -x509` など）で作成すると、
  その証明書自体が認証局になります
- 証明書の名前は、ブラウザで開く URL の名前と一致している必要があります。RP ID（パスキーが関連付けられる名前）には、その名前か、その親ドメインを指定します。
  RP ID を後から変更すると、パスキーを登録し直す必要があります
- 有効期限は自分で管理する必要があります。証明書の有効期限が切れていると、ゲートウェイは起動しません
- 証明書の作成方法は、使用するツールのドキュメントを参照してください（[OpenSSL](https://docs.openssl.org/)、[step-ca](https://smallstep.com/docs/step-ca/)、[mkcert](https://github.com/FiloSottile/mkcert) など）

## そのほかの構成と設定

Tailscale を使わずにホスト自身のブラウザから使用する構成や、すべての設定項目は、[docs/CONFIGURATION.ja.md](docs/CONFIGURATION.ja.md) に記載しています。

## ソースコードからのビルド

Go 1.26 以降が必要です。カーソルをデバイス側で描画する y2-capture をビルドするには、C の開発用パッケージも必要です。開発用パッケージがなくても、この機能以外は動作します。

```sh
# Ubuntu 26.04
sudo apt install golang-go gcc make pkg-config libpipewire-0.3-dev libspa-0.2-dev \
  libgstreamer1.0-dev libgstreamer-plugins-base1.0-dev \
  gstreamer1.0-tools gstreamer1.0-plugins-base gstreamer1.0-plugins-bad gstreamer1.0-pipewire gstreamer1.0-plugins-ugly ibus
make                    # bin/ にビルドする
./scripts/run-dev.sh    # 模擬ヘルパーで試す（http://localhost:8443/）
./scripts/install-user-units.sh   # ユーザーユニットとして常駐させる
./scripts/check-deployed.sh       # ソースコードの更新後、bin/ の再ビルドが必要かを確認する（読み取りのみ）
```

常駐するゲートウェイは、`web/` のファイルをそのまま配信します。ただし、配信するのは、ゲートウェイに登録されているファイルだけです。
ソースコードを更新したら `check-deployed.sh` を実行し、再ビルドが必要と表示された場合は `install-user-units.sh` で再ビルドしてください。
ゲートウェイが Web ページより古い場合は、ホストの画面の代わりに、そのことを知らせる通知が表示されます。

テスト：

```sh
make test               # Go（-race）、web（node）、capture（サニタイザー、ファジング）、スクリプト
make selftest           # ヘッドレスの Chrome と模擬ヘルパーによるエンドツーエンドテスト（Chrome または Chromium と、ffmpeg が必要）
./scripts/selftest-helper-linux.sh   # 実際の GNOME セッションで helper-linux をテストする（入力は送信しない）
```

パッケージは、`make deb VERSION=0.1.0` で作成できます（[nfpm](https://nfpm.goreleaser.com/) が必要です）。リリースの .deb パッケージは、GitHub Actions が
Ubuntu のコンテナーの中でビルドします（[release.yml](https://github.com/jyz002xyz/y2-remote/blob/main/.github/workflows/release.yml)）。

## ドキュメント

ユーザー向け：

- [docs/CONFIGURATION.ja.md](docs/CONFIGURATION.ja.md)：設定と使用方法
- [docs/SETTINGS.ja.md](docs/SETTINGS.ja.md)：動作中に設定を変更する方法（コマンドの `y2-remotectl` と、設定アプリの `y2-remote-settings`）
- [docs/TERMINAL.ja.md](docs/TERMINAL.ja.md)：ホストのターミナルの使用方法（試験的な機能。既定ではオフ）
- [docs/CLIPBOARD.ja.md](docs/CLIPBOARD.ja.md)：クリップボードの共有（Linux と macOS。Windows は文字と画像のみ）
- [docs/SECURE-INPUT.ja.md](docs/SECURE-INPUT.ja.md)：ロック画面やパスワード入力欄に、安全に入力する仕組み
- [docs/WINDOWS.ja.md](docs/WINDOWS.ja.md)：Windows のホスト（試用版）。インストーラーの検証、設定、アップデート、アンインストール
- [contrib/system/README.ja.md](contrib/system/README.ja.md)：ヘッドレスセッションなど、システムの設定を変更する手順（任意）
- [SECURITY.ja.md](SECURITY.ja.md)：想定している脅威、使用時のリスク、脆弱性の報告方法
- [CHANGELOG.ja.md](CHANGELOG.ja.md)：バージョンごとの変更点と、既知の制限事項

開発者向け：

- [docs/ARCHITECTURE.ja.md](docs/ARCHITECTURE.ja.md)：設計
- [docs/IPC.ja.md](docs/IPC.ja.md)：ゲートウェイとヘルパーの間の通信（IPC）の仕様
- macOS（開発中。パッケージはまだ提供していません）と Windows：[docs/PLATFORMS.ja.md](docs/PLATFORMS.ja.md)（決定事項と OS ごとの違い）、
  [docs/HELPER-MACOS.ja.md](docs/HELPER-MACOS.ja.md)、[docs/HELPER-WINDOWS.ja.md](docs/HELPER-WINDOWS.ja.md)

## ライセンス

Apache License 2.0（[LICENSE](LICENSE)）です。使用しているソフトウェアのライセンスは、[NOTICE](NOTICE) と [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) に記載しています。
