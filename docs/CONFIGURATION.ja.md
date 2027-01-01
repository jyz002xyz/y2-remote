# 設定と使用方法

[English](CONFIGURATION.md)

初めて使用する場合は、[README の「最初の手順」](../README.ja.md#最初の手順)から始めてください。このドキュメントでは、設定項目、そのほかの構成、アップデートとアンインストールの手順を説明します。
操作に使うスマートフォンやコンピューターを「デバイス」と呼びます。

- `host1.rd.example.net` や `host1.tailnet-example.ts.net` は例です。自分の環境の名前に置き換えてください
- コマンドは、パッケージをインストールした場合の名前で記載しています。ゲートウェイは `y2-remote-gateway`、ヘルパーは `/usr/libexec/y2-remote/helper-linux` です。
  ソースコードからビルドした場合は、それぞれ `./bin/gateway` と `./bin/helper-linux` に読み替えてください

## 1. 設定ファイル

**ゲートウェイの動作中に設定を変更する場合は、ファイルを直接編集せず、`y2-remotectl`（コマンド）または `y2-remote-settings`（設定アプリ）を使用してください。**
値が検証され、変更が監査ログに記録されます。再起動が必要な変更は、確定しないと元の設定に戻ります（[SETTINGS.ja.md](SETTINGS.ja.md)）。

ゲートウェイとヘルパーは、設定を次の順に読み込みます。同じ項目がある場合は、後から読み込んだ値が優先されます。

1. システムの設定：`/etc/y2-remote/gateway.conf` と `/etc/y2-remote/helper.conf`。パッケージは、すべての行をコメントアウトしたサンプルをインストールします
2. ユーザーごとの設定：`~/.config/y2-remote/gateway.conf` と `~/.config/y2-remote/helper.conf`。`$XDG_CONFIG_HOME` を設定している場合は、そのディレクトリの下です
3. コマンドラインのフラグ

これらは Linux での場所です。macOS と Windows では、設定、パスキーの情報、監査ログ、ソケットの既定の場所が異なります（[PLATFORMS.ja.md](PLATFORMS.ja.md) の 3 節）。
どの OS でも、`$XDG_*` を設定した場合は、そのディレクトリが使用されます。

### 書き方

- 1 行に 1 項目ずつ、`キー = 値` の形式で記述します。キーは、フラグの名前から先頭の `-` を除いたものです
- `#` で始まる行と空行は無視されます。値全体を `"…"` で囲むこともできます
- 行の途中の `#` は、コメントの始まりではなく、値の一部として扱われます
- 複数回指定できるキー（`allow-host`）は、1 行に 1 つずつ記述します。このキーでは、後から読み込んだファイルの値が前の値を上書きせず、すべて追加されます
- `-config <パス>` を指定すると、1 と 2 の代わりに、指定したファイルだけを読み込みます。`-config none` を指定すると、設定ファイルを読み込みません（テスト用）

### 起動しない場合と警告が表示される場合

次の場合は起動しません（終了コード 78。ユーザーユニットは再起動を試みません）。

- 不明なキー、無効な値、または `キー = 値` の形式になっていない行がある
- 所有者以外のユーザーが、設定ファイルに書き込める（`chmod go-w` で修正します）
- 設定ファイルの所有者が、root でも自分でもない
- ゲートウェイが使用できない値がある（許可されていない `listen` のアドレス、`rp-id`・`allow-host`・`allow-network` の書き間違い、短すぎる `idle-timeout` など）

Tailscale に接続していない、証明書を読み取れない、`audit-log`・`cred-dir`・`web` の場所を使用できないなど、後で解消する可能性がある場合は、終了コード 1 で終了し、ユーザーユニットが再起動を繰り返します。

どちらの場合も、ログの `refusing to start` または `cannot start` の行で原因を確認してください。`y2-remote-gateway check-config` を使用すると、ゲートウェイを再起動する前に間違いを見つけられます。

異常終了した場合は、ユーザーユニットが、ゲートウェイを 1〜10 秒後に、ヘルパーを 5 秒後に再起動します。10 分以内に 5 回異常終了すると、それ以上は再起動しません（終了コード 78。理由はログに記録されます）。
その場合は、ログで原因を確認してから、`systemctl --user start y2-remote-gateway.service`（ヘルパーの場合は `y2-remote-helper.service`）で起動してください。

- 自分でサービスを停止した場合は、再起動しません
- 5 回目の異常終了の時点で、確定待ちの設定の変更がある場合は、ゲートウェイが変更前の設定に戻して、もう一度起動します。元に戻せない場合は、停止したままになります
- ゲートウェイが再起動した場合は、すべてのデバイスでログインし直す必要があります。ヘルパーだけが再起動した場合は、ログイン中のデバイスで、ログインし直さなくても、画面の共有、入力、クリップボードの共有が再開します。音をオンにしていた場合は、音も再開します
- ホストで共有を停止していた場合は、どちらが再起動しても、デバイスで「再接続」を押すまで共有は再開しません

設定ファイルのあるディレクトリに所有者以外のユーザーが書き込める場合は、起動しますが、ログに「configuration file directory is not private」という警告が記録されます。
umask 002 の環境で `~/.config/y2-remote` を手動で作成した場合などに起こります。`chmod go-w` で修正してください。

設定機能によってゲートウェイがファイルを書き込むときは、ディレクトリのアクセス権を 0700 に変更します（グループとほかのユーザーのアクセス権を削除します）。シンボリックリンクを経由した書き込みは行いません。

読み込んだファイルは、起動時のログの「configuration files」の行で確認できます。

### 起動前の設定の確認

`y2-remote-gateway check-config [フラグ]` は、ゲートウェイと同じ順に設定を読み込み、実際に使用される値を JSON で表示します。

- `tailscale` と記述した項目は、実際のアドレスに変換して表示します。使用する TLS のファイル、ICE のアドレス、許可する Origin、操作がない場合に切断するまでの時間も確認できます
- Windows では、サービスのアカウントが `%ProgramData%\y2-remote\gateway.conf` に書き込めます。`gateway.exe` を自分で実行した場合、`check-config` と `doctor` は、このファイルに記述されたパスのうち、この PC のドライブにあるファイルだけを、リンクをたどらずに開きます。
  また、ゲートウェイはこのファイルを使用して起動しません。サービスを開始するか、`-config` で自分のファイルを指定してください
- `effective.client` は、ログインしたデバイスに渡される値です（キーボードレイアウトと、デバイスの設定の既定値）
- TLS 証明書も読み込んで確認します
- 待ち受けは開始せず、動作中のゲートウェイにも影響しません。終了コードが 0 の場合は、その設定で起動できます。ただし、`audit-log` と `cred-dir` の場所に書き込めるかどうかは確認しません

### ゲートウェイのキー

| キー | 既定値 | 説明 |
|---|---|---|
| `listen` | `127.0.0.1:8443` | 待ち受けるアドレスとポート。指定できるのは、ループバックまたは Tailscale のアドレス範囲の `IP:ポート` だけです。`tailscale:8443` と記述すると、起動時に `tailscale ip -4` で取得したアドレスを使用します。ループバック以外では TLS が必須です。`network:8443` と記述すると、`allow-network` で指定した VPN または LAN で待ち受けます |
| `ice-ip` | `listen` の IP | WebRTC（ICE）で使用する IP アドレス。`tailscale` とも記述できます。`listen = network:…` の場合は、省略するか `network` と記述します |
| `also-listen` | なし | `network` と記述すると、`listen` で指定した Tailscale に加えて、`allow-network` で指定したネットワークでも待ち受けます（[家では LAN、外では Tailscale で使う](#家では-lan外では-tailscale-で使う)）。Linux のみ対応しています。設定ファイルまたはフラグでのみ変更できます |
| `allow-network` | なし | `listen = network:…` または `also-listen = network` で待ち受けるネットワーク。VPN の場合は、アドレス範囲とインターフェースを `10.8.0.0/24 if:wg0` のように記述します（[自分の VPN で使う](#自分の-vpn-で使うwireguard)）。LAN の場合は、`y2-remote-gateway networks` で表示された行を記述します（[自分の LAN で使う](#自分の-lan-で使うwi-fi有線)）。指定できるのは 1 つだけです。Linux のみ対応しています。指定しない場合、待ち受けるのはループバックまたは Tailscale だけです。設定ファイルまたはフラグでのみ変更できます |
| `ice-port` | `8444` | ICE で使用するポート（UDP と TCP） |
| `rp-id` | `localhost` | WebAuthn の RP ID。パスキーは、この名前に関連付けられます |
| `rp-name` | `y2-remote` | パスキーの作成時に表示される、このサービスの名前（WebAuthn の RP の表示名） |
| `allow-host` | なし | 許可するホスト名。待ち受けるアドレスと `localhost` は、指定しなくても許可されます。複数回指定できます。許可する Origin もこの名前から決まり、serve 構成では `https://<名前>`、直接 TLS 構成では `https://<名前>:<ポート>` になります |
| `tls-cert`・`tls-key` | `/etc/y2-remote/tls/fullchain.pem`・`privkey.pem` | TLS の証明書と秘密鍵。ループバック以外で待ち受ける場合は、常に使用されます。ループバックでは、明示的に指定した場合だけ使用されます。ファイルが更新されると、自動的に再読み込みされます |
| `host-layout` | 未設定（`us`） | ホストのキーボードレイアウト（`us`・`jp`）。「キー入力」の欄の文字をキーに変換するときと、文字として送信するキーを判定するときに使用されます。設定しない場合は、helper-linux がホストで検出したレイアウトを使用し、検出できなければ `us` を使用します。設定した値がホストのレイアウトと異なる場合は、警告がログに記録され、デバイスにも表示されます（[ARCHITECTURE.ja.md](ARCHITECTURE.ja.md)「ホストのキー配列」） |
| `helper-trust` | `normal` | `low` は、ヘルパーを別のマシンで動作させ、そのマシンのプログラムにヘルパーを乗っ取られるおそれがある場合に使用します（信頼できないファイルを開くための仮想マシンなど）。ゲートウェイがヘルパーから受け取る情報を制限します。ホストでコピーした文字や画像は、Chrome でも、タップするまでデバイスのクリップボードに入りません。タップした後、短時間（10 秒。大きい画像では、より長い時間）のうちに届かない場合は、中止されます。ファイル名など、ヘルパーが表示を求める文字列は、通知に表示されません。ヘルパーが報告するキーボードレイアウトは使用されないため、`host-layout` の設定が必要です。この設定でも、画面の内容と入力した文字はそのマシンを経由します。そのマシンに知られてはならないパスワードは、入力しないでください。監査ログに記録されるキーと文字列の件数は、この設定でもヘルパーが報告した数です |
| `idle-timeout`・`idle-warn` | `30m`・`1m` | 操作のない接続を切断するまでの時間と、切断の何分前に通知するか。`idle-timeout` に `0` を指定すると、切断されません。最小値は `4s` です。`idle-warn` の上限は `idle-timeout` の半分です |
| `client-low-latency`・`client-cursor-local`・`client-hud-details`・`client-text-method`・`client-language` | `true`・`true`・`false`・`ibus`・`auto` | デバイスごとの設定の既定値。順に、低遅延の再生、ホストのカーソルのデバイス側での描画、HUD の詳細を開いたままにするか、確定した文字列の入力方式、表示言語（`auto`・`en`・`ja`）です。デバイスで変更した項目は、そのデバイスでは変更後の値が優先されます（[SETTINGS.ja.md](SETTINGS.ja.md)） |
| `sound` | `true` | ホストで再生されている音を、デバイスで聞けるようにするか（Linux）。デバイスで音をオンにするまで、音は取得されません（[音](ARCHITECTURE.ja.md#音)）。`helper-trust = low` の場合は、常に無効です |
| `shell`・`shell-when-locked` | `false`・`false` | 試験的な機能（Linux）。`shell` は、許可したパスキーで、ホストのターミナルを開けるようにするか。`shell-when-locked` は、デスクトップがロックされている間や、誰もログインしていないときにも開けるようにするか。サービス `y2-remote-shell.service` も必要です（[TERMINAL.ja.md](TERMINAL.ja.md)）。このサービスのソケットは、`admin.sock` と同じ場所の `shell.sock` です（`shell-socket` で指定） |
| `clipboard-to-host`・`clipboard-to-client` | `text,image,file` | クリップボードで共有する種類。前者はデバイスからホスト、後者はホストからデバイスへの共有です。`text`・`image`・`file` をコンマ区切りで記述します。その方向の共有を無効にするには、`none` と記述します（空の値は指定できません）。デバイス側では、ここで許可した範囲をさらに制限することだけができます（[CLIPBOARD.ja.md](CLIPBOARD.ja.md)） |
| `clipboard-max-text`・`clipboard-max-image`・`clipboard-max-file` | `1MiB`・`32MiB`・`256MiB` | 文字（`1KiB`〜`16MiB`）、画像（`64KiB`〜`256MiB`）、1 つのファイル（`1MiB`〜`4GiB`）のサイズの上限。整数に `B`・`KiB`・`MiB`・`GiB` を付けて記述します。単位を省略した場合はバイトです |
| `clipboard-max-files`・`clipboard-max-total` | `20`・`1GiB` | 1 回で転送できるファイルの数（1〜100）と、合計サイズ（`1MiB`〜`16GiB`）の上限 |
| `clipboard-rate` | `8MiB/s` | クリップボードの内容の転送速度（`256KiB/s`〜`100MiB/s`。`/s` は省略できます） |
| `settings-trial` | `2m` | 再起動が必要な設定を動作中に変更した場合に、確定を待つ時間（3 秒〜30 分）。この時間を過ぎると、元の設定に戻ります |
| `cred-dir` | `~/.config/y2-remote/credentials` | 登録したパスキーの情報の保存場所 |
| `audit-log` | `~/.local/state/y2-remote/audit.log` | 監査ログ。16 MiB に達すると、名前を `audit.log.1` に変更し（以前の `audit.log.1` は上書きされます）、新しいファイルに記録します |
| `web` | `/usr/share/y2-remote/web`（ソースコードからビルドした場合は `web`） | ブラウザに配信するファイルの場所 |
| `socket`・`admin-socket` | `$XDG_RUNTIME_DIR/y2-remote/helper.sock`・`admin.sock` | ヘルパーとの通信（IPC）に使用するソケットと、管理用のソケット |
| `debug` | `false` | デバッグログを出力します（入力の内容は記録されません） |

開発用に、`-dev-selftest` フラグもあります。ブラウザの画面に組み込まれたセルフテスト（URL の `#selftest`）を実行できるようにするもので、実際に使用するゲートウェイには指定しないでください。
コマンドラインでのみ指定できます。設定ファイルに記述すると、ゲートウェイは起動しません。

### ヘルパーのキー

| キー | 既定値 | 説明 |
|---|---|---|
| `capture` | `auto` | 取得する画面。`auto`（物理モニターがない場合は仮想モニター）・`monitor`・`virtual`。ユーザーユニットは `-capture auto` を付けてヘルパーを起動し、そちらが優先されます。変更する場合は、ドロップインで `ExecStart` を上書きします（後述の `own-config.conf` を追加した場合は、`helper.conf` の値が使用されます） |
| `virtual-size` | `1280x720` | 仮想モニターのサイズ。デバイスが自分に合わせたサイズを要求した場合は、そのサイズになります（[画面の大きさ](ARCHITECTURE.ja.md#画面の大きさ)） |
| `monitor` | プライマリモニター | 取得する物理モニターのコネクター名（例：`eDP-1`） |
| `fps`・`bitrate`・`max-width` | `30`・`4000`・`0` | 映像のフレームレート、x264enc の目標ビットレート（kbps）、映像を縮小するときの幅 |
| `encoder` | `auto` | `auto`（VA-API を使用できる場合は VA-API、できない場合は x264enc）・`va`・`x264` |
| `cursor` | `auto` | `auto`（y2-capture を使用できる場合は、デバイス側で描画）・`embedded`（映像の中に描画。y2-capture を使用しないため、音も送信できません） |
| `text-method` | `auto` | 確定した文字列の入力方式。`auto`・`ibus`・`clipboard` |
| `paste-keys` | `ctrl+v` | 文字列の入力にクリップボードを使用する場合の、貼り付けのキー |
| `sound` | `true` | デバイスから要求されたときに、ホストで再生されている音を送信するか。`false` にすると、ゲートウェイからの要求の内容に関係なく拒否します |
| `lock-after-use` | `off` | 最後のデバイスが切断されたときに、ヘッドレスセッションをロックするか。`off`・`headless`（[使い終わったらロックする](#使い終わったらロックする)） |
| `capture-bin`・`gst` | ヘルパーと同じディレクトリの `y2-capture`・`gst-launch-1.0`（`PATH` から検索） | 使用する実行ファイル |
| `socket`・`debug` | | ゲートウェイと同じ |

### 使い終わったらロックする

`lock-after-use = headless` を設定すると、最後のデバイスが切断されてから 1 分後に、ヘルパーがヘッドレスセッションをロックします。ロックは、デバイスからパスワードで解除できます。
ページを再読み込みした場合や、スマートフォンのネットワークが切り替わった場合など、1 分以内にデバイスが再接続したときは、ロックしません。

- デバイスの接続中、または切断されてから 1 分以内にヘルパーを停止または再起動した場合は、すぐにロックします。
  異常終了などでヘルパーがロックせずに終了した場合は、ヘルパーが再び起動するまで、ロックされません。再び起動したヘルパーが、起動から 1 分以内にロックします（デバイスが接続したままの場合を除きます）。
  ロックされていない状態で `socket` を変更した場合は、自分でロックしてください。ヘルパーは、別のソケットで残っていたロックの予定を引き継ぎません
- デバイスの接続中に、ホスト側で共有を停止した場合（トップバーの停止ボタン）も、1 分後にロックします
- ロックが必要な状態で、設定の誤り、または 10 分以内に 5 回の異常終了によってヘルパーが起動しない場合は、終了する前にロックします。
  このときのロックに失敗した場合（GNOME が応答しないなど）は、自分でヘルパーを起動するまで、ロックされません
- **ホストの物理画面のデスクトップは、ロックしません。** GNOME は、物理画面のデスクトップがロックされている間、その画面を共有しないため、ホストの前で解除するまで誰も接続できなくなるからです。
  必要な場合は、自分でロックするか、GNOME の自動ロック（設定 →「プライバシーとセキュリティ」→「画面ロック」）を使用してください。
  ヘルパーが物理画面のデスクトップで動作している場合、この設定は効果がありません。その場合は、ゲートウェイの接続時にログに記録します
- 物理画面のデスクトップとヘッドレスセッションの両方に同じユーザーでログインしている場合は、どちらがロックされるかを確実に判断できないため、どちらもロックしません。
  一方が終了する場合に備えて数回試み、それでも判断できないときは、ヘルパーの次の起動時にもう一度確認します
- GNOME でロックが無効になっている場合は、ロックを数回試みた後、ログにエラーを記録します
- ロックできないことは、デバイスにも表示します。今回の使用後にロックされない場合と、前回の使用後にロックできなかった場合は、接続時に 10 秒間、ページに通知が表示されます。その場合は、使い終わったら自分でロックしてください
- セッションがロックされている間も、ログイン済みのデバイスでは、ホストの音を聞くこと（オンにしている場合）と、画面の大きさを変えること（「このデバイスに合わせる」）ができます

## 2. サービスとしての常駐（ユーザーユニット）

ゲートウェイとヘルパーは、root ではなく、ホストのユーザーの権限で動作します。

```sh
# パッケージをインストールした場合（ユニットは /usr/lib/systemd/user/ にある）
systemctl --user enable --now y2-remote-gateway.service
systemctl --user enable y2-remote-helper.service   # グラフィカルセッションと同時に起動する

# ソースコードを使用する場合（bin/ をビルドし、ユニットを ~/.config/systemd/user/ に置く）
./scripts/install-user-units.sh
```

ログは、`journalctl --user -u y2-remote-gateway -u y2-remote-helper` で確認できます。

**ログアウトしている間もゲートウェイを動作させる**には、`loginctl enable-linger` を実行します。自分のユーザーの設定なので、通常は sudo を必要としません。
polkit の設定によっては、認証を求められることがあります。

**普段使用しているデスクトップを操作する**には、次のドロップインを追加します。ヘルパーは、既定では、GDM のヘッドレスセッションのようにシート（seat）が割り当てられていないセッションでのみ動作し、
ホストの画面（seat0）を共有しないためです。画面を共有している間は、GNOME のトップバーにインジケーターが表示されます。

```sh
mkdir -p ~/.config/systemd/user/y2-remote-helper.service.d
printf '[Service]\nExecCondition=\n' > ~/.config/systemd/user/y2-remote-helper.service.d/seat0.conf
systemctl --user daemon-reload && systemctl --user restart y2-remote-helper.service
```

### ユニットの制限の強化（任意）

どちらのユニットでも、既定で権限を制限しています（`NoNewPrivileges=`、`RestrictAddressFamilies=`、`SystemCallArchitectures=`、`UMask=0077`。
ゲートウェイでは `MemoryDenyWriteExecute=` も）。これらは、どの環境のユーザーユニットでも有効な設定です。

さらに、書き込み可能なファイルも制限できます（`ProtectSystem=strict`、`ProtectHome=read-only`、`PrivateTmp=`）。この制限には、一般ユーザーが使用できるユーザー名前空間が必要です。
ユーザー名前空間を制限しているディストリビューションでは使用できないため、必要な場合にだけドロップインを追加する方式にしています。

**Ubuntu 26.04 の標準の設定では、この制限は効きません。** サービスは制限のない状態で起動し、ログに 1 行（`has no effect on this system`）が記録されるだけです（0.1.0 以前のドロップインをコピーして使用している場合は、この行も記録されません）。ほかの環境では、サービスがステータス 226/NAMESPACE で起動に失敗することがあります。
追加した後は、次の最後のコマンドで、制限が効いていることを必ず確認してください。
`/` がもともと読み取り専用のシステムでは、制限が効いていなくても、この行は記録されず、コマンドの結果も `ro` になります。

次のコマンドは、ソースコードのディレクトリで実行します。パッケージをインストールした場合は、`/usr/share/doc/y2-remote` で実行します。

```sh
mkdir -p ~/Downloads && mkdir -p -m 0700 ~/Downloads/y2-remote   # デバイスから受信したファイルの保存先。ヘルパーの起動前に作成しておく
mkdir -p ~/.config/systemd/user/y2-remote-gateway.service.d ~/.config/systemd/user/y2-remote-helper.service.d
cp deploy/systemd-user/y2-remote-gateway-sandbox.conf ~/.config/systemd/user/y2-remote-gateway.service.d/sandbox.conf
cp deploy/systemd-user/y2-remote-helper-sandbox.conf ~/.config/systemd/user/y2-remote-helper.service.d/sandbox.conf
systemctl --user daemon-reload
systemctl --user restart y2-remote-gateway.service y2-remote-helper.service
systemctl --user status y2-remote-gateway.service y2-remote-helper.service   # 起動に失敗したサービスの sandbox.conf を削除する
for u in gateway helper; do   # ro：制限が効いている。rw：効いていない
  awk -v u=$u '$5 == "/" {print u ": " substr($6, 1, 2)}' /proc/$(systemctl --user show -p MainPID --value y2-remote-$u.service)/mountinfo
done
```

最後のコマンドで `ro` と表示された場合、書き込めるのは次の場所だけです。

- ゲートウェイ：ランタイムディレクトリ、`~/.config/y2-remote`、`~/.local/state/y2-remote`
- ヘルパー：ランタイムディレクトリ、`~/.local/state/y2-remote`、`~/.cache`（GStreamer とドライバーのキャッシュ）、
  `~/Downloads/y2-remote`（デバイスから受信したファイル。ヘルパーの起動時にこのフォルダーがなかった場合は、受信を拒否します）

パッケージをインストールした場合、このドロップインを追加すると、サービスは `config file /etc/y2-remote/… is owned by uid 65534` というエラーで起動しません。
ユーザー名前空間の中では、root が所有するファイルの所有者を確認できないためです。次のコマンドで、自分の設定ファイルだけを読み込むように変更してください。

```sh
mkdir -p -m 700 ~/.config/y2-remote
cp -n /etc/y2-remote/helper.conf /etc/y2-remote/gateway.conf ~/.config/y2-remote/
printf '[Service]\nExecStart=\nExecStart=/usr/libexec/y2-remote/helper-linux -config %%h/.config/y2-remote/helper.conf\n' \
  > ~/.config/systemd/user/y2-remote-helper.service.d/own-config.conf
printf '[Service]\nExecStart=\nExecStart=/usr/bin/y2-remote-gateway -config %%h/.config/y2-remote/gateway.conf\n' \
  > ~/.config/systemd/user/y2-remote-gateway.service.d/own-config.conf
systemctl --user daemon-reload && systemctl --user restart y2-remote-gateway.service y2-remote-helper.service
```

## 3. 構成の選択

| 構成 | 用途 | 証明書 |
|---|---|---|
| ローカル構成 | ホスト自身のブラウザから使用する | 不要 |
| serve 構成 | ほかのデバイスから使用する（標準） | Tailscale の証明書を使用する |
| 直接 TLS 構成 | 自分で用意した証明書を使用する。複数のユーザーが使用するコンピューターをホストにする | 自分で用意する |

### ローカル構成（同じマシンのブラウザから使用。設定は不要）

既定の設定で起動し、`http://localhost:8443/` を開きます。127.0.0.1 ではなく、localhost を指定してください。WebAuthn では名前が必要なためです。

**ほかの人もログインするコンピューターでは、直接 TLS 構成を使用してください。** ループバックのポートは、そのコンピューターのすべてのユーザーが共有します。
ゲートウェイが動作していない間（自分がログインする前や、再起動にかかる約 1 秒の間など）に、別のユーザーが同じポートで待ち受けると、ブラウザはそのユーザーのプログラムに接続します。
ゲートウェイは 127.0.0.1 と ::1 の両方のポートを確保し、systemd はゲートウェイを数秒以内に再起動しますが、この問題を完全に防ぐことはできません。
直接 TLS 構成では、別のユーザーは証明書の秘密鍵を読み取れないため、ブラウザがそのユーザーのプログラムへの接続を拒否します。

`tailscale serve` も同じループバックのポートに転送するため、serve 構成にも同じ制限があります。
別のプログラムが待ち受けている間にデバイスでこのアドレスを開いた場合は、必ずデバイスのブラウザで、このサイトのデータを削除してください。削除するまでは、そのブラウザでログインしたり、登録用の URL を開いたりしないでください。削除しないと、ゲートウェイが再び動作した後も、そのプログラムが残したページが表示されることがあります。すでに行った場合は、次の手順で対処してください。

#### 別のプログラムのページでログインしてしまった場合

登録用の URL をそのページで開いた場合も、登録に失敗した場合を含めて、同じ手順で対処してください。そのプログラムが、画面を見たり、そのページで入力した文字を読み取ったり、入力を送ったり、別のパスキーを登録したりした可能性があります。

1. 手順 4 まで、どのデバイスでもこのアドレスを開かないでください。`tailscale serve` を使用している場合は、オフにします（`tailscale serve --https=443 off`。Linux では `sudo` が必要です）
2. ゲートウェイを再起動し、動作していることを確認します。すべてのセッションが終了し、未使用の登録用 URL も無効になります
3. このアドレスを開いたすべてのデバイスで、このアドレスのタブをすべて閉じてから、サイトのデータを削除します。ページを開いたままにすると、次のログインを利用されるおそれがあります
4. `tailscale serve` を使用している場合は、再びオンにします。自分の管理者のパスキーでログインし、`/admin` を開きます
5. 「（使用中）」と表示されているパスキーは、今ログインに使用したものなので、残します。それ以外で、そのプログラムが待ち受けていた時以降に登録されたパスキーを、すべて削除します。自分の URL で不正に登録されたパスキーには、自分が指定した名前が付きます。名前ではなく、登録日時で判断してください

管理者のパスキーでログインできない場合は、ホストで新しく登録します（`y2-remote-gateway enroll --admin --label <新しい名前>`）。このホストのパスキーが残っているデバイスでは、新しい登録が拒否されることがあります。パスキーのない別のデバイスを使用するか、デバイスに残っている古いパスキーを先に削除してください。

次に、そのページを通して入力したパスワードと貼り付けたパスワードを、すべて変更してください。ホストのアカウントのパスワードと、ホストで使用したサイトやアプリのパスワードが該当します。変更には、このホストではなく、信頼できる別のコンピューターを使用してください。

この手順で、そのプログラムは y2-remote を使用できなくなります。ただし、すでに行われた操作は元に戻りません。ホストに入力を送ることができれば、そのユーザーの権限で何でも実行できます。そのユーザーが管理者の場合（Linux では `sudo` を使用できる場合）や、そのページを通して管理者のパスワードを入力した場合は、コンピューター全体を乗っ取られたおそれがあります。Windows では、管理者権限の確認画面にも入力が届きます。その可能性を否定できない場合は、アカウントまたはコンピューターが乗っ取られたものとして対処してください。`/admin` や監査ログに不審な点がなくても、何も起きなかったとは限りません。

### serve 構成（tailscale serve で TLS を終端する）

証明書を自分で用意しない場合の構成です。ゲートウェイはループバックで待ち受けます。HTTPS は、`tailscale serve` が MagicDNS の名前の証明書を使って終端します。
映像と操作の通信（WebRTC）は、Tailscale のアドレスで直接受信します。

```ini
# ~/.config/y2-remote/gateway.conf
ice-ip = tailscale
rp-id = host1.tailnet-example.ts.net
allow-host = host1.tailnet-example.ts.net
```

- `tailscale serve` の設定には、root または operator の権限が必要です（例：`sudo tailscale serve --bg --https=443 http://127.0.0.1:8443`）。
  **`tailscale funnel` はインターネットに公開する機能なので、使用しないでください**
- 証明書を取得すると、ホストの名前と tailnet の名前が、誰でも閲覧できるログ（Certificate Transparency）に記録され、削除できません。
  初めてページを開くときは、証明書を取得するため、表示されるまでに 1 分ほどかかることがあります
- ログインの失敗回数は、デバイスごとではなく全体で数えます。serve を経由したアクセスは、すべて 127.0.0.1 からのアクセスとして扱われるためです
- 自分だけがログインするコンピューターで使用してください。serve は、ゲートウェイが動作していない間も、ループバックのポートへの転送を続けます（理由は、上のローカル構成と同じです）。
  ゲートウェイを使用しなくなった場合は、serve もオフにしてください（`sudo tailscale serve --https=443 off`）

### 直接 TLS 構成（ゲートウェイが TLS を終端する）

自分で用意した証明書を使用する構成です。自分のドメインに対して公的な認証局が発行した証明書と、自分で運用する認証局が発行した証明書のどちらも使用できます
（[証明書の選び方](../README.ja.md#証明書の選び方)）。

```ini
# /etc/y2-remote/gateway.conf または ~/.config/y2-remote/gateway.conf
listen = tailscale:8443
ice-ip = tailscale
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

**名前**

- ホストの名前を、そのホストの Tailscale のアドレスに解決されるように設定します（公開 DNS または Tailscale の DNS を使用します）
- 複数のホストで同じパスキーを使用する場合は、RP ID を共通の親ドメイン（例：`rd.example.net`）にし、ホストの名前を `<ホスト名>.rd.example.net` にします
- **`allow-host` には、そのホスト自身の名前だけを指定してください。** ほかのホストの名前も指定すると、Origin との関連付けによる保護が機能しなくなります

**証明書**

証明書の発行と更新は、certbot、lego、acme.sh、`tailscale cert` など、ゲートウェイとは別のツールで行います。発行された証明書と秘密鍵を、次の場所に置きます。

| ファイル | 所有者とアクセス権 |
|---|---|
| `/etc/y2-remote/tls/`（パッケージが作成） | `root:y2-remote-tls` 0750。更新ツールが新しいファイルを置けるように、そのツールを実行するユーザーを所有者にすることもできます |
| `fullchain.pem` | 0644 |
| `privkey.pem` | グループは `y2-remote-tls`、0640 |

- ゲートウェイを実行するユーザーを `y2-remote-tls` グループに追加し（`sudo usermod -aG y2-remote-tls <ユーザー名>`）、ログインし直します。
  ソースコードがある場合は、`Y2_RP_ID=rd.example.net ./scripts/check-tls-group.sh` で、証明書を読み取れるかを確認できます
- 証明書を更新するときは、同じディレクトリに一時ファイルを作成し、名前の変更（rename）によって置き換えます。秘密鍵、証明書の順に置き換えてください。ゲートウェイは変更を検出し、自動的に再読み込みします
- 証明書を読み取れない場合、有効期限が切れている場合、または秘密鍵と一致しない場合、ゲートウェイは理由を表示し、起動しません

### 自分の VPN で使う（WireGuard）

Tailscale を使用せず、自分で運用する WireGuard の VPN で待ち受けることもできます。TUN インターフェースを使用するほかの VPN にも対応しています。
上の直接 TLS 構成の設定のうち、`tailscale` と記述した行を次のように変更します。ホストの名前は、VPN の中でのホストのアドレスに解決されるように設定してください。

```ini
listen = network:8443
allow-network = 10.8.0.0/24 if:wg0
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

- **VPN 内のすべてのデバイスが、ログイン画面にアクセスできます。** 自分のデバイスだけが接続する VPN で使用してください。ほかの利用者が同じアドレス範囲にいる可能性のある、事業者の VPN では使用しないでください
- 待ち受けるのは、インターフェースが有効で、種類が WireGuard または TUN であり、指定した範囲内のアドレスがちょうど 1 つある間だけです。2 秒ごとに確認します。
  条件を満たさなくなった場合や、確認できない場合は、待ち受けを停止し、接続を切断します。VPN が復旧すると、自動的に待ち受けを再開します。
  現在の状態は `y2-remotectl status` で確認できます。監査ログには、`network_open` と `network_closed` が記録されます
- 受け付けるのは、そのインターフェースから届いた、範囲内のほかのデバイスからの通信だけです。そのため、ホスト自身のブラウザから、この名前でページを開くことはできません
- VPN が切断されている間、ゲートウェイはポートを確保していません。その間に、ホストのほかのプログラムやユーザーがポートを使用すると、待ち受けができなくなります。
  その場合は、状態が `cannot_listen` になり、監査ログに `listen_conflict` が記録されます。複数のユーザーが使用するホストでは、この設定を使用しないでください
- 指定できる範囲は、プライベートアドレス（10.0.0.0/8、172.16.0.0/12、192.168.0.0/16、100.64.0.0/10、fc00::/7）の中で、IPv4 では /16、IPv6 では /48 までの広さです。この形式では、LAN のインターフェースは指定できません。同じ範囲を使用する別の LAN と区別できないためです
- ホストでファイアウォールを使用している場合は、VPN のインターフェースでのみ、TCP の 8443 と、TCP と UDP の 8444 を許可してください（ufw の場合は `sudo ufw allow in on wg0 to any port 8443 proto tcp`。`8444` も、`proto tcp` と `proto udp` で同様に許可します）

### 自分の LAN で使う（Wi-Fi、有線）

自宅などの LAN で待ち受けることもできます。自宅、職場、店舗では、同じアドレス範囲がよく使用されるため、アドレス範囲だけではネットワークを判別しません。
許可したネットワークであると確認できている間だけ待ち受け、確認できない間は待ち受けません。設定は、上の直接 TLS 構成を基にします。

1. 使用するネットワークに接続した状態で、`y2-remote-gateway networks` を実行します。許可できるネットワークごとに、設定ファイルに記述する行が表示されます

   ```ini
   # Wi-Fi
   allow-network = 192.168.1.0/24 nm:3f0c1f0e-1111-2222-3333-444455556666
   # 有線
   allow-network = 192.168.1.0/24 nm:9a7b5c3d-1111-2222-3333-444455556666 router:02:00:5e:10:00:01
   # 有線（NetworkManager を使用していない場合）
   allow-network = 192.168.1.0/24 if:enp3s0 router:02:00:5e:10:00:01
   ```

2. 表示された行のうち 1 行を、`listen = network:8443` とともに `gateway.conf` に記述します。`rp-id` と `allow-host` は、VPN の場合と同じです。
   ホストの名前は、LAN の中でのホストのアドレスに解決されるように設定します。ホストに常に同じアドレスが割り当てられるように、ルーターを設定してください
3. ホストでファイアウォールを使用している場合は、その範囲からの TCP の 8443 と、TCP と UDP の 8444 を許可します
   （ufw の場合は `sudo ufw allow in on enp3s0 from 192.168.1.0/24 to any port 8443 proto tcp`。`8444` も、`proto tcp` と `proto udp` で同様に許可します）
4. ゲートウェイを再起動します。デバイスから接続できない場合は、ホストで `y2-remote-gateway doctor` を実行してください。設定、ネットワーク、ポート、証明書を確認し、対処方法を表示します。DNS を変更した直後にページが開かない場合は、デバイスに古い DNS の情報が残っている可能性があります。スマートフォンやタブレットでは、機内モードを一度オンにしてからオフにしてください

**LAN を許可する前に、次の点を確認してください。**

- **LAN 内のすべての機器が、ログイン画面にアクセスできます。** 来客のデバイス、家電、乗っ取られた機器も含まれます。来客には、別の Wi-Fi（ゲスト用）を使用してもらってください。
  パスキーがなければ、ログインはできません
- **LAN 内の機器は、接続を妨害することもできます。** LAN の機器どうしが相手を見つける仕組みを妨害されると、接続が切断され、妨害が続く間は接続できません。この方法でログインされることはありません
- **ほかの人がパスワードを知っている Wi-Fi は、許可しないでください。** 店舗やホテルの Wi-Fi、来客にパスワードを教えた Wi-Fi などです。パスワードを知っている人は、
  見分けのつかない偽の Wi-Fi を設置できます。ゲートウェイは、偽の Wi-Fi を区別できません
- 有線では、ルーターの MAC アドレスでネットワークを判別します。これにより、別のネットワークで誤って待ち受けることを防ぎます。ただし、意図的にルーターになりすます攻撃は防げません

ネットワークを判別する条件は次のとおりです。

| | 待ち受ける条件 |
|---|---|
| Wi-Fi | 保存済みのその接続が有効であることを NetworkManager で確認でき、その接続が、全員で同じパスワードを使用する方式（WPA2・WPA3 のパーソナル）であること。パスワードのない Wi-Fi と、ユーザーごとにログインする Wi-Fi（エンタープライズ）は使用できません |
| 有線 | デフォルトルーターが、`router:` に指定した MAC アドレスで応答すること。NetworkManager を使用している場合は、その接続が有効であることも必要です |

- どちらの場合も、そのインターフェースに、範囲内のアドレスがちょうど 1 つあることが必要です。Wi-Fi の行に `router:` を追加することもできます
- VPN の場合と同様に、ホスト自身のブラウザから、この名前でページを開くことはできません。複数のユーザーが使用するホストには適していません
- 接続が変化すると、ゲートウェイは変化を検出して再確認します。変化がない場合も、2 秒ごとに確認します。許可したネットワークであることを確認できなくなると、待ち受けを停止し、接続を切断します。
  コンピューターがスリープから復帰した後は、確認が完了するまで接続を受け付けません
- ケーブルを接続したまま、その先の機器だけが変わった場合（スイッチングハブを別のネットワークに接続した場合など）は、検出までに数秒かかります。
  ルーターが ping に応答しない場合は、最長で約 1 分かかります。その間は、別のネットワークからもログイン画面にアクセスできます。ルーターが一時的に応答しなくなった後や、ゲートウェイの起動後は、待ち受けを開始するまでに同程度の時間がかかることがあります
- 次の環境では使用できません：ルーターのない有線ネットワーク、ブリッジなどの仮想インターフェース、NetworkManager を使用しない Wi-Fi
- 許可できるネットワークは 1 つだけです。自宅と外出先の両方で使用する場合は、VPN を使用するか、LAN と Tailscale を組み合わせてください（次の節を参照）

### 家では LAN、外では Tailscale で使う

Tailscale と、許可したネットワークの両方で、同時に待ち受けることができます（Linux のみ）。自宅にあるデバイスは、Tailscale がオフの状態でも接続できます。
上の直接 TLS 構成の設定に、2 行を追加します。

```ini
listen = tailscale:8443
also-listen = network
# y2-remote-gateway networks で表示された行
allow-network = 192.168.1.0/24 nm:3f0c1f0e-1111-2222-3333-444455556666
rp-id = rd.example.net
allow-host = host1.rd.example.net
```

どちらも同じポートを使用します。Tailscale が停止し、同じアドレスが別のネットワークで使用された場合、ゲートウェイは、10 秒以内か、最初の接続を受けた時点で Tailscale 側の待ち受けを停止します。その接続には応答しません。`ice-ip` は記述しません。許可する前に確認する点と、ファイアウォールの設定は、LAN だけで使用する場合と同じです。

**名前は 1 つのまま変更しないでください。** 現在の証明書とパスキーをそのまま使用でき、ブックマークとログイン状態も、自宅と外出先で共通になります。

- 公開 DNS では、これまでどおり、ホストの名前をホストの Tailscale のアドレスに解決されるようにします
- 自宅の DNS（ルーターなど）でのみ、同じ名前がホストの LAN のアドレスに解決されるようにします。有効期間（TTL）は、60 秒など短い値にします

| デバイス | 接続経路 |
|---|---|
| 自宅で、Tailscale がオフ | LAN |
| 自宅で、Tailscale がオン | 自宅の DNS に問い合わせるデバイスは LAN、Tailscale で設定した DNS サーバーに問い合わせるデバイスは Tailscale。どちらの場合も接続できます |
| 外出先で、Tailscale がオン | Tailscale |
| 自宅の DNS を使用しない（プライベート DNS、DNS over HTTPS、プロバイダーの DNS など） | Tailscale。オフの場合は接続できません |

- 自宅の DNS に名前を追加できない場合は、証明書の対象に含まれる別の名前を LAN のアドレスに解決されるようにし、`allow-host` にその名前の行も追加します。
  使用できるのは、`rp-id` と同じ名前か、その下位の名前だけです。`rp-id` が `rd.example.net` の場合、`host1-lan.rd.example.net` では同じパスキーを使用できます。
  ただし、ブックマーク、ログイン状態、画面の設定は、名前ごとに別々になります。公開 DNS に登録すると、LAN のアドレスを誰でも調べることができます
- `*.rd.example.net` のワイルドカード証明書を使用できるのは、`host1.rd.example.net` のような 1 階層下の名前だけです。`lan.host1.rd.example.net` には使用できません
- **2 つの待ち受けは、互いに影響しません。** LAN を確認できなくなると、LAN 側だけが待ち受けを停止します。Tailscale 側は待ち受けを続け、Tailscale 経由の接続も切断されません。
  Tailscale が動作していない場合も、LAN 側は待ち受けます。Tailscale 側では、Tailscale が動作するまで、数秒ごとに待ち受けを試みます
- Tailscale が追加するファイアウォールのルールは、有効のままにしてください（`--netfilter-mode=on`。Linux での既定値です）。ほかのネットワークから Tailscale のアドレスにアクセスされるのを防ぎます。
  Tailscale のネットワークインターフェースの名前（`tailscale0`）も変更しないでください。`tailscale` で始まらない名前の場合、この構成では Tailscale 側で待ち受けません
- 接続したまま外出すると、接続は切断されます。デバイスで Tailscale が動作していれば、ページが自動的に再接続します。同じ名前を使用している場合は、ログインし直す必要はありません
- 現在の状態は `y2-remotectl status` で、問題の対処方法は `y2-remote-gateway doctor` で確認できます

## 4. パスキーの登録

1. ゲートウェイの動作中に、ホストで登録用の URL を発行します。URL は 1 回だけ使用でき、10 分で無効になります

   ```sh
   y2-remote-gateway enroll --admin --label phone     # 最初のパスキーは管理者として登録する
   y2-remote-gateway enroll --label laptop            # 2 つ目以降（管理者にしない場合）
   ```

2. 表示された `https://…/enroll#token=…` を、登録するデバイスのブラウザで開き、パスキーを作成します
3. 次回からは、`https://<名前>:8443/`（構成に応じた URL）を開き、パスキーでログインします
4. パスキーの一覧表示、ラベルの変更、削除を行うには、管理者のパスキーでログインして `/admin` を開きます

## 5. 操作のない接続を切断するまでの時間の変更

既定では、操作のない状態が 30 分続くと切断されます。切断の 1 分前に通知が表示されます。時間は、`idle-timeout` と `idle-warn` で変更できます。

ゲートウェイの動作中は、次のコマンドを使用すると、再起動せずに変更できます。変更は次の接続から有効になります（[SETTINGS.ja.md](SETTINGS.ja.md)）。

```sh
y2-remotectl config set idle-timeout=2m idle-warn=1m
```

起動する前に値を確認するには、`y2-remote-gateway check-idle -idle-timeout 2m -idle-warn 1m` を実行します。

設定ファイルを編集し、一時的に時間を短くしてテストすることもできます。sudo は必要ありません。再起動すると、接続中のデバイスは切断されます。

```sh
mkdir -p ~/.config/y2-remote
printf 'idle-timeout = 2m\nidle-warn = 1m\n' >> ~/.config/y2-remote/gateway.conf
chmod 0600 ~/.config/y2-remote/gateway.conf
systemctl --user restart y2-remote-gateway.service
journalctl --user -u y2-remote-gateway --since -1min | grep 'idle disconnect'   # setting="disconnect after 2m0s (warn 1m0s before)"（2 分で切断し、その 1 分前に通知する）
```

確認が終わったら、追加した 2 行を削除し、もう一度 `systemctl --user restart y2-remote-gateway.service` を実行します。

## 6. ヘッドレスセッション（任意。システムの設定を変更）

ホストの画面を使用せず、GDM のヘッドレスセッションの中でヘルパーを動作させることができます。手順は、[contrib/system/README.ja.md](../contrib/system/README.ja.md) に記載しています。
パッケージをインストールしただけでは、システムの設定は変更されません。スクリプトの内容を確認し、必要なものだけを root で実行してください。

## 7. ファイルの場所・アップデート・アンインストール

### ファイルの場所

| 場所 | 内容 | `apt remove` | `apt purge` |
|---|---|---|---|
| `/usr/bin/y2-remote-gateway`・`y2-remotectl`・`y2-remote-settings`、`/usr/libexec/y2-remote/`、`/usr/share/y2-remote/`、`/usr/share/doc/y2-remote/`、ユーザーユニット | プログラム | 削除される | 削除される |
| `/usr/share/keyrings/y2-remote.asc`（.deb のみ） | 準備中の apt リポジトリの公開鍵。自分でリポジトリを追加するまで、apt は使用しない | 削除される | 削除される |
| `/etc/y2-remote/gateway.conf`・`helper.conf` | システムの設定 | 残る | 削除される |
| `/etc/y2-remote/tls/`、システムグループ `y2-remote-tls` | TLS の証明書と秘密鍵 | 残る | 残る |
| `~/.config/y2-remote/` | 自分の設定と、登録したパスキー（`credentials/`） | 残る | 残る |
| `~/.local/state/y2-remote/` | 監査ログ、確定待ちの設定の変更、入力の診断情報（「診断を保存」で送信したものだけ） | 残る | 残る |
| `~/.config/systemd/user/y2-remote-*.service.d/` | 自分で追加したドロップイン（2 章） | 残る | 残る |
| `~/Downloads/y2-remote/` | クリップボードの共有で受信したファイル | 残る | 残る |
| `$XDG_RUNTIME_DIR/y2-remote/` | ソケット、異常終了の記録、ロックが必要なことを示す記録（ログアウトすると削除される） | 残る | 残る |

contrib/system のスクリプトは、これ以外の場所も変更します。変更する場所と元に戻す方法は、[contrib/system/README.ja.md](../contrib/system/README.ja.md) に記載しています。

### アップデート

新しいバージョンの .deb パッケージを、このリポジトリの Releases からダウンロードし、最初にインストールしたときと同じように `gh attestation verify` で確認してからインストールします（[インストール](../README.ja.md#インストールパッケージ)）。その後、サービスを再起動します。接続中のデバイスは切断されます。

```sh
systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service y2-remote-shell.service
```

`y2-remote-shell.service` は、[ターミナル](TERMINAL.ja.md)を開くサービスです。使用していない場合は、何も起こりません。tmux を使用したターミナルの中で動作しているものは、再起動後も続きます。

ゲートウェイとヘルパーは自分のユーザーセッションで動作しているため、パッケージをインストールしても、自動では再起動されません。
再起動するまでは、古いゲートウェイが新しい Web ページを配信するため、ホストの画面の代わりに通知が表示されることがあります。

設定の誤りや異常終了の繰り返しで停止していたサービスは、このコマンドでは起動しません。`systemctl --user start` で起動してください。

ユニットファイル全体を `~/.config/systemd/user/` にコピーして使用している場合は、アップデート後もそのコピーが使用されます。`/usr/lib/systemd/user/` の新しいファイルからコピーし直してください。自分で書いたドロップインは、そのままで使用できます。
書き込み可能なファイルを制限する任意のドロップイン（2 つ）を 0.1.0 以前から使用している場合は、両方をコピーし直してください。制限が効いていないことをログに記録するのは、新しいドロップインだけです。
0.1.0-rc.5 以前のユニットでは、サービスが異常終了しても再起動されません。この場合は、ログに `the user unit is from an older version` と記録されます。このドキュメントで 78 と記載している終了コードは、すべて 2 になります。

自分で書いたユニットや変更したユニットを使用する場合は、`RestartPreventExitStatus=78` と `Environment=Y2_REMOTE_NO_RESTART_ON=78` の両方を記述してください。ドロップインで `Environment=` を空にしないでください。
前者だけの場合は、設定に誤りがあるときも、5 回異常終了したときも、サービスは停止せずに再起動を繰り返します。このときも、ログには同じ行が記録され、不足している行も示されます。`daemon-reload` では直らないため、後者の行を追加してください。

### 前のバージョンに戻す

新しいバージョンに問題がある場合は、それまで使用していたバージョンの .deb パッケージをインストールし直すことができます。
パッケージは、そのバージョンの[リリースページ](https://github.com/jyz002xyz/y2-remote/releases)からダウンロードし、最初にインストールしたときと同じ方法で検証してください。

1. `y2-remotectl status` を実行します。確認待ちの設定の変更がある場合は、先に確定する（`y2-remotectl config confirm`）か、元に戻します（`y2-remotectl config revert`）。
   ゲートウェイが動作していない場合は、代わりに `y2-remotectl recover` を実行します。確認待ちの変更があれば元に戻し、なければ何もしません。
   確認待ちのまま進めると、2 で削除した設定を前のバージョンのゲートウェイが後から書き戻し、起動できなくなることがあります
2. 新しいバージョンにしかない設定を、`gateway.conf` と `helper.conf` から削除します（追加された設定は、変更履歴に記載しています）。
   ゲートウェイとヘルパーは、対応していない設定が残っていると起動しません。その設定の名前は、ログに記録されます。
   `lock-after-use` を使用していた場合は、作業が終わったら自分でセッションをロックしてください。0.1.0-rc.4 以前のバージョンは、自動ではロックしません。
   [ターミナル](TERMINAL.ja.md)を使用していた場合は、`systemctl --user disable --now y2-remote-shell.service` と `systemctl --user stop y2-remote-terminal.service` で終了します（0.1.0 以前のバージョンには、この機能がありません）。
   2 つ目のコマンドを実行すると、ターミナルの中で動作しているものも終了します
3. 前のバージョンのパッケージをインストールし、サービスを再起動します。接続中のデバイスは切断されます

   ```sh
   sudo apt install --allow-downgrades ./y2-remote_<バージョン>_amd64.deb
   systemctl --user daemon-reload && systemctl --user try-restart y2-remote-gateway.service y2-remote-helper.service
   ```

2 で削除し忘れた設定があってサービスが起動しない場合は、`journalctl --user -u y2-remote-gateway -u y2-remote-helper` で設定の名前を確認できます。
その設定を削除してから、`systemctl --user start` でサービスを起動してください。`try-restart` は、動作していないサービスには何もしません。

パスキー、そのほかの設定、ヘッドレスセッションは維持されます。戻すのは、1 つ前のバージョンまでにしてください。それより前のバージョンに戻せるかどうかは、確認していません。
前のバージョンには、新しいバージョンで行われた修正が含まれていません。問題が解決したら、再びアップデートしてください。

### アンインストール

上から順に実行します。2 では、パッケージに含まれるスクリプトを使用するため、パッケージを削除する前に実行してください。

```sh
# 1. y2-remote を使用しているユーザーで、サービスを停止する
systemctl --user disable --now y2-remote-gateway.service y2-remote-helper.service y2-remote-shell.service
systemctl --user stop y2-remote-terminal.service   # ターミナルを使用していた場合だけ。中で動作しているものも終了する
# 2. パッケージのインストール以外に行った設定を元に戻す（使用したものだけ）
sudo tailscale serve --https=443 off
sudo bash /usr/share/y2-remote/contrib/system/teardown-headless-session.sh "$USER"
sudo bash /usr/share/y2-remote/contrib/system/headless-static-user.sh --restore "$USER"
sudo bash /usr/share/y2-remote/contrib/system/lid-ignore.sh --restore
sudo bash /usr/share/y2-remote/contrib/system/disable-system-rdp.sh --restore
loginctl disable-linger            # ほかの用途で使用していない場合
# 3. パッケージを削除する（purge では /etc/y2-remote/*.conf も削除される）
sudo apt purge y2-remote
# 4. 自分のデータを削除する。登録したパスキーと監査ログは、元に戻せない
rm -r ~/.config/y2-remote ~/.local/state/y2-remote
rm -rf ~/.config/systemd/user/y2-remote-gateway.service.d ~/.config/systemd/user/y2-remote-helper.service.d ~/.config/systemd/user/y2-remote-shell.service.d
# 5. 証明書用のディレクトリとグループを削除する。パッケージが作成したもので、purge では削除されない（証明書を置いていない場合も実行する）
sudo rm -r /etc/y2-remote && sudo groupdel y2-remote-tls
```

デバイスに保存されたパスキーは、この手順では削除されません。各デバイスのパスワード管理機能で削除してください。
デバイスごとの設定と学習した単語は、デバイスのブラウザに保存されています。ブラウザで、このページのデータを削除してください。
