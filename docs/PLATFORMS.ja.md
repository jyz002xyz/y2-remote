# macOS と Windows：決定事項と OS ごとの差（設計）

[English](PLATFORMS.md)

**状態：所有者が確認済み（2026-12-19）。実装中。** macOS 版と Windows 版の設計は
[HELPER-MACOS.md](HELPER-MACOS.ja.md) と [HELPER-WINDOWS.md](HELPER-WINDOWS.ja.md) に、クリップボードの共有（すべての OS）の設計は
[CLIPBOARD.md](CLIPBOARD.ja.md) に記載しています。未決定だった項目は、5 章のとおりに決まりました。

## 1. 決定事項（2026-12-19）

- macOS 版と Windows 版は同時に開発します。設計は、実装の前に所有者が確認します
- macOS のテストは、普段はほかの人が使用している Mac の、テスト専用の**標準（管理者ではない）
  アカウント**で行います。SSH でログインできるのはそのアカウントだけです（公開鍵のみ）。その Mac は tailnet に参加させず、
  ローカルネットワークから SSH のトンネルで接続します。Mac のほかのアカウントには何もインストールせず、テストの後は
  リモートログインを無効にして、テスト用のアカウントを削除できる状態を保ちます（HELPER-MACOS.md の 9 章）
- Windows のテストは、Linux の開発用ホストの上の Windows 11 Enterprise の評価版の仮想マシンで行います。
  仮想マシンは専用の仮想ネットワークに配置し、ほかの仮想マシンとは分離します
- Windows 版は、最初からロック画面と UAC の確認画面（セキュアデスクトップ）に対応します
- GitHub Actions でも、macOS と Windows のランナーでビルドと単体テストを行います
- クリップボード：文字・画像・ファイルを両方向（クライアントからホスト、ホストからクライアント）で転送します。
  既定では両方向とも有効です。転送はブラウザが許可する範囲で自動的に行い、自動処理が制限されるデバイス（iPhone・iPad の
  Safari など）では HUD のボタンで補います。Linux・macOS・Windows で同じ仕組みを使用します
  （Linux は実装済み。Windows は文字と画像に対応し、ファイルは対応予定。macOS は、未公開のヘルパーに実装済み。
  [CLIPBOARD.md](CLIPBOARD.ja.md) を参照）

## 2. どの OS でも変わらないこと

- ブラウザのクライアント、WebRTC（H.264 + DataChannel）、WebAuthn、ログインセッション：ゲートウェイのコードは共通です
- IPC v1（[IPC.md](IPC.ja.md)）と DataChannel のメッセージは OS に依存しません。新しいヘルパーは
  同じメッセージを実装し、OS ごとの詳細（キーコード、座標、文字の注入）はヘルパーの中で処理します
- 権限を分離した 2 つのプロセス：ゲートウェイは画面と入力の権限を持たず、ヘルパーだけが持ちます。
  ゲートウェイが認証を行い、ヘルパーは認証済みの IPC の接続相手だけを信頼します
- セキュリティレビューの規則（SR-01〜SR-25）は、どの OS にも適用します。各設計のドキュメントには、
  それらをそのプラットフォームに対応付ける節があります

## 3. ゲートウェイ：OS ごとの差

ゲートウェイ（Go、cgo なし）、`y2-remotectl`、`ipc` モジュールは macOS と Windows 向けにビルドでき、単体テストは
macOS と Windows の CI のランナーで実行しています。表は設計です。現在の実装と、設計との違いは 3.1 に記載しています。

