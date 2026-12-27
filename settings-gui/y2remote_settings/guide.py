"""The setup guide without its window (no GTK dependency; tested headless).

Looks at this computer (Tailscale, the networks, "y2-remote-gateway doctor"), makes the settings files, and starts the
user's services. Before Guide.write() it only keeps the answers given so far (guide.json). Commands that need root are only returned as text, for the owner
to look at and run. The guide is for the first setup: while a gateway is running it changes no settings (that is what
the settings window is for, which can take a change back) and only adds devices.
"""

import getpass
import json
import os
import re
import shlex
import shutil
import subprocess
import tempfile
import time
from dataclasses import dataclass, field

from . import protocol
from .i18n import _

SERVICES = ["y2-remote-gateway.service", "y2-remote-helper.service"]
PORT = 8443  # the gateway's default
# The settings that the guide writes. Lines with other keys are kept as they are
KEYS = ("listen", "also-listen", "allow-network", "ice-ip", "rp-id", "allow-host")
SEAT0 = "[Service]\nExecCondition=\n"  # share the usual desktop (docs/CONFIGURATION.md)
HOST_NAME = re.compile(r"(?=.{1,253}\Z)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+\Z")
HEADLESS_SETUP = "/usr/share/y2-remote/contrib/system/setup-headless-session.sh"
HEADLESS_UNDO = "/usr/share/y2-remote/contrib/system/teardown-headless-session.sh"


class GuideError(Exception):
    """Something went wrong; the text is for the owner."""


@dataclass
class Check:
    """One thing that was looked at. state is ok, note (does not stop the setup) or fail."""

    state: str
    text: str
    hints: list = field(default_factory=list)
    run: list = field(default_factory=list)  # commands for the owner
    link: str = ""


@dataclass
class Network:
    """A way for devices to connect: Tailscale, or a network that "y2-remote-gateway networks" lists."""

    kind: str  # tailscale, wifi, wired, vpn
    name: str = ""
    line: str = ""  # the value for allow-network
    detail: str = ""  # address range and interface
    problem: str = ""


@dataclass
class Write:
    """A file to write (text) or to remove (text is None). old is what was there when the plan was made (None: nothing)."""

    path: str
    old: str
    text: str


def valid_name(name):
    return bool(HOST_NAME.match(name))


def effect(command):
    """What a command that the guide shows changes, and how to undo it: (changes, undo), or None if it changes nothing."""
    if command == "sudo tailscale up":
        return _("Connects this computer to your Tailscale network."), "sudo tailscale down"
    if command.startswith("sudo tailscale serve "):
        return (_("Tailscale answers on port 443, for your own devices only, and passes them on to the gateway."),
                "sudo tailscale serve --https=443 off")
    if command.startswith("sudo tailscale funnel "):
        return (_("What Tailscale publishes on port 443 is no longer reachable, neither from the internet nor from your own network."),
                _("publish it again the way you did before"))
    if command.startswith("sudo ufw allow "):
        return _("The firewall lets this one network reach this port."), command.replace("sudo ufw allow ", "sudo ufw delete allow ", 1)
    if command.startswith(f"sudo bash {HEADLESS_SETUP} "):
        return (_("From now on, a session for you without a screen starts with this computer, and again after you log out at its screen."),
                f"sudo bash {HEADLESS_UNDO} {command.rsplit(' ', 1)[1]}")
    if command == "loginctl enable-linger":
        return _("Your services start with this computer, not only when you log in."), "loginctl disable-linger"
    return None


def merge_conf(old, values):
    """The settings file with values ([(key, value)]) in place of the lines for KEYS; all other lines are kept."""
    keep = [ln for ln in (old or "").splitlines() if ln.split("=", 1)[0].strip() not in KEYS]
    while keep and not keep[-1].strip():
        keep.pop()
    return "\n".join(keep + [""] * bool(keep) + [f"{k} = {v}" for k, v in values]) + "\n"


def run_command(argv, env=None, timeout=20):
    """Run a command; returns (exit code, stdout, stderr). A program that is not there or hangs has exit code 127 or 124."""
    try:
        r = subprocess.run(argv, env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True, errors="replace",
                           timeout=timeout, check=False)
    except FileNotFoundError as e:
        return 127, "", str(e)
    except subprocess.TimeoutExpired:
        return 124, "", _("{command} did not answer").format(command=argv[0])
    return r.returncode, r.stdout, r.stderr


def read_file(path):
    """The text of a regular file, or None if it does not exist."""
    try:
        if os.path.islink(path) or not os.path.isfile(path):
            os.lstat(path)
            raise GuideError(_("{path} is not a regular file; the guide does not change it").format(path=path))
        with open(path, encoding="utf-8") as f:
            return f.read()
    except FileNotFoundError:
        return None
    except (OSError, UnicodeDecodeError) as e:
        raise GuideError(_("Cannot read {path}: {error}").format(path=path, error=e)) from e


