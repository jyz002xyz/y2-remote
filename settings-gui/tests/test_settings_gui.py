"""Tests for the parts of y2-remote-settings that do not depend on GTK (protocol, model).

Tests that talk over a real socket use a mock admin socket written in Python (no gateway is started).
Tests that check displayed text run in English and in Japanese (the expected Japanese comes from po/ja.po).
"""

import json
import os
import socket
import sys
import tempfile
import threading
import time
import unittest

GUI_DIR = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
sys.path.insert(0, GUI_DIR)

from y2remote_settings import i18n, pofile, protocol  # noqa: E402
from y2remote_settings.model import (  # noqa: E402
    Item, SettingsModel, describe_last, local_check, parse_duration, restart_outcome, revert_failed)

ITEMS = [
    {"key": "listen", "kind": "server", "type": "addr", "value": "127.0.0.1:8443", "default": "127.0.0.1:8443",
     "source": "default", "restart": True, "locked": False, "label": "Listen"},
    {"key": "ice-port", "kind": "server", "type": "port", "value": "8444", "default": "8444",
     "source": "user", "restart": True, "locked": False, "label": "ICE port"},
    {"key": "idle-timeout", "kind": "server", "type": "duration", "value": "30m0s", "default": "30m0s",
     "source": "default", "restart": False, "locked": True, "label": "Idle"},
    {"key": "client-text-method", "kind": "client", "type": "enum", "value": "ibus", "default": "ibus",
     "source": "default", "restart": False, "locked": False, "label": "Text method", "choices": ["ibus", "clipboard"]},
    {"key": "future-item", "kind": "server", "type": "string", "value": "x", "default": "x",
     "source": "default", "restart": False, "locked": False, "label": "Label from the gateway"},
]


def load_ja():
    """msgid -> msgstr of po/ja.po (singular entries without context)."""
    with open(os.path.join(GUI_DIR, "po", "ja.po"), encoding="utf-8") as f:
        return {e.msgid: e.msgstr[0] for e in pofile.parse(f.read()) if e.msgctxt is None and e.msgid}


JA = load_ja()


def expected(lang, english):
    """The text expected for an English source string in a language ("en" or "ja")."""
    return JA[english] if lang == "ja" else english


class BothLanguages(unittest.TestCase):
    """Base for tests that loop over the languages with "for lang in self.each_language()"."""

    LANGS = ("en", "ja")
    lang = None

    def tearDown(self):
        self.lang = None
        i18n.set_language()  # back to the environment's language

    def each_language(self):
        for lang in self.LANGS:
            self.assertEqual(i18n.set_language([lang]), lang)
            self.lang = lang
            yield lang
        self.lang = None

    def _formatMessage(self, msg, standardMsg):
        # Name the language in assertion failures
        text = super()._formatMessage(msg, standardMsg)
        return f"[lang={self.lang}] {text}" if self.lang else text


class FakeGateway:
    """Mock admin socket. Remembers the requests it receives and answers with handler's responses."""

    def __init__(self, handler):
        self.dir = tempfile.mkdtemp()
        self.path = os.path.join(self.dir, "admin.sock")
        self.handler = handler
        self.requests = []
        self.srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.srv.bind(self.path)
        self.srv.listen()
        self.thread = threading.Thread(target=self.serve, daemon=True)
        self.thread.start()

    def serve(self):
        while True:
            try:
                c, _ = self.srv.accept()
            except OSError:
                return
            with c:
                buf = b""
                while not buf.endswith(b"\n"):
                    chunk = c.recv(4096)
                    if not chunk:
                        break
                    buf += chunk
                req = json.loads(buf)
                self.requests.append(req)
                c.sendall(json.dumps(self.handler(req)).encode() + b"\n")

    def close(self):
        self.srv.close()
        os.unlink(self.path)
        os.rmdir(self.dir)


class ProtocolTest(BothLanguages):
    def test_roundtrip_and_by(self):
        gw = FakeGateway(lambda req: {"items": ITEMS} if req["cmd"] == "config_get" else {"error": "x", "code": "invalid"})
        try:
            resp = protocol.call({"cmd": "config_get"}, gw.path)
            self.assertEqual(len(resp["items"]), len(ITEMS))
            self.assertEqual(gw.requests[0]["by"], "y2-remote-settings")
            with self.assertRaises(protocol.GatewayError) as cm:
                protocol.call({"cmd": "bad"}, gw.path)
            self.assertEqual(cm.exception.code, "invalid")
        finally:
            gw.close()

    def test_unavailable(self):
        for lang in self.each_language():
            with self.assertRaises(protocol.Unavailable) as cm:
                protocol.call({"cmd": "status"}, "/nonexistent/admin.sock")
            msg = str(cm.exception)
            self.assertIn("/nonexistent/admin.sock", msg)
            prefix = expected(lang, "Cannot connect to the admin socket {path} ({error})").split("{path}")[0]
            self.assertTrue(msg.startswith(prefix), msg)

    def test_peer_uid_is_self(self):
        a, b = socket.socketpair(socket.AF_UNIX)
        try:
            self.assertEqual(protocol.peer_uid(a), os.getuid())
        finally:
            a.close()
            b.close()

    def test_default_socket_path(self):
        old = os.environ.get("XDG_RUNTIME_DIR")
        os.environ["XDG_RUNTIME_DIR"] = "/run/user/1234"
        try:
            self.assertEqual(protocol.default_socket_path(), "/run/user/1234/y2-remote/admin.sock")
        finally:
            if old is None:
                del os.environ["XDG_RUNTIME_DIR"]
            else:
                os.environ["XDG_RUNTIME_DIR"] = old