| 項目 | Linux（現在） | macOS（設計） | Windows（設計） |
|---|---|---|---|
| IPC のトランスポート | Unix ソケット `$XDG_RUNTIME_DIR/y2-remote/helper.sock`（0600、ディレクトリは 0700） | ユーザーごとの一時ディレクトリ（`confstr(_CS_DARWIN_USER_TEMP_DIR)`、0700）の Unix ソケット：`…/T/y2-remote/helper.sock`。`sun_path` は 104 バイトまでなので、起動時にパスを確認する | 名前付きパイプ `\\.\pipe\y2-remote-<session>-user` と `\\.\pipe\ProtectedPrefix\Administrators\y2-remote-<session>-secure`。明示的な DACL、`PIPE_REJECT_REMOTE_CLIENTS`、`FILE_FLAG_FIRST_PIPE_INSTANCE` を付ける |
| 待ち受ける側 | ヘルパー | ヘルパー（Linux と同じ） | ヘルパーがパイプを作成し、ゲートウェイが接続する |
| 接続相手の検証 | `SO_PEERCRED`（UID） | `LOCAL_PEERCRED` / `getpeereid`（UID）。任意で接続相手のコード署名も検証する（audit token → `SecCode`） | ヘルパーは接続相手のトークンを偽装（識別レベル）で読み取り、ゲートウェイのサービス SID だけを受け付ける。ゲートウェイはアクティブなコンソールセッションの想定した種類のアカウント（人が使用するアカウントか SYSTEM）**かつ**インストール先のディレクトリの中にあるヘルパーの実行ファイルだけを受け付ける |
| 管理用ソケット | Unix ソケット、同じ規則 | Unix ソケット、同じ規則 | 名前付きパイプ。昇格した管理者だけ |
| 設定、パスキー | `~/.config/y2-remote`（0700） | `~/Library/Application Support/y2-remote`（0700） | `%ProgramData%\y2-remote\gateway`（DACL：SYSTEM、Administrators、ゲートウェイのサービス SID。継承なし） |
| 状態、監査ログ | `~/.local/state/y2-remote` | `~/Library/Application Support/y2-remote/state` | `%ProgramData%\y2-remote\gateway\state` |
| ログ | journal（stderr） | LaunchAgent で指定したファイルへの stderr（`~/Library/Logs/y2-remote/`） | Windows のイベントログ（Application、ソース `y2-remote-gateway` と `y2-remote-helper`） |
| サービスの管理 | systemd のユーザーユニット | launchd の LaunchAgent（ユーザーごと、`gui/<uid>` ドメイン） | サービスコントロールマネージャー（ゲートウェイとランチャーのサービス） |
| 異常終了の後の再起動（SR-06） | `RestartSec=1` | `KeepAlive` と `ThrottleInterval` 1（launchd の既定は 10 秒待つ） | 回復の操作：1 秒後に再起動 |
| ループバックでの待ち受け（SR-01） | 127.0.0.1 と ::1 を同じポートで | 同じ（共通のコード） | 同じ。加えて、ほかのアカウントが同じポートを bind できないように、待ち受けるすべてのソケットに `SO_EXCLUSIVEADDRUSE` を付ける |
| Tailscale のアドレス（`listen = tailscale`） | `tailscale ip -4` | アプリバンドルの中の Tailscale の CLI、または 100.64.0.0/10 のインターフェースのアドレス | `tailscale ip -4`。Program Files の中の Tailscale のディレクトリにあるものを実行し（`PATH` からは探さない）、管理者以外が書き込める場合は実行しない |
| ファイルの安全（SR-09） | `O_NOFOLLOW`、開いた記述子での検証、アトミックな rename | 同じコード（darwin にも同じ呼び出しがある） | `FILE_FLAG_OPEN_REPARSE_POINT` を付けた `CreateFile` とリパースポイントの確認、`GetSecurityInfo` での所有者と DACL の検証、明示的なセキュリティ記述子でのファイルの作成、アトミックな置き換えには `MoveFileEx` |
| プロセスの強化（SR-14） | `NoNewPrivileges`、seccomp、`UMask=0077`、任意で `ProtectSystem`… | Hardened Runtime、LaunchAgent での `Umask` 0077、必要以上の entitlement を付けない。ゲートウェイの App Sandbox は要検討 | 仮想サービスアカウント、最小限の必要な特権の一覧、制限付きのサービス SID（要確認）、プロセスの緩和策のポリシー（動的なコードなし、従来の仕組みでの DLL インジェクションなし、Microsoft の署名付きの DLL のみ、リモートのイメージなし） |

### 3.1 ゲートウェイの実装の状況（2026-12-19）

ゲートウェイと `ipc` モジュールに実装したもの（単体テストは Linux・macOS・Windows で実行しています）：

