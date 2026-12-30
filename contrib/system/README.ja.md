# システムの設定を変更する手順（任意）

[English](README.md)

ここには、**システムの設定を変更する**スクリプトを置いています。どれを使用するかは任意です。
パッケージは、これらを `/usr/share/y2-remote/contrib/system/` に配置するだけで、実行はしません。内容を読み、必要なものだけを root で実行してください。

どのスクリプトも、何度実行しても結果は同じです。元に戻す方法も用意しています。

これらを使用しなくても、y2-remote は次の形で使用できます。

- 普段のデスクトップを操作する（ドロップインでヘルパーの起動の条件を外した場合）
- ホスト自身のブラウザから使用する（ローカル構成）

| スクリプト | 変更する内容 | 元に戻す方法 |
|---|---|---|
| `setup-headless-session.sh [--auto-resume] <ユーザー名>` | GDM のヘッドレスセッション（`gnome-headless-session@<ユーザー名>.service`）を有効にする。`--auto-resume` を付けると、ホストの前でのセッションが終了したときにヘッドレスセッションを再開する仕組みもインストールする（`/usr/local/libexec/y2-remote/headless-resume` と `/etc/systemd/system/y2-remote-headless-resume@.{path,service}`） | `teardown-headless-session.sh <ユーザー名>` |
| `headless-static-user.sh <ユーザー名>` | ヘッドレスセッションのユニットを、DynamicUser ではなく、専用のシステムユーザー `y2-headless`（主グループは gdm、ログインは不可）で実行するドロップインを配置する | `headless-static-user.sh --restore <ユーザー名>` |
| `lid-ignore.sh` | ノート PC のディスプレイを閉じても、logind が何もしないようにする（`/etc/systemd/logind.conf.d/70-y2-remote-lid-ignore.conf`） | `lid-ignore.sh --restore` |
| `disable-system-rdp.sh [--clear-credentials]` | gnome-remote-desktop のシステムの RDP（3389/tcp）を無効にし、RDP のパスワードで接続できないようにする | `disable-system-rdp.sh --restore`（削除した資格情報は元に戻らない） |

## ヘッドレスセッションとは

ホストの前の画面（seat0）を使用しない、物理モニターのない GNOME のセッションです。ヘルパーをこの中で実行すると、リモートでの操作がホストの画面に表示されません。

- GDM の `gnome-headless-session@.service` が必要です。GDM 50 で確認しました。このユニットがない GDM では使用できません
- 同じユーザーが、ホストの前でのログインとヘッドレスセッションを同時に使用することはできません。GDM が拒否します
- 自動ログインで開始するため、GNOME のログインキーリングのロックは解除されません。画面のロックを解除するには、ユーザーのパスワードが必要です。
  パスワードは、y2-remote の「キー入力」の欄から送信できます
- Ubuntu では、「Failed: The connection is closed」と表示されてユニットを開始できないことがあります。DynamicUser が使用する一時的な UID の名前を、
  システムバス（dbus-daemon）が解決できないためです。その場合は、先に `headless-static-user.sh` を実行してください

## 手順の例（Ubuntu 26.04）

```sh
cd /usr/share/y2-remote/contrib/system      # ソースから使用するときは contrib/system
sudo bash ./headless-static-user.sh "$USER"
sudo bash ./setup-headless-session.sh --auto-resume "$USER"
# 動作を確認した後で、必要に応じて
sudo bash ./lid-ignore.sh
sudo bash ./disable-system-rdp.sh
```

`--auto-resume` で使用する判定のスクリプトは、root が所有する `/usr/local/libexec/y2-remote/` にコピーして使用します。ユーザーが書き換えられる場所から実行しないためです。
スクリプトをアップデートしたら、`setup-headless-session.sh` をもう一度実行して、コピーも更新してください。

## テスト（root は不要）

```sh
./contrib/system/test-root-scripts.sh       # lid-ignore.sh と disable-system-rdp.sh を、名前空間の中でテストする
./contrib/system/test-headless-resume.sh    # 再開の判定と is-headless-session.sh を、偽のコマンドでテストする
```
