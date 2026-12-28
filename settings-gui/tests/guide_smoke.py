"""Drive the real window of the setup guide from the first page to the last (run by scripts/test-settings.sh).

The commands (tailscale, systemctl, y2-remote-gateway) and the gateway's answers are replaced; the files are written to
a temporary directory. With Y2_GUIDE_SHOTS=<directory>, a picture of every page is saved there.

Usage: python3 guide_smoke.py [en|ja]
"""

import os
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path[:0] = [os.path.join(HERE, ".."), HERE]

import gi  # noqa: E402

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gdk, Gio, GLib, Graphene, Gtk  # noqa: E402

import test_guide  # noqa: E402
from y2remote_settings import guide, guide_app, i18n, protocol  # noqa: E402
from y2remote_settings.i18n import _  # noqa: E402

want_lang = sys.argv[1] if len(sys.argv) > 1 else None
shots = os.environ.get("Y2_GUIDE_SHOTS")
fake = test_guide.GuideTest()
tmp = tempfile.TemporaryDirectory()
fake_status = {"on": False, "clients": 0, "passkeys": 0, "rp-id": "old.example.net"}


def call(request, path=None, timeout=5.0):
    if not fake_status["on"]:
        raise protocol.Unavailable("not running")
    return {"items": [{"key": "rp-id", "value": fake_status["rp-id"], "source": "file"}],
            "status": {k: fake_status[k] for k in ("clients", "passkeys")}}


def run(argv, env=None, timeout=20):
    if argv[:2] == ["systemctl", "--user"]:
        fake_status["on"] = "enable" in argv
    return fake.run_fake(argv, env, timeout)


def texts(widget):
    """All text that the page shows."""
    out = []
    if isinstance(widget, Gtk.Label):
        out.append(widget.get_label())
    child = widget.get_first_child()
    while child:
        out += texts(child)
        child = child.get_next_sibling()
    return out


def languages(widget):
    """The languages that Pango lays out the text of the page in."""
    out = set()
    if isinstance(widget, Gtk.Label) and widget.get_label():
        out.add(widget.get_pango_context().get_language().to_string())
    child = widget.get_first_child()
    while child:
        out |= languages(child)
        child = child.get_next_sibling()
    return out


def check(cond, msg):
    if not cond:
        raise AssertionError(msg)
    print("GUI-SELFTEST ok", msg, flush=True)


def wait_for(text):
    ctx = GLib.MainContext.default()
    end = GLib.get_monotonic_time() + 10_000_000
    while text not in texts(win.box):
        ctx.iteration(False)
        if GLib.get_monotonic_time() > end:
            raise AssertionError(f"no {text!r} in {texts(win.box)}")
        GLib.usleep(2000)
    for _i in range(30):
        ctx.iteration(False)
        GLib.usleep(5000)
    check(True, text)
    if shots:
        wait_for.n += 1
        picture().save_to_png(os.path.join(shots, f"{want_lang or 'en'}-{wait_for.n}.png"))


wait_for.n = 0


def picture(part=None):
    """The window as it is on the screen, or a part of it."""
    w, h = win.get_width(), win.get_height()
    node, end = None, GLib.get_monotonic_time() + 10_000_000
    while node is None and GLib.get_monotonic_time() < end:  # broadway draws only now and then while nobody looks
        GLib.MainContext.default().iteration(False)
        s = Gtk.Snapshot()
        Gtk.WidgetPaintable(widget=win).snapshot(s, w, h)
        node = s.to_node()
        GLib.usleep(5000)
    area = Graphene.Rect().init(0, 0, w, h)
    if part:
        at = part.compute_bounds(win)[1]
        area = Graphene.Rect().init(round(at.origin.x), round(at.origin.y), part.get_width(), part.get_height())
    return win.get_native().get_renderer().render_texture(node, area)


