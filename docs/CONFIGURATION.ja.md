# 設定と使い方

[English](CONFIGURATION.md)

初めて使うときは、[README の「最初の手順」](../README.ja.md#最初の手順)から始めてください。この文書では、設定の項目、ほかの構成、更新と削除の手順を説明します。

- `host1.rd.example.net` や `host1.tailnet-example.ts.net` は例です。自分の環境の名前に置き換えてください
- コマンドは、パッケージで入れたときの名前で書いています。ゲートウェイは `y2-remote-gateway`、ヘルパーは `/usr/libexec/y2-remote/helper-linux` です。
  ソースから使うときは、`./bin/gateway` と `./bin/helper-linux` に読み替えてください

## 1. 設定ファイル

**ゲートウェイを動かしたまま設定を変えるときは、ファイルを直接書き換えず、`y2-remotectl`（コマンド）か `y2-remote-settings`（設定のアプリ）を使ってください。**
値が正しいかを確かめ、変更を監査ログに残します。再起動が要る変更は、確定しなければ元に戻ります（[SETTINGS.ja.md](SETTINGS.ja.md)）。

ゲートウェイとヘルパーは、設定を次の順に読みます。同じ項目があれば、後に読んだものを使います。

1. システムの設定：`/etc/y2-remote/gateway.conf` と `/etc/y2-remote/helper.conf`。パッケージは、すべての行をコメントにした見本を置きます
2. ユーザーごとの設定：`~/.config/y2-remote/gateway.conf` と `~/.config/y2-remote/helper.conf`。`$XDG_CONFIG_HOME` を設定していれば、その下です
3. コマンドラインのフラグ

これは Linux の置き場所です。macOS と Windows では、設定、パスキーの情報、監査ログ、ソケットの既定の置き場所が違います（[PLATFORMS.ja.md](PLATFORMS.ja.md) の 3 節）。
どの OS でも、`$XDG_*` を設定すればそちらを使います。

### 書き方

- 1 行に 1 つ、`キー = 値` の形で書きます。キーは、フラグの名前から先頭の `-` を取ったものです
- `#` で始まる行と空行は読み飛ばします。値の全体を `"…"` で囲んでもかまいません
- 何度も指定できるキー（`allow-host`）は、行を分けて書きます。このキーだけは、後のファイルが前のファイルを上書きせず、すべての名前を受け付けます
- `-config <パス>` を付けると、1 と 2 を読まずに、そのファイルだけを読みます。`-config none` なら、どの設定ファイルも読みません（試験用）

### 起動しないとき、警告が出るとき

次のときは、起動を拒否します（終了コード 2。ユーザーユニットは起動をやり直しません）。

- 知らないキーがある、値が正しくない、`キー = 値` の形でない行がある
- 設定ファイルに、持ち主以外の人も書き込める（`chmod go-w` で直します）
- 設定ファイルの持ち主が、root でも自分でもない

設定ファイルのあるディレクトリに持ち主以外の人も書き込めるときは、起動はしますが、ログに「configuration file directory is not private」の警告が出ます。
umask 002 の環境で `~/.config/y2-remote` を手で作ったときなどに起こります。`chmod go-w` で直してください。

ゲートウェイが設定を変える機能でファイルを書くときは、ディレクトリの権限を 0700 にします（グループとほかの人の権限を外します）。シンボリックリンクの先には書きません。

どのファイルを読んだかは、起動したときのログの「configuration files」の行で分かります。

### 起動する前に設定を確かめる

`y2-remote-gateway check-config [フラグ]` は、ゲートウェイと同じ順に設定を読み、実際に使われる値を JSON で表示します。

- `tailscale` と書いた所は、実際のアドレスに直して表示します。使う TLS のファイル、ICE のアドレス、許可する Origin、無操作で切るまでの時間も分かります
- `effective.client` は、ログインした端末に渡す値です（キー配列と、端末の設定の既定値）
- TLS の証明書も読んで確かめます
- 待ち受けは始めず、動いているゲートウェイにも影響しません。終了コードが 0 なら、その設定で起動できます

### ゲートウェイのキー

| キー | 既定 | 内容 |
|---|---|---|
| `listen` | `127.0.0.1:8443` | 待ち受けるアドレスとポート。書けるのは、ループバックか Tailscale のアドレス範囲の `IP:ポート` だけ。`tailscale:8443` と書くと、起動するときに `tailscale ip -4` で調べたアドレスを使う。ループバック以外では TLS が必須。`network:8443` と書くと、`allow-network` で指定した VPN か LAN で待ち受ける |
| `ice-ip` | `listen` の IP | WebRTC（ICE）で使う IP アドレス。`tailscale` とも書ける。`listen = network:…` のときは、書かないか `network` と書く |
| `also-listen` | なし | `network` と書くと、`listen` の Tailscale に加えて、`allow-network` のネットワークでも待ち受ける（[家では LAN、外では Tailscale で使う](#家では-lan外では-tailscale-で使う)）。Linux だけ。変えられるのは、設定ファイルかフラグだけ |
| `allow-network` | なし | `listen = network:…` か `also-listen = network` で待ち受けるネットワーク。VPN なら、アドレスの範囲とインターフェースを `10.8.0.0/24 if:wg0` のように書く（[自分の VPN で使う](#自分の-vpn-で使うwireguard)）。LAN なら、`y2-remote-gateway networks` が表示する行を書く（[自分の LAN で使う](#自分の-lan-で使うwi-fi有線)）。1 つだけ。Linux だけ。書かなければ、待ち受けるのはループバックか Tailscale だけ。変えられるのは、設定ファイルかフラグだけ |
| `ice-port` | `8444` | ICE で使うポート（UDP と TCP） |
| `rp-id` | `localhost` | WebAuthn の RP ID。パスキーは、この名前に結び付く |
| `rp-name` | `y2-remote` | パスキーを作るときに表示される、このサービスの名前（WebAuthn の RP の表示名） |
| `allow-host` | なし | 受け付ける Host 名。待ち受けるアドレスと `localhost` は、書かなくても受け付ける。何度でも指定できる。許可する Origin もこの名前で決まり、serve 構成では `https://<名前>`、直接 TLS 構成では `https://<名前>:<ポート>` になる |
| `tls-cert`・`tls-key` | `/etc/y2-remote/tls/fullchain.pem`・`privkey.pem` | TLS の証明書と秘密鍵。ループバック以外で待ち受けるときは、必ず使う。ループバックでは、指定したときだけ使う。ファイルを更新すると自動で読み直す |
| `host-layout` | 未設定（`us`） | ホストのキー配列（`us`・`jp`）。「鍵入力」の欄の文字をキーに直すときと、どのキーを文字として送るかを決めるときに使う。設定しなければ、helper-linux がホストで調べた配列を使い、分からなければ `us` にする。設定した値がホストと違うと、ログに警告を出し、端末にも表示する（[ARCHITECTURE.ja.md](ARCHITECTURE.ja.md)「ホストのキー配列」） |
| `helper-trust` | `normal` | `low` は、ヘルパーを別のマシンで動かし、そこで動くものに乗っ取られるおそれがあるときに使う（信頼できないファイルを開くための仮想マシンなど）。ゲートウェイがヘルパーから受け取るものを減らす。ホストでコピーした文字や画像は、Chrome でも、タップするまで端末のクリップボードに入らない。タップの後すぐ（10 秒、大きい画像はもう少し長く）に届かなければ、中止する。ファイル名など、ヘルパーが表示させようとする文字列は、通知に表示しない。ヘルパーが知らせるキー配列は使わないので、`host-layout` の設定が必要になる。画面の内容と打った文字は、この設定でもそのマシンを通る。知られて困るパスワードは、そこで打たない。監査ログのキーと文字列の件数は、この設定でもヘルパーが知らせた数になる |
| `idle-timeout`・`idle-warn` | `30m`・`1m` | 操作のない接続を切るまでの時間と、切る何分前に予告するか。`idle-timeout` は `0` なら切らず、最小は `4s`。`idle-warn` は `idle-timeout` の半分まで |
| `client-low-latency`・`client-cursor-local`・`client-hud-details`・`client-text-method`・`client-language` | `true`・`true`・`false`・`ibus`・`auto` | 端末ごとの設定の既定値。順に、低遅延の再生、ホストのカーソルを端末の側で描く、HUD の詳細を開いておく、確定した文字列の入れ方、表示の言語（`auto`・`en`・`ja`）。端末で変えた項目は、その端末では変えた値を使う（[SETTINGS.ja.md](SETTINGS.ja.md)） |
| `sound` | `true` | ホストで鳴っている音を、端末で聞けるようにするか（Linux）。端末で音を入れるまで、何も取り込まない（[音](ARCHITECTURE.ja.md#音)）。`helper-trust = low` のときは、いつも使えない |
| `shell`・`shell-when-locked` | `false`・`false` | 試作（Linux）：許可したパスキーで、ホストの端末を開けるようにするか。画面のロック中や、誰もログインしていないときも開けるようにするか。サービス `y2-remote-shell.service` も要る（[TERMINAL.ja.md](TERMINAL.ja.md)）。ソケットは `admin.sock` と同じ所の `shell.sock`（`shell-socket`） |
| `clipboard-to-host`・`clipboard-to-client` | `text,image,file` | クリップボードで共有する種類。前者は端末からホストへ、後者はホストから端末へ。`text`・`image`・`file` をコンマで区切って書く。その向きを使わないときは `none` と書く（空の値は受け付けない）。端末の側では、ここで許した範囲をさらに絞ることだけができる（[CLIPBOARD.ja.md](CLIPBOARD.ja.md)） |
| `clipboard-max-text`・`clipboard-max-image`・`clipboard-max-file` | `1MiB`・`32MiB`・`256MiB` | 文字（`1KiB`〜`16MiB`）、画像（`64KiB`〜`256MiB`）、ファイル 1 つ（`1MiB`〜`4GiB`）の大きさの上限。整数に `B`・`KiB`・`MiB`・`GiB` を付けて書く。単位がなければバイト |
| `clipboard-max-files`・`clipboard-max-total` | `20`・`1GiB` | 1 回で送れるファイルの数（1〜100）と、その合計の大きさ（`1MiB`〜`16GiB`） |
| `clipboard-rate` | `8MiB/s` | クリップボードの内容を送る速さ（`256KiB/s`〜`100MiB/s`。`/s` は省ける） |
| `settings-trial` | `2m` | 動かしたまま、再起動が要る設定を変えたとき、確定されるのを待つ時間（3 秒〜30 分）。過ぎると元の設定に戻す |
| `cred-dir` | `~/.config/y2-remote/credentials` | 登録したパスキーの情報の置き場所 |
| `audit-log` | `~/.local/state/y2-remote/audit.log` | 監査ログ。16 MiB になると `audit.log.1` に名前を変え（前の `audit.log.1` は上書き）、新しいファイルを始める |
| `web` | `/usr/share/y2-remote/web`（ソースでは `web`） | ブラウザに渡すファイルの置き場所 |
| `socket`・`admin-socket` | `$XDG_RUNTIME_DIR/y2-remote/helper.sock`・`admin.sock` | ヘルパーとの通信に使うソケットと、管理用のソケット |
| `debug` | `false` | デバッグ用のログを出す（入力の内容は書かない） |

開発用に、`-dev-selftest` というフラグもあります。ブラウザの画面に組み込んだ自己試験（URL の `#selftest`）を動かせるようにするもので、普段使うゲートウェイには付けないでください。
コマンドラインでだけ指定でき、設定ファイルに書くと起動しません。

### ヘルパーのキー

| キー | 既定 | 内容 |
|---|---|---|
| `capture` | `auto` | 取り込む画面。`auto`（物理モニタがなければ仮想モニタ）・`monitor`・`virtual` |
| `virtual-size` | `1280x720` | 仮想モニタの大きさ。端末が自分に合わせた大きさを求めたときは、そちらになる（[画面の大きさ](ARCHITECTURE.ja.md#画面の大きさ)） |
| `monitor` | 主モニタ | 取り込む物理モニタの connector 名（例 `eDP-1`） |
| `fps`・`bitrate`・`max-width` | `30`・`4000`・`0` | 映像の fps、x264enc の目標ビットレート（kbps）、映像を縮めるときの幅 |
| `encoder` | `auto` | `auto`（VA-API が使えれば VA-API、使えなければ x264enc）・`va`・`x264` |
| `cursor` | `auto` | `auto`（y2-capture が使えれば、端末の側で描く）・`embedded`（映像の中に描く） |
| `text-method` | `auto` | 確定した文字列の入れ方。`auto`・`ibus`・`clipboard` |
| `paste-keys` | `ctrl+v` | 文字列をクリップボードで入れるときに、貼り付けに使うキー |
| `sound` | `true` | 端末が求めたときに、ホストで鳴っている音を送るか。`false` にすると、ゲートウェイから何を頼まれても断る |
| `lock-after-use` | `off` | 最後の端末が離れたら、画面をロックするか。`off`・`headless`・`any`。`any` にする前に、[使い終わったらロックする](#使い終わったらロックする)を読んでください |
| `capture-bin`・`gst` | ヘルパーと同じディレクトリの `y2-capture`・`gst-launch-1.0`（`PATH` から探す） | 使う実行ファイル |
| `socket`・`debug` | | ゲートウェイと同じ |

### 使い終わったらロックする

`lock-after-use` を設定すると、最後の端末が離れてから 1 分後に、ヘルパーが GNOME の画面をロックします。ヘルパーが終わるときは、その場でロックします。
ヘルパーがロックせずに終わったとき（異常終了など）は、次に動いたヘルパーが、遅くとも 1 分後にロックします。
ページを読み込み直したときや、スマホの回線が切り替わったときのように、1 分以内に端末が戻れば、ロックしません。

| 値 | ヘッドレスセッション | ホストの前の画面 |
|---|---|---|
| `off`（既定） | ロックしない | ロックしない |
| `headless` | ロックする。端末からパスワードで解除できる | ロックしない |
| `any` | 同じくロックする | ロックする。**ホストの前で解除するまで、だれもつなげない** |

- **`any` にすると、外から使えなくなることがあります。** GNOME は、ホストの前の画面がロックされている間、画面を共有しません。使い終わるたびに、一度ホストの前で解除することになります。
  つないだときに、端末の画面にもそのことを表示します。外出先からその画面を使うなら、選ばないでください
- 端末がつながったまま、ヘルパーを systemd で再起動したとき（更新の後の `systemctl --user restart` など）、ホストの前の画面はすぐにはロックしません。1 分以内に端末がつながり直せば、そのまま使えます。
  設定の誤りなどでヘルパーが動き直せないときは、終わる前にロックします。ヘッドレスセッションは、その場でロックします。端末がつながったまま、再起動ではなく停止したときは、ホストの前でだれかが使っていても、どちらの画面もその場でロックします
- `any` でも、その 1 分の間にホストのキーボードやマウスをだれかが使えば、その回はロックしません
- ホストの側で共有を止めたとき（上のバーの停止ボタン）も、1 分後にロックします。モニターが外れたときなど、だれもいなくても共有が止まることがあるためです
- `headless` にしても、ヘルパーがホストの前の画面で動いているなら、ロックしません。そのことを、つないだときにログに残します
- GNOME の設定でロックが禁じられているときは、数回試してから、ログにエラーを残します

## 2. 常駐させる（ユーザーユニット）

ゲートウェイとヘルパーは、root ではなく、ホストのユーザーの権限で動かします。

```sh
# パッケージで入れたとき（ユニットは /usr/lib/systemd/user/ にある）
systemctl --user enable --now y2-remote-gateway.service
systemctl --user enable y2-remote-helper.service   # グラフィカルなセッションと一緒に起動する

# ソースから使うとき（bin/ をビルドし、ユニットを ~/.config/systemd/user/ に置く）
./scripts/install-user-units.sh
```

ログは `journalctl --user -u y2-remote-gateway -u y2-remote-helper` で見られます。

**ログアウトしている間もゲートウェイを動かす**には、`loginctl enable-linger` を実行します。自分のユーザーの設定なので、sudo は要らないことがほとんどです。
polkit の設定によっては、認証を求められます。

**普段のデスクトップを操作する**には、次のドロップインを置きます。ヘルパーは、既定では GDM のヘッドレスセッションのような席のないセッションでしか動かず、
ホストの前の画面（seat0）を共有しないためです。画面を共有している間は、GNOME の上のバーに表示が出ます。

```sh
mkdir -p ~/.config/systemd/user/y2-remote-helper.service.d
printf '[Service]\nExecCondition=\n' > ~/.config/systemd/user/y2-remote-helper.service.d/seat0.conf
systemctl --user daemon-reload && systemctl --user restart y2-remote-helper.service
```

### ユニットの制限を強くする（任意）

どちらのユニットも、できることを始めから絞っています（`NoNewPrivileges=`、`RestrictAddressFamilies=`、`SystemCallArchitectures=`、`UMask=0077`。
ゲートウェイは `MemoryDenyWriteExecute=` も）。どの環境のユーザーユニットでも効く設定です。

さらに、書き込めるファイルも絞れます（`ProtectSystem=strict`、`ProtectHome=read-only`、`PrivateTmp=`）。これには、一般のユーザーが使える名前空間（ユーザー名前空間）が要ります。
制限しているディストリビューションでは、サービスが状態 226/NAMESPACE で起動しなくなるので、必要な人だけがドロップインを置く形にしています。

次のコマンドは、ソースのディレクトリで実行します。パッケージで入れたときは、`/usr/share/doc/y2-remote` で実行します。

```sh
mkdir -p ~/.config/systemd/user/y2-remote-gateway.service.d ~/.config/systemd/user/y2-remote-helper.service.d
cp deploy/systemd-user/y2-remote-gateway-sandbox.conf ~/.config/systemd/user/y2-remote-gateway.service.d/sandbox.conf
cp deploy/systemd-user/y2-remote-helper-sandbox.conf ~/.config/systemd/user/y2-remote-helper.service.d/sandbox.conf
systemctl --user daemon-reload
systemctl --user restart y2-remote-gateway.service y2-remote-helper.service
systemctl --user status y2-remote-gateway.service y2-remote-helper.service   # 起動しなかったほうの sandbox.conf を消す
```

置いた後に書き込める場所は、次だけになります。

- ゲートウェイ：実行時のディレクトリ、`~/.config/y2-remote`、`~/.local/state/y2-remote`
- ヘルパー：実行時のディレクトリ、`~/.local/state/y2-remote`、`~/.cache`（GStreamer とドライバーのキャッシュ）

パッケージで入れたときは、このドロップインを置くと、サービスが `config file /etc/y2-remote/… is owned by uid 65534` と出して起動しません。
ユーザー名前空間の中では、root のファイルの所有者を確かめられないためです。自分の設定ファイルだけを読むようにしてください。

```sh
mkdir -p -m 700 ~/.config/y2-remote
cp -n /etc/y2-remote/helper.conf /etc/y2-remote/gateway.conf ~/.config/y2-remote/
printf '[Service]\nExecStart=\nExecStart=/usr/libexec/y2-remote/helper-linux -config %%h/.config/y2-remote/helper.conf\n' \
  > ~/.config/systemd/user/y2-remote-helper.service.d/own-config.conf
printf '[Service]\nExecStart=\nExecStart=/usr/bin/y2-remote-gateway -config %%h/.config/y2-remote/gateway.conf\n' \
  > ~/.config/systemd/user/y2-remote-gateway.service.d/own-config.conf
systemctl --user daemon-reload && systemctl --user restart y2-remote-gateway.service y2-remote-helper.service
```

## 3. 構成を選ぶ

| 構成 | 使う場面 | 証明書 |
|---|---|---|
| ローカル構成 | ホスト自身のブラウザから使う | 要らない |
| serve 構成 | ほかの端末から使う（標準） | Tailscale が用意する |
| 直接 TLS 構成 | 自分で用意した証明書を使う。ほかの人も使うパソコンをホストにする | 自分で用意する |

### ローカル構成（同じマシンのブラウザから。設定は不要）

既定のまま起動し、`http://localhost:8443/` を開きます。127.0.0.1 ではなく localhost で開いてください。WebAuthn に名前が要るためです。

**ほかの人もログインするパソコンでは、直接 TLS 構成を使ってください。** ループバックのポートは、そのパソコンの全ユーザーが共有します。
ゲートウェイが動いていない間（自分がログインする前や、再起動にかかる 1 秒ほど）に、別のユーザーが同じポートで待ち受けると、ブラウザはその人のプログラムにつながります。
ゲートウェイは 127.0.0.1 と ::1 の両方のポートを押さえ、systemd は数秒のうちにゲートウェイを再起動しますが、この隙間はなくなりません。
直接 TLS 構成なら、別のユーザーは証明書の鍵を読めないので、ブラウザがその人のプログラムを拒否します。

`tailscale serve` も同じループバックのポートにつなぐので、serve 構成にも同じ限界があります。
別のプログラムが待ち受けている間に端末でそのアドレスを開いてしまったら、端末のブラウザで、このサイトのデータを消してください。消さないと、そのプログラムが残したページがまた表示されることがあります。

### serve 構成（tailscale serve で TLS を終端する）

証明書を自分で用意しない構成です。ゲートウェイはループバックで待ち受けます。HTTPS は `tailscale serve` が、MagicDNS の名前の証明書を使って受け持ちます。
映像と操作の通信（WebRTC）は、Tailscale のアドレスで直接受けます。

```ini
# ~/.config/y2-remote/gateway.conf
ice-ip = tailscale
rp-id = host1.tailnet-example.ts.net
allow-host = host1.tailnet-example.ts.net
```

- `tailscale serve` を設定するには、root か operator の権限が要ります（例：`sudo tailscale serve --bg --https=443 http://127.0.0.1:8443`）。
  **`tailscale funnel` はインターネットに公開するので、使わないでください**
- 証明書を取ると、ホストの名前と tailnet の名前が、誰でも見られる記録（Certificate Transparency）に載り、消せません。
  初めてページを開くときは、証明書を取るので、1 分ほどかかることがあります
- ログインの失敗は、端末ごとではなく全体で数えます。serve を通った要求は、どれも 127.0.0.1 から来たように見えるためです
- 自分だけがログインするパソコンで使ってください。serve は、ゲートウェイが動いていない間もループバックのポートにつなぎ続けます（理由は上のローカル構成と同じ）。
  ゲートウェイを使わなくなったら、serve も止めてください（`sudo tailscale serve --https=443 off`）

### 直接 TLS 構成（ゲートウェイが TLS を終端する）

自分で用意した証明書を使う構成です。証明書は、自分のドメインに公開の認証局が発行したものでも、自前の認証局が発行したものでもかまいません
（[証明書の選び方](../README.ja.md#証明書の選び方)）。

```ini
# /etc/y2-remote/gateway.conf か ~/.config/y2-remote/gateway.conf
listen = tailscale:8443
ice-ip = tailscale
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

**名前**

- ホストの名前は、そのホストの Tailscale のアドレスを指すようにします（公開 DNS か、Tailscale の DNS を使います）
- 複数のホストで同じパスキーを使うときは、RP ID を共通の親ドメイン（例 `rd.example.net`）にし、ホストの名前を `<ホスト名>.rd.example.net` にします
- **`allow-host` には、そのホスト自身の名前だけを書いてください。** ほかのホストの名前も書くと、Origin と結び付ける守りが成り立たなくなります

**証明書**

証明書の発行と更新は、certbot、lego、acme.sh、`tailscale cert` など、ゲートウェイとは別の道具で行います。できたファイルを次の場所に置きます。

| ファイル | 持ち主と権限 |
|---|---|
| `/etc/y2-remote/tls/`（パッケージが作る） | `root:y2-remote-tls` 0750。更新の道具が新しいファイルを置けるように、その道具を動かすユーザーを持ち主にしてもよい |
| `fullchain.pem` | 0644 |
| `privkey.pem` | グループは `y2-remote-tls`、0640 |

- ゲートウェイを動かすユーザーを `y2-remote-tls` グループに入れ（`sudo usermod -aG y2-remote-tls <ユーザー名>`）、ログインし直します。
  ソースがあれば、`Y2_RP_ID=rd.example.net ./scripts/check-tls-group.sh` で、証明書を読めるかを確かめられます
- 更新するときは、同じディレクトリに一時ファイルを作り、rename で置き換えます。鍵、証明書の順に置き換えてください。ゲートウェイは、変わったことに気付いて読み直します
- 証明書が読めない、期限が切れている、鍵と合わないときは、ゲートウェイは理由を表示して、起動しません

### 自分の VPN で使う（WireGuard）

Tailscale を使わず、自分で動かしている WireGuard の VPN で待ち受けることもできます。TUN のインターフェースを使うほかの VPN でもかまいません。
上の直接 TLS 構成のうち、`tailscale` と書いた行を次のように変えます。ホストの名前は、VPN の中のホストのアドレスに向けてください。

```ini
listen = network:8443
allow-network = 10.8.0.0/24 if:wg0
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

- **VPN の中のすべての端末が、ログインの画面まで届きます。** 自分の端末だけをつないだ VPN で使ってください。ほかの利用者が同じ範囲にいるかもしれない、事業者の VPN では使わないでください
- 待ち受けるのは、インターフェースが動いていて、種類が WireGuard か TUN で、範囲の中のアドレスがちょうど 1 つある間だけです。2 秒ごとに確かめます。
  条件から外れたときや、確かめられないときは、待ち受けをやめて接続も切ります。VPN が戻れば、自動で待ち受けを再開します。
  今の状態は `y2-remotectl status` で分かります。監査ログには `network_open` と `network_closed` が残ります
- 受け付けるのは、そのインターフェースから届いた、範囲の中のほかの端末からの通信だけです。そのため、ホスト自身のブラウザからは、この名前で開けません
- VPN が切れている間、ゲートウェイはポートを使っていません。その間に、ホストのほかのプログラムやユーザーがポートを取ると、待ち受けられなくなります。
  そのときは、状態が `cannot_listen` になり、監査ログに `listen_conflict` が残ります。ほかの人も使うホストでは、この設定を使わないでください
- 書ける範囲は、私的なアドレス（10.0.0.0/8、172.16.0.0/12、192.168.0.0/16、100.64.0.0/10、fc00::/7）の中で、IPv4 なら /16、IPv6 なら /48 までの広さです。この書き方では、LAN のインターフェースは使えません。同じ範囲を使う別の LAN と見分けられないためです
- ホストでファイアウォールを使っているなら、VPN のインターフェースにだけ、TCP の 8443 と、TCP と UDP の 8444 を許してください（ufw なら `sudo ufw allow in on wg0 to any port 8443 proto tcp`。`8444` も、`proto tcp` と `proto udp` で同じように許します）

### 自分の LAN で使う（Wi-Fi、有線）

家の中などの LAN で待ち受けることもできます。家でも職場でも店でも、同じアドレスの範囲がよく使われるので、範囲だけでは決めません。
ネットワークが確かに許したものだと分かる間だけ待ち受け、分からない間は待ち受けません。設定は、上の直接 TLS 構成をもとにします。

1. 使いたいネットワークにつないだ状態で、`y2-remote-gateway networks` を実行します。許せるネットワークごとに、設定に書く行が出ます

   ```ini
   allow-network = 192.168.1.0/24 nm:3f0c1f0e-1111-2222-3333-444455556666                            # Wi-Fi
   allow-network = 192.168.1.0/24 nm:9a7b5c3d-1111-2222-3333-444455556666 router:02:00:5e:10:00:01   # 有線
   allow-network = 192.168.1.0/24 if:enp3s0 router:02:00:5e:10:00:01                                 # 有線で、NetworkManager がないとき
   ```

2. そのうち 1 行を、`listen = network:8443` といっしょに `gateway.conf` に書きます。`rp-id` と `allow-host` は、VPN のときと同じです。
   ホストの名前は、LAN の中のホストのアドレスに向けます。ルーターの設定で、ホストのアドレスがいつも同じになるようにしてください
3. ホストでファイアウォールを使っているなら、その範囲からの TCP の 8443 と、TCP と UDP の 8444 を許します
   （ufw なら `sudo ufw allow in on enp3s0 from 192.168.1.0/24 to any port 8443 proto tcp`。`8444` も、`proto tcp` と `proto udp` で同じように許します）
4. ゲートウェイを再起動します。端末からつながらないときは、ホストで `y2-remote-gateway doctor` を実行してください。設定、ネットワーク、ポート、証明書を調べて、直し方を表示します

**許す前に、次のことを確かめてください。**

- **LAN の中のすべての機器が、ログインの画面まで届きます。** 客の端末、家電、乗っ取られた機器も含みます。客には、別の Wi-Fi（ゲスト用）を使ってもらってください。
  パスキーがなければ、その先には進めません
- **LAN の中の機器は、接続を邪魔することもできます。** LAN の機器どうしが相手を見つける仕組みを乱されると、接続が切れ、続く間はつながりません。それで中に入られることはありません
- **パスワードをほかの人も知っている Wi-Fi は、許さないでください。** 店やホテルの Wi-Fi、客にパスワードを教えた Wi-Fi などです。パスワードを知っている人は、
  同じに見える偽の Wi-Fi を作れます。ゲートウェイには見分けられません
- 有線では、ルーターを MAC アドレス（機器に付いた番号）で見分けます。別のネットワークでうっかり待ち受けることは防げますが、わざとルーターになりすます人は防げません

見分け方は次のとおりです。

| | 待ち受ける条件 |
|---|---|
| Wi-Fi | 保存してあるその接続でつながっていると NetworkManager が答え、その接続が、全員で同じパスワードを使う方式（WPA2・WPA3 のパーソナル）であること。パスワードのない Wi-Fi と、人ごとにログインする Wi-Fi（エンタープライズ）は使えない |
| 有線 | 既定のルーターが、`router:` に書いた MAC アドレスで応答すること。NetworkManager があれば、その接続でつながっていることも要る |

- どちらも、そのインターフェースに、範囲の中のアドレスがちょうど 1 つあることが要ります。Wi-Fi の行に `router:` を足すこともできます
- VPN のときと同じく、ホスト自身のブラウザからは、この名前で開けません。ほかの人も使うホストには向きません
- つながり方が変わると、すぐに気付いて確かめ直します。変わらなくても 2 秒ごとに確かめます。許したネットワークだと分からなくなれば、待ち受けをやめて接続も切ります。
  パソコンがスリープした後は、確かめ終わるまで何も受け付けません
- ケーブルはつながったまま、その先だけが替わったとき（スイッチングハブを別のネットワークにつないだときなど）は、気付くまでに数秒かかります。
  ルーターが ping に答えない場合は、最長で約 1 分です。その間は、別のネットワークからもログインの画面まで届きます。ルーターが一度いなくなった後やゲートウェイを起動した後は、待ち受けを始めるまでにも、同じくらいかかることがあります
- 使えないもの：ルーターのない有線のネットワーク、ブリッジなどの仮想のインターフェース、NetworkManager を使わない Wi-Fi
- 許せるネットワークは 1 つだけです。家でも外でも使いたいなら、VPN を使うか、Tailscale と組み合わせてください（次の節）

### 家では LAN、外では Tailscale で使う

Tailscale で待ち受けたまま、許したネットワークでも待ち受けることができます（Linux だけ）。家にいる端末は、Tailscale を切っていてもつながります。
上の直接 TLS 構成に、2 行を足します。

```ini
listen = tailscale:8443
also-listen = network
allow-network = 192.168.1.0/24 nm:3f0c1f0e-1111-2222-3333-444455556666     # y2-remote-gateway networks が表示する行
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

ポートはどちらも同じです。`ice-ip` は書きません。許す前に確かめることと、ファイアウォールの設定は、LAN だけで使うときと同じです。

**名前は 1 つのままにします。** そうすれば、証明書もパスキーも今のものを使え、ブックマークもログインも、家と外で共通です。

- 公開の DNS では、これまでどおり、ホストの名前をホストの Tailscale のアドレスに向けます
- 家の DNS（ルーターなど）でだけ、同じ名前に、ホストの LAN のアドレスを答えさせます。有効期間（TTL）は 60 秒など短くします

| 端末 | つながる道 |
|---|---|
| 家にいて、Tailscale を切っている | LAN |
| 家にいて、Tailscale を入れている | 家の DNS にたずねる端末は LAN、Tailscale で決めた DNS サーバーにたずねる端末は Tailscale。どちらでもつながる |
| 外にいて、Tailscale を入れている | Tailscale |
| 家の DNS を使わない（プライベート DNS、DNS over HTTPS、プロバイダーの DNS など） | Tailscale。入れていなければつながらない |

- 家の DNS に名前を足せないときは、証明書に入っている別の名前を LAN のアドレスに向け、`allow-host` にその名前の行も足します。
  名前は、`rp-id` と同じか、その下のものに限ります。`rp-id` が `rd.example.net` なら、`host1-lan.rd.example.net` は同じパスキーで使えます。
  ただし、ブックマーク、ログイン、画面の設定は、名前ごとに別になります。公開の DNS に書くと、LAN のアドレスはだれでも見られます
- `*.rd.example.net` のワイルドカード証明書が使えるのは、`host1.rd.example.net` のような 1 段下の名前だけです。`lan.host1.rd.example.net` には使えません
- **2 つの待ち受けは、互いに影響しません。** LAN を確かめられなくなると、LAN の側だけを閉じます。Tailscale の側は開いたままで、そこでつないでいる端末も切れません。
  Tailscale が動いていなくても、LAN の側は開きます。Tailscale の側は、数秒ごとに試して、動いたら待ち受けます
- Tailscale が入れるファイアウォールの規則は、そのまま使ってください（`--netfilter-mode=on`。Linux での既定です）。ほかのネットワークから Tailscale のアドレスに届くのを防ぎます。
  Tailscale のネットワークインターフェースの名前（`tailscale0`）も変えないでください。`tailscale` で始まらない名前だと、この設定では Tailscale の側で待ち受けません
- つないだまま家を出ると、接続はいったん切れます。端末で Tailscale が動いていれば、ページが自分でつなぎ直します。同じ名前なら、ログインし直す必要はありません
- 今の状態は `y2-remotectl status` で、直し方は `y2-remote-gateway doctor` で分かります

## 4. パスキーを登録する

1. ゲートウェイが動いている状態で、登録用の URL をホストで発行します。URL が使えるのは 1 回だけで、10 分で無効になります

   ```sh
   y2-remote-gateway enroll --admin --label phone     # 最初の 1 つは管理者にする
   y2-remote-gateway enroll --label laptop            # 2 つ目から（管理者にしないとき）
   ```

2. 表示された `https://…/enroll#token=…` を、登録したい端末のブラウザで開き、パスキーを作ります
3. 次からは `https://<名前>:8443/`（構成に合わせた URL）を開き、パスキーでログインします
4. パスキーの一覧を見る、ラベルを変える、消すときは、管理者のパスキーでログインして `/admin` を開きます

## 5. 操作のない接続を切る時間を変える

既定では、操作のないまま 30 分たつと切れます。その 1 分前に予告が出ます。時間は `idle-timeout` と `idle-warn` で変えます。

ゲートウェイが動いていれば、次のコマンドで、再起動せずに変えられます。次の接続から効きます（[SETTINGS.ja.md](SETTINGS.ja.md)）。

```sh
y2-remotectl config set idle-timeout=2m idle-warn=1m
```

起動する前に値を確かめるには、`y2-remote-gateway check-idle -idle-timeout 2m -idle-warn 1m` を使います。

設定ファイルを書き換えて、一時的に短くして試すこともできます。sudo は要りません。再起動すると、接続中の端末は切れます。

```sh
mkdir -p ~/.config/y2-remote
printf 'idle-timeout = 2m\nidle-warn = 1m\n' >> ~/.config/y2-remote/gateway.conf
chmod 0600 ~/.config/y2-remote/gateway.conf
systemctl --user restart y2-remote-gateway.service
journalctl --user -u y2-remote-gateway --since -1min | grep 'idle disconnect'   # setting="disconnect after 2m0s (warn 1m0s before)"（2 分で切り、1 分前に予告する）
```

試し終わったら、足した 2 行を消し、もう一度 `systemctl --user restart y2-remote-gateway.service` を実行します。

## 6. ヘッドレスセッション（任意。システムの設定を変える）

ホストの前の画面を使わず、GDM のヘッドレスセッションの中でヘルパーを動かせます。手順は [contrib/system/README.ja.md](../contrib/system/README.ja.md) にあります。
パッケージを入れただけでは、何も変わりません。スクリプトの中身を読み、必要なものだけを root で実行してください。

## 7. ファイルの場所・更新・削除

### 何がどこにあるか

| 場所 | 中身 | `apt remove` | `apt purge` |
|---|---|---|---|
| `/usr/bin/y2-remote-gateway`・`y2-remotectl`・`y2-remote-settings`、`/usr/libexec/y2-remote/`、`/usr/share/y2-remote/`、`/usr/share/doc/y2-remote/`、ユーザーユニット | プログラム | 消える | 消える |
| `/etc/y2-remote/gateway.conf`・`helper.conf` | システムの設定 | 残る | 消える |
| `/etc/y2-remote/tls/`、システムグループ `y2-remote-tls` | TLS の証明書と秘密鍵 | 残る | 残る |
| `~/.config/y2-remote/` | 自分の設定と、登録したパスキー（`credentials/`） | 残る | 残る |
| `~/.local/state/y2-remote/` | 監査ログ、確定を待っている設定の変更、入力の診断（「診断を保存」で送ったものだけ） | 残る | 残る |
| `~/.config/systemd/user/y2-remote-*.service.d/` | 自分で置いたドロップイン（2 章） | 残る | 残る |
| `~/Downloads/y2-remote/` | クリップボードの共有で受け取ったファイル | 残る | 残る |
| `$XDG_RUNTIME_DIR/y2-remote/` | ソケット（ログアウトすると消える） | 残る | 残る |

contrib/system のスクリプトは、ほかの場所も変えます。変える場所と戻し方は、[contrib/system/README.ja.md](../contrib/system/README.ja.md) にあります。

### 更新

新しい版の .deb を入れてから、サービスを自分で再起動します。接続中の端末は切れます。

```sh
systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service
```

ゲートウェイとヘルパーは自分のユーザーのセッションで動いているので、パッケージを入れても自動では再起動しません。
再起動するまでは、古いゲートウェイが新しいページを配るので、ホストの画面の代わりに知らせが出ることがあります。

### 削除

上から順に実行します。2 は、パッケージの中のスクリプトを使うので、パッケージを消す前に行ってください。

```sh
# 1. 自分のユーザーで、サービスを止める
systemctl --user disable --now y2-remote-gateway.service y2-remote-helper.service
# 2. パッケージのほかに設定したものを戻す（使ったものだけ）
sudo tailscale serve --https=443 off
sudo bash /usr/share/y2-remote/contrib/system/teardown-headless-session.sh "$USER"
sudo bash /usr/share/y2-remote/contrib/system/headless-static-user.sh --restore "$USER"
sudo bash /usr/share/y2-remote/contrib/system/lid-ignore.sh --restore
sudo bash /usr/share/y2-remote/contrib/system/disable-system-rdp.sh --restore
loginctl disable-linger            # ほかに使っているものがなければ
# 3. パッケージを消す（purge は /etc/y2-remote/*.conf も消す）
sudo apt purge y2-remote
# 4. 自分のデータを消す。登録したパスキーと監査ログは、元に戻せない
rm -r ~/.config/y2-remote ~/.local/state/y2-remote
rm -rf ~/.config/systemd/user/y2-remote-gateway.service.d ~/.config/systemd/user/y2-remote-helper.service.d
# 5. 証明書の置き場所とグループを消す。パッケージが作ったもので、purge では消えない（証明書を置いていなくても行う）
sudo rm -r /etc/y2-remote && sudo groupdel y2-remote-tls
```

端末に保存したパスキーは、この手順では消えません。それぞれの端末の、パスワードを管理する機能で消してください。
端末ごとの設定と覚えた語は、端末のブラウザに残っています。ブラウザで、このページのデータを消してください。