class ModelTest(BothLanguages):
    def setUp(self):
        self.sent = []

        def call(req):
            self.sent.append(req)
            if req["cmd"] == "config_get":
                return {"items": ITEMS}
            if req["cmd"] == "status":
                return {"status": {"pid": 1, "clients": 2, "writable": True}}
            if req["cmd"] == "config_validate":
                return {"result": {"ok": True, "restart": True, "changes": [{"key": "ice-port", "old": "8444", "new": "18444"}]}}
            if req["cmd"] == "config_set":
                return {"result": {"ok": True, "restart": req["restart_ok"], "applied": True}}
            return {}

        self.m = SettingsModel(call=call)
        self.m.load()

    def test_edits_and_changes(self):
        self.m.set_edit("ice-port", "18444")
        self.m.set_edit("client-text-method", "ibus")  # the current value is not a change
        self.m.reset_edit("listen")
        self.assertEqual(self.m.changes(), [{"key": "listen", "reset": True}, {"key": "ice-port", "value": "18444"}])
        self.m.set_edit("ice-port", "8444")
        self.assertEqual(self.m.changes(), [{"key": "listen", "reset": True}])
        self.m.discard()
        self.assertEqual(self.m.changes(), [])

    def test_validate_and_apply(self):
        self.m.set_edit("ice-port", "18444")
        res = self.m.validate()
        self.assertTrue(res["restart"])
        self.assertEqual(self.sent[-1]["changes"], [{"key": "ice-port", "value": "18444"}])
        res = self.m.apply(True)
        self.assertTrue(self.sent[-1]["restart_ok"])
        self.assertEqual(self.m.changes(), [])

    def test_local_errors(self):
        self.m.set_edit("ice-port", "80")
        self.m.set_edit("listen", "127.0.0.1")
        for lang in self.each_language():
            errs = self.m.local_errors()
            self.assertEqual(errs["ice-port"], expected(lang, "Ports below 1024 cannot be used"))
            self.assertEqual(errs["listen"], expected(lang, 'Use the form "IP:port"'))

    def test_subtitle(self):
        for lang in self.each_language():
            sep = ", " if lang == "en" else i18n.pgettext("list separator", ", ")
            self.assertEqual(self.m.items["idle-timeout"].subtitle(), sep.join([
                expected(lang, "Default"), expected(lang, "Cannot be changed because it is set on the command line")]))
            self.assertEqual(self.m.items["listen"].subtitle(),
                             sep.join([expected(lang, "Default"), expected(lang, "Restarts when changed")]))
            self.assertEqual(self.m.items["ice-port"].subtitle(),
                             sep.join([expected(lang, "User settings"), expected(lang, "Restarts when changed")]))
        self.assertNotEqual(sep, ", ")  # the Japanese catalog has its own separator

    def test_labels(self):
        for lang in self.each_language():
            self.assertEqual(self.m.items["ice-port"].display_label(), expected(lang, "ICE port"))
            self.assertEqual(self.m.items["listen"].display_label(), expected(lang, "Listen address (IP:port)"))
            # A key the GUI does not know uses the gateway's label
            self.assertEqual(self.m.items["future-item"].display_label(), "Label from the gateway")
            self.assertEqual(self.m.items["client-text-method"].choice_labels(),
                             [expected(lang, "IBus"), expected(lang, "Clipboard")])
        self.assertEqual(self.m.items["client-text-method"].choices, ["ibus", "clipboard"])  # values are unchanged


