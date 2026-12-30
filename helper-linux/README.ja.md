# helper-linux

[English](README.md)

GNOME（Wayland）用のヘルパーです。ホストの画面を取得してゲートウェイに渡し、受信した入力をホストに注入します。

画面と入力を扱う権限を持つのは、ホストの中でこのヘルパーだけです。ゲートウェイには権限を与えません（[docs/ARCHITECTURE.ja.md](../docs/ARCHITECTURE.ja.md)）。

Go で実装しています（cgo は使用しません）。ゲートウェイとの通信（IPC）には、共有モジュール `../ipc` を使用します（仕様は [docs/IPC.ja.md](../docs/IPC.ja.md)）。

## 担当範囲

- **画面の取得**：Mutter（GNOME のコンポジター）の `org.gnome.Mutter.ScreenCast` と `RemoteDesktop` を、セッションバスから呼び出します。
  ヘッドレスセッションでは、仮想モニターを作成します
- **エンコード**：GStreamer を子プロセスで実行します。VA-API の `vah264lpenc` か `vah264enc` がある場合はそれを使用し、ない場合は `x264enc` を使用します。
  カーソルをデバイス側で描画するときは、C で実装した `y2-capture`（[../capture](../capture)）が、映像とカーソルの情報を PipeWire から受け取ります
- **入力**：ポインターとキーの操作を、Mutter の RemoteDesktop に送信します。KEY メッセージの `KeyboardEvent.code`（W3C の規格）は、evdev のキーコードに変換します
- **確定した文字列**：最小限の IBus エンジン（y2-remote-commit）が、`CommitText` でアプリに渡します。IBus を使用できない場合は、クリップボードに書き込んで貼り付けのキーを送信します

画面を共有するのは、デバイスが接続している間だけです（ゲートウェイからの `capture_start` で開始し、`capture_stop` で終了します）。共有している間、GNOME はトップバーにインジケーターを表示します。

## 使用しないもの

- **uinput は使用しません。** input グループや udev ルールで書き込みの権限を与えると、コンポジターを経由せずに、すべてのセッションに入力を注入できるようになります。
  ログイン画面やロック画面も例外ではありません（[SECURITY.ja.md](../SECURITY.ja.md)）
- X11 には対応していません

## 主なフラグ

`helper-linux -h` で一覧を表示します。同じ項目を、設定ファイル（`/etc/y2-remote/helper.conf` と `~/.config/y2-remote/helper.conf`）でも指定できます
（[docs/CONFIGURATION.ja.md](../docs/CONFIGURATION.ja.md)）。
