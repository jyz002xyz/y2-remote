"""Tests for the setup guide without its window (guide.py). Commands are replaced; files are in a temporary directory."""

import fcntl
import json
import os
import stat
import sys
import tempfile
import unittest
from unittest import mock

GUI_DIR = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
sys.path.insert(0, GUI_DIR)

from y2remote_settings import guide, protocol  # noqa: E402
from y2remote_settings.guide import Guide, GuideError, Network, merge_conf, valid_name  # noqa: E402

NAME = "host1.tailnet-example.ts.net"
GOOD_TS = {"BackendState": "Running", "Self": {"DNSName": NAME + "."}, "CurrentTailnet": {"MagicDNSEnabled": True}, "CertDomains": [NAME]}
GOOD_SERVE = {"TCP": {"443": {"HTTPS": True}}, "Web": {NAME + ":443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:8443"}}}}}
LINE = "192.168.1.0/24 nm:3f0c1f0e-1111-2222-3333-444455556666"
NETWORKS = {"networks": [
    {"kind": "wifi", "name": '"home"', "interface": "wlan0", "address": "192.168.1.7", "line": LINE},
    {"kind": "wired", "interface": "eth0", "address": "10.0.0.7", "problem": "no router"}]}


class GuideTest(unittest.TestCase):
    def setUp(self):
        t = tempfile.TemporaryDirectory()
        self.addCleanup(t.cleanup)
        self.dir = t.name
        self.calls = []
        self.answers = {"tailscale status": (0, json.dumps(GOOD_TS), ""), "tailscale serve": (0, json.dumps(GOOD_SERVE), ""),
                        "gateway networks": (0, json.dumps(NETWORKS), ""), "systemctl is-enabled": (1, "", ""),
                        "gateway doctor": (0, json.dumps({"findings": [{"state": "ok", "text": "fine"}]}), "")}
        self.tried = None  # the settings that doctor was given
        self.g = Guide(os.path.join(self.dir, "none.sock"), self.run_fake, {
            "HOME": self.dir, "XDG_CONFIG_HOME": os.path.join(self.dir, "c"), "XDG_STATE_HOME": os.path.join(self.dir, "s"),
            "PATH": "/nonexistent", "XDG_SESSION_TYPE": "wayland", "XDG_CURRENT_DESKTOP": "ubuntu:GNOME"})
        self.g.network = Network("tailscale")

    def run_fake(self, argv, env=None, timeout=20):
        self.calls.append(argv)
        key = f"{os.path.basename(argv[0]).removeprefix('y2-remote-')} {argv[1]}"
        if key == "gateway doctor":
            with open(os.path.join(env["XDG_CONFIG_HOME"], "y2-remote", "gateway.conf"), encoding="utf-8") as f:
                self.tried = f.read()
        return self.answers.get(key, (0, "", ""))

    def put(self, path, text):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w", encoding="utf-8") as f:
            f.write(text)

    def files(self):
        return sorted(os.path.relpath(os.path.join(d, f), self.dir) for d, _s, fs in os.walk(self.dir) for f in fs)

    def failed(self):
        return [c for c in self.g.check() if c.state == "fail"]

    def test_valid_name(self):
        for good in (NAME, "a.b", "rd-1.example.net"):
            self.assertTrue(valid_name(good), good)
        for bad in ("", "host", "a..b", "-a.b", "a.b\n", "a.b c", "a.b;id", "A.b", "a." + "b" * 64, "b." * 127 + "b", "http://a.b", "a.b:8443", ".a.b"):
            self.assertFalse(valid_name(bad), bad)

    def test_merge_conf(self):
        self.assertEqual(merge_conf(None, [("a", "b")]), "a = b\n")
        old = "# rp-id = kept\nidle-timeout = 10m\nrp-id=old.example.net\n  allow-host = a\nallow-host = b\n\n"
        self.assertEqual(merge_conf(old, [("rp-id", "n.e")]), "# rp-id = kept\nidle-timeout = 10m\n\nrp-id = n.e\n")
        once = merge_conf(old, self.g.values())
        self.assertEqual(merge_conf(once, self.g.values()), once)

    def test_networks(self):
        nets = self.g.networks()
        self.assertEqual([(n.kind, n.line, n.problem) for n in nets],
                         [("tailscale", "", ""), ("wifi", LINE, ""), ("wired", "", "no router")])
        self.answers["tailscale status"] = (127, "", "")
        self.assertTrue(self.g.networks()[0].problem)
        self.answers["tailscale status"] = (1, "", "failed to connect to local tailscaled")
        self.assertIn("tailscaled", self.g.networks()[0].problem)

    def test_tailscale_ready(self):
        self.assertEqual(self.failed(), [])
        self.assertEqual(self.tried, f"ice-ip = tailscale\nrp-id = {NAME}\nallow-host = {NAME}\n")
        self.assertEqual(self.files(), [])  # looking changes nothing

    def test_tailscale_missing(self):
        def ts(**kw):
            return 0, json.dumps({**GOOD_TS, **kw}), ""
        for name, answer, want in (
                ("not there", (127, "", ""), "https://tailscale.com/download"),
                ("logged out", ts(BackendState="NeedsLogin"), "sudo tailscale up"),
                ("no MagicDNS", ts(CurrentTailnet={"MagicDNSEnabled": False}), "https://login.tailscale.com/admin/dns"),
                ("strange name", ts(Self={"DNSName": "x;id.example.net."}, CertDomains=["x;id.example.net"]), "https://login.tailscale.com/admin/dns"),
                ("no HTTPS", ts(CertDomains=None), "https://login.tailscale.com/admin/dns")):
            with self.subTest(name):
                self.answers["tailscale status"] = answer
                self.tried = None
                bad = self.failed()
                self.assertEqual(len(bad), 1)
                self.assertIn(want, [bad[0].link, *bad[0].run])
                self.assertIsNone(self.tried)

    def test_serve(self):
        other = {"Web": {NAME + ":443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:3000"}}}}}
        for name, serve, want in (
                ("nothing", {}, ["sudo tailscale serve --bg --https=443 http://127.0.0.1:8443"]),
                ("something else", other, ["tailscale serve status"]),
                ("plain TCP", {"TCP": {"443": {"TCPForward": "127.0.0.1:22"}}}, ["tailscale serve status"]),
                ("public", {**GOOD_SERVE, "AllowFunnel": {NAME + ":443": True}}, ["sudo tailscale funnel --https=443 off"])):
            with self.subTest(name):
                self.answers["tailscale serve"] = (0, json.dumps(serve), "")
                self.assertEqual([c.run for c in self.failed()], [want])

    def test_doctor(self):
        self.answers["gateway doctor"] = (1, json.dumps({"findings": [
            {"state": "note", "id": "port_in_use", "text": "used", "hints": ["x"]},
            {"state": "note", "text": "ufw", "run": ["sudo ufw"]}, {"state": "fail", "text": "name"}]}), "")
        self.assertEqual([c.text for c in self.failed()], ["used", "name"])
        self.answers["gateway doctor"] = (2, "", "unknown key")
        self.assertEqual([c.hints for c in self.failed()], [["unknown key"]])

    def test_screen(self):
        self.g.environ["XDG_SESSION_TYPE"] = "x11"
        self.assertEqual(len(self.failed()), 1)
        self.g.headless = True
        self.assertIn("setup-headless-session.sh --auto-resume", self.failed()[0].run[0])
        self.answers["systemctl is-enabled"] = (0, "enabled", "")
        self.assertEqual(self.failed(), [])

    def test_effects(self):
        """Every command for an administrator says what it changes and how to undo it."""
        self.g.headless = True
        shown = [self.failed()[0].run[0], "sudo ufw allow from 192.168.1.0/24 to 192.168.1.7 port 8443 proto tcp", "loginctl enable-linger"]
        for ts, serve in ((GOOD_TS | {"BackendState": "NeedsLogin"}, {}), (GOOD_TS, {}), (GOOD_TS, GOOD_SERVE | {"AllowFunnel": {NAME + ":443": True}})):
            self.answers["tailscale status"], self.answers["tailscale serve"] = (0, json.dumps(ts), ""), (0, json.dumps(serve), "")
            shown.append(self.failed()[0].run[0])
        self.assertEqual(len(set(shown)), 6)
        for command in shown:
            with self.subTest(command):
                changes, undo = guide.effect(command)
                self.assertTrue(changes)
                self.assertNotEqual(undo, command)
        user = shown[0].rsplit(" ", 1)[1]
        self.assertEqual(guide.effect(shown[0])[1], f"sudo bash {guide.HEADLESS_UNDO} {user}")
        self.assertEqual(guide.effect(shown[1])[1], "sudo ufw delete allow from 192.168.1.0/24 to 192.168.1.7 port 8443 proto tcp")
        self.assertIsNone(guide.effect("tailscale serve status"))
        source = os.path.join(GUI_DIR, "..", "contrib", "system")
        for path in (guide.HEADLESS_SETUP, guide.HEADLESS_UNDO):
            self.assertTrue(os.path.exists(os.path.join(source, os.path.basename(path))), path)

    def test_go_on_later(self):
        self.assertIsNone(self.g.saved())
        nets = self.g.networks()
        self.g.network, self.g.name, self.g.away, self.g.headless = nets[1], "host1.example.net", True, True
        self.g.save()
        self.assertEqual(self.files(), ["s/y2-remote/guide.json"])
        self.assertEqual(stat.S_IMODE(os.stat(self.g.answers).st_mode), 0o600)
        later = Guide(self.g.socket_path, self.run_fake, self.g.environ)
        self.assertTrue(later.resume(nets))
        self.assertEqual((later.network, later.name, later.away, later.headless), (nets[1], "host1.example.net", True, True))
        # In another network, only the other answers are taken over
        later = Guide(self.g.socket_path, self.run_fake, self.g.environ)
        self.assertFalse(later.resume(nets[:1]))
        self.assertEqual((later.network, later.name, later.away), (None, "", True))
        self.assertFalse(later.resume([Network("wifi", line=LINE, problem="no router")]))
        with open(self.g.answers, encoding="utf-8") as f:
            good = json.load(f)
        for bad in ("", "{", "null", "[]", "3", json.dumps({**good, "name": "a.b\nweb = /tmp"}), json.dumps({**good, "away": "yes"}),
                    json.dumps({**good, "network": "tailscale"}), json.dumps({**good, "network": [1, 2]}), json.dumps({**good, "headless": 1})):
            with self.subTest(bad):
                self.put(self.g.answers, bad)
                self.assertIsNone(self.g.saved())
                self.assertFalse(self.g.resume(nets))
        self.g.save()
        with mock.patch.object(protocol, "call", return_value={"status": {"network": LINE}}):
            self.g.start()
            self.answers["gateway enroll"] = (1, "", "no answer")
            with self.assertRaises(GuideError):
                self.g.enroll()
            self.g.start()  # trying again: the answers are still known
            self.answers["gateway enroll"] = (0, "{}", "")
            self.g.enroll()
        self.assertEqual(self.files(), [])  # the setup is done
        self.g.forget()  # nothing to remove: no error

    def test_trouble(self):
        self.put(self.g.conf, "web = /x\n")
        self.answers["gateway doctor"] = (1, json.dumps({"findings": [{"state": "fail", "id": "port_in_use", "text": "used", "hints": ["x"]}]}), "")
        self.assertEqual([(c.state, c.text, c.hints) for c in self.g.trouble()], [("fail", "used", ["x"])])
        self.assertEqual(self.tried, "web = /x\n")  # the settings in use, not planned ones
        self.answers["gateway doctor"] = (2, "", "unknown key")
        self.assertEqual([c.hints for c in self.g.trouble()], [["unknown key"]])

    def test_own_domain(self):
        self.g.network, self.g.name = Network("wifi", line=LINE), "host1.example.net"
        self.assertEqual(self.failed(), [])
        self.assertEqual(self.tried, f"listen = network:8443\nallow-network = {LINE}\nrp-id = host1.example.net\nallow-host = host1.example.net\n")
        self.assertEqual(self.g.url(), "https://host1.example.net:8443/")
        self.g.name = "host1.example.net\nweb = /tmp"
        with self.assertRaises(GuideError):
            self.g.plan()

    def test_write(self):
        self.g.name = NAME
        plan = self.g.plan()
        self.assertEqual(self.files(), [])
        self.g.write(plan)
        for p in (self.g.conf, self.g.dropin):
            self.assertEqual(stat.S_IMODE(os.stat(p).st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(os.stat(os.path.dirname(self.g.conf)).st_mode), 0o700)
        self.assertEqual(guide.read_file(self.g.dropin), "[Service]\nExecCondition=\n")
        self.assertEqual(self.g.plan(), [])  # again: nothing to do

        # Other settings stay, and the file that was there is kept
        self.put(self.g.conf, "idle-timeout = 10m\nrp-id = old.example.net\n")
        os.chmod(self.g.conf, 0o644)
        self.g.headless = True
        self.g.write(self.g.plan())
        self.assertTrue(guide.read_file(self.g.conf).startswith("idle-timeout = 10m\n\nice-ip"))
        self.assertFalse(os.path.exists(self.g.dropin))
        kept = [f for f in self.files() if f.endswith(".old")]
        self.assertEqual(len(kept), 2)
        self.assertIn("rp-id = old.example.net", guide.read_file(os.path.join(self.dir, [f for f in kept if "gateway.conf" in f][0])))
        self.assertEqual(stat.S_IMODE(os.stat(self.g.conf).st_mode), 0o600)

    def test_write_refused(self):
        self.g.name = NAME
        plan = self.g.plan()
        self.put(self.g.conf, "web = /x\n")  # changed after it was shown
        with self.assertRaises(GuideError):
            self.g.write(plan)
        self.assertEqual(self.files(), ["c/y2-remote/gateway.conf"])
        plan = self.g.plan()
        with mock.patch.object(protocol, "call", return_value={"status": {}}), self.assertRaises(GuideError):
            self.g.write(plan)  # a gateway is running
        self.assertEqual(guide.read_file(self.g.conf), "web = /x\n")
        os.unlink(self.g.conf)
        os.symlink("/dev/null", self.g.conf)
        with self.assertRaises(GuideError):
            self.g.plan()

    def test_start(self):
        with mock.patch.object(protocol, "call", return_value={"status": {}}):
            self.g.start()
        self.assertEqual(self.calls, [["systemctl", "--user", "daemon-reload"],
                                      ["systemctl", "--user", "enable", "--now", "y2-remote-gateway.service", "y2-remote-helper.service"]])
        with self.assertRaises(GuideError):  # it never answers
            self.g.start(wait=0)
        self.answers["systemctl --user"] = (1, "", "no such unit")
        with self.assertRaisesRegex(GuideError, "no such unit"):
            self.g.start()

    def test_unconfirmed_change(self):
        """A change that waits to be confirmed would undo what the guide writes, so it has to be settled first."""
        self.g.name = NAME
        plan = self.g.plan()
        self.put(self.g.pending, json.dumps({"file": self.g.conf, "phase": "trial"}))
        self.assertEqual([c.run for c in self.failed()], [["y2-remotectl recover"]])
        with self.assertRaises(GuideError):
            self.g.write(plan)
        self.assertEqual(self.files(), ["s/y2-remote/settings-pending.json"])
        for other in (json.dumps({"file": "/elsewhere/gateway.conf"}), "{", "[]", "{}"):  # the gateway ignores these
            self.put(self.g.pending, other)
            self.assertEqual(self.failed(), [])
        self.g.write(plan)

    def test_started_with_other_settings(self):
        """The gateway must run with what was shown; otherwise it is stopped, and no code is made."""
        self.g.network, self.g.name = Network("wifi", line=LINE), "host1.example.net"
        good = {k: {"key": k, "value": v, "source": "file"} for k, v in self.g.values() if k != "allow-network"}
        good["ice-ip"] = {"key": "ice-ip", "value": "", "source": "default"}
        good["allow-host"]["value"] = "other.example.net,host1.example.net"  # with the one in /etc

        def start(items=good, **status):
            with mock.patch.object(protocol, "call", return_value={"items": list(items.values()), "status": {"network": LINE, **status}}):
                self.g.start()
        start()
        for name, items, status in (
                ("listen", {**good, "listen": {"key": "listen", "value": "127.0.0.1:8443", "source": "default"}}, {}),
                ("rp-id", {**good, "rp-id": {"key": "rp-id", "value": "old.example.net", "source": "file"}}, {}),
                ("allow-host", {**good, "allow-host": {"key": "allow-host", "value": "xhost1.example.net", "source": "file"}}, {}),
                ("ice-ip", {**good, "ice-ip": {"key": "ice-ip", "value": "192.0.2.1", "source": "admin"}}, {}),
                ("allow-network", good, {"network": "10.0.0.0/8 if:eth0"}),
                ("also-listen", good, {"tailnet_state": "up"})):
            with self.subTest(name):
                self.g.save()
                with self.assertRaisesRegex(GuideError, f": {name}$"):
                    start(items, **status)
                self.assertEqual(self.calls[-1], ["systemctl", "--user", "disable", "--now", *guide.SERVICES])
                self.assertTrue(os.path.exists(self.g.answers))

    def test_funnel(self):
        """Funnel is found wherever Tailscale keeps it, and nothing that cannot be understood counts as good."""
        at, web = NAME + ":8443", {NAME + ":8443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:8443"}}}}
        off = ["sudo tailscale funnel --https=8443 off"]
        for name, more, want in (
                ("another port", {"Web": {**GOOD_SERVE["Web"], **web}, "AllowFunnel": {at: True}}, off),
                ("in a terminal", {"Foreground": {"id1": {"Web": web, "AllowFunnel": {at: True}}}}, off),
                ("plain TCP", {"AllowFunnel": {NAME + ":10000": True}}, ["sudo tailscale funnel --https=10000 off"]),
                ("strange port", {"Web": {**GOOD_SERVE["Web"], NAME + ":1;id": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:3000"}}}},
                                  "AllowFunnel": {NAME + ":1;id": True}}, []),
                ("strange value", {"AllowFunnel": [at]}, [])):
            with self.subTest(name):
                self.answers["tailscale serve"] = (0, json.dumps({**GOOD_SERVE, **more}), "")
                self.assertEqual([c.run for c in self.failed()], [want])
        page = {NAME + ":10000": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:3000"}}}}
        unrelated = {**GOOD_SERVE, "Web": {**GOOD_SERVE["Web"], **page}, "AllowFunnel": {NAME + ":10000": True, NAME + ":443": False}}
        self.answers["tailscale serve"] = (0, json.dumps(unrelated), "")
        self.assertEqual(self.failed(), [])
        for strange in ("[]", "3", "null", '{"Web": 1}', '{"Web": {"%s:443": []}}' % NAME, ""):
            with self.subTest(strange):
                self.answers["tailscale serve"] = (0, strange, "")
                self.assertEqual(len(self.failed()), 1)

    def test_funnel_turned_on_later(self):
        self.g.name = NAME
        plan = self.g.plan()
        self.answers["tailscale serve"] = (0, json.dumps({**GOOD_SERVE, "AllowFunnel": {NAME + ":443": True}}), "")
        with self.assertRaises(GuideError):
            self.g.write(plan)
        self.assertEqual(self.files(), [])
        with mock.patch.object(protocol, "call", return_value={"status": {}}), self.assertRaises(GuideError):
            self.g.enroll()
        self.assertFalse(any("enroll" in c for c in self.calls))
        self.g.network = Network("wifi", line=LINE)  # nothing of Tailscale is needed
        self.g.write(plan)

    def test_running(self):
        """The lock of the gateway counts too: its admin socket may be somewhere else."""
        self.g.name = NAME
        plan = self.g.plan()
        self.put(self.g.lock, "")
        self.assertFalse(self.g.running())
        with open(self.g.lock, "rb") as f:
            fcntl.flock(f, fcntl.LOCK_SH)
            self.assertTrue(self.g.running())
            with self.assertRaises(GuideError):
                self.g.write(plan)
        self.assertFalse(self.g.running())

    def test_hidden_text(self):
        """Lines end where the gateway ends them, and a file that a window cannot show in full is not changed."""
        self.assertEqual(merge_conf("web = /x\r\nrp-id = a.b\r\n", [("rp-id", "n.e")]), "web = /x\n\nrp-id = n.e\n")
        self.assertEqual(merge_conf("# a\u2028rp-id = b\n", [("rp-id", "n.e")]), "# a\u2028rp-id = b\n\nrp-id = n.e\n")
        self.g.name = NAME
        self.put(self.g.conf, "# caf\u00e9 \u65e5\u672c\tx\nidle-timeout = 10m\n")
        self.g.plan()
        for c in "\x0b\x0c\r\x1c\x85\u2028\u2029\u202e\u200b\x00":
            with self.subTest(repr(c)):
                with open(self.g.conf, "w", encoding="utf-8", newline="") as f:
                    f.write(f"# a{c}rp-id = b\n")
                with self.assertRaises(GuideError):
                    self.g.plan()

    def test_copies_are_kept(self):
        self.g.name = NAME
        with mock.patch.object(guide.time, "strftime", return_value=".now"):
            for n in range(3):
                self.put(self.g.conf, f"# {n}\n")
                self.g.write(self.g.plan())
        kept = [guide.read_file(self.g.conf + s) for s in (".now.old", ".now-2.old", ".now-3.old")]
        self.assertEqual(kept, ["# 0\n", "# 1\n", "# 2\n"])

    def test_doctor_did_not_finish(self):
        for answer in ((2, json.dumps({"findings": [{"state": "ok", "text": "fine"}]}), "stopped"), (0, '{"findings": []}', "stopped")):
            self.answers["gateway doctor"] = answer
            self.put(self.g.conf, "")
            self.assertEqual([c.hints for c in self.failed()], [["stopped"]])
            self.assertEqual([(c.state, c.hints) for c in self.g.trouble()], [("fail", ["stopped"])])

    def test_devices(self):
        self.answers["gateway enroll"] = (0, json.dumps({"urls": ["https://x/enroll#token=t"], "expires": 4e9, "qr": ["1"]}), "")
        status = {"clients": 0, "passkeys": 0}
        with mock.patch.object(protocol, "call", return_value={"status": status}):
            e = self.g.enroll()
            self.assertIn("--first", self.calls[-1])  # the gateway decides whether it is the first one
            self.assertNotIn("--admin", self.calls[-1])
            self.assertEqual(self.g.progress(e), "waiting")
            self.assertEqual(self.g.progress({**e, "expires": 1}), "expired")
            status["passkeys"] = 1
            self.assertEqual(self.g.progress({**e, "expires": 1}), "registered")
            status["clients"] = 1
            self.assertEqual(self.g.progress(e), "connected")
            e = self.g.enroll()
            self.assertEqual(self.g.progress(e), "waiting")  # another device that is connected does not count
        self.put(os.path.join(self.g.credentials, NAME + ".json"), json.dumps({"credentials": [{}]}))
        self.g.name = "other.example.net"
        self.assertEqual(self.g.other_passkeys(), [NAME])
        self.g.name = NAME
        self.assertEqual(self.g.other_passkeys(), [])


if __name__ == "__main__":
    unittest.main()
