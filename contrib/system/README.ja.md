# システムの設定を変える手順（任意）

[English](README.md)

ここには、**システムの設定を変える**スクリプトを置いています。どれを使うかは任意です。
パッケージは、これらを `/usr/share/y2-remote/contrib/system/` に置くだけで、実行はしません。中身を読み、必要なものだけを root で実行してください。

どのスクリプトも、何度実行しても結果は同じです。元に戻す方法も用意しています。

これらを使わなくても、y2-remote は次の形で使えます。

- 普段のデスクトップを操作する（ドロップインでヘルパーの起動の条件を外したとき）
- ホスト自身のブラウザから使う（ローカル構成）

| スクリプト | すること | 元に戻す方法 |
|---|---|---|
| `setup-headless-session.sh [--auto-resume] <ユーザー名>` | GDM のヘッドレスセッション（`gnome-headless-session@<ユーザー名>.service`）を有効にする。`--auto-resume` を付けると、ホストの前でのセッションが終わったときにヘッドレスセッションを再開する仕組みも入れる（`/usr/local/libexec/y2-remote/headless-resume` と `/etc/systemd/system/y2-remote-headless-resume@.{path,service}`） | `teardown-headless-session.sh <ユーザー名>` |
| `headless-static-user.sh <ユーザー名>` | ヘッドレスセッションのユニットを、DynamicUser ではなく、専用のシステムユーザー `y2-headless`（主グループは gdm、ログインは不可）で動かすドロップインを置く | `headless-static-user.sh --restore <ユーザー名>` |
| `lid-ignore.sh` | ノートパソコンの蓋を閉じても、logind が何もしないようにする（`/etc/systemd/logind.conf.d/70-y2-remote-lid-ignore.conf`） | `lid-ignore.sh --restore` |
| `disable-system-rdp.sh [--clear-credentials]` | gnome-remote-desktop のシステムの RDP（3389/tcp）を無効にし、RDP のパスワードで入れる口を閉じる | `disable-system-rdp.sh --restore`（消した資格情報は戻らない） |

## ヘッドレスセッションとは

ホストの前の画面（seat0）を使わない、物理モニタのない GNOME のセッションです。ヘルパーをこの中で動かすと、遠隔での操作がホストの画面に映りません。

- GDM の `gnome-headless-session@.service` が要ります。GDM 50 で確認しました。このユニットがない GDM では使えません
- 同じユーザーが、ホストの前でのログインとヘッドレスセッションを同時に使うことはできません。GDM が拒否します
- 自動ログインで始まるので、GNOME のログイン鍵束は開かれません。画面のロックを解除するには、ユーザーのパスワードが要ります。
  パスワードは、y2-remote の「キー入力」の欄から送れます
- Ubuntu では、「Failed: The connection is closed」と出てユニットを開始できないことがあります。DynamicUser が使う一時的な UID の名前を、
  システムバス（dbus-daemon）が調べられないためです。そのときは、先に `headless-static-user.sh` を実行してください

## 手順の例（Ubuntu 26.04）

```sh
cd /usr/share/y2-remote/contrib/system      # ソースから使うときは contrib/system
sudo bash ./headless-static-user.sh "$USER"
sudo bash ./setup-headless-session.sh --auto-resume "$USER"
# 動くことを確かめた後で、必要なら
sudo bash ./lid-ignore.sh
sudo bash ./disable-system-rdp.sh
```

`--auto-resume` で使う判定のスクリプトは、root が所有する `/usr/local/libexec/y2-remote/` にコピーして使います。ユーザーが書き換えられる場所から実行しないためです。
スクリプトを更新したら、`setup-headless-session.sh` をもう一度実行して、コピーも更新してください。

## 試験（root は不要）

```sh
./contrib/system/test-root-scripts.sh       # lid-ignore.sh と disable-system-rdp.sh を、名前空間の中で試す
./contrib/system/test-headless-resume.sh    # 再開の判定と is-headless-session.sh を、偽のコマンドで試す
```
