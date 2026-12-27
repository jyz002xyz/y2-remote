# helper-windows：Windows 版の設計

[English](HELPER-WINDOWS.md)

**状態：持ち主が確認済み（2026-12-19）。試用版として実装済み。** 使い方は [WINDOWS.ja.md](WINDOWS.ja.md)、macOS と Windows に
共通の決定は [PLATFORMS.ja.md](PLATFORMS.ja.md) にあります。
**（要確認）** と付けた項目は、試験用の仮想マシンで確かめる前提です。
対象：Windows 11（x64）。ロック画面と UAC の確認画面（セキュアデスクトップ）は、最初の版から扱います。

## 1. 部品と権限

```
                          (no channel between the gateway and the launcher)
 Browser ── WebRTC ── gateway service ─────────── named pipes (IPC v1) ───────────┐
                      NT SERVICE\y2-remote-gateway                                  │
                                                                                    ▼
                      launcher service (LocalSystem) ── starts/stops ──► per console session:
                      session events only                                 ├ helper (user)   : Default desktop, runs as the logged-in user
                                                                          └ helper (secure) : Winlogon desktop, runs as SYSTEM in that session
```

| 部品 | アカウント | 役割 | 通信の相手 |
|---|---|---|---|
| **ゲートウェイ**（サービス `y2-remote-gateway`） | 仮想アカウント `NT SERVICE\y2-remote-gateway`（管理者でも SYSTEM でもない） | WebRTC、WebAuthn、セッション、監査ログ。Linux と同じ Go のコード | ブラウザ（ネットワーク）、helper（helper のパイプに接続する） |
| **ランチャー**（サービス `y2-remote-launcher`） | LocalSystem | コンソールセッションを追い（`SERVICE_CONTROL_SESSIONCHANGE`、`WTSGetActiveConsoleSessionId`）、そのセッションの 2 つの helper を、インストール先のディレクトリにある固定のコマンドラインで起動・停止し、終了したら起動し直すことだけ | なし。パイプもソケットも持たず、ゲートウェイから読む設定もない |
| **helper（user）** | コンソールセッションの対話ユーザー（`WTSQueryUserToken`） | `winsta0\Default` での画面の取得と入力、確定文字列、クリップボード、カーソル | ゲートウェイ（helper がパイプを作る） |
| **helper（secure）** | コンソールセッションの中の SYSTEM（ランチャーのトークンを複製し、`TokenSessionId` を設定）、特権を減らしたもの（6 章） | `winsta0\Winlogon` が入力のデスクトップである間だけの、画面の取得と入力：ロック画面、サインイン画面、UAC の確認画面、Ctrl+Alt+Del の画面。通常のデスクトップへの入力は、昇格したプログラムの窓が前面かマウスのカーソルの下にある間だけ（D25、4 章） | ゲートウェイ（helper がパイプを作る） |

- helper を 2 つにする理由：セキュアデスクトップには SYSTEM（と Winlogon）しか触れませんが、作業の大半（エンコード、
  クリップボード、文字の入力、利用者のアプリ）は SYSTEM を必要としません。分けることで SYSTEM のコードを小さく保ち、
  helper（user）を利用者自身の権限で動かせます。代わりの案は、入力のデスクトップを追う 1 つの helper を SYSTEM で動かす方法
  （VNC 系の道具でよく使われる方法）です。こちらは単純ですが、すべてを SYSTEM で動かすことになります。**決定（D6）：helper を 2 つにする。**
  制限付きのトークンで動く SYSTEM の helper は、セキュアデスクトップだけを扱います。
- 誰もサインインしていないとき（再起動の後）は、helper（secure）だけが動きます（サインイン画面は Winlogon の
  デスクトップにあるため）。これで、リモートからマシンにサインインできます
- ゲートウェイは、誰かがサインインしているかどうかに関係なく動きます。インストール先のディレクトリ（`%ProgramFiles%\y2-remote`）は
  管理者だけが書き込めるので、ランチャーが起動するのは管理者がインストールした実行ファイルだけです

### デスクトップの切り替え

- helper（secure）は、入力のデスクトップを 100 ms ごとに調べ（`OpenInputDesktop` + `GetUserObjectInformation(UOI_NAME)`）、
  新しい CONTROL のメッセージ `desktop`（`{"type":"desktop","active":true|false}`）で知らせます
- ゲートウェイは、そのセッションの 2 つの helper とのつながりを両方とも保ちます。映像と入力は、デスクトップが有効なほうの helper とやり取りし、
  もう一方には `capture_stop` を送ります。切り替えのたびに、押下中のキーとボタンを解放します（`release_all`）
- `set_video`、`keyframe_request`、クライアントの設定は、有効になったほうの helper に送ります。クライアントからは
  1 本の続いた映像に見えます（切り替えのたびにキーフレームが続きます）
- IPC に新しく加える項目（実装するときに IPC.ja.md に加える）：HELLO の能力 `secure_desktop`、CONTROL の `desktop`
  （helper → ゲートウェイ）

## 2. 名前付きパイプでの IPC

