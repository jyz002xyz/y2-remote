# helper-macos：macOS のヘルパーの設計

[English](HELPER-MACOS.md)

**状態：持ち主が確認済み（2026-12-19）。実装中（骨組み）。** 最低の版：macOS 14（D1）。
macOS と Windows に共通の決定は [PLATFORMS.md](PLATFORMS.ja.md) にあります。
**（要確認）** の付いた項目は、実装の前か途中に実機の Mac で確かめる前提です。

## 1. 部品

```
 Browser ── WebRTC ── gateway (Go, LaunchAgent) ── Unix socket (IPC v1) ── Y2RemoteHelper.app (Swift, LaunchAgent)
                                                                              ├ ScreenCaptureKit (screen, per display)
                                                                              ├ VideoToolbox (H.264)
                                                                              └ CGEvent (input), NSPasteboard (clipboard)
```

| 部品 | 言語 | 権限 |
|---|---|---|
| ゲートウェイ | Go（Linux と同じコード。cgo なし） | ネットワークだけ。TCC の権限なし |
| helper-macos（`Y2RemoteHelper.app`） | Swift、システムのフレームワークだけ（サードパーティのパッケージなし） | TCC：画面収録とシステムオーディオ録音（Screen & System Audio Recording）、Mac の操作の許可（macOS の版で名前が違う。5 章） |

- TCC は権限をコード署名の識別子に与えるため、ヘルパーは署名付きの**アプリのバンドル**（`LSUIElement`、Dock のアイコンなし）にします。
  素のコマンドラインのバイナリは、起動したもの（たとえばターミナル）の権限を引き継いでしまいます
- どちらもログイン中の利用者として、その利用者の `gui/<uid>` ドメインの LaunchAgent として動きます（7 章）。root で動くものはありません

## 2. IPC

- Linux と同じ IPC v1 と同じ規則です（[IPC.md](IPC.ja.md)）：ヘルパーが待ち受け、ゲートウェイが接続する。同時に接続できるゲートウェイは 1 つ、
  厳密な解析、同じ上限と時間切れ
- ソケット：`<per-user temporary directory>/y2-remote/helper.sock`。ディレクトリは
  `confstr(_CS_DARWIN_USER_TEMP_DIR)` で得ます（`/var/folders/…/T/` の下、0700、持ち主は利用者）。ゲートウェイ（Go、cgo なし）は、
  起動時に一度 `/usr/bin/getconf DARWIN_USER_TEMP_DIR` を実行して同じパスを得ます。パス全体が
  `sun_path`（macOS では 104 バイト）に収まらなければ、どちらも分かりやすいメッセージを出して起動しません。まとめると
  `confstr(_CS_DARWIN_USER_TEMP_DIR)/y2-remote/helper.sock` です（ヘルパーでは `Y2IPC` モジュールの
  `SocketPaths.defaultHelperSocket()`。`-socket PATH` で変えられる）
- ディレクトリは 0700、ソケットは 0600、シンボリックリンクは不可、古いソケットはソケットである場合だけ消す（Linux と同じ）
- 相手の確認：受け付けたソケットで `getpeereid()` を使い、UID が違えば切断します。
  任意の強化 **（要確認）**：相手の監査トークンからコード署名も確かめる
  （`SecCodeCreateWithAuditToken` → ゲートウェイの指定要件（designated requirement））。両方が Developer ID で署名されるようになれば役に立ちます
- HELLO：`platform` = `macos`、機能は `text_input`、`capture_on_demand`、`text_method_select`、
  `cursor_metadata`、`secure_input`、`input_counts`、`capture_recreate`、`clipboard`、`clipboard_files`、`host_layout` = `us` または `jp`（5 章）

## 3. 画面の取得とエンコード

- **ScreenCaptureKit**（`SCShareableContent` → `SCContentFilter(display:excludingWindows:)` → `SCStream`）。
  CGDisplayStream と `CGDisplayCreateImage` は、今の macOS では廃止されています
- ストリームの設定：取得するディスプレイのピクセルの大きさを、求められた映像の大きさ（`set_video`）に合わせて縮める、
  求められた fps から `minimumFrameInterval`、フレームを変換なしでエンコーダーに渡せるようピクセル形式は `420v`（NV12）、
  手元でカーソルを描く方式では `showsCursor = false`（映像に描き込む方式では `true`）、`queueDepth` は小さく（3〜5）
