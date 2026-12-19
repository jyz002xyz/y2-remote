#!/bin/sh
# y2-remote のパッケージを入れた後の処理。システムの設定は変えない（ヘッドレスセッションの有効化などは
# /usr/share/y2-remote/contrib/system/ のスクリプトを利用者が選んで実行する）。ここで行うのは次の 2 つだけ：
#   1. TLS の秘密鍵を読めるシステムグループ y2-remote-tls を作る（ない場合だけ）
#   2. 証明書の置き場所 /etc/y2-remote/tls を作る（root:y2-remote-tls、0750。ない場合だけ）
# ユーザーユニットは有効にしない（利用者が systemctl --user enable で有効にする）。
set -e
if ! getent group y2-remote-tls >/dev/null 2>&1; then
  if command -v groupadd >/dev/null 2>&1; then
    groupadd --system y2-remote-tls
  else
    addgroup --system y2-remote-tls
  fi
fi
if [ ! -d /etc/y2-remote/tls ]; then
  install -d -m 0750 -o root -g y2-remote-tls /etc/y2-remote/tls
fi
exit 0
