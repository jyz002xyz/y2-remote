# サーバーの設定の変更（y2-remotectl と y2-remote-settings）

[English](SETTINGS.md)

ゲートウェイの設定を、起動したまま CLI（`y2-remotectl`）と GUI（`y2-remote-settings`）で読み書きする仕組みです。
設定ファイルの書き方そのものは [CONFIGURATION.ja.md](CONFIGURATION.ja.md) にあります。

## 1. 考え方

- 設定は **サーバーの設定** と **端末ごとの設定** に分けます
  - サーバーの設定：待ち受け、ICE、無操作の切断、キー配列、RP ID と許可する Host、証明書のパスなど。ゲートウェイが使う
  - 端末ごとの設定：カーソルの描き方、低遅延、HUD の詳細、確定文字列の入れ方。サーバーでは **既定値** だけを決め、
    端末で変えたものはその端末の中だけで優先します（端末の保存領域 localStorage。確定文字列の入れ方は、これまでどおり接続の間だけ）
- CLI と GUI は設定ファイルを直接書きません。ゲートウェイの **管理用ソケット**（`$XDG_RUNTIME_DIR/y2-remote/admin.sock`、
  0600、接続の相手の UID を確かめる）を通して読み書きします。値の検証、ファイルへの書き込み、監査ログへの記録、反映の処理は、
  ゲートウェイの 1 か所（`gateway/internal/settings`）にまとめます
- 安全の規則は起動のときと同じです（ループバック以外で TLS なしの待ち受けを拒否する、など）。それに加えて、変更では
  1024 未満のポート、ほかのプログラムが使っているポート、待ち受けと ICE の同じポートを受け付けません
- 再起動が要る設定は、確かめてから再起動し、**確定がなければ元に戻します**（4 章）

## 2. 設定の項目

「反映」の **即時** は、ゲートウェイを動かしたまま次の接続（無操作の切断は次の確認）から効きます。**再起動** は、ゲートウェイを起動し直し、
確定を待ちます（4 章）。

### サーバーの設定

| 項目 | 型 | 既定値 | 範囲・規則 | 反映 |
|---|---|---|---|---|
| `listen` | `IP:ポート` | `127.0.0.1:8443` | IP はループバック（127.0.0.1、::1）か Tailscale のアドレス帯、または `tailscale`（起動時に `tailscale ip -4`）。ポートは 1024〜65535。ループバック以外は TLS が必須（証明書が読めること） | 再起動 |
| `ice-ip` | IP か `tailscale` か空 | 空（`listen` の IP） | ループバックか Tailscale のアドレス帯 | 再起動 |
| `ice-port` | 整数 | `8444` | 1024〜65535。`listen` のポートと別。UDP と TCP の両方が空いていること | 再起動 |
| `rp-id` | DNS 名 | `localhost` | 許可 Origin のホストと同じかその親ドメイン。**変えると、それまでのパスキーは使えません**（資格情報は RP ID ごと） | 再起動 |
| `rp-name` | 文字列 | `y2-remote` | 1〜64 文字、制御文字なし | 再起動 |
| `allow-host` | DNS 名の並び | なし | 小文字の FQDN（ポート・IP・ワイルドカード不可）、16 個まで | 再起動 |
| `tls-cert`・`tls-key` | 絶対パス | `/etc/y2-remote/tls/fullchain.pem`・`privkey.pem` | TLS で待ち受けるとき、読めて組が合い期限内であること | 再起動 |
| `idle-timeout` | 時間 | `30m` | `0`（切らない）か `4s`〜`24h` | 即時 |
| `idle-warn` | 時間 | `1m` | 0 より長く `idle-timeout` より短い（半分より長ければ半分にする） | 即時 |
| `host-layout` | `us`・`jp` | `us`（未設定なら、ホストで見つけた配列が us か jp ならそれを使う） | ― | 即時 |
| `clipboard-to-host`・`clipboard-to-client` | 種類 | `text,image,file` | `text`・`image`・`file` をコンマで区切る（順は問わず、重複なし。この順で保存）か、`none`（止める）。空の値は受け付けない | 即時（つないでいるクライアントにもすぐに効く。許されなくなった種類の転送は中断する） |
| `clipboard-max-text` | 大きさ | `1MiB` | `1KiB`〜`16MiB` | 即時（すぐに効く） |
| `clipboard-max-image` | 大きさ | `32MiB` | `64KiB`〜`256MiB` | 即時（すぐに効く） |
| `clipboard-max-file` | 大きさ | `256MiB` | `1MiB`〜`4GiB` | 即時（すぐに効く） |
| `clipboard-max-files` | 整数 | `20` | 1〜100 | 即時（すぐに効く） |
| `clipboard-max-total` | 大きさ | `1GiB` | `1MiB`〜`16GiB` | 即時（すぐに効く） |
| `clipboard-rate` | 速さ | `8MiB/s` | `256KiB/s`〜`100MiB/s` | 即時（すぐに効く） |

