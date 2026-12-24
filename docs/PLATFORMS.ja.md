# macOS と Windows：決定事項と OS ごとの差（設計）

[English](PLATFORMS.md)

**状態：持ち主が確認済み（2026-12-19）。実装中。** macOS 版と Windows 版の設計は
[HELPER-MACOS.md](HELPER-MACOS.ja.md) と [HELPER-WINDOWS.md](HELPER-WINDOWS.ja.md) に、クリップボードの共有（すべての OS）の設計は
[CLIPBOARD.md](CLIPBOARD.ja.md) にあります。決めてほしい点は、5 章のとおりに決まりました。

## 1. 決定事項（2026-12-19）

- macOS 版と Windows 版は同時に進めます。設計は、実装の前に持ち主が確かめます
- macOS の試験は、普段はほかの人が使っている Mac の上の、試験専用の**通常の（管理者ではない）
  アカウント**で行います。SSH でログインできるのはそのアカウントだけです（公開鍵のみ）。その Mac は tailnet に入れず、
  ローカルネットワークから SSH のトンネルで接続します。Mac のほかのアカウントには何も入れず、試験の後は
  リモートログインを無効にして、試験用のアカウントを消せる状態を保ちます（HELPER-MACOS.md の 9 章）
- Windows の試験は、Linux の開発用ホストの上の Windows 11 Enterprise の評価版の仮想マシンで行います。
  仮想マシンは専用の仮想ネットワークに置き、ほかの仮想マシンとは分けます
- Windows 版は、最初からロック画面と UAC の確認画面（セキュアデスクトップ）を扱います
- GitHub Actions でも、macOS と Windows のランナーでビルドと単体テストを行います
- クリップボード：文字・画像・ファイルを両方向（クライアントからホスト、ホストからクライアント）でやり取りします。
  初期設定は両方向とも有効です。やり取りはブラウザが許す範囲で自動にし、自動が制限される端末（iPhone・iPad の
  Safari など）は HUD のボタンで補います。Linux・macOS・Windows で同じ仕組みを使います
  （Linux は実装済み。Windows は文字と画像に対応し、ファイルは予定。macOS はまだ実装していません。
  [CLIPBOARD.md](CLIPBOARD.ja.md) を参照）

## 2. どの OS でも変わらないこと

- ブラウザのクライアント、WebRTC（H.264 + DataChannel）、WebAuthn、ログインセッション：ゲートウェイのコードは共通です
- IPC v1（[IPC.md](IPC.ja.md)）と DataChannel のメッセージは OS に依存しません。新しいヘルパーは
  同じメッセージを実装し、OS ごとの細部（キーコード、座標、文字の注入）はヘルパーの中に閉じ込めます
- 権限を分けた 2 つのプロセス：ゲートウェイは画面と入力の権限を持たず、ヘルパーだけが持ちます。
  ゲートウェイが認証を行い、ヘルパーは認証済みの IPC の相手だけを信頼します
- セキュリティ検査の規則（SR-01〜SR-25）は、どの OS にも当てはめます。各設計文書には、
  それらをそのプラットフォームに対応づける節があります

## 3. ゲートウェイ：OS ごとの差

ゲートウェイ（Go、cgo なし）、`y2-remotectl`、`ipc` モジュールは macOS と Windows 向けにビルドでき、単体テストは
macOS と Windows の CI のランナーで動きます。表は設計です。いま実装されているものと、設計との違いは 3.1 にあります。

