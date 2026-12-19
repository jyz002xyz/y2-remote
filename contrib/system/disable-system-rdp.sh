#!/usr/bin/env bash
# フェーズ2b：システムの RDP（gnome-remote-desktop のリモートログイン、3389/tcp）を無効にする（2026-12-15 決定）。
# **root で実行する**（sudo ./contrib/system/disable-system-rdp.sh [--clear-credentials | --restore]）。何度実行してもよい（冪等）。
# **y2-remote からヘッドレスセッションを使えることを確認した後に実行する。**
#
# 理由：RDP で同じユーザーがログインすると、GDM が y2-remote のヘッドレスセッションに接続を引き継ぐため、
# パスワード認証の入り口が残る。入り口をパスキーで守る y2-remote だけにする。
#
#   無効化：grdctl --system rdp disable（RDP の有効の設定を切る。資格情報と証明書の設定は残す）、
#           systemctl disable --now gnome-remote-desktop.service
#   --clear-credentials（2026-12-15 追加）：上の無効化に加えて、grdctl --system rdp clear-credentials で
#           保存されている RDP のユーザー名とパスワードを消す（TPM がない環境では GKeyFile のファイルに保存されている）。
#           すでにない場合も成功で終わる。確認の表示は grdctl --system status（--show-credentials は使わない）。
#           TLS の証明書と鍵は残る（消す操作が grdctl にない）
#   --restore：systemctl enable --now gnome-remote-desktop.service、grdctl --system rdp enable（元に戻す）。
#           **消した資格情報は戻らない**。資格情報がないときは、設定し直しの手順を表示する
#           （sudo grdctl --system rdp set-credentials <ユーザー名>。パスワードは対話で入れ、引数に書かない）
#
# どのモードも最後に systemctl daemon-reload を行う（2026-12-15 追加）。grdctl の補助プログラムは D-Bus でユニットの
# 登録を変えるが、読み直しをしないため、systemctl が「daemon-reload が必要」と警告し続ける（docs/ARCHITECTURE.md）。
# daemon-reload は設定を読み直すだけで、動いているサービスやセッションは再起動しない。
#
# ユーザー側の gnome-remote-desktop（画面共有・ヘッドレス）には触れない（どちらも無効のまま）。ufw にも触れない。
set -euo pipefail
svc=gnome-remote-desktop.service

if ((EUID != 0)); then
  echo "root で実行してください（sudo $0 ${*:-}）" >&2
  exit 1
fi
command -v grdctl >/dev/null || { echo "grdctl がありません（gnome-remote-desktop が入っていない）" >&2; exit 1; }

listening() { ss -ltnH 'sport = :3389' 2>/dev/null | grep -q .; }

# 資格情報があるか（grdctl --system status の Username・Password の行が "(hidden)" なら保存されている。
# --show-credentials は使わないので、中身は表示されない）。grdctl の表示の形式に頼るので、判断できなければ unknown
credentials_state() {
  local out
  out=$(grdctl --system status 2>/dev/null) || { echo unknown; return; }
  if grep -Eq '^[[:space:]]*(Username|Password):[[:space:]]*\(hidden\)' <<<"$out"; then
    echo present
  elif grep -Eq '^[[:space:]]*(Username|Password):' <<<"$out"; then
    echo absent
  else
    echo unknown
  fi
}

show_status() { grdctl --system status 2>&1 | sed 's/^/  /' || true; }

reconfigure_hint() {
  cat <<'EOT'
資格情報を設定し直すには（RDP でログインする場合だけ）：
  sudo grdctl --system rdp set-credentials <ユーザー名>   （パスワードは対話で入れる。引数に書くとシェルの履歴に残る）
  sudo grdctl --system status                               （Username・Password が (hidden) になる）
  または GNOME の設定の「システム」→「リモートデスクトップ」→「リモートログイン」から入れる
EOT
}

case ${1:-} in
  "" | --clear-credentials)
    # grdctl の rdp disable は、既に無効でも同じ状態にするだけなので、毎回実行する（status の出力の形式には頼らない）
    grdctl --system rdp disable
    echo "RDP を無効にしました（grdctl --system rdp disable）"
    if systemctl is-enabled --quiet "$svc" 2>/dev/null || systemctl is-active --quiet "$svc"; then
      systemctl disable --now "$svc"
      echo "止めて無効にしました：$svc"
    else
      echo "変更なし：$svc は無効で止まっている"
    fi
    if [[ ${1:-} == --clear-credentials ]]; then
      before=$(credentials_state)
      # すでにない場合に grdctl が失敗を返しても、その後の状態で判断する
      if grdctl --system rdp clear-credentials; then
        echo "資格情報を消しました（grdctl --system rdp clear-credentials。消す前：$before）"
      else
        echo "grdctl --system rdp clear-credentials が失敗を返しました（消す前：$before）。状態を確かめます"
      fi
      after=$(credentials_state)
      case $after in
        absent) echo "✔ RDP の資格情報は保存されていない" ;;
        present) echo "✘ RDP の資格情報がまだ保存されている" >&2; exit 1 ;;
        *) echo "注意：資格情報の有無を grdctl --system status の表示から判断できません。下の表示を確かめてください" ;;
      esac
    fi
    sleep 1
    show_status
    if listening; then echo "✘ 3389/tcp がまだ待ち受けています" >&2; exit 1; fi
    echo "✔ 3389/tcp は待ち受けていない"
    ;;
  --restore)
    if systemctl is-enabled --quiet "$svc" 2>/dev/null && systemctl is-active --quiet "$svc"; then
      echo "変更なし：$svc は有効で動作中"
    else
      systemctl enable --now "$svc"
      echo "有効にして開始しました：$svc"
    fi
    grdctl --system rdp enable
    echo "RDP を有効にしました（grdctl --system rdp enable）"
    sleep 1
    if listening; then echo "✔ 3389/tcp を待ち受けている"; else echo "注意：3389/tcp をまだ待ち受けていません（systemctl status $svc を確認）"; fi
    case $(credentials_state) in
      present) echo "資格情報は保存されている（RDP でログインできる）" ;;
      absent)
        echo "注意：資格情報は保存されていない（--clear-credentials で消したものは戻らない）。設定し直すまで RDP でログインできない"
        reconfigure_hint
        ;;
      *)
        echo "注意：資格情報の有無を判断できません。grdctl --system status を確かめてください"
        reconfigure_hint
        ;;
    esac
    ;;
  *)
    echo "使い方: sudo $0 [--clear-credentials | --restore]" >&2
    exit 2
    ;;
esac

# grdctl の補助プログラムが変えたユニットの登録を、systemd に読み直させる（動いているものは再起動しない）
systemctl daemon-reload
echo "✔ systemd の設定を読み直しました（daemon-reload）"