大きさは、整数と単位 `B`・`KiB`・`MiB`・`GiB` で書きます（単位なしはバイト。小数は使えません）。割り切れるいちばん大きい単位で
保存します（`1048576` → `1MiB`）。速さは 1 秒あたりの大きさで、`/s` は書いても省いてもよく、`/s` つきで保存します。
例：`y2-remotectl config set clipboard-to-client=none clipboard-max-file=1GiB`。
クリップボードの設定は、サーバーが許す範囲です。端末の側では自分のためにさらに絞ることだけができ、広げることはできません
（[CLIPBOARD.ja.md](CLIPBOARD.ja.md) 6 章）。

### 端末の既定値

| 項目 | 型 | 既定値 | 内容 |
|---|---|---|---|
| `client-low-latency` | 真偽 | `true` | 低遅延の再生 |
| `client-cursor-local` | 真偽 | `true` | ホストのカーソルを手元で描く |
| `client-hud-details` | 真偽 | `false` | HUD のパネル（HUD の帯の「…」で開く）を開いておく |
| `client-text-method` | `ibus`・`clipboard` | `ibus` | 確定文字列の入れ方（接続のたびにこれに戻す） |
| `client-language` | `auto`・`en`・`ja` | `auto` | ブラウザのクライアントの表示の言語（`auto` はブラウザの言語に従う。日本語なら日本語、それ以外は英語） |

端末の既定値はすべて即時です。クライアントは `/api/session`（ログインした後だけ）で受け取り、端末で変えていない項目に使います。

### 変更できない項目

`web`・`socket`・`admin-socket`・`cred-dir`・`audit-log`・`debug` は、管理用ソケットからは変えられません（設定ファイルかフラグで変える）。
また、コマンドラインのフラグで指定した項目は、ファイルを書いても効かないので変更を断ります（`config list` では「コマンドライン」と表示）。

### 書き込む先

- 既定の起動では、利用者ごとの設定ファイル `~/.config/y2-remote/gateway.conf` に書きます。`/etc/y2-remote/gateway.conf` の値は、
  利用者ごとの設定で上書きします（`/etc` は書きません）
- `-config <パス>` で起動したときはそのファイル、`-config none` のときは変更を断ります
- 書き換えるのは変えた項目の行だけです。コメントやほかの行は残します。一時ファイルに書いてから rename で置き換えます（0600）
- 「既定に戻す」（`config unset`）は、その項目の行を消します（`/etc` に値があれば、それが使われます）

## 3. 管理用ソケットのメッセージ

1 行の JSON の要求に、1 行の JSON の応答を返します（4 KiB まで。未知のフィールドは拒否）。
要求の `by` は、記録のための呼び出し元の名前です（`y2-remotectl`・`y2-remote-settings`。英小文字・数字・`-` の 32 文字まで）。

| `cmd` | 要求のフィールド | 応答 |
|---|---|---|
| `status` | ― | `status`：版、PID、起動時刻、待ち受けの URL、接続中のクライアントの数、ヘルパーの接続、設定ファイルと書けるか、`trial`（確定待ちの状態）、`last`（最後の確定・取り消しの結果） |
| `config_get` | ― | `items`：項目ごとに `key`・`kind`（`server`・`client`）・`type`・`value`・`default`・`source`（`default`・`system`・`user`・`file`・`command-line`）・`restart`・`locked`・`choices`・`min`・`max` |
| `config_validate` | `changes` | `result`：`ok`、`errors`（項目と理由）、`warnings`、`restart`（再起動が要るか）、`changes`（項目と変更前後の値） |
| `config_set` | `changes`、`restart_ok` | 検証して書く。再起動が要るのに `restart_ok` が偽なら、書かずに `code: restart_required` を返す。再起動が要るときは、応答を返してから再起動する |
| `config_confirm` | ― | 確定待ちを確定する（確定待ちでなければ `code: no_trial`） |
| `config_revert` | ― | 確定待ちを取り消して元の設定に戻し、再起動する |
| `enroll` | `admin`、`label` | （従来どおり）登録トークン |

