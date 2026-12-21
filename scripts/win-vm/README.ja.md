# Windows の試験用の機械での端から端までの確かめ

[English](README.md)

Windows 版を、人が使うのと同じ形で Linux のホストから確かめるための道具です。ブラウザが Windows の試験用の機械（仮想の機械）の
ゲートウェイにつなぎ、キー・クリック・確定文字列はすべて web のクライアントとその DataChannel を通ります。機械の状態は ssh で
読み、機械の上では打鍵もクリックもしません。

| ファイル | 動く場所 | すること |
|---|---|---|
| `e2e-start.sh DIR` | Linux のホスト | 二つの PowerShell のスクリプトを機械へ写し、そこで 1 回限りの登録の URL を作り、`e2e-client.mjs` を裏で起動する。命令のソケットは `DIR/client.sock` |
| `e2e-client.mjs` | Linux のホスト（Node 22、Chrome） | 一時のプロフィールと仮想の認証器を持つヘッドレスの Chrome。試験用のパスキー `auto-e2e` を登録してつなぎ、命令（下）を受ける |
| `vm-enroll.ps1` | 試験用の機械（昇格して） | `gateway enroll --admin --label auto-e2e`。URL はファイルにだけ書く |
| `vm-probe.ps1` | 試験用の機械（ssh から） | 入力のデスクトップ、前面の窓（プロセス、整合性レベル）、その窓の IME、押されたままの修飾キーとボタン、メモ帳の窓の文字を読む。イベントログの y2-remote の行を出す。指定した時刻より後に起動したメモ帳・regedit・cmd の窓を閉じる |

## 前提

- ゲートウェイと起動役が、機械の上でサービスとして動いている（`scripts/windows/install-services.ps1`）
- ゲートウェイは機械の 127.0.0.1:28443（HTTP）と 28444（ICE）で待ち受け、RP ID は `localhost`。ssh のトンネルで、両方の
  ポートをホストの 127.0.0.1 へ運ぶ
- 機械の作業用のフォルダー（既定は `%USERPROFILE%\y2work`）に `run-as-task.ps1` がある。そのフォルダーのスクリプトを、
  試験用の管理者の昇格したタスクとして動かし、出力を表示するもの
- 環境変数：`Y2_VM`（user@アドレス）、`Y2_VM_KEY`（そこへの ssh の鍵）

## 使い方

```sh
scripts/win-vm/e2e-start.sh "$DIR"
c() { curl -s --unix-socket "$DIR/client.sock" -d "$1" http://x/do; }
c '{"op":"key","code":"KeyR","mods":["MetaLeft"]}'      # Win+R
c '{"op":"type","text":"notepad"}'                      # 英字・数字・空白をキーで
c '{"op":"key","code":"Enter","mods":["ControlLeft","ShiftLeft"]}'
c '{"op":"click","x":538,"y":564}'                      # ホストの画素。"button"、"to":[x,y]（ドラッグ）、"hold"
c '{"op":"text","text":"あいう"}'                        # 確定文字列。"compose" で変換中を経てから確定
c '{"op":"status"}'                                     # 接続、映像のフレーム、知らせ
c '{"op":"trace"}'                                      # 前の trace の後にページが送ったもの（文字は長さだけ）
c '{"op":"keyrow"}'                                     # キーの列を出し（キーボードなしでも）、ボタンの一覧を返す
c '{"op":"row","id":"meta","hold":700}'                 # キーの列のボタンを押す。Win の長押しでスタート メニューが開く
c '{"op":"shot","path":"/どこか/private.png"}'          # ページの画面写し。見たら消す
ssh … 'powershell -File %USERPROFILE%\y2work\vm-probe.ps1 state'
c '{"op":"quit"}'                                       # パスキー auto-e2e を消して終わる
```

ほかの命令：`down`、`up`（キー 1 つ）、`move`、`wheel`、`focus`、`release`、`sleep`

## 秘密と後片付け

- 登録の URL には 1 回限りのトークンが入っている。表示はしない。機械の上のファイルに書き、手元の非公開のファイルへ写して
  機械の上からすぐ消し、手元のファイルもクライアントが読んだら消す
- `quit`（と SIGTERM）は、ログインしたセッションから、ラベル `auto-e2e` のパスキーをすべて消す。その前にクライアントが
  止まったときは、ほかの管理者のセッションの `/admin` のページから消す
- クライアントの Chrome のプロフィールは一時のフォルダーで、クライアントが終わると消える
- 画面写しとメモ帳の文字は試験の入力だけ。画面写しはリポジトリの外に置き、確かめたら消す
