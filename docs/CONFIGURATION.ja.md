# 設定と使い方

[English](CONFIGURATION.md)

この文書の例の名前（`host1.rd.example.net`、`host1.tailnet-example.ts.net` など）は例です。自分の環境の名前に置き換えてください。
パッケージで入れた場合、コマンドは `y2-remote-gateway`、ヘルパーは `/usr/libexec/y2-remote/helper-linux` です。
ソースから使う場合は `./bin/gateway`、`./bin/helper-linux` です。

## 1. 設定ファイル

ゲートウェイを起動したまま設定を変えるときは、ファイルを直接書き換えずに `y2-remotectl`（CLI）か `y2-remote-settings`（GUI）を使ってください。値を確かめ、監査ログに残し、再起動が要る変更は確定がなければ元に戻します。[SETTINGS.ja.md](SETTINGS.ja.md) を参照してください。

ゲートウェイ（`gateway`）とヘルパー（`helper`）は、それぞれ次の順に設定を読みます。後のものが前のものを上書きします。

1. システムの設定：`/etc/y2-remote/gateway.conf`、`/etc/y2-remote/helper.conf`（パッケージは、すべてコメントにした見本を置きます）
2. 利用者ごとの設定：`~/.config/y2-remote/gateway.conf`、`~/.config/y2-remote/helper.conf`（`$XDG_CONFIG_HOME` があればその下）
3. コマンドラインのフラグ

- 上のパスは Linux のものです。macOS と Windows では、設定・資格情報・監査ログ・ソケットの既定の置き場所が違います
  （`$XDG_*` での上書きは、どの OS でも効きます）。[PLATFORMS.ja.md](PLATFORMS.ja.md) の 3 節を見てください
- `-config <パス>` を付けると、1 と 2 の代わりにそのファイルだけを読みます。`-config none` なら設定ファイルを読みません（試験用）
- 書き方は 1 行に 1 つ、`キー = 値`。キーはフラグの名前（先頭の `-` なし）です。`#` で始まる行と空行は読み飛ばします。
  値の全体を `"…"` で囲んでもかまいません。何度も指定できるキー（`allow-host`）は行を重ねます
- 次のときは起動を拒否します（終了コード 2。ユーザーユニットはやり直しません）：知らないキー、値の誤り、`キー = 値` の形でない行、
  ファイルが持ち主以外にも書き換えられる（`chmod go-w` で直す）、ファイルの持ち主が root でも自分でもない
- 読んだファイルは、起動のログの「configuration files」の行に出ます
- 読んだファイルのディレクトリが持ち主以外にも書き込める（たとえば umask 002 で手で作った `~/.config/y2-remote`）ときは、起動は続けますが、ログに「configuration file directory is not private」の警告が出ます。`chmod go-w` で直してください。ゲートウェイが自分でファイルを書くとき（設定の機能）は、ディレクトリを 0700 にし（group と other の権限を外す）、シンボリックリンクを通しては書きません
- `y2-remote-gateway check-config [フラグ]` は、ゲートウェイと同じように設定ファイルとフラグを読み、実際に効く設定を JSON で出します（`tailscale` を解決し、実際に使う TLS のファイル・ICE のアドレス・許す Origin・無操作の時間も出す）。ログインしたクライアントが受け取る値（`effective.client`：キー配列と端末の既定値）も出します。TLS の証明書も読みます。待ち受けはせず、動いているゲートウェイにも触れません。この設定で起動できるなら終了コードは 0 です

### ゲートウェイのキー