- パイプの名前：`\\.\pipe\y2-remote-<session id>-user` と
  `\\.\pipe\ProtectedPrefix\Administrators\y2-remote-<session id>-secure`。`ProtectedPrefix\Administrators` の下の名前は、
  Windows が管理者と SYSTEM にしか作らせないので、ほかのアカウントは helper（secure）の名前を先に取れません。各 helper は、自分のパイプを
  `FILE_FLAG_FIRST_PIPE_INSTANCE`（先に誰かがその名前を作っていれば失敗する）、`PIPE_REJECT_REMOTE_CLIENTS`、同時の接続は 1 つ
  （名前が空く間がないよう、次を待つインスタンスをもう 1 つ持つ）、ゲートウェイのサービス SID（`NT SERVICE\y2-remote-gateway` の
  `S-1-5-80-…`）と SYSTEM と helper 自身のアカウントだけを許す DACL で作ります
- helper（user）は管理者ではないので、守られた名前を作れません。ほかのアカウントに名前を取られていたら、警告をログに出し、
  空くまで待ちます。受け入れた限界：その間は、通常のデスクトップをリモートで使えません。名前を取ったアカウントには何も届きません
  （次のとおり、ゲートウェイが helper を確かめるため）
- **helper がゲートウェイを確かめる**：相手を識別のレベルで偽装してトークンを読みます。トークンのユーザーが
  ゲートウェイのサービス SID でなければ切断します
- **ゲートウェイが helper を確かめる**：helper のプロセスは開かずに確かめます（ゲートウェイのサービスのアカウントは、
  サインインしている利用者のプロセスを開けず、セッションにサインインしている利用者を問い合わせることもできません）。
  セッションがアクティブなコンソールのセッションであること（セッションの切り替えの間と、リモートデスクトップなどほかの
  セッションは通さない）、パイプの所有者が想定の種類のアカウント（`-user` なら人の利用者のアカウント、`-secure` なら
  SYSTEM）であること（helper は所有者を自分の利用者に明示します）、`GetNamedPipeServerSessionId` がそのセッションで
  あること、`GetNamedPipeServerProcessId` のイメージのパス（プロセスのハンドルなしで読める
  `SystemProcessIdInformation`）がインストール先のディレクトリの中にあること。これで、ほかのローカルのユーザーが
  パイプの名前を先に取ること（取られると、持ち主のキー入力を受け取られるおそれがある）を防ぎます。そのような
  プロセスは、コンソールのセッションの外か、インストール先の外の実行ファイルで動くためです。受け入れた限界：利用者用の
  helper は、アカウントではなくセッションと実行ファイルで見分けるため、コンソールの前の人が自分のセッションで helper
  の実行ファイルを別のアカウントとして起こした場合は区別できません。断った相手は、ゲートウェイのログに警告として出します
- フレームの区切り、HELLO、上限、厳密な解析は、IPC v1 とまったく同じです。helper（secure）の IPC の解析部は、SYSTEM で動く
  主な攻撃面なので、CI でファズテスト（`go test -fuzz`）を行います
- ゲートウェイの管理用のパイプ（登録、設定）`\\.\pipe\y2-remote-admin`：使えるのは、昇格した管理者だけです。
  DACL は Administrators にだけ開くことを許し、ゲートウェイは接続の相手のトークンでも同じことを確かめます。`y2-remotectl` は、パイプの所有者がゲートウェイのサービスであることを確かめます。
  詳しくは [PLATFORMS.md](PLATFORMS.ja.md) の 3.1 節（D17）

## 3. 画面の取得とエンコード

- 両方の helper で **DXGI Desktop Duplication**（`IDXGIOutput1::DuplicateOutput`）を使います。プロセスがセッションの中の
  SYSTEM で動き、スレッドをそのデスクトップに切り替えていれば、セキュアデスクトップでも動きます。また、ポインタの形と位置
  （`GetFramePointerShape`）も得られるので、カーソルのメタデータに使えます。`DXGI_ERROR_ACCESS_LOST`（デスクトップの切り替え、
  画面モードの変更、全画面のアプリ）は、複製を作り直して扱います
- Windows.Graphics.Capture は使いません：セキュアデスクトップを取得できず、WinRT のランタイムなしでは呼び出しにくいためです
- 色の変換（BGRA → NV12）は GPU で行い（`ID3D11VideoProcessor`）、その後 **Media Foundation** の H.264 エンコーダーの MFT
  （ハードウェアの MFT があれば使い、なければ Microsoft のソフトウェアエンコーダー）でエンコードします：Baseline プロファイル、低遅延のモード
  （`CODECAPI_AVLowLatencyMode`）、B フレームなし、`keyframe_request` でキーフレームを強制。出力は、必要なら各 IDR の前に
  SPS/PPS を付けた Annex-B に直します **（MFT が何を出すかを要確認）**
- GPU のない仮想マシンでは、WARP（ソフトウェアの Direct3D）とソフトウェアエンコーダーを使います：遅くなりますが、試験には足ります

### 画面の消灯

画面が消えている間（電源プランの「ディスプレイの電源を切る」の時間を過ぎたあと）、Windows は新しく何も描きません。
Desktop Duplication はフレームを返さず、実際のフレームだけをエンコードする y2-wincap は何も送らないので、クライアントには
映像がまったく出ません。