| 項目 | Linux（現在） | macOS（設計） | Windows（設計） |
|---|---|---|---|
| IPC のトランスポート | Unix ソケット `$XDG_RUNTIME_DIR/y2-remote/helper.sock`（0600、ディレクトリは 0700） | 利用者ごとの一時ディレクトリ（`confstr(_CS_DARWIN_USER_TEMP_DIR)`、0700）の Unix ソケット：`…/T/y2-remote/helper.sock`。`sun_path` は 104 バイトまでなので、起動時にパスを確かめる | 名前付きパイプ `\\.\pipe\y2-remote-<session>-<role>`。明示的な DACL、`PIPE_REJECT_REMOTE_CLIENTS`、`FILE_FLAG_FIRST_PIPE_INSTANCE` を付ける |
| 待ち受ける側 | ヘルパー | ヘルパー（Linux と同じ） | ヘルパーがパイプを作り、ゲートウェイが接続する |
| ピアの確認 | `SO_PEERCRED`（UID） | `LOCAL_PEERCRED` / `getpeereid`（UID）。任意で相手のコード署名も確かめる（audit token → `SecCode`） | ヘルパーは相手のトークンを偽装（識別のレベル）で読み、ゲートウェイのサービス SID だけを受け付け、ゲートウェイはアクティブなコンソールのセッションの想定した種類のアカウント（人のアカウントか SYSTEM）**かつ**インストール先のディレクトリの中にあるヘルパーの実行ファイルだけを受け付ける |
| 管理用ソケット | Unix ソケット、同じ規則 | Unix ソケット、同じ規則 | 名前付きパイプ。昇格した管理者と、コンソールのセッションの前の人 |
| 設定、パスキー | `~/.config/y2-remote`（0700） | `~/Library/Application Support/y2-remote`（0700） | `%ProgramData%\y2-remote\gateway`（DACL：SYSTEM、Administrators、ゲートウェイのサービス SID。継承なし） |
| 状態、監査ログ | `~/.local/state/y2-remote` | `~/Library/Application Support/y2-remote/state` | `%ProgramData%\y2-remote\gateway\state` |
| ログ | journal（stderr） | LaunchAgent で指定したファイルへの stderr（`~/Library/Logs/y2-remote/`） | Windows のイベントログ（Application、ソース `y2-remote-gateway` と `y2-remote-helper`） |
| サービスの管理 | systemd のユーザーユニット | launchd の LaunchAgent（利用者ごと、`gui/<uid>` ドメイン） | サービスコントロールマネージャー（ゲートウェイと起動役のサービス） |
| 異常終了の後の再起動（SR-06） | `RestartSec=1` | `KeepAlive` と `ThrottleInterval` 1（launchd の既定は 10 秒待つ） | 回復の操作：1 秒後に再起動 |
| ループバックでの待ち受け（SR-01） | 127.0.0.1 と ::1 を同じポートで | 同じ（共通のコード） | 同じ。加えて、ほかのアカウントが同じポートを bind できないよう、待ち受けるすべてのソケットに `SO_EXCLUSIVEADDRUSE` を付ける |
| Tailscale のアドレス（`listen = tailscale`） | `tailscale ip -4` | アプリのバンドルの中の Tailscale の CLI、または 100.64.0.0/10 のインターフェースのアドレス | 100.64.0.0/10 のインターフェースのアドレス（ゲートウェイが子プロセスを禁止できるよう、子プロセスを使わない） |
| ファイルの安全（SR-09） | `O_NOFOLLOW`、開いた記述子での確認、アトミックな rename | 同じコード（darwin にも同じ呼び出しがある） | `FILE_FLAG_OPEN_REPARSE_POINT` を付けた `CreateFile` と再解析ポイントの確認、`GetSecurityInfo` での所有者と DACL の確認、明示的なセキュリティ記述子でのファイルの作成、アトミックな置き換えには `MoveFileEx` |
| プロセスの強化（SR-14） | `NoNewPrivileges`、seccomp、`UMask=0077`、任意で `ProtectSystem`… | Hardened Runtime、LaunchAgent での `Umask` 0077、必要以上の entitlement を付けない。ゲートウェイの App Sandbox は要検討 | 仮想サービスアカウント、最小限の必要な特権の一覧、制限付きのサービス SID（要確認）、プロセスの緩和策のポリシー（動的なコードなし、子プロセスなし、Microsoft の署名付きの DLL のみ、リモートのイメージなし） |

### 3.1 ゲートウェイの実装の状況（2026-12-19）

ゲートウェイと `ipc` モジュールに実装したもの（単体テストは Linux・macOS・Windows で動く）：

