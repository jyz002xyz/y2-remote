# macOS と Windows：決定事項と OS ごとの差（設計）

[English](PLATFORMS.md)

**状態：設計のみ、未実装。** macOS 版と Windows 版の設計は
[HELPER-MACOS.md](HELPER-MACOS.ja.md) と [HELPER-WINDOWS.md](HELPER-WINDOWS.ja.md) に、クリップボードの共有（すべての OS）の設計は
[CLIPBOARD.md](CLIPBOARD.ja.md) にあります。実装は、持ち主がこれらの設計を確かめてから始めます。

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

## 2. どの OS でも変わらないこと

- ブラウザのクライアント、WebRTC（H.264 + DataChannel）、WebAuthn、ログインセッション：ゲートウェイのコードは共通です
- IPC v1（[IPC.md](IPC.ja.md)）と DataChannel のメッセージは OS に依存しません。新しいヘルパーは
  同じメッセージを実装し、OS ごとの細部（キーコード、座標、文字の注入）はヘルパーの中に閉じ込めます
- 権限を分けた 2 つのプロセス：ゲートウェイは画面と入力の権限を持たず、ヘルパーだけが持ちます。
  ゲートウェイが認証を行い、ヘルパーは認証済みの IPC の相手だけを信頼します
- セキュリティ検査の規則（SR-01〜SR-25）は、どの OS にも当てはめます。各設計文書には、
  それらをそのプラットフォームに対応づける節があります

## 3. ゲートウェイ：OS ごとの差

ゲートウェイ（Go、cgo なし）は、`y2-remotectl` の端末の確認 1 か所（`TCGETS`）を除けば、すでに macOS 向けにビルドできます。
Windows 向けには、IPC のトランスポートと `ipc/safefile` の Windows の実装がまだありません。

| 項目 | Linux（現在） | macOS（設計） | Windows（設計） |
|---|---|---|---|
| IPC のトランスポート | Unix ソケット `$XDG_RUNTIME_DIR/y2-remote/helper.sock`（0600、ディレクトリは 0700） | 利用者ごとの一時ディレクトリ（`confstr(_CS_DARWIN_USER_TEMP_DIR)`、0700）の Unix ソケット：`…/T/y2-remote/helper.sock`。`sun_path` は 104 バイトまでなので、起動時にパスを確かめる | 名前付きパイプ `\\.\pipe\y2-remote-<session>-<role>`。明示的な DACL、`PIPE_REJECT_REMOTE_CLIENTS`、`FILE_FLAG_FIRST_PIPE_INSTANCE` を付ける |
| 待ち受ける側 | ヘルパー | ヘルパー（Linux と同じ） | ヘルパーがパイプを作り、ゲートウェイが接続する |
| ピアの確認 | `SO_PEERCRED`（UID） | `LOCAL_PEERCRED` / `getpeereid`（UID）。任意で相手のコード署名も確かめる（audit token → `SecCode`） | パイプの相手のプロセス → トークン：ヘルパーはゲートウェイのサービス SID だけを受け付け、ゲートウェイは想定したアカウント（そのセッションの利用者か SYSTEM）**かつ**インストール先のディレクトリの中にあるヘルパーの実行ファイルだけを受け付ける |
| 管理用ソケット | Unix ソケット、同じ規則 | Unix ソケット、同じ規則 | 名前付きパイプ。DACL：Administrators とコンソールセッションの対話ユーザー |
| 設定、パスキー | `~/.config/y2-remote`（0700） | `~/Library/Application Support/y2-remote`（0700） | `%ProgramData%\y2-remote\gateway`（DACL：SYSTEM、Administrators、ゲートウェイのサービス SID。継承なし） |
| 状態、監査ログ | `~/.local/state/y2-remote` | `~/Library/Application Support/y2-remote/state` | `%ProgramData%\y2-remote\gateway\state` |
| ログ | journal（stderr） | LaunchAgent で指定したファイルへの stderr（`~/Library/Logs/y2-remote/`） | Windows のイベントログ（Application、ソース `y2-remote`） |
| サービスの管理 | systemd のユーザーユニット | launchd の LaunchAgent（利用者ごと、`gui/<uid>` ドメイン） | サービスコントロールマネージャー（ゲートウェイと起動役のサービス） |
| 異常終了の後の再起動（SR-06） | `RestartSec=1` | `KeepAlive` と `ThrottleInterval` 1（launchd の既定は 10 秒待つ） | 回復の操作：1 秒後に再起動 |
| ループバックでの待ち受け（SR-01） | 127.0.0.1 と ::1 を同じポートで | 同じ（共通のコード） | 同じ。加えて、ほかのアカウントが同じポートを bind できないよう、待ち受けるすべてのソケットに `SO_EXCLUSIVEADDRUSE` を付ける |
| Tailscale のアドレス（`listen = tailscale`） | `tailscale ip -4` | アプリのバンドルの中の Tailscale の CLI、または 100.64.0.0/10 のインターフェースのアドレス | 100.64.0.0/10 のインターフェースのアドレス（ゲートウェイが子プロセスを禁止できるよう、子プロセスを使わない） |
| ファイルの安全（SR-09） | `O_NOFOLLOW`、開いた記述子での確認、アトミックな rename | 同じコード（darwin にも同じ呼び出しがある） | `FILE_FLAG_OPEN_REPARSE_POINT` を付けた `CreateFile` と再解析ポイントの確認、`GetSecurityInfo` での所有者と DACL の確認、明示的なセキュリティ記述子でのファイルの作成、アトミックな置き換えには `MoveFileEx` |
| プロセスの強化（SR-14） | `NoNewPrivileges`、seccomp、`UMask=0077`、任意で `ProtectSystem`… | Hardened Runtime、LaunchAgent での `Umask` 0077、必要以上の entitlement を付けない。ゲートウェイの App Sandbox は要検討 | 仮想サービスアカウント、最小限の必要な特権の一覧、制限付きのサービス SID（要確認）、プロセスの緩和策のポリシー（動的なコードなし、子プロセスなし、Microsoft の署名付きの DLL のみ、リモートのイメージなし） |