- **ヘルパーへの接続（Linux と macOS）**：Unix ソケットと、接続相手の UID の検証（`SO_PEERCRED`。macOS では
  `getpeereid` と同じ情報源の `LOCAL_PEERCRED`）を使用します。macOS の既定のソケットは、ヘルパーと同じ
  `<ユーザーごとの一時ディレクトリ>/y2-remote/helper.sock` です。cgo なしの Go からは `confstr(3)` を呼び出せず、
  `golang.org/x/sys/unix` にもないため、ゲートウェイは `/usr/bin/getconf DARWIN_USER_TEMP_DIR` を 1 回だけ実行します
  （絶対パスで、`PATH` からは探しません）。結果は、ユーザーが所有し、シンボリックリンクでなく、グループとほかのユーザーに権限の
  ないディレクトリの場合だけ使用します。`$TMPDIR` は使用しません。`sun_path` に収まらないソケットのパス（macOS は 103 バイト、
  Linux は 108 バイトまで）は、分かりやすいメッセージで拒否します
- **ヘルパーへの接続（Windows）**：`-socket auto`（既定）は、アクティブなコンソールセッションの helper（user）を
  意味し、接続を試みるたびに検索し直します。ゲートウェイは `\\.\pipe\y2-remote-<session>-user` を
  `SECURITY_IDENTIFICATION` で開き、パイプの所有者が人が使用するユーザーアカウントで、サーバーがそのセッションで動作し、
  その実行ファイルがゲートウェイ自身の実行ファイルと同じディレクトリ（インストール先）にある場合だけ受け入れます。
  ゲートウェイのサービスは、セッションにサインインしているユーザーを問い合わせできないため、helper（user）は
  セッションと実行ファイルで識別します（詳しくは [HELPER-WINDOWS.md](HELPER-WINDOWS.ja.md) の 2 章）。アクティブな
  コンソールセッションのヘルパーのパイプの名前を明示することもでき、`…-secure` のパイプでは所有者が SYSTEM で
  なければなりません。セッションの切り替え中と、コンソールでないセッションは許可しません。`auto` では、helper（secure）
  にも接続し、入力デスクトップに応じて 2 つを切り替えます（D22、D23、D25）
- **管理用のエンドポイント（Windows、ゲートウェイのサービス）**（2026-12-19 決定）：ゲートウェイが
  `NT SERVICE\y2-remote-gateway` で動作する場合、またはそのサービスが登録されている場合（`y2-remotectl` の側）、管理用の
  エンドポイントは `\\.\pipe\y2-remote-admin` です
  - `FILE_FLAG_FIRST_PIPE_INSTANCE`（名前がすでにある場合、ゲートウェイはパイプなしで起動し、ログに記録して、再試行を続ける）と `PIPE_REJECT_REMOTE_CLIENTS` で
    作成します。ゲートウェイは次の接続を待つインスタンスを常に 1 つ持ち、動作中は名前を空けません
  - 明示的な保護された DACL：ネットワークログオンは拒否、SYSTEM とサービスのアカウントはフルアクセス、
    Administrators は読み書き（パイプのインスタンスを作成する権利は含まない）。昇格していないプログラムは開けません
  - ゲートウェイは、接続相手を識別レベルで偽装して（接続相手は `SECURITY_IDENTIFICATION` でパイプを開く）
    トークンを読み取り、Administrators グループが有効（昇格した管理者）の場合だけ許可します
  - `y2-remotectl` は、パイプの所有者が `NT SERVICE\y2-remote-gateway` の場合だけ使用します（SID はサービスの名前から
    決まるため、サービスが一度も動作していなくても分かります）。ほかのアカウントが先に作成したパイプは拒否します
  - このため、`gateway enroll` と `y2-remotectl` は**管理者として**（管理者として開いたターミナルから）実行します。
    0.1.0-rc.2 までは、コンソールにサインインしている人であれば、管理者として開かなくても使用できました
