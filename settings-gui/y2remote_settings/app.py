"""The y2-remote-settings window (GTK4 and libadwaita), styled like GNOME Settings.

Pages: Connection, Authentication and Certificates, Session, Device Defaults (docs/SETTINGS.md, chapter 7).
"Apply" validates the changes before sending them. A change that needs a restart is confirmed first; after the
restart the window shows the time left and "Keep These Settings" / "Revert".
If the gateway is not running, the window says so and shows how to start it.
"""

import time

import gi

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gio, GLib, Gtk  # noqa: E402

from . import APP_ID, protocol  # noqa: E402
from .glyphs import follow_language  # noqa: E402
from .i18n import _, ngettext  # noqa: E402
from .model import PAGES, SettingsModel, describe_last, local_check, restart_outcome, revert_failed, trial_of  # noqa: E402

START_COMMAND = "systemctl --user start y2-remote-gateway.service"
RESTART_WAIT = 30  # how long to wait for the restart (seconds)


def change_lines(changes):
    """"key: old -> new" lines for a list of {key, old, new}."""
    return "\n".join(_("{key}: {old} -> {new}").format(key=c["key"], old=c["old"] or _("(empty)"),
                                                       new=c["new"] or _("(empty)")) for c in changes)


def trial_banner_text(left):
    return ngettext("Trying the new settings ({n} second left)",
                    "Trying the new settings ({n} seconds left)", left).format(n=left)


def trial_left_text(left):
    return ngettext("The previous settings will be restored in {n} second.",
                    "The previous settings will be restored in {n} seconds.", left).format(n=left)