- **ヘルパーへの接続（Linux と macOS）**：Unix ソケットと、相手の UID の確認（`SO_PEERCRED`。macOS では
  `getpeereid` と同じ情報源の `LOCAL_PEERCRED`）。macOS の既定のソケットは、ヘルパーと同じ
  `<利用者ごとの一時ディレクトリ>/y2-remote/helper.sock`。cgo なしの Go からは `confstr(3)` を呼べず、
  `golang.org/x/sys/unix` にもないため、ゲートウェイは `/usr/bin/getconf DARWIN_USER_TEMP_DIR` を 1 回だけ実行し
  （絶対パスで、`PATH` からは探さない）、結果が利用者の持ち物で、シンボリックリンクでなく、グループとほかの人に権限の
  ないディレクトリのときだけ使う。`$TMPDIR` は使わない。`sun_path` に入らないソケットのパス（macOS は 103 バイト、
  Linux は 108 バイトまで）は、分かる文言で断る
- **ヘルパーへの接続（Windows）**：`-socket auto`（既定）は、アクティブなコンソールセッションの利用者用ヘルパーを
  意味し、接続を試みるたびに調べ直す。ゲートウェイは `\\.\pipe\y2-remote-<session>-user` を
  `SECURITY_IDENTIFICATION` で開き、パイプの所有者が人の利用者のアカウントで、サーバーがそのセッションで動き、
  その実行ファイルがゲートウェイ自身の実行ファイルと同じディレクトリ（インストール先）にあるときだけ受け入れる。
  ゲートウェイのサービスは、セッションにサインインしている利用者を問い合わせられないため、利用者用のヘルパーは
  セッションと実行ファイルで見分ける（詳しくは [HELPER-WINDOWS.md](HELPER-WINDOWS.ja.md) の 2 節）。アクティブな
  コンソールのセッションのヘルパーのパイプの名前を明示してもよく、`…-secure` のパイプでは所有者が SYSTEM で
  なければならない。セッションの切り替えの間と、コンソールでないセッションは通さない。入力デスクトップに応じて利用者用と
  セキュアデスクトップ用のヘルパーを切り替える処理は、まだない
- **管理用の窓口（Windows、ゲートウェイのサービス）**（2026-12-19 決定）：ゲートウェイが
  `NT SERVICE\y2-remote-gateway` で動くとき、またはそのサービスが登録されているとき（`y2-remotectl` の側）、管理用の
  窓口は `\\.\pipe\y2-remote-admin`
  - `FILE_FLAG_FIRST_PIPE_INSTANCE`（名前がすでにあれば、ゲートウェイはパイプなしで起動し、ログに出して、試し続ける）と `PIPE_REJECT_REMOTE_CLIENTS` で
    作る。ゲートウェイは次の接続を待つインスタンスを常に 1 つ持ち、動いている間は名前を空けない
  - 明示した保護された DACL：ネットワークログオンは拒否、SYSTEM とサービスのアカウントはフルアクセス、
    Administrators と `INTERACTIVE` は読み書き（パイプのインスタンスを作る権利は含まない）。`INTERACTIVE` はパイプを開けるようにするだけで、通すかどうかは次の
    点で決める（サービスのアカウントはコンソールにサインインしている利用者を問い合わせられないため、DACL にその
    利用者を書けない）
  - ゲートウェイは、接続してきた相手を識別のレベルで偽装して（相手は `SECURITY_IDENTIFICATION` でパイプを開く）
    トークンを読み、Administrators グループが有効（昇格した管理者）か、トークンがアクティブなコンソールのセッション
    のもので（`WTSGetActiveConsoleSessionId`。セッションの切り替えの間は誰も通さない）、リモートデスクトップでない
    対話のログオンで、利用者が人のアカウントのときだけ通す。コンソールの前の人はセッションで見分けるため、その人が
    コンソールのセッションで別のアカウントとしてクライアントを起こした場合は区別できない（受け入れた限界）
  - `y2-remotectl` は、パイプの所有者が `NT SERVICE\y2-remote-gateway` のときだけ使う（SID はサービスの名前から
    決まるので、サービスが一度も動いていなくても分かる）。ほかのアカウントが先に作ったパイプは断る
  - 持ち主が受け入れた結果：**コンソールにサインインしている標準の利用者も、登録のトークン（管理者用を含む）を
    作れる**。想定する使い方では、コンソールの前にいるのは機械の持ち主
