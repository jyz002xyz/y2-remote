"""The window of the setup guide (GTK4 and libadwaita): y2-remote-settings --guide.

Six pages: what it does, network, screen, checks, what is written, and the QR code for a device. Nothing changes before
"Write and Start". Slow work (the network, Tailscale, systemd) runs in a thread; the window waits with a spinner.
"""

import threading

import gi

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gdk, Gio, GLib, Gtk, Pango  # noqa: E402

from . import APP_ID, protocol  # noqa: E402
from .guide import SERVICES, Guide, GuideError, valid_name  # noqa: E402
from .i18n import _, ngettext  # noqa: E402

DOC = "https://github.com/jyz002xyz/y2-remote#readme"
ICONS = {"ok": "object-select-symbolic", "note": "dialog-information-symbolic", "fail": "dialog-warning-symbolic"}
WORDS = {"ok": lambda: _("OK"), "note": lambda: _("Please note"), "fail": lambda: _("To do")}


def label(text, *classes, **props):
    """Plain text (never markup: names and messages come from elsewhere)."""
    w = Gtk.Label(label=text, wrap=True, xalign=0, natural_wrap_mode=Gtk.NaturalWrapMode.NONE, **props)
    for c in classes:
        w.add_css_class(c)
    return w


def button(text, on_click, *classes, **props):
    b = Gtk.Button(label=text, **props)
    for c in classes:
        b.add_css_class(c)
    b.connect("clicked", lambda *_a: on_click())
    return b