- helper（user）は、画面共有の間ずっと、画面を消さず、コンピューターを眠らせません（ロックしたスレッドで
  `SetThreadExecutionState(ES_CONTINUOUS | ES_DISPLAY_REQUIRED | ES_SYSTEM_REQUIRED)`、終わりに取り下げる）
- 共有を始めるとき、画面が消えていれば点けます：`SetThreadExecutionState(ES_DISPLAY_REQUIRED)`（Windows 11 の VM では、
  システムのログに、これを理由として画面が点いた記録が残ります）、続けて `SendInput` で 0 だけの相対のマウスの移動
  （ポインタは動かず、アプリが反応するものはない）。ロック画面や UAC の確認が前面にある間はしません（helper（user）の入力は
  届かないため）
- 画面が点く途中で撮ったフレームは黒いことがあり、画面が止まっていれば新しいフレームは来ません（Windows 11 の VM で、
  画面の何かが変わるまでクライアントが黒いままだった）。そこで、点けたあとは、始めから 1 秒後と 3 秒後に、y2-wincap に
  画面全体を撮り直させます（`refresh` のコマンド：複製を作り直し、その最初のフレームは今の画面全体になる）
- クライアントは、WebRTC の接続から 3 秒たってもフレームを一つも復号していなければ「映像がありません：ホストの画面が
  消えている、…」と出します（すべてのホスト：クライアントが自分の統計で決めるので、映像を送らない Linux や macOS の
  ホストにも効きます。Linux の helper には、画面の消灯を扱う仕組みはありません）。ゲートウェイが helper の未接続を
  知らせているときは、代わりに「映像がありません：ホストで y2-remote が動いていません（ヘルパーが接続していません）」と
  出します（それまで映像が来ていても出し、古い映像は覆います。IPC.ja.md の 9.3 節）
- ロック（Win+L や、操作がないときにロックするポリシー）は止めません：ロック画面はこれまでどおり出ます

## 4. 入力

- `SendInput`：マウスは `MOUSEEVENTF_ABSOLUTE | MOUSEEVENTF_VIRTUALDESK`（仮想デスクトップ全体で 0〜65535。helper は
  取得しているモニターの正規化した座標をこれに直します）、ボタンは X1/X2 を含み、ホイールは
  `MOUSEEVENTF_WHEEL` / `MOUSEEVENTF_HWHEEL`（1 目盛りで 120、IPC と同じ単位）
- キーは **スキャンコード** で送ります（`KEYEVENTF_SCANCODE`、E0 のキーには `KEYEVENTF_EXTENDEDKEY`）：W3C の `code` は物理的な
  位置なので、スキャンコードの表はキー配列に依存しません。JIS のキー：`IntlYen` 0x7D、`IntlRo` 0x73、`Lang1`/`Lang2`、
  `Convert` 0x79、`NonConvert` 0x7B、`KanaMode` 0x70
- helper（secure）は、注入の前にスレッドのデスクトップを入力のデスクトップにします（`SetThreadDesktop`）
- **Ctrl+Alt+Del** は `SendInput` では作れません。**未実装です。** 設計：クライアントが Ctrl+Alt+Delete を送ったときは、helper（secure）が
  `SendSAS(FALSE)`（sas.dll）を呼びます。これには、インストーラーが設定するポリシー「ソフトウェアによる Secure Attention Sequence の生成を無効または有効にする」
  （`SoftwareSASGeneration` = 1、サービス）が必要です **（要確認）**