- **管理用の窓口（Windows、手で動かすゲートウェイ）**（開発用）：名前付きパイプ
  `\\.\pipe\y2-remote-u-<利用者の SID>-admin`。Unix の管理用ソケットと同じ規則：`FILE_FLAG_FIRST_PIPE_INSTANCE`、
  `PIPE_REJECT_REMOTE_CLIENTS`、ネットワークログオンを拒みゲートウェイ自身の利用者だけを許す保護された DACL、
  両端で相手が同じ利用者であることを確かめる
- **Windows での同じ利用者の窓口**：`-socket`・`-admin-socket` にそれ以外の値（Unix と同じくパスなど）を与えると、
  パスのハッシュで名付けた、同じ利用者用のパイプを表す。`$XDG_RUNTIME_DIR` があるときの既定は、Unix と同じく
  `$XDG_RUNTIME_DIR\y2-remote\helper.sock` と `admin.sock` になり、試験が動いているゲートウェイのパイプに届かない
- **既定のディレクトリ**（`$XDG_CONFIG_HOME`・`$XDG_STATE_HOME`・`$XDG_RUNTIME_DIR` での上書きはどの OS でも効き、
  試験の歯止め `Y2_TEST_SANDBOX` もどの OS でも同じに働く）：

  | | Linux | macOS | Windows |
  |---|---|---|---|
  | 設定、パスキー | `~/.config/y2-remote` | `~/Library/Application Support/y2-remote` | `%ProgramData%\y2-remote\gateway` |
  | 状態、監査ログ | `~/.local/state/y2-remote` | `~/Library/Application Support/y2-remote/state` | `%ProgramData%\y2-remote\gateway\state` |
  | システムの設定 | `/etc/y2-remote` | `/etc/y2-remote` | `%ProgramData%\y2-remote` |

- **サービスの配置（Windows）**（2026-12-19 決定）：`%ProgramData%` は、どの利用者もフォルダーを作れる。そのため、
  インストーラーより先にほかのアカウントが `%ProgramData%\y2-remote` や `...\gateway` を作るおそれがある
  （横取り）。この 2 つのディレクトリは、ほかの非公開のファイルの規則とは分けて扱う
  - 作るのは SYSTEM か昇格した管理者だけ（インストーラーか、管理者として一度動かしたゲートウェイ）。継承を切り、
    明示した DACL で作る：SYSTEM・Administrators・`NT SERVICE\y2-remote-gateway` にフルアクセス。Users・Everyone・
    Authenticated Users・CREATOR OWNER の項目は入れない。ほかの利用者には、インストーラーを使うよう求めるエラーを返す
  - すでにあるものは、ディレクトリである（シンボリックリンクやジャンクションでない）、所有者が SYSTEM か
    Administrators グループ、DACL が保護されている、許可の項目がすべて SYSTEM・Administrators・ゲートウェイの
    アカウントのもの、のすべてを満たすときだけ使う。満たさなければゲートウェイは起動せず、**直さない**（管理者が
    消して入れ直す）。ゲートウェイがその中にディレクトリを用意するたびに確かめる
  - その中のもの（`credentials`、`state`、監査ログ、ゲートウェイが書く設定）は、ゲートウェイが非公開の規則で作る：
    所有者はサービスのアカウント、そのアカウントだけを許す保護された DACL
  - `%ProgramData%\y2-remote\gateway.conf`（システムの設定）は、設定ファイルの規則のまま：所有者が SYSTEM・
    Administrators・TrustedInstaller で、ほかの誰も書き込めないこと