def write_file(path, text):
    """Replace a file at once, readable by its owner only."""
    d = os.path.dirname(path)
    os.makedirs(d, mode=0o700, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=d, prefix="." + os.path.basename(path) + ".")  # 0600
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            f.write(text)
            f.flush()
            os.fsync(f.fileno())
        os.rename(tmp, path)
    except BaseException:
        os.unlink(tmp)
        raise


class Guide:
    """What the owner chose, and what follows from it. run and environ are replaced in tests."""

    def __init__(self, socket_path=None, run=run_command, environ=None):
        self.socket_path = socket_path
        self.environ = dict(os.environ if environ is None else environ)
        self.run = run
        self.gateway = shutil.which("y2-remote-gateway", path=self.environ.get("PATH")) or "/usr/bin/y2-remote-gateway"
        home = self.environ.get("HOME") or os.path.expanduser("~")
        base = self.environ.get("XDG_CONFIG_HOME") or os.path.join(home, ".config")
        self.conf = os.path.join(base, "y2-remote", "gateway.conf")
        self.credentials = os.path.join(base, "y2-remote", "credentials")
        self.dropin = os.path.join(base, "systemd", "user", SERVICES[1] + ".d", "seat0.conf")
        state = self.environ.get("XDG_STATE_HOME") or os.path.join(home, ".local", "state")
        self.answers = os.path.join(state, "y2-remote", "guide.json")
        self.network = None
        self.away = None  # also used when nobody is in front of this computer (None: not answered)
        self.headless = False
        self.name = ""  # the name that devices open

    # ---- The answers so far, to go on later ----

    def save(self):
        """Keep the answers. The guide works without this too, so an error is not shown."""
        n = self.network
        try:
            write_file(self.answers, json.dumps({"network": [n.kind, n.line], "name": self.name, "away": self.away, "headless": self.headless}))
        except OSError:
            pass

    def saved(self):
        """The answers of an earlier time, or None. Anything unexpected counts as none."""
        try:
            a = json.loads(read_file(self.answers) or "null")
            kind, line = a["network"]
            good = isinstance(kind, str) and isinstance(line, str) and isinstance(a["name"], str) and isinstance(a["headless"], bool)
            return a if good and a["away"] in (True, False, None) and (a["name"] == "" or valid_name(a["name"])) else None
        except (GuideError, ValueError, KeyError, TypeError):
            return None

    def resume(self, networks):
        """Take over the saved answers. Returns False if the network that was chosen cannot be used now."""
        a = self.saved()
        if a is None:
            return False
        self.away, self.headless = a["away"], a["headless"]
        found = [n for n in networks if [n.kind, n.line] == a["network"] and not n.problem]
        if not found:
            return False
        self.network, self.name = found[0], a["name"]
        return True

    def forget(self):
        self.away, self.headless, self.name = None, False, ""
        try:
            os.unlink(self.answers)
        except OSError:
            pass

    # ---- Looking ----

    def status(self):
        """The status of the running gateway, or None."""
        try:
            return protocol.call({"cmd": "status"}, self.socket_path).get("status") or {}
        except protocol.Unavailable:
            return None

    def tailscale(self):
        """The state of Tailscale (dict), or None if it is not on this computer."""
        code, out, err = self.run(["tailscale", "status", "--peers=false", "--json"])
        if code == 127:
            return None
        try:
            return json.loads(out)
        except ValueError as e:
            raise GuideError(_("Tailscale does not answer: {error}").format(error=err.strip() or code)) from e

    def networks(self):
        """All ways to connect, Tailscale first."""
        try:
            ts = self.tailscale()
            out = [Network("tailscale", problem="" if ts is not None else _("Tailscale is not on this computer"))]
        except GuideError as e:
            out = [Network("tailscale", problem=str(e))]
        code, text, _err = self.run([self.gateway, "networks", "--json"], self.environ)
        if code == 0:
            for n in json.loads(text)["networks"]:
                line = n.get("line", "")
                where = line.split(" ")[0] or n["address"]
                out.append(Network(n["kind"], n.get("name", ""), line, f"{where}, {n['interface']}", n.get("problem", "")))
        return out

    def guess_name(self):
        """A name for this computer: from Tailscale, or from the settings that are there."""
        if self.network.kind == "tailscale":
            ts = self.tailscale() or {}
            return ((ts.get("Self") or {}).get("DNSName") or "").rstrip(".").lower()
        for ln in (read_file(self.conf) or "").splitlines():
            k, _sep, v = ln.partition("=")
            if k.strip() == "allow-host" and valid_name(v.strip()) and not v.strip().endswith(".ts.net"):
                return v.strip()
        return ""

    def check(self):
        """Look at everything the choices need. Later checks are left out if they could only repeat an earlier failure."""
        out = self.check_tailscale() if self.network.kind == "tailscale" else []
        if not any(c.state == "fail" for c in out):
            out += self.doctor()
        out.append(self.check_screen())
        return out

    def check_tailscale(self):
        dns = "https://login.tailscale.com/admin/dns"
        ts = self.tailscale()
        if ts is None:
            return [Check("fail", _("Tailscale is not on this computer"), [_("Install it as its website describes, and log in.")],
                          link="https://tailscale.com/download")]
        if ts.get("BackendState") != "Running":
            return [Check("fail", _("Tailscale is not connected"), [_("Log in, or switch it on.")], ["sudo tailscale up"])]
        out = [Check("ok", _("Tailscale is connected"))]
        self.name = self.guess_name()
        if not (ts.get("CurrentTailnet") or {}).get("MagicDNSEnabled") or not valid_name(self.name):
            return out + [Check("fail", _("MagicDNS is off in Tailscale"), [_("Turn it on in the admin console of Tailscale.")], link=dns)]
        if self.name not in (ts.get("CertDomains") or []):
            return out + [Check("fail", _("HTTPS certificates are off in Tailscale"),
                                [_("Turn them on in the admin console of Tailscale.")], link=dns)]
        out.append(Check("ok", _("Tailscale can provide a certificate for {name}").format(name=self.name)))
        return out + [self.check_serve()]

    def check_serve(self):
        _code, text, err = self.run(["tailscale", "serve", "status", "--json"])
        try:
            serve = json.loads(text)
        except ValueError:
            return Check("fail", _("Tailscale does not tell what it serves"), [err.strip()])
        at = f"{self.name}:443"
        if (serve.get("AllowFunnel") or {}).get(at):
            return Check("fail", _("Tailscale makes this computer's page public on the internet (Funnel)"),
                         [_("Turn Funnel off first: y2-remote is not meant to be reachable from the internet.")],
                         ["sudo tailscale funnel --https=443 off"])
        root = (((serve.get("Web") or {}).get(at) or {}).get("Handlers") or {}).get("/") or {}
        if root.get("Proxy") in (f"http://127.0.0.1:{PORT}", f"http://localhost:{PORT}"):
            return Check("ok", _("Tailscale provides HTTPS for the gateway"))
        if root or "443" in (serve.get("TCP") or {}):
            return Check("fail", _("Tailscale already uses port 443 for something else"),
                         [_("The guide cannot set this up next to it. See what it is, and choose another network or remove it.")],
                         ["tailscale serve status"])
        return Check("fail", _("Tailscale does not provide HTTPS for the gateway yet"),
                     [_("This command makes the page available inside your own Tailscale network, not on the internet.")],
                     [f"sudo tailscale serve --bg --https=443 http://127.0.0.1:{PORT}"])

    def doctor(self):
        """What the gateway itself finds with the planned settings, tried from a temporary directory."""
        with tempfile.TemporaryDirectory(prefix="y2-remote-guide-") as d:
            write_file(os.path.join(d, "y2-remote", "gateway.conf"), self.conf_text(read_file(self.conf)))
            _code, text, err = self.run([self.gateway, "doctor", "--json"], {**self.environ, "XDG_CONFIG_HOME": d})
        try:
            found = json.loads(text)["findings"]
        except (ValueError, KeyError):
            return [Check("fail", _("The gateway does not accept these settings"), [err.strip()])]
        out = []
        for f in found:
            c = Check(f["state"], f["text"], f.get("hints") or [], f.get("run") or [])
            if f.get("id") == "port_in_use":  # no gateway is running, so it is another program
                c.state, c.hints = "fail", [_("Another program uses the port. Stop it, or set up y2-remote by hand with other ports.")]
            out.append(c)
        return out

    def trouble(self):
        """What the gateway finds with the settings that are in use, for the time after the setup."""
        _code, text, err = self.run([self.gateway, "doctor", "--json"], self.environ)
        try:
            return [Check(f["state"], f["text"], f.get("hints") or [], f.get("run") or []) for f in json.loads(text)["findings"]]
        except (ValueError, KeyError):
            return [Check("fail", _("The gateway does not accept these settings"), [err.strip()])]

    def check_screen(self):
        if not self.headless:
            if self.environ.get("XDG_SESSION_TYPE") == "wayland" and "GNOME" in self.environ.get("XDG_CURRENT_DESKTOP", "").split(":"):
                return Check("ok", _("This is a GNOME desktop that can be shared"))
            return Check("fail", _("This desktop cannot be shared"),
                         [_("Log in to GNOME (Wayland) on this computer, and open the guide there.")])
        user = getpass.getuser()
        code, _out, _err = self.run(["systemctl", "is-enabled", f"gnome-headless-session@{user}.service"])
        if code == 0:
            return Check("ok", _("The separate session is set up"))
        return Check("fail", _("The separate session is not set up"),
                     [_("This changes system settings. Read first what changes: {path}").format(
                         path="/usr/share/doc/y2-remote/contrib/system/README.md")],
                     [f"sudo bash {HEADLESS_SETUP} --auto-resume {shlex.quote(user)}"])

    # ---- Writing ----

    def values(self):
        if self.network.kind == "tailscale":
            return [("ice-ip", "tailscale"), ("rp-id", self.name), ("allow-host", self.name)]
        return [("listen", f"network:{PORT}"), ("allow-network", self.network.line), ("rp-id", self.name), ("allow-host", self.name)]

    def conf_text(self, old):
        return merge_conf(old, self.values())

    def url(self):
        return f"https://{self.name}/" if self.network.kind == "tailscale" else f"https://{self.name}:{PORT}/"

    def plan(self):
        """The files that change, as a list of Write."""
        if not valid_name(self.name):
            raise GuideError(_("The name of this computer is not valid"))
        old, seat0 = read_file(self.conf), read_file(self.dropin)
        out = [Write(self.conf, old, self.conf_text(old)), Write(self.dropin, seat0, None if self.headless else SEAT0)]
        return [w for w in out if w.old != w.text]

    def other_passkeys(self):
        """RP IDs with passkeys that do not work with the new name."""
        try:
            names = sorted(os.listdir(self.credentials))
        except OSError:
            return []
        return [n[:-5] for n in names if n.endswith(".json") and n[:-5] != self.name and self.has_passkeys(n[:-5])]

    def has_passkeys(self, rp_id):
        try:
            with open(os.path.join(self.credentials, rp_id + ".json"), encoding="utf-8") as f:
                return bool(json.load(f).get("credentials"))
        except (OSError, ValueError, AttributeError):
            return False

    def write(self, plan):
        """Write the files as shown. What was there is kept next to them. Nothing is written if a file changed meanwhile."""
        if self.status() is not None:
            raise GuideError(_("The gateway is running now. Change its settings in the settings window."))
        for w in plan:
            if read_file(w.path) != w.old:
                raise GuideError(_("{path} was changed meanwhile. Go back and look at it again.").format(path=w.path))
        try:
            for w in plan:
                if w.old is not None:
                    write_file(w.path + time.strftime(".%Y%m%d-%H%M%S.old"), w.old)
                if w.text is None:
                    os.unlink(w.path)
                else:
                    write_file(w.path, w.text)
        except OSError as e:
            raise GuideError(_("Cannot write the settings: {error}").format(error=e)) from e

    def start(self, wait=15.0):
        """Start the user's services, and wait until the gateway answers."""
        for argv in (["daemon-reload"], ["enable", "--now", *SERVICES]):
            code, _out, err = self.run(["systemctl", "--user", *argv])
            if code != 0:
                raise GuideError(_("The services could not be started: {error}").format(error=err.strip()))
        end = time.monotonic() + wait
        while self.status() is None:
            if time.monotonic() > end:
                raise GuideError(_("The gateway does not answer. Its messages: {command}").format(
                    command="journalctl --user -u y2-remote-gateway"))
            time.sleep(0.2)
        self.forget()  # from here on, the guide only adds devices

    # ---- Devices ----

    def enroll(self):
        """Ask for a registration URL: {"urls", "expires", "qr"}. The first passkey may manage the others (/admin)."""
        rp_id = protocol.call({"cmd": "config_get"}, self.socket_path).get("items") or []
        rp_id = next((i["value"] for i in rp_id if i["key"] == "rp-id"), "")
        argv = [self.gateway, "enroll", "--json"] + (["--admin-socket", self.socket_path] if self.socket_path else [])
        code, out, err = self.run(argv + ([] if self.has_passkeys(rp_id) else ["--admin"]), self.environ)
        if code != 0:
            raise GuideError(_("No registration code: {error}").format(error=err.strip()))
        return {**json.loads(out), "rp_id": rp_id, "count": self.count_passkeys(rp_id)}

    def count_passkeys(self, rp_id):
        try:
            with open(os.path.join(self.credentials, rp_id + ".json"), encoding="utf-8") as f:
                return len(json.load(f).get("credentials") or [])
        except (OSError, ValueError, AttributeError):
            return 0

    def progress(self, enrolled):
        """How far the device is: waiting, registered (made a passkey) or connected (receives the screen)."""
        if self.count_passkeys(enrolled["rp_id"]) <= enrolled["count"]:
            return "waiting"
        return "connected" if (self.status() or {}).get("clients") else "registered"