- **VideoToolbox** の `VTCompressionSession`：H.264 Constrained Baseline（`kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel`）、
  `RealTime = true`、`AllowFrameReordering = false`、ビットレートとキーフレームの間隔は Linux と同じ。
  `keyframe_request` → `kVTEncodeFrameOptionKey_ForceKeyFrame`。使えればハードウェアのエンコードを使います
- 出力は AVCC です。ヘルパーはこれを Annex-B に変え、IPC の求めるとおり、すべての IDR の前に SPS/PPS を置きます。
  `pts_us` はサンプルの表示時刻から得ます
- 共有の間、ヘルパーは画面を点けたままにし（`PreventUserIdleDisplaySleep`）、始めるときに消えていれば点けます（D21）。
  ScreenCaptureKit は消えているディスプレイを一覧に出さず、取得中に消えると取得が終わるためです。共有の間に誰かが画面を
  消したときは、ゲートウェイがつなぎ直し、画面はまた点きます。ふたを閉じていて、ほかにディスプレイがなければ、映像は出ません。
  Mac のロックは妨げません
- 取得に失敗すると、ヘルパーは理由をゲートウェイに知らせ（`no_picture`、IPC.ja.md の 9.4 節）、ページに出ます。画面収録の許可がない、
  画面が消えている、そのほか、の 3 つです。エラーの文は、ヘルパーのログにだけ残ります
- ディスプレイの選択：既定はメインのディスプレイ（`-monitor primary` と同じ）。オプションで、ID を指定して別のディスプレイを選べます
- **macOS 15 以降（要確認）：** システムの選択画面を通さずに画面を取得するアプリには、定期的に確認が出ます
  （"… is requesting to bypass the system private window picker"）。無人で使う場合、この確認はホストの画面に出ます。
  Apple はリモートデスクトップのアプリ向けにエンタイトルメント（`com.apple.developer.persistent-content-capture`、
  申請して付与される）を用意しています。これを得るまでは、確認が出ている間も取得が続く場合に限り、y2-remote そのものを通して
  遠隔で承認できます（要確認）。続かない場合は、Mac の前にいる人が承認する必要があります

## 4. カーソル

- 形：`NSCursor.currentSystem`（画像とホットスポット）をカーソルの頻度で読み、画像のハッシュを比べて変化を検出します。
  Linux と同じ ID と上限で CURSOR_SHAPE（PNG）として送ります **（macOS 14/15 での API を要確認）**
- 位置：`CGEvent(source: nil)?.location`（グローバル座標、ポイント）を、取得しているディスプレイの正規化座標に変えて、
  CURSOR_STATE として送ります
- 形を読めない場合、ヘルパーは `embedded` 方式（`showsCursor = true`）だけを提供します（y2-capture のない Linux と同じ）

## 5. 入力