- **管理用のエンドポイント（Windows、手動で実行するゲートウェイ）**（開発用）：名前付きパイプ
  `\\.\pipe\y2-remote-u-<ユーザーの SID>-admin` です。Unix の管理用ソケットと同じ規則に従います：`FILE_FLAG_FIRST_PIPE_INSTANCE`、
  `PIPE_REJECT_REMOTE_CLIENTS`、ネットワークログオンを拒否しゲートウェイ自身のユーザーだけを許可する保護された DACL、
  両端で接続相手が同じユーザーであることの検証
- **Windows での同じユーザー用のエンドポイント**：`-socket`・`-admin-socket` にそれ以外の値（Unix と同じくパスなど）を指定すると、
  パスのハッシュで名前を付けた、同じユーザー用のパイプを表します。`$XDG_RUNTIME_DIR` がある場合の既定は、Unix と同じく
  `$XDG_RUNTIME_DIR\y2-remote\helper.sock` と `admin.sock` になり、テストが動作中のゲートウェイのパイプに接続することはありません
- **既定のディレクトリ**（`$XDG_CONFIG_HOME`・`$XDG_STATE_HOME`・`$XDG_RUNTIME_DIR` での上書きはどの OS でも有効で、
  テストの保護機能 `Y2_TEST_SANDBOX` もどの OS でも同じように動作します）：

  | | Linux | macOS | Windows |
  |---|---|---|---|
  | 設定、パスキー | `~/.config/y2-remote` | `~/Library/Application Support/y2-remote` | `%ProgramData%\y2-remote\gateway` |
  | 状態、監査ログ | `~/.local/state/y2-remote` | `~/Library/Application Support/y2-remote/state` | `%ProgramData%\y2-remote\gateway\state` |
  | システムの設定 | `/etc/y2-remote` | `/etc/y2-remote` | `%ProgramData%\y2-remote` |

- **サービスの配置（Windows）**（2026-12-19 決定）：`%ProgramData%` には、どのユーザーもフォルダーを作成できます。そのため、
  インストーラーより先にほかのアカウントが `%ProgramData%\y2-remote` や `...\gateway` を作成するおそれがあります
  （スクワッティング）。この 2 つのディレクトリは、ほかの非公開のファイルの規則とは分けて扱います
  - 作成できるのは SYSTEM か昇格した管理者だけです（インストーラーか、管理者として一度実行したゲートウェイ）。継承を無効にし、
    明示的な DACL で作成します：SYSTEM・Administrators・`NT SERVICE\y2-remote-gateway` にフルアクセス。Users・Everyone・
    Authenticated Users・CREATOR OWNER の項目は含めません。ほかのユーザーには、インストーラーを使用するよう求めるエラーを返します
  - すでにあるものは、ディレクトリである（シンボリックリンクやジャンクションでない）、所有者が SYSTEM か
    Administrators グループ、DACL が保護されている、許可の項目がすべて SYSTEM・Administrators・ゲートウェイの
    アカウントのもの、のすべてを満たす場合だけ使用します。満たさない場合、ゲートウェイは起動せず、**修復もしません**（管理者が
    削除してインストールし直します）。ゲートウェイがその中にディレクトリを用意するたびに検証します
  - その中のもの（`credentials`、`state`、監査ログ、ゲートウェイが書き込む設定）は、ゲートウェイが非公開の規則で作成します：
    所有者はサービスのアカウント、そのアカウントだけを許可する保護された DACL
  - `%ProgramData%\y2-remote\gateway.conf`（システムの設定）には、設定ファイルの規則をそのまま適用します：所有者が SYSTEM・
    Administrators・TrustedInstaller で、ほかの誰も書き込めないこと
- **ファイルの安全（SR-09、Windows）**：ファイルとディレクトリは必ず `FILE_FLAG_OPEN_REPARSE_POINT` を付けて開き、
  ハンドルで検証します（`GetFileInformationByHandle`：リパースポイントでない、想定した種類。`GetFileType`：ディスクの
  ファイル）。所有者（`GetSecurityInfo`）は、現在のユーザーか、トークンの既定の所有者（昇格した管理者の場合は
  Administrators グループ）でなければなりません。「0700/0600」は現在のユーザーだけを許可する保護された DACL で、それより
  広い DACL は置き換え（Unix の `chmod` に相当）、新しいファイルとディレクトリはその DACL（と所有者 = ユーザー）で
  作成します。書き換えは一時ファイルを `MoveFileEx(MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH)` で置き換えます
