"""Drive the real y2-remote-settings window (run by scripts/test-settings.sh on gtk4-broadwayd).

Against a running (test) gateway, checks through the window that:
  1. there is a row for every item, and the window and page titles are in the expected language
  2. an item that applies immediately (a device default) changed with its switch is applied by "Apply"
  3. an item that needs a restart: "Apply" -> confirmation dialog -> (restart) -> trial dialog -> "Keep These Settings"
     confirms it
  4. without a gateway (no socket), the "not running" page and how to start the gateway are shown
Text is compared with the translation of the English source strings, so the checks work in any language.

Usage: python3 gui_smoke.py <admin socket> <new ICE port> [en|ja]
The language follows the environment (e.g. LANGUAGE=ja LANG=ja_JP.UTF-8); the optional third argument checks that
the expected catalog was loaded.
"""

import os
import sys
import time

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))

import gi  # noqa: E402

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gio, GLib  # noqa: E402

from y2remote_settings import app, i18n, protocol  # noqa: E402
from y2remote_settings.i18n import _  # noqa: E402

sock, new_port = sys.argv[1], int(sys.argv[2])
want_lang = sys.argv[3] if len(sys.argv) > 3 else None
dialogs = []
_orig_present = Adw.AlertDialog.present


def capture_present(self, parent):
    dialogs.append(self)
    print("GUI-SELFTEST dialog", self.get_heading(), flush=True)
    _orig_present(self, parent)


Adw.AlertDialog.present = capture_present
result = {"code": 1}


def choose(dlg, response):
    """Same as pressing a dialog button (emit the response and close)."""
    dlg.emit("response", response)
    dlg.force_close()


def check(cond, msg):
    if not cond:
        raise AssertionError(msg)
    print("GUI-SELFTEST ok", msg, flush=True)


def page_title(win, name):
    child = win.stack.get_child_by_name(name)
    return win.stack.get_page(child).get_title() if child is not None else None


def steps(application):
    lang = i18n.current_language()
    print("GUI-SELFTEST language", lang, flush=True)
    if want_lang:
        check(lang == want_lang, f"the {want_lang} user interface is in use ({lang})")
    win = app.SettingsWindow(application, sock)
    win.present()
    yield 0.2
    keys = [i["key"] for i in protocol.call({"cmd": "config_get"}, sock)["items"]]
    check(sorted(win.rows) == sorted(keys), f"there is a row for every item ({len(win.rows)} rows)")
    check(all(r.get_pango_context().get_language().to_string() == lang for r in win.rows.values() if r.get_mapped()),
          "the rows have the glyphs of their language")
    check(win.toolbar.get_content() is win.content, "the settings page is shown")
    check(win.get_title() == _("y2-remote Settings"), f"the window title is translated ({win.get_title()})")
    check(page_title(win, "connection") == _("Connection") and page_title(win, "client") == _("Device Defaults"),
          f"the page titles are translated ({page_title(win, 'connection')}, {page_title(win, 'client')})")
    ice = win.model.items["ice-port"]
    check(win.rows["ice-port"].get_title() == ice.display_label() == _("ICE port"),
          f"the item labels are translated ({win.rows['ice-port'].get_title()})")
    # Text from the gateway is shown as plain text, not parsed as Pango markup
    check(all(not r.get_use_markup() for r in win.rows.values()) and not win.banner.get_use_markup(),
          "the setting rows and the banner do not parse markup")
    info = win._info_row("t", "<b>x</b> & y")
    check(not info.get_use_markup() and info.get_subtitle() == "<b>x</b> & y",
          "a status value with markup characters is kept as plain text")

    # 2. An item that applies immediately
    win.rows["client-hud-details"].set_active(True)
    win.on_apply()
    yield 0.3
    v = {i["key"]: i["value"] for i in protocol.call({"cmd": "config_get"}, sock)["items"]}
    check(v["client-hud-details"] == "true", "the device default changed with the switch was applied")

    # 3. An item that needs a restart
    win.rows["ice-port"].set_value(new_port)
    n = len(dialogs)
    win.on_apply()
    yield 0.2
    check(len(dialogs) == n + 1 and dialogs[-1].get_heading() == _("Restart the gateway to change the settings?"),
          "the restart confirmation dialog was shown")
    choose(dialogs[-1], "apply")
    deadline = time.monotonic() + 20
    while win.trial_dialog is None and time.monotonic() < deadline:
        yield 0.2
    check(win.trial_dialog is not None,
          'after the restart, the trial dialog (time left, "Keep These Settings" and "Revert") was shown')
    check(win.trial_dialog.get_heading() == _("Keep the new settings?"), "the trial dialog heading is translated")
    body = win.trial_dialog.get_body()
    check(any(app.trial_left_text(k) in body for k in range(0, 601)) and "ice-port" in body,
          "the trial dialog shows the time left and the change")
    check(win.banner.get_revealed(), "the trial banner was shown")
    choose(win.trial_dialog, "keep")
    yield 0.5
    st = protocol.call({"cmd": "status"}, sock)["status"]
    check(st.get("trial") is None and st["last"]["result"] == "confirmed" and st["last"]["by"] == "y2-remote-settings",
          '"Keep These Settings" confirmed the change')

    # 4. No gateway
    down = app.SettingsWindow(application, "/nonexistent/admin.sock")
    yield 0.2
    check(down.toolbar.get_content() is down.down_page, "without a gateway, the not-running page is shown")
    check(down.down_page.get_title() == _("The gateway is not running"), "the not-running page title is translated")
    desc = down.down_page.get_description()
    check("systemctl --user start" in desc and GLib.markup_escape_text(_("To change the settings, start the gateway."))
          in desc, "how to start the gateway is shown")
    result["code"] = 0


def on_activate(application):
    # The windows are created by the steps below, so keep the application from quitting until then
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


# Tests may have no D-Bus session bus, so do not be unique (NON_UNIQUE)
application = Adw.Application(application_id="io.github.jyz002xyz.Y2RemoteSettings.Test", flags=Gio.ApplicationFlags.NON_UNIQUE)
application.connect("activate", on_activate)
application.run([])
sys.exit(result["code"])
