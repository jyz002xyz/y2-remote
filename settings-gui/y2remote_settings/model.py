"""設定の項目と、編集中の値（GTK に依存しない。ヘッドレスで試験する）。

画面（app）はここを通して、管理用ソケットの config_get・config_validate・config_set・status を使う。
値の最終的な検証はゲートウェイが行う（ここの検証は、入力中にすぐ知らせるための簡単なもの）。
"""

import re
from dataclasses import dataclass, field

from . import protocol

# 画面のページ（docs/SETTINGS.md の 7 章）と、その項目
PAGES = [
    ("connection", "接続", "network-wired-symbolic", ["listen", "ice-ip", "ice-port", "allow-host"]),
    ("auth", "認証と証明書", "dialog-password-symbolic", ["rp-id", "rp-name", "tls-cert", "tls-key"]),
    ("session", "セッション", "preferences-system-time-symbolic", ["idle-timeout", "idle-warn", "host-layout"]),
    ("client", "端末の既定値", "computer-symbolic", ["client-low-latency", "client-cursor-local", "client-hud-details", "client-text-method"]),
]

SOURCE_LABELS = {
    "default": "既定",
    "system": "システムの設定",
    "user": "利用者の設定",
    "file": "設定ファイル",
    "command-line": "コマンドライン",
}

REASON_LABELS = {
    "request": "取り消しました",
    "timeout": "期限までに確定されなかったため、元に戻しました",
    "start_failed": "新しい設定では起動できなかったため、元に戻しました",
    "recover": "y2-remotectl recover で元に戻しました",
}

_DURATION_RE = re.compile(r"^(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))+$")
_DURATION_PART = re.compile(r"(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)")
_UNIT = {"ns": 1e-9, "us": 1e-6, "µs": 1e-6, "ms": 1e-3, "s": 1, "m": 60, "h": 3600}


def parse_duration(v):
    """Go の time.ParseDuration と同じ書き方（30m、1m30s、0）を秒に直す。書き方が不正なら ValueError。"""
    v = v.strip()
    if v == "0":
        return 0.0
    if not _DURATION_RE.match(v):
        raise ValueError(f"時間の書き方が不正です（例 30m、90s）: {v!r}")
    return sum(float(n) * _UNIT[u] for n, u in _DURATION_PART.findall(v))


@dataclass
class Item:
    key: str
    kind: str
    type: str
    value: str
    default: str
    source: str
    restart: bool
    locked: bool
    label: str
    choices: list = field(default_factory=list)
    min: str = ""
    max: str = ""

    @classmethod
    def from_dict(cls, d):
        return cls(key=d["key"], kind=d.get("kind", ""), type=d.get("type", ""), value=d.get("value", ""),
                   default=d.get("default", ""), source=d.get("source", ""), restart=bool(d.get("restart")),
                   locked=bool(d.get("locked")), label=d.get("label", d["key"]), choices=d.get("choices") or [],
                   min=d.get("min", ""), max=d.get("max", ""))

    def subtitle(self):
        """行の補足（出どころ・再起動の要否・変更できない理由）。"""
        parts = [SOURCE_LABELS.get(self.source, self.source)]
        if self.restart:
            parts.append("変えると再起動")
        if self.locked:
            parts.append("コマンドラインで指定しているので変えられません")
        return "・".join(parts)


def local_check(item, value):
    """入力中の値を簡単に確かめる。誤りがあれば文を、なければ None を返す。"""
    v = value.strip()
    t = item.type
    if t == "port":
        if not v.isdigit() or not 1 <= int(v) <= 65535:
            return "ポート番号は 1〜65535 の整数にしてください"
        if int(v) < 1024:
            return "1024 未満のポートは使えません"
    elif t == "addr":
        host, sep, port = v.rpartition(":")
        if not sep or not host or not port.isdigit():
            return "「IP:ポート」の形で書いてください"
        if not 1024 <= int(port) <= 65535:
            return "ポートは 1024〜65535 にしてください"
    elif t == "duration":
        try:
            parse_duration(v)
        except ValueError as e:
            return str(e)
    elif t == "bool":
        if v not in ("true", "false"):
            return "true か false にしてください"
    elif t == "enum":
        if v not in item.choices:
            return "・".join(item.choices) + " のどれかにしてください"
    elif t == "path":
        if not v.startswith("/"):
            return "絶対パスで書いてください"
    elif t == "string":
        if not v:
            return "空にはできません"
    return None