- 通常のデスクトップの **昇格したウィンドウ**：整合性レベルが中のプロセスは、整合性レベルが高のウィンドウに入力を送れません
  （UIPI）。選択肢：(a) helper（user）に `uiAccess="true"` を付ける（マシンが信頼する Authenticode の署名と、
  `%ProgramFiles%` の下へのインストールが必要）、(b) この制限を受け入れる（UAC の確認画面そのものはセキュアデスクトップにあり、
  操作できる）、(c) helper（secure）に Default のデスクトップも扱わせる（SYSTEM で動くコードが増える）。
  **決定（D9）：(b)**。利用者向けに文書に記します。のちに D25（下）に置き換えました
  - **範囲（Windows 11 の VM で確認、2026-12-20）**：制限は「昇格したウィンドウに入力が届かない」より広いものでした。
    **昇格したウィンドウが前面にある間は、helper（user）が入れる入力を、どこに向けたものでも Windows が捨てます**。タスク バーや
    ほかのウィンドウのクリック、ポインタの移動も含みます。`SendInput` はすべて入れたと返すので、helper からは分かりません。
    遠くの利用者は、そのウィンドウを後ろに回すこともできず、コンピューターの前の人が閉じるか、ほかのウィンドウを前に出す必要があります
  - **知らせ（2026-12-20）**：helper（user）は、画面共有の間 500 ms ごとに、前面のウィンドウのプロセスの整合性レベルが自分より高いか
    を見て（`GetForegroundWindow` → プロセス → `TokenIntegrityLevel`。問い合わせられないプロセスは「捨てられていない」とみなす）、
    変わったときに CONTROL `input_blocked` で知らせます（[IPC.ja.md](IPC.ja.md) 9.4 節）。クライアントは、続いている間
    「管理者権限のウィンドウが前面にあるため、操作できません。ホストの前で、そのウィンドウを閉じるか、最小化してください」
    と出します。ウィンドウやプログラムの名前は、クライアントにもログにも出しません。前面の変化のイベントのフックではなく一定の間隔で
    見るのは、負荷がマイクロ秒の単位で、メッセージ ループのスレッドが要らず、ウィンドウのイベントが出ない変化（セキュアデスクトップ
    からの戻りなど）も拾えるためです
  - 利用者向け（helper（secure）が動いていない間だけ。下を参照）：「管理者として動いているプログラムが前面にある間は、マウスと
    キーがまったく届きません。コンピューターの前でそのウィンドウを閉じるか、最小化してください。UAC の確認画面そのものは操作できます
    （セキュアデスクトップ）」
  - **決定（D25、2026-12-21）：(c)。昇格したプログラムの窓が前面にある間は、helper（secure）が通常のデスクトップにも入力を入れる**
    - helper（secure）（整合性は System。UIPI に止められない）は、100 ms ごとに、入力のデスクトップに付けた注入のスレッドの上で、
      入力のデスクトップがセキュアデスクトップでなく、前面の窓のプロセスの整合性レベルが medium より上か（`foreground.AboveMedium`）
      を見て、変わったときに CONTROL `elevated_front` で知らせます（[IPC.ja.md](IPC.ja.md) 9.4 節）。通常のデスクトップへの入力は、
      それが成り立つ間だけ受け付け、注入のスレッドが `SendInput` の直前ごとにもう一度確かめます。問い合わせられない前面は
      「昇格していない」とみなします
    - ゲートウェイ（Pair）は、その間、ポインタ・キー・確定文字列・`release_all` を helper（secure）へ送り、映像・カーソル・場面は
      helper（user）のものを使い、helper（user）の `input_blocked` の知らせを出さないでおきます。helper（secure）も、その間は画面を
      取得します（注入の座標を、自分の y2-wincap が知らせる画面に合わせるため）。その映像は使いません。1 秒の捨ては行いません
      （同じデスクトップの、同じ利用者の窓どうしのため）。デスクトップの切り替え（昇格した窓の上に UAC の確認が出たときなど）には、
      D23 の捨てがそのまま効きます
    - 押したままのキー：昇格した窓が前面に来ると、helper（user）のキーを離すことも UIPI で捨てられます。ゲートウェイは
      helper（user）で押したキーを覚え、helper（secure）から離します。helper（secure）は、自分で押していないキーでも離します
    - 逆向き：入力そのものが前面を昇格した窓から移す（Win+R、Alt+Tab、タスクバーのクリック）と、その後にそのキーとボタンを
      離す入力と、ゲートウェイが宛先を戻すときの `release_all` が来ます。helper（secure）は、離す入力（キーを離す、ボタンを離す、
      その場所への移動）だけは前面が何であっても入れ、それ以外は入れません。離すことで、helper（user）にできないことは何も
      押せません（2026-12-21 に見つけた。Win が押されたままになった）
    - カーソルの下（2026-12-21）：クリックはカーソルの下の窓へ行くので、普通の窓の後ろの昇格した窓へのクリックも UIPI で
      捨てられ、昇格した窓をクリックで前に出せませんでした。そこで、カーソルの下の昇格した窓も数えます（`foreground.Target`）。
      ポインタをその上に動かすと入力は helper（secure）へ行き、helper（secure）がクリックを入れます。マウスのボタンか修飾キーを
      押している間は判定を変えないので、押すことと離すことは同じ helper を通ります。ドラッグは途中で切れず、昇格した窓からの
      Alt+Tab で、タスクの切り替えの画面（普通の窓）が前に来ても Alt は離されません（2026-12-21 に見つけた。最初の Tab で
      切り替えが終わっていた）
    - 確定文字列は、helper（user）と同じく Unicode のキーイベントで打ちます（2026-12-21 の決定）。helper（secure）の送り手は、
      セキュアデスクトップでは Unicode のキーイベントを断り、そのデスクトップが前に来たら打つのをやめます。場面は `normal` です。
      昇格した窓のパスワード欄は見分けません（helper（secure）は UI Automation を使わない）
    - クリップボードは helper（user）のままです。ホストへ送った文字は、昇格した窓に Ctrl+V で貼れる見込みです **（要確認）**。
      昇格した窓でコピーした内容を helper（user）が読めるかは **（要確認）**
    - ログには何も出しません（D23 のデスクトップの切り替えと同じ）。窓やプログラムの名前も出しません
    - 検討して採らなかった案：`uiAccess`（manifest による形は信頼された署名と `%ProgramFiles%` が要る。ランチャーが helper（user）の
      トークンに `TokenUIAccess` を付ける形は、ランチャーが持つ `SeTcbPrivilege` が要り、Microsoft はこの使い方を文書にしていない）。
      切り替えは要らなくなりますが、helper（user）が、同じ利用者のほかのプログラムにとって昇格した窓を操作する道（UAC を越える道）
      になります。使いません（決定、2026-12-23）
