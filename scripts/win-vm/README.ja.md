# Windows のテスト用のコンピューターでのエンドツーエンドの確認

[English](README.md)

Windows 版を、人が使用するのと同じ形で Linux のホストから確認するためのツールです。ブラウザが Windows のテスト用のコンピューター（仮想マシン）の
ゲートウェイに接続し、キー・クリック・確定文字列はすべて web のクライアントとその DataChannel を通ります。コンピューターの状態は ssh で
読み取り、コンピューターの上ではキー入力もクリックもしません。

| ファイル | 実行する場所 | 動作 |
|---|---|---|
| `e2e-start.sh DIR` | Linux のホスト | 2 つの PowerShell のスクリプトをコンピューターにコピーし、そこで 1 回限りの登録の URL を作成し、`e2e-client.mjs` をバックグラウンドで起動する。コマンドのソケットは `DIR/client.sock` |
| `e2e-client.mjs` | Linux のホスト（Node 22、Chrome） | 一時的なプロファイルと仮想の認証器を持つヘッドレスの Chrome。テスト用のパスキー `auto-e2e` を登録して接続し、コマンド（下）を受け付ける |
| `vm-enroll.ps1` | テスト用のコンピューター（昇格して実行） | `gateway enroll --admin --label auto-e2e`。URL はファイルにだけ出力する |
| `vm-probe.ps1` | テスト用のコンピューター（ssh 経由） | 入力デスクトップ、前面のウィンドウ（プロセス、整合性レベル）、そのウィンドウの IME、押されたままの修飾キーとボタン、メモ帳のウィンドウの文字を読み取る。イベントログの y2-remote の行を表示する。指定した時刻より後に起動したメモ帳・regedit・cmd のウィンドウを閉じる |

## 前提

- ゲートウェイとランチャーが、コンピューターの上でサービスとして動作している（`scripts/windows/install-services.ps1`）
- ゲートウェイはコンピューターの 127.0.0.1:28443（HTTP）と 28444（ICE）で待ち受け、RP ID は `localhost`。ssh のトンネルで、両方の
  ポートをホストの 127.0.0.1 に転送する
- コンピューターの作業用のフォルダー（既定は `%USERPROFILE%\y2work`）に `run-as-task.ps1` がある。そのフォルダーのスクリプトを、
  テスト用の管理者の昇格したスケジュールタスクとして実行し、出力を表示するもの
- 環境変数：`Y2_VM`（user@アドレス）、`Y2_VM_KEY`（そこへの ssh の鍵）

## 使い方

```sh
scripts/win-vm/e2e-start.sh "$DIR"
c() { curl -s --unix-socket "$DIR/client.sock" -d "$1" http://x/do; }
c '{"op":"key","code":"KeyR","mods":["MetaLeft"]}'      # Win+R
c '{"op":"type","text":"notepad"}'                      # 英字・数字・空白をキーで入力
c '{"op":"key","code":"Enter","mods":["ControlLeft","ShiftLeft"]}'
c '{"op":"click","x":538,"y":564}'                      # ホストのピクセル。"button"、"to":[x,y]（ドラッグ）、"hold"
c '{"op":"text","text":"あいう"}'                        # 確定文字列。"compose" で変換中の状態を経てから確定
c '{"op":"status"}'                                     # 接続、映像のフレーム、通知
c '{"op":"trace"}'                                      # 前回の trace 以降にページが送信したもの（文字は長さだけ）
c '{"op":"keyrow"}'                                     # キーの列を表示し（キーボードなしでも）、ボタンの一覧を返す
c '{"op":"row","id":"meta","hold":700}'                 # キーの列のボタンを押す。Win の長押しでスタート メニューが開く
c '{"op":"shot","path":"/どこか/private.png"}'          # ページのスクリーンショット。確認したら削除する
ssh … 'powershell -File %USERPROFILE%\y2work\vm-probe.ps1 state'
c '{"op":"quit"}'                                       # パスキー auto-e2e を削除して終了する
```

ほかのコマンド：`down`、`up`（キー 1 つ）、`move`、`wheel`、`focus`、`release`、`sleep`

## 機密情報と後片付け

- 登録の URL には 1 回限りのトークンが含まれている。表示はしない。コンピューターの上のファイルに出力し、ローカルの非公開のファイルにコピーして
  コンピューターの上からすぐに削除し、ローカルのファイルもクライアントが読み取ったら削除する
- `quit`（と SIGTERM）は、ログインしたセッションから、ラベル `auto-e2e` のパスキーをすべて削除する。その前にクライアントが
  異常終了したときは、ほかの管理者のセッションの `/admin` のページから削除する
- クライアントの Chrome のプロファイルは一時フォルダーで、クライアントが終了すると削除される
- スクリーンショットとメモ帳の文字はテストの入力だけ。スクリーンショットはリポジトリの外に保存し、確認したら削除する
