# helper-linux

[English](README.md)

GNOME（Wayland）用のヘルパーです。ホストの画面を取り込んでゲートウェイに渡し、届いた入力をホストに送ります。

画面と入力を扱う権限を持つのは、ホストの中でこのヘルパーだけです。ゲートウェイには権限を渡しません（[docs/ARCHITECTURE.ja.md](../docs/ARCHITECTURE.ja.md)）。

Go で書いています（cgo は使いません）。ゲートウェイとの通信（IPC）には、共有モジュール `../ipc` を使います（仕様は [docs/IPC.ja.md](../docs/IPC.ja.md)）。

## 担当範囲

- **画面の取り込み**：Mutter（GNOME のコンポジタ）の `org.gnome.Mutter.ScreenCast` と `RemoteDesktop` を、セッションバスから呼びます。
  ヘッドレスセッションでは、仮想モニタを作ります
- **エンコード**：GStreamer を子プロセスで動かします。VA-API の `vah264lpenc` か `vah264enc` があれば使い、なければ `x264enc` を使います。
  カーソルを端末の側で描くときは、C で書いた `y2-capture`（[../capture](../capture)）が、映像とカーソルの情報を PipeWire から受け取ります
- **入力**：ポインタとキーの操作を、Mutter の RemoteDesktop に送ります。KEY メッセージの `KeyboardEvent.code`（W3C の規格）は、evdev のキーコードに変換します
- **確定した文字列**：最小限の IBus エンジン（y2-remote-commit）が、`CommitText` でアプリに渡します。IBus を使えないときは、クリップボードに入れて貼り付けのキーを送ります

画面を共有するのは、端末がつながっている間だけです（ゲートウェイからの `capture_start` で始め、`capture_stop` で終えます）。共有している間、GNOME は上のバーに表示を出します。

## 使わないもの

- **uinput は使いません。** input グループや udev ルールで書き込みの権限を与えると、コンポジタを通さずに、すべてのセッションに入力を送れるようになります。
  ログイン画面やロック画面も例外ではありません（[SECURITY.ja.md](../SECURITY.ja.md)）
- X11 には対応していません

## 主なフラグ

`helper-linux -h` で一覧を表示します。同じ項目を、設定ファイル（`/etc/y2-remote/helper.conf` と `~/.config/y2-remote/helper.conf`）にも書けます
（[docs/CONFIGURATION.ja.md](../docs/CONFIGURATION.ja.md)）。