- キー配列：helper（user）は、前面のスレッドのキー配列（`GetKeyboardLayout`）から `host_layout` を知らせます（言語が 0x0411 で
  日本語キーボードの種類なら `jp`、それ以外は `us` かキー配列の名前）。どちらでも名前の決まらない配列は、キーが打つ文字を
  調べ（`ToUnicodeEx`、キーボードの状態は変えない）、`us` か `jp` の表の英字・数字・記号がすべて表のとおりに打てれば、その
  名前を知らせます（決定 D24）

## 5. 確定文字列（日本語）

| 案 | 方法 | 補足 |
|---|---|---|
| A. Unicode の入力 | `SendInput` に `KEYEVENTF_UNICODE`（`VK_PACKET`/`WM_CHAR` として届く。サロゲートペアは 2 つのイベント） | インストール不要。Microsoft IME が有効かどうかに関係なく、ほとんどのアプリで動く **（IME が日本語のモードのとき、および Windows Terminal、Office、ブラウザで要確認）** |
| B. クリップボードと Ctrl+V | 既存の `clipboard` 方式 | 予備の手段。後でクリップボードを元に戻す（CLIPBOARD.ja.md） |
| C. TSF のテキストサービス | Linux の IBus のエンジンのように、文字を確定させる独自の入力プロセッサ | すべてのアプリに読み込まれる COM の DLL で、規模が大きく危険も大きい。予定しない |

案：A（IPC の方式名は `keyevent`、macOS と共通）を使い、B を予備の手段とします。

A では、1 文字ずつ別の `SendInput` で、40 ms の間を空けて送ります（サロゲートペアの 2 つは一緒に）。Windows 11 の
メモ帳は、Unicode のキーイベントの文字を、イベントを処理するより後で読みます。何文字かのイベントがまとめて届くと、
待っていた文字がすべて最後に送った文字になりました（2026-12-20 の測り：20 ms の間ではときどき 1 文字失われ、30 ms
では失われなかった）。入力の途中で入力のデスクトップが変わったら（ロック画面か UAC の確認画面）、残りは捨てます。

既知の注意（y2-remote の不具合ではありません）：日本語の追加のフォントのない英語の Windows では、日本語の字形のない
フォントを使うアプリ（メモ帳の既定のフォント Consolas など）に打った日本語が、四角で表示されます。文字そのものは正しく
入っています（UI のフォントで描かれるメモ帳のタブの題には正しく出て、UI Automation で読むとコードポイントも正しい）。
省略可能な機能「日本語の追加のフォント」を入れるか（管理者で
`Add-WindowsCapability -Online -Name Language.Fonts.Jpan~~~und-JPAN~0.0.1.0`）、そのアプリのフォントを日本語の字形の
あるもの（Yu Gothic UI、MS Gothic など）に変えてください。
英語版の Windows では、日本語の機能を入れても、Consolas など置き換えの設定（FontLink）がないフォントのアプリでは四角に
なります。そのアプリのフォントを Yu Gothic UI などに変えてください。

### 安全な入力（[SECURE-INPUT.md](SECURE-INPUT.ja.md)）

- **セキュアデスクトップ**（ロック画面、サインイン画面、UAC の確認画面）：helper（secure）が扱います。helper（secure）は、
  Unicode の入力もクリップボードも使いません。確定文字列は、共通の表 `ipc/keychars` でホストの配列（JIS/US）のスキャンコードに
  変え、`SendInput` で入力します。打てない文字は `secure_input_refused` で拒否します。場面は `locked` です
- **通常のデスクトップのパスワードの欄**：helper（user）は、フォーカスのある要素を UI Automation に
  たずねます（`IUIAutomation::GetFocusedElement`、`get_CurrentIsPassword`。ほかのことは読みません）。パスワードの欄なら場面は `password` で、
  同じ変換を使い、クリップボードでの新しいやりとりもしません。たずねるのは、確定文字列のたびと、画面の共有中のキー操作のたび、0.5 秒ごとです
  （キー操作のときと 0.5 秒ごとには、一つ前の答えを使うので、場面がフォーカスに追いつくのは 1 秒ほど遅れることがあります）。
  Windows 11 の VM で、Windows フォーム・WPF・Edge の欄を確かめました。見分けられないもの：
  パスワードの欄だと UI Automation に知らせないプログラム（端末の中の入力待ちなど。場面は `normal`）と、昇格した窓
  （`normal`。UI Automation が答えなければ `unknown`）。キー入力の欄が代わりの手段です
- **欄についての答えが来ないとき**：答えるのはフォーカスのあるプログラムなので、専用のスレッドでたずね、確定文字列が待つのは
  150 ミリ秒までにします。直前の 2 秒以内にパスワードの欄が見えていれば、パスワードの欄に入れる文字として扱います。そうでなければ
  「分からない」とし、Unicode の入力で打ちます。クリップボードは使わず、ログにも件数にも残しません。2 秒間答えがなければ、場面は
  `unknown` になり、クリップボードの共有を止めます。クライアントには「パスワードの欄かどうか、今は分かりません：パスワードは
  鍵入力の欄から送ってください」と出ます
