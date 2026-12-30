# helper-macos：macOS のヘルパーの設計

[English](HELPER-MACOS.md)

**状態：所有者が確認済み（2026-12-19）。実装中（未公開）。** 最小バージョン：macOS 14（D1）。
macOS と Windows に共通の決定は [PLATFORMS.md](PLATFORMS.ja.md) に記載しています。
**（要確認）** の付いた項目は、実装の前か途中に実機の Mac で確認する前提です。

## 1. コンポーネント

```
 Browser ── WebRTC ── gateway (Go, LaunchAgent) ── Unix socket (IPC v1) ── Y2RemoteHelper.app (Swift, LaunchAgent)
                                                                              ├ ScreenCaptureKit (screen, per display)
                                                                              ├ VideoToolbox (H.264)
                                                                              └ CGEvent (input), NSPasteboard (clipboard)
```

| コンポーネント | 言語 | 権限 |
|---|---|---|
| ゲートウェイ | Go（Linux と同じコード。cgo なし） | ネットワークだけ。TCC の権限なし |
| helper-macos（`Y2RemoteHelper.app`） | Swift、システムのフレームワークだけ（サードパーティのパッケージなし） | TCC：画面収録とシステムオーディオ録音（Screen & System Audio Recording）、Mac の操作の許可（macOS のバージョンによって名前が異なる。5 章） |

- TCC は権限をコード署名の識別子に与えるため、ヘルパーは署名付きの**アプリバンドル**（`LSUIElement`、Dock のアイコンなし）にします。
  単体のコマンドラインのバイナリは、起動元（たとえばターミナル）の権限を引き継いでしまいます
- どちらもログイン中のユーザーとして、そのユーザーの `gui/<uid>` ドメインの LaunchAgent として動作します（7 章）。root で動作するものはありません

## 2. IPC

- Linux と同じ IPC v1 と同じ規則です（[IPC.md](IPC.ja.md)）：ヘルパーが待ち受け、ゲートウェイが接続する。同時に接続できるゲートウェイは 1 つ、
  厳格な解析、同じ上限とタイムアウト
- ソケット：`<per-user temporary directory>/y2-remote/helper.sock`。ディレクトリは
  `confstr(_CS_DARWIN_USER_TEMP_DIR)` で取得します（`/var/folders/…/T/` の下、0700、所有者はユーザー）。ゲートウェイ（Go、cgo なし）は、
  起動時に 1 回 `/usr/bin/getconf DARWIN_USER_TEMP_DIR` を実行して同じパスを取得します。パス全体が
  `sun_path`（macOS では 104 バイト）に収まらない場合は、どちらも分かりやすいメッセージを表示して起動しません。まとめると
  `confstr(_CS_DARWIN_USER_TEMP_DIR)/y2-remote/helper.sock` です（ヘルパーでは `Y2IPC` モジュールの
  `SocketPaths.defaultHelperSocket()`。`-socket PATH` で変更できます）
- ディレクトリは 0700、ソケットは 0600、シンボリックリンクは使用不可、古いソケットはソケットである場合だけ削除する（Linux と同じ）
- 接続相手の検証：受け付けたソケットで `getpeereid()` を使用し、UID が異なる場合は切断します。
  任意の強化 **（要確認）**：接続相手の監査トークンからコード署名も検証する
  （`SecCodeCreateWithAuditToken` → ゲートウェイの指定要件（designated requirement））。両方が Developer ID で署名されるようになれば有効です
- HELLO：`platform` = `macos`、capability は `text_input`、`capture_on_demand`、`text_method_select`、
  `cursor_metadata`、`secure_input`、`input_counts`、`capture_recreate`、`clipboard`、`clipboard_files`、`host_layout` = `us` または `jp`（5 章）

## 3. 画面の取得とエンコード