- **設定ファイル（Windows）**：「root」に相当するのは SYSTEM・Administrators・TrustedInstaller です。DACL がほかのアカウントに
  書き込みを許可しているファイルと、信頼できないアカウントが所有するファイルは拒否します。ディレクトリが書き込み可能な場合は、
  Unix と同じく警告だけを行います
- **ループバックでの待ち受け（SR-01）**：どの OS でも同じコードで 127.0.0.1 と ::1 を確保します。Windows では、
  ゲートウェイが待ち受けるすべてのソケット（HTTP、ICE の TCP と UDP）に `bind` の前に `SO_EXCLUSIVEADDRUSE` を付け
  （Go は Windows では既定で何も付けません）、`WSAEADDRINUSE`・`WSAEACCES` を「ポートが使われている」として扱います。
  Linux と macOS は変更していません（Go が付ける `SO_REUSEADDR` は、そこでは `TIME_WAIT` のポートの再利用だけを許可します）
- **`y2-remotectl` のターミナルの判定**：Linux は `TCGETS`、macOS は `TIOCGETA`、Windows は `GetConsoleMode` を使用します

Windows のサービスとしての動作：gateway.exe はサービス `y2-remote-gateway` として動作します（停止の要求で停止し、ログは
イベントログ（ソース `y2-remote-gateway`）に出力します）。`gateway service-layout` は、昇格した管理者として `%ProgramData%` の
配置を作成します。ランチャーは、自分の記録と各 helper の標準エラー出力を、イベントログ（ソース `y2-remote-helper`）に出力します（1 行で 1 件、
先頭に `component=launcher` か `role=user|secure session=N`。helper ごとに 10 秒に 60 行まで、超えた分は数だけ）。Application のログはコンピューターのほかのユーザーも読み取れるため、ロックの時刻や、昇格したプログラムが前面にあった時刻は出力しません。2 つのサービスはインストーラー（`packaging/windows/`）が登録します。
開発用のコンピューターでは、`scripts/windows/install-services.ps1` でも同じように登録できます。

まだ実装していないもの：macOS でのコード署名の検証、
CLI を使用しない Tailscale のアドレスの取得、macOS と Windows の TLS の既定のパス（どの OS でも `/etc/y2-remote/tls`
を使用するため、`-tls-cert` と `-tls-key` を指定してください）。設定の変更後の再起動では、Linux と macOS では自分自身を実行し直し、
Windows では終了コード 75 で終了して、サービスの管理機能が再起動します。

**ゲートウェイが待ち受けるネットワーク**：ループバックと Tailscale は、どの OS でも使用できます。自分の VPN や LAN
（`listen = network:…`）は Linux だけの実装で、ほかの OS では、この設定があるとゲートウェイは起動を拒否します。Windows の
インストーラーが追加するファイアウォールの規則も、tailnet のアドレスだけを許可します。

ロック画面と UAC の確認画面は、helper（secure）を通して、映像も入力も使用できます（D22）。Ctrl+Alt+Del は送信しません。

## 4. 作業の順番（案）

1. 最初に Linux のクリップボード（[CLIPBOARD.md](CLIPBOARD.ja.md)）：DataChannel、IPC のメッセージ、ゲートウェイのポリシー、クライアントの
   UI はすべての OS で共通で、Linux であれば今すぐエンドツーエンドでテストできる（selftest）
2. 並行して：ゲートウェイの移植のためのレイヤー（IPC のトランスポート、管理用ソケット、ファイルの安全、darwin と
   windows のパス）と、macOS と Windows の CI のランナーでの単体テスト
3. macOS のヘルパーと、Windows のヘルパー／ランチャー。それぞれ次の順に進める：映像のみ → 入力 → 確定文字列 → カーソル →
   クリップボード → パッケージ化
4. Windows のセキュアデスクトップ（ロック画面、UAC）は、入力が動作した直後に行う。プロセスの構成に影響するため