`changes` は `[{"key":"ice-port","value":"8450"}, {"key":"allow-host","value":"a.example.net,b.example.net"}, {"key":"idle-warn","reset":true}]`
の形です（値は文字列。並びの項目はカンマ区切り。`reset` は既定に戻す）。誤りの応答は `error`（理由の文）と `code`
（`invalid`・`restart_required`・`busy`・`no_trial`・`not_writable`・`locked`）です。

例：

```json
{"cmd":"config_set","by":"y2-remotectl","restart_ok":true,"changes":[{"key":"listen","value":"127.0.0.1:8450"}]}
{"result":{"ok":true,"restart":true,"changes":[{"key":"listen","old":"127.0.0.1:8443","new":"127.0.0.1:8450"}],"trial_seconds":120}}
```

## 4. 確定がなければ元に戻す仕組み

```
            config_set（再起動が要る・確認済み）
  [通常] ─────────────────────────────────▶ [適用中]
    ▲   設定ファイルを書き、元の内容を保存してから再起動      │
    │                                                        │ 新しい設定で起動
    │              起動できない（検証・待ち受け・証明書など）  ├──────────────────▶ 元に戻して再起動 ─▶ [通常]
    │                                                        │ 待ち受けを始めた
    │                                                        ▼
    │   確定（CLI・GUI・新しい設定でログインしたクライアント）  [確定待ち]（既定 2 分）
    ├─────────────────────────────────────────────────────── │
    │                                                        │ 取り消し、または時間切れ
    └──────────────── 元に戻して再起動 ◀────────────────────┘
```

- 確定待ちの状態は `$XDG_STATE_HOME/y2-remote/settings-pending.json`（0600）に、元の設定ファイルの内容、変えた項目、期限とともに
  残します。ゲートウェイが途中で落ちても、起動し直したときに続きから扱います（期限を過ぎていれば、起動の前に元に戻す）
- 状態のファイルは、書き込む先の設定ファイルのパスと組にします。別の設定ファイル（`-config` の試験用の起動など）で起動した
  ゲートウェイは、ほかの確定待ちに触れません
- 確定待ちの間は、ほかの変更を断ります（`code: busy`）。先に確定か取り消しをします
- 確定待ちの時間は `-settings-trial`（既定 `2m`、3 秒〜30 分）で変えられます
- 最後の結果（確定・取り消しとその理由）は `settings-last.json` に残し、`status` の `last` で見られます

### 再起動の方法

- ゲートウェイは、接続中のセッションを閉じ（クライアントには「ゲートウェイを停止します」と出る）、監査ログを書き終えてから、
  **同じプロセスのまま自分を実行し直します**（execve）。PID が変わらないので、systemd のユーザーユニットは動いたままで、
  `RestartSec` の待ちもありません。sudo も `systemctl` も要りません
- 実行し直せなかったとき（実行ファイルが消えたなど）は、終了コード 75 で終わります。ユーザーユニットの `Restart=always` が起動し直します
- 待ち受けのポートを変えても、許可 Origin は新しいポートから決め直します（`https://<名前>:<ポート>`・`http://localhost:<ポート>`）。
  パスキーは RP ID に結び付いているので、RP ID を変えない限り登録し直しは要りません

### 手で元に戻す手順

ゲートウェイが動いていれば `y2-remotectl config revert` です。動かないときは：

```sh
systemctl --user stop y2-remote-gateway.service
cat ~/.local/state/y2-remote/settings-pending.json   # backup に元の設定ファイルの内容がある
y2-remotectl recover                                  # backup を設定ファイルに書き戻し、状態のファイルを消す（ゲートウェイは不要）
systemctl --user start y2-remote-gateway.service
```

## 5. 監査ログ

