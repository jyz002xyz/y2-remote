"""y2-remote-settings の画面を実際に動かす試験（scripts/test-settings.sh から、gtk4-broadwayd の上で動かす）。

起動中の（試験用の）ゲートウェイに対して、画面の操作で次を確かめる。
  1. 全項目の行ができる
  2. 即時の項目（端末の既定値）をスイッチで変え、「適用」で反映される
  3. 再起動が要る項目を変え、「適用」→ 確認のダイアログ →（再起動）→ 確定待ちのダイアログ →「この設定を残す」で確定
  4. ゲートウェイがない（ソケットがない）ときは、動いていない画面と起動の方法を出す
使い方: python3 gui_smoke.py <管理用ソケット> <新しい ICE のポート>
"""

import os
import sys
import time

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))

import gi  # noqa: E402

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gio, GLib  # noqa: E402

from y2remote_settings import app, protocol  # noqa: E402

sock, new_port = sys.argv[1], int(sys.argv[2])
dialogs = []
_orig_present = Adw.AlertDialog.present


def capture_present(self, parent):
    dialogs.append(self)
    print("GUI-SELFTEST dialog", self.get_heading(), flush=True)
    _orig_present(self, parent)


Adw.AlertDialog.present = capture_present
result = {"code": 1}


def choose(dlg, response):
    """ダイアログのボタンを押したのと同じにする（response を出して閉じる）。"""
    dlg.emit("response", response)
    dlg.force_close()


def check(cond, msg):
    if not cond:
        raise AssertionError(msg)
    print("GUI-SELFTEST ok", msg, flush=True)


def steps(application):
    win = app.SettingsWindow(application, sock)
    win.present()
    yield 0.2
    check(len(win.rows) == 15, f"全項目の行ができた（{len(win.rows)} 行）")
    check(win.toolbar.get_content() is win.content, "設定の画面が出た")

    # 2. 即時の項目
    win.rows["client-hud-details"].set_active(True)
    win.on_apply()
    yield 0.3
    v = {i["key"]: i["value"] for i in protocol.call({"cmd": "config_get"}, sock)["items"]}
    check(v["client-hud-details"] == "true", "スイッチで変えた端末の既定値が反映された")

    # 3. 再起動が要る項目
    win.rows["ice-port"].set_value(new_port)
    n = len(dialogs)
    win.on_apply()
    yield 0.2
    check(len(dialogs) == n + 1 and "再起動" in dialogs[-1].get_heading(), "再起動の確認のダイアログが出た")
    choose(dialogs[-1], "apply")
    deadline = time.monotonic() + 20
    while win.trial_dialog is None and time.monotonic() < deadline:
        yield 0.2
    check(win.trial_dialog is not None, "再起動の後、確定待ちのダイアログ（残り時間と「この設定を残す」「元に戻す」）が出た")
    body = win.trial_dialog.get_body()
    check("残り" in body and f"ice-port" in body, "確定待ちのダイアログに残り時間と変更が出た")
    check(win.banner.get_revealed(), "確定待ちの帯が出た")
    choose(win.trial_dialog, "keep")
    yield 0.5
    st = protocol.call({"cmd": "status"}, sock)["status"]
    check(st.get("trial") is None and st["last"]["result"] == "confirmed" and st["last"]["by"] == "y2-remote-settings",
          "「この設定を残す」で確定した")

    # 4. ゲートウェイがない
    down = app.SettingsWindow(application, "/nonexistent/admin.sock")
    yield 0.2
    check(down.toolbar.get_content() is down.down_page, "ゲートウェイがないとき、動いていない画面を出した")
    check("systemctl --user start" in down.down_page.get_description(), "起動の方法を出した")
    result["code"] = 0


def on_activate(application):
    # ウィンドウは後の手順で作るので、それまでアプリが終わらないように保つ
    application.hold()
    gen = steps(application)

    def advance():
        try:
            delay = next(gen)
        except StopIteration:
            application.quit()
            return GLib.SOURCE_REMOVE
        except Exception as e:  # noqa: BLE001
            print("GUI-SELFTEST NG", e, flush=True)
            application.quit()
            return GLib.SOURCE_REMOVE
        GLib.timeout_add(int(delay * 1000), advance)
        return GLib.SOURCE_REMOVE

    GLib.idle_add(advance)


# 試験では D-Bus のセッションバスがないことがあるので、一意にしない（NON_UNIQUE）
application = Adw.Application(application_id="io.github.jyz002xyz.Y2RemoteSettings.Test", flags=Gio.ApplicationFlags.NON_UNIQUE)
application.connect("activate", on_activate)
application.run([])
sys.exit(result["code"])