## 5. 未決定だった項目の決定（2026-12-19、2 回目の確認）

| ID | 項目 | 決定 |
|---|---|---|
| D1 | macOS の最小バージョン | **macOS 14** |
| D2 | macOS の確定文字列 | **Unicode のキーイベント。代替手段はクリップボード** |
| D3 | Apple Developer Program（Developer ID、公証） | **保留**：macOS 版の最初のリリースの前に所有者が決める |
| D4 | テスト用の Mac 向けのビルド | **CI の成果物を、Mac の上で `codesign` でアドホックに署名し直す**（テスト用の Mac には Command Line Tools をインストールしない） |
| D5 | macOS のロック画面 | **最初のバージョンでは対応しない** |
| D6 | Windows のプロセスの構成 | **ヘルパーを 2 つ**。制限付きのトークンで動作する SYSTEM のヘルパーは、セキュアデスクトップだけを扱う |
| D7 | Windows の画面の取得とエンコード | **小さな C++ の子プログラム**。`y2-capture` と同じ規則に従う：ほかのプロセスからの入力を検証し、コンパイラーでの強化（`/GS`、`/guard:cf`、`/Qspectre`、CET のシャドウスタック `/CETCOMPAT`、`/DYNAMICBASE`、`/HIGHENTROPYVA`、`/NXCOMPAT`）、AddressSanitizer でのテスト、ファジング |
| D8 | リリース用の Windows のコード署名 | **有料の証明書は購入しない。最初のバージョンは署名のない試用版**（2026-12-23）。`uiAccess` は使用せず、ランチャーがトークンにフラグを付ける方法も試さない |
| D9 | 通常のデスクトップでの昇格したウィンドウへの入力 | **制限として受け入れ、ドキュメントに記載する**。昇格したウィンドウが前面にある間は、注入した入力がどこにも届かない（2026-12-20 確認）。その間、クライアントに通知を表示する（CONTROL `input_blocked`）。`uiAccess` と、helper（secure）に通常のデスクトップも扱わせる案は、D8 のときに改めて比較する。helper（secure）が接続している間は **D25 に置き換えた**（2026-12-21）。接続していないときは通知が残る |
| D10 | 物理画面 | **受け入れてドキュメントに記載する** |
| D11 | クリップボードの上限 | **CLIPBOARD.md の 3 章の既定値**（文字 1 MiB、画像 32 MiB、ファイル 256 MiB、1 回の転送で 20 ファイルと 1 GiB、8 MiB/s） |
| D12 | 切断後の共有した内容 | **y2-remote が書き込み、現在もクリップボードの所有者である場合だけ消去する**。その後にホストでほかのものをコピーしていた場合は、そのままにする |
| D13 | ホスト → クライアントのファイル | **タップ（クリック）の後にダウンロード** |
| D14 | 受信したファイルのフォルダー | **`~/Downloads/y2-remote`**（ディレクトリは 0700、ファイルは 0600） |
| D15 | 画像 | **PNG をそのまま転送する** |
| D16 | Windows：ゲートウェイの設定と状態の保存場所（3 回目の確認） | **`%ProgramData%\y2-remote\gateway`**。インストーラーが明示的な DACL で作成する。所有者が異なるか DACL が広い既存のディレクトリは、修復せずに拒否する（3.1 節） |
| D17 | Windows：管理用パイプを使用できるユーザー（3 回目の確認） | **昇格した管理者と、コンソールの前の人**（アクティブなコンソールセッションでの、リモートデスクトップでない対話ログオン。サービスはコンソールのユーザーを問い合わせできないため、セッションで識別する）。そのため、コンソールの標準ユーザーも登録のトークンを作成できる。**2026-12-26 に変更：昇格した管理者だけ**（3.1 節） |
| D18 | macOS と Windows：外部から画面共有を停止されたとき（3 回目の確認） | **Linux と同じ**（ヘルパーは終了せず、クライアントに通知し、次の接続で作り直す。5 分に 3 回まで）。実機での確認の後に実装する。macOS で画面収録の許可を取り消されたときは別の通知にする。macOS では、この別の通知を除いて 2026-12-24 に実装した（メニューバーの「共有を停止」）。Windows では 2026-12-27 に実装した。ユーザーのデスクトップに停止ボタンの付いたインジケーターを表示し、インジケーターを表示できない場合は画面を共有しない（[HELPER-WINDOWS.ja.md](HELPER-WINDOWS.ja.md) の 11 章） |
| D19 | CI（3 回目の確認） | **追加する**：y2-wincap のパーサーの Linux での検査（`make -C capture-win check`）と、ゲートウェイと `ipc` の macOS・Windows 向けのビルドの govulncheck |
| D20 | Windows：クリップボードの共有の範囲（2026-12-20） | **まず文字と PNG の画像を両方向**、Linux と共通のクリップボードの共有のコンポーネント（`ipc/clipshare`）で実装する。ファイルは後で対応する。ほかの形式だけの画像（ペイントや Print Screen の CF_DIB）は共有の対象にしない |
| D21 | Windows：画面がオフの場合とロック画面（2026-12-20） | **共有の間は画面をオフにせず、開始時にオンにする**。3 秒間映像が届かない場合はクライアントが通知する（すべてのホスト）。helper（secure）を使用するまでは、ロック画面を `locked` と通知し、Mac と同じ形でコンピューターの前での解除を求める（HELPER-WINDOWS.md の 3 章「画面がオフの場合」） |
| D22 | Windows：helper（secure）でできること（2026-12-20） | **ロック画面からの解除と、UAC の確認画面への応答**（はい・いいえ、要求された資格情報の入力）。**Ctrl+Alt+Del は送信しない**（システムの設定を変更しない）。2026-12-21 に実装（HELPER-WINDOWS.ja.md の 5 章） |
| D23 | Windows：helper（user）と helper（secure）の切り替え（2026-12-20） | 切り替えのたびに **1 秒間**、確定文字列とキーの押下を破棄し、クライアントは場面が変わると「キー入力」の欄を空にする（片方のデスクトップに向けた文字が、もう片方に入力されないように）。helper（secure）に接続できない間は、ロック画面か管理者の確認には入力できないと通知する。2026-12-21 に実装。切り替えはログに記録しない |
| D24 | Windows：言語とキーボードの種類で名前が決まらないキー配列（2026-12-21） | helper（user）が**その配列でキーが入力する文字を調べ**（`ToUnicodeEx`）、`us` か `jp` の表（`ipc/keychars`）の英字・数字・記号がすべて表のとおりのキーで入力できる場合は、その名前を通知する。一致しない場合は、これまでどおり配列の名前（`klid-…`）を通知する。日本語の配列が 101 キーのレイヤーで動作し、US と同じように入力されるテスト用のコンピューターで、`klid-04110409` と警告が出たことによる |
| D25 | Windows：通常のデスクトップの昇格したウィンドウへの入力（2026-12-21、D9 の制限を置き換える） | **昇格したプログラムのウィンドウ（整合性レベルが medium より上）が前面にある間は、helper（secure）が通常のデスクトップにも入力を注入する**。helper（secure）が自分で 100 ms ごとに確認し、注入のたびに注入のスレッドの上でもう一度確認する。ゲートウェイは、その間、入力を helper（secure）へ送信し、映像は helper（user）のものを使用する。helper（user）で押したキーは helper（secure）から解放する。確定文字列は、helper（user）と同じく Unicode のキーイベントで入力する（セキュアデスクトップでは決して使用しない）。切り替えはログに記録せず、ウィンドウの名前も出力しない。`uiAccess`（helper（user）に UIAccess のフラグを付ける案）は採用しなかった：信頼された署名か、Microsoft が文書化していない、ランチャーがトークンにフラグを付ける方法が必要で、helper（user）が同じユーザーのほかのプログラムにとって UAC を回避する手段になるため。ランチャーがフラグを付けられるかは、D8 を決めるときにテスト用のコンピューターで試す（HELPER-WINDOWS.ja.md 4 章） |

安全な入力（入力メソッドを使用せずに、ロック画面とパスワード入力欄に入力すること）の設計は
[SECURE-INPUT.md](SECURE-INPUT.ja.md) に記載しています。
