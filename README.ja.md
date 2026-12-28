# y2-remote

[English](README.md)

y2-remote は、Linux の GNOME（Wayland）デスクトップを、別の端末のブラウザから操作するためのリモートデスクトップです。

この文書では、操作される側のパソコンを「ホスト」、操作する側のスマートフォンやパソコンを「端末」と呼びます。

- 端末に専用のアプリは要りません。Chrome、Firefox、iPhone・iPad の Safari で使えます
- ログインはパスキーだけです。パスワードはありません
- 日本語は、端末の IME やソフトウェアキーボードで変換してから、確定した文字をホストの IBus に渡します
- 映像は WebRTC（H.264）、操作は WebRTC の DataChannel で送ります。VA-API が使えるホストでは、ハードウェアでエンコードします
- ホストのカーソルは端末の側で描くので、遅れを感じにくくなっています。タッチ操作、拡大、操作用のパネル（HUD）もあります
- 画面を取り込み、入力を送る権限を持つのは「ヘルパー」だけです。ネットワークにつながる「ゲートウェイ」は、その権限を持ちません
- GDM のヘッドレスセッション（画面のないセッション）でも動きます。操作の様子は、ホストの前の画面には映りません（任意）
- 操作のない接続は、自動で切れます（既定は 30 分）

ホストの持ち主 1 人が、閉じたネットワークの中で使うことを前提にしています。

## 端末からホストへのつながり方

y2-remote が受け持つのはリモートデスクトップだけです。端末をホストまでつなぐことは、Tailscale のような専用のソフトウェアや、自分のネットワークに任せています。
何も設定しなければ、ゲートウェイが待ち受けるのは、ホスト自身（ループバック）か、ホストの Tailscale のアドレスだけです。

使い方は 2 つあります。**迷ったら Tailscale を選んでください。**