class SettingsWindow(Adw.ApplicationWindow):
    def __init__(self, app, socket_path=None):
        follow_language()
        super().__init__(application=app, title=_("y2-remote Settings"))
        self.set_default_size(720, 640)
        self.model = SettingsModel(socket_path=socket_path)
        self.rows = {}
        self.trial_dialog = None
        self.trial_timer = 0
        self.poll_timer = 0
        self._status_at = time.monotonic()  # when status was read (the time left in a trial counts from here)

        self.toasts = Adw.ToastOverlay()
        self.toolbar = Adw.ToolbarView()
        header = Adw.HeaderBar()
        self.toolbar.add_top_bar(header)
        self.banner = Adw.Banner()
        self.banner.set_use_markup(False)  # plain text (libadwaita parses markup by default)
        self.banner.connect("button-clicked", lambda *_a: self.show_trial_dialog())
        self.toolbar.add_top_bar(self.banner)

        self.stack = Adw.ViewStack()
        self.switcher = Adw.ViewSwitcher(stack=self.stack, policy=Adw.ViewSwitcherPolicy.WIDE)
        header.set_title_widget(self.switcher)
        reload_btn = Gtk.Button(icon_name="view-refresh-symbolic", tooltip_text=_("Reload"))
        reload_btn.connect("clicked", lambda *_a: self.reload())
        header.pack_start(reload_btn)

        # Bottom bar: "Discard Changes" and "Apply"
        bar = Gtk.ActionBar()
        self.discard_btn = Gtk.Button(label=_("Discard Changes"))
        self.discard_btn.connect("clicked", lambda *_a: self.reload())
        self.apply_btn = Gtk.Button(label=_("Apply"))
        self.apply_btn.add_css_class("suggested-action")
        self.apply_btn.connect("clicked", lambda *_a: self.on_apply())
        bar.pack_end(self.apply_btn)
        bar.pack_end(self.discard_btn)
        self.action_bar = bar

        # Page shown when the gateway is not running
        self.down_page = Adw.StatusPage(icon_name="network-offline-symbolic", title=_("The gateway is not running"))
        retry = Gtk.Button(label=_("Reconnect"), halign=Gtk.Align.CENTER)
        retry.add_css_class("pill")
        retry.connect("clicked", lambda *_a: self.reload())
        setup = Gtk.Button(label=_("Set Up y2-remote"), halign=Gtk.Align.CENTER)
        setup.add_css_class("pill")
        setup.connect("clicked", lambda *_a: self.open_guide())
        buttons = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=12)
        buttons.append(retry)
        buttons.append(setup)
        self.down_page.set_child(buttons)

        self.content = Gtk.Box(orientation=Gtk.Orientation.VERTICAL)
        self.content.append(self.stack)
        self.stack.set_vexpand(True)
        self.content.append(bar)
        self.toolbar.set_content(self.content)
        self.toasts.set_child(self.toolbar)
        self.set_content(self.toasts)
        self.reload()

    # ---- Loading ----

    def reload(self):
        try:
            self.model.load()
        except protocol.Unavailable as e:
            self.show_down(str(e))
            return
        except protocol.GatewayError as e:
            self.show_down(_("Cannot read the settings from the gateway: {error}").format(error=e))
            return
        self.toolbar.set_content(self.content)
        self.build_pages()
        self.update_status()

    def show_down(self, detail):
        self.down_page.set_description(
            GLib.markup_escape_text(_("To change the settings, start the gateway.")) +
            f"\n\n<tt>{GLib.markup_escape_text(START_COMMAND)}</tt>\n\n"
            f"<small>{GLib.markup_escape_text(detail)}</small>")
        self.toolbar.set_content(self.down_page)
        self.banner.set_revealed(False)

    def open_guide(self):
        from .guide_app import open_guide
        open_guide(self.get_application(), self.model.socket_path)

    def build_pages(self):
        for child in list(self._stack_children()):
            self.stack.remove(child)
        self.rows = {}
        st = self.model.status or {}
        for name, title, icon, keys in PAGES:
            page = Adw.PreferencesPage()
            group = Adw.PreferencesGroup()
            if name == "client":
                group.set_description(_("Defaults for the items that are not changed on a device. A value changed on "
                                        "a device takes precedence on that device. Changes take effect from the next "
                                        "connection."))
            elif name == "session":
                group.set_description(_("Changes take effect from the next connection (no restart)."))
            else:
                group.set_description(_("Changes restart the gateway (connected devices are disconnected). They are "
                                        "undone unless you confirm them."))
            for key in keys:
                it = self.model.items.get(key)
                if it is None:
                    continue
                row = self.make_row(it)
                self.rows[key] = row
                group.add(row)
            page.add(group)
            if name == "connection":
                info = Adw.PreferencesGroup(title=_("Status"))
                info.add(self._info_row(_("Settings file"), st.get("config_file") or
                                        _("Not used (-config none; the settings cannot be changed)")))
                info.add(self._info_row(_("URLs to open"), "\n".join(st.get("urls") or []) or "-"))
                info.add(self._info_row(_("Connected devices"), str(st.get("clients", 0))))
                last = describe_last(st.get("last"))
                if last:
                    info.add(self._info_row(_("Result of the last change"), last))
                page.add(info)
            self.stack.add_titled_with_icon(page, name, _(title), icon)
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
        # Values come from the gateway (paths, URLs, error messages): show them as plain text, not as Pango markup
        # (libadwaita rows parse markup by default)
        row = Adw.ActionRow(title=title, subtitle=value, use_markup=False)
        row.set_subtitle_selectable(True)
        return row

    def make_row(self, it):
        label = it.display_label()
        if it.type == "bool":
            row = Adw.SwitchRow(title=label, subtitle=it.subtitle())
            row.set_active(it.value == "true")
            row.connect("notify::active", lambda r, _p, k=it.key: self.on_edit(k, "true" if r.get_active() else "false"))
        elif it.type == "enum":
            row = Adw.ComboRow(title=label, subtitle=it.subtitle(), model=Gtk.StringList.new(it.choice_labels()))
            if it.value in it.choices:
                row.set_selected(it.choices.index(it.value))
            row.connect("notify::selected", lambda r, _p, k=it.key, c=it.choices: self.on_edit(k, c[r.get_selected()]))
        elif it.type == "port":
            adj = Gtk.Adjustment(lower=1024, upper=65535, step_increment=1, page_increment=10)
            row = Adw.SpinRow(title=label, subtitle=it.subtitle(), adjustment=adj, digits=0)
            row.set_value(float(it.value or 0))
            row.connect("notify::value", lambda r, _p, k=it.key: self.on_edit(k, str(int(r.get_value()))))
        else:
            row = Adw.EntryRow(title=_("{label} ({details})").format(label=label, details=it.subtitle()))
            row.set_text(it.value)
            row.set_show_apply_button(False)
            row.connect("changed", lambda r, k=it.key: self.on_edit(k, r.get_text()))
        row.set_use_markup(False)  # labels and sources come from the gateway: plain text
        row.set_sensitive(not it.locked)
        row.set_tooltip_text(_("{key} (default: {default})").format(key=it.key, default=it.default or _("empty")))
        if not it.locked and it.source not in ("default",):
            reset = Gtk.Button(icon_name="edit-undo-symbolic", tooltip_text=_("Reset to Default"), valign=Gtk.Align.CENTER)
            reset.add_css_class("flat")
            reset.connect("clicked", lambda *_a, k=it.key: self.on_reset(k))
            row.add_suffix(reset)
        return row

    # ---- Editing ----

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
        self.toast(_('{label} will be reset to the default when you press "Apply"').format(
            label=self.model.items[key].display_label()))

    def toast(self, text, timeout=4):
        self.toasts.add_toast(Adw.Toast(title=GLib.markup_escape_text(text), timeout=timeout))

    def on_apply(self):
        if not self.model.changes():
            self.toast(_("No changes"))
            return
        errs = self.model.local_errors()
        if errs:
            self.alert(_("Fix the values"),
                       "\n".join(f"{self.model.items[k].display_label()}: {m}" for k, m in errs.items()))
            return
        try:
            res = self.model.validate()
        except protocol.Unavailable as e:
            self.show_down(str(e))
            return
        except protocol.GatewayError as e:
            self.alert(_("Cannot check the settings"), str(e))
            return
        if not res.get("ok"):
            lines = []
            for e in res.get("errors", []):
                it = self.model.items.get(e.get("key"))
                lines.append(f"{it.display_label()}: {e['message']}" if it else e["message"])
                if e.get("key") in self.rows:
                    self.rows[e["key"]].add_css_class("error")
            self.alert(_("These values cannot be used"), "\n".join(lines))
            return
        summary = change_lines(res.get("changes", []))
        warnings = "\n".join(res.get("warnings", []))
        if not res.get("restart"):
            self.do_apply(False)
            return
        st = self.model.status or {}
        clients = st.get("clients", 0)
        period = st.get("trial_period_s", 120)
        body = "\n".join([
            summary, "",
            ngettext("The gateway will be restarted. The {n} connected device will be disconnected.",
                     "The gateway will be restarted. The {n} connected devices will be disconnected.",
                     clients).format(n=clients),
            ngettext('If you do not choose "Keep These Settings" within {n} second after the restart, '
                     'the previous settings are restored.',
                     'If you do not choose "Keep These Settings" within {n} seconds after the restart, '
                     'the previous settings are restored.', period).format(n=period)])
        if warnings:
            body += "\n\n" + _("Warning: {warnings}").format(warnings=warnings)
        dlg = Adw.AlertDialog(heading=_("Restart the gateway to change the settings?"), body=body)
        dlg.add_response("cancel", _("Cancel"))
        dlg.add_response("apply", _("Restart and Change"))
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
            self.alert(_("Cannot change the settings"), str(e))
            return
        if not res.get("restart"):
            self.toast(_("Changed (takes effect from the next connection)"))
            self.reload()
            return
        self.apply_btn.set_sensitive(False)
        self.banner.set_title(_("Restarting the gateway..."))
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
                self.alert(_("The previous settings were restored"), describe_last(st.get("last")))
                return GLib.SOURCE_REMOVE
            if time.monotonic() > deadline:
                self.poll_timer = 0
                self.banner.set_revealed(False)
                self.alert(_("Cannot confirm the restart"),
                           _("Check with y2-remotectl status and journalctl --user -u y2-remote-gateway."))
                self.reload()
                return GLib.SOURCE_REMOVE
            return GLib.SOURCE_CONTINUE

        self.poll_timer = GLib.timeout_add(300, poll)

    # ---- Pending trial ----

    def update_status(self):
        self._status_at = time.monotonic()
        tr = trial_of(self.model.status)
        if tr and self.revert_failed():
            # The gateway keeps running with the new settings and tries again; look again until it is over
            self.banner.set_title(_("The previous settings could not be restored; trying again"))
            self.banner.set_button_label(_("Confirm or Revert..."))
            self.banner.set_revealed(True)
            self.apply_btn.set_sensitive(False)
            GLib.timeout_add(10000, lambda: (self.trial_dialog is None and self.reload(), GLib.SOURCE_REMOVE)[1])
        elif tr and tr.get("phase") == "trial":
            self.banner.set_title(trial_banner_text(self.remaining_s()))
            self.banner.set_button_label(_("Confirm or Revert..."))
            self.banner.set_revealed(True)
            self.apply_btn.set_sensitive(False)
            self.start_trial_timer()
        else:
            self.banner.set_revealed(False)

    def revert_failed(self):
        return revert_failed(self.model.status)

    def remaining_s(self):
        tr = trial_of(self.model.status) or {}
        left = tr.get("remaining_ms", 0) / 1000 - (time.monotonic() - self._status_at)
        return max(0, int(left + 0.999))

    def start_trial_timer(self):
        if self.trial_timer:
            return

        def tick():
            left = self.remaining_s()
            self.banner.set_title(trial_banner_text(left))
            if self.trial_dialog is not None:
                self.trial_dialog.set_body(self.trial_body(left))
            if left <= 0:
                self.trial_timer = 0
                if self.trial_dialog is not None:
                    self.trial_dialog.set_can_close(True)
                    self.trial_dialog.close()
                    self.trial_dialog = None
                self.toast(_("Not confirmed in time; restoring the previous settings"), 6)
                GLib.timeout_add(3000, lambda: (self.reload(), GLib.SOURCE_REMOVE)[1])
                return GLib.SOURCE_REMOVE
            return GLib.SOURCE_CONTINUE

        self.trial_timer = GLib.timeout_add(1000, tick)

    def trial_body(self, left):
        tr = trial_of(self.model.status) or {}
        return "\n".join([
            change_lines(tr.get("changes", [])), "",
            _('Started with the new settings. Check that you can connect with them, then choose "Keep These Settings".'),
            _("The previous settings could not be restored; trying again") if self.revert_failed() else trial_left_text(left)])

    def show_trial_dialog(self):
        if self.trial_dialog is not None:
            return
        dlg = Adw.AlertDialog(heading=_("Keep the new settings?"), body=self.trial_body(self.remaining_s()))
        dlg.add_response("revert", _("Revert"))
        dlg.add_response("keep", _("Keep These Settings"))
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
                self.toast(_("Kept the new settings"))
            elif response == "revert":
                self.model.revert()
                self.toast(_("Restoring the previous settings and restarting the gateway"))
        except protocol.GatewayError as e:
            self.alert(_("Cannot confirm or revert"), str(e))
        except protocol.Unavailable as e:
            self.show_down(str(e))
            return
        if self.trial_timer:
            GLib.source_remove(self.trial_timer)
            self.trial_timer = 0
        GLib.timeout_add(1500 if response == "revert" else 100, lambda: (self.reload(), GLib.SOURCE_REMOVE)[1])

    def alert(self, heading, body):
        dlg = Adw.AlertDialog(heading=heading, body=body)
        dlg.add_response("ok", _("Close"))
        dlg.present(self)


class SettingsApp(Adw.Application):
    def __init__(self, socket_path=None):
        # With an explicit admin socket (e.g. a test gateway), do not be unique, so that this window is not merged
        # into one that is already open (and looking at the default gateway)
        flags = Gio.ApplicationFlags.NON_UNIQUE if socket_path else Gio.ApplicationFlags.DEFAULT_FLAGS
        super().__init__(application_id=APP_ID, flags=flags)
        self.socket_path = socket_path

    def do_activate(self):
        win = self.props.active_window or SettingsWindow(self, self.socket_path)
        win.present()


def run(socket_path=None, argv=None):
    return SettingsApp(socket_path).run(argv or [])
