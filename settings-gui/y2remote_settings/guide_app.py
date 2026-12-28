"""The window of the setup guide (GTK4 and libadwaita): y2-remote-settings --guide.

Six pages: what it does, network, screen, checks, what is written, and the QR code for a device. Nothing changes before
"Write and Start"; only the answers are kept, so that the guide can go on another time. Slow work (the network, Tailscale, systemd) runs in a thread; the window waits with a spinner.
"""

import threading

import gi

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gdk, Gio, GLib, Graphene, Gtk, Pango  # noqa: E402

from . import APP_ID, protocol  # noqa: E402
from .glyphs import follow_language  # noqa: E402
from .guide import SERVICES, Guide, GuideError, effect, valid_name  # noqa: E402
from .i18n import _, ngettext  # noqa: E402

DOC = "https://github.com/jyz002xyz/y2-remote#readme"
ICONS = {"ok": "object-select-symbolic", "note": "dialog-information-symbolic", "fail": "dialog-warning-symbolic"}
WORDS = {"ok": lambda: _("OK"), "note": lambda: _("Please note"), "fail": lambda: _("To do")}
STEPS = [lambda: _("About this guide"), lambda: _("Network"), lambda: _("Screen"), lambda: _("Preparation"), lambda: _("Settings files"), lambda: _("Device")]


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


