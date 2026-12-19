"""A small reader for gettext .po files and a writer for GNU .mo files (standard library only).

Used in two places, so that both produce exactly the same catalog:
  - tools/msgfmt.py compiles po/<lang>.po into the installed <lang>/LC_MESSAGES/y2-remote-settings.mo
    (the build machine may not have GNU msgfmt);
  - i18n loads po/<lang>.po directly when running from the source tree (compiled in memory).

Supported: the header entry, msgctxt, msgid_plural with msgstr[N], multi-line strings, C escapes
(\\n \\t \\" \\\\ ... octal and \\x), comments and flags. Fuzzy entries and entries with an empty
msgstr are left out of the .mo, as GNU msgfmt does. Obsolete entries (#~) are ignored.
"""

import re
import struct
from dataclasses import dataclass, field

MO_MAGIC = 0x950412DE
_KEYWORD = re.compile(r"^(msgctxt|msgid_plural|msgid|msgstr(?:\[(\d+)\])?)\s+(\".*)$")
_ESCAPES = {"n": "\n", "t": "\t", "r": "\r", "a": "\a", "b": "\b", "f": "\f", "v": "\v",
            "\\": "\\", "\"": "\"", "'": "'", "?": "?"}


class PoError(ValueError):
    """The .po file is malformed."""


@dataclass
class Entry:
    msgid: str = ""
    msgstr: dict = field(default_factory=dict)  # plural index -> text; a singular entry uses index 0
    msgctxt: str = None
    msgid_plural: str = None
    flags: set = field(default_factory=set)
    lineno: int = 0

    @property
    def fuzzy(self):
        return "fuzzy" in self.flags

    @property
    def key(self):
        """The catalog key: (msgctxt, msgid)."""
        return (self.msgctxt, self.msgid)


def unescape(s, lineno=0):
    """Decode the inside of a C string literal as used in .po files."""
    out = []
    i = 0
    n = len(s)
    while i < n:
        c = s[i]
        if c == "\"":
            raise PoError(f"line {lineno}: unescaped double quote")
        if c != "\\":
            out.append(c)
            i += 1
            continue
        i += 1
        if i >= n:
            raise PoError(f"line {lineno}: backslash at the end of a string")
        c = s[i]
        if c in _ESCAPES:
            out.append(_ESCAPES[c])
            i += 1
        elif c in "01234567":
            j = i
            while j < n and j < i + 3 and s[j] in "01234567":
                j += 1
            out.append(chr(int(s[i:j], 8)))
            i = j
        elif c == "x":
            j = i + 1
            while j < n and s[j] in "0123456789abcdefABCDEF":
                j += 1
            if j == i + 1:
                raise PoError(f"line {lineno}: \\x without hex digits")
            out.append(chr(int(s[i + 1:j], 16)))
            i = j
        else:
            raise PoError(f"line {lineno}: unknown escape \\{c}")
    return "".join(out)


def _string(token, lineno):
    token = token.strip()
    if len(token) < 2 or not token.startswith("\"") or not token.endswith("\""):
        raise PoError(f"line {lineno}: expected a quoted string")
    return unescape(token[1:-1], lineno)


