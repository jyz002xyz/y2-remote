# IPC プロトコル仕様 v1

[English](IPC.md)

ゲートウェイとヘルパーの間の通信方式を定める。OS に依存しない。
実装は共有モジュール `ipc/`（Go）にあり、ゲートウェイ・モックヘルパー・helper-linux で使う。
macOS のヘルパー（未実装）は、この仕様に従って別に実装する。

v0 からの変更点は [7 章](#7-v0-との差分) にまとめた。v0 と v1 は互換性がなく、ハンドシェイクで切断される。

## 1. トランスポート

| 項目 | 内容 |
|---|---|
| 種類 | Unix ドメインソケット（SOCK_STREAM） |
| パス | `$XDG_RUNTIME_DIR/y2-remote/helper.sock`。`XDG_RUNTIME_DIR` が未設定なら `~/.y2-remote/helper.sock` |
| ディレクトリ | パーミッション 0700。自分の所有でなければエラー。シンボリックリンクは不可。緩いパーミッションなら 0700 に直す |
| ソケット | パーミッション 0600（umask 0177 で作成し、作成後に chmod もする） |
| 待ち受け | ヘルパーが listen し、ゲートウェイが connect する |
| 既存ソケット | 応答があれば「別のプロセスが動作中」としてエラーにする。応答がなければ古いソケットとみなして削除する。ソケット以外のファイルは削除しない |
| 接続数 | ヘルパーが同時に受け付けるゲートウェイは 1 つ。2 つ目の接続は閉じる |

### ピアの UID 確認

接続の直後、双方が相手プロセスの UID を確認し、自分の UID と違えば切断する。cgo は使わず `golang.org/x/sys/unix` で実装する。

- Linux：`getsockopt(SOL_SOCKET, SO_PEERCRED)`（`unix.GetsockoptUcred`）
- macOS：`getsockopt(SOL_LOCAL, LOCAL_PEERCRED)`（`unix.GetsockoptXucred`。`getpeereid(3)` と同じ情報源）

ゲートウェイの管理用ソケット（`admin.sock`、`gateway enroll` が使う）も、同じ置き場所・パーミッション・UID 確認の規則に従う。プロトコルは IPC とは別（1 行の JSON の要求と応答）。

## 2. フレーミング

```
+----------------+--------+------------------+
| length (4, BE) | type(1)| payload (length-1)|
+----------------+--------+------------------+
```

- `length` は **type の 1 バイトと payload を合わせた長さ**で、符号なし 32 ビットのビッグエンディアン。
- `length` が 0 のとき、または `MaxFrameLength = 8 MiB（8,388,608）` を超えるときは、payload を読む前に即切断する。
- 未知の `type` も、payload を読む前に即切断する。
- helper が CONTROL を毎秒 200 件より多く送り続けると、ゲートウェイは切断する（まとめて 1000 件までは許す）。
- フレームの途中で EOF になった場合（ヘッダの途中または payload の途中）はエラーとして切断する。フレームの境界での EOF だけを正常終了とみなす。
- **不正な type・長さ・内容・通し番号は、ログに残してから切断する。** 不正なメッセージを読み飛ばして続行することはしない。
- 1 フレームの書き込みは 2 秒以内に終わらなければならない。超えたら書き込み側が接続を閉じる（途中まで書いたフレームでストリームが壊れるため）。

## 3. ハンドシェイク

1. 接続したら、双方が最初のメッセージとして `HELLO` を送る（相手の HELLO を待たずに送る）。
2. 最初に受け取ったメッセージが `HELLO` でなければ切断する。
3. `version` が自分のバージョンと違えば切断する（v1 では `1`。v0 の相手とは接続しない）。
4. `role` が自分と同じなら切断する（gateway どうし、helper どうしは不可）。
5. 2 回目以降の `HELLO` は不正なメッセージとして切断する。
6. ハンドシェイクのタイムアウトは 3 秒。
7. gateway は、切断の後につなぎ直す。失敗するたびに次までの待ちを 200 ms から倍にする：helper に届かない間は 2 秒まで、
   ハンドシェイクの失敗と、ハンドシェイクから 10 秒以内に終わった接続の後は 30 秒まで（接続は受け付けられるが、後ろに
   動く helper がない場合。例：helper が動いていないマシンへの、ソケットで起動する ssh）。10 秒続いた接続で失敗の続きを
   終える。ログは、失敗の続きの最初の 1 回だけをその重さで出し、続きの終わりを 1 回出す。

## 4. メッセージ種別

| type | 名前 | 送信者 | 通し番号 | payload |
|---|---|---|---|---|
| 0x01 | HELLO | 双方 | なし | JSON |
| 0x02 | VIDEO_FRAME | helper | なし | バイナリ |
| 0x03 | MOTION | gateway | なし | バイナリ 8 バイト |
| 0x04 | KEY | gateway | **あり** | バイナリ |
| 0x05 | TEXT | gateway | **あり** | バイナリ（通し番号 + UTF-8） |
| 0x06 | CONTROL | 双方（種別ごとに向きが決まっている） | なし | JSON |
| 0x07 | BUTTON | gateway | **あり** | バイナリ 17 バイト |
| 0x08 | WHEEL | gateway | **あり** | バイナリ 20 バイト |
| 0x09 | CURSOR_SHAPE | helper | なし | バイナリ（20 バイト + PNG）。2026-12-15 追加 |
| 0x0A | CURSOR_STATE | helper | なし | バイナリ 13 バイト。2026-12-15 追加 |
| 0x0B | CLIP_CONTROL | 両方（向きは種別ごとに決まる） | なし | JSON。2026-12-19 追加（9.1 節） |
| 0x0C | CLIP_DATA | 両方 | なし | バイナリ（14 バイト＋1〜16384 バイト）。2026-12-19 追加（9.1 節） |
| 0x0D | AUDIO_FRAME | helper | なし | バイナリ（8 バイト＋1〜1276 バイト）。2026-12-27 追加（9.5 節） |

受信側は送信者の役割を確認する。役割が送れない種別を受け取ったら切断する。例：ヘルパーから KEY が届いた、ゲートウェイから VIDEO_FRAME が届いた、など。

JSON の payload はすべて厳格に解釈する。具体的には、UTF-8 として正しいこと、未知のフィールドがないこと、JSON 値の後ろに余分なデータがないことを求める。

座標（x, y）は float32 BE で、映像に対する正規化座標（左上が 0, 0、右下が 1, 1）。NaN と 0..1 の範囲外は不正とする。

### 4.1 HELLO（0x01）

```json
{"version":1,"role":"helper","platform":"mock","capabilities":["text_input","input_echo"]}
```

| フィールド | 型 | 説明 |
|---|---|---|
| version | int（必須） | プロトコルバージョン。v1 では `1` |
| role | string | `gateway` または `helper` |
| platform | string | helper の場合は必須で `macos` / `linux-wayland` / `linux-x11` / `mock` のいずれか。gateway の場合は空 |
| capabilities | string[] | 最大 32 個。各要素は `[a-z0-9_]{1,32}`。未知の capability は受理して無視する |
| host_layout | string（省略可） | helper だけ（2026-12-19 追加）。helper が調べたホストのキー配列：`us`、`jp`、ほかの xkb の名前（`gb`、`us+dvorak` など）、わからなければ省略。印字できる ASCII で 64 バイトまで。ゲートウェイは `host-layout` が設定されていないときに使う（docs/CONFIGURATION.ja.md） |
| host_layout_from | string（省略可） | helper だけ。`host_layout` をどこから調べたか（ログ用。例：`mru-sources ibus:anthy -> sources xkb:jp`）。印字できる ASCII で 200 バイトまで |

既知の capability：`window_capture`（ウィンドウ単位の取得。予約、未実装）、`text_input`（TEXT を注入できる）、`clipboard`（2026-12-19 追加。クリップボードの共有。9.1 節）、`clipboard_files`（2026-12-20 追加。ファイルも。9.1 節）、`input_echo`（受け取った入力を CONTROL の input_echo で返す。モック用）、`capture_on_demand`（2026-12-15 追加。後述）、`text_method_select`（2026-12-15 追加。後述）、`cursor_metadata`（2026-12-15 追加。ホストのカーソルを CURSOR_SHAPE・CURSOR_STATE で送る。4.9・4.10 節）、`secure_input`・`input_counts`（2026-12-19 追加。9.2 節）、`capture_recreate`（2026-12-19 追加。9.3 節）、`secure_desktop`（2026-12-19 追加。9.4 節）、`sound`（2026-12-27 追加。9.5 節）、`fit_screen`（2026-12-28 追加。9.6 節）、`locks_out`（2026-12-28 追加。使い終わるとヘルパーが画面をロックし、端末からは解除できない。クライアントが知らせを出すだけで、ほかの動きは変わらない）、`text_field`（2026-12-28 追加。9.7 節）。

`capture_on_demand`：ヘルパーは、接続しただけでは画面の取得と入力の注入を始めず、CONTROL の `capture_start` を受けてから始め、`capture_stop`（または切断）で止める。ゲートウェイは、認証済みのクライアント（画面共有の WebSocket）が 1 つ以上になったときに `capture_start` を、0 になったときに `capture_stop` を送る。ヘルパーが再接続したときは、クライアントがいれば `capture_start` を送り直す。画面の取得をしていない間にヘルパーが受け取った入力は捨てる。宣言しないヘルパー（モックなど）には送らず、従来どおり接続中ずっと映像を受け取る。

`text_method_select`：ヘルパーは、確定文字列（TEXT）の入れ方をクライアントの操作で切り替えられる。入れ方は `ibus`（入力メソッドで確定文字列を渡す。クリップボードは使わない）と `clipboard`（クリップボードに入れて貼り付けキーを注入する。クリップボードを上書きする）。
- ヘルパーは、画面の取得の開始時（`capture_on_demand` なら `capture_start` の後。宣言しなければ接続の直後）と、`set_text_method` を受けるたびに、CONTROL の `text_method` で現在の方法（`method`）と使える方法（`methods`）を知らせる。使える方法は環境で決まる（IBus が使えなければ `["clipboard"]` だけ）。既定は `methods` の先頭
- ゲートウェイは、クライアントの control チャネルの `set_text_method` をそのまま中継し、ヘルパーからの `text_method` をクライアントへ中継する（最後の通知を覚えておき、control チャネルが開いたときにも送る）
- 切り替えはセッションの間だけ有効：ゲートウェイは、認証済みのクライアントが接続するたびに（リロードなどの置き換えを含む）`set_text_method`（`ibus`）を送り、既定に戻す。使えない方法を求められたヘルパーは方法を変えずに、現在の方法を知らせ直す
- 宣言しないヘルパーには `set_text_method` を送らない（ゲートウェイの送信側で拒否する）

ゲートウェイは受け取った HELLO を保持し、クライアントへ control チャネルで通知する。

HELLO の JSON は 4 KiB まで。

### 4.2 VIDEO_FRAME（0x02、helper → gateway）

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | `pts_us`：uint64 BE。表示時刻（マイクロ秒）。単調増加が望ましい |
| 8 | 1 | flags：bit0 = keyframe（IDR を含む）。それ以外のビットは 0 でなければならない |
| 9 | 残り | H.264 Annex-B の 1 アクセスユニット。`00 00 01` または `00 00 00 01` で始まること |

- IDR を含むアクセスユニットには SPS/PPS も含めること。途中から参加したピアが復号を始められるようにするため。
- AUD（NAL type 9）は含めても含めなくてもよい（ゲートウェイの RTP パケッタイザが除去する）。
- ゲートウェイは連続するフレームの `pts_us` の差を RTP タイムスタンプの進み幅に使う。差が取れないときは 33ms、上限は 1 秒。
- ゲートウェイはピアごとに上限付きの送信キュー（8 フレーム）を持つ。あふれたら次のキーフレームまでそのピア宛てのフレームを捨て、`keyframe_request` を送る（docs/ARCHITECTURE.md）。

### 4.3 MOTION（0x03、gateway → helper）

8 バイト固定。ポインタの移動（絶対座標）だけを表す。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 4 | x：float32 BE |
| 4 | 4 | y：float32 BE |

- クライアントからは再送なしのチャネル（motion）で届くため、途中が抜けることがある。次の MOTION で上書きされるので、ヘルパーは抜けを気にせず最新の座標へ移動すればよい。
- ボタンの状態は持たない（BUTTON で送る）。

### 4.4 BUTTON（0x07、gateway → helper）

17 バイト固定。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | seq：通し番号（uint64 BE。[5 章](#5-入力系メッセージの通し番号)） |
| 8 | 4 | x：float32 BE |
| 12 | 4 | y：float32 BE |
| 16 | 1 | buttons：変化後に押下中のボタン全体。bit0 = 左、bit1 = 右、bit2 = 中、bit3 = 戻る、bit4 = 進む（W3C の `PointerEvent.buttons` と同じ割り当て）。bit5〜7 は 0 |

- ヘルパーは、まずポインタを (x, y) へ移動してから、前回の buttons との差分で押下・解放を注入する。
- 押下・解放はこの座標で起きたものとして扱う（直前の MOTION が失われていても位置がずれない）。

### 4.5 WHEEL（0x08、gateway → helper）

20 バイト固定。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | seq：通し番号 |
| 8 | 4 | x：float32 BE |
| 12 | 4 | y：float32 BE |
| 16 | 2 | dx：int16 BE。1 ノッチ = 120。正は右方向 |
| 18 | 2 | dy：int16 BE。1 ノッチ = 120。正は下方向 |

- dx, dy が両方 0 のものは不正とする。

### 4.6 KEY（0x04、gateway → helper）

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | seq：通し番号 |
| 8 | 1 | flags：bit0 = down（1 なら押下、0 なら解放）。それ以外のビットは 0 |
| 9 | 1 | mods：bit0 = Shift、bit1 = Ctrl、bit2 = Alt、bit3 = Meta、bit4 = CapsLock。bit5〜7 は 0 |
| 10 | 1 | code_len |
| 11 | code_len | code：W3C `KeyboardEvent.code` 文字列（ASCII） |

- code の書式は `^[A-Z][A-Za-z0-9]{0,31}$`（例：`KeyA`、`ArrowLeft`、`F12`、`NumpadEnter`、`IntlRo`）。
- payload の長さは `11 + code_len` と一致しなければならない。
- OS 固有のキーコード（evdev、macOS の仮想キーコード）への変換は各ヘルパーが行う。変換表にない code はヘルパーがログに残して無視する（切断はしない）。
- mods は参考情報である。修飾キーそのものも KEY（例：`ShiftLeft`）として届くので、ヘルパーは原則として個々の KEY を注入する。

### 4.7 TEXT（0x05、gateway → helper）

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 8 | seq：通し番号 |
| 8 | 残り | 確定済みの文字列（UTF-8）。IME の compositionend や iPhone のソフトキーボードからの入力 |

- 文字列は 1〜**1024** バイト（v0 は 4096）。UTF-8 として不正なもの、および改行（U+000A）とタブ（U+0009）以外の制御文字（U+0000〜001F、U+007F〜009F）を含むものは不正とする。制御キーは KEY で送る。
- `text_input` capability を持たないヘルパーに TEXT を送ってはならない（ゲートウェイは送信前に確認し、該当する場合は破棄する）。

### 4.8 CONTROL（0x06）

JSON。`type` で種別を表す。未知の種別と、種別に合わないフィールドは不正とする。16 KiB まで。

| type | 向き | フィールド | 説明 |
|---|---|---|---|
| `keyframe_request` | gateway → helper | なし | 次のフレームを IDR にするよう求める |
| `set_video` | gateway → helper | width, height, fps | 解像度と fps の変更を求める |
| `release_all` | gateway → helper | なし | **（v1）** 押下中のキーとボタンをすべて解放するよう求める（[6 章](#6-押しっぱなし防止release_all)） |
| `video_info` | helper → gateway | width, height, fps, encoder（任意） | 現在の映像パラメータを知らせる。接続直後と変更時に送る。encoder は使っているエンコーダの名前（英小文字・数字・`_`・`-` で 32 文字まで。例 `vah264lpenc`、`x264enc`）。ゲートウェイはクライアントにそのまま渡し、画面隅に表示する（2026-12-14 追加。後方互換：省略してよく、`video_info` 以外の種別に付けると不正） |
| `input_echo` | helper → gateway | text（1〜256 バイト） | 受け取った入力の要約（モック用。`input_echo` capability） |
| `capture_start` | gateway → helper | なし | 画面の取得と入力の注入を始めるよう求める（`capture_on_demand` のヘルパーだけに送る。2026-12-15 追加） |
| `capture_stop` | gateway → helper | なし | 画面の取得と入力の注入を止めるよう求める（同上） |
| `set_text_method` | gateway → helper | method（`ibus` / `clipboard`） | 確定文字列の入れ方の切り替えを求める（`text_method_select` のヘルパーだけに送る。2026-12-15 追加） |
| `text_method` | helper → gateway | method、methods（1〜2 個、重複なし、method を含む） | 現在の確定文字列の入れ方と、使える方法（同上） |
| `set_cursor_mode` | gateway → helper | mode（`client` / `embedded`） | カーソルの描き方の切り替えを求める（`cursor_metadata` のヘルパーだけに送る。2026-12-15 追加） |
| `cursor_mode` | helper → gateway | mode、modes（1〜2 個、重複なし、mode を含む） | 現在のカーソルの描き方と、使える描き方。画面共有の開始時と変更時に送る（同上） |
| `ime_reverted` | helper → gateway | なし | ホストの入力ソース（IBus のグローバルエンジン）が外から変えられていたため、確定文字列を渡す前に y2-remote-commit に戻したことの知らせ（2026-12-19 追加）。戻すたびに送る。ゲートウェイはクライアントの control チャネルへ `{"type":"ime_reverted"}` を中継し、クライアントは接続ごとに一度だけ「ホストの入力ソースは使えません。日本語はこのデバイスの IME で変換・確定してください」と数秒出す。capability は要らない（送らないヘルパーとはこれまでどおり） |
| `text_undelivered` | helper → gateway | なし | ホストでフォーカスのある文字の入力先がないため、確定文字列を捨てたことの知らせ（helper-linux：IBus のエンジンにフォーカスのある入力先がない。2026-12-21 追加）。1 秒に 1 回まで。文字の中身は含まない。ゲートウェイはクライアントの control チャネルへ `{"type":"text_undelivered"}` を中継し（ログには出さない）、クライアントは「ホストで文字の入力欄が選ばれていないため、文字を送れませんでした」と数秒出す。capability は要らない |
| `scroll_pref` | helper → gateway | natural（真偽値、必須。ほかの種別では指定しない） | ホストのタッチパッドの「自然なスクロール」の設定（2026-12-15 追加）。ヘルパーは画面の取得の開始時に知らせる（読めなければ知らせない）。ゲートウェイはクライアントへ中継し、最後の通知を覚えておいて control チャネルが開いたときにも送る。クライアントは 2 本指のスクロールの向きをこれに合わせる |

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

`method` と `methods` は `set_text_method` と `text_method` 以外では指定できない（指定すれば不正なメッセージ）。`mode` と `modes` も同様に、`set_cursor_mode` と `cursor_mode` 以外では指定できない。

ゲートウェイは `keyframe_request` を 500ms に 1 回までに間引く。間引いた要求は捨てずに、間隔が空いた時点で 1 回だけ送る。

### 4.9 CURSOR_SHAPE（0x09、helper → gateway）

ホストのカーソルの形（`cursor_metadata` capability。2026-12-15 追加）。カーソルを映像に描き込まず、クライアントが手元で描くときに使う。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 4 | id（uint32 BE、0 以外。画像・大きさ・ホットスポットから作る識別子で、同じ id は同じ内容） |
| 4 | 2 + 2 | 幅・高さ（uint16 BE、1〜256 画素） |
| 8 | 2 + 2 | ホットスポット（uint16 BE、0 ≤ hx ≤ 幅、0 ≤ hy ≤ 高さ） |
| 12 | 4 + 4 | 表示の大きさ（float32 BE、映像の幅・高さに対する割合。0 より大きく 1 以下） |
| 20 | 残り | PNG（RGBA、アルファは乗算しない。32 KiB まで。IHDR の幅・高さは上の値と一致） |

- 表示の大きさは、元の形を映像に重ねたときの大きさ。映像を縮小して送っていても、ヘルパーが画像を縮小していても、クライアントはこの割合で描けば元の大きさになる
- 大きい形（256 画素を超える、または PNG が 32 KiB を超える）は、ヘルパーが半分ずつ縮小する。32 KiB は、ゲートウェイが base64 にした JSON を DataChannel の 1 メッセージ（64 KiB）で送れる大きさ
- ゲートウェイは PNG の署名と IHDR の大きさだけを確かめる（画素は展開しない）
- ヘルパーは、同じ id の形をくり返し送らない。ゲートウェイは id ごとに覚え（128 個まで）、クライアントへは id ごとに 1 回だけ送る

### 4.10 CURSOR_STATE（0x0A、helper → gateway）

ホストのカーソルの状態（同上）。

| オフセット | 長さ | 内容 |
|---|---|---|
| 0 | 1 | フラグ（bit0：表示する、bit1：ホスト側で動いた。ほかのビットは不正） |
| 1 | 4 | id（uint32 BE。表示するときは形の id、しないときは 0） |
| 5 | 4 + 4 | ホットスポットの位置（float32 BE、映像に対する正規化座標 0..1。表示しないときは最後の位置） |

- 「表示しない」は、カーソルが映像の外にある、隠れている、形が空、のいずれか。クライアントは描かない
- 「ホスト側で動いた」は、ヘルパーが最近（1 秒以内）注入したどの位置とも 3 画素より離れていること。ホストのマウスやアプリがカーソルを動かした。クライアントは、手元で操作している間は手元のポインタの位置に描き、この印があるときだけこの位置に描く
- ヘルパーは状態が変わったときだけ送る。ゲートウェイは 30 Hz までに間引く（間引いた分は最後の状態だけを送る）

## 5. 入力系メッセージの通し番号

BUTTON・WHEEL・KEY・TEXT（入力系メッセージ）は、先頭 8 バイトに通し番号（seq、uint64 BE）を持つ。

- 送信側（ゲートウェイ）は、**接続ごとに 1 から**、書き込む順に 1 ずつ増やして振る。MOTION・CONTROL は番号を消費しない。Go 実装では `Conn.Send` が自動で振る（呼び出し側が入れた値は上書きされる）。
- 受信側（ヘルパー）は、直前の番号 +1 でなければ（欠番・逆行・重複・0）不正として切断する。ストリームは信頼性があり順序も保たれるので、正しい実装でこれが起きることはない。
- 目的：クライアントからヘルパーまで、入力の順序が保たれていることを各段で確かめられるようにする。クライアント → ゲートウェイ間にも別の通し番号があり、ゲートウェイが検査する（docs/ARCHITECTURE.md）。IPC の番号はそれとは独立に振り直す（クライアントの接続が替わっても IPC の番号は続く）。
- ヘルパーはログに番号を残すと、取りこぼしや入れ替わりの調査に使える（モックは `#番号` を表示する）。

## 6. 押しっぱなし防止（release_all）

- ゲートウェイは、クライアントのピアが切断したとき・数秒のあいだ応答がないとき・input チャネルが閉じたとき・クライアントから release_all が届いたときに、CONTROL `release_all` を送る（直前の release_all 以降に入力を送っていなければ省略する）。
- ヘルパーは `release_all` を受けたら、自分が注入して未解放のキーとボタンをすべて解放する。押下状態はヘルパー自身が追跡する（ゲートウェイの状態を当てにしない）。
- **ヘルパーは IPC 接続が切れたときにも、release_all を待たずに自発的に全解放する**（ゲートウェイの異常終了に備える）。
- モックヘルパーは解放したキーとボタンを表示し、`input_echo` で `RELEASE_ALL keys=[...] buttons=[...]` を返す。

## 7. v0 との差分

| 項目 | v0 | v1 |
|---|---|---|
| HELLO の version | 0 | 1（v0 とはハンドシェイクで切断） |
| 0x03 | POINTER（13 バイト：x, y, buttons, wheel_x, wheel_y） | MOTION（8 バイト：x, y のみ） |
| ボタン | POINTER の buttons | BUTTON（0x07、通し番号つき、座標つき） |
| ホイール | POINTER の wheel_x / wheel_y | WHEEL（0x08、通し番号つき、座標つき。0, 0 は不正） |
| KEY | flags, mods, len, code | 先頭に seq（8 バイト）を追加 |
| TEXT | UTF-8 のみ、最大 4096 バイト | 先頭に seq（8 バイト）を追加、最大 1024 バイト |
| CONTROL | keyframe_request / set_video / video_info / input_echo | release_all（gateway → helper）を追加 |
| 通し番号の検査 | なし | 受信側が欠番・逆行で切断（5 章） |
| IPC 切断時 | 規定なし | ヘルパーが自発的に全解放（6 章） |

変更の理由（docs/ARCHITECTURE.md）：v0 では key と text が別々の DataChannel だったため、両者の順序が入れ替わることがあった（初期の確認で実際に発生）。また、再送なしの pointer チャネルにボタンの押下・解放を載せていたため、解放が失われると押しっぱなしになった。v1 では、失われてよい移動（MOTION）と、失われてはならず順序も大事な入力（BUTTON・WHEEL・KEY・TEXT）を分け、後者には通し番号を付けた。

## 8. 互換性

- 厳格で、未知のフィールド・種別・フラグはすべて切断の対象とする。
- 互換性のない変更をするときは `version` を上げる。バージョンが違えばハンドシェイクで切断される。
- capability を追加するだけなら互換である（未知の capability は無視される）。
- CURSOR_SHAPE・CURSOR_STATE・`cursor_mode` は、`cursor_metadata` を宣言したヘルパーだけが送る。宣言しないヘルパーとゲートウェイの組み合わせでは使われない。古いゲートウェイは未知の種別として切断するので、ヘルパーは、ゲートウェイの版を問わず宣言してよいとは限らない（ゲートウェイとヘルパーは同じリリースのものを使う）

## 9. 2026-12-19 の追加

次のものはプロトコル v1 の一部である（互換の追加。どれも、その capability を宣言したヘルパーとだけ使う。8 章のとおり、
ゲートウェイとヘルパーは同じリリースのものを使う）。

### 9.1 クリップボードの共有：CLIP_CONTROL（0x0B）と CLIP_DATA（0x0C）、capability `clipboard`

設計：[CLIPBOARD.ja.md](CLIPBOARD.ja.md)。どちらも両方向に流れる。ゲートウェイは、`clipboard` を宣言したヘルパーにだけ送り、
そのヘルパーからだけ受け取る。

capability `clipboard_files`（2026-12-20 追加）：ヘルパーはファイルもやり取りする。`clipboard` だけを宣言したヘルパーは、
文字と画像だけを共有する。そのときゲートウェイは、ヘルパーに送る方針（clip_policy）とクライアントに渡す方針の両方の一覧から
`file` を外し、ファイルのやり取りは申し出られない（今の Windows のヘルパー）。設定した方針そのものは変えない。

**CLIP_CONTROL** は JSON（4 章と同じく厳格。60 KiB まで）。`type` で種別を選ぶ。種別に属さないフィールドがあれば無効。

| type | 向き | フィールド | 内容 |
|---|---|---|---|
| `clip_policy` | gateway → helper | `policy`（必須） | 実際に効く方針：サーバーの設定と、つないでいる端末の制限の共通部分。ヘルパーの接続、`capture_start` の後、設定の変更、端末の制限の変更のときに送る |
| `clip_offer` | 送る側 → 受ける側 | `id`・`kind`・`items`（必須） | 転送の申し出。手元 → ホスト（ゲートウェイがクライアントの申し出を渡す）か、ホスト → 手元（ヘルパーが `clip_fetch` に同じ `id` で答える） |
| `clip_accept` | 受ける側 → 送る側 | `id` | 申し出を受ける。このあとデータが続く |
| `clip_reject` | 受ける側 → 送る側 | `id`・`reason` | `disabled`・`too_large`・`busy`・`locked`・`no_space`・`invalid`・`empty`・`secret` |
| `clip_end` | 送る側 → 受ける側 | `id` | データをすべて送った |
| `clip_done` | 受ける側 → 送る側 | `id`・`names`（任意） | 確かめて確定した。`names` は、手元からのファイルをホストで保存した名前（100 個まで） |
| `clip_abort` | どちらも | `id`・`reason` | `canceled`・`timeout`・`too_large`・`locked`・`disconnected`・`error` |
| `clip_available` | helper → gateway | `kind`・`items`・`secret`（どれも任意） | ホストのクリップボードが変わった。`kind`（と `items`）がなければ、共有できるものがない。`secret: true` は、秘密の印があって共有しない。中身は含まない |
| `clip_fetch` | gateway → helper | `id`・`kind` | ホストの今の中身のうち、その種類を送る（`clip_offer` か `clip_reject` で答える） |

- `id`：1〜2^31−1。`kind`：`text`・`image`（PNG）・`file`
- `items`：`{"size": バイト数, "name": "..."}` の並び。文字と画像は名前のない項目がちょうど 1 つで、大きさは 1 以上。ファイルは
  1〜100 個で、どれも名前（正しい UTF-8、1〜255 バイト、制御文字なし。受け取るヘルパーは、それでも名前を整える）があり、
  大きさは 0 以上
- `policy`：`to_host`・`to_client`（重複のない種類の並び。空なら止める。どちらも必須）、`max_text`（1 B〜16 MiB）、
  `max_image`（1 B〜256 MiB）、`max_file`（1 B〜4 GiB）、`max_files`（1〜100）、`max_total`（1 B〜16 GiB）、
  `rate`（256 KiB/s〜100 MiB/s）

**CLIP_DATA** はバイナリ：`id`（uint32 BE）、項目の番号（uint16 BE、100 未満）、項目の中の位置（uint64 BE）、続けて
1〜16384 バイトのデータ。クライアントの DataChannel `clipboard` のバイナリのメッセージも同じ形。

ゲートウェイが守らせる決まり（ヘルパーももう一度確かめる）：

- 向きごとに転送は 1 つ。同じ向きの 2 つめの申し出や取得は `busy`、もう一方の向きで使っている `id` は `invalid` で断る
- クライアントの申し出は、実際に効く方針（種類、大きさ、ファイルの数、合計）で確かめ、外れればゲートウェイ自身が断る
  （`disabled`・`too_large`）。ヘルパーの申し出は、クライアントの待っている `clip_fetch`（同じ `id` と `kind`）への答えで、
  クライアントの上限に収まらなければならない。外れれば両方に `clip_reject` を送る
- データは `clip_accept` の後だけ。項目の順に、どれも位置 0 から隙間も重なりもなく、申し出た大きさを超えない（空のファイルには
  データがない）。`clip_end` はすべてのバイトを送った後だけ。外れれば両方に向けて転送を中断する（`error`。大きさを超えたデータは
  `too_large`）
- 30 秒進まなければ、両方に `clip_abort` `timeout`。クライアントが切れたら、動いている転送をヘルパーに向けて `disconnected` で
  中断する。クライアントに向けて 4 MiB を超えてたまりそうなら、転送を中断する（`error`）
- 手元 → ホストのデータは、ゲートウェイが方針の `rate` に合わせて送る。ホスト → 手元は、ヘルパーが自分で速さを合わせる
- 転送のことはログに書かない。監査ログには、接続ごとに、終わった転送（`clip_done`）の数を向きと種類ごとに残すだけ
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

設計：[SECURE-INPUT.ja.md](SECURE-INPUT.ja.md)。CONTROL に次の種別を加える（4.8 節のほかのフィールドはあってはならない）。

| type | 向き | フィールド | 内容 |
|---|---|---|---|
| `input_scene` | helper → gateway | `scene`（必須）：`normal`・`locked`・`password`・`unknown` | `secure_input`。取り込みの始まりと、変わるたびに送る。ゲートウェイはクライアントに `{"type":"input_scene","scene":...}` を渡し、control チャネルが開いたときに最後のものをもう一度送る。ヘルパーが切れたときと取り込みが止まったときに忘れる。ログには書かない |
| `secure_input_refused` | helper → gateway | なし | `secure_input`。ホストの配列で打てない文字を断った（中身も数もない）。クライアントに `{"type":"secure_input_refused"}` を渡す。ログには書かない。ヘルパーが 2 つのとき（Windows）は、映像を出している側に加えて、入力を受けている側からも渡す（昇格した窓が前の間は、入力は secure のヘルパーへ行くが、映像は user のヘルパーのまま。2026-12-22） |
| `host_layout` | gateway → helper | `layout`（必須）：`us`・`jp` | `secure_input`。使っているホストのキー配列（設定の `host-layout`、またはヘルパーが見つけた配列）。ヘルパーの接続、`capture_start` の後、設定の変更のときに送る |
| `input_counts_request` | gateway → helper | なし | `input_counts`。前の要求からの数を求める |
| `input_counts` | helper → gateway | `counts`（必須）：`keys`・`text_ibus`・`text_ibus_chars`・`text_clipboard`・`text_clipboard_chars`・`secure_input_sends` | `input_counts`。要求の順に答える |
| `key_source` | gateway → helper | `source`（必須）：`direct`・`keyfield` | `input_counts`。続く KEY の出どころ。`direct` はクライアントのキーボードで押したキー、`keyfield` は鍵入力の欄から作ったキー。出どころが変わったときだけ、同じ順序の流れで KEY の直前に送る。どちらの側も、接続ごとと `capture_start` の後は `direct` から始める。ヘルパーは `keyfield` のキーを数えない |

`input_counts` を宣言したヘルパーとは、ゲートウェイはキーと確定文字列を自分では数えず、入力ごとの debug の行も書かない。
クライアントがつないだとき（数を 0 から始めるため。答えは捨てる。ほかの接続を置き換える接続では送らない）と、切れたときに
`input_counts_request` を送り、切れたときは答えを 500 ms まで待って、`client_disconnected` の `"input"` に加える。間に合わなければ、
ヘルパーの数を入れずに `"helper_counts": "missing"` を加える。宣言しないヘルパー（モック）とは、これまでどおりゲートウェイが数える。

### 9.3 ホストで画面共有が止められた：capability `capture_recreate`

| type | 向き | フィールド | 内容 |
|---|---|---|---|
| `capture_closed` | helper → gateway | `reason`（必須）：`external`・`repeated` | 画面共有のセッションが外から閉じられた（例：GNOME のトップバーの停止のボタン、Windows の印のボタン。Windows で印を出せないときも送る）。ヘルパーは動き続ける。`external`：次の `capture_start` で新しいセッションを作る。`repeated`：繰り返し閉じられたので、しばらく `capture_start` を断る |

ゲートウェイは、クライアントに `{"type":"capture_closed","reason":...}` を渡し、ログには理由だけを書く。**その後は、誰かが
クライアントで「再接続」を押す（`/ws?resume=1` につなぐ）まで、共有は止まったままにする**。迷うものは、見えないほうに倒す：

| 起きること | 共有 | 理由 |
|---|---|---|
| クライアントの画面を開いたまま | 止まったまま | ホストの側の人が止めた |
| ヘルパーの起動し直し・つなぎ直し | 止まったまま | 誰も頼んでいない |
| ゲートウェイの起動し直し | 止まったまま | 状態を監査ログの隣の `sharing-stopped` に残す。確かめられないときは、止まっているものとして扱う |
| 画面のひとりでのつなぎ直し、読み込み直し | 止まったまま | もう一度共有するという判断ではない。control チャネルが開くとゲートウェイが `capture_closed` を送るので、画面に理由が出る |
| 別の端末やブラウザーからの接続 | 止まったまま | つないだ人は、止められたことを知らないかもしれない。画面に出る |
| 「再接続」を押す（どの端末でも） | 再開 | はっきりした求め。止められたことを知らせたログインのセッションからだけ受け付ける（まだなら、もう一度知らせる）。5 分のうちに 3 回止められたら、ゲートウェイは（ヘルパーの伝えた理由にかかわらず）`repeated` を伝え、その後の 5 分間は共有を始めない。ヘルパーも断り、もう一度 `capture_closed` を送ることがある |

画面のロックでもセッションは閉じられ、同じ扱いになる。GNOME は先にセッションを閉じ、ロックの画面が出そろってから、ロックされたと
答える。ロックと停止のボタンを確実には区別できないので、ロックを解いても、ひとりでには再開しない。Linux のヘルパーは
`capture_closed` の後の 3 秒だけロックの状態を読み、その間にロックされていれば `input_scene` の `locked` を送る。クライアントの
知らせは、ロックが原因だと伝えるものに替わる。

ゲートウェイは `capture_closed` に `capture_stop` で答える。行き違いの `capture_start` で、また始まっていることがあるため。
取り込んでいないヘルパーは、これを無視する。`capture_closed` を送る前に接続が切れたときは、ヘルパーは次の `capture_start` で
始めずに、`capture_closed` を返す。

止まっている間、ゲートウェイは `capture_start` を送らず、ヘルパーが何を送っても映像を渡さない。監査ログには
`sharing_stopped`（`reason`）と `sharing_resumed`（`session`・`conn`・`remote`）を残す。取り込みを求めてから映像が一度も来ていない
ときは、`/ws?resume=1` でヘルパーにもう一度求める（始めるのに失敗していることがあるため）。

クライアントは、映像が今のものでなくなったら（共有が止められた、ヘルパーがいない、接続が切れた）すぐに覆い、新しいフレームが
来たら見せる。代わりに理由を出す：ホストで止められた、ヘルパーが接続していない、ホストがロックされている、ゲートウェイに
つながっていない。ヘルパーが理由を知らせたとき（`no_picture`、9.4 節）は、画面の消灯・画面収録の許可がない・取り込みの失敗も
分けて出す。知らせがなければ、この 3 つは 1 つの文にまとめる。

### 9.4 Windows と macOS：platform `windows`、確定文字列の方式 `keyevent`、capability `secure_desktop`

- HELLO の `platform` に `windows` を使える
- `set_text_method`・`text_method` で方式 `keyevent` を使える：確定文字列を Unicode のキーイベントで送る（macOS
  `CGEventKeyboardSetUnicodeString`、Windows `SendInput` の `KEYEVENTF_UNICODE`。クリップボードは使わない）。このとき `methods` は
  3 つまで。ゲートウェイの設定 `client-text-method` の値にはしない
- CONTROL `desktop`（helper → gateway、capability `secure_desktop`、フィールド `active`：真偽、必須）：ヘルパーのデスクトップ
  （Windows のロック画面と UAC の Winlogon のセキュアデスクトップ）が入力のデスクトップかどうか
  （[HELPER-WINDOWS.ja.md](HELPER-WINDOWS.ja.md) 1 章）。Windows のゲートウェイのサービスは、真の間、映像と入力をセキュア
  デスクトップのヘルパーとやりとりする（決定 D22・D23、HELPER-WINDOWS.ja.md 5 章）。クライアントには渡さない
- CONTROL `elevated_front`（helper → gateway、capability `secure_desktop`、フィールド `active`：真偽、必須。2026-12-21 追加、
  決定 D25）：セキュアデスクトップのヘルパーから見て、通常のデスクトップの前面に、昇格したプログラム（整合性レベルが medium
  より上）の窓があること。または、その窓がマウスのカーソルの下にあること（クリックはそこへ行く。マウスのボタンか修飾キーを押して
  いる間は変えない）。ゲートウェイは、その間、入力をセキュアデスクトップのヘルパー（UIPI に止められない）へ送り、映像は
  ヘルパー（user）のものを使い、ヘルパー（user）の `input_blocked` を出さないでおく。ゲートウェイにつながっている間、変わった
  ときに送る。始めは「昇格していない」とみなす。窓やプログラムの名前は決して含めない。ログにも書かず、クライアントにも渡さない
- CONTROL `input_blocked`（helper → gateway、capability なし、フィールド `active`：真偽、必須。2026-12-20 追加）：ヘルパーが
  入れる入力を、いまホストが捨てていること。Windows：ヘルパー（user）より整合性レベルの高いプロセス（管理者として動いている
  プログラム）の窓が前面にあり、UIPI によって、注入したマウスとキーの入力が、どこに向けたものでも捨てられる
  （[HELPER-WINDOWS.ja.md](HELPER-WINDOWS.ja.md) 4 章、D9）。画面共有の間、変わったときだけ送る。共有の始めは「捨てられていない」
  とみなす。窓やプログラムの名前は決して含めない。ゲートウェイは変化ごとにログに書き（`blocked=true|false`）、取得が止まるか
  ヘルパーが切れるまで状態を保ち、クライアントへ `{"type":"input_blocked","active":…}` を中継し、control チャネルが開いたときに
  `true` を送り直す。クライアントは、続いている間、知らせを出す
- CONTROL `no_picture`（helper → gateway、すべてのホスト、フィールド `reason`：必須。2026-12-28 追加）：画面共有を求められたのに
  映像がない理由。`permission`：システムが画面収録を許可していない（macOS）。`display_off`：画面が消えている（Linux、macOS）。
  `failed`：取り込みか符号化に失敗した。ヘルパーは、理由が分かるときだけ、HELLO で capability `no_picture` を宣言した
  ゲートウェイにだけ送る（古いゲートウェイは、知らない CONTROL を受け取ると接続を閉じるため）。エラーの文はヘルパーのログにだけ残す。
  ゲートウェイは、クライアントへ `{"type":"no_picture","reason":…}` を中継し、control チャネルが開いたときに送り直す。
  次の映像のフレームが来たら終わる（`reason` が空になる）。失敗した後、ヘルパーは接続を閉じるので、つなぎ直しても理由は残す

### 9.5 ホストの音：AUDIO_FRAME（0x0D）、capability `sound`

2026-12-27 追加。働きは [ARCHITECTURE.ja.md](ARCHITECTURE.ja.md#音) を見てください。

- CONTROL `set_sound`（gateway → helper。`active`：真偽値、必須）：端末がホストの音を求めている、または求めなくなった。`sound` を宣言したヘルパーにだけ送る。
  `active` が `true` になるまで、ヘルパーは何も取り込まない。画面共有は毎回、音なしで始まる。端末がまだ求めていれば、ゲートウェイがもう一度送る
- CONTROL `sound_state`（helper → gateway。`active`：真偽値、必須）：ヘルパーがいま音を送っているかどうか。`set_sound` への答えとして送り、取り込みがひとりでに終わったときにも送る。
  ゲートウェイはクライアントに中継する
- AUDIO_FRAME（helper → gateway）：時刻（マイクロ秒、uint64 BE。取り込みの始まりからの、音だけの時計）と、Opus のパケット 1 個（48 kHz、ステレオ、20 ms）。
  ゲートウェイはパケットの中身を変えずに渡す。どの端末も求めていないものは捨て、
  `active` が `false` の `set_sound` をもう一度送る（多くても 1 秒に 1 回）。`sound` を宣言していないヘルパーからのものは無視する

### 9.6 ホストの画面の大きさ：CONTROL `set_screen`、capability `fit_screen`

2026-12-28 追加。働きは [ARCHITECTURE.ja.md](ARCHITECTURE.ja.md#画面の大きさ) を見てください。

- 大きさを選べる仮想の画面を共有するヘルパーが、`fit_screen` を宣言する。helper-linux は、ゲートウェイがつながるたびにモニターの有無を見て決める
- `set_screen`（gateway → helper。`width` と `height`）：端末に合わせた大きさ。各辺は 320〜3840 の偶数で、全体で 3840 × 2160 画素まで。
  両方がなければ（0 × 0）、いつもの大きさ（`virtual-size`）。ゲートウェイがつなぐたびに、いつもの大きさから始まる
- ゲートウェイは、ヘルパーが持っている大きさと違うときに、`capture_start` の前に送る。画面を共有している間は、選んだ大きさどうしの変更なら `set_screen` だけを送り、
  いつもの大きさとの間の変更なら `capture_stop`・`set_screen`・`capture_start` を送る。ヘルパーは、新しい映像の大きさを `video_info` で知らせる
- クライアントは、`/ws?screen=幅x高さ`（正しくなければ、いつもの大きさ）と、control チャネルの `{"type":"set_screen","width":…,"height":…}` で求める。
  クライアントに送る `helper` には `fit_screen`（真偽値）が付く。聞くのは、いまの接続からのものだけ

### 9.7 ホストの入力欄のフォーカス：capability `text_field`

2026-12-28 追加。自前のキーボードを自動で出し入れするために使う（[SETTINGS.ja.md](SETTINGS.ja.md#自前のキーボード) の「自動で表示」）。

- CONTROL `watch_field`（gateway → helper。`active`：真偽値、必須）：入力欄にフォーカスがあるかを端末が知りたい、または知らなくてよくなった。
  `text_field` を宣言したヘルパーにだけ送り、`helper-trust = low` のときは送らない。`active` が `true` になるまで、ヘルパーは何も知らせない。
  画面共有は毎回、知らせない状態で始まる。端末がまだ求めていれば、ゲートウェイがもう一度送る
- CONTROL `text_field`（helper → gateway。`active`：真偽値、必須）：入力欄にフォーカスがあるかどうか。頼まれたときにすでにあればすぐに、その後は変わるたびに送る。
  欄やアプリのことは何も含めず、どちらの側もログに書かない。ゲートウェイは、求めた端末にだけ中継し（`{"type":"text_field","active":…}`）、
  それ以外は捨てる。Linux では IBus から分かるので、確定した文字の入れ方が IBus の間だけ使える

### 9.8 引き続き予定（設計のみ）

| 項目 | 設計の文書 | 要点 |
|---|---|---|
| Windows の名前付きパイプ | [HELPER-WINDOWS.ja.md](HELPER-WINDOWS.ja.md) 2 章 | 1 章のトランスポートの Windows 版。相手は UID ではなくパイプの相手のプロセスのトークンで確かめる |
| macOS のソケットの場所 | [HELPER-MACOS.ja.md](HELPER-MACOS.ja.md) 2 章 | `XDG_RUNTIME_DIR` の代わりに、利用者ごとの一時のディレクトリ |