class Code(Gtk.Widget):
    """A QR code, dark on white in any color scheme, with the margin that readers need.

    Drawn without cairo, whose Python binding for GTK is a package of its own."""

    def __init__(self, rows):
        super().__init__(width_request=260, height_request=260, halign=Gtk.Align.CENTER)
        self.rows = rows
        self.update_property([Gtk.AccessibleProperty.LABEL], [_("QR code for registration")])

    def do_snapshot(self, snapshot):
        width, height, n = self.get_width(), self.get_height(), len(self.rows) + 8
        size = max(1, min(width, height) // n)  # whole pixels, so that no gaps are drawn
        left, top = (width - size * n) // 2, (height - size * n) // 2

        def fill(color, x, y, w, h):
            rgba = Gdk.RGBA()
            rgba.parse(color)
            snapshot.append_color(rgba, Graphene.Rect().init(left + x * size, top + y * size, w * size, h * size))
        fill("white", 0, 0, n, n)
        for y, row in enumerate(self.rows):
            for x, dark in enumerate(row):
                if dark == "1":
                    fill("black", x + 4, y + 4, 1, 1)


class GuideWindow(Adw.ApplicationWindow):
    def __init__(self, app, guide):
        follow_language()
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
        self.writing = False  # the settings are being written and started: no way back until that is done
        self.address_copied = False  # the clipboard holds the address for registration
        self.connect("close-request", lambda *_a: self.writing or self.leave_code())
        self.go_back = lambda: None
        self.show_start()

    # ---- Parts of a page ----

    def page(self, title, text="", back=None, next_label=None, on_next=None, ready=True, hint="", step=0):
        """Start a page and return its box. step: which of STEPS it is, from 1 (0: none of them)."""
        self.leave_code()
        self.busy += 1
        self.radios = []  # the choices on the page, in their order
        self.box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=14, margin_top=18, margin_bottom=24,
                           margin_start=16, margin_end=16)
        if step:
            self.box.append(label(_("Step {n} of {all}: {name}").format(n=step, all=len(STEPS), name=STEPS[step - 1]()), "dim-label", "caption"))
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

    def commands(self, run):
        """Commands to copy. What each changes, and how to undo it, is written next to it."""
        known = [effect(c) for c in run]
        if not any(known):
            self.code("\n".join(run), copy=True)
            return
        for command, e in zip(run, known, strict=True):
            self.code(command, copy=True)
            if e:
                self.box.append(label(_("What it changes: {text}").format(text=e[0]), "dim-label"))
                self.box.append(label(_("To undo it: {how}").format(how=e[1]), "dim-label", selectable=True))

    def rows(self, checks, all_hints=False):
        """What was looked at. Of the things to do, only the first is explained, unless all_hints is set."""
        first = True
        for c in checks:
            row = Gtk.Box(spacing=10)
            row.append(Gtk.Image(icon_name=ICONS[c.state], valign=Gtk.Align.START, margin_top=2))
            row.append(label(f"{WORDS[c.state]()}: {c.text}", *(["heading"] if c.state == "fail" else []), hexpand=True))
            self.box.append(row)
            if c.state == "ok" or (c.state == "fail" and not first and not all_hints):
                continue
            first = first and c.state != "fail"
            for h in c.hints:
                self.box.append(label(h, "dim-label"))
            if c.run:
                self.commands(c.run)
            if c.link:
                self.box.append(button(_("Open the Website"), lambda u=c.link: self.open(u), halign=Gtk.Align.START))

    def trouble_button(self, back):
        return button(_("Look for the Cause"), lambda: self.trouble(back), halign=Gtk.Align.START)

    def trouble(self, back):
        """What "y2-remote-gateway doctor" finds. back shows the page again that this was opened from."""
        def done(checks):
            self.page(_("What the gateway finds"), back=back, next_label=_("Check Again"), on_next=lambda: self.trouble(back))
            self.rows(checks, all_hints=True)
            self.box.append(label(_("You can also run this in a terminal at any time:"), "dim-label"))
            self.code("y2-remote-gateway doctor", copy=True)
        self.go_back = back
        self.work(_("Checking…"), self.guide.trouble, done)

    def copy(self, text, secret=False):
        Gdk.Display.get_default().get_clipboard().set(text)
        self.address_copied = secret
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
            self.radios.append(radio)
            row = Adw.ActionRow(use_markup=False, title=title, subtitle=text, sensitive=usable, activatable_widget=radio)
            row.add_prefix(radio)
            group.add(row)
        self.box.append(group)

    def work(self, text, job, done, stay=False):
        """Run job in a thread behind a spinner page, then done(result). Errors get a page of their own.

        With stay, the page and the window cannot be left meanwhile (for a job that changes something)."""
        back = self.go_back
        self.page(text, back=None if stay else back)
        self.go_back = back
        self.box.append(Gtk.Spinner(spinning=True, width_request=32, height_request=32))
        self.writing = stay
        turn = self.busy

        def finish(result, error):
            if stay:
                self.writing = False
            if turn != self.busy:
                return GLib.SOURCE_REMOVE  # the page was left meanwhile
            if error is None:
                done(result)
            else:
                self.failed(str(error), back, lambda: self.work(text, job, done, stay))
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

    def failed(self, error, back, again):
        self.page(_("This did not work"), error, back, _("Try Again"), again)
        self.box.append(self.trouble_button(lambda: self.failed(error, back, again)))

    # ---- 1. About this guide ----

    def show_start(self):
        saved = self.guide.saved() is not None
        self.page(_("Use this computer from your phone or another computer"),
                  _("Answer a few questions and the settings are made for you. It takes about ten minutes."),
                  next_label=_("Go On") if saved else _("Next"), on_next=lambda: self.look(saved),
                  hint=_('Nothing changes until you press "Write and Start".'), step=1)
        if saved:
            self.note(_("Go on where you stopped"), _("Your answers from last time are kept on this computer. This computer is looked at again."))

            def forget():
                self.guide.forget()
                self.show_start()
            self.box.append(button(_("Start Over"), forget, halign=Gtk.Align.START))
        self.note(_("What this guide does"), _("It writes your own settings files and starts your own services. You see everything before it is written."))
        self.note(_("What it does not do"), _("It never uses administrator rights. Where they are needed it shows you the command, for you to check and run yourself."))

    def look(self, resume=False):
        def job():
            return self.guide.status() is not None, self.guide.networks()

        def done(result):
            running, self.nets = result
            if running:
                self.show_running()
            elif resume and self.guide.resume(self.nets):
                if self.guide.away is None:
                    self.show_screen()
                else:
                    self.check()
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
        self.page(_("How should your devices connect?"), back=self.show_start, next_label=_("Next"), on_next=self.after_network, ready=False, step=2)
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
            try:
                name = g.name or g.guess_name()
            except GuideError:
                name = ""  # the settings file cannot be read: the preparation page says so
            entry = Adw.EntryRow(title=_("Name of this computer in your domain (such as host1.example.net)"), text=name)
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
        self.guide.save()
        self.show_screen()

    # ---- 3. Screen ----

    def show_screen(self):
        g = self.guide
        self.page(_("Which screen do you want to use?"), back=self.show_network, next_label=_("Next"), on_next=self.check,
                  ready=g.away is not None, step=3)
        self.box.append(label(_("Will you also use this computer when you are not in front of it?"), "heading"))

        def answer(i):
            if g.away is not (i == 0):
                g.away = g.headless = i == 0
                self.show_screen()
        self.choices([
            (_("Yes, from other places too"), _("Also when nobody has unlocked its screen, or when it has just been started."), True),
            (_("No, only while I am near it"), _("For example from the sofa, with its screen unlocked."), True),
        ], -1 if g.away is None else int(not g.away), answer)
        if g.away is None:
            return

        def title(text, recommended):
            return _("{choice} (recommended)").format(choice=text) if recommended else text

        def change(i):
            g.headless = i == 1
        self.box.append(label(_("The screen that your devices show"), "heading"))
        self.choices([
            (title(_("Your usual desktop"), not g.away), _("What you see on this computer now. Others in front of it see what you do. It stops working while the screen is locked, and GNOME locks it after a few minutes without activity."), True),
            (title(_("A separate session"), g.away), _("Not visible on the screen of this computer, and it can be unlocked from the device. An administrator has to set it up once."), True),
        ], int(g.headless), change)

    # ---- 4. Preparation ----

    def check(self):
        self.guide.save()
        self.go_back = self.show_screen
        self.work(_("Checking…"), self.guide.check, self.show_checks)

    def show_checks(self, checks):
        left = sum(c.state == "fail" for c in checks)
        title = ngettext("{n} thing left to prepare", "{n} things left to prepare", left).format(n=left) if left else _("Everything is ready")
        self.page(title, back=self.show_screen, next_label=_("Check Again") if left else _("Next"), on_next=self.check if left else self.show_plan,
                  hint=_("You can close the window and go on later.") if left else "", step=4)
        self.rows(checks)

    # ---- 5. Settings files ----

    def show_plan(self):
        try:
            self.plan, stale = self.guide.plan(), self.guide.other_passkeys()
        except GuideError as e:
            self.page(_("This did not work"), str(e), self.show_screen)
            return
        self.page(_("Ready to start with this"), back=self.show_screen, next_label=_("Write and Start"), on_next=self.write,
                  hint=_("To stop here, go back or close the window."), step=5)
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
        self.commands(["loginctl enable-linger"])

    def write(self):
        def job():
            if self.plan is not None:
                self.guide.write(self.plan)
                self.plan = None  # "Try Again" only starts and registers
            self.guide.start()
            return self.guide.enroll()
        self.go_back = self.look
        self.work(_("Starting…"), job, self.show_code, stay=True)

    # ---- 6. Device ----

    def enroll(self):
        self.go_back = self.look
        self.work(_("Making a registration code…"), self.guide.enroll, self.show_code)

    def show_code(self, enrolled):
        self.enrolled = enrolled
        url = enrolled["urls"][0]
        self.page(_("Scan this with your device"),
                  _("Use the camera of the device that you want to connect from. It must be in the same network as you chose (for Tailscale: Tailscale is on). It then asks you to make a passkey."),
                  back=self.look, next_label=_("New Code"), on_next=self.enroll, step=6)
        self.code_area = Code(enrolled["qr"])
        self.box.append(self.code_area)
        self.state = label(_("Waiting for the device"), "heading", accessible_role=Gtk.AccessibleRole.STATUS)
        self.box.append(self.state)
        self.box.append(label(_("It works once, for ten minutes. Whoever scans it can register, so do not show it to anyone else."), "dim-label"))
        more = Gtk.Expander(label=_("If it does not scan or open"))
        inner = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=8, margin_top=8)
        inner.append(label(_("The first time, the page may take a minute to open.")))
        inner.append(label(_("You can also copy the address to the device. It is as secret as the code.")))
        inner.append(button(_("Copy the Address"), lambda: self.copy(url, secret=True), halign=Gtk.Align.START))
        inner.append(self.trouble_button(lambda: self.show_code(enrolled)))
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
        self.code_area.set_visible(False)  # it cannot be used any more
        if state == "expired":
            self.state.set_label(_('This code is too old. Press "New Code".'))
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
        self.note(_("If it stops working"), _("The gateway can look for the cause and say what to do. It only looks and changes nothing."))
        self.box.append(self.trouble_button(self.show_done))

    # ---- Other ----

    def leave_code(self):
        """Stop waiting for the device, and take the address for registration out of the clipboard if it is still there."""
        self.stop_poll()
        clipboard = Gdk.Display.get_default().get_clipboard()
        if self.address_copied and clipboard.is_local():
            clipboard.set_content(None)
        self.address_copied = False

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