- **ScreenCaptureKit**（`SCShareableContent` → `SCContentFilter(display:excludingWindows:)` → `SCStream`）を使用します。
  CGDisplayStream と `CGDisplayCreateImage` は、現在の macOS では廃止されています
- ストリームの設定：取得するディスプレイのピクセルサイズを、要求された映像のサイズ（`set_video`）に合わせて縮小する、
  要求された fps から `minimumFrameInterval` を設定する、フレームを変換なしでエンコーダーに渡せるようにピクセル形式は `420v`（NV12）、
  デバイス側でカーソルを描画する方式では `showsCursor = false`（映像に描き込む方式では `true`）、`queueDepth` は小さくする（3〜5）
- **VideoToolbox** の `VTCompressionSession`：H.264 Constrained Baseline（`kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel`）、
  `RealTime = true`、`AllowFrameReordering = false`、ビットレートとキーフレームの間隔は Linux と同じ。
  `keyframe_request` → `kVTEncodeFrameOptionKey_ForceKeyFrame`。使用できる場合はハードウェアでエンコードします
- 出力は AVCC です。ヘルパーはこれを Annex-B に変換し、IPC の仕様のとおり、すべての IDR の前に SPS/PPS を置きます。
  `pts_us` はサンプルの表示時刻から取得します
- 共有の間、ヘルパーは画面をオンのままにし（`PreventUserIdleDisplaySleep`）、開始時にオフの場合はオンにします（D21）。
  ScreenCaptureKit はオフになっているディスプレイを一覧に表示せず、取得中にオフになると取得が終了するためです。共有の間に誰かが画面を
  オフにした場合は、ゲートウェイが再接続し、画面は再びオンになります。ディスプレイを閉じていて、ほかにディスプレイがない場合、映像は表示されません。
  Mac のロックは妨げません
- 取得に失敗すると、ヘルパーは理由をゲートウェイに通知し（`no_picture`、IPC.ja.md の 9.4 節）、ページに表示されます。画面収録が許可されていない、
  画面がオフになっている、そのほか、の 3 つです。エラーの文は、ヘルパーのログにだけ記録されます
- ディスプレイの選択：既定はメインのディスプレイ（`-monitor primary` と同じ）です。オプションで、ID を指定して別のディスプレイを選択できます
- **macOS 15 以降（要確認）：** システムの選択画面を通さずに画面を取得するアプリには、定期的に確認が表示されます
  （"… is requesting to bypass the system private window picker"）。無人で使用する場合、この確認はホストの画面に表示されます。
  Apple はリモートデスクトップのアプリ向けにエンタイトルメント（`com.apple.developer.persistent-content-capture`、
  申請して付与される）を用意しています。これを取得するまでは、確認が表示されている間も画面の取得が続く場合に限り、y2-remote そのものを通して
  リモートで承認できます（要確認）。続かない場合は、Mac の前にいる人が承認する必要があります

## 4. カーソル

- 形状：`NSCursor.currentSystem`（画像とホットスポット）をカーソルの頻度で読み取り、画像のハッシュを比較して変化を検出します。
  Linux と同じ ID と上限で CURSOR_SHAPE（PNG）として送信します **（macOS 14/15 での API を要確認）**
- 位置：`CGEvent(source: nil)?.location`（グローバル座標、ポイント）を、取得しているディスプレイの正規化座標に変換して、
  CURSOR_STATE として送信します
- 形状を読み取れない場合、ヘルパーは `embedded` 方式（`showsCursor = true`）だけを提供します（y2-capture のない Linux と同じ）

## 5. 入力