- **helper の切り替え**（決定 D22・D23）：ゲートウェイのサービスは、コンソールのセッションの 2 つの helper（`auto` と
  `auto-secure`）につなぎ、ゲートウェイのほかの部分には 1 本の接続に見せます。helper（secure）が自分のデスクトップが入力の
  デスクトップだと知らせている間（CONTROL `desktop`）は、映像・入力・カーソル・場面を helper（secure）とやりとりし、それ以外は
  helper（user）とやりとりします。クリップボードは helper（user）だけです。切り替えのたびに、前の helper で押したままのものを
  離し、画面の取得を移してキーフレームを求め、1 秒の間キーを押すことと確定文字列を捨てます（片方のデスクトップに向けた文字が、
  もう片方に入らないように）。クライアントは場面が変わったら鍵入力の欄を空にします。切り替えはログに出しません（ホストを
  ロックした時刻が分かってしまうため）。`-socket` を明示して手で動かすゲートウェイは、1 本の接続のままです。通常のデスクトップの
  前面に昇格したプログラムの窓がある間は、入力を helper（secure）へ送り、映像は helper（user）のままにします（決定 D25、4 章）
- **helper（secure）につながっていない間**（動いていない）：helper（user）はセキュアデスクトップに
  届きません。入力のデスクトップが `Default` でない間（または読めない間）は、場面を `locked` と知らせ、キーを押すことと
  確定文字列を捨て（キーを離すことは送るので、押したままにはならない）、クリップボードの共有を止めます。クライアントは、
  helper が `secure_desktop` を宣言していなければ「ロック画面か管理者の確認：入力できません（Windows の前で操作してください）」を、
  宣言していればいつもの「ロック画面：キー入力で送信」を出します。y2-wincap もそのデスクトップを撮れません
  （`DuplicateOutput` が拒否される）。その失敗は、取得をあきらめるまでの回数に数えず、helper は `Default` の
  デスクトップに戻るのを待ってから y2-wincap を起動し直し、接続はそのまま保ちます（クライアントには最後の映像が残る）。
  `Default` のデスクトップに戻ったら、1 秒後と 3 秒後に y2-wincap に画面全体を撮り直させます（`refresh`。そうしないと、
  解除の後も映像が黒いままになることがある）
- 数えることと記録することは SECURE-INPUT.md に従います（中身も、文字やキーの数も残さない）

## 6. helper（secure）のトークン

helper（secure）は、ランチャーのほかに SYSTEM で動く唯一のコードです。できることを減らすため、次のようにします。

- ランチャーは、`SeChangeNotifyPrivilege` 以外のすべての特権を取り除いた SYSTEM のトークン
  （`CreateRestrictedToken` に `DISABLE_MAX_PRIVILEGE`）で、System の整合性レベル（Winlogon のデスクトップに必要）で起動します。
  このトークンでも、Winlogon のデスクトップで DXGI の複製と `SendInput` が動きます。限界：SYSTEM のトークンであることは変わりません。
  SYSTEM が所有しているものや書けるものはシステムに多くあり、特権を取り除いてもそれは減りません
- ジョブオブジェクト：プロセスは 2 つまで（helper と、その y2-wincap）、ジョブを閉じたら終了する、メモリーの上限
- プロセスの緩和策のポリシー（ゲートウェイと同じ。9 章）。ランチャーが 2 つの helper に付けます。y2-wincap に効くのは、
  DLL を読み込む場所の制限だけです（y2-wincap が読み込むグラフィックスのドライバーは、ほかの制限の下では動かないおそれがあるため）
- 自分の実行ファイルとシステムの DLL のほかはファイルを読まず、書かず、ネットワークのソケットも開きません
- 調べる価値のある代わりの案：低い権限の専用のアカウントで動かし、ランチャーがそのセッションの `winsta0` と Winlogon の
  デスクトップの DACL にそのアカウントを加える方法。helper から SYSTEM をなくせますが、デスクトップのセキュリティを変えるので、
  第一の選択肢にはしません

## 7. 脅威モデル（Windows で加わるもの）

| 脅威 | できること | 対策 |
|---|---|---|
| W1：ゲートウェイが侵害される（ゲートウェイでのリモートからのコード実行） | ゲートウェイのサービスアカウントにできることすべて：自分のデータ（パスキーの公開鍵、監査ログ）を読む、ネットワークを使う。パイプを通じて：コンソールセッションに入力を送る（**セキュアデスクトップを含む**） | ゲートウェイはランチャーとの通信の経路を持たないので、何かを起動したり、何を動かすかを選んだりできない。helper のメモリーやファイルは読めない。helper は IPC v1 のメッセージだけを受け付け、厳密に解析する（ファズテスト済み）。結果は Linux と同じで、侵害されたゲートウェイは、認証を通ったリモートの利用者と同等 |
| W2：ほかのローカルのアカウント（管理者でない） | パイプの名前を先に取る、パイプに接続する、ゲートウェイのポートを先に取る、ゲートウェイのファイルを読む | `FILE_FLAG_FIRST_PIPE_INSTANCE`、helper（secure）の守られた名前、ゲートウェイによるサーバー側のプロセスの確認（helper（user）の名前を取っても、使えなくすることしかできない。2 章）。パイプの DACL。`SO_EXCLUSIVEADDRUSE`。`%ProgramData%\y2-remote` の DACL |
| W3：同じユーザーの別のプロセス | Linux と同じく範囲外：その利用者として、すでに画面を読み、入力を送れる。helper（secure）とランチャーには、そこから届かない | 境界を弱めない：helper（user）は利用者の権限しか持たない |
| W4：インストール先のディレクトリのファイルを起動・置き換えできる攻撃者 | すでに管理者 | 範囲外 |
| W5：helper（secure）の不具合 | SYSTEM で動くコード | 役割を小さくする、制限したトークン、ジョブオブジェクト、ファイルとネットワークに触れない、ファズテストした解析部。通常のデスクトップには、昇格したプログラムの窓が前面かマウスのカーソルの下にある間だけ入れ（キーとボタンを離す入力は除く）、注入のたびに注入のスレッドの上で確かめる。セキュアデスクトップでは Unicode の入力を決して使わない（D25） |