| | Tailscale を通す（標準） | 自分のネットワークで使う |
|---|---|---|
| 向いている人 | ほとんどの人。外出先からも使える | Tailscale を使いたくない人。家の LAN の中で使うか、自分で動かす WireGuard の VPN で外から使う |
| 証明書 | Tailscale が用意してくれる | [自分で用意する](#証明書の選び方) |
| ログインの画面まで届く端末 | 自分の tailnet の端末 | **そのネットワークのすべての端末** |
| 設定のしかた | このあとの手順 | [自分の VPN で使う](docs/CONFIGURATION.ja.md#自分の-vpn-で使うwireguard)、[自分の LAN で使う](docs/CONFIGURATION.ja.md#自分の-lan-で使うwi-fi有線)（Linux だけ） |

## 表示の言語

ブラウザの画面、設定のアプリ、`y2-remotectl` は、ブラウザやシステムの言語が日本語なら日本語で、それ以外なら英語で表示します。
ブラウザの画面の言語は、HUD の「設定」タブで変えられます（[docs/SETTINGS.ja.md](docs/SETTINGS.ja.md)）。ログと監査ログは、いつも英語です。

## セキュリティ上の注意

- **公開のインターネットに出さないでください。** Tailscale の tailnet（自分の端末だけのネットワーク）のような、閉じたネットワークの中で使います
- 外からの接続を防いでいるのは、パスキー（WebAuthn）と TLS です。パスワードでのログインはなく、ループバック以外で待ち受けるときは TLS が必須です
- **ホストで自分と同じユーザーとして動くプログラムは、画面を見ることも、入力を送ることもできます。** ヘルパーのソケットを使えるのはそのユーザーだけですが、
  同じユーザーのプログラムどうしは区別しません。信頼できないプログラムを、そのユーザーで動かさないでください
- 端末をなくす、ホストの名前が公開される、tailnet に入られるなど、起こりうることと備え方：[使うときのリスクと、できること](SECURITY.ja.md#使うときのリスクとできること)
- 想定している攻撃と、弱点を見つけたときの知らせ方：[SECURITY.ja.md](SECURITY.ja.md)

## 対応する環境

| | 状態 |
|---|---|
| Ubuntu 26.04 LTS（GNOME 50、GDM 50、PipeWire 1.6、GStreamer 1.28） | **対応**。開発と確認に使っている環境です。.deb を配布しています |
| Debian 13（GNOME 48、GDM 48、PipeWire 1.4、GStreamer 1.26） | 同じ .deb が入り、動きます（1 台の仮想マシンで、x264 の映像、入力、文字を確認）。GDM 48 にはヘッドレスセッションがないので、共有できるのは普段のデスクトップだけです。Chromium では、日本語などの確定した文字列がときどき届きませんでした。クリップボードで貼り付ける方式なら届きます（「入力」タブで切り替え） |
| Fedora の現行版（GNOME） | **未確認**。パッケージは配布していません。`make rpm` で .rpm を作れますが、動作は誰も確かめていません。Fedora の公式リポジトリには H.264 のエンコーダがないので、RPM Fusion の `gstreamer1-plugin-x264` か、H.264 のエンコードに対応した VA-API のドライバが要ります |
| GNOME（Wayland）を使うほかのディストリビューション | 未確認。ソースから作れば動く見込みです。Mutter の ScreenCast / RemoteDesktop の API、PipeWire、GStreamer を使います |
| ヘッドレスセッション | GDM の `gnome-headless-session@.service` が要ります（GDM 50 で確認）。このユニットがない GDM では使えませんが、普段のデスクトップは共有できます |
| GNOME 以外（KDE Plasma、wlroots 系など）、X11 のセッション | **対応しません**。Mutter の API を直接使っているためです |
| macOS のホスト | 1 台の Mac（macOS 27.3）で動作を確認しました。署名したパッケージはまだありません |
| Windows のホスト | Windows 11（x64）の試用版。Tailscale だけで使えます。インストーラーに署名はありません。先に [docs/WINDOWS.ja.md](docs/WINDOWS.ja.md) を読んでください |
| 端末 | パソコンの Chrome・Edge・Firefox と、iPhone・iPad の Safari。パスキーを使えることが条件です |

## 導入（パッケージ）

[Releases](https://github.com/jyz002xyz/y2-remote/releases) から、Ubuntu 26.04 用の .deb と `SHA256SUMS` をダウンロードします。
次のコマンドで確かめてから、インストールします。`<版>` は、ダウンロードした版の番号に置き換えてください。

```sh
# ファイルが最後までダウンロードできているか
sha256sum --check --ignore-missing SHA256SUMS
# このリポジトリのリリース用の workflow が作ったファイルか（偽物にすり替えられていれば、ここで分かる）
gh attestation verify y2-remote_<版>_amd64.deb --repo jyz002xyz/y2-remote \
  --signer-workflow jyz002xyz/y2-remote/.github/workflows/release.yml --source-ref refs/tags/v<版>
sudo apt install ./y2-remote_<版>_amd64.deb
```

`gh` は GitHub のコマンドです。Ubuntu 26.04 に付属の版（2.46）は古く、この確認ができません。
[GitHub の案内](https://github.com/cli/cli/blob/trunk/docs/install_linux.md)に沿って新しい版を入れ、先に `gh auth login` を実行してください。

インストールされるもの：

- `/usr/bin/y2-remote-gateway`（ゲートウェイ）と `/usr/libexec/y2-remote/`（helper-linux と y2-capture）
- ユーザーユニット `/usr/lib/systemd/user/y2-remote-{gateway,helper}.service`。**自動では有効になりません**
- 設定の見本 `/etc/y2-remote/gateway.conf` と `helper.conf`。すべての行がコメントです
- システムグループ `y2-remote-tls` と、証明書の置き場所 `/etc/y2-remote/tls/`（0750）
- システムの設定を変えるスクリプト `/usr/share/y2-remote/contrib/system/`。使うかどうかは任意で、**自動では実行されません**

新しい版に更新するときも、同じ手順で .deb を入れます。その後、自分のユーザーでサービスを再起動します。接続中の端末は切れます。

```sh
systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service
```

ファイルの置き場所と、削除の手順は、[docs/CONFIGURATION.ja.md の 7 章](docs/CONFIGURATION.ja.md#7-ファイルの場所更新削除)にあります。

## 最初の手順

**案内を使う場合**：パッケージを入れたあと、「y2-remote の設定」を開いて「y2-remote を使い始める」を押すか、`y2-remote-settings --guide` を実行します。
足りないものを調べ、書くファイルの中身をすべて見せてから書き、最後に端末用の QR コードを出します。管理者のコマンドは、案内が実行することはなく、画面に見せるだけです。
以下は、同じことを手で行う手順です。

普段使っているデスクトップを、スマートフォンや別のパソコンから操作できるようにする、いちばん短い手順です。

始める前に、次の用意をします。

- ホストと端末の両方に Tailscale を入れ（[入れ方](https://tailscale.com/download)）、ログインしておきます
- tailnet で、[MagicDNS と HTTPS の証明書](https://tailscale.com/kb/1153/enabling-https)を有効にします
- ホストの名前を調べます。`tailscale status --peers=false --json | grep DNSName` で出る名前から、最後の点を除いたものです。
  以下の `host1.tailnet-example.ts.net` は、この名前に置き換えてください

**HTTPS の証明書を取ると、ホストの名前と tailnet の名前が公開されます。** 発行された証明書は、誰でも見られる記録（Certificate Transparency）に載り、
後から消せません。人に見られて困る名前なら、始める前に Tailscale で変えるか、[別の証明書](#証明書の選び方)を使ってください。

コマンドは、root ではなく自分のユーザーで実行します。

1. 設定ファイルを作ります。ほかの人が書き込めるファイルだとゲートウェイが起動しないので、自分だけが読み書きできるようにします

   ```sh
   mkdir -p ~/.config/y2-remote && touch ~/.config/y2-remote/gateway.conf
   chmod 0700 ~/.config/y2-remote && chmod 0600 ~/.config/y2-remote/gateway.conf
   ```

   ファイルに、次の 3 行を書きます。

   ```ini
   ice-ip = tailscale
   rp-id = host1.tailnet-example.ts.net
   allow-host = host1.tailnet-example.ts.net
   ```

2. どちらの画面を使うかを選びます。何もしないと、ヘルパーはヘッドレスセッションの中でしか動かず、映像が出ません
   - **普段のデスクトップ**：操作の様子は、ホストの前の画面にも映ります。次のコマンドを実行します

     ```sh
     mkdir -p ~/.config/systemd/user/y2-remote-helper.service.d
     printf '[Service]\nExecCondition=\n' > ~/.config/systemd/user/y2-remote-helper.service.d/seat0.conf
     systemctl --user daemon-reload
     ```

     **ホストの画面がロックされている間は使えません。** GNOME が画面の共有を止めるので、映像は出ず、端末からロックを解除することもできません。
     GNOME は、しばらく操作がないと自動でロックします（設定 → プライバシーとセキュリティ → 画面ロック）。
     接続中にロックされたら、ホストの前でロックを解除してから、端末の HUD の「状態」で「再接続」を押してください。ページを読み込み直しても戻りません

   - **ヘッドレスセッション**：操作の様子はホストの前の画面に映らず、ロックも端末から解除できます。ホストから離れて使うなら、こちらを選びます。
     上のコマンドは実行せず、[contrib/system/README.ja.md](contrib/system/README.ja.md) の手順に進んでください
3. サービスを起動します

   ```sh
   systemctl --user enable --now y2-remote-gateway.service y2-remote-helper.service
   ```

4. Tailscale で HTTPS を使えるようにします。届くのは tailnet の中だけです。`tailscale funnel` はインターネットに公開するので、使わないでください

   ```sh
   sudo tailscale serve --bg --https=443 http://127.0.0.1:8443
   ```

5. パスキーを登録します

   ```sh
   y2-remote-gateway enroll --admin --label phone
   ```

   表示された `https://…/enroll#token=…` を、登録したい端末のブラウザで開き、パスキーを作ります。この URL が使えるのは 1 回だけで、10 分で無効になります。
   初めて開くときは、Tailscale が証明書を取るので、1 分ほどかかることがあります
6. 次からは `https://host1.tailnet-example.ts.net/` を開いてログインします。管理者のパスキーなら、`/admin` で登録済みのパスキーを確かめたり、消したりできます

うまく動かないときは、`journalctl --user -u y2-remote-gateway -u y2-remote-helper` でログを見てください。
ログやコマンドの出力には、自分のネットワークの名前やアドレスが入っています。人に見せるときは、書き換えてください。
ホストからログアウトしている間もゲートウェイを動かしたいときは、`loginctl enable-linger` を実行します。

## 証明書の選び方

ブラウザは、パスキーとクリップボードを HTTPS のページでしか使わせません。そのため、端末が信頼する証明書が要ります。
Tailscale も通信を暗号化していますが、ブラウザからはそれが分からないので、代わりにはなりません。
ただし `localhost` は例外で、ホスト自身のブラウザから使うだけなら証明書は要りません。

| 方法 | 向いている人 | 端末ごとの設定 | 公開の記録に載る名前 |
|---|---|---|---|
| Tailscale の証明書（標準。上の手順で使うもの） | ほとんどの人 | 要らない | ホストの名前と tailnet の名前 |
| 自分のドメインと、公開の認証局 | ドメインを持っている人 | 要らない | 証明書に書いた名前。ワイルドカード証明書（`*.rd.example.net`）ならドメインだけで、ホストの名前は載らない。ただし鍵が漏れると、そのドメインの下のどのホストにもなりすまされる |
| 自前の認証局 | 名前を公開したくなく、自分で管理できる人 | **すべての端末で、信頼する設定が要る** | 載らない |

- 公開の記録に載った名前は消せません。ホストには、本名、会社名、用途が分かる名前を付けないでください
- 証明書を変えても、つながる範囲は変わりません。つながる範囲は、どこで待ち受けるかで決まります（[端末からホストへのつながり方](#端末からホストへのつながり方)）
- 下の 2 つを使うときに要る名前、ファイル、権限と、更新の反映のしかたは、[直接 TLS 構成](docs/CONFIGURATION.ja.md#直接-tls-構成ゲートウェイが-tls-を終端する)にあります

### 自前の認証局を使うとき

Linux の Chrome 159 で、登録、ログイン、映像、クリップボードの共有ができることを確かめました。**iPhone と iPad、ほかのブラウザでは未確認です。**
認証局を信頼していない Chrome では、警告を押して先に進んでもパスキーを使えません。警告を無視して使うことはできない、と考えてください。

- **認証局の鍵を持つ人は、その認証局を信頼する端末に対して、ほかのどのサイトにもなりすませます。** 鍵はホストに置かず、使わないときはネットワークから切り離して保管してください。
  道具が対応していれば、認証局が発行できる名前も制限します（name constraints）
- 同じ理由で、自己署名の証明書を端末に信頼させないでください。鍵をホストに置くしかなく、よくある作り方（`openssl req -x509` など）では、
  その証明書自体が認証局になります
- 証明書の名前は、開く URL の名前と同じにします。RP ID（パスキーが結び付く名前）には、その名前か、その親のドメインを指定します。
  RP ID を後で変えると、パスキーは登録し直しになります
- 期限は自分で管理します。期限の切れた証明書では、ゲートウェイは起動しません
- 証明書の作り方は、使う道具の文書を見てください（[OpenSSL](https://docs.openssl.org/)、[step-ca](https://smallstep.com/docs/step-ca/)、[mkcert](https://github.com/FiloSottile/mkcert) など）

## ほかの構成と設定

ホスト自身のブラウザから Tailscale なしで使う構成や、すべての設定項目は、[docs/CONFIGURATION.ja.md](docs/CONFIGURATION.ja.md) にあります。

## ソースから作る

Go 1.26 以降が要ります。カーソルを端末の側で描く y2-capture を作るには、C の開発用パッケージも要ります。なくても、この機能以外は動きます。

```sh
# Ubuntu 26.04
sudo apt install golang-go gcc make pkg-config libpipewire-0.3-dev libspa-0.2-dev \
  libgstreamer1.0-dev libgstreamer-plugins-base1.0-dev \
  gstreamer1.0-tools gstreamer1.0-plugins-base gstreamer1.0-plugins-bad gstreamer1.0-pipewire gstreamer1.0-plugins-ugly ibus
make                    # bin/ に作る
./scripts/run-dev.sh    # 模擬のヘルパーで試す（http://localhost:8443/）
./scripts/install-user-units.sh   # ユーザーユニットとして常駐させる
./scripts/check-deployed.sh       # ソースを更新した後、bin/ の作り直しが要るかを調べる（何も変えない）
```

常駐のゲートウェイは、`web/` のファイルをそのまま配ります。ただし、配るのは自分が知っているファイルだけです。
ソースを更新したら `check-deployed.sh` を実行し、作り直しが要ると出たら `install-user-units.sh` で作り直してください。
ゲートウェイがページより古いと、ホストの画面の代わりに、そのことを伝える知らせが出ます。

試験：

```sh
make test               # Go（-race）、web（node）、capture（サニタイザ、fuzz）、スクリプト
make selftest           # ヘッドレス Chrome と模擬のヘルパーで通して試す（Chrome か Chromium と、ffmpeg が要る）
./scripts/selftest-helper-linux.sh   # 本物の GNOME のセッションで helper-linux を試す（入力は送らない）
```

パッケージは `make deb VERSION=0.1.0` で作れます（[nfpm](https://nfpm.goreleaser.com/) が要ります）。リリースの .deb は、GitHub Actions が
Ubuntu のコンテナの中で作ります（[release.yml](https://github.com/jyz002xyz/y2-remote/blob/main/.github/workflows/release.yml)）。

## 文書

使う人向け：

- [docs/CONFIGURATION.ja.md](docs/CONFIGURATION.ja.md)：設定と使い方
- [docs/SETTINGS.ja.md](docs/SETTINGS.ja.md)：動かしたまま設定を変える方法（コマンドの `y2-remotectl` と、設定のアプリ `y2-remote-settings`）
- [docs/TERMINAL.ja.md](docs/TERMINAL.ja.md)：ホストの端末（ターミナル）を使う方法（試作。既定は切）
- [docs/CLIPBOARD.ja.md](docs/CLIPBOARD.ja.md)：クリップボードの共有（Linux と macOS。Windows は文字と画像）
- [docs/SECURE-INPUT.ja.md](docs/SECURE-INPUT.ja.md)：ロック画面やパスワード欄に、安全に入力する仕組み
- [docs/WINDOWS.ja.md](docs/WINDOWS.ja.md)：Windows のホスト（試用版）。インストーラーの確かめ方、設定、更新、削除
- [contrib/system/README.ja.md](contrib/system/README.ja.md)：ヘッドレスセッションなど、システムの設定を変える手順（任意）
- [SECURITY.ja.md](SECURITY.ja.md)：想定している攻撃、使うときのリスク、弱点の知らせ方
- [CHANGELOG.ja.md](CHANGELOG.ja.md)：版ごとの変更と、分かっている制限

開発する人向け：

- [docs/ARCHITECTURE.ja.md](docs/ARCHITECTURE.ja.md)：設計
- [docs/IPC.ja.md](docs/IPC.ja.md)：ゲートウェイとヘルパーの間の通信（IPC）の仕様
- macOS（作業中で、まだ使えません）と Windows：[docs/PLATFORMS.ja.md](docs/PLATFORMS.ja.md)（決めたことと OS ごとの違い）、
  [docs/HELPER-MACOS.ja.md](docs/HELPER-MACOS.ja.md)、[docs/HELPER-WINDOWS.ja.md](docs/HELPER-WINDOWS.ja.md)

## ライセンス

Apache License 2.0 です（[LICENSE](LICENSE)）。使っているソフトウェアのライセンスは、[NOTICE](NOTICE) と [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) にあります。