| イベント | 内容 |
|---|---|
| `settings_change` | `by`、`restart`、`changes`（項目名と変更前後の値） |
| `settings_trial` | 新しい設定で待ち受けを始めた。`deadline` |
| `settings_confirm` | `by`（`y2-remotectl`・`y2-remote-settings`・`client`） |
| `settings_revert` | `reason`（`request`・`timeout`・`start_failed`）、`by`、`error`（起動できなかった理由） |

秘密を含む項目には、値を残さない印があります（今の項目には秘密を含むものはありません。証明書と鍵は**パス**だけを扱います）。

## 6. CLI（y2-remotectl）

```
y2-remotectl status [--json]
y2-remotectl config list [--json]
y2-remotectl config get <項目> [--json]
y2-remotectl config set <項目>=<値> … [--yes] [--json]
y2-remotectl config unset <項目> … [--yes] [--json]
y2-remotectl config confirm
y2-remotectl config revert [--yes]
y2-remotectl recover                 # ゲートウェイが動いていないときに、確定待ちの前の設定ファイルに戻す
```

- 再起動が要る変更では、接続中の端末が切れること、確定しないと元に戻ることを表示し、確認を求めます（`--yes` で省く。端末でないときは `--yes` が必須）
- 再起動の後は、新しい設定で起動したか（起動できず元に戻ったか）を待って表示します
- `--admin-socket` で管理用ソケットを指定できます（試験用）
- 表示は環境の言語（GUI と同じ決め方）に従って英語か日本語で出します。`--json` の出力は言語によらず同じです。翻訳は `gateway/cmd/y2-remotectl/messages_ja.go` にあります

終了コード：0 成功、1 失敗、2 使い方・値の誤り、3 ゲートウェイに接続できない、4 確認で取りやめた。

## 7. GUI（y2-remote-settings）

- Python と GTK4（libadwaita）の別のアプリです（ゲートウェイとヘルパーに cgo を持ち込まない）。管理用ソケットに、CLI と同じメッセージで話します
  （接続の相手の UID も確かめる）
- 「接続」「認証と証明書」「セッション」「端末の既定値」「クリップボード」のページで、サーバーの設定と端末の既定値をまとめて編集し、「適用」で検証してから送ります
- 再起動が要る変更は確認のダイアログを出し、再起動の後は、確定までの残り時間と「この設定を残す」「元に戻す」を出します
- ゲートウェイが動いていないときは、その旨と起動の方法（`systemctl --user start y2-remote-gateway.service`）を出します
- アプリの一覧から起動できるよう、`io.github.jyz002xyz.Y2RemoteSettings.desktop` を入れます
- 表示の言語は環境に従います（gettext と同じく `LANGUAGE`・`LC_ALL`・`LC_MESSAGES`・`LANG`）。日本語のロケールなら日本語、それ以外は英語です。
  翻訳は gettext（`settings-gui/po/ja.po`。入れた後は `/usr/share/locale/ja/LC_MESSAGES/y2-remote-settings.mo`）で、翻訳のない文言は英語で出します

## 8. クライアント

- ログインの後の `/api/session` で `client_defaults` を受け取り、端末に保存していない項目に使います
- 表示の言語：端末で選んだもの（HUD のパネルの「設定」のタブの「言語」。端末ごとに保存）、サーバーの既定値 `client-language`、ブラウザの言語（日本語なら日本語、
  それ以外は英語）の順に決めます。セッションのないログインの画面は、端末で選んだものかブラウザの言語に従います。翻訳は `web/i18n/ja.js` にあり、
  翻訳のない文言と、値を含むゲートウェイの知らせは英語で出します
- 確定待ちの間に新しい設定で**管理者のパスキー**でログインしたクライアントには、`settings_trial`（期限と残り時間）を渡し、
  「この設定を残す」「元に戻す」の帯を出します。押すと `POST /api/settings/confirm`・`/api/settings/revert`
  （管理者のパスキーでのログイン、Origin の完全一致、JSON が必要）を送ります。管理者でない端末には帯を出さず、API も断ります（403）