- `CGEvent.post(tap: .cghidEventTap)` で注入します。Mac を操作する許可が要ります。システム設定の「プライバシーとセキュリティ」での名前は、
  macOS 26 までは**アクセシビリティ**、27.0 から 27.2 は「Device Control and Data Access」（報道による）、27.3 からは
  **システムとアプリの保護の上書き**（System & App Protection Override）です。27.3 の「アクセシビリティ」は支援技術のアプリ専用です
  （[Apple](https://support.apple.com/ja-jp/149699)）。27.3 で確かめたこと：許可するときにパスワードか Touch ID を求められ、
  ヘルパーを起動し直さなくても、すぐに入力が効きます
- 27.3 では、選んだアプリだけに限り、アプリごとに「最初に確認」か「いつでも」を選ぶこともできます。遠隔操作には、すべてのアプリの
  許可が要ります。アプリごとの許可で注入したイベントが通るかは、確かめていません **（要確認）**
- **座標**：正規化した値（0..1）→ 取得しているディスプレイのグローバル座標（ポイント）での枠：
  `x = frame.minX + nx × frame.width`、`y = frame.minY + ny × frame.height`（CoreGraphics のグローバル座標、原点は
  メインのディスプレイの左上）。Retina の倍率が関わるのは取得（ピクセル）だけで、入力（ポイント）には関わりません
- **ボタン**：左、右、中（`otherMouseDown` のボタン 2）、戻る・進む（ボタン 3 と 4）。ダブルクリックには
  `kCGMouseEventClickState` が要ります。ヘルパーが自分でクリックを数えます（同じボタンで、システムのダブルクリックの間隔以内、
  かつ前のクリックから数ポイント以内）
- ドラッグ：ボタンを押している間の移動は、`mouseMoved` ではなく `leftMouseDragged` などで送ります
- **ホイール**：`CGEvent(scrollWheelEvent2Source:units: .pixel, …)`。既定では 1 ノッチ（120）＝ 80 ポイント
  （`-wheel-pixels` で変えられる）。クライアントは映像の 100 ピクセルごとに 1 ノッチを送るので、中身が指についてきます
- **キー**：W3C の `code` → macOS の仮想キーコード（`kVK_*`）の表。修飾キーは `flagsChanged` で送り、
  ヘルパーはすべてのイベントに修飾キーのフラグを付けます。JIS のキー：`IntlYen` → `kVK_JIS_Yen`、`IntlRo` → `kVK_JIS_Underscore`、
  `Lang1` → `kVK_JIS_Kana`、`Lang2` → `kVK_JIS_Eisu`。Meta ↔ Command（クライアントが送るとおり）
- **キーボードの種類と配列**：仮想キーコードから出る文字は、今のキーボードの配列**と**キーボードの種類（ANSI、ISO、JIS）で決まります。
  ヘルパーは、キーボードの種類が JIS のとき（`KBGetLayoutType(LMGetKbdType()) == kKeyboardJIS`）は `host_layout` = `jp`、
  それ以外は `us` と知らせ、注入するキーのイベントに同じキーボードの種類（`kCGKeyboardEventKeyboardType`）を設定して、
  結果が知らせた配列と合うようにします（JIS キーボードの MacBook Air、macOS 27.3 で確認）
- **Mac の JIS キーボードが PC の JIS キーボードと違うのは `\` だけです**：共通の表 `ipc/keychars`（`jp`）は PC（xkb）の配列に従い、
  `\` は「ろ」のキーです。Mac では、「ろ」のキーは Shift があってもなくても `_`、円記号のキーは `¥` と `|` で、`\` は Option＋円記号です
  （macOS 27.3 で確認）。ヘルパーがパスワードの欄に打つときと、クライアントのキー入力の欄では、Mac の `\` に Option＋円記号を使います。
  クライアントの自前のキーボードも、この 2 つのキーの文字を Mac に合わせます
- `release_all`：Linux と同じく、ヘルパーが押したすべてのキーとボタンの解放を送ります

## 6. 確定文字列（日本語）

Linux では、確定文字列を IBus（文字列を確定するエンジン）で入れています。macOS での選択肢：

| 選択肢 | 方法 | 利点 | 欠点 |
|---|---|---|---|
| A. Unicode のキーイベント | キーの押下と解放の組に `CGEventKeyboardSetUnicodeString`（1 イベントにつき UTF-16 で 20 単位まで。長い文字列は分ける） | インストール不要。ほとんどの Cocoa のアプリで動く | 日本語の入力メソッドが有効なとき、イベントをキー入力として扱うおそれがある **（要確認）**：その場合ヘルパーは、入れている間だけ `TISSelectInputSource` で入力ソースを ABC/US に切り替え、後で戻す（IBus のエンジンの切り替えと同じ）。アプリによっては（ターミナル、Java、一部の Electron のアプリ）扱いが違うおそれがある |
| B. 独自の入力メソッド | `~/Library/Input Methods` に入れる InputMethodKit のバンドル。ヘルパーが文字列を（XPC で）渡し、入力メソッドがクライアントの `insertText` を呼ぶ | 本物の日本語入力と同じ経路。入力メソッドが動くところならどこでも動く | 利用者がシステム設定で一度有効にする必要がある。署名と保守の対象のバンドルが 1 つ増える。プログラムからの切り替え |
| C. クリップボードと ⌘V | 既存の `clipboard` 方式 | ほぼどこでも動く | クリップボードを上書きする |

決定（D2）：**A、代わりの手段として C**。B は実機での試験の後に評価することがあります。
IPC の文字列の入れ方の名前は Linux の仕組みにちなんでいます（`ibus`、`clipboard`）。A には独自の名前 `keyevent` を付け、
`set_text_method` と `text_method` の許される値に加えます（クライアントは「直接入力」と表示します）。Windows も、Unicode の `SendInput` の方式に
同じ名前を使います。

実装（helper-macos）：

- 提供する方式：`keyevent` を先頭に、`clipboard` を選べるようにします（`-text-method auto`、既定）。`-text-method keyevent`
  または `clipboard` では、その 1 つだけを提供します。`ibus`（ゲートウェイの既定）を求められたら、今の方式のままにします
- `keyevent` の文字列は、`input_counts` で `text_keyevent`・`text_keyevent_chars` として数えます（0 のときは省く）
- `clipboard`：文字列は、ペーストボードの印の型 `io.github.y2remote.marker`（Linux の `application/x-y2-remote` に当たる）と、
  `org.nspasteboard.TransientType`・`org.nspasteboard.ConcealedType` を付けて書き、クリップボードの管理ソフトが残さないようにします。
  ヘルパーが消すのは、ペーストボードの変更の回数が自分の書き込みのときのままの場合だけです（D12）。クリップボードの共有
  （CLIPBOARD.md）でも同じ印を使います
- A で述べた `TISSelectInputSource` での入力ソースの切り替えは、まだ実装していません。実機での試験で、日本語の入力メソッドが
  イベントを横取りするとわかれば加えます

### 安全な入力（[SECURE-INPUT.md](SECURE-INPUT.ja.md)）

- パスワードの欄は Secure Event Input を有効にします。ヘルパーは、注入のたびに `IsSecureEventInputEnabled()` を確かめます
  （場面 `password`）。画面がロックされている間（`CGSessionCopyCurrentDictionary` → `CGSSessionScreenIsLocked`）は、場面は
  `locked` です。D5 により、最初の版では、ログインウインドウに入力する代わりに、そこでの入力を拒否します
- `password` の場面では、確定文字列をホストの配列（JIS/US。共通の表 `ipc/keychars` を `kVK_*` に対応づける）のキーコードとして
  入力します。Unicode の文字列のイベントも、クリップボードも使いません。打てない文字は `secure_input_refused` で拒否します。
  数えることと記録することは SECURE-INPUT.md に従います（中身も、文字やキーの数も残さない）

## 7. 起動：LaunchAgent、ファイル

- `~/Library/LaunchAgents/io.github.y2remote.gateway.plist` と `…helper.plist` を、
  `launchctl bootstrap gui/<uid>` で読み込みます。ヘルパーには `LimitLoadToSessionType = Aqua`（GUI のログインセッションでだけ）、
  `KeepAlive`（異常終了の後に再起動）、`ThrottleInterval = 1`、`Umask = 63`（0077）、ヘルパーには `ProcessType = Interactive`
- 雛形：`helper-macos/launchd/io.github.y2remote.helper.plist` と `…gateway.plist`（`@HOME@` を置き換える。
  先に `~/Library/Logs/y2-remote/` を作る）。アプリのバンドルは `helper-macos/scripts/make-app.sh` で作ります（Info.plist と
  entitlements は `helper-macos/Resources/`。`keychars.json` は `Contents/Resources` に写す）。CI は macOS のランナーでこれを実行し、
  `Y2RemoteHelper.zip` を成果物として上げます
- ファイル：設定とパスキーは `~/Library/Application Support/y2-remote/`（0700）、状態と監査ログは
  `…/y2-remote/state/`、ログは `~/Library/Logs/y2-remote/`（エージェントの stdout/stderr）
- TLS（TLS を直接使う構成）：証明書と鍵のパスはゲートウェイの設定で指定し、既定は
  `~/Library/Application Support/y2-remote/tls/`（0700）。ゲートウェイは共通のファイルの規則（SR-09）で持ち主と権限を確かめます。
  macOS では、鍵は利用者だけが読めます（Linux のような共有のグループはありません）
- アプリには GUI のログインセッションが要ります：ヘルパーは、ログインウインドウや、ログインしていても
  コンソールの利用者でない利用者（ファストユーザスイッチ）では動きません。ゲートウェイは動き続け、ヘルパーがつながっていないことを
  クライアントに知らせます

## 8. 物理画面

遠隔で行った操作は、すべて Mac につながったディスプレイに映ります。

- ディスプレイのない Mac（例：ディスプレイなしで使う Mac mini）：何も映りませんが、macOS が画面を取得するにはディスプレイが要ります
  **（要確認）**：モニタがなくてもフレームバッファを用意する Mac もあれば、HDMI のダミープラグが要る Mac もあります
- ディスプレイのある Mac（例：MacBook）：取得している物理画面を消す公開の API も、仮想ディスプレイを作る公開の API もありません
  （`CGVirtualDisplay` は非公開です。使うと壊れやすく、公証の審査も通せなくなります）。
  最初の版はこれを受け入れて文書に記します。内蔵ディスプレイを暗くするのは選択肢になりません。取得がディスプレイの状態に従うためです
- 決定（D10）：物理画面は受け入れて文書に記します
- 決定（D5）：最初の版はロック画面を扱いません：注入したイベントはログインウインドウに届かず、
  ロック画面の取得も制限されています **（要確認）**。推奨：Mac がロックされている間は使わない
- 実機でまだ確かめていないこと **（要確認）**：ロック中に送ったキーの扱い。ほかの利用者に切り替えている間のクライアントの表示。
  Mac の Tailscale のアドレスで待ち受けるゲートウェイと、そのときに macOS が「ローカルネットワーク」の許可を求めるか
  （試験はループバックのアドレスで行い、そこでは要りません）

## 9. ほかの人の Mac での試験

原則：専用の**標準**のアカウント（ここでは `y2test`）、そのアカウントにだけ公開鍵による SSH、Tailscale は使わない、
そのアカウントのホームフォルダーの外には何も入れない、すべて後で消せること。

**準備（Linux の開発用のホストで）**

```sh
ssh-keygen -t ed25519 -f ~/.ssh/y2test_mac -C y2test-mac   # パスフレーズ付き。試験の間は ssh-agent が保持する
cat ~/.ssh/y2test_mac.pub                                   # Mac に置く公開鍵
```

**準備（Mac で、その管理者が行う）**

1. 「システム設定」→「ユーザとグループ」（Users & Groups）→「ユーザを追加」（Add User）：アカウントの種類は**「標準」**（Standard）、名前は `y2test`
2. 「システム設定」→「一般」→「共有」→「リモートログイン」（Remote Login）：オン。(i) →「アクセスを許可」で「これらのユーザのみ」（Allow access for: Only these users）→ `y2test` だけ。
   「リモートユーザにディスクへのフルアクセスを許可」（Allow full disk access for remote users）はオフにする
3. そのアカウントの SSH でのパスワードのログインを無効にする：`/etc/ssh/sshd_config.d/200-y2test.conf`（管理者、`sudo`）
   ```
   Match User y2test
       PasswordAuthentication no
       KbdInteractiveAuthentication no
       AllowTcpForwarding local
       X11Forwarding no
   ```
4. Mac の前で一度 `y2test` としてログインし、公開鍵を入れた `~/.ssh/authorized_keys`（0600、`~/.ssh` は 0700）を作る
   （USB メモリや共有のメモからコピーする。秘密ではありません）
5. 開発用のホストから：`ssh -i ~/.ssh/y2test_mac y2test@<mac-lan-address>`。パスワードを求められたら、手順 3 か 4 が失敗しています

**ビルドとインストール**（Mac には Xcode を入れない：Command Line Tools のインストールはシステム全体に及ぶため）

- アプリは GitHub Actions（macOS のランナー）でビルドし、成果物としてダウンロードしてから、`scp` で
  `~y2test/Applications/`（`/Applications` ではない）にコピーします。scp でコピーしたファイルには検疫（quarantine）の属性が付きません
- 決定（D4）：アプリは、Mac の上で `/usr/bin/codesign`（macOS に含まれる。Command Line Tools は不要）で**アドホックに**
  署名し直します：`codesign --force --deep --options runtime --sign - ~/Applications/Y2RemoteHelper.app`。
  TCC は権限を署名に結び付け、アドホック署名はビルドのたびに変わるため、新しいビルドのたびに、Mac の前で画面収録と
  アクセシビリティの権限を与え直す必要があります（先に古い項目を消す）。そのため、試験用のビルドはまとめて行います
- 画面収録とアクセシビリティの権限は、Mac の前で `y2test` のセッションで与えます。管理者のパスワードが要ることがあります
  **（要確認）**。SSH 越しにはできません
- 試験の間は、`y2test` がコンソールの利用者である必要があります（7 章）
- 接続：ゲートウェイは Mac のループバックで待ち受け（ローカルの構成、TLS なし）、開発用のホストがポートを転送します：
  `ssh -N -L 18443:127.0.0.1:18443 -L 18444:127.0.0.1:18444 y2test@<mac>`。ブラウザで
  `http://localhost:18443/` を開きます。WebRTC はトンネルを通る ICE の TCP の候補を使います（両端で同じポート番号）

**片付け（Mac の管理者が行う）**

1. 「リモートログイン」をオフにし、`/etc/ssh/sshd_config.d/200-y2test.conf` を消す
2. 「ユーザとグループ」→ `y2test` とそのホームフォルダーを削除する（アプリ、LaunchAgent、キーチェーン、設定も消えます）
3. `tccutil reset ScreenCapture io.github.y2remote.helper` と `tccutil reset Accessibility io.github.y2remote.helper`
   （削除したアカウントの項目は、ふつうはアカウントと一緒に消えます **（要確認）**）

## 10. 配布

**決定（2026-12-23）**：macOS 版はまだ配布しません。配布には Apple Developer Program が要り、その登録は保留です。
登録なしでできることは済ませておき、署名をいつでも始められるようにします。

- **`.pkg`**（`packaging/macos/`。macOS の上で `build-pkg.sh` が作る）：1 人の利用者に、管理者なしで入れます
  - `~/Applications/Y2RemoteHelper.app` と、`~/Applications/y2-remote/`（ゲートウェイ、`y2-remotectl`、web のクライアント、
    `y2-remote-agents`）。プログラムはすべてユニバーサル（arm64 と x86_64）です
  - 初めて入れたときは、何も起動しません。`~/Applications/y2-remote/y2-remote-agents start` で 2 つの LaunchAgent を置き、
    今と、次からのログインのたびに起動します。`stop` で外し、`status` で状態を見ます
  - 更新のときは、エージェントを使っていれば起動し直します。ファイルを入れ替えられたプログラムを macOS が止めるためです。
    接続中の端末は切れます
  - `y2-remote-agents uninstall` はプログラムを消し、`~/Library/Application Support/y2-remote`（設定、パスキー、監査ログ）は
    残します
  - CI で作り、ランナーの上でインストール・更新・削除を試します（`test-pkg.sh`）
- **Hardened Runtime**：3 つのプログラムすべてで、例外なしで有効にします。entitlement は要りません。画面収録と
  アクセシビリティは利用者が与える許可で、Go のプログラムは JIT も署名のないライブラリも使いません
- **署名と公証**：Developer ID の証明書を渡せば、`build-pkg.sh` が署名と公証をします。リリースのワークフローは、
  リポジトリに秘密（名前は `release.yml` にある）があれば行い、なければ飛ばします
- 証明書がないときは、アドホックで署名します。この場合、ダウンロードしたパッケージは、利用者がシステム設定の
  「プライバシーとセキュリティ」で許可するまで macOS が開かせません。画面収録とアクセシビリティの許可も、更新のたびに
  やり直しになります。古い項目は両方の一覧にオンのまま残りますが、効きません。「−」で消してから Y2RemoteHelper を加え直します。
  すべての版を同じ証明書で署名すれば、許可は残ります（macOS 27.3 で、自己署名の証明書で確認）
- Homebrew の cask には、公証済みのアプリが要ります（Homebrew は Gatekeeper を通らない cask を段階的に外しています）

## 11. macOS でのセキュリティの規則

| 規則 | macOS では |
|---|---|
| SR-01 ループバックの両方のアドレス | ゲートウェイの共通のコード |
| SR-02、04、05、07、08、11、25 | ゲートウェイとクライアントの共通のコード |
| SR-03 Go の版の固定、govulncheck | CI の macOS のジョブも同じ Go の版を使う。ヘルパーはサードパーティの Swift のパッケージを使わない |
| SR-06 すばやい再起動 | `KeepAlive` と `ThrottleInterval = 1` |
| SR-09 ファイルの安全な扱い | `ipc/safefile` は darwin でもビルドできる（`O_NOFOLLOW`、開いた記述子での確認）。Swift のヘルパーは、状態のファイルと受け取ったファイルに、`open(2)`/`fstat(2)` で同じ規則を使う |
| SR-13 来歴 | リリースの成果物にビルドの来歴の証明（attestation）を付ける。リリースには署名と公証 |
| SR-14 サービスの強化 | 両方のバイナリに Hardened Runtime（JIT なし、署名のないメモリの例外なし）、`Umask` 0077、最小限のエンタイトルメント。ゲートウェイの App Sandbox は評価する（必要なのはネットワークと自分のファイルだけ） |
| SR-19 GUI でマークアップを使わない | 将来の設定のアプリに当てはまる（SwiftUI の `Text` に verbatim の文字列） |
