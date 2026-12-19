# システムの設定を変える手順（任意）

[English](README.md)

ここにあるスクリプトは、**システムの設定を変えます**。パッケージを入れただけでは実行されません
（パッケージでは `/usr/share/y2-remote/contrib/system/` に置かれるだけです）。内容を読み、必要なものだけを選んで root で実行してください。
どれも何度実行してもよく（冪等）、元に戻す手段があります。

y2-remote の本体（ゲートウェイとヘルパー）は、これらがなくても、普段のデスクトップ（ドロップインでヘルパーの条件を外したとき）や
ローカル構成で使えます。

| スクリプト | 変えるもの | 元に戻す |
|---|---|---|
| `setup-headless-session.sh [--auto-resume] <利用者>` | GDM のヘッドレスセッション（`gnome-headless-session@<利用者>.service`）を有効にする。`--auto-resume` で、ローカルのセッションが終わったときにヘッドレスセッションを再開する仕組み（`/usr/local/libexec/y2-remote/headless-resume`、`/etc/systemd/system/y2-remote-headless-resume@.{path,service}`）を入れる | `teardown-headless-session.sh <利用者>` |
| `headless-static-user.sh <利用者>` | ヘッドレスセッションのユニットを、DynamicUser ではなく専用のシステムユーザー `y2-headless`（主グループ gdm、ログイン不可）で動かすドロップインを置く | `headless-static-user.sh --restore <利用者>` |
| `lid-ignore.sh` | ノート PC の蓋のスイッチを logind に無視させる（`/etc/systemd/logind.conf.d/70-y2-remote-lid-ignore.conf`） | `lid-ignore.sh --restore` |
| `disable-system-rdp.sh [--clear-credentials]` | gnome-remote-desktop のシステムの RDP（3389/tcp）を無効にする（RDP のパスワードの入り口を閉じる） | `disable-system-rdp.sh --restore`（消した資格情報は戻らない） |

## ヘッドレスセッションについて

- 機械の前の画面（seat0）を使わず、物理モニタのない GNOME のセッションの中でヘルパーを動かします。遠隔の操作が、機械の画面に映りません
- GDM 50 の `gnome-headless-session@.service` で確認しています。このユニットがない GDM では使えません
- Ubuntu では、システムバス（dbus-daemon）が DynamicUser の一時的な UID を名前に解決できず、ユニットの開始が
  「Failed: The connection is closed」で失敗することがあります。そのときは `headless-static-user.sh` を先に実行します
- ヘッドレスセッションは自動ログインで始まるので、GNOME のログイン鍵束は開かれません。画面のロックの解除には、利用者のパスワードが要ります
  （y2-remote の「鍵入力」の欄を使えます）
- 同じ利用者のローカルのログインと、ヘッドレスセッションは同時に使えません（GDM が拒否します）

## 手順の例（Ubuntu 26.04）

```sh
cd /usr/share/y2-remote/contrib/system      # ソースからなら contrib/system
sudo bash ./headless-static-user.sh "$USER"
sudo bash ./setup-headless-session.sh --auto-resume "$USER"
# 確かめたら（任意）
sudo bash ./lid-ignore.sh
sudo bash ./disable-system-rdp.sh
```

`--auto-resume` の判定のスクリプトは、利用者が書き換えられる場所から実行しないよう、root の所有の `/usr/local/libexec/y2-remote/` に複製してから使います。
スクリプトを更新したときは、もう一度 `setup-headless-session.sh` を実行して複製を更新してください。

## 試験（root は不要）

```sh
./contrib/system/test-root-scripts.sh       # lid-ignore.sh と disable-system-rdp.sh を、名前空間の中で試す
./contrib/system/test-headless-resume.sh    # 再開の判定と is-headless-session.sh を、偽のコマンドで試す
```
