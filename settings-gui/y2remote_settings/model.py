"""Setting items and the values being edited (no GTK dependency; tested headless).

The window (app) uses the admin socket's config_get, config_validate, config_set and status through this module.
The gateway does the final validation (the checks here are simple ones that give immediate feedback while typing).
"""

import re
from dataclasses import dataclass, field

from . import protocol
from .i18n import N_, _, join

# Pages of the window (docs/SETTINGS.md, chapter 7) and their items. Keys the gateway does not send are skipped.
PAGES = [
    ("connection", N_("Connection"), "network-wired-symbolic", ["listen", "ice-ip", "ice-port", "allow-host"]),
    ("auth", N_("Authentication and Certificates"), "dialog-password-symbolic", ["rp-id", "rp-name", "tls-cert", "tls-key"]),
    ("session", N_("Session"), "preferences-system-time-symbolic", ["idle-timeout", "idle-warn", "host-layout"]),
    ("client", N_("Device Defaults"), "computer-symbolic",
     ["client-language", "client-low-latency", "client-cursor-local", "client-hud-details", "client-text-method"]),
    ("clipboard", N_("Clipboard"), "edit-paste-symbolic",
     ["clipboard-to-host", "clipboard-to-client", "clipboard-max-text", "clipboard-max-image", "clipboard-max-file",
      "clipboard-max-files", "clipboard-max-total", "clipboard-rate"]),
]

# Item labels by key. The gateway also sends a label; it is used only for keys that are not listed here
# (a newer gateway), so that labels follow the GUI's language.
ITEM_LABELS = {
    "listen": N_("Listen address (IP:port)"),
    "ice-ip": N_("ICE IP address"),
    "ice-port": N_("ICE port"),
    "rp-id": N_("RP ID"),
    "rp-name": N_("RP display name"),
    "allow-host": N_("Allowed hosts"),
    "tls-cert": N_("TLS certificate"),
    "tls-key": N_("TLS private key"),
    "idle-timeout": N_("Idle timeout"),
    "idle-warn": N_("Idle warning"),
    "host-layout": N_("Host keyboard layout"),
    "client-language": N_("Language"),
    "client-low-latency": N_("Low-latency playback"),
    "client-cursor-local": N_("Draw the host cursor locally"),
    "client-hud-details": N_("Keep the HUD details open"),
    "client-text-method": N_("Committed-text input method"),
    "clipboard-to-host": N_("Device to host (text, image, file or none)"),
    "clipboard-to-client": N_("Host to device (text, image, file or none)"),
    "clipboard-max-text": N_("Largest text"),
    "clipboard-max-image": N_("Largest image"),
    "clipboard-max-file": N_("Largest file"),
    "clipboard-max-files": N_("Files per transfer"),
    "clipboard-max-total": N_("Total per transfer"),
    "clipboard-rate": N_("Transfer rate"),
}

# Words shown for choice values, by (key, value). Values not listed are shown as they are.
CHOICE_LABELS = {
    ("host-layout", "us"): N_("US"),
    ("host-layout", "jp"): N_("Japanese (JIS)"),
    ("client-text-method", "ibus"): N_("IBus"),
    ("client-text-method", "clipboard"): N_("Clipboard"),
    ("client-language", "auto"): N_("Browser language"),
    ("client-language", "en"): N_("English"),
    ("client-language", "ja"): N_("Japanese"),
}

SOURCE_LABELS = {
    "default": N_("Default"),
    "system": N_("System settings"),
    "user": N_("User settings"),
    "file": N_("Settings file"),
    "command-line": N_("Command line"),
}

REASON_LABELS = {
    "request": N_("Cancelled"),
    "timeout": N_("Not confirmed in time, so the previous settings were restored"),
    "start_failed": N_("Could not start with the new settings, so the previous settings were restored"),
    "recover": N_("Restored with y2-remotectl recover"),
    "unfinished": N_("The previous settings were restored"),
}

# "\u00b5s" is the micro sign form of "us" that Go also accepts
_DURATION_RE = re.compile(r"^(?:\d+(?:\.\d+)?(?:ns|us|\u00b5s|ms|s|m|h))+$")
_DURATION_PART = re.compile(r"(\d+(?:\.\d+)?)(ns|us|\u00b5s|ms|s|m|h)")
_UNIT = {"ns": 1e-9, "us": 1e-6, "\u00b5s": 1e-6, "ms": 1e-3, "s": 1, "m": 60, "h": 3600}


def parse_duration(v):
    """Convert a duration written like Go's time.ParseDuration (30m, 1m30s, 0) to seconds. ValueError if malformed."""
    v = v.strip()
    if v == "0":
        return 0.0
    if not _DURATION_RE.match(v):
        raise ValueError(_("Invalid duration (e.g. 30m, 90s): {value}").format(value=repr(v)))
    return sum(float(n) * _UNIT[u] for n, u in _DURATION_PART.findall(v))


_SIZE_RE = re.compile(r"^(\d{1,20})(B|KiB|MiB|GiB)?$")
_SIZE_UNIT = {None: 1, "B": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30}
CLIP_KINDS = ("text", "image", "file")


def parse_size(v):
    """Convert a size written like the gateway's settings (32MiB, 1536KiB, 1048576) to bytes. ValueError if malformed."""
    m = _SIZE_RE.match(v.strip())
    if not m:
        raise ValueError(_("Write a size as an integer with B, KiB, MiB or GiB (e.g. 32MiB)"))
    return int(m.group(1)) * _SIZE_UNIT[m.group(2)]


def check_kinds(v):
    """None if v is none or a comma-separated list of text, image, file without duplicates; otherwise a message."""
    v = v.strip()
    if v == "none":
        return None
    parts = [p.strip() for p in v.split(",")]
    if not v or any(p not in CLIP_KINDS for p in parts) or len(set(parts)) != len(parts):
        return _("Write none, or a comma-separated list of text, image, file")
    return None