def drawn_code(widget, n):
    """The QR code as it is on the screen: rows of 0 (light) and 1 (dark), n of them, without the margin."""
    tex = picture(widget)
    data, stride = Gdk.TextureDownloader.new(tex).download_bytes()
    data, w, h = data.get_data(), tex.get_width(), tex.get_height()
    size = min(w, h) // (n + 8)
    left, top = (w - size * (n + 8)) // 2, (h - size * (n + 8)) // 2

    def dark(x, y):  # the pixel in the middle of a square, and the opposite corners
        return {data[(top + y * size + d) * stride + (left + x * size + d) * 4] < 128 for d in (0, size // 2, size - 1)}
    out = ["".join({(True,): "1", (False,): "0"}.get(tuple(dark(x, y)), "?") for x in range(n + 8)) for y in range(n + 8)]
    check(all(set(r) == {"0"} for r in out[:4] + out[-4:]) and all(r[:4] == r[-4:] == "0000" for r in out), "the margin of the code is light")
    return [r[4:-4] for r in out[4:-4]]


def drive():
    wait_for(_("Use this computer from your phone or another computer"))
    check(languages(win) == {want_lang or "en"}, "the text has the glyphs of its language")
    fake.answers["tailscale serve"] = (0, "{}", "")
    win.next.emit("clicked")
    wait_for(_("How should your devices connect?"))
    check(not win.next.get_sensitive(), "the note has to be read first")
    win.agree.set_active(True)
    check(win.next.get_sensitive(), "then it goes on")
    win.next.emit("clicked")
    recommended = _("{choice} (recommended)").format
    wait_for(_("Which screen do you want to use?"))
    check(not win.next.get_sensitive() and len(win.radios) == 2, "first the question where it is used from")
    win.radios[0].set_active(True)
    wait_for(recommended(choice=_("A separate session")))
    check(win.guide.headless and win.radios[3].get_active() and win.next.get_sensitive(), "from other places: a separate session")
    win.radios[1].set_active(True)
    wait_for(recommended(choice=_("Your usual desktop")))
    check(not win.guide.headless and win.radios[2].get_active(), "near it: the usual desktop")
    win.next.emit("clicked")
    wait_for(i18n.ngettext("{n} thing left to prepare", "{n} things left to prepare", 1).format(n=1))
    serve = "sudo tailscale serve --bg --https=443 http://127.0.0.1:8443"
    check(serve in texts(win.box), "the command is shown")
    check(_("To undo it: {how}").format(how=guide.effect(serve)[1]) in texts(win.box), "how to undo it is shown")
    # Closed and opened again: it goes on here
    answers = ["s/y2-remote/guide.json"]
    check(fake.files() == answers, "only the answers are kept")
    win.guide = guide.Guide("unused", run, win.guide.environ)
    win.show_start()
    wait_for(_("Go on where you stopped"))
    fake.answers["tailscale serve"] = (0, test_guide.json.dumps(test_guide.GOOD_SERVE), "")
    win.next.emit("clicked")
    wait_for(_("Everything is ready"))
    check(win.guide.away is False and not win.guide.headless, "with the answers from before")
    check(fake.files() == answers, "nothing else was written yet")
    check(not any(c[:2] == ["systemctl", "--user"] for c in fake.calls), "nothing was started yet")
    win.next.emit("clicked")
    wait_for(_("Ready to start with this"))
    check(all(w.text.rstrip("\n") in texts(win.box) for w in win.plan) and len(win.plan) == 2, "the files are shown in full")
    check(fake.files() == answers, "still nothing was written")
    written = ["c/systemd/user/y2-remote-helper.service.d/seat0.conf", "c/y2-remote/gateway.conf"]
    win.next.emit("clicked")
    win.close()
    check(not win.back.get_visible() and win.get_visible(), "it cannot be left while it writes")
    wait_for(_("This did not work"))  # the gateway does not run with what was shown
    check(not fake_status["on"] and fake.files() == written + answers, "it was stopped again")
    fake_status["rp-id"] = test_guide.NAME
    win.next.emit("clicked")
    wait_for(_("Scan this with your device"))
    check(fake.files() == written, "trying again works, and the answers are not needed any more")
    check(drawn_code(win.code_area, len(qr)) == qr, "the code is drawn")
    clipboard = win.get_clipboard()
    win.copy("https://x/enroll#token=x", secret=True)
    check(clipboard.get_content() is not None, "the address is copied")
    win.enrolled["expires"] = 0
    wait_for(_('This code is too old. Press "New Code".'))
    check(not win.code_area.get_visible(), "the old code is not shown")
    win.next.emit("clicked")
    wait_for(_("Scan this with your device"))
    check(clipboard.get_content() is None, "the address is taken out of the clipboard")
    fake_status["passkeys"] = 1
    wait_for(_("The passkey is registered. Now log in on the device."))
    fake_status["clients"] = 1
    wait_for(_("Connected"))
    check(f"https://{test_guide.NAME}/" in texts(win.box), "the address is shown")
    win.trouble(win.show_done)
    wait_for(_("What the gateway finds"))
    check("y2-remote-gateway doctor" in texts(win.box), "what doctor finds")
    win.go_back()
    wait_for(_("Connected"))
    win.failed("no answer", win.show_start, win.show_done)
    wait_for("no answer")
    # Opened again while the gateway runs: only a device can be added
    win.show_start()
    win.next.emit("clicked")
    wait_for(_("y2-remote is already running"))
    # The own network, with a name to enter
    fake_status["on"] = False
    win.show_start()
    win.next.emit("clicked")
    wait_for(_("How should your devices connect?"))
    win.guide.network, win.guide.name = win.nets[1], "host1.example.net"
    win.show_network()
    wait_for(_("Every device on this network can reach the login page"))
    win.agree.set_active(True)
    check(win.next.get_sensitive(), "a network of your own")


def activate(app):
    global win
    g = guide.Guide("unused", run, {**os.environ, "HOME": tmp.name, "XDG_CONFIG_HOME": os.path.join(tmp.name, "c"),
                                    "XDG_STATE_HOME": os.path.join(tmp.name, "s"), "PATH": "/nonexistent",
                                    "XDG_SESSION_TYPE": "wayland", "XDG_CURRENT_DESKTOP": "GNOME"})
    win = guide_app.GuideWindow(app, g)
    win.present()

    def go():
        try:
            check(want_lang in (None, i18n.current_language()), f"language {i18n.current_language()}")
            drive()
            app.code = 0
        except Exception as e:  # noqa: BLE001
            print("GUI-SELFTEST NG", repr(e), file=sys.stderr, flush=True)
        app.quit()
    GLib.idle_add(go)


fake.setUp()
fake.dir = tmp.name
qr = ["1" * 25, "10" * 12 + "1"] * 12 + ["1" * 25]
if os.environ.get("Y2_GUIDE_QR"):  # rows of a real code, for a picture that can be scanned
    qr = os.environ["Y2_GUIDE_QR"].split(",")
fake.answers["gateway enroll"] = (0, test_guide.json.dumps({"urls": [f"https://{test_guide.NAME}/enroll#token=x"], "expires": 4e9, "qr": qr}), "")
protocol.call = call
Adw.init()
a = Adw.Application(application_id="io.github.jyz002xyz.Y2RemoteGuideTest", flags=Gio.ApplicationFlags.NON_UNIQUE)
a.code = 1
a.connect("activate", activate)
a.run([])
fake.doCleanups()
tmp.cleanup()
sys.exit(a.code)