| キー | 既定 | 内容 |
|---|---|---|
| `listen` | `127.0.0.1:8443` | 待ち受け。ループバックか Tailscale のアドレス帯の `IP:ポート`。`tailscale:8443` と書くと、起動時に `tailscale ip -4` のアドレスを使う。ループバック以外では TLS が必須 |
| `ice-ip` | `listen` の IP | WebRTC（ICE）で使う IP。`tailscale` と書ける |
| `ice-port` | `8444` | ICE のポート（UDP と TCP） |
| `rp-id` | `localhost` | WebAuthn の RP ID |
| `rp-name` | `y2-remote` | WebAuthn の RP の表示名 |
| `allow-host` | なし | 待ち受けのアドレスと `localhost` に加えて受け付ける Host 名（何度でも）。許可 Origin はここから決まる：serve 構成では `https://<名前>`、直接 TLS では `https://<名前>:<ポート>` |
| `tls-cert`・`tls-key` | `/etc/y2-remote/tls/fullchain.pem`・`privkey.pem` | TLS の証明書と秘密鍵。ループバック以外の待ち受けでは常に使う（ループバックでは明示したときだけ）。更新は自動で読み直す |
| `host-layout` | 未設定（`us`） | ホストのキー配列（`us`・`jp`）。鍵入力の欄で文字をキーに直すときと、どのキーを文字として送るかを決めるときに使う。未設定なら helper-linux がホストで見つけた配列を使う（見つからなければ `us`）。設定していてホストと違うときは、ログに警告を出し、クライアントにも表示する（[ARCHITECTURE.ja.md](ARCHITECTURE.ja.md)「ホストのキー配列」） |
| `idle-timeout`・`idle-warn` | `30m`・`1m` | 操作のない接続を切るまでの時間（`0` で切らない。最小 `4s`）と、何分前に予告するか（`idle-timeout` の半分まで） |
| `client-low-latency`・`client-cursor-local`・`client-hud-details`・`client-text-method`・`client-language` | `true`・`true`・`false`・`ibus`・`auto` | 端末ごとの設定の既定値（低遅延の再生、ホストのカーソルを手元で描く、HUD の詳細を開いておく、確定文字列の入れ方、表示の言語：`auto`・`en`・`ja`）。端末で変えた値は、その端末で優先する（[SETTINGS.ja.md](SETTINGS.ja.md)） |
| `clipboard-to-host`・`clipboard-to-client` | `text,image,file` | クリップボードの共有：端末からホストへ送れる種類と、ホストから受け取れる種類。`text`・`image`・`file` をコンマで区切って書く。向きを止めるときは `none`（空の値は受け付けない。`none` と書く）。端末の側では、さらに絞ることだけができる（[CLIPBOARD.ja.md](CLIPBOARD.ja.md)） |
| `clipboard-max-text`・`clipboard-max-image`・`clipboard-max-file` | `1MiB`・`32MiB`・`256MiB` | 文字（`1KiB`〜`16MiB`）・画像（`64KiB`〜`256MiB`）・ファイル 1 つ（`1MiB`〜`4GiB`）の上限。大きさは整数と `B`・`KiB`・`MiB`・`GiB` で書く（単位なしはバイト） |
| `clipboard-max-files`・`clipboard-max-total` | `20`・`1GiB` | 1 回で送れるファイルの数（1〜100）と、1 回の合計（すべてのファイルの合計。`1MiB`〜`16GiB`） |
| `clipboard-rate` | `8MiB/s` | クリップボードの中身を送る速さ（`256KiB/s`〜`100MiB/s`。`/s` は省ける） |
| `settings-trial` | `2m` | 起動中に再起動が要る設定を変えたとき、確定を待ってから元に戻すまでの時間（3 秒〜30 分） |
| `cred-dir` | `~/.config/y2-remote/credentials` | 資格情報の置き場所 |
| `audit-log` | `~/.local/state/y2-remote/audit.log` | 監査ログ。16 MiB になると `audit.log.1` に名前を変え（前のものは置き換える）、新しく始める |
| `web` | `/usr/share/y2-remote/web`（ソースでは `web`） | 静的なクライアント |
| `socket`・`admin-socket` | `$XDG_RUNTIME_DIR/y2-remote/helper.sock`・`admin.sock` | ヘルパーとの IPC、管理用のソケット |
| `debug` | `false` | デバッグのログ（入力の中身は書かない） |

開発のためだけに、ゲートウェイはフラグ `-dev-selftest` も受け付けます。クライアントの組み込みの自己試験（URL の `#selftest`）を動かせるようにするものです。コマンドラインでだけ指定でき（設定ファイルにあると起動を拒みます）、実際に使うゲートウェイでは指定しないでください。

### ヘルパーのキー

| キー | 既定 | 内容 |
|---|---|---|
| `capture` | `auto` | `auto`（物理モニタがなければ仮想モニタ）・`monitor`・`virtual` |
| `virtual-size` | `1280x720` | 仮想モニタの大きさ |
| `monitor` | 主モニタ | 物理モニタの connector 名（例 `eDP-1`） |
| `fps`・`bitrate`・`max-width` | `30`・`4000`・`0` | 映像の fps、x264enc の目標ビットレート（kbps）、縮小する幅 |
| `encoder` | `auto` | `auto`（VA-API があれば VA-API、なければ x264enc）・`va`・`x264` |
| `cursor` | `auto` | `auto`（y2-capture が使えれば手元で描く）・`embedded`（映像に描き込む） |
| `text-method` | `auto` | 確定文字列の入れ方：`auto`・`ibus`・`clipboard` |
| `paste-keys` | `ctrl+v` | クリップボード方式の貼り付けのキー |
| `capture-bin`・`gst` | ヘルパーと同じディレクトリの `y2-capture`・`gst-launch-1.0`（`PATH` から探す） | 実行ファイル |
| `socket`・`debug` | | ゲートウェイと同じ |