class HelpersTest(BothLanguages):
    def test_parse_duration(self):
        self.assertEqual(parse_duration("0"), 0)
        self.assertEqual(parse_duration("30m"), 1800)
        self.assertEqual(parse_duration("1m30s"), 90)
        self.assertEqual(parse_duration("1.5h"), 5400)
        for bad in ("", "30", "m", "1 m", "-1s"):
            with self.assertRaises(ValueError):
                parse_duration(bad)

    def test_local_check(self):
        enum = Item.from_dict(ITEMS[3])
        self.assertIsNone(local_check(enum, "clipboard"))
        self.assertIsNotNone(local_check(enum, "x"))
        dur = Item.from_dict(ITEMS[2])
        self.assertIsNone(local_check(dur, "10m"))
        self.assertIsNotNone(local_check(dur, "10"))

    def test_local_check_clipboard(self):
        kinds = Item.from_dict({"key": "clipboard-to-host", "kind": "server", "type": "kinds", "value": "text,image,file"})
        for ok in ("none", "text", "file, text", "text,image,file"):
            self.assertIsNone(local_check(kinds, ok), ok)
        for bad in ("", "html", "text,text", "none,text", "text,"):
            self.assertIsNotNone(local_check(kinds, bad), bad)
        size = Item.from_dict({"key": "clipboard-max-text", "kind": "server", "type": "size", "value": "1MiB",
                               "min": "1KiB", "max": "16MiB"})
        for ok in ("1KiB", "16MiB", "1048576", "2048B"):
            self.assertIsNone(local_check(size, ok), ok)
        for bad in ("1023", "17MiB", "1.5MiB", "1 MiB", "1MB", ""):
            self.assertIsNotNone(local_check(size, bad), bad)
        rate = Item.from_dict({"key": "clipboard-rate", "kind": "server", "type": "rate", "value": "8MiB/s",
                               "min": "256KiB/s", "max": "100MiB/s"})
        for ok in ("8MiB/s", "8MiB", "256KiB/s"):
            self.assertIsNone(local_check(rate, ok), ok)
        for bad in ("255KiB/s", "101MiB/s", "fast"):
            self.assertIsNotNone(local_check(rate, bad), bad)
        count = Item.from_dict({"key": "clipboard-max-files", "kind": "server", "type": "int", "value": "20",
                                "min": "1", "max": "100"})
        self.assertIsNone(local_check(count, "100"))
        for bad in ("0", "101", "x", "-1"):
            self.assertIsNotNone(local_check(count, bad), bad)
        for lang in self.each_language():
            self.assertEqual(local_check(count, "0"),
                             expected(lang, "Enter a value from {min} to {max}").format(min="1", max="100"))
            self.assertEqual(Item.from_dict({"key": "clipboard-rate", "kind": "server", "type": "rate"}).display_label(),
                             expected(lang, "Transfer rate"))

    def test_restart_outcome(self):
        now = time.time()
        self.assertEqual(restart_outcome({"trial": {"phase": "trial"}}, 0, now), "trial")
        self.assertIsNone(restart_outcome({"trial": {"phase": "applying"}}, 0, now))
        at = time.strftime("%Y-%m-%dT%H:%M:%S+00:00", time.gmtime(now + 1))
        self.assertEqual(restart_outcome({"last": {"result": "reverted", "reason": "start_failed", "at": at}}, 0, now), "reverted")
        old = time.strftime("%Y-%m-%dT%H:%M:%S+00:00", time.gmtime(now - 3600))
        self.assertIsNone(restart_outcome({"last": {"result": "reverted", "at": old}}, 0, now))
        self.assertIsNone(restart_outcome(None, 0, now))

    def test_revert_failed(self):
        self.assertTrue(revert_failed({"trial": {"phase": "trial", "remaining_ms": 0, "revert_failed": True}}))
        # While there is time left, the usual countdown is shown
        self.assertFalse(revert_failed({"trial": {"phase": "trial", "remaining_ms": 5000, "revert_failed": True}}))
        # A gateway that does not send the field
        self.assertFalse(revert_failed({"trial": {"phase": "trial", "remaining_ms": 0}}))
        self.assertFalse(revert_failed({}))
        self.assertFalse(revert_failed(None))

    def test_local_check_messages(self):
        enum = Item.from_dict(ITEMS[3])
        dur = Item.from_dict(ITEMS[2])
        for lang in self.each_language():
            sep = i18n.pgettext("list separator", ", ")
            self.assertEqual(local_check(enum, "x"),
                             expected(lang, "Choose one of: {choices}").format(choices=sep.join(["ibus", "clipboard"])))
            self.assertEqual(local_check(dur, "10"),
                             expected(lang, "Invalid duration (e.g. 30m, 90s): {value}").format(value="'10'"))

    def test_describe_last(self):
        for lang in self.each_language():
            self.assertEqual(describe_last({"result": "confirmed"}), expected(lang, "Confirmed"))
            reason = expected(lang, "Could not start with the new settings, so the previous settings were restored")
            self.assertEqual(describe_last({"result": "reverted", "reason": "start_failed", "error": "x"}),
                             expected(lang, "{message} ({error})").format(message=reason, error="x"))
            self.assertEqual(describe_last({"result": "reverted", "reason": "unknown"}), expected(lang, "Reverted"))
            self.assertEqual(describe_last({"result": "edited", "reason": "timeout"}),
                             expected(lang, "Not reverted, because the settings file was edited after the change"))
            self.assertEqual(describe_last(None), "")


if __name__ == "__main__":
    unittest.main()