- **ファイルの安全（SR-09、Windows）**：ファイルとディレクトリは必ず `FILE_FLAG_OPEN_REPARSE_POINT` を付けて開き、
  ハンドルで確かめる（`GetFileInformationByHandle`：再解析ポイントでない、想定した種類。`GetFileType`：ディスクの
  ファイル）。所有者（`GetSecurityInfo`）は、今の利用者か、トークンの既定の所有者（昇格した管理者なら
  Administrators グループ）でなければならない。「0700/0600」は今の利用者だけを許す保護された DACL で、それより
  広い DACL は置き換え（Unix の `chmod` にあたる）、新しいファイルとディレクトリはその DACL（と所有者 = 利用者）で
  作る。書き直しは一時ファイルを `MoveFileEx(MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH)` で置き換える
- **設定ファイル（Windows）**：「root」は SYSTEM・Administrators・TrustedInstaller。DACL がほかのアカウントに
  書き込みを許しているファイルと、信頼できないアカウントが持ち主のファイルは断る。ディレクトリが書き込めるときは、
  Unix と同じく警告にとどめる
- **ループバックでの待ち受け（SR-01）**：どの OS でも同じコードで 127.0.0.1 と ::1 を持つ。Windows では、
  ゲートウェイが待ち受けるすべてのソケット（HTTP、ICE の TCP と UDP）に `bind` の前に `SO_EXCLUSIVEADDRUSE` を付け
  （Go は Windows では既定で何も付けない）、`WSAEADDRINUSE`・`WSAEACCES` を「ポートが使われている」として扱う。
  Linux と macOS は変えていない（Go が付ける `SO_REUSEADDR` は、そこでは `TIME_WAIT` のポートの再利用だけを許す）
- **`y2-remotectl` の端末の確認**：Linux は `TCGETS`、macOS は `TIOCGETA`、Windows は `GetConsoleMode`

Windows のサービスとしての動作：gateway.exe はサービス `y2-remote-gateway` として動く（停止の求めで止まり、ログは
イベントログ（ソース `y2-remote-gateway`）に出す）。`gateway service-layout` は、昇格した管理者として `%ProgramData%` の
配置を作る。起動役は、自分の記録と各 helper の標準エラーを、イベントログ（ソース `y2-remote-helper`）に出す（1 行で 1 件、
頭に `component=launcher` か `role=user|secure session=N`。helper ごとに 10 秒に 60 行まで、超えた分は数だけ）。Application のログは機械のほかの利用者も読めるので、ロックの時刻や、昇格したプログラムが前面にあった時刻は出さない。二つのサービスはインストーラー（`packaging/windows/`）が登録する。
開発用の機械では、`scripts/windows/install-services.ps1` でも同じように登録できる。

まだないもの：macOS でのコード署名の確認、
CLI を使わない Tailscale のアドレスの取得、macOS と Windows の TLS の既定のパス（どの OS でも `/etc/y2-remote/tls`
を使うので、`-tls-cert` と `-tls-key` を指定する）。設定の変更の後の再起動は、Linux と macOS では自分を実行し直し、
Windows では終了コード 75 で終わり、サービスの管理の側に起動し直してもらう。

セキュアデスクトップ用ヘルパーへの切り替えができるまで、Windows のゲートウェイのサービスは利用者用のヘルパーだけを
使う。そのため、ロック画面からのサインイン、UAC の確認（はい・いいえ、求められた資格情報の入力）、それが要る操作
（たとえばほかの利用者のサインアウト）は、Windows の前で行う必要がある。セキュアデスクトップの映像も共有しない。
切り替えでは、ロックの解除と UAC の確認をできるようにする予定（2026-12-20 決定）。Ctrl+Alt+Del は送らない。

## 4. 作業の順番（案）

1. 最初に Linux のクリップボード（[CLIPBOARD.md](CLIPBOARD.ja.md)）：DataChannel、IPC のメッセージ、ゲートウェイのポリシー、クライアントの
   UI はすべての OS で共通で、Linux なら今すぐ端から端まで試験できる（selftest）
2. 並行して：ゲートウェイの移植のための層（IPC のトランスポート、管理用ソケット、ファイルの安全、darwin と
   windows のパス）と、macOS と Windows の CI のランナーでの単体テスト
