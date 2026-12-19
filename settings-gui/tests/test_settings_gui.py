"""y2-remote-settings の GTK に依存しない部分（protocol・model）の試験。

本物のソケットで話す試験は、Python で作った模擬の管理用ソケットを使う（ゲートウェイは起動しない）。
"""

import json
import os
import socket
import sys
import tempfile
import threading
import time
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))

from y2remote_settings import protocol  # noqa: E402
from y2remote_settings.model import (  # noqa: E402
    Item, SettingsModel, describe_last, local_check, parse_duration, restart_outcome)

ITEMS = [
    {"key": "listen", "kind": "server", "type": "addr", "value": "127.0.0.1:8443", "default": "127.0.0.1:8443",
     "source": "default", "restart": True, "locked": False, "label": "待ち受け"},
    {"key": "ice-port", "kind": "server", "type": "port", "value": "8444", "default": "8444",
     "source": "user", "restart": True, "locked": False, "label": "ICE のポート"},
    {"key": "idle-timeout", "kind": "server", "type": "duration", "value": "30m0s", "default": "30m0s",
     "source": "default", "restart": False, "locked": True, "label": "無操作"},
    {"key": "client-text-method", "kind": "client", "type": "enum", "value": "ibus", "default": "ibus",
     "source": "default", "restart": False, "locked": False, "label": "入れ方", "choices": ["ibus", "clipboard"]},
]


class FakeGateway:
    """模擬の管理用ソケット。受け取った要求を覚え、handler の応答を返す。"""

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


class ProtocolTest(unittest.TestCase):
    def test_roundtrip_and_by(self):
        gw = FakeGateway(lambda req: {"items": ITEMS} if req["cmd"] == "config_get" else {"error": "x", "code": "invalid"})
        try:
            resp = protocol.call({"cmd": "config_get"}, gw.path)
            self.assertEqual(len(resp["items"]), 4)
            self.assertEqual(gw.requests[0]["by"], "y2-remote-settings")
            with self.assertRaises(protocol.GatewayError) as cm:
                protocol.call({"cmd": "bad"}, gw.path)
            self.assertEqual(cm.exception.code, "invalid")
        finally:
            gw.close()

    def test_unavailable(self):
        with self.assertRaises(protocol.Unavailable):
            protocol.call({"cmd": "status"}, "/nonexistent/admin.sock")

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


class ModelTest(unittest.TestCase):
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
        self.m.set_edit("client-text-method", "ibus")  # 今と同じ値は変更にしない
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
        errs = self.m.local_errors()
        self.assertIn("1024", errs["ice-port"])
        self.assertIn("IP:ポート", errs["listen"])

    def test_subtitle(self):
        it = self.m.items["idle-timeout"]
        self.assertIn("コマンドライン", it.subtitle())
        self.assertIn("変えると再起動", self.m.items["listen"].subtitle())
        self.assertIn("利用者の設定", self.m.items["ice-port"].subtitle())


class HelpersTest(unittest.TestCase):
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

    def test_restart_outcome(self):
        now = time.time()
        self.assertEqual(restart_outcome({"trial": {"phase": "trial"}}, 0, now), "trial")
        self.assertIsNone(restart_outcome({"trial": {"phase": "applying"}}, 0, now))
        at = time.strftime("%Y-%m-%dT%H:%M:%S+00:00", time.gmtime(now + 1))
        self.assertEqual(restart_outcome({"last": {"result": "reverted", "reason": "start_failed", "at": at}}, 0, now), "reverted")
        old = time.strftime("%Y-%m-%dT%H:%M:%S+00:00", time.gmtime(now - 3600))
        self.assertIsNone(restart_outcome({"last": {"result": "reverted", "at": old}}, 0, now))
        self.assertIsNone(restart_outcome(None, 0, now))

    def test_describe_last(self):
        self.assertEqual(describe_last({"result": "confirmed"}), "確定しました")
        self.assertIn("起動できなかった", describe_last({"result": "reverted", "reason": "start_failed", "error": "x"}))
        self.assertEqual(describe_last(None), "")


if __name__ == "__main__":
    unittest.main()