## 2. 常駐させる（ユーザーユニット）

ゲートウェイとヘルパーは、ホストの利用者の権限で動かします（root では動かしません）。

```sh
# パッケージで入れた場合（ユニットは /usr/lib/systemd/user/ にある）
systemctl --user enable --now y2-remote-gateway.service
systemctl --user enable y2-remote-helper.service   # グラフィカルなセッションとともに起動する

# ソースから使う場合（bin/ をビルドし、~/.config/systemd/user/ にユニットを置く）
./scripts/install-user-units.sh
```

- ログインしていない間もゲートウェイを動かすには、Linger を有効にします：`loginctl enable-linger`（自分の Linger は sudo なしで変えられることが多い。
  polkit の設定によっては認証が要ります）
- ヘルパーのユニットは、既定では**席のないセッション（GDM のヘッドレスセッション）のときだけ**動き、機械の前の画面（seat0）は共有しません。
  普段のデスクトップでも使うなら、ドロップインで条件を外します（画面共有の間は GNOME の上部バーに表示が出ます）：

  ```sh
  mkdir -p ~/.config/systemd/user/y2-remote-helper.service.d
  printf '[Service]\nExecCondition=\n' > ~/.config/systemd/user/y2-remote-helper.service.d/seat0.conf
  systemctl --user daemon-reload && systemctl --user restart y2-remote-helper.service
  ```

- ログ：`journalctl --user -u y2-remote-gateway -u y2-remote-helper`
- どちらのユニットも、どのユーザーのサービスマネージャーでも効く設定で自分を制限します（`NoNewPrivileges=`、
  `RestrictAddressFamilies=`、`SystemCallArchitectures=`、`UMask=0077`。ゲートウェイは `MemoryDenyWriteExecute=` も）。
  ファイルシステムの隔離（`ProtectSystem=strict`、`ProtectHome=read-only`、`PrivateTmp=`）は、ユニットごとに選んで入れる drop-in です。
  ユーザーユニットでは非特権のユーザー名前空間が要り、それを制限しているディストリビューションがあるためです（そこでは状態 226/NAMESPACE で起動できなくなります）。
  次のコマンドは、ソースのディレクトリで実行します。パッケージで入れたときは `/usr/share/doc/y2-remote` で実行します：

  ```sh
  mkdir -p ~/.config/systemd/user/y2-remote-gateway.service.d ~/.config/systemd/user/y2-remote-helper.service.d
  cp deploy/systemd-user/y2-remote-gateway-sandbox.conf ~/.config/systemd/user/y2-remote-gateway.service.d/sandbox.conf
  cp deploy/systemd-user/y2-remote-helper-sandbox.conf ~/.config/systemd/user/y2-remote-helper.service.d/sandbox.conf
  systemctl --user daemon-reload
  systemctl --user restart y2-remote-gateway.service y2-remote-helper.service
  systemctl --user status y2-remote-gateway.service y2-remote-helper.service   # 起動できなかったほうの sandbox.conf を消す
  ```

  入れると、ゲートウェイが書き込めるのは実行時のディレクトリ・`~/.config/y2-remote`・`~/.local/state/y2-remote` だけ、
  helper は実行時のディレクトリ・`~/.local/state/y2-remote`・`~/.cache`（GStreamer とドライバーのキャッシュ）だけになります

## 3. 構成を選ぶ

### ローカル構成（同じマシンのブラウザから。設定は不要）

既定のまま起動し、`http://localhost:8443/` を開きます（WebAuthn のため、127.0.0.1 ではなく localhost で開く）。

ほかの人もログインするマシンでは、ループバックのポートがマシンのすべての利用者で共有されることに気をつけてください。ゲートウェイが動いていないあいだ（ログインの前や、再起動にかかる 1 秒ほど）に、別の利用者が同じポートで待ち受けると、ブラウザはその人のプログラムと通信することになります。ゲートウェイは 127.0.0.1 と ::1 の両方でポートを持ち、systemd のユニットは数秒のうちに再起動しますが、共有のマシンでは直接 TLS 構成を使ってください。別の利用者は証明書の鍵を読めないので、その人のプログラムはブラウザが断ります（`tailscale serve` は同じループバックのポートへ流すので、ローカル構成と同じ限界があります）。