def choice_label(key, value):
    """The word shown for a choice value (the value itself if there is none)."""
    label = CHOICE_LABELS.get((key, value))
    return _(label) if label else value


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
    label: str  # as sent by the gateway; the window uses display_label()
    choices: list = field(default_factory=list)
    min: str = ""
    max: str = ""

    @classmethod
    def from_dict(cls, d):
        return cls(key=d["key"], kind=d.get("kind", ""), type=d.get("type", ""), value=d.get("value", ""),
                   default=d.get("default", ""), source=d.get("source", ""), restart=bool(d.get("restart")),
                   locked=bool(d.get("locked")), label=d.get("label", d["key"]), choices=d.get("choices") or [],
                   min=d.get("min", ""), max=d.get("max", ""))

    def display_label(self):
        """The label in the GUI's language (the gateway's label for unknown keys)."""
        label = ITEM_LABELS.get(self.key)
        return _(label) if label else self.label

    def choice_labels(self):
        """The words shown for self.choices, in the same order."""
        return [choice_label(self.key, c) for c in self.choices]

    def subtitle(self):
        """Details for the row (where the value comes from, whether a change restarts, why it cannot be changed)."""
        src = SOURCE_LABELS.get(self.source)
        parts = [_(src) if src else self.source]
        if self.restart:
            parts.append(_("Restarts when changed"))
        if self.locked:
            parts.append(_("Cannot be changed because it is set on the command line"))
        return join(parts)


def local_check(item, value):
    """Quickly check a value being typed. Returns a message if it is wrong, otherwise None."""
    v = value.strip()
    t = item.type
    if t == "port":
        if not v.isdigit() or not 1 <= int(v) <= 65535:
            return _("Enter a port number from 1 to 65535")
        if int(v) < 1024:
            return _("Ports below 1024 cannot be used")
    elif t == "addr":
        host, sep, port = v.rpartition(":")
        if not sep or not host or not port.isdigit():
            return _('Use the form "IP:port"')
        if not 1024 <= int(port) <= 65535:
            return _("Use a port from 1024 to 65535")
    elif t == "duration":
        try:
            parse_duration(v)
        except ValueError as e:
            return str(e)
    elif t == "bool":
        if v not in ("true", "false"):
            return _("Enter true or false")
    elif t == "enum":
        if v not in item.choices:
            return _("Choose one of: {choices}").format(choices=join(item.choices))
    elif t == "path":
        if not v.startswith("/"):
            return _("Enter an absolute path")
    elif t == "string":
        if not v:
            return _("Cannot be empty")
    elif t == "kinds":
        return check_kinds(v)
    elif t in ("size", "rate"):
        try:
            n = parse_size(v[:-2] if t == "rate" and v.endswith("/s") else v)
            lo = parse_size(item.min.removesuffix("/s")) if item.min else None
            hi = parse_size(item.max.removesuffix("/s")) if item.max else None
        except ValueError as e:
            return str(e)
        if (lo is not None and n < lo) or (hi is not None and n > hi):
            return _("Enter a value from {min} to {max}").format(min=item.min, max=item.max)
    elif t == "int":
        if not v.isdigit() or (item.min and int(v) < int(item.min)) or (item.max and int(v) > int(item.max)):
            return _("Enter a value from {min} to {max}").format(min=item.min, max=item.max)
    return None


class SettingsModel:
    """Items and edited values. call is a function shaped like protocol.call (replaced in tests)."""

    def __init__(self, call=None, socket_path=None):
        self._call = call or (lambda req: protocol.call(req, socket_path))
        self.items = {}
        self.order = []
        self.edits = {}  # key -> new value (string); RESET to go back to the default
        self.status = None

    RESET = object()

    def load(self):
        """Read config_get and status. protocol.Unavailable if the gateway is not running."""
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
        """Remember an edited value (forget it if it equals the current value)."""
        it = self.items[key]
        if value == it.value:
            self.edits.pop(key, None)
        else:
            self.edits[key] = value

    def reset_edit(self, key):
        """Go back to the default (remove the line from the settings file)."""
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
        """The result of config_validate (dict)."""
        return self._call({"cmd": "config_validate", "changes": self.changes()}).get("result", {})

    def apply(self, restart_ok):
        """config_set. Forgets the edits on success. Returns the result (dict)."""
        resp = self._call({"cmd": "config_set", "changes": self.changes(), "restart_ok": restart_ok})
        self.edits = {}
        return resp.get("result", {})

    def confirm(self):
        self._call({"cmd": "config_confirm"})

    def revert(self):
        self._call({"cmd": "config_revert"})


def trial_of(status):
    """The pending trial in status (None if there is none)."""
    return (status or {}).get("trial")


def revert_failed(status):
    """Whether the time is up but the gateway could not restore the previous settings (it tries again)."""
    tr = trial_of(status) or {}
    return bool(tr.get("revert_failed")) and tr.get("remaining_ms", 0) == 0


def describe_last(last):
    if not last:
        return ""
    if last.get("result") == "confirmed":
        return _("Confirmed")
    if last.get("result") == "edited":
        return _("Not reverted, because the settings file was edited after the change")
    reason = REASON_LABELS.get(last.get("reason", ""))
    msg = _(reason) if reason else _("Reverted")
    if last.get("error"):
        msg = _("{message} ({error})").format(message=msg, error=last["error"])
    return msg


def restart_outcome(status, since_pid, applied_at):
    """Judge the result from status after a restart. Returns 'trial', 'reverted' or None (not known yet).

    applied_at is when config_set was sent (UNIX seconds). Only reverts recorded after that are considered.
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