- ノートの形：画面が上と下の 2 つに分かれているときは、上に映像を、下に HUD の帯・クライアントの自前のキーボード・トラックパッドを出します。
  ブラウザが上下に並ぶ 2 つの表示の区画を知らせたとき（折った二画面の端末。Viewport Segments API で、ブラウザによっては機能のフラグが要る）に
  自動で入るほか、「設定」のタブの「ノートの形」でも入れられます（端末ごとに保存。「映像の割合」で映像の高さの割合を選ぶ）
  - キーボードは、ホストの OS とキーの配列（us・jp）に合わせます。ファンクションキーと入力の切り替えのキーもあります。キーは指を離したときに送り、
    Backspace・矢印などは押し続けると繰り返します。修飾キーはキーの列と同じ扱いです（1 回のタップで次の 1 回だけ、2 回で固定、長押しで修飾キーだけ）。
    ⌨ のキーで端末のソフトウェアキーボードに切り替えます（端末の IME で日本語などを入れるため）。そのキーボードを閉じると元の形に戻ります
  - トラックパッドは、指を滑らせた量だけポインタを動かします。1 本：タップで左クリック、タップの後にもう一度触れて滑らせるとドラッグ。
    2 本：タップで右クリック、滑らせるとスクロール。3 本：滑らせるとドラッグ、タップで中クリック。4 本：左・右・上へ払うと、ホストの
    デスクトップの切り替えやウィンドウの一覧のショートカット。キーボードに 3 本の指がほぼ同時に触れたときは、打鍵ではなくトラックパッドの操作になります
- 画面の版：`/api/session` で、ゲートウェイが配る web のファイルの中身から作った短い指紋 `web_version` を渡します（起動のときにも
  `web files ... web_version=` としてログに出します）。「状態」のタブの「ページ」に、ページを読み込んだときの版を出します。つなぎ直しでは
  ページを読み込み直さないので、つなぎ直すたびに版を聞き直し、サーバーのファイルが変わっていたら、両方の版を出して、読み込み直しを促す知らせを出します
- 入力の診断：「状態」のタブの「診断を控える」で、直近 20 件のキーと入力の出来事をゲートウェイに送ります（`POST /api/diag`）。ゲートウェイは
  監査ログと同じ場所の `diag.jsonl` に控えます（最大 30 回分・256 KiB、古いものから消す。Linux と macOS では 0600、Windows ではゲートウェイの
  アカウント・SYSTEM・管理者だけが読める）。控えるもの：出来事の種類、`code`、名前のあるキー（Shift、Process）だけの key、IME の印、入力の種類、
  出来事が運んだ文字の数、クライアントがどう扱ったか、ページとサーバーの web の版。控えないもの：打った文字、挿入された文字列、クリップボードの中身。
  鍵入力の欄と secure の場面の出来事は、種類だけを控えます
- 端末に保存する値（localStorage）は Origin ごとです。待ち受けのポートを変えると、新しい URL では端末の値がないので、サーバーの既定値を使います
- セッションの Cookie はポートで分かれませんが、セッションはゲートウェイの再起動で消えるので、新しい URL ではパスキーでログインし直します
  （パスキーは RP ID に結び付くので、RP ID を変えなければ登録し直す必要はありません）

## 9. 試験

- 手で試すとき：`./scripts/try-settings-gui.sh` が、一時のディレクトリと一時のゲートウェイ（ループバックだけ、ポート 18800。常駐のものとは
  ソケットも設定ファイルも別）を作って GUI を開き、CLI のコマンドを表示します。GUI を閉じるか Ctrl+C で片付けます。
  画面のない環境では `--no-gui` で GUI の直前まで動きます（試験は `scripts/test-try-settings-gui.sh`）

- 単体試験：`gateway/internal/settings`（検証、書き込み、確定・取り消し・期限・起動の失敗、起動の前の状態の扱い、監査ログ）、
  `gateway/internal/admin`（要求と応答）、`gateway/internal/server`（確定・取り消しの API、即時の反映）、`ipc/conffile`（行の書き換え）、
  `settings-gui/tests`（GUI の GTK に依存しない部分）
- `scripts/test-settings.sh`：一時ディレクトリと別のポート・ソケットでゲートウェイを起動し、`y2-remotectl` で変更・断る変更・
  ポートの変更と確定・期限で戻る・取り消し・起動できないときにすぐ戻る・`recover`・監査ログを確かめます。
  `gtk4-broadwayd` があれば、GUI の画面も操作します（画面に表示しない broadway の上で）
- `scripts/test-settings-chrome.sh`：ヘッドレス Chrome で、ポートを変えた後に新しい URL で登録し直さずにログインでき、
  端末の既定値を使い、帯の「この設定を残す」で確定できることを確かめます