def parse(text):
    """Parse the text of a .po file into a list of Entry (the header, msgid "", included)."""
    entries = []
    seen = set()
    cur = None  # the entry being read
    last = None  # (field, plural index) that a continuation line extends
    pending_flags = set()

    def finish():
        nonlocal cur, last
        if cur is None:
            return
        if not cur.msgstr:
            raise PoError(f"line {cur.lineno}: msgid without msgstr")
        if cur.msgid_plural is None and set(cur.msgstr) != {0}:
            raise PoError(f"line {cur.lineno}: msgstr[N] without msgid_plural")
        if cur.msgid_plural is not None and sorted(cur.msgstr) != list(range(len(cur.msgstr))):
            raise PoError(f"line {cur.lineno}: msgid_plural needs msgstr[0], msgstr[1], ... in order")
        if cur.key in seen:
            raise PoError(f"line {cur.lineno}: duplicate msgid {cur.msgid!r}")
        seen.add(cur.key)
        entries.append(cur)
        cur = None
        last = None

    for lineno, raw in enumerate(text.splitlines(), 1):
        line = raw.strip()
        if not line:
            finish()
            continue
        if line.startswith("#~"):
            finish()
            continue
        if line.startswith("#"):
            if cur is not None and cur.msgstr:
                finish()
            if line.startswith("#,"):
                pending_flags.update(f.strip() for f in line[2:].split(",") if f.strip())
            continue
        if line.startswith("\""):
            if cur is None or last is None:
                raise PoError(f"line {lineno}: string without a keyword")
            name, idx = last
            s = _string(line, lineno)
            if name == "msgstr":
                cur.msgstr[idx] += s
            else:
                setattr(cur, name, getattr(cur, name) + s)
            continue
        m = _KEYWORD.match(line)
        if not m:
            raise PoError(f"line {lineno}: cannot parse {line!r}")
        word, idx, rest = m.group(1), m.group(2), m.group(3)
        s = _string(rest, lineno)
        if word in ("msgctxt", "msgid") and cur is not None and cur.msgstr:
            finish()  # a new entry without a blank line before it
        if cur is None:
            if word not in ("msgctxt", "msgid"):
                raise PoError(f"line {lineno}: {word} before msgid")
            cur = Entry(flags=pending_flags, lineno=lineno)
            pending_flags = set()
        elif word == "msgctxt" or (word == "msgid" and last != ("msgctxt", None)):
            raise PoError(f"line {lineno}: unexpected {word}")
        if word == "msgctxt":
            cur.msgctxt = s
            last = ("msgctxt", None)
        elif word == "msgid":
            cur.msgid = s
            last = ("msgid", None)
        elif word == "msgid_plural":
            cur.msgid_plural = s
            last = ("msgid_plural", None)
        else:
            i = int(idx) if idx is not None else 0
            if idx is None and cur.msgid_plural is not None:
                raise PoError(f"line {lineno}: plural entry needs msgstr[N]")
            if idx is not None and cur.msgid_plural is None:
                raise PoError(f"line {lineno}: msgstr[N] without msgid_plural")
            if i in cur.msgstr:
                raise PoError(f"line {lineno}: msgstr[{i}] given twice")
            cur.msgstr[i] = s
            last = ("msgstr", i)
    finish()
    return entries


def header_fields(entries):
    """The fields of the header entry (msgid "") as a dict with lowercase keys."""
    for e in entries:
        if e.msgid == "" and e.msgctxt is None:
            out = {}
            for line in e.msgstr.get(0, "").splitlines():
                k, sep, v = line.partition(":")
                if sep:
                    out[k.strip().lower()] = v.strip()
            return out
    return {}


def compile_mo(entries):
    """Compile entries into the bytes of a GNU .mo file (keys sorted, no hash table)."""
    ctype = header_fields(entries).get("content-type", "")
    m = re.search(r"charset=([\w-]+)", ctype)
    if m and m.group(1).lower().replace("-", "") != "utf8":
        raise PoError(f"only UTF-8 catalogs are supported (charset={m.group(1)})")
    pairs = {}
    for e in entries:
        if e.fuzzy and e.msgid:
            continue
        if e.msgid_plural is None:
            value = e.msgstr.get(0, "")
            if not value:
                continue
            key = e.msgid
        else:
            strs = [e.msgstr[i] for i in range(len(e.msgstr))]
            if not any(strs):
                continue
            key = e.msgid + "\0" + e.msgid_plural
            value = "\0".join(strs)
        if e.msgctxt is not None:
            key = e.msgctxt + "\x04" + key
        pairs[key.encode("utf-8")] = value.encode("utf-8")

    keys = sorted(pairs)
    ids = b""
    strs = b""
    offsets = []
    for k in keys:
        v = pairs[k]
        offsets.append((len(ids), len(k), len(strs), len(v)))
        ids += k + b"\0"
        strs += v + b"\0"
    n = len(keys)
    key_start = 7 * 4 + 16 * n
    value_start = key_start + len(ids)
    table = []
    for koff, klen, _voff, _vlen in offsets:
        table += [klen, koff + key_start]
    for _koff, _klen, voff, vlen in offsets:
        table += [vlen, voff + value_start]
    header = struct.pack("<7I", MO_MAGIC, 0, n, 7 * 4, 7 * 4 + 8 * n, 0, 0)
    return header + struct.pack(f"<{len(table)}I", *table) + ids + strs