- `CGEvent.post(tap: .cghidEventTap)` で注入します。Mac を操作する許可が必要です。システム設定の「プライバシーとセキュリティ」での名前は、
  macOS 26 までは**アクセシビリティ**、27.0 から 27.2 は「Device Control and Data Access」（報道による）、27.3 からは
  **システムとアプリの保護の上書き**（System & App Protection Override）です。27.3 の「アクセシビリティ」は支援技術のアプリ専用です
  （[Apple](https://support.apple.com/ja-jp/149699)）。27.3 で確認したこと：許可するときにパスワードか Touch ID を求められ、
  ヘルパーを再起動しなくても、すぐに入力が有効になります
- 27.3 では、選択したアプリだけに限定し、アプリごとに「最初に確認」か「いつでも」を選択することもできます。リモート操作には、すべてのアプリの
  許可（英語の画面では "Bypass System Protections"）が必要です。アプリごとの許可で注入したイベントが通るかは、確認していません **（要確認）**
- **座標**：正規化した値（0..1）→ 取得しているディスプレイのグローバル座標（ポイント）での枠：
  `x = frame.minX + nx × frame.width`、`y = frame.minY + ny × frame.height`（CoreGraphics のグローバル座標、原点は
  メインのディスプレイの左上）。Retina の倍率が影響するのは画面の取得（ピクセル）だけで、入力（ポイント）には影響しません
- **ボタン**：左、右、中（`otherMouseDown` のボタン 2）、戻る・進む（ボタン 3 と 4）。ダブルクリックには
  `kCGMouseEventClickState` が必要です。ヘルパーが自分でクリックを数えます（同じボタンで、システムのダブルクリックの間隔以内、
  かつ前のクリックから数ポイント以内）
- ドラッグ：ボタンを押している間の移動は、`mouseMoved` ではなく `leftMouseDragged` などで送信します
- **ホイール**：`CGEvent(scrollWheelEvent2Source:units: .pixel, …)`。既定では 1 ノッチ（120）＝ 80 ポイントです
  （`-wheel-pixels` で変更できます）。クライアントは映像の 100 ピクセルごとに 1 ノッチを送信するため、表示内容が指の動きに追従します
- **キー**：W3C の `code` → macOS の仮想キーコード（`kVK_*`）の表を使用します。修飾キーは `flagsChanged` で送信し、
  ヘルパーはすべてのイベントに修飾キーのフラグを付けます。JIS のキー：`IntlYen` → `kVK_JIS_Yen`、`IntlRo` → `kVK_JIS_Underscore`、
  `Lang1` → `kVK_JIS_Kana`、`Lang2` → `kVK_JIS_Eisu`。Meta ↔ Command（クライアントが送信するとおり）
- **キーボードの種類と配列**：仮想キーコードから入力される文字は、現在のキーボードの配列**と**キーボードの種類（ANSI、ISO、JIS）で決まります。
  ヘルパーは、キーボードの種類が JIS の場合（`KBGetLayoutType(LMGetKbdType()) == kKeyboardJIS`）は `host_layout` = `jp`、
  それ以外の場合は `us` と通知し、注入するキーのイベントに同じキーボードの種類（`kCGKeyboardEventKeyboardType`）を設定して、
  結果が通知した配列と一致するようにします（JIS キーボードの MacBook Air、macOS 27.3 で確認）
- **Mac の JIS キーボードが PC の JIS キーボードと異なるのは `\` だけです**：共通の表 `ipc/keychars`（`jp`）は PC（xkb）の配列に従い、
  `\` は「ろ」のキーです。Mac では、「ろ」のキーは Shift があってもなくても `_`、円記号のキーは `¥` と `|` で、`\` は Option＋円記号です
  （macOS 27.3 で確認）。ヘルパーがパスワード入力欄に入力するときと、クライアントの「キー入力」の欄では、Mac の `\` に Option＋円記号を使用します。
  クライアントの自前のキーボードも、この 2 つのキーの文字を Mac に合わせます
- `release_all`：Linux と同じく、ヘルパーが押したすべてのキーとボタンの解放を送信します

## 6. 確定文字列（日本語）

Linux では、確定文字列を IBus（文字列を確定するエンジン）で入力しています。macOS での選択肢：

| 選択肢 | 方法 | 利点 | 欠点 |
|---|---|---|---|
| A. Unicode のキーイベント | キーの押下と解放の組に `CGEventKeyboardSetUnicodeString`（1 イベントにつき UTF-16 で 20 単位まで。長い文字列は分割する） | インストール不要。ほとんどの Cocoa のアプリで動作する | 日本語の入力メソッドが有効なとき、イベントをキー入力として扱うおそれがある **（要確認）**：その場合、ヘルパーは、入力している間だけ `TISSelectInputSource` で入力ソースを ABC/US に切り替え、後で元に戻す（IBus のエンジンの切り替えと同じ）。アプリによっては（ターミナル、Java、一部の Electron のアプリ）扱いが異なるおそれがある |
| B. 独自の入力メソッド | `~/Library/Input Methods` にインストールする InputMethodKit のバンドル。ヘルパーが文字列を（XPC で）渡し、入力メソッドがクライアントの `insertText` を呼び出す | 本物の日本語入力と同じ経路。入力メソッドが動作するところであればどこでも動作する | ユーザーがシステム設定で一度有効にする必要がある。署名と保守の対象のバンドルが 1 つ増える。プログラムからの切り替えが必要 |
| C. クリップボードと ⌘V | 既存の `clipboard` 方式 | ほぼどこでも動作する | クリップボードを上書きする |

決定（D2）：**A、代替手段として C**。B は実機でのテストの後に評価することがあります。
IPC の確定文字列の入力方式の名前は Linux の仕組みに由来しています（`ibus`、`clipboard`）。A には独自の名前 `keyevent` を付け、
`set_text_method` と `text_method` で指定できる値に追加します（クライアントは「直接入力」と表示します）。Windows も、Unicode の `SendInput` の方式に
同じ名前を使用します。

実装（helper-macos）：

- 提供する方式：`keyevent` を先頭に、`clipboard` を選択できるようにします（`-text-method auto`、既定）。`-text-method keyevent`
  または `clipboard` では、その 1 つだけを提供します。`ibus`（ゲートウェイの既定）を要求された場合は、現在の方式のままにします
- `keyevent` の文字列は、`input_counts` で `text_keyevent`・`text_keyevent_chars` として数えます（0 の場合は省略）
- `clipboard`：文字列は、ペーストボードのマーカーの型 `io.github.y2remote.marker`（Linux の `application/x-y2-remote` に相当）と、
  `org.nspasteboard.TransientType`・`org.nspasteboard.ConcealedType` を付けて書き込み、クリップボードの管理ソフトが保存しないようにします。
  ヘルパーが消去するのは、ペーストボードの変更回数が自分の書き込みのときのままの場合だけです（D12）。クリップボードの共有
  （CLIPBOARD.md）でも同じマーカーを使用します
- A で述べた `TISSelectInputSource` での入力ソースの切り替えは、まだ実装していません。実機でのテストで、日本語の入力メソッドが
  イベントを横取りすると分かった場合に追加します

### 安全な入力（[SECURE-INPUT.md](SECURE-INPUT.ja.md)）

- パスワード入力欄は Secure Event Input を有効にします。ヘルパーは、注入のたびに `IsSecureEventInputEnabled()` を確認します
  （場面 `password`）。画面がロックされている間（`CGSessionCopyCurrentDictionary` → `CGSSessionScreenIsLocked`）は、場面は
  `locked` です。D5 により、最初のバージョンでは、ログインウインドウに入力する代わりに、そこでの入力を拒否します
- `password` の場面では、確定文字列をホストの配列（JIS/US。共通の表 `ipc/keychars` を `kVK_*` に対応付ける）のキーコードとして
  入力します。Unicode の文字列のイベントも、クリップボードも使用しません。入力できない文字は `secure_input_refused` で拒否します。
  件数の記録とログは SECURE-INPUT.md に従います（内容も、文字やキーの数も記録しません）

## 7. 起動：LaunchAgent、ファイル

- `~/Library/LaunchAgents/io.github.y2remote.gateway.plist` と `…helper.plist` を、
  `launchctl bootstrap gui/<uid>` で読み込みます。ヘルパーには `LimitLoadToSessionType = Aqua`（GUI のログインセッションでだけ）、
  `KeepAlive`（異常終了の後に再起動）、`ThrottleInterval = 1`、`Umask = 63`（0077）、ヘルパーには `ProcessType = Interactive`
- テンプレート：`helper-macos/launchd/io.github.y2remote.helper.plist` と `…gateway.plist`（`@HOME@` を置き換える。
  先に `~/Library/Logs/y2-remote/` を作成する）。アプリバンドルは `helper-macos/scripts/make-app.sh` で作成します（Info.plist と
  entitlements は `helper-macos/Resources/`。`keychars.json` は `Contents/Resources` にコピーする）。CI は macOS のランナーでこれを実行し、
  `Y2RemoteHelper.zip` を成果物としてアップロードします
- ファイル：設定とパスキーは `~/Library/Application Support/y2-remote/`（0700）、状態と監査ログは
  `…/y2-remote/state/`、ログは `~/Library/Logs/y2-remote/`（エージェントの stdout/stderr）
- TLS（直接 TLS 構成）：証明書と鍵のパスはゲートウェイの設定で指定し、既定は
  `~/Library/Application Support/y2-remote/tls/`（0700）です。ゲートウェイは共通のファイルの規則（SR-09）で所有者と権限を検証します。
  macOS では、鍵を読み取れるのはユーザーだけです（Linux のような共有のグループはありません）
- アプリには GUI のログインセッションが必要です：ヘルパーは、ログインウインドウや、ログインしていても
  コンソールのユーザーでないユーザー（ファストユーザスイッチ）では動作しません。ゲートウェイは動作を続け、ヘルパーが接続していないことを
  クライアントに通知します

## 8. 物理画面

リモートで行った操作は、すべて Mac に接続されたディスプレイに表示されます。

- ディスプレイのない Mac（例：ディスプレイなしで使用する Mac mini）：何も表示されませんが、macOS が画面を取得するにはディスプレイが必要です
  **（要確認）**：モニターがなくてもフレームバッファを用意する Mac もあれば、HDMI のダミープラグが必要な Mac もあります
- ディスプレイのある Mac（例：MacBook）：取得している物理画面をオフにする公開 API も、仮想ディスプレイを作成する公開 API もありません
  （`CGVirtualDisplay` は非公開です。使用すると壊れやすく、公証の審査も通過できなくなります）。
  最初のバージョンではこれを受け入れてドキュメントに記載します。内蔵ディスプレイを暗くする方法は採用できません。画面の取得がディスプレイの状態に従うためです
- 決定（D10）：物理画面は受け入れてドキュメントに記載します
- 決定（D5）：最初のバージョンはロック画面を扱いません：注入したイベントはログインウインドウに届かず、
  ロック画面の取得も制限されています **（要確認）**。推奨：Mac がロックされている間は使用しない
- 実機でまだ確認していないこと **（要確認）**：ロック中に送信したキーの扱い。ほかのユーザーに切り替えている間のクライアントの表示。
  Mac の Tailscale のアドレスで待ち受けるゲートウェイと、そのときに macOS が「ローカルネットワーク」の許可を求めるか
  （テストはループバックのアドレスで行い、その場合は必要ありません）

## 9. ほかの人の Mac でのテスト

原則：専用の**標準**のアカウント（ここでは `y2test`）、そのアカウントにだけ公開鍵による SSH、Tailscale は使用しない、
そのアカウントのホームフォルダーの外には何もインストールしない、すべて後で削除できること。

**準備（Linux の開発用のホストで）**

```sh
ssh-keygen -t ed25519 -f ~/.ssh/y2test_mac -C y2test-mac   # パスフレーズ付き。テストの間は ssh-agent が保持する
cat ~/.ssh/y2test_mac.pub                                   # Mac に置く公開鍵
```

**準備（Mac で、その管理者が行う）**

1. 「システム設定」→「ユーザとグループ」（Users & Groups）→「ユーザを追加」（Add User）：アカウントの種類は**「標準」**（Standard）、名前は `y2test`
2. 「システム設定」→「一般」→「共有」→「リモートログイン」（Remote Login）：オン。(i) →「アクセスを許可」で「これらのユーザのみ」（Allow access for: Only these users）→ `y2test` だけ。
   「リモートユーザにディスクへのフルアクセスを許可」（Allow full disk access for remote users）はオフにする
3. そのアカウントの SSH でのパスワードによるログインを無効にする：`/etc/ssh/sshd_config.d/200-y2test.conf`（管理者、`sudo`）
   ```
   Match User y2test
       PasswordAuthentication no
       KbdInteractiveAuthentication no
       AllowTcpForwarding local
       X11Forwarding no
   ```
4. Mac の前で一度 `y2test` としてログインし、公開鍵を記述した `~/.ssh/authorized_keys`（0600、`~/.ssh` は 0700）を作成する
   （USB メモリや共有のメモからコピーする。機密情報ではありません）
5. 開発用のホストから：`ssh -i ~/.ssh/y2test_mac y2test@<mac-lan-address>`。パスワードを求められた場合は、手順 3 か 4 が失敗しています

**ビルドとインストール**（Mac には Xcode をインストールしない：Command Line Tools のインストールはシステム全体に影響するため）

- アプリは GitHub Actions（macOS のランナー）でビルドし、成果物としてダウンロードしてから、`scp` で
  `~y2test/Applications/`（`/Applications` ではない）にコピーします。scp でコピーしたファイルには隔離属性（quarantine）が付きません
- 決定（D4）：アプリは、Mac の上で `/usr/bin/codesign`（macOS に含まれる。Command Line Tools は不要）で**アドホックに**
  署名し直します：`codesign --force --deep --options runtime --sign - ~/Applications/Y2RemoteHelper.app`。
  TCC は権限を署名に関連付け、アドホック署名はビルドのたびに変わるため、新しいビルドのたびに、Mac の前で画面収録と
  アクセシビリティの権限を付与し直す必要があります（先に古い項目を削除する）。そのため、テスト用のビルドはまとめて行います
- 画面収録とアクセシビリティの権限は、Mac の前で `y2test` のセッションで付与します。管理者のパスワードが必要になることがあります
  **（要確認）**。SSH 経由ではできません
- テストの間は、`y2test` がコンソールのユーザーである必要があります（7 章）
- 接続：ゲートウェイは Mac のループバックで待ち受け（ローカルの構成、TLS なし）、開発用のホストがポートを転送します：
  `ssh -N -L 18443:127.0.0.1:18443 -L 18444:127.0.0.1:18444 y2test@<mac>`。ブラウザで
  `http://localhost:18443/` を開きます。WebRTC はトンネルを通る ICE の TCP の候補を使用します（両端で同じポート番号）

**片付け（Mac の管理者が行う）**

1. 「リモートログイン」をオフにし、`/etc/ssh/sshd_config.d/200-y2test.conf` を削除する
2. 「ユーザとグループ」→ `y2test` とそのホームフォルダーを削除する（アプリ、LaunchAgent、キーチェーン、設定も削除されます）
3. `tccutil reset ScreenCapture io.github.y2remote.helper` と `tccutil reset Accessibility io.github.y2remote.helper`
   （削除したアカウントの項目は、通常はアカウントと一緒に削除されます **（要確認）**）

## 10. 配布

**決定（2026-12-23）**：macOS 版はまだ配布しません。配布には Apple Developer Program が必要で、その登録は保留です。
登録なしでできることは済ませておき、署名をいつでも開始できるようにします。

- **`.pkg`**（`packaging/macos/`。macOS の上で `build-pkg.sh` が作成する）：1 人のユーザー用に、管理者権限なしでインストールします
  - `~/Applications/Y2RemoteHelper.app` と、`~/Applications/y2-remote/`（ゲートウェイ、`y2-remotectl`、web のクライアント、
    `y2-remote-agents`）。プログラムはすべてユニバーサル（arm64 と x86_64）です
  - 初めてインストールしたときは、何も起動しません。`~/Applications/y2-remote/y2-remote-agents start` で 2 つの LaunchAgent を配置し、
    その場で起動します。以後はログインのたびに起動します。`stop` で解除し、`status` で状態を表示します
  - アップデートのときは、エージェントを使用している場合は再起動します。ファイルを置き換えられたプログラムを macOS が停止するためです。
    接続中のデバイスは切断されます
  - `y2-remote-agents uninstall` はプログラムを削除し、`~/Library/Application Support/y2-remote`（設定、パスキー、監査ログ）は
    残します
  - CI で作成し、ランナーの上でインストール・アップデート・アンインストールをテストします（`test-pkg.sh`）
- **Hardened Runtime**：3 つのプログラムすべてで、例外なしで有効にします。entitlement は必要ありません。画面収録と
  アクセシビリティはユーザーが与える許可で、Go のプログラムは JIT も署名のないライブラリも使用しません
- **署名と公証**：Developer ID の証明書を指定すると、`build-pkg.sh` が署名と公証を行います。リリースのワークフローは、
  リポジトリにシークレット（名前は `release.yml` に記載）がある場合は実行し、ない場合は省略します
- 証明書がない場合は、アドホックで署名します。この場合、ダウンロードしたパッケージは、ユーザーがシステム設定の
  「プライバシーとセキュリティ」で許可するまで macOS が開くことを拒否します。画面収録とアクセシビリティの許可も、アップデートのたびに
  やり直しになります。古い項目は両方の一覧にオンのまま残りますが、効果はありません。「−」で削除してから Y2RemoteHelper を追加し直します。
  すべてのバージョンを同じ証明書で署名すれば、許可は維持されます（macOS 27.3 で、自己署名の証明書で確認）
- Homebrew の cask には、公証済みのアプリが必要です（Homebrew は Gatekeeper を通過しない cask を段階的に廃止しています）

## 11. macOS でのセキュリティの規則

| 規則 | macOS での対応 |
|---|---|
| SR-01 ループバックの両方のアドレス | ゲートウェイの共通のコード |
| SR-02、04、05、07、08、11、25 | ゲートウェイとクライアントの共通のコード |
| SR-03 Go のバージョンの固定、govulncheck | CI の macOS のジョブも同じ Go のバージョンを使用する。ヘルパーはサードパーティの Swift のパッケージを使用しない |
| SR-06 すばやい再起動 | `KeepAlive` と `ThrottleInterval = 1` |
| SR-09 ファイルの安全な扱い | `ipc/safefile` は darwin でもビルドできる（`O_NOFOLLOW`、開いた記述子での検証）。Swift のヘルパーは、状態のファイルと受信したファイルに、`open(2)`/`fstat(2)` で同じ規則を適用する |
| SR-13 ビルドの証明 | リリースの成果物にビルドの証明（attestation）を付ける。リリースには署名と公証 |
| SR-14 サービスの強化 | 両方のバイナリに Hardened Runtime（JIT なし、署名のないメモリの例外なし）、`Umask` 0077、最小限のエンタイトルメント。ゲートウェイの App Sandbox は評価する（必要なのはネットワークと自分のファイルだけ） |
| SR-19 GUI でマークアップを使用しない | 将来の設定アプリに適用する（SwiftUI の `Text` に verbatim の文字列） |