class SettingsModel:
    """項目と編集中の値。call は protocol.call と同じ形の関数（試験で置き換える）。"""

    def __init__(self, call=None, socket_path=None):
        self._call = call or (lambda req: protocol.call(req, socket_path))
        self.items = {}
        self.order = []
        self.edits = {}  # key -> 新しい値（文字列）。既定に戻すのは RESET
        self.status = None

    RESET = object()

    def load(self):
        """config_get と status を読む。ゲートウェイが動いていなければ protocol.Unavailable。"""
        resp = self._call({"cmd": "config_get"})
        self.items = {}
        self.order = []
        for d in resp.get("items", []):
            it = Item.from_dict(d)
            self.items[it.key] = it
            self.order.append(it.key)
        self.edits = {}
        self.refresh_status()

    def refresh_status(self):
        self.status = self._call({"cmd": "status"}).get("status", {})
        return self.status

    def set_edit(self, key, value):
        """編集した値を覚える（今の値と同じなら忘れる）。"""
        it = self.items[key]
        if value == it.value:
            self.edits.pop(key, None)
        else:
            self.edits[key] = value

    def reset_edit(self, key):
        """既定に戻す（設定ファイルの行を消す）。"""
        self.edits[key] = self.RESET

    def discard(self):
        self.edits = {}

    def changes(self):
        out = []
        for key in self.order:
            if key not in self.edits:
                continue
            v = self.edits[key]
            if v is self.RESET:
                out.append({"key": key, "reset": True})
            else:
                out.append({"key": key, "value": v})
        return out

    def local_errors(self):
        errs = {}
        for key, v in self.edits.items():
            if v is self.RESET:
                continue
            msg = local_check(self.items[key], v)
            if msg:
                errs[key] = msg
        return errs

    def validate(self):
        """config_validate の結果（dict）。"""
        return self._call({"cmd": "config_validate", "changes": self.changes()}).get("result", {})

    def apply(self, restart_ok):
        """config_set。成功したら編集を忘れる。結果（dict）を返す。"""
        resp = self._call({"cmd": "config_set", "changes": self.changes(), "restart_ok": restart_ok})
        self.edits = {}
        return resp.get("result", {})

    def confirm(self):
        self._call({"cmd": "config_confirm"})

    def revert(self):
        self._call({"cmd": "config_revert"})


def trial_of(status):
    """status の確定待ち（なければ None）。"""
    return (status or {}).get("trial")


def describe_last(last):
    if not last:
        return ""
    if last.get("result") == "confirmed":
        return "確定しました"
    msg = REASON_LABELS.get(last.get("reason", ""), "元に戻しました")
    if last.get("error"):
        msg += f"（{last['error']}）"
    return msg


def restart_outcome(status, since_pid, applied_at):
    """再起動の後の status から結果を判断する。'trial'・'reverted'・None（まだ分からない）を返す。

    applied_at は config_set を送った時刻（UNIX 秒）。それより後の取り消しの記録だけを見る。
    """
    if not status:
        return None
    tr = trial_of(status)
    if tr and tr.get("phase") == "trial":
        return "trial"
    last = status.get("last") or {}
    if not tr and last.get("result") == "reverted" and _timestamp(last.get("at", "")) >= applied_at - 1:
        return "reverted"
    return None


def _timestamp(rfc3339):
    from datetime import datetime
    try:
        return datetime.fromisoformat(rfc3339.replace("Z", "+00:00")).timestamp()
    except ValueError:
        return 0.0