**想定どおりの動作（明記）：** パスキーの認証を通った人は、セキュアデスクトップを含め、コンソールセッションを操作できます。
サインインしているユーザーが管理者なら、その人は UAC の確認画面で **「はい」** を押せるので、管理者の権限を得られます。
ユーザーが標準ユーザーなら、管理者の資格情報を知っていれば、それを UAC の確認画面に入力できます。また、知っている資格情報で
サインイン画面からサインインすることも、昇格したプログラムの窓を操作することも（D25）、コンピューターの前の人と同じように
できます。これはセキュアデスクトップに対応する目的そのものであり、脆弱性ではありません。
アカウントが管理者の場合、持ち主は、Windows のホストのパスキーを管理者の資格情報として扱ってください。

## 8. cgo を使わない Go

| 分野 | 実現の可否 |
|---|---|
| サービス、イベント、回復 | `golang.org/x/sys/windows/svc`、`svc/mgr`、`svc/eventlog` |
| トークン、セッション、プロセス | `x/sys/windows`：`WTSQueryUserToken`、`DuplicateTokenEx`、`SetTokenInformation`、`CreateProcessAsUser`、ジョブオブジェクト |
| 名前付きパイプと確認 | `CreateNamedPipe`、`ConnectNamedPipe` は `x/sys/windows` にある。`GetNamedPipeClientProcessId` / `ServerProcessId`、`CreateRestrictedToken`、`SendSAS` は `windows.NewLazySystemDLL(...).NewProc` で呼ぶ |
| `SendInput`、デスクトップ | user32 を `NewLazySystemDLL` で呼ぶ（cgo なし） |
| DXGI、D3D11、Media Foundation（COM） | `syscall.SyscallN` で COM の vtable を呼べば Go からも可能。ただし、手で書く結び付けのコードが大量になり、参照カウントも手で管理する |

**決定（D7）**：ゲートウェイ、ランチャー、helper は cgo を使わない Go のままにし、画面の取得とエンコードは、helper が起動する
小さな C++ のプログラム `y2-wincap.exe` に入れます（Go の helper が `gst-launch-1.0` と `y2-capture` を動かす Linux と同じ構造）。
`y2-wincap.exe` は、helper から受け継いだパイプに、Annex-B のフレームとカーソルのメタデータを書きます。
条件（`y2-capture` と同じ規則）：

- helper から読むもの（標準入力のコマンド）はすべて厳密に検証します。helper も、`y2-capture` のときと同じく、その出力
  （フレームの長さ、開始コード、カーソルの大きさ）を検証します
- MSVC でのコンパイラーとリンカーの強化：`/GS`、`/guard:cf`、`/Qspectre`、`/sdl`、`/W4 /WX`、`/DYNAMICBASE`、
  `/HIGHENTROPYVA`、`/NXCOMPAT`、`/CETCOMPAT`（CET のシャドウスタック）、`/guard:ehcont`。CI で、ビルドしたバイナリについて
  確かめます（例：`dumpbin /headers /loadconfig`）
- CI での AddressSanitizer（`/fsanitize=address`）の下でのテストと、解析部のファジング（`/fsanitize=fuzzer` での libFuzzer）
- helper のトークンで動きます（helper（secure）の下では、6 章の制限した SYSTEM のトークンとジョブオブジェクト）

## 9. 強化（Windows での SR の規則）