### serve 構成（tailscale serve で TLS を終端する）

証明書を自分で用意しないときの構成です。ゲートウェイはループバックで待ち受け、`tailscale serve` が MagicDNS 名の証明書で HTTPS を終端します。
WebRTC は Tailscale のアドレスで直接受けます。

```ini
# ~/.config/y2-remote/gateway.conf
ice-ip = tailscale
rp-id = host1.tailnet-example.ts.net
allow-host = host1.tailnet-example.ts.net
```

- `tailscale serve` の設定には root か operator の権限が要ります（例：`sudo tailscale serve --bg --https=443 http://127.0.0.1:8443`）。
  **tailscale funnel（インターネットへの公開）は使わないでください**
- 証明書を取ると、機械の名前と tailnet の名前が、誰でも見られる記録（Certificate Transparency）に残り、消せません。証明書を取るため、最初のページは開くまでに 1 分ほどかかることがあります
- serve を通った要求は送信元が 127.0.0.1 に見えるので、ログインの失敗の回数は全体で数えます
- 自分だけがログインするマシンのための構成です：ゲートウェイが動いていない間も、serve はループバックのポートへ流し続けます（上のローカル構成を参照）。共有のマシンでは直接 TLS 構成を使ってください。ゲートウェイを使わなくなったら、serve も止めてください（`sudo tailscale serve --https=443 off`）

### 直接 TLS 構成（ゲートウェイが TLS を終端する）

自分のドメインの証明書を使う構成です。複数のホストで同じパスキーを使うときは、RP ID を共通の親ドメイン（例 `rd.example.net`）にし、
各ホストを `<ホスト名>.rd.example.net` にします。名前は、そのホストの Tailscale のアドレスを指すようにします（公開 DNS か Tailscale の DNS）。

```ini
# /etc/y2-remote/gateway.conf か ~/.config/y2-remote/gateway.conf
listen = tailscale:8443
ice-ip = tailscale
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

- **各ホストの `allow-host` には、そのホスト自身の名前だけを入れてください**（ほかのホストの名前を入れると、Origin の束縛の前提が崩れます）
- 証明書は、ゲートウェイの外の仕組み（certbot・lego・acme.sh、または `tailscale cert`）で発行・更新し、次の場所に置きます

  | ファイル | 持ち主と権限 |
  |---|---|
  | `/etc/y2-remote/tls/`（パッケージが作る） | `root:y2-remote-tls` 0750（更新の仕組みが新しいファイルを置けるように、その仕組みの利用者を持ち主にしてもよい） |
  | `fullchain.pem` | 0644 |
  | `privkey.pem` | グループ `y2-remote-tls`、0640 |

- 更新は、同じディレクトリの中で一時ファイルからの rename で置き換えます（鍵 → 証明書の順）。ゲートウェイは変化を検知して読み直します
- ゲートウェイを動かす利用者を `y2-remote-tls` グループに入れ、ログインし直します（`sudo usermod -aG y2-remote-tls <利用者>`）。
  ソースからは `Y2_RP_ID=rd.example.net ./scripts/check-tls-group.sh` で、証明書を読めるかを確かめられます
- 証明書が読めない、期限が切れている、鍵と組が合わないときは、理由を出して起動を拒否します

## 4. パスキーを登録する

1. ゲートウェイを起動した状態で、ホストで登録用の URL を発行します（1 回限り・10 分）

   ```sh
   y2-remote-gateway enroll --admin --label phone     # 最初の 1 つは管理者として登録する
   y2-remote-gateway enroll --label laptop            # 2 つ目以降（管理者にしない場合）
   ```

2. 表示された `https://…/enroll#token=…` を、登録する端末のブラウザで開き、パスキーを作ります
3. 以後は `https://<名前>:8443/`（構成に合わせた URL）を開いてパスキーでログインします
4. パスキーの一覧・ラベルの変更・削除は、管理者でログインして `/admin` で行います

## 5. 操作のない接続を切る時間を変える

- ゲートウェイが動いていれば、`y2-remotectl config set idle-timeout=2m idle-warn=1m` で再起動せずに変えられます（次の接続から。[SETTINGS.ja.md](SETTINGS.ja.md)）