3. macOS のヘルパーと、Windows のヘルパー／起動役。それぞれ次の順に進める：映像のみ → 入力 → 確定文字列 → カーソル →
   クリップボード → パッケージ化
4. Windows のセキュアデスクトップ（ロック画面、UAC）は、入力が動いた直後に行う。プロセスの構成を左右するため

## 5. 決めてほしい点の決定（2026-12-19、2 回目の確認）

| ID | 問い | 決定 |
|---|---|---|
| D1 | macOS の最低の版 | **macOS 14** |
| D2 | macOS の確定文字列 | **Unicode のキーイベント。代わりの手段はクリップボード** |
| D3 | Apple Developer Program（Developer ID、公証） | **保留**：macOS 版の最初のリリースの前に持ち主が決める |
| D4 | 試験用の Mac 向けのビルド | **CI の成果物を、Mac の上で `codesign` でアドホックに署名し直す**（試験用の Mac には Command Line Tools を入れない） |
| D5 | macOS のロック画面 | **最初の版では扱わない** |
| D6 | Windows のプロセスの構成 | **ヘルパーを 2 つ**。制限付きのトークンで動く SYSTEM のヘルパーは、セキュアデスクトップだけを扱う |
| D7 | Windows の取得とエンコード | **小さな C++ の子プログラム**。`y2-capture` と同じ規則に従う：ほかのプロセスからの入力を検証し、コンパイラーでの強化（`/GS`、`/guard:cf`、`/Qspectre`、CET のシャドウスタック `/CETCOMPAT`、`/DYNAMICBASE`、`/HIGHENTROPYVA`、`/NXCOMPAT`）、AddressSanitizer でのテスト、ファジング |
| D8 | リリース用の Windows のコード署名 | **有料の証明書は買わない。最初の版は署名のない試用版**（2026-12-23）。`uiAccess` は使わず、ランチャーがトークンに印を付ける形も試さない |
| D9 | 通常のデスクトップでの昇格したウィンドウへの入力 | **制限として受け入れ、文書に書く**。昇格したウィンドウが前面にある間は、入れた入力がどこにも届かない（2026-12-20 確認）。その間、クライアントに知らせを出す（CONTROL `input_blocked`）。`uiAccess` と、secure の helper に通常のデスクトップも扱わせる案は、D8 のときに改めて比べる。secure の helper がつながっている間は **D25 に置き換えた**（2026-12-21）。つながっていないときは知らせが残る |
| D10 | 物理画面 | **受け入れて文書に書く** |
| D11 | クリップボードの上限 | **CLIPBOARD.md の 3 章の既定値**（文字 1 MiB、画像 32 MiB、ファイル 256 MiB、1 回のやり取りで 20 ファイルと 1 GiB、8 MiB/s） |
| D12 | 切断の後の共有した内容 | **y2-remote が書き、今もクリップボードの持ち主である場合だけ消す**。その後にホストでほかのものをコピーしていれば、そのままにする |
| D13 | ホスト → クライアントのファイル | **タップ（クリック）の後にダウンロード** |
| D14 | 受け取ったファイルのフォルダー | **`~/Downloads/y2-remote`**（ディレクトリは 0700、ファイルは 0600） |
| D15 | 画像 | **PNG をそのまま渡す** |
| D16 | Windows：ゲートウェイの設定と状態の置き場所（3 回目の確認） | **`%ProgramData%\y2-remote\gateway`**。インストーラーが明示した DACL で作る。所有者が違うか DACL が広い既存のディレクトリは、直さずに断る（3.1 節） |
| D17 | Windows：管理用パイプを使えるもの（3 回目の確認） | **昇格した管理者と、コンソールの前の人**（アクティブなコンソールのセッションでの、リモートデスクトップでない対話のログオン。サービスはコンソールの利用者を問い合わせられないため、セッションで見分ける）。そのため、コンソールの標準の利用者も登録のトークンを作れる（3.1 節） |
| D18 | macOS と Windows：外から画面共有を止められたとき（3 回目の確認） | **Linux と同じ**（ヘルパーは終わらず、クライアントに知らせ、次の接続で作り直す。5 分に 3 回まで）。実機での確認の後に実装する。macOS で画面収録の許可を取り消されたときは別の知らせにする。macOS では、この別の知らせを除いて 2026-12-24 に実装した（メニューバーの「共有を停止」）。Windows ではまだ実装していない |
| D19 | CI（3 回目の確認） | **足す**：y2-wincap の解析部の Linux での確認（`make -C capture-win check`）と、ゲートウェイと `ipc` の macOS・Windows 向けの build の govulncheck |
| D20 | Windows：クリップボードの共有の範囲（2026-12-20） | **まず文字と PNG の画像を両方向**、Linux と共通のクリップボードの共有の部品（`ipc/clipshare`）で。ファイルは後で。ほかの形式だけの画像（ペイントや Print Screen の CF_DIB）は申し出ない |
| D21 | Windows：画面の消灯とロック画面（2026-12-20） | **共有の間は画面を消さず、始めるときに起こす**。3 秒映像が来なければクライアントが知らせる（すべてのホスト）。helper（secure）を使うまでは、ロック画面を `locked` と知らせ、Mac と同じ形でコンピューターの前での解除を求める（HELPER-WINDOWS.md の 3 節「画面の消灯」） |
| D22 | Windows：helper（secure）でできること（2026-12-20） | **ロック画面からの解除と、UAC の確認への応答**（はい・いいえ、求められた資格情報の入力）。**Ctrl+Alt+Del は送らない**（システムの設定を変えない）。2026-12-21 に実装（HELPER-WINDOWS.ja.md の 5 章） |
| D23 | Windows：利用者用と secure の helper の切り替え（2026-12-20） | 切り替えのたびに **1 秒**、確定文字列とキーの押し下げを捨て、クライアントは場面が変わったら鍵入力の欄を空にする（片方のデスクトップに向けた文字が、もう片方に入らないように）。helper（secure）につながらない間は、ロック画面か管理者の確認には入力できないと知らせる。2026-12-21 に実装。切り替えはログに出さない |
| D24 | Windows：言語とキーボードの種類で名前の決まらないキー配列（2026-12-21） | helper（user）が**その配列でキーが打つ文字を調べ**（`ToUnicodeEx`）、`us` か `jp` の表（`ipc/keychars`）の英字・数字・記号がすべて表のとおりのキーで打てれば、その名前を知らせる。合わなければ、これまでどおり配列の名前（`klid-…`）。日本語の配列が 101 キーの層で動き US と同じに打てる試験の機械で、`klid-04110409` と警告が出たことから |
| D25 | Windows：通常のデスクトップの昇格したウィンドウへの入力（2026-12-21、D9 の制限を置き換える） | **昇格したプログラムの窓（整合性レベルが medium より上）が前面にある間は、secure の helper が通常のデスクトップにも入力を入れる**。secure の helper が自分で 100 ms ごとに確かめ、注入のたびに注入のスレッドの上でもう一度確かめる。ゲートウェイは、その間、入力を secure の helper へ送り、映像は helper（user）のものを使う。helper（user）で押したキーは secure の helper から離す。確定文字列は、helper（user）と同じく Unicode のキーイベントで打つ（セキュアデスクトップでは決して使わない）。切り替えはログに出さず、窓の名前も出さない。`uiAccess`（helper（user）に UIAccess の印を付ける案）は採らなかった：信頼された署名か、Microsoft が文書にしていない、ランチャーがトークンに印を付ける形が要り、helper（user）が同じ利用者のほかのプログラムにとって UAC を越える道になるため。ランチャーが印を付けられるかは、D8 を決めるときに試験の機械で試す（HELPER-WINDOWS.ja.md 4 章） |

安全な入力（入力メソッドを使わずに、ロック画面とパスワードの欄に入力すること）の設計は
[SECURE-INPUT.md](SECURE-INPUT.ja.md) にあります。
