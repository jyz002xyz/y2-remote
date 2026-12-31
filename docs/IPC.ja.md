# IPC プロトコル仕様 v1

[English](IPC.md)

ゲートウェイとヘルパーの間の通信方式を定めます。OS には依存しません。
実装は共有モジュール `ipc/`（Go）にあり、ゲートウェイ・モックヘルパー・helper-linux で使用します。
macOS のヘルパー（開発中、未公開）は、この仕様を Swift で別に実装しています。

v0 からの変更点は [7 章](#7-v0-との差分) にまとめています。v0 と v1 には互換性がなく、ハンドシェイクで切断されます。

## 1. トランスポート

| 項目 | 内容 |
|---|---|
| 種類 | Unix ドメインソケット（SOCK_STREAM） |
| パス | `$XDG_RUNTIME_DIR/y2-remote/helper.sock`。`XDG_RUNTIME_DIR` が未設定の場合は `~/.y2-remote/helper.sock` |
| ディレクトリ | パーミッションは 0700。自分の所有でない場合はエラーになります。シンボリックリンクは使用できません。パーミッションが緩い場合は 0700 に修正します |
| ソケット | パーミッションは 0600（umask 0177 で作成し、作成後に chmod もします） |
| 待ち受け | ヘルパーが listen し、ゲートウェイが connect します |
| 既存のソケット | 応答がある場合は「別のプロセスが動作中」としてエラーにします。応答がない場合は古いソケットとみなして削除します。ソケット以外のファイルは削除しません |
| 接続数 | ヘルパーが同時に受け付けるゲートウェイは 1 つです。2 つ目の接続は閉じます |

### 接続相手の UID の検証

接続の直後に、双方が相手のプロセスの UID を検証し、自分の UID と異なる場合は切断します。cgo は使用せず、`golang.org/x/sys/unix` で実装します。

- Linux：`getsockopt(SOL_SOCKET, SO_PEERCRED)`（`unix.GetsockoptUcred`）
- macOS：`getsockopt(SOL_LOCAL, LOCAL_PEERCRED)`（`unix.GetsockoptXucred`。`getpeereid(3)` と同じ情報源）

ゲートウェイの管理用ソケット（`admin.sock`、`gateway enroll` が使用）も、場所・パーミッション・UID の検証について同じ規則に従います。プロトコルは IPC とは別です（1 行の JSON の要求と応答）。

## 2. フレーミング

```
+----------------+--------+------------------+
| length (4, BE) | type(1)| payload (length-1)|
+----------------+--------+------------------+
```

- `length` は **type の 1 バイトと payload を合わせた長さ**で、符号なし 32 ビットのビッグエンディアンです。
- `length` が 0 の場合、または `MaxFrameLength = 8 MiB（8,388,608）` を超える場合は、payload を読み取る前に直ちに切断します。
- 未知の `type` の場合も、payload を読み取る前に直ちに切断します。
- helper が CONTROL を毎秒 200 件より多く送信し続けると、ゲートウェイは切断します（一時的な集中は 1000 件まで許可します）。
- フレームの途中で EOF になった場合（ヘッダーの途中または payload の途中）はエラーとして切断します。フレームの境界での EOF だけを正常終了とみなします。
- **不正な type・長さ・内容・通し番号は、ログに記録してから切断します。** 不正なメッセージを読み飛ばして続行することはありません。
- 1 フレームの書き込みは 2 秒以内に終わらなければなりません。超えた場合は書き込み側が接続を閉じます（途中まで書き込んだフレームでストリームが壊れるため）。

## 3. ハンドシェイク

1. 接続すると、双方が最初のメッセージとして `HELLO` を送信します（相手の HELLO を待たずに送信します）。
2. 最初に受信したメッセージが `HELLO` でない場合は切断します。
3. `version` が自分のバージョンと異なる場合は切断します（v1 では `1`。v0 の相手とは接続しません）。
4. `role` が自分と同じ場合は切断します（gateway どうし、helper どうしは接続できません）。
5. 2 回目以降の `HELLO` は不正なメッセージとして切断します。
6. ハンドシェイクのタイムアウトは 3 秒です。
7. gateway は、切断の後に再接続します。失敗するたびに次までの待ち時間を 200 ms から倍にします：helper に接続できない間は 2 秒まで、
   ハンドシェイクの失敗と、ハンドシェイクから 10 秒以内に終了した接続の後は 30 秒まで（接続は受け付けられるが、その先に
   動作している helper がない場合。例：helper が動作していないコンピューターへの、ソケットで起動する ssh）。接続が 10 秒続くと、連続した失敗は
   終了したとみなします。ログには、連続した失敗の最初の 1 回だけを本来のレベルで記録し、失敗の終了を 1 回記録します。

## 4. メッセージ種別

| type | 名前 | 送信者 | 通し番号 | payload |
|---|---|---|---|---|
| 0x01 | HELLO | 双方 | なし | JSON |
| 0x02 | VIDEO_FRAME | helper | なし | バイナリ |
| 0x03 | MOTION | gateway | なし | バイナリ 8 バイト |
| 0x04 | KEY | gateway | **あり** | バイナリ |
| 0x05 | TEXT | gateway | **あり** | バイナリ（通し番号 + UTF-8） |
| 0x06 | CONTROL | 双方（種別ごとに方向が決まっています） | なし | JSON |
| 0x07 | BUTTON | gateway | **あり** | バイナリ 17 バイト |
| 0x08 | WHEEL | gateway | **あり** | バイナリ 20 バイト |
| 0x09 | CURSOR_SHAPE | helper | なし | バイナリ（20 バイト + PNG）。2026-12-15 追加 |
| 0x0A | CURSOR_STATE | helper | なし | バイナリ 13 バイト。2026-12-15 追加 |
| 0x0B | CLIP_CONTROL | 双方（種別ごとに方向が決まっています） | なし | JSON。2026-12-19 追加（9.1 節） |
| 0x0C | CLIP_DATA | 双方 | なし | バイナリ（14 バイト＋1〜16384 バイト）。2026-12-19 追加（9.1 節） |
| 0x0D | AUDIO_FRAME | helper | なし | バイナリ（8 バイト＋1〜1276 バイト）。2026-12-27 追加（9.5 節） |

受信側は送信者の役割を確認します。その役割では送信できない種別を受信した場合は切断します。例：ヘルパーから KEY が届いた、ゲートウェイから VIDEO_FRAME が届いた、など。

JSON の payload はすべて厳格に解釈します。具体的には、UTF-8 として正しいこと、未知のフィールドがないこと、JSON 値の後ろに余分なデータがないことが必要です。

座標（x, y）は float32 BE で、映像に対する正規化座標です（左上が 0, 0、右下が 1, 1）。NaN と 0..1 の範囲外は不正とします。

### 4.1 HELLO（0x01）

```json
{"version":1,"role":"helper","platform":"mock","capabilities":["text_input","input_echo"]}
```

| フィールド | 型 | 説明 |
|---|---|---|
| version | int（必須） | プロトコルバージョン。v1 では `1` |
| role | string | `gateway` または `helper` |
| platform | string | helper の場合は必須で `macos` / `windows` / `linux-wayland` / `linux-x11` / `mock` のいずれか。gateway の場合は空 |
| capabilities | string[] | 最大 32 個。各要素は `[a-z0-9_]{1,32}`。未知の capability は受け付けて無視します |
| host_layout | string（省略可） | helper だけ（2026-12-19 追加）。helper が検出したホストのキー配列：`us`、`jp`、ほかの xkb の名前（`gb`、`us+dvorak` など）。不明な場合は省略します。印字可能な ASCII で 64 バイトまで。ゲートウェイは `host-layout` が設定されていない場合に使用します（docs/CONFIGURATION.ja.md） |
| host_layout_from | string（省略可） | helper だけ。`host_layout` をどこから検出したか（ログ用。例：`mru-sources ibus:anthy -> sources xkb:jp`）。印字可能な ASCII で 200 バイトまで |

既知の capability：`window_capture`（ウィンドウ単位の取得。予約、未実装）、`text_input`（TEXT を注入できる）、`clipboard`（2026-12-19 追加。クリップボードの共有。9.1 節）、`clipboard_files`（2026-12-20 追加。ファイルも。9.1 節）、`input_echo`（受信した入力を CONTROL の input_echo で返す。モック用）、`capture_on_demand`（2026-12-15 追加。後述）、`text_method_select`（2026-12-15 追加。後述）、`cursor_metadata`（2026-12-15 追加。ホストのカーソルを CURSOR_SHAPE・CURSOR_STATE で送信する。4.9・4.10 節）、`secure_input`・`input_counts`（2026-12-19 追加。9.2 節）、`capture_recreate`（2026-12-19 追加。9.3 節）、`secure_desktop`（2026-12-19 追加。9.4 節）、`no_picture`（ゲートウェイが宣言する。2026-12-28 追加。9.4 節）、`no_lock`（ゲートウェイが宣言する。2026-12-31 追加。9.4 節）、`sound`（2026-12-27 追加。9.5 節）、`fit_screen`（2026-12-28 追加。9.6 節）、`text_field`（2026-12-28 追加。9.7 節）。

`capture_on_demand`：ヘルパーは、接続しただけでは画面の取得と入力の注入を開始しません。CONTROL の `capture_start` を受信すると開始し、`capture_stop`（または切断）で停止します。ゲートウェイは、認証済みのクライアント（画面共有の WebSocket）が 1 つ以上になったときに `capture_start` を、0 になったときに `capture_stop` を送信します。ヘルパーが再接続したときは、クライアントがいれば `capture_start` を送信し直します。画面を取得していない間にヘルパーが受信した入力は破棄します。この capability を宣言しないヘルパー（モックなど）には送信せず、従来どおり接続中は常に映像を受信します。

`text_method_select`：ヘルパーは、確定文字列（TEXT）の入力方式をクライアントの操作で切り替えられます。方式は `ibus`（入力メソッドで確定文字列を渡します。クリップボードは使用しません）と `clipboard`（クリップボードに書き込んで貼り付けキーを注入します。クリップボードを上書きします）です。
- ヘルパーは、画面の取得の開始時（`capture_on_demand` の場合は `capture_start` の後。宣言しない場合は接続の直後）と、`set_text_method` を受信するたびに、CONTROL の `text_method` で現在の方式（`method`）と使用できる方式（`methods`）を通知します。使用できる方式は環境で決まります（IBus を使用できない場合は `["clipboard"]` だけ）。既定は `methods` の先頭です
- ゲートウェイは、クライアントの control チャネルの `set_text_method` をそのまま中継し、ヘルパーからの `text_method` をクライアントへ中継します（最後の通知を保持し、control チャネルが開いたときにも送信します）
- 切り替えはセッションの間だけ有効です：ゲートウェイは、認証済みのクライアントが接続するたびに（再読み込みなどによる置き換えを含む）`set_text_method`（`ibus`）を送信し、既定に戻します。使用できない方式を要求されたヘルパーは方式を変更せずに、現在の方式を通知し直します
- この capability を宣言しないヘルパーには `set_text_method` を送信しません（ゲートウェイの送信側で拒否します）

ゲートウェイは受信した HELLO を保持し、クライアントへ control チャネルで通知します。

HELLO の JSON は 4 KiB までです。

### 4.2 VIDEO_FRAME（0x02、helper → gateway）

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | `pts_us`：uint64 BE。表示時刻（マイクロ秒）。単調増加が望ましい |
| 8 | 1 | flags：bit0 = keyframe（IDR を含む）。それ以外のビットは 0 でなければなりません |
| 9 | 残り | H.264 Annex-B の 1 アクセスユニット。`00 00 01` または `00 00 00 01` で始まること |

- IDR を含むアクセスユニットには SPS/PPS も含めてください。途中から参加したピアがデコードを開始できるようにするためです。
- AUD（NAL type 9）は含めても含めなくてもかまいません（ゲートウェイの RTP パケッタイザが除去します）。
- ゲートウェイは連続するフレームの `pts_us` の差を RTP タイムスタンプの増分に使用します。差を取得できない場合は 33ms、上限は 1 秒です。
- ゲートウェイはピアごとに上限付きの送信キュー（8 フレーム）を持ちます。あふれた場合は次のキーフレームまでそのピア宛てのフレームを破棄し、`keyframe_request` を送信します（docs/ARCHITECTURE.md）。

### 4.3 MOTION（0x03、gateway → helper）

8 バイト固定。ポインターの移動（絶対座標）だけを表します。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 4 | x：float32 BE |
| 4 | 4 | y：float32 BE |

- クライアントからは再送なしのチャネル（motion）で届くため、途中が欠けることがあります。次の MOTION で上書きされるため、ヘルパーは欠落を考慮せず最新の座標へ移動します。
- ボタンの状態は含みません（BUTTON で送信します）。

### 4.4 BUTTON（0x07、gateway → helper）

17 バイト固定。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | seq：通し番号（uint64 BE。[5 章](#5-入力系メッセージの通し番号)） |
| 8 | 4 | x：float32 BE |
| 12 | 4 | y：float32 BE |
| 16 | 1 | buttons：変化後に押下中のボタン全体。bit0 = 左、bit1 = 右、bit2 = 中、bit3 = 戻る、bit4 = 進む（W3C の `PointerEvent.buttons` と同じ割り当て）。bit5〜7 は 0 |

- ヘルパーは、まずポインターを (x, y) へ移動してから、前回の buttons との差分で押下・解放を注入します。
- 押下・解放はこの座標で起きたものとして扱います（直前の MOTION が失われていても位置がずれません）。

### 4.5 WHEEL（0x08、gateway → helper）

20 バイト固定。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | seq：通し番号 |
| 8 | 4 | x：float32 BE |
| 12 | 4 | y：float32 BE |
| 16 | 2 | dx：int16 BE。1 ノッチ = 120。正は右方向 |
| 18 | 2 | dy：int16 BE。1 ノッチ = 120。正は下方向 |

- dx, dy が両方 0 のものは不正とします。

### 4.6 KEY（0x04、gateway → helper）

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | seq：通し番号 |
| 8 | 1 | flags：bit0 = down（1 の場合は押下、0 の場合は解放）。それ以外のビットは 0 |
| 9 | 1 | mods：bit0 = Shift、bit1 = Ctrl、bit2 = Alt、bit3 = Meta、bit4 = CapsLock。bit5〜7 は 0 |
| 10 | 1 | code_len |
| 11 | code_len | code：W3C `KeyboardEvent.code` 文字列（ASCII） |

- code の書式は `^[A-Z][A-Za-z0-9]{0,31}$` です（例：`KeyA`、`ArrowLeft`、`F12`、`NumpadEnter`、`IntlRo`）。
- payload の長さは `11 + code_len` と一致しなければなりません。
- OS 固有のキーコード（evdev、macOS の仮想キーコード）への変換は各ヘルパーが行います。変換表にない code は、ヘルパーがログに記録して無視します（切断はしません）。
- mods は参考情報です。修飾キーそのものも KEY（例：`ShiftLeft`）として届くため、ヘルパーは原則として個々の KEY を注入します。

### 4.7 TEXT（0x05、gateway → helper）

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | seq：通し番号 |
| 8 | 残り | 確定済みの文字列（UTF-8）。IME の compositionend や iPhone のソフトウェアキーボードからの入力 |

- 文字列は 1〜**1024** バイトです（v0 は 4096）。UTF-8 として不正なもの、および改行（U+000A）とタブ（U+0009）以外の制御文字（U+0000〜001F、U+007F〜009F）を含むものは不正とします。制御キーは KEY で送信します。
- `text_input` capability を持たないヘルパーに TEXT を送信してはなりません（ゲートウェイは送信前に確認し、該当する場合は破棄します）。

### 4.8 CONTROL（0x06）

JSON です。`type` で種別を表します。未知の種別と、種別に合わないフィールドは不正とします。16 KiB までです。

| type | 方向 | フィールド | 説明 |
|---|---|---|---|
| `keyframe_request` | gateway → helper | なし | 次のフレームを IDR にするよう要求します |
| `set_video` | gateway → helper | width, height, fps | 解像度と fps の変更を要求します |
| `release_all` | gateway → helper | なし | **（v1）** 押下中のキーとボタンをすべて解放するよう要求します（[6 章](#6-押しっぱなし防止release_all)） |
| `video_info` | helper → gateway | width, height, fps, encoder（任意） | 現在の映像パラメーターを通知します。接続直後と変更時に送信します。encoder は使用中のエンコーダーの名前です（英小文字・数字・`_`・`-` で 32 文字まで。例 `vah264lpenc`、`x264enc`）。ゲートウェイはクライアントにそのまま渡し、画面の隅に表示します（2026-12-14 追加。後方互換：省略可能です。`video_info` 以外の種別に付けると不正とします） |
| `input_echo` | helper → gateway | text（1〜256 バイト） | 受信した入力の要約（モック用。`input_echo` capability） |
| `capture_start` | gateway → helper | なし | 画面の取得と入力の注入を開始するよう要求します（`capture_on_demand` のヘルパーだけに送信します。2026-12-15 追加） |
| `capture_stop` | gateway → helper | なし | 画面の取得と入力の注入を停止するよう要求します（同上） |
| `set_text_method` | gateway → helper | method（`ibus` / `clipboard`） | 確定文字列の入力方式の切り替えを要求します（`text_method_select` のヘルパーだけに送信します。2026-12-15 追加） |
| `text_method` | helper → gateway | method、methods（1〜2 個、重複なし、method を含む） | 現在の確定文字列の入力方式と、使用できる方式（同上） |
| `set_cursor_mode` | gateway → helper | mode（`client` / `embedded`） | カーソルの描画方法の切り替えを要求します（`cursor_metadata` のヘルパーだけに送信します。2026-12-15 追加） |
| `cursor_mode` | helper → gateway | mode、modes（1〜2 個、重複なし、mode を含む） | 現在のカーソルの描画方法と、使用できる描画方法。画面共有の開始時と変更時に送信します（同上） |
| `ime_reverted` | helper → gateway | なし | ホストの入力ソース（IBus のグローバルエンジン）が外部から変更されていたため、確定文字列を渡す前に y2-remote-commit に戻したことの通知（2026-12-19 追加）。戻すたびに送信します。ゲートウェイはクライアントの control チャネルへ `{"type":"ime_reverted"}` を中継し、クライアントは接続ごとに 1 回だけ「ホストの入力ソースは使えません。日本語はこのデバイスの IME で変換・確定してください」と数秒間表示します。capability は必要ありません（送信しないヘルパーとの動作はこれまでどおりです） |
| `text_undelivered` | helper → gateway | なし | ホストでフォーカスのある文字の入力先がないため、確定文字列を破棄したことの通知（helper-linux：IBus のエンジンにフォーカスのある入力先がない。2026-12-21 追加）。1 秒に 1 回までです。文字の内容は含みません。ゲートウェイはクライアントの control チャネルへ `{"type":"text_undelivered"}` を中継し（ログには記録しません）、クライアントは「ホストで文字の入力欄が選ばれていないため、文字を送れませんでした」と数秒間表示します。capability は必要ありません |
| `scroll_pref` | helper → gateway | natural（真偽値、必須。ほかの種別では指定できません） | ホストのタッチパッドの「自然なスクロール」の設定（2026-12-15 追加）。ヘルパーは画面の取得の開始時に通知します（読み取れない場合は通知しません）。ゲートウェイはクライアントへ中継し、最後の通知を保持して control チャネルが開いたときにも送信します。クライアントは 2 本指のスクロールの方向をこれに合わせます |

制約：width は 160〜7680 の偶数、height は 120〜4320 の偶数、fps は 1〜120。

例：

```json
{"type":"keyframe_request"}
{"type":"set_video","width":1920,"height":1080,"fps":30}
{"type":"release_all"}
{"type":"video_info","width":1280,"height":720,"fps":30}
{"type":"video_info","width":1536,"height":960,"fps":30,"encoder":"vah264lpenc"}
{"type":"input_echo","text":"KEY KeyA down mods=[shift] #4"}
{"type":"set_text_method","method":"clipboard"}
{"type":"text_method","method":"ibus","methods":["ibus","clipboard"]}
{"type":"scroll_pref","natural":true}
{"type":"text_method","method":"clipboard","methods":["clipboard"]}
{"type":"ime_reverted"}
{"type":"text_undelivered"}
```

`method` と `methods` は `set_text_method` と `text_method` 以外では指定できません（指定すると不正なメッセージになります）。`mode` と `modes` も同様に、`set_cursor_mode` と `cursor_mode` 以外では指定できません。

ゲートウェイは `keyframe_request` を 500ms に 1 回までに制限します。制限した要求は破棄せずに、間隔が空いた時点で 1 回だけ送信します。

### 4.9 CURSOR_SHAPE（0x09、helper → gateway）

ホストのカーソルの形状です（`cursor_metadata` capability。2026-12-15 追加）。カーソルを映像に描き込まず、クライアントがデバイス側で描画するときに使用します。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 4 | id（uint32 BE、0 以外。画像・サイズ・ホットスポットから作成する識別子で、同じ id は同じ内容です） |
| 4 | 2 + 2 | 幅・高さ（uint16 BE、1〜256 画素） |
| 8 | 2 + 2 | ホットスポット（uint16 BE、0 ≤ hx ≤ 幅、0 ≤ hy ≤ 高さ） |
| 12 | 4 + 4 | 表示サイズ（float32 BE、映像の幅・高さに対する割合。0 より大きく 1 以下） |
| 20 | 残り | PNG（RGBA、アルファは乗算しない。32 KiB まで。IHDR の幅・高さは上の値と一致） |

- 表示サイズは、元の形状を映像に重ねたときのサイズです。映像を縮小して送信していても、ヘルパーが画像を縮小していても、クライアントはこの割合で描画すれば元のサイズになります
- 大きい形状（256 画素を超える、または PNG が 32 KiB を超える）は、ヘルパーが半分ずつ縮小します。32 KiB は、ゲートウェイが base64 にした JSON を DataChannel の 1 メッセージ（64 KiB）で送信できるサイズです
- ゲートウェイは PNG の署名と IHDR のサイズだけを確認します（画素は展開しません）
- ヘルパーは、同じ id の形状を繰り返し送信しません。ゲートウェイは id ごとに保持し（128 個まで）、クライアントへは id ごとに 1 回だけ送信します

### 4.10 CURSOR_STATE（0x0A、helper → gateway）

ホストのカーソルの状態です（同上）。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 1 | フラグ（bit0：表示する、bit1：ホスト側で動いた。ほかのビットは不正） |
| 1 | 4 | id（uint32 BE。表示する場合は形状の id、表示しない場合は 0） |
| 5 | 4 + 4 | ホットスポットの位置（float32 BE、映像に対する正規化座標 0..1。表示しない場合は最後の位置） |

- 「表示しない」は、カーソルが映像の外にある、非表示になっている、形状が空、のいずれかです。クライアントは描画しません
- 「ホスト側で動いた」は、ヘルパーが最近（1 秒以内）注入したどの位置とも 3 画素より離れていることを表します。ホストのマウスやアプリがカーソルを動かした場合です。クライアントは、デバイスで操作している間はデバイス側のポインターの位置に描画し、このフラグがあるときだけこの位置に描画します
- ヘルパーは状態が変わったときだけ送信します。ゲートウェイは 30 Hz までに制限します（制限した分は最後の状態だけを送信します）

## 5. 入力系メッセージの通し番号

BUTTON・WHEEL・KEY・TEXT（入力系メッセージ）は、先頭 8 バイトに通し番号（seq、uint64 BE）を持ちます。

- 送信側（ゲートウェイ）は、**接続ごとに 1 から**、書き込む順に 1 ずつ増やして割り当てます。MOTION・CONTROL は番号を消費しません。Go の実装では `Conn.Send` が自動で割り当てます（呼び出し側が設定した値は上書きされます）。
- 受信側（ヘルパー）は、直前の番号 +1 でない場合（欠番・逆転・重複・0）は不正として切断します。ストリームには信頼性があり、順序も保たれるため、正しい実装でこれが起きることはありません。
- 目的：クライアントからヘルパーまで、入力の順序が保たれていることを各段階で確認できるようにします。クライアント → ゲートウェイ間にも別の通し番号があり、ゲートウェイが検査します（docs/ARCHITECTURE.md）。IPC の番号はそれとは独立に割り当てます（クライアントの接続が替わっても IPC の番号は続きます）。
- ヘルパーがログに番号を記録すると、入力の欠落や順序の入れ替わりの調査に使用できます（モックは `#番号` を表示します）。

## 6. 押しっぱなし防止（release_all）

- ゲートウェイは、クライアントのピアが切断したとき・数秒間応答がないとき・input チャネルが閉じたとき・クライアントから release_all が届いたときに、CONTROL `release_all` を送信します（直前の release_all 以降に入力を送信していない場合は省略します）。
- ヘルパーは `release_all` を受信すると、自分が注入して未解放のキーとボタンをすべて解放します。押下状態はヘルパー自身が追跡します（ゲートウェイの状態には依存しません）。
- **ヘルパーは IPC 接続が切断されたときにも、release_all を待たずに自動的にすべて解放します**（ゲートウェイの異常終了に備えるため）。
- モックヘルパーは解放したキーとボタンを表示し、`input_echo` で `RELEASE_ALL keys=[...] buttons=[...]` を返します。

## 7. v0 との差分

| 項目 | v0 | v1 |
|---|---|---|
| HELLO の version | 0 | 1（v0 とはハンドシェイクで切断） |
| 0x03 | POINTER（13 バイト：x, y, buttons, wheel_x, wheel_y） | MOTION（8 バイト：x, y のみ） |
| ボタン | POINTER の buttons | BUTTON（0x07、通し番号付き、座標付き） |
| ホイール | POINTER の wheel_x / wheel_y | WHEEL（0x08、通し番号付き、座標付き。0, 0 は不正） |
| KEY | flags, mods, len, code | 先頭に seq（8 バイト）を追加 |
| TEXT | UTF-8 のみ、最大 4096 バイト | 先頭に seq（8 バイト）を追加、最大 1024 バイト |
| CONTROL | keyframe_request / set_video / video_info / input_echo | release_all（gateway → helper）を追加 |
| 通し番号の検査 | なし | 受信側が欠番・逆転で切断（5 章） |
| IPC 切断時 | 規定なし | ヘルパーが自動的にすべて解放（6 章） |

変更の理由（docs/ARCHITECTURE.md）：v0 では key と text が別々の DataChannel だったため、両者の順序が入れ替わることがありました（初期の検証で実際に発生）。また、再送なしの pointer チャネルでボタンの押下・解放を送信していたため、解放が失われると押しっぱなしになりました。v1 では、失われてもよい移動（MOTION）と、失われてはならず順序も重要な入力（BUTTON・WHEEL・KEY・TEXT）を分け、後者には通し番号を付けています。

## 8. 互換性

- プロトコルは厳格で、未知のフィールド・種別・フラグはすべて切断の対象とします。
- 互換性のない変更をするときは `version` を上げます。バージョンが異なる場合はハンドシェイクで切断されます。
- capability を追加するだけであれば互換性があります（未知の capability は無視されます）。
- CURSOR_SHAPE・CURSOR_STATE・`cursor_mode` は、`cursor_metadata` を宣言したヘルパーだけが送信します。宣言しないヘルパーとゲートウェイの組み合わせでは使用されません。古いゲートウェイは未知の種別として切断するため、ヘルパーは、ゲートウェイのバージョンに関係なく宣言してよいとは限りません（ゲートウェイとヘルパーは同じリリースのものを使用してください）

## 9. 2026-12-19 の追加

次のものはプロトコル v1 の一部です（互換性のある追加です。どれも、その capability を宣言したヘルパーとの間でだけ使用します。8 章のとおり、
ゲートウェイとヘルパーは同じリリースのものを使用してください）。

### 9.1 クリップボードの共有：CLIP_CONTROL（0x0B）と CLIP_DATA（0x0C）、capability `clipboard`

設計：[CLIPBOARD.ja.md](CLIPBOARD.ja.md)。どちらも両方向に送信します。ゲートウェイは、`clipboard` を宣言したヘルパーにだけ送信し、
そのヘルパーからだけ受け付けます。

capability `clipboard_files`（2026-12-20 追加）：ヘルパーはファイルも転送します。`clipboard` だけを宣言したヘルパーは、
文字と画像だけを共有します。その場合、ゲートウェイは、ヘルパーに送信するポリシー（clip_policy）とクライアントに送信するポリシーの両方の一覧から
`file` を除外するため、ファイルの転送は提示されません（現在の Windows のヘルパー）。設定したポリシーそのものは変更しません。

**CLIP_CONTROL** は JSON です（4 章と同じく厳格。60 KiB まで）。`type` で種別を選択します。種別に属さないフィールドがある場合は不正とします。

| type | 方向 | フィールド | 内容 |
|---|---|---|---|
| `clip_policy` | gateway → helper | `policy`（必須） | 実際に適用されるポリシー：サーバーの設定と、接続中のデバイスの制限の両方で許可されたもの。ヘルパーの接続時、`capture_start` の後、設定の変更時、デバイスの制限の変更時に送信します |
| `clip_offer` | 送信側 → 受信側 | `id`・`kind`・`items`（必須） | 転送のオファー。デバイス → ホスト（ゲートウェイがクライアントのオファーを中継します）か、ホスト → デバイス（ヘルパーが `clip_fetch` に同じ `id` で応答します） |
| `clip_accept` | 受信側 → 送信側 | `id` | オファーを受け入れます。この後にデータが続きます |
| `clip_reject` | 受信側 → 送信側 | `id`・`reason` | `disabled`・`too_large`・`busy`・`locked`・`no_space`・`invalid`・`empty`・`secret` |
| `clip_end` | 送信側 → 受信側 | `id` | データをすべて送信しました |
| `clip_done` | 受信側 → 送信側 | `id`・`names`（任意） | 確認して確定しました。`names` は、デバイスからのファイルをホストに保存した名前です（100 個まで） |
| `clip_abort` | どちらも | `id`・`reason` | `canceled`・`timeout`・`too_large`・`locked`・`disconnected`・`error` |
| `clip_available` | helper → gateway | `kind`・`items`・`secret`（どれも任意） | ホストのクリップボードが変更されました。`kind`（と `items`）がない場合は、共有できるものがありません。`secret: true` は、機密の指定があるため共有しないことを表します。内容は含みません |
| `clip_fetch` | gateway → helper | `id`・`kind` | ホストの現在の内容のうち、その種類を送信するよう要求します（`clip_offer` か `clip_reject` で応答します） |

- `id`：1〜2^31−1。`kind`：`text`・`image`（PNG）・`file`
- `items`：`{"size": バイト数, "name": "..."}` の一覧。文字と画像は名前のない項目がちょうど 1 つで、サイズは 1 以上です。ファイルは
  1〜100 個で、どれも名前（正しい UTF-8、1〜255 バイト、制御文字なし。それでも、受信するヘルパーは名前を無害化します）があり、
  サイズは 0 以上です
- `policy`：`to_host`・`to_client`（重複のない種類の一覧。空の場合は無効。どちらも必須）、`max_text`（1 B〜16 MiB）、
  `max_image`（1 B〜256 MiB）、`max_file`（1 B〜4 GiB）、`max_files`（1〜100）、`max_total`（1 B〜16 GiB）、
  `rate`（256 KiB/s〜100 MiB/s）

**CLIP_DATA** はバイナリです：`id`（uint32 BE）、項目の番号（uint16 BE、100 未満）、項目の中の位置（uint64 BE）、続けて
1〜16384 バイトのデータ。クライアントの DataChannel `clipboard` のバイナリのメッセージも同じ形式です。

ゲートウェイが適用する規則（ヘルパーももう一度確認します）：

- 方向ごとに転送は 1 つです。同じ方向の 2 つ目のオファーや取得は `busy`、もう一方の方向で使用中の `id` は `invalid` で拒否します
- クライアントのオファーは、実際に適用されるポリシー（種類、サイズ、ファイルの数、合計）で確認し、違反している場合はゲートウェイ自身が拒否します
  （`disabled`・`too_large`）。ヘルパーのオファーは、クライアントの待機中の `clip_fetch`（同じ `id` と `kind`）への応答で、
  クライアントの上限に収まらなければなりません。違反している場合は双方に `clip_reject` を送信します
- データを送信できるのは `clip_accept` の後だけです。項目の順に、どれも位置 0 から隙間も重複もなく送信し、オファーのサイズを超えてはなりません（空のファイルには
  データがありません）。`clip_end` はすべてのバイトを送信した後だけです。違反した場合は双方に対して転送を中止します（`error`。サイズを超えたデータの場合は
  `too_large`）
- 30 秒進まない場合は、双方に `clip_abort` `timeout` を送信します。クライアントが切断された場合は、進行中の転送をヘルパーに対して `disconnected` で
  中止します。クライアントに対するバッファが 4 MiB を超えそうな場合は、転送を中止します（`error`）
- デバイス → ホストのデータは、ゲートウェイがポリシーの `rate` に合わせて送信します。ホスト → デバイスは、ヘルパーが自分で速度を調整します
- 転送についてはログに記録しません。監査ログには、接続ごとに、完了した転送（`clip_done`）の件数を方向と種類ごとに記録するだけです
  （`client_disconnected` の `"clipboard"`）

例：

```json
{"type":"clip_policy","policy":{"to_host":["text","image","file"],"to_client":["text"],"max_text":1048576,"max_image":33554432,"max_file":268435456,"max_files":20,"max_total":1073741824,"rate":8388608}}
{"type":"clip_offer","id":7,"kind":"file","items":[{"size":1200,"name":"a.txt"},{"size":0,"name":"empty.txt"}]}
{"type":"clip_fetch","id":8,"kind":"image"}
{"type":"clip_available","kind":"text","items":[{"size":12}]}
{"type":"clip_available","secret":true}
{"type":"clip_abort","id":7,"reason":"timeout"}
```

### 9.2 安全な入力の場面：capability `secure_input` と `input_counts`

設計：[SECURE-INPUT.ja.md](SECURE-INPUT.ja.md)。CONTROL に次の種別を追加します（4.8 節のほかのフィールドを含めてはなりません）。

| type | 方向 | フィールド | 内容 |
|---|---|---|---|
| `input_scene` | helper → gateway | `scene`（必須）：`normal`・`locked`・`password`・`unknown` | `secure_input`。画面の取得の開始時と、変わるたびに送信します。ゲートウェイはクライアントに `{"type":"input_scene","scene":...}` を送信し、control チャネルが開いたときに最後のものを再送します。ヘルパーが切断されたときと画面の取得が停止したときに破棄します。ログには記録しません |
| `secure_input_refused` | helper → gateway | なし | `secure_input`。ホストの配列で入力できない文字を拒否しました（内容も数も含みません）。クライアントに `{"type":"secure_input_refused"}` を送信します。ログには記録しません。ヘルパーが 2 つの場合（Windows）は、映像を送信している側に加えて、入力を受け付けている側からも中継します（昇格したウィンドウが前面にある間は、入力は secure のヘルパーへ送信しますが、映像は user のヘルパーのままです。2026-12-22） |
| `host_layout` | gateway → helper | `layout`（必須）：`us`・`jp` | `secure_input`。使用中のホストのキー配列（設定の `host-layout`、またはヘルパーが検出した配列）。ヘルパーの接続時、`capture_start` の後、設定の変更時に送信します |
| `input_counts_request` | gateway → helper | なし | `input_counts`。前の要求以降の件数を要求します |
| `input_counts` | helper → gateway | `counts`（必須）：`keys`・`text_ibus`・`text_ibus_chars`・`text_clipboard`・`text_clipboard_chars`・`secure_input_sends` | `input_counts`。要求の順に応答します |
| `key_source` | gateway → helper | `source`（必須）：`direct`・`keyfield` | `input_counts`。続く KEY の入力元。`direct` はクライアントのキーボードで押したキー、`keyfield` は「キー入力」の欄から生成したキーです。入力元が変わったときだけ、同じ順序付きのストリームで KEY の直前に送信します。双方とも、接続ごとと `capture_start` の後は `direct` から始めます。ヘルパーは `keyfield` のキーを数えません |

`input_counts` を宣言したヘルパーとの間では、ゲートウェイはキーと確定文字列を自分では数えず、入力ごとの debug の行も記録しません。
クライアントが接続したとき（件数を 0 から始めるため。応答は破棄します。ほかの接続を置き換える接続では送信しません）と、切断されたときに
`input_counts_request` を送信します。切断されたときは応答を 500 ms まで待ち、`client_disconnected` の `"input"` に追加します。間に合わない場合は、
ヘルパーの件数を含めずに `"helper_counts": "missing"` を追加します。宣言しないヘルパー（モック）との間では、これまでどおりゲートウェイが数えます。

### 9.3 ホスト側での画面共有の停止：capability `capture_recreate`

| type | 方向 | フィールド | 内容 |
|---|---|---|---|
| `capture_closed` | helper → gateway | `reason`（必須）：`external`・`repeated` | 画面共有のセッションが外部から閉じられました（例：GNOME のトップバーの停止ボタン、Windows のインジケーターのボタン。Windows でインジケーターを表示できない場合も送信します）。ヘルパーは動作を続けます。`external`：次の `capture_start` で新しいセッションを作成します。`repeated`：繰り返し閉じられたため、しばらくの間 `capture_start` を拒否します |

ゲートウェイは、クライアントに `{"type":"capture_closed","reason":...}` を送信し、ログには理由だけを記録します。**その後は、誰かが
クライアントで「再接続」を押す（`/ws?resume=1` に接続する）まで、共有は停止したままになります**。判断できない場合は、画面を表示しません：

| 起きること | 共有 | 理由 |
|---|---|---|
| クライアントの画面を開いたまま | 停止したまま | ホスト側の人が停止した |
| ヘルパーの再起動・再接続 | 停止したまま | 誰も要求していない |
| ゲートウェイの再起動 | 停止したまま | 状態を監査ログと同じ場所の `sharing-stopped` に保存します。確認できない場合は、停止しているものとして扱います |
| ページの自動的な再接続、再読み込み | 停止したまま | もう一度共有するという判断ではありません。control チャネルが開くとゲートウェイが `capture_closed` を送信するため、ページに理由が表示されます |
| 別のデバイスやブラウザからの接続 | 停止したまま | 接続した人は、共有が停止されたことを知らない可能性があります。ページに表示されます |
| 「再接続」を押す（どのデバイスでも） | 再開 | 明示的な要求です。停止されたことを通知したログインのセッションからだけ受け付けます（まだの場合は、もう一度通知します）。5 分以内に 3 回停止されると、ゲートウェイは（ヘルパーが通知した理由に関係なく）`repeated` を通知し、その後の 5 分間は共有を開始しません。ヘルパーも拒否し、もう一度 `capture_closed` を送信することがあります |

画面のロックでもセッションは閉じられ、同じ扱いになります。GNOME は先にセッションを閉じ、ロック画面が完全に表示されてから、ロックされたことを
通知します。ロックと停止ボタンを確実には区別できないため、ロックを解除しても、自動的には再開しません。Linux のヘルパーは
`capture_closed` の後の 3 秒間だけロックの状態を読み取り、その間にロックされている場合は `input_scene` の `locked` を送信します。クライアントの
通知は、ロックが原因であることを示すものに替わります。

ゲートウェイは `capture_closed` に `capture_stop` で応答します。行き違いになった `capture_start` によって、再び開始されている可能性があるためです。
画面を取得していないヘルパーは、これを無視します。`capture_closed` を送信する前に接続が切断された場合、ヘルパーは次の `capture_start` で
画面の取得を開始せずに、`capture_closed` を返します。

停止している間、ゲートウェイは `capture_start` を送信せず、ヘルパーが何を送信しても映像を中継しません。監査ログには
`sharing_stopped`（`reason`）と `sharing_resumed`（`session`・`conn`・`remote`）を記録します。画面の取得を要求してから映像が一度も届いていない
場合は、`/ws?resume=1` でヘルパーにもう一度要求します（開始に失敗している可能性があるため）。

クライアントは、映像が現在のものでなくなると（共有が停止された、ヘルパーが接続していない、接続が切断された）直ちに映像を覆い、新しいフレームが
届くと再び表示します。その間は、代わりに理由を表示します：ホストで停止された、ヘルパーが接続していない、ホストがロックされている、ゲートウェイに
接続していない。ヘルパーが理由を通知した場合（`no_picture`、9.4 節）は、画面がオフになっている・画面収録が許可されていない・画面の取得に失敗した、も
区別して表示します。通知がない場合は、この 3 つを 1 つの文にまとめます。

### 9.4 Windows と macOS：platform `windows`、確定文字列の方式 `keyevent`、capability `secure_desktop`

- HELLO の `platform` に `windows` を使用できます
- `set_text_method`・`text_method` で方式 `keyevent` を使用できます：確定文字列を Unicode のキーイベントで送信します（macOS
  `CGEventKeyboardSetUnicodeString`、Windows `SendInput` の `KEYEVENTF_UNICODE`。クリップボードは使用しません）。この場合、`methods` は
  3 つまでです。ゲートウェイの設定 `client-text-method` の値には指定できません
- CONTROL `desktop`（helper → gateway、capability `secure_desktop`、フィールド `active`：真偽値、必須）：ヘルパーのデスクトップ
  （Windows のロック画面と UAC の Winlogon のセキュアデスクトップ）が入力デスクトップかどうかを表します
  （[HELPER-WINDOWS.ja.md](HELPER-WINDOWS.ja.md) 1 章）。Windows のゲートウェイのサービスは、真の間、映像と入力をセキュア
  デスクトップのヘルパーとの間で送受信します（決定 D22・D23、HELPER-WINDOWS.ja.md 5 章）。クライアントには中継しません
- CONTROL `elevated_front`（helper → gateway、capability `secure_desktop`、フィールド `active`：真偽値、必須。2026-12-21 追加、
  決定 D25）：セキュアデスクトップのヘルパーから見て、通常のデスクトップの前面に、昇格したプログラム（整合性レベルが medium
  より上）のウィンドウがあること、またはそのウィンドウがマウスカーソルの下にあることを表します（クリックはそのウィンドウへ送られます。マウスのボタンか修飾キーを押して
  いる間は状態を変更しません）。ゲートウェイは、その間、入力をセキュアデスクトップのヘルパー（UIPI の制限を受けない）へ送信し、映像は
  ヘルパー（user）のものを使用し、ヘルパー（user）の `input_blocked` を保留します。ゲートウェイに接続している間、変わった
  ときに送信します。最初は「昇格していない」とみなします。ウィンドウやプログラムの名前は決して含めません。ログにも記録せず、クライアントにも中継しません
- CONTROL `input_blocked`（helper → gateway、capability なし、フィールド `active`：真偽値、必須。2026-12-20 追加）：ヘルパーが
  注入する入力を、現在ホストが破棄していることを表します。Windows：ヘルパー（user）より整合性レベルの高いプロセス（管理者として動作している
  プログラム）のウィンドウが前面にあると、UIPI によって、注入したマウスとキーの入力が、どこに向けたものでも破棄されます
  （[HELPER-WINDOWS.ja.md](HELPER-WINDOWS.ja.md) 4 章、D9）。画面共有の間、変わったときだけ送信します。共有の開始時は「破棄されていない」
  とみなします。ウィンドウやプログラムの名前は決して含めません。ゲートウェイは変化ごとにログに記録し（`blocked=true|false`）、画面の取得が停止するか
  ヘルパーが切断されるまで状態を保持し、クライアントへ `{"type":"input_blocked","active":…}` を中継し、control チャネルが開いたときに
  `true` を再送します。クライアントは、その状態が続いている間、通知を表示します
- CONTROL `no_picture`（helper → gateway、すべてのホスト、フィールド `reason`：必須。2026-12-28 追加）：画面共有を要求されたのに
  映像がない理由を表します。`permission`：システムが画面収録を許可していない（macOS）。`display_off`：画面がオフになっている（Linux、macOS）。
  `failed`：画面の取得かエンコードに失敗した。ヘルパーは、理由が分かる場合だけ、HELLO で capability `no_picture` を宣言した
  ゲートウェイにだけ送信します（古いゲートウェイは、未知の CONTROL を受信すると接続を閉じるため）。エラーの文はヘルパーのログにだけ記録します。
  ゲートウェイは、クライアントへ `{"type":"no_picture","reason":…}` を中継し、control チャネルが開いたときに再送します。
  次の映像のフレームが届くと終了します（`reason` が空になります）。失敗した後、ヘルパーは接続を閉じるため、再接続しても理由は保持します
- CONTROL `no_lock`（helper → gateway、フィールド `reason`：必須。2026-12-31 追加）：`lock-after-use` が有効なのに、今回の使用後にデスクトップをロックしないこと、
  または前回の使用後にロックできなかったことを表します。`seated`：ホストの物理画面のデスクトップである。`unclear`：どのデスクトップがロックされるかを判断できない。
  `failed`：前回のロックに失敗した。共有を開始した後に、HELLO で capability `no_lock` を宣言したゲートウェイにだけ送信します。
  ゲートウェイは、クライアントへ `{"type":"no_lock","reason":…}` を中継し、control チャネルが開いたときに再送します。画面の取得が停止するか、
  ヘルパーが切断されると破棄します。クライアントは通知を表示します

### 9.5 ホストの音：AUDIO_FRAME（0x0D）、capability `sound`

2026-12-27 追加。動作については [ARCHITECTURE.ja.md](ARCHITECTURE.ja.md#音) を参照してください。

- CONTROL `set_sound`（gateway → helper。`active`：真偽値、必須）：デバイスがホストの音を要求している、または要求しなくなったことを表します。`sound` を宣言したヘルパーにだけ送信します。
  `active` が `true` になるまで、ヘルパーは音を取得しません。画面共有は毎回、音なしで始まります。デバイスがまだ要求している場合は、ゲートウェイがもう一度送信します
- CONTROL `sound_state`（helper → gateway。`active`：真偽値、必須）：ヘルパーが現在音を送信しているかどうかを表します。`set_sound` への応答として送信し、音の取得が自動的に終了したときにも送信します。
  ゲートウェイはクライアントに中継します
- AUDIO_FRAME（helper → gateway）：時刻（マイクロ秒、uint64 BE。ホストのモノトニック時計の値で、映像のフレームの時刻とは別）と、Opus のパケット 1 個（48 kHz、ステレオ、20 ms）。
  ゲートウェイはパケットの内容を変更せずに中継します。どのデバイスも要求していないものは破棄し、
  `active` が `false` の `set_sound` をもう一度送信します（最大で 1 秒に 1 回）。`sound` を宣言していないヘルパーからのものは無視します

### 9.6 ホストの画面の大きさ：CONTROL `set_screen`、capability `fit_screen`

2026-12-28 追加。動作については [ARCHITECTURE.ja.md](ARCHITECTURE.ja.md#画面の大きさ) を参照してください。

- サイズを選択できる仮想モニターを共有するヘルパーが、`fit_screen` を宣言します。helper-linux は、ゲートウェイが接続するたびにモニターの有無を確認して決めます
- `set_screen`（gateway → helper。`width` と `height`）：デバイスに合わせたサイズ。各辺は 320〜3840 の偶数で、全体で 3840 × 2160 画素までです。
  両方がない場合（0 × 0）は、通常のサイズ（`virtual-size`）です。ゲートウェイが接続するたびに、通常のサイズから始まります
- ゲートウェイは、ヘルパーが保持しているサイズと異なる場合に、`capture_start` の前に送信します。画面を共有している間は、選択したサイズどうしの変更の場合は `set_screen` だけを送信し、
  通常のサイズとの間の変更の場合は `capture_stop`・`set_screen`・`capture_start` を送信します。ヘルパーは、新しい映像のサイズを `video_info` で通知します
- クライアントは、`/ws?screen=幅x高さ`（正しくない場合は、通常のサイズ）と、control チャネルの `{"type":"set_screen","width":…,"height":…}` で要求します。
  クライアントに送信する `helper` には `fit_screen`（真偽値）が付きます。受け付けるのは、現在の接続からの要求だけです

### 9.7 ホストの入力欄のフォーカス：capability `text_field`

2026-12-28 追加。自前のキーボードを自動で開閉するために使用します（[SETTINGS.ja.md](SETTINGS.ja.md#自前のキーボード) の「自動で表示」）。

- CONTROL `watch_field`（gateway → helper。`active`：真偽値、必須）：入力欄にフォーカスがあるかどうかの通知をデバイスが要求している、または要求しなくなったことを表します。
  `text_field` を宣言したヘルパーにだけ送信し、`helper-trust = low` の場合は送信しません。`active` が `true` になるまで、ヘルパーは何も通知しません。
  画面共有は毎回、通知しない状態で始まります。デバイスがまだ要求している場合は、ゲートウェイがもう一度送信します
- CONTROL `text_field`（helper → gateway。`active`：真偽値、必須）：入力欄にフォーカスがあるかどうかを表します。要求されたときにすでにフォーカスがある場合は直ちに、その後は変わるたびに送信します。
  入力欄やアプリに関する情報は何も含めず、双方ともログに記録しません。ゲートウェイは、要求したデバイスにだけ中継し（`{"type":"text_field","active":…}`）、
  それ以外の場合は破棄します。Linux では IBus から判別するため、確定文字列の入力方式が IBus の間だけ使用できます

### 9.8 引き続き予定（設計のみ）

| 項目 | 設計のドキュメント | 要点 |
|---|---|---|
| Windows の名前付きパイプ | [HELPER-WINDOWS.ja.md](HELPER-WINDOWS.ja.md) 2 章 | 1 章のトランスポートの Windows 版です。接続相手は UID ではなく、パイプの相手のプロセスのトークンで検証します |
| macOS のソケットの場所 | [HELPER-MACOS.ja.md](HELPER-MACOS.ja.md) 2 章 | `XDG_RUNTIME_DIR` の代わりに、ユーザーごとの一時ディレクトリを使用します |
