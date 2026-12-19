"""y2-remote-settings の画面（GTK4 と libadwaita）。GNOME の設定に似た見た目にする。

ページ：接続、認証と証明書、セッション、端末の既定値（docs/SETTINGS.md の 7 章）。
「適用」で確かめてから送る。再起動が要る変更は確認し、再起動の後は残り時間と「この設定を残す」「元に戻す」を出す。
ゲートウェイが動いていなければ、そのことと起動の方法を出す。
"""

import time

import gi

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gio, GLib, Gtk  # noqa: E402

from . import APP_ID, protocol  # noqa: E402
from .model import PAGES, SettingsModel, describe_last, local_check, restart_outcome, trial_of  # noqa: E402

START_COMMAND = "systemctl --user start y2-remote-gateway.service"
RESTART_WAIT = 30  # 再起動を待つ上限（秒）


class SettingsWindow(Adw.ApplicationWindow):
    def __init__(self, app, socket_path=None):
        super().__init__(application=app, title="y2-remote の設定")
        self.set_default_size(720, 640)
        self.model = SettingsModel(socket_path=socket_path)
        self.rows = {}
        self.trial_dialog = None
        self.trial_timer = 0
        self.poll_timer = 0
        self._status_at = time.monotonic()  # status を読んだ時刻（確定待ちの残り時間を数える起点）

        self.toasts = Adw.ToastOverlay()
        self.toolbar = Adw.ToolbarView()
        header = Adw.HeaderBar()
        self.toolbar.add_top_bar(header)
        self.banner = Adw.Banner()
        self.banner.connect("button-clicked", lambda *_: self.show_trial_dialog())
        self.toolbar.add_top_bar(self.banner)

        self.stack = Adw.ViewStack()
        self.switcher = Adw.ViewSwitcher(stack=self.stack, policy=Adw.ViewSwitcherPolicy.WIDE)
        header.set_title_widget(self.switcher)
        reload_btn = Gtk.Button(icon_name="view-refresh-symbolic", tooltip_text="読み直す")
        reload_btn.connect("clicked", lambda *_: self.reload())
        header.pack_start(reload_btn)

        # 下の帯：「変更を破棄」「適用」
        bar = Gtk.ActionBar()
        self.discard_btn = Gtk.Button(label="変更を破棄")
        self.discard_btn.connect("clicked", lambda *_: self.reload())
        self.apply_btn = Gtk.Button(label="適用")
        self.apply_btn.add_css_class("suggested-action")
        self.apply_btn.connect("clicked", lambda *_: self.on_apply())
        bar.pack_end(self.apply_btn)
        bar.pack_end(self.discard_btn)
        self.action_bar = bar

        # ゲートウェイが動いていないときの画面
        self.down_page = Adw.StatusPage(icon_name="network-offline-symbolic", title="ゲートウェイが動いていません")
        retry = Gtk.Button(label="もう一度つなぐ", halign=Gtk.Align.CENTER)
        retry.add_css_class("pill")
        retry.connect("clicked", lambda *_: self.reload())
        self.down_page.set_child(retry)

        self.content = Gtk.Box(orientation=Gtk.Orientation.VERTICAL)
        self.content.append(self.stack)
        self.stack.set_vexpand(True)
        self.content.append(bar)
        self.toolbar.set_content(self.content)
        self.toasts.set_child(self.toolbar)
        self.set_content(self.toasts)
        self.reload()

    # ---- 読み込み ----

    def reload(self):
        try:
            self.model.load()
        except protocol.Unavailable as e:
            self.show_down(str(e))
            return
        except protocol.GatewayError as e:
            self.show_down(f"ゲートウェイから設定を読めません: {e}")
            return
        self.toolbar.set_content(self.content)
        self.build_pages()
        self.update_status()

    def show_down(self, detail):
        self.down_page.set_description(
            f"設定を変えるには、ゲートウェイを起動してください。\n\n<tt>{GLib.markup_escape_text(START_COMMAND)}</tt>\n\n"
            f"<small>{GLib.markup_escape_text(detail)}</small>")
        self.toolbar.set_content(self.down_page)
        self.banner.set_revealed(False)

    def build_pages(self):
        for child in list(self._stack_children()):
            self.stack.remove(child)
        self.rows = {}
        st = self.model.status or {}
        for name, title, icon, keys in PAGES:
            page = Adw.PreferencesPage()
            group = Adw.PreferencesGroup()
            if name == "client":
                group.set_description("端末で変えていない項目に使う既定値です。端末で変えた値は、その端末で優先します。変えると、次の接続から効きます。")
            elif name == "session":
                group.set_description("変えると、次の接続から効きます（再起動しません）。")
            else:
                group.set_description("変えるとゲートウェイを再起動します（接続中の端末は切れます）。確定がなければ元に戻します。")
            for key in keys:
                it = self.model.items.get(key)
                if it is None:
                    continue
                row = self.make_row(it)
                self.rows[key] = row
                group.add(row)
            page.add(group)
            if name == "connection":
                info = Adw.PreferencesGroup(title="状態")
                info.add(self._info_row("設定ファイル", st.get("config_file") or "使わない（-config none。設定は変えられません）"))
                info.add(self._info_row("開ける URL", "\n".join(st.get("urls") or []) or "–"))
                info.add(self._info_row("接続中の端末", str(st.get("clients", 0))))
                last = describe_last(st.get("last"))
                if last:
                    info.add(self._info_row("最後の変更の結果", last))
                page.add(info)
            self.stack.add_titled_with_icon(page, name, title, icon)
        writable = bool(st.get("writable"))
        self.apply_btn.set_sensitive(writable)
        self.discard_btn.set_sensitive(writable)

    def _stack_children(self):
        child = self.stack.get_first_child()
        while child is not None:
            nxt = child.get_next_sibling()
            yield child
            child = nxt

    def _info_row(self, title, value):
        row = Adw.ActionRow(title=title, subtitle=value)
        row.set_subtitle_selectable(True)
        return row

    def make_row(self, it):
        if it.type == "bool":
            row = Adw.SwitchRow(title=it.label, subtitle=it.subtitle())
            row.set_active(it.value == "true")
            row.connect("notify::active", lambda r, _p, k=it.key: self.on_edit(k, "true" if r.get_active() else "false"))
        elif it.type == "enum":
            row = Adw.ComboRow(title=it.label, subtitle=it.subtitle(), model=Gtk.StringList.new(it.choices))
            if it.value in it.choices:
                row.set_selected(it.choices.index(it.value))
            row.connect("notify::selected", lambda r, _p, k=it.key, c=it.choices: self.on_edit(k, c[r.get_selected()]))
        elif it.type == "port":
            adj = Gtk.Adjustment(lower=1024, upper=65535, step_increment=1, page_increment=10)
            row = Adw.SpinRow(title=it.label, subtitle=it.subtitle(), adjustment=adj, digits=0)
            row.set_value(float(it.value or 0))
            row.connect("notify::value", lambda r, _p, k=it.key: self.on_edit(k, str(int(r.get_value()))))
        else:
            row = Adw.EntryRow(title=f"{it.label}（{it.subtitle()}）")
            row.set_text(it.value)
            row.set_show_apply_button(False)
            row.connect("changed", lambda r, k=it.key: self.on_edit(k, r.get_text()))
        row.set_sensitive(not it.locked)
        row.set_tooltip_text(f"{it.key}（既定 {it.default or '空'}）")
        if not it.locked and it.source not in ("default",):
            reset = Gtk.Button(icon_name="edit-undo-symbolic", tooltip_text="既定に戻す", valign=Gtk.Align.CENTER)
            reset.add_css_class("flat")
            reset.connect("clicked", lambda *_a, k=it.key: self.on_reset(k))
            row.add_suffix(reset)
        return row

    # ---- 編集 ----

    def on_edit(self, key, value):
        self.model.set_edit(key, value)
        row = self.rows.get(key)
        msg = local_check(self.model.items[key], value) if key in self.model.edits else None
        if row is not None:
            if msg:
                row.add_css_class("error")
                row.set_tooltip_text(msg)
            else:
                row.remove_css_class("error")
                row.set_tooltip_text(key)

    def on_reset(self, key):
        self.model.reset_edit(key)
        self.toast(f"{self.model.items[key].label} を既定に戻します（「適用」で反映）")

    def toast(self, text, timeout=4):
        self.toasts.add_toast(Adw.Toast(title=GLib.markup_escape_text(text), timeout=timeout))

    def on_apply(self):
        if not self.model.changes():
            self.toast("変更はありません")
            return
        errs = self.model.local_errors()
        if errs:
            self.alert("値を直してください", "\n".join(f"{self.model.items[k].label}: {m}" for k, m in errs.items()))
            return
        try:
            res = self.model.validate()
        except protocol.Unavailable as e:
            self.show_down(str(e))
            return
        except protocol.GatewayError as e:
            self.alert("確かめられません", str(e))
            return
        if not res.get("ok"):
            lines = []
            for e in res.get("errors", []):
                label = self.model.items[e["key"]].label if e.get("key") in self.model.items else ""
                lines.append(f"{label}: {e['message']}" if label else e["message"])
                if e.get("key") in self.rows:
                    self.rows[e["key"]].add_css_class("error")
            self.alert("この値では変えられません", "\n".join(lines))
            return
        summary = "\n".join(f"{c['key']}: {c['old'] or '（空）'} → {c['new'] or '（空）'}" for c in res.get("changes", []))
        warnings = "\n".join(res.get("warnings", []))
        if not res.get("restart"):
            self.do_apply(False)
            return
        st = self.model.status or {}
        body = (f"{summary}\n\nゲートウェイを再起動します。接続中の端末（{st.get('clients', 0)} 台）は切れます。\n"
                f"再起動の後 {st.get('trial_period_s', 120)} 秒以内に「この設定を残す」を選ばないと、元の設定に戻します。")
        if warnings:
            body += "\n\n注意: " + warnings
        dlg = Adw.AlertDialog(heading="再起動して設定を変えますか？", body=body)
        dlg.add_response("cancel", "やめる")
        dlg.add_response("apply", "再起動して変える")
        dlg.set_response_appearance("apply", Adw.ResponseAppearance.DESTRUCTIVE)
        dlg.set_default_response("cancel")
        dlg.set_close_response("cancel")
        dlg.connect("response", lambda _d, r: r == "apply" and self.do_apply(True))
        dlg.present(self)

    def do_apply(self, restart):
        sent_at = time.time()
        try:
            res = self.model.apply(restart)
        except protocol.Unavailable as e:
            self.show_down(str(e))
            return
        except protocol.GatewayError as e:
            self.alert("変えられません", str(e))
            return
        if not res.get("restart"):
            self.toast("変更しました（次の接続から効きます）")
            self.reload()
            return
        self.apply_btn.set_sensitive(False)
        self.banner.set_title("ゲートウェイを起動し直しています…")
        self.banner.set_button_label(None)
        self.banner.set_revealed(True)
        deadline = time.monotonic() + RESTART_WAIT

        def poll():
            try:
                st = self.model.refresh_status()
            except (protocol.Unavailable, protocol.GatewayError):
                st = None
            outcome = restart_outcome(st, 0, sent_at)
            if outcome == "trial":
                self.poll_timer = 0
                self.reload()
                self.show_trial_dialog()
                return GLib.SOURCE_REMOVE
            if outcome == "reverted":
                self.poll_timer = 0
                self.reload()
                self.alert("元の設定に戻しました", describe_last(st.get("last")))
                return GLib.SOURCE_REMOVE
            if time.monotonic() > deadline:
                self.poll_timer = 0
                self.banner.set_revealed(False)
                self.alert("再起動を確かめられません",
                           "y2-remotectl status と journalctl --user -u y2-remote-gateway で確かめてください。")
                self.reload()
                return GLib.SOURCE_REMOVE
            return GLib.SOURCE_CONTINUE

        self.poll_timer = GLib.timeout_add(300, poll)

    # ---- 確定待ち ----

    def update_status(self):
        self._status_at = time.monotonic()
        tr = trial_of(self.model.status)
        if tr and tr.get("phase") == "trial":
            self.banner.set_title(f"新しい設定を試しています（残り {self.remaining_s()} 秒）")
            self.banner.set_button_label("確定・取り消し…")
            self.banner.set_revealed(True)
            self.apply_btn.set_sensitive(False)
            self.start_trial_timer()
        else:
            self.banner.set_revealed(False)

    def remaining_s(self):
        tr = trial_of(self.model.status) or {}
        left = tr.get("remaining_ms", 0) / 1000 - (time.monotonic() - self._status_at)
        return max(0, int(left + 0.999))

    def start_trial_timer(self):
        if self.trial_timer:
            return

        def tick():
            left = self.remaining_s()
            text = f"新しい設定を試しています（残り {left} 秒）"
            self.banner.set_title(text)
            if self.trial_dialog is not None:
                self.trial_dialog.set_body(self.trial_body(left))
            if left <= 0:
                self.trial_timer = 0
                if self.trial_dialog is not None:
                    self.trial_dialog.set_can_close(True)
                    self.trial_dialog.close()
                    self.trial_dialog = None
                self.toast("期限までに確定されなかったため、元の設定に戻します", 6)
                GLib.timeout_add(3000, lambda: (self.reload(), GLib.SOURCE_REMOVE)[1])
                return GLib.SOURCE_REMOVE
            return GLib.SOURCE_CONTINUE

        self.trial_timer = GLib.timeout_add(1000, tick)

    def trial_body(self, left):
        tr = trial_of(self.model.status) or {}
        changes = "\n".join(f"{c['key']}: {c['old'] or '（空）'} → {c['new'] or '（空）'}" for c in tr.get("changes", []))
        return (f"{changes}\n\n新しい設定で起動しました。新しい設定でつながることを確かめてから「この設定を残す」を選んでください。\n"
                f"残り {left} 秒で、元の設定に戻します。")

    def show_trial_dialog(self):
        if self.trial_dialog is not None:
            return
        dlg = Adw.AlertDialog(heading="新しい設定を残しますか？", body=self.trial_body(self.remaining_s()))
        dlg.add_response("revert", "元に戻す")
        dlg.add_response("keep", "この設定を残す")
        dlg.set_response_appearance("keep", Adw.ResponseAppearance.SUGGESTED)
        dlg.set_default_response("keep")
        dlg.set_can_close(False)
        dlg.connect("response", self.on_trial_response)
        self.trial_dialog = dlg
        dlg.present(self)

    def on_trial_response(self, _dlg, response):
        self.trial_dialog = None
        try:
            if response == "keep":
                self.model.confirm()
                self.toast("新しい設定を残しました")
            elif response == "revert":
                self.model.revert()
                self.toast("元の設定に戻し、ゲートウェイを起動し直します")
        except protocol.GatewayError as e:
            self.alert("確定・取り消しができません", str(e))
        except protocol.Unavailable as e:
            self.show_down(str(e))
            return
        if self.trial_timer:
            GLib.source_remove(self.trial_timer)
            self.trial_timer = 0
        GLib.timeout_add(1500 if response == "revert" else 100, lambda: (self.reload(), GLib.SOURCE_REMOVE)[1])

    def alert(self, heading, body):
        dlg = Adw.AlertDialog(heading=heading, body=body)
        dlg.add_response("ok", "閉じる")
        dlg.present(self)


class SettingsApp(Adw.Application):
    def __init__(self, socket_path=None):
        # 管理用ソケットを指定したとき（試験用のゲートウェイなど）は、既に開いている画面（既定のゲートウェイを見ている）に
        # まとめられないよう、一意にしない
        flags = Gio.ApplicationFlags.NON_UNIQUE if socket_path else Gio.ApplicationFlags.DEFAULT_FLAGS
        super().__init__(application_id=APP_ID, flags=flags)
        self.socket_path = socket_path

    def do_activate(self):
        win = self.props.active_window or SettingsWindow(self, self.socket_path)
        win.present()


def run(socket_path=None, argv=None):
    return SettingsApp(socket_path).run(argv or [])