- 既定は 30 分（1 分前に予告）です。`idle-timeout` と `idle-warn` で変えます
- 確認のために一時的に短くする例（sudo は不要。再起動すると、つないでいるクライアントは切れます）：

  ```sh
  mkdir -p ~/.config/y2-remote
  printf 'idle-timeout = 2m\nidle-warn = 1m\n' >> ~/.config/y2-remote/gateway.conf
  chmod 0600 ~/.config/y2-remote/gateway.conf
  systemctl --user restart y2-remote-gateway.service
  journalctl --user -u y2-remote-gateway --since -1min | grep 'idle disconnect'   # setting="disconnect after 2m0s (warn 1m0s before)"（2m0s で切り、1m0s 前に予告）
  ```

  確かめたら、追加した 2 行を消して、もう一度 `systemctl --user restart y2-remote-gateway.service` を実行します
- 値は起動の前に確かめます：`y2-remote-gateway check-idle -idle-timeout 2m -idle-warn 1m`

## 6. ヘッドレスセッション（任意。システムの設定を変える）

機械の前の画面を使わずに、GDM のヘッドレスセッションの中でヘルパーを動かすための手順は、[contrib/system/README.ja.md](../contrib/system/README.ja.md) にあります。
パッケージを入れただけでは適用されません。内容を読んで、必要なものだけを root で実行してください。

## 7. ファイルの場所・更新・削除

### 何がどこにあるか

| 場所 | 中身 | `apt remove` | `apt purge` |
|---|---|---|---|
| `/usr/bin/y2-remote-gateway`・`y2-remotectl`・`y2-remote-settings`、`/usr/libexec/y2-remote/`、`/usr/share/y2-remote/`、`/usr/share/doc/y2-remote/`、ユーザーユニット | プログラム | 消える | 消える |
| `/etc/y2-remote/gateway.conf`・`helper.conf` | システムの設定 | 残る | 消える |
| `/etc/y2-remote/tls/`、システムグループ `y2-remote-tls` | TLS の証明書と秘密鍵 | 残る | 残る |
| `~/.config/y2-remote/` | 自分の設定と、登録したパスキー（`credentials/`） | 残る | 残る |
| `~/.local/state/y2-remote/` | 監査ログ、確定待ちの設定の変更、入力の診断（「診断を控える」で送ったものだけ） | 残る | 残る |
| `~/.config/systemd/user/y2-remote-*.service.d/` | 自分で置いたドロップイン（2 章） | 残る | 残る |
| `~/Downloads/y2-remote/` | クリップボードの共有で受け取ったファイル | 残る | 残る |
| `$XDG_RUNTIME_DIR/y2-remote/` | ソケット（ログアウトすると消える） | 残る | 残る |

contrib/system のスクリプトが変える場所と戻し方は、[contrib/system/README.ja.md](../contrib/system/README.ja.md) にあります。

### 更新

新しい版の .deb を入れます。動いているゲートウェイとヘルパーは自分のユーザーのセッションのものなので、自動では起動し直しません。自分で起動し直します
（接続中の端末は切れます）。それまでは、新しい web ページと古いゲートウェイの組み合わせになり、画面の代わりに知らせが出ることがあります：

```sh
systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service
```

### 削除

```sh
# 1. 自分のユーザーで：サービスを止める
systemctl --user disable --now y2-remote-gateway.service y2-remote-helper.service
# 2. パッケージの外で設定したものを戻す（使ったものだけ。スクリプトはパッケージの中にあるので、パッケージを消す前に行う）
sudo tailscale serve --https=443 off
sudo bash /usr/share/y2-remote/contrib/system/teardown-headless-session.sh "$USER"
sudo bash /usr/share/y2-remote/contrib/system/headless-static-user.sh --restore "$USER"
sudo bash /usr/share/y2-remote/contrib/system/lid-ignore.sh --restore
sudo bash /usr/share/y2-remote/contrib/system/disable-system-rdp.sh --restore
loginctl disable-linger            # ほかに必要なものがなければ
# 3. パッケージを消す（purge は /etc/y2-remote/*.conf も消す）
sudo apt purge y2-remote
# 4. 自分のデータを消す。登録したパスキーと監査ログは元に戻せない
rm -r ~/.config/y2-remote ~/.local/state/y2-remote
rm -rf ~/.config/systemd/user/y2-remote-gateway.service.d ~/.config/systemd/user/y2-remote-helper.service.d
# 5. 証明書の置き場所とグループを消す。パッケージが作り、purge では残る（証明書を置いていなくても行う）
sudo rm -r /etc/y2-remote && sudo groupdel y2-remote-tls
```

端末に保存されたパスキーは残ります。それぞれの端末のパスワードの管理で消します。端末ごとの設定と学習した語は端末のブラウザの中にあるので、
ブラウザで、そのページのデータを消します。
