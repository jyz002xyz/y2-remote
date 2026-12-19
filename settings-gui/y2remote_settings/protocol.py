"""Communication with the gateway's admin socket (one line of JSON per request and response; docs/SETTINGS.md, chapter 3).

Checks that the process at the other end is the same user (SO_PEERCRED). No GTK dependency.
"""

import json
import os
import socket
import struct

from . import BY
from .i18n import _

MAX_RESPONSE = 64 * 1024


class Unavailable(Exception):
    """Cannot connect to the admin socket (the gateway is not running)."""


class GatewayError(Exception):
    """The gateway returned an error. code is invalid, restart_required, busy, no_trial, not_writable, locked, etc."""

    def __init__(self, message, code="", response=None):
        super().__init__(message)
        self.code = code
        self.response = response or {}


def default_socket_path():
    """The default admin socket ($XDG_RUNTIME_DIR/y2-remote/admin.sock, or ~/.y2-remote/admin.sock if unset)."""
    d = os.environ.get("XDG_RUNTIME_DIR")
    if d:
        return os.path.join(d, "y2-remote", "admin.sock")
    return os.path.join(os.path.expanduser("~"), ".y2-remote", "admin.sock")


def peer_uid(sock):
    """The UID of the other end of the connection (SO_PEERCRED)."""
    creds = sock.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i"))
    _pid, uid, _gid = struct.unpack("3i", creds)
    return uid


def call(request, path=None, timeout=5.0):
    """Send a request (dict) and return the response (dict). Raises GatewayError if the response has an error."""
    path = path or default_socket_path()
    req = dict(request)
    req.setdefault("by", BY)
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.settimeout(timeout)
    try:
        try:
            s.connect(path)
        except OSError as e:
            raise Unavailable(_("Cannot connect to the admin socket {path} ({error})").format(
                path=path, error=e.strerror or e)) from e
        uid = peer_uid(s)
        if uid != os.getuid():
            raise GatewayError(_("The other end of the admin socket is not this user (UID {uid})").format(uid=uid))
        s.sendall(json.dumps(req, ensure_ascii=False).encode() + b"\n")
        buf = b""
        while not buf.endswith(b"\n"):
            chunk = s.recv(4096)
            if not chunk:
                break
            buf += chunk
            if len(buf) > MAX_RESPONSE:
                raise GatewayError(_("The response is too large"))
    finally:
        s.close()
    if not buf:
        raise GatewayError(_("No response from the gateway"))
    resp = json.loads(buf.decode())
    if resp.get("error"):
        raise GatewayError(resp["error"], resp.get("code", ""), resp)
    return resp
