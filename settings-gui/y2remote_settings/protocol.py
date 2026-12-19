"""ゲートウェイの管理用ソケットとの通信（1 行の JSON の要求と応答。docs/SETTINGS.md の 3 章）。

接続した相手のプロセスが自分と同じ利用者か（SO_PEERCRED）を確かめる。GTK には依存しない。
"""

import json
import os
import socket
import struct

from . import BY

MAX_RESPONSE = 64 * 1024


class Unavailable(Exception):
    """管理用ソケットに接続できない（ゲートウェイが動いていない）。"""


class GatewayError(Exception):
    """ゲートウェイが誤りを返した。code は invalid・restart_required・busy・no_trial・not_writable・locked など。"""

    def __init__(self, message, code="", response=None):
        super().__init__(message)
        self.code = code
        self.response = response or {}


def default_socket_path():
    """既定の管理用ソケット（$XDG_RUNTIME_DIR/y2-remote/admin.sock、未設定なら ~/.y2-remote/admin.sock）。"""
    d = os.environ.get("XDG_RUNTIME_DIR")
    if d:
        return os.path.join(d, "y2-remote", "admin.sock")
    return os.path.join(os.path.expanduser("~"), ".y2-remote", "admin.sock")


def peer_uid(sock):
    """接続の相手の UID（SO_PEERCRED）。"""
    creds = sock.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i"))
    _pid, uid, _gid = struct.unpack("3i", creds)
    return uid


def call(request, path=None, timeout=5.0):
    """要求（dict）を送り、応答（dict）を返す。応答に error があれば GatewayError を投げる。"""
    path = path or default_socket_path()
    req = dict(request)
    req.setdefault("by", BY)
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.settimeout(timeout)
    try:
        try:
            s.connect(path)
        except OSError as e:
            raise Unavailable(f"管理用ソケット {path} に接続できません（{e.strerror or e}）") from e
        uid = peer_uid(s)
        if uid != os.getuid():
            raise GatewayError(f"管理用ソケットの相手が自分ではありません（UID {uid}）")
        s.sendall(json.dumps(req, ensure_ascii=False).encode() + b"\n")
        buf = b""
        while not buf.endswith(b"\n"):
            chunk = s.recv(4096)
            if not chunk:
                break
            buf += chunk
            if len(buf) > MAX_RESPONSE:
                raise GatewayError("応答が大きすぎます")
    finally:
        s.close()
    if not buf:
        raise GatewayError("ゲートウェイから応答がありません")
    resp = json.loads(buf.decode())
    if resp.get("error"):
        raise GatewayError(resp["error"], resp.get("code", ""), resp)
    return resp
