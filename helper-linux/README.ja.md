# helper-linux

[English](README.md)

GNOME（Wayland）用のヘルパー。Go（cgo なし）で書き、IPC は共有モジュール `../ipc` を使う（仕様は [docs/IPC.ja.md](../docs/IPC.ja.md)）。
このマシンで画面と入力の権限を持つのは、このヘルパーだけ。ゲートウェイには権限を渡さない（[docs/ARCHITECTURE.ja.md](../docs/ARCHITECTURE.ja.md)）。

## 担当範囲

- 画面の取得：Mutter の `org.gnome.Mutter.ScreenCast` / `RemoteDesktop`（セッションバス）。ヘッドレスセッションでは仮想モニタを作る
- エンコード：GStreamer を子プロセスで動かす（VA-API の `vah264lpenc` / `vah264enc` が使えれば使い、なければ `x264enc`）。
  カーソルを手元で描く経路では、`y2-capture`（[../capture](../capture)、C）が PipeWire から映像とカーソルのメタデータを受け取る
- 入力の注入：Mutter の RemoteDesktop（ポインタ・キー）。KEY の W3C `KeyboardEvent.code` を evdev のキーコードに直す
- 確定文字列：最小限の IBus のエンジン（y2-remote-commit）として `CommitText` で渡す。使えなければクリップボードと貼り付けのキー
- 画面共有はクライアントの接続中だけ行う（ゲートウェイの `capture_start` / `capture_stop`）。共有中は GNOME の上部バーに表示が出る

## 使わないもの

- **uinput は使わない**。input グループや udev ルールでの書き込み権限は、コンポジタを迂回して、全セッション（ログイン画面や
  ロック画面を含む）に入力を注入できてしまうため（[SECURITY.ja.md](../SECURITY.ja.md)）
- X11 には対応していない

## 主なフラグ

`helper-linux -h` で一覧を出す。設定ファイル（`/etc/y2-remote/helper.conf`、`~/.config/y2-remote/helper.conf`）でも指定できる
（[docs/CONFIGURATION.ja.md](../docs/CONFIGURATION.ja.md)）。