| 規則 | Windows では |
|---|---|
| SR-01 ループバックの両方のアドレス | 共通のコードに加えて、待ち受けるすべてのソケットに `SO_EXCLUSIVEADDRUSE` を設定する（`net.ListenConfig.Control` で設定）。これで、ほかのアカウントが同じアドレスとポートを取れないようにする |
| SR-02、04、05、07、08、11、25 | ゲートウェイとクライアントの共通のコード |
| SR-03 Go の版の固定、govulncheck | CI の Windows のジョブは同じ Go の版を使い、Windows のモジュールに govulncheck を行う |
| SR-06 停止中にポートを取られる | サービスの回復：1 秒後に再起動。衝突は Linux と同じくログと監査ログに残す |
| SR-09 ファイルの安全な扱い | `%ProgramData%\y2-remote` は、インストーラーが明示的な DACL で、継承を切って作る。実行時には、ゲートウェイが所有者と DACL を確かめ（`GetSecurityInfo`）、リパースポイントを拒み（`FILE_FLAG_OPEN_REPARSE_POINT` + 属性の確認）、明示的なセキュリティ記述子でファイルを作り、`MoveFileEx(MOVEFILE_REPLACE_EXISTING \| MOVEFILE_WRITE_THROUGH)` で不可分に置き換える |
| SR-13 来歴 | ビルドの来歴の証明（attestation）。リリースには Authenticode の署名 |
| SR-14 サービスの強化 | ゲートウェイ：仮想アカウント。必要な特権の一覧は `SeChangeNotifyPrivilege` だけ。サービス SID の種類は restricted **（要確認）**。緩和策のポリシー（`ProcessDynamicCodePolicy`、`ProcessSignaturePolicy` は Microsoft の署名だけ、`ProcessImageLoadPolicy` はリモートと低いラベルのイメージを読まない、拡張ポイントの無効化）。ゲートウェイは `tailscale` コマンドを実行するので、子プロセスは禁止しない。ランチャー：ネットワークなし、IPC なし、同じ緩和策 |
| SR-19 マークアップなし | 将来の設定の GUI に当てはめる |

## 10. 配布と署名

- **MSI**（`packaging/windows/`。WiX Toolset 5 を使い、`build-msi.ps1` で作る）：
  - `%ProgramFiles%\y2-remote` にインストールし、2 つのサービスを回復の動作つきで登録します。ゲートウェイには、専用の
    アカウント、必要な特権の一覧、restricted のサービス SID を付けます
  - `%ProgramData%\y2-remote` を、アクセス権を付けて作ります（`gateway.exe service-layout`）。確かめに通らないフォルダーが
    すでにあるときは使わず、インストールを元に戻します
  - ゲートウェイの実行ファイルに、ファイアウォールの規則を 2 つ（受信の UDP と TCP）加えます。tailnet のアドレスからだけです
  - 更新では、プログラムを入れ替えてサービスを起動し直します。失敗したら、前の版に戻します
  - 削除しても `%ProgramData%\y2-remote`（設定、パスキー、監査ログ）は残します。これも消すには、管理者としてフォルダーを
    消します
  - 設定は、管理者が `%ProgramData%\y2-remote\gateway.conf` に書きます（[CONFIGURATION.ja.md](CONFIGURATION.ja.md)）。
    サービスのコマンドラインで渡すのは、web のフォルダーだけです
  - SAS のポリシーは設定しません（Ctrl+Alt+Del は未実装）
  - Windows の版は確かめません。対応するのは Windows 11（x64）だけです
  - CI で作り、ランナーの上でインストール・更新・削除を試します（`test-msi.ps1`）
- **コード署名**：最初の版は、署名のない試用版です（**決定 D8、2026-12-23**）。そのため Windows は、発行元が分からないと
  警告します。ダウンロードしたファイルの確かめ方は [WINDOWS.ja.md](WINDOWS.ja.md#2-ファイルを確かめる) にあります。署名のスクリプトを
  渡せば（`Y2_SIGN_SCRIPT`）、`build-msi.ps1` が実行ファイルとインストーラーに署名します
- `uiAccess` は使いません（**決定、2026-12-23**）

## 11. 物理画面

リモートで行うことはすべてホストのモニターに映り、ホストの前にいる人は誰でも同時に入力できます。

| 案 | 規模 |
|---|---|
| 受け入れて文書に書く（**決定 D10**） | なし |
| 接続中はモニターを消す（`SC_MONITORPOWER` で画面を切る） | 小さい。ただし、電源の切れた出力の取得が止まるおそれがある **（要確認）**。確実ではない |
| Indirect Display Driver（仮想モニター）を使い、物理モニターを切った状態でそのモニターを取得する | 大きい：ユーザーモードのドライバー（UMDF）、そのための署名（Windows のハードウェアのプログラムを通じた attestation signing）、インストールと保守 |
| 別のセッションを使う（リモートデスクトップのように） | Windows のクライアントのエディションでは不可能（対話セッションは 1 つ） |

## 12. 試験の環境

Linux の開発用のホストの上の Windows 11 Enterprise の評価版の仮想マシン（libvirt、セキュアブートつきの UEFI、swtpm で
エミュレートした TPM 2.0）。ほかの仮想ネットワークにもローカルのネットワークにも届かない専用の NAT のネットワークに置き、
鍵の認証でログインできるよう OpenSSH サーバーを有効にします。評価期間（90 日）は開発には足ります。期限が切れたら、
スクリプトから仮想マシンを作り直します。

試験に使う実行ファイル（gateway.exe、y2-remotectl.exe、helper-windows.exe、y2-remote-launcher.exe、強化した
y2-wincap.exe）は、CI の windows のジョブが成果物 `y2-remote-windows`（保存 7 日）として上げます。SHA256SUMS と
BUILDINFO（Go のバージョンとコミット）を含み、同じ値をジョブのログにも出します。Go の部品は Makefile と同じ
`-trimpath -buildvcs=false` で作り、`.gitattributes` で Windows のチェックアウトでも改行を LF に保つ（埋め込むファイルと
Go のビルド ID がソースのバイト列に依るため）ので、同じコミットと同じ Go から別の機械で作っても同じバイト列になります。