## 4. 作業の順番（案）

1. 最初に Linux のクリップボード（[CLIPBOARD.md](CLIPBOARD.ja.md)）：DataChannel、IPC のメッセージ、ゲートウェイのポリシー、クライアントの
   UI はすべての OS で共通で、Linux なら今すぐ端から端まで試験できる（selftest）
2. 並行して：ゲートウェイの移植のための層（IPC のトランスポート、管理用ソケット、ファイルの安全、darwin と
   windows のパス）と、macOS と Windows の CI のランナーでの単体テスト
3. macOS のヘルパーと、Windows のヘルパー／起動役。それぞれ次の順に進める：映像のみ → 入力 → 確定文字列 → カーソル →
   クリップボード → パッケージ化
4. Windows のセキュアデスクトップ（ロック画面、UAC）は、入力が動いた直後に行う。プロセスの構成を左右するため

## 5. 決めてほしい点（持ち主向け）

| ID | 問い | 選択肢（最初が案） |
|---|---|---|
| D1 | macOS の最低の版 | macOS 14 / macOS 15 のみ |
| D2 | macOS の確定文字列 | Unicode のキーイベント + クリップボードでの代替 / 独自の入力メソッド（InputMethodKit） / クリップボードのみ |
| D3 | Apple Developer Program（Developer ID、公証） | macOS 版の最初のリリースの前に加入する / 自分でビルドしたものだけにする |
| D4 | 試験用の Mac 向けのビルド | CI の成果物を Mac の上で自己署名の証明書で署名し直す / Mac に Command Line Tools を入れる（システム全体） |
| D5 | macOS のロック画面 | 最初の版では扱わない / 今すぐ調べる |
| D6 | Windows のプロセスの構成 | ヘルパーを 2 つ（利用者用とセキュア用。SYSTEM はセキュアデスクトップに限る） / SYSTEM で動くヘルパーを 1 つ |
| D7 | Windows の取得とエンコード | 小さな C++ の子プログラム / 純粋な Go での COM のバインディング |
| D8 | リリース用の Windows のコード署名 | リリースの前にクラウドの署名サービスか OV 証明書 / 自己署名のみ（個人での利用） |
| D9 | 通常のデスクトップでの昇格したウィンドウへの入力 | 最初は制限として受け入れ、後で `uiAccess` / 最初から `uiAccess` / セキュア用のヘルパーで扱う |
| D10 | 物理画面 | 受け入れて文書に書く / 仮想ディスプレイのドライバーを調べる（Windows） |
| D11 | クリップボードの上限 | CLIPBOARD.md の 3 章の既定値 / ほかの値 |
| D12 | 切断の後の共有した内容 | 残す / 確定文字列と同じように消す |
| D13 | ホスト → クライアントのファイル | タップの後にダウンロード / 自動でダウンロード |
| D14 | 受け取ったファイルのフォルダー | `~/Downloads/y2-remote` / 状態のディレクトリの下のフォルダー |
| D15 | 画像 | PNG をそのまま渡す / 受け取る側のヘルパーで再エンコードする（メタデータを取り除くが、CPU を使う） |