class GuideWindow(Adw.ApplicationWindow):
    def __init__(self, app, guide):
        super().__init__(application=app, title=_("Set Up y2-remote"))
        self.set_default_size(680, 720)
        self.guide = guide
        self.nets, self.checks, self.plan, self.enrolled = [], [], [], None
        self.accepted = False  # the owner said that the note about the network was read
        self.poll = 0
        self.busy = 0  # counts the background work, so that a late answer of a page that was left is dropped

        self.back = Gtk.Button(icon_name="go-previous-symbolic", tooltip_text=_("Back"))
        self.back.connect("clicked", lambda *_a: self.go_back())
        header = Adw.HeaderBar()
        header.pack_start(self.back)
        self.next = Gtk.Button()
        self.next.add_css_class("suggested-action")
        self.next.connect("clicked", lambda *_a: self.on_next())
        self.hint = label("", "dim-label", hexpand=True)
        bar = Gtk.Box(spacing=12, margin_top=8, margin_bottom=8, margin_start=16, margin_end=16)
        bar.append(self.hint)
        bar.append(self.next)
        self.scroll = Gtk.ScrolledWindow(hscrollbar_policy=Gtk.PolicyType.NEVER, vexpand=True)
        view = Adw.ToolbarView()
        view.add_top_bar(header)
        view.set_content(self.scroll)
        view.add_bottom_bar(bar)
        self.toasts = Adw.ToastOverlay()
        self.toasts.set_child(view)
        self.set_content(self.toasts)
        self.connect("close-request", lambda *_a: self.stop_poll())
        self.go_back = lambda: None
        self.show_start()

    # ---- Parts of a page ----

    def page(self, title, text="", back=None, next_label=None, on_next=None, ready=True, hint=""):
        """Start a page and return its box."""
        self.stop_poll()
        self.busy += 1
        self.box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=14, margin_top=18, margin_bottom=24,
                           margin_start=16, margin_end=16)
        self.box.append(label(title, "title-2", accessible_role=Gtk.AccessibleRole.HEADING))
        if text:
            self.box.append(label(text))
        self.scroll.set_child(Adw.Clamp(child=self.box, maximum_size=600))
        self.scroll.get_vadjustment().set_value(0)
        self.back.set_visible(back is not None)
        self.go_back = back or (lambda: None)
        self.next.set_visible(next_label is not None)
        self.next.set_label(next_label or "")
        self.next.set_sensitive(ready)
        self.on_next = on_next or (lambda: None)
        self.hint.set_label(hint)
        return self.box

    def note(self, title, text):
        card = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=6)
        card.add_css_class("card")
        inner = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=6, margin_top=12, margin_bottom=12, margin_start=14, margin_end=14)
        inner.append(label(title, "heading"))
        inner.append(label(text))
        card.append(inner)
        self.box.append(card)

    def code(self, text, copy=False):
        """Text to read or to copy, in a fixed-width font."""
        row = Gtk.Box(spacing=8)
        w = label(text, "monospace", selectable=True, hexpand=True)
        w.set_wrap_mode(Pango.WrapMode.WORD_CHAR)
        row.append(w)
        if copy:
            b = Gtk.Button(icon_name="edit-copy-symbolic", tooltip_text=_("Copy"), valign=Gtk.Align.START)
            b.connect("clicked", lambda *_a: self.copy(text))
            row.append(b)
        self.box.append(row)

    def copy(self, text):
        Gdk.Display.get_default().get_clipboard().set(text)
        self.toasts.add_toast(Adw.Toast(title=_("Copied"), timeout=2))

    def choices(self, options, selected, on_change):
        """Radio rows from (title, text, usable). Titles and texts are shown as plain text."""
        group = Adw.PreferencesGroup()
        first = None
        for i, (title, text, usable) in enumerate(options):
            radio = Gtk.CheckButton(valign=Gtk.Align.CENTER, active=i == selected)
            first = first or radio
            if radio is not first:
                radio.set_group(first)
            radio.connect("toggled", lambda r, n=i: r.get_active() and on_change(n))
            row = Adw.ActionRow(title=title, subtitle=text, use_markup=False, sensitive=usable, activatable_widget=radio)
            row.add_prefix(radio)
            group.add(row)
        self.box.append(group)

    def work(self, text, job, done):
        """Run job in a thread behind a spinner page, then done(result). Errors get a page of their own."""
        back = self.go_back
        self.page(text, back=back)
        self.box.append(Gtk.Spinner(spinning=True, width_request=32, height_request=32))
        turn = self.busy

        def finish(result, error):
            if turn != self.busy:
                return GLib.SOURCE_REMOVE  # the page was left meanwhile
            if error is None:
                done(result)
            else:
                self.page(_("This did not work"), str(error), back, _("Try Again"), lambda: self.work(text, job, done))
            return GLib.SOURCE_REMOVE

        def body():
            try:
                result, error = job(), None
            except (GuideError, protocol.Unavailable, protocol.GatewayError) as e:
                result, error = None, e
            except Exception as e:  # noqa: BLE001 - shown to the owner instead of a window that waits forever
                result, error = None, f"{type(e).__name__}: {e}"
            GLib.idle_add(finish, result, error)

        threading.Thread(target=body, daemon=True).start()

    # ---- 1. Start ----

    def show_start(self):
        self.page(_("Use this computer from your phone or another computer"),
                  _("Answer a few questions and the settings are made for you. It takes about ten minutes."),
                  next_label=_("Next"), on_next=self.look, hint=_('Nothing changes until you press "Write and Start".'))
        self.note(_("What this guide does"), _("It writes your own settings files and starts your own services. You see everything before it is written."))
        self.note(_("What it does not do"), _("It never uses administrator rights. Where they are needed it shows you the command, for you to check and run yourself."))

    def look(self):
        def job():
            return self.guide.status() is not None, self.guide.networks()

        def done(result):
            running, self.nets = result
            if running:
                self.show_running()
            else:
                usable = [n for n in self.nets if not n.problem]
                self.guide.network = usable[0] if usable else None
                self.show_network()
        self.go_back = self.show_start
        self.work(_("Looking at this computer…"), job, done)

    def show_running(self):
        self.page(_("y2-remote is already running"),
                  _("Its settings are not changed here, so that devices that are connected stay connected. You can add a device, or change the settings in the settings window."),
                  self.show_start, _("Add a Device"), self.enroll)
        self.box.append(button(_("Open Settings"), self.open_settings, halign=Gtk.Align.START))

    # ---- 2. Network ----

    def show_network(self):
        g = self.guide
        self.accepted = False
        self.page(_("How should your devices connect?"), back=self.show_start, next_label=_("Next"), on_next=self.after_network, ready=False)
        options = []
        for n in self.nets:
            if n.kind == "tailscale":
                title = _("Tailscale (recommended)")
                text = _("Works away from home too. Only devices in your own Tailscale network can connect; they need Tailscale as well.")
            else:
                kind = {"wifi": _("Only on this Wi-Fi"), "wired": _("Only on this wired network")}.get(n.kind, _("Your own VPN"))
                title = f"{kind} {n.name}".strip()
                text = f"{n.detail}\n" + _("Needs a certificate for a domain of your own.")
            options.append((title, text + ("\n" + _("Not possible now: {reason}").format(reason=n.problem) if n.problem else ""), not n.problem))
        selected = self.nets.index(g.network) if g.network in self.nets else -1

        def change(i):
            if g.network is not self.nets[i]:
                g.network, g.name = self.nets[i], ""
                self.show_network()
        self.choices(options, selected, change)
        if g.network is None:
            self.box.append(label(_("None of these can be used now. Install Tailscale or connect to a network, then go back and try again.")))
            return
        if g.network.kind == "tailscale":
            self.note(_("The name of this computer becomes public"),
                      _("For the HTTPS certificate, the name that Tailscale gives this computer is put in a public log, and cannot be removed from it. If it says something that others should not read, rename the computer in Tailscale first."))
        else:
            self.note(_("Every device on this network can reach the login page"),
                      _("Only devices with a registered passkey get in. Still, do not use a network that guests or people you do not trust also use."))
            entry = Adw.EntryRow(title=_("Name of this computer in your domain (such as host1.example.net)"), text=g.name or g.guess_name())
            g.name = entry.get_text().strip().lower()

            def changed(row):
                g.name = row.get_text().strip().lower()
                self.next.set_sensitive(self.accepted and valid_name(g.name))
            entry.connect("changed", changed)
            group = Adw.PreferencesGroup(description=_("The name must lead to this computer, and the certificate must be in /etc/y2-remote/tls/."))
            group.add(entry)
            self.box.append(group)
            self.box.append(button(_("How to Get a Certificate"), lambda: self.open(DOC), halign=Gtk.Align.START))
        agree = Gtk.CheckButton(label=_("I have read this and want to go on"))

        def agreed(b):
            self.accepted = b.get_active()
            self.next.set_sensitive(self.accepted and (g.network.kind == "tailscale" or valid_name(g.name)))
        agree.connect("toggled", agreed)
        self.box.append(agree)
        self.agree = agree

    def after_network(self):
        self.show_screen()

    # ---- 3. Screen ----

    def show_screen(self):
        self.page(_("Which screen do you want to use?"), back=self.show_network, next_label=_("Next"), on_next=self.check)

        def change(i):
            self.guide.headless = i == 1
        self.choices([
            (_("Your usual desktop"), _("What you see on this computer now. Others in front of it see what you do. It stops working while the screen is locked, and GNOME locks it after a few minutes without activity."), True),
            (_("A separate session"), _("Not visible on the screen of this computer, and it can be unlocked from the device. An administrator has to set it up once."), True),
        ], int(self.guide.headless), change)

    # ---- 4. Checks ----

    def check(self):
        self.go_back = self.show_screen
        self.work(_("Checking…"), self.guide.check, self.show_checks)

    def show_checks(self, checks):
        left = sum(c.state == "fail" for c in checks)
        title = ngettext("{n} thing left to prepare", "{n} things left to prepare", left).format(n=left) if left else _("Everything is ready")
        self.page(title, back=self.show_screen, next_label=_("Check Again") if left else _("Next"), on_next=self.check if left else self.show_plan)
        first = True
        for c in checks:
            row = Gtk.Box(spacing=10)
            row.append(Gtk.Image(icon_name=ICONS[c.state], valign=Gtk.Align.START, margin_top=2))
            row.append(label(f"{WORDS[c.state]()}: {c.text}", *(["heading"] if c.state == "fail" else []), hexpand=True))
            self.box.append(row)
            if c.state == "ok" or (c.state == "fail" and not first):
                continue  # one thing to do at a time
            first = first and c.state != "fail"
            for h in c.hints:
                self.box.append(label(h, "dim-label"))
            if c.run:
                self.code("\n".join(c.run), copy=True)
            if c.link:
                self.box.append(button(_("Open the Website"), lambda u=c.link: self.open(u), halign=Gtk.Align.START))

    # ---- 5. Write and start ----

    def show_plan(self):
        try:
            self.plan, stale = self.guide.plan(), self.guide.other_passkeys()
        except GuideError as e:
            self.page(_("This did not work"), str(e), self.show_screen)
            return
        self.page(_("Ready to start with this"), back=self.show_screen, next_label=_("Write and Start"), on_next=self.write,
                  hint=_("To stop here, go back or close the window."))
        for name in stale:
            self.note(_("Some passkeys will not work any more"),
                      _("There are passkeys for {name}. They work only with that name, so register your devices again.").format(name=name))
        for w in self.plan:
            self.box.append(label(w.path, "heading"))
            if w.text is None:
                self.box.append(label(_("This file is removed. A copy is kept next to it.")))
            else:
                if w.old is not None:
                    self.box.append(label(_("This is the whole new file. The present one is kept next to it, with the date in its name.")))
                self.code(w.text.rstrip("\n"))
        if not self.plan:
            self.box.append(label(_("The settings files are already as they should be.")))
        self.box.append(label(_("Services that start"), "heading"))
        self.code("\n".join(SERVICES))
        self.box.append(label(_("They also start each time you log in. To keep them running while you are logged out, run this command:"), "dim-label"))
        self.code("loginctl enable-linger", copy=True)

    def write(self):
        def job():
            self.guide.write(self.plan)
            self.plan = []  # "Try Again" only starts and registers
            self.guide.start()
            return self.guide.enroll()
        self.go_back = self.look
        self.work(_("Starting…"), job, self.show_code)

    # ---- 6. Device ----

    def enroll(self):
        self.go_back = self.look
        self.work(_("Making a registration code…"), self.guide.enroll, self.show_code)

    def show_code(self, enrolled):
        self.enrolled = enrolled
        url = enrolled["urls"][0]
        self.page(_("Scan this with your device"),
                  _("Use the camera of the device that you want to connect from. It must be in the same network as you chose (for Tailscale: Tailscale is on). It then asks you to make a passkey."),
                  back=self.look, next_label=_("New Code"), on_next=self.enroll)
        self.box.append(self.qr(enrolled["qr"]))
        self.state = label(_("Waiting for the device"), "heading", accessible_role=Gtk.AccessibleRole.STATUS)
        self.box.append(self.state)
        self.box.append(label(_("It works once, for ten minutes. Whoever scans it can register, so do not show it to anyone else."), "dim-label"))
        more = Gtk.Expander(label=_("If it does not scan or open"))
        inner = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=8, margin_top=8)
        inner.append(label(_("The first time, the page may take a minute to open.")))
        inner.append(label(_("You can also copy the address to the device. It is as secret as the code.")))
        inner.append(button(_("Copy the Address"), lambda: self.copy(url), halign=Gtk.Align.START))
        more.set_child(inner)
        self.box.append(more)
        self.poll = GLib.timeout_add(1500, self.watch)

    def watch(self):
        try:
            state = self.guide.progress(self.enrolled)
        except (protocol.GatewayError, OSError, ValueError):
            return GLib.SOURCE_CONTINUE
        if state == "waiting":
            return GLib.SOURCE_CONTINUE
        if state == "registered":
            self.state.set_label(_("The passkey is registered. Now log in on the device."))
            return GLib.SOURCE_CONTINUE
        self.poll = 0
        self.show_done()
        return GLib.SOURCE_REMOVE

    def show_done(self):
        url = self.enrolled["urls"][0].split("/enroll")[0] + "/"
        self.page(_("Connected"), _("The device receives the screen. From now on, just open this address:"),
                  next_label=_("Finish"), on_next=self.close)
        self.code(url, copy=True)
        self.note(_("Adding and removing devices"),
                  _('To add another device, open this guide again. To remove one, open the address above with "admin" at its end, on the first device. If you lose a device, do that at once.'))

    def qr(self, rows):
        """The code, dark on white in any color scheme, with the margin that readers need."""
        n = len(rows) + 8
        area = Gtk.DrawingArea(content_width=260, content_height=260, halign=Gtk.Align.CENTER)
        area.update_property([Gtk.AccessibleProperty.LABEL], [_("QR code for registration")])

        def draw(_area, cr, width, height):
            size = max(1, min(width, height) // n)  # whole pixels, so that no gaps are drawn
            left, top = (width - size * n) // 2, (height - size * n) // 2
            cr.set_source_rgb(1, 1, 1)
            cr.rectangle(left, top, size * n, size * n)
            cr.fill()
            cr.set_source_rgb(0, 0, 0)
            for y, row in enumerate(rows):
                for x, dark in enumerate(row):
                    if dark == "1":
                        cr.rectangle(left + (x + 4) * size, top + (y + 4) * size, size, size)
            cr.fill()
        area.set_draw_func(draw)
        return area

    # ---- Other ----

    def stop_poll(self):
        if self.poll:
            GLib.source_remove(self.poll)
            self.poll = 0

    def open(self, uri):
        Gtk.UriLauncher(uri=uri).launch(self, None, None)

    def open_settings(self):
        from .app import SettingsWindow
        SettingsWindow(self.get_application(), self.guide.socket_path).present()


def open_guide(app, socket_path=None):
    GuideWindow(app, Guide(socket_path)).present()


class GuideApp(Adw.Application):
    def __init__(self, socket_path=None):
        # Not unique: it must not end up in a settings window that is already open
        super().__init__(application_id=APP_ID, flags=Gio.ApplicationFlags.NON_UNIQUE)
        self.socket_path = socket_path

    def do_activate(self):
        open_guide(self, self.socket_path)


def run(socket_path=None, argv=None):
    return GuideApp(socket_path).run(argv or [])
