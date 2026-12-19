"""Tests for the translations of y2-remote-settings (po/ja.po, tools/msgfmt.py, language selection).

- every string marked with _(), N_(), ngettext() or pgettext() has a Japanese translation, and po/ja.po has no
  unused entries; the format placeholders match
- tools/msgfmt.py writes a .mo file that gettext.GNUTranslations reads; English is used for LANGUAGE=en / LANG=C
- no source file outside po/ contains Japanese text
- the command line (--help, and --list without a gateway) in English and in Japanese
"""

import ast
import gettext
import io
import os
import re
import shutil
import struct
import subprocess
import sys
import tempfile
import unittest

GUI_DIR = os.path.normpath(os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))
sys.path.insert(0, GUI_DIR)

from y2remote_settings import i18n, pofile  # noqa: E402

PO = os.path.join(GUI_DIR, "po", "ja.po")
MSGFMT = os.path.join(GUI_DIR, "tools", "msgfmt.py")
LAUNCHER = os.path.join(GUI_DIR, "y2-remote-settings")
MARKERS = {"_": 1, "N_": 1, "gettext": 1, "ngettext": 2, "pgettext": 2}
# Hiragana, katakana, CJK ideographs, CJK symbols and full-width forms
JAPANESE = re.compile("[\u3000-\u30ff\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff\uff00-\uffef]")
PLACEHOLDER = re.compile(r"\{(\w*)[^{}]*\}|%(?:\((\w+)\))?[-#0 +]*\d*(?:\.\d+)?[sdifr%]")
ENV_KEYS = ("LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG", i18n.LOCALEDIR_ENV)


def source_files():
    """Python sources of the GUI: *.py and the launcher (which has no extension).

    The unit tests (tests/test_*.py) are left out: they call gettext on test catalogs with their own strings.
    """
    out = [LAUNCHER]
    for root, dirs, files in os.walk(GUI_DIR):
        dirs[:] = [d for d in dirs if d != "__pycache__"]
        out += [os.path.join(root, f) for f in files if f.endswith(".py")
                and not (os.path.basename(root) == "tests" and f.startswith("test_"))]
    return sorted(out)


def extract():
    """Marked strings: {(msgctxt, msgid): (msgid_plural or None, "file:line")}, found with ast."""
    found = {}
    for path in source_files():
        with open(path, encoding="utf-8") as f:
            tree = ast.parse(f.read(), path)
        for node in ast.walk(tree):
            if not isinstance(node, ast.Call):
                continue
            fn = node.func
            name = fn.id if isinstance(fn, ast.Name) else fn.attr if isinstance(fn, ast.Attribute) else None
            if name not in MARKERS or len(node.args) < MARKERS[name]:
                continue
            args = node.args[:MARKERS[name]]
            if not all(isinstance(a, ast.Constant) and isinstance(a.value, str) for a in args):
                continue  # translating a value marked elsewhere with N_(), e.g. _(label)
            where = f"{os.path.relpath(path, GUI_DIR)}:{node.lineno}"
            if name == "ngettext":
                key, plural = (None, args[0].value), args[1].value
            elif name == "pgettext":
                key, plural = (args[0].value, args[1].value), None
            else:
                key, plural = (None, args[0].value), None
            if key in found and found[key][0] != plural:
                raise AssertionError(f"{where}: {key[1]!r} is used both with and without a plural form")
            found.setdefault(key, (plural, where))
    return found


def read_po():
    with open(PO, encoding="utf-8") as f:
        return [e for e in pofile.parse(f.read()) if e.msgid or e.msgctxt is not None]


def placeholders(s):
    return sorted(m.group(1) if m.group(1) is not None else (m.group(2) or m.group(0)) for m in PLACEHOLDER.finditer(s))


def clean_env(**extra):
    env = {k: v for k, v in os.environ.items() if k not in ENV_KEYS}
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    env.update(extra)
    return env


class CatalogTest(unittest.TestCase):
    def test_every_marked_string_is_translated(self):
        found = extract()
        self.assertGreater(len(found), 50)
        po = {e.key: e for e in read_po()}
        missing = [f"{where}: {key[1]!r}" for key, (_p, where) in found.items()
                   if key not in po or not all(po[key].msgstr.values())]
        self.assertEqual(missing, [], "strings without a Japanese translation in po/ja.po")
        wrong_plural = [f"{where}: {key[1]!r}" for key, (plural, where) in found.items()
                        if po[key].msgid_plural != plural]
        self.assertEqual(wrong_plural, [], "msgid_plural in po/ja.po does not match the source")

    def test_no_unused_entries(self):
        found = extract()
        unused = [e.msgid for e in read_po() if e.key not in found]
        self.assertEqual(unused, [], "entries in po/ja.po that the source does not use")

    def test_no_fuzzy_entries(self):
        self.assertEqual([e.msgid for e in read_po() if e.fuzzy], [])

    def test_placeholders_match(self):
        for e in read_po():
            with self.subTest(msgid=e.msgid):
                want = placeholders(e.msgid)
                if e.msgid_plural is not None:
                    self.assertEqual(placeholders(e.msgid_plural), want)
                for s in e.msgstr.values():
                    self.assertEqual(placeholders(s), want)

    def test_header(self):
        with open(PO, encoding="utf-8") as f:
            fields = pofile.header_fields(pofile.parse(f.read()))
        self.assertEqual(fields["language"], "ja")
        self.assertIn("charset=UTF-8", fields["content-type"])
        self.assertEqual(fields["plural-forms"], "nplurals=1; plural=0;")

    def test_placeholder_regex(self):
        self.assertEqual(placeholders("{a} {b!r} {c:>3} %s %(d)s 100%%"), ["%%", "%s", "a", "b", "c", "d"])


class MsgfmtTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp()

    def tearDown(self):
        shutil.rmtree(self.dir)
        i18n.set_language()

    def compile(self, po_path, mo_path):
        return subprocess.run([sys.executable, MSGFMT, "-o", mo_path, po_path], capture_output=True, text=True,
                              env=clean_env())

    def test_compiled_catalog_loads(self):
        mo = os.path.join(self.dir, "ja.mo")
        r = self.compile(PO, mo)
        self.assertEqual(r.returncode, 0, r.stderr)
        with open(mo, "rb") as f:
            data = f.read()
        self.assertEqual(struct.unpack("<I", data[:4])[0], pofile.MO_MAGIC)
        t = gettext.GNUTranslations(io.BytesIO(data))
        ja = {e.key: e for e in read_po()}
        self.assertEqual(t.gettext("Apply"), ja[(None, "Apply")].msgstr[0])
        self.assertNotEqual(t.gettext("Apply"), "Apply")
        self.assertEqual(t.pgettext("list separator", ", "), ja[("list separator", ", ")].msgstr[0])
        e = ja[(None, "Trying the new settings ({n} second left)")]
        for n in (0, 1, 2, 120):
            self.assertEqual(t.ngettext(e.msgid, e.msgid_plural, n), e.msgstr[0])
        self.assertEqual(t.gettext("not in the catalog"), "not in the catalog")
        self.assertEqual(t.info()["language"], "ja")
        # Same bytes as the in-memory compilation used when running from the source tree
        with open(PO, encoding="utf-8") as f:
            self.assertEqual(pofile.compile_mo(pofile.parse(f.read())), data)

    def test_installed_layout_and_environment(self):
        """With a <localedir>/ja/LC_MESSAGES/y2-remote-settings.mo, the language follows the environment."""
        lc = os.path.join(self.dir, "ja", "LC_MESSAGES")
        os.makedirs(lc)
        self.assertEqual(self.compile(PO, os.path.join(lc, i18n.DOMAIN + ".mo")).returncode, 0)
        code = ("import sys; sys.path.insert(0, sys.argv[1]); from y2remote_settings import i18n; "
                "print(i18n.current_language(), i18n._('Apply'))")
        ja_apply = {e.key: e for e in read_po()}[(None, "Apply")].msgstr[0]
        cases = [
            ({"LANGUAGE": "ja", "LANG": "ja_JP.UTF-8"}, "ja " + ja_apply),
            ({"LANG": "ja_JP.UTF-8"}, "ja " + ja_apply),
            ({"LC_ALL": "ja_JP.UTF-8", "LANG": "C"}, "ja " + ja_apply),
            ({"LC_MESSAGES": "ja_JP.UTF-8"}, "ja " + ja_apply),
            ({"LANGUAGE": "en", "LANG": "ja_JP.UTF-8"}, "en Apply"),
            ({"LANGUAGE": "en:ja"}, "en Apply"),
            ({"LANG": "C"}, "en Apply"),
            ({"LANG": "C.UTF-8"}, "en Apply"),
            ({"LANG": "POSIX"}, "en Apply"),
            ({"LANG": "fr_FR.UTF-8"}, "en Apply"),
            ({"LANGUAGE": "fr:ja"}, "ja " + ja_apply),
            ({}, "en Apply"),
        ]
        for env, want in cases:
            with self.subTest(env=env):
                r = subprocess.run([sys.executable, "-c", code, GUI_DIR], capture_output=True, text=True,
                                   env=clean_env(**env, **{i18n.LOCALEDIR_ENV: self.dir}))
                self.assertEqual(r.returncode, 0, r.stderr)
                self.assertEqual(r.stdout.strip(), want)

    def test_resolve(self):
        self.assertEqual(i18n.resolve({"LANGUAGE": "ja_JP.UTF-8@x:fr", "LANG": "C"}), ["ja_JP", "ja", "fr"])
        self.assertEqual(i18n.resolve({"LANGUAGE": "", "LC_ALL": "", "LANG": "ja_JP.eucJP"}), ["ja_JP", "ja"])
        self.assertEqual(i18n.resolve({"LANGUAGE": "en_US:ja"}), [])
        self.assertEqual(i18n.resolve({"LANG": "C"}), [])
        self.assertEqual(i18n.resolve({}), [])

    def test_po_features(self):
        """Escapes, multi-line strings, msgctxt, plurals, fuzzy and untranslated entries."""
        text = "\n".join([
            'msgid ""', 'msgstr ""', '"Content-Type: text/plain; charset=UTF-8\\n"',
            '"Plural-Forms: nplurals=2; plural=(n != 1);\\n"', "",
            'msgid "a\\tb\\"c\\\\d\\n"', 'msgstr "A\\101\\x42"', "",
            'msgid ""', '"multi "', '"line"', 'msgstr "M"', '"L"', "",
            'msgctxt "ctx"', 'msgid "same"', 'msgstr "in context"', "",
            'msgid "same"', 'msgstr "no context"', "",
            'msgid "one"', 'msgid_plural "many"', 'msgstr[0] "ONE"', 'msgstr[1] "MANY"', "",
            "#, fuzzy", 'msgid "fuzzy"', 'msgstr "FUZZY"', "",
            'msgid "untranslated"', 'msgstr ""', "",
            '#~ msgid "obsolete"', '#~ msgstr "OBSOLETE"', "",
        ])
        t = gettext.GNUTranslations(io.BytesIO(pofile.compile_mo(pofile.parse(text))))
        self.assertEqual(t.gettext('a\tb"c\\d\n'), "AAB")
        self.assertEqual(t.gettext("multi line"), "ML")
        self.assertEqual(t.pgettext("ctx", "same"), "in context")
        self.assertEqual(t.gettext("same"), "no context")
        self.assertEqual(t.ngettext("one", "many", 1), "ONE")
        self.assertEqual(t.ngettext("one", "many", 5), "MANY")
        self.assertEqual(t.gettext("fuzzy"), "fuzzy")
        self.assertEqual(t.gettext("untranslated"), "untranslated")
        self.assertEqual(t.gettext("obsolete"), "obsolete")

    def test_po_errors(self):
        for bad in ['msgid "x"', 'msgstr "x"', 'msgid "x"\nmsgstr "y\\q"', 'msgid "x"\nmsgstr "a"b"',
                    'msgid "x"\nmsgstr "1"\n\nmsgid "x"\nmsgstr "2"', 'msgid "x"\nmsgstr[0] "y"',
                    'msgid "x"\nmsgid_plural "xs"\nmsgstr "y"', 'garbage']:
            with self.subTest(po=bad):
                with self.assertRaises(pofile.PoError):
                    pofile.parse(bad)
        with self.assertRaises(pofile.PoError):
            pofile.compile_mo(pofile.parse('msgid ""\nmsgstr "Content-Type: text/plain; charset=EUC-JP\\n"'))

    def test_msgfmt_reports_errors(self):
        bad = os.path.join(self.dir, "bad.po")
        with open(bad, "w", encoding="utf-8") as f:
            f.write('msgid "x"\n')
        r = self.compile(bad, os.path.join(self.dir, "bad.mo"))
        self.assertEqual(r.returncode, 1)
        self.assertIn("bad.po", r.stderr)
        self.assertFalse(os.path.exists(os.path.join(self.dir, "bad.mo")))


class SourceLanguageTest(unittest.TestCase):
    def test_no_japanese_outside_po(self):
        offenders = []
        for root, dirs, files in os.walk(GUI_DIR):
            dirs[:] = [d for d in dirs if d != "__pycache__"]
            for name in files:
                path = os.path.join(root, name)
                rel = os.path.relpath(path, GUI_DIR)
                if rel.startswith("po" + os.sep):
                    continue
                with open(path, encoding="utf-8") as f:
                    for n, line in enumerate(f, 1):
                        if rel.endswith(".desktop") and re.match(r"^(Name|Comment|Keywords|GenericName)\[ja\]=", line):
                            continue
                        if JAPANESE.search(line):
                            offenders.append(f"{rel}:{n}")
        self.assertEqual(offenders, [], "Japanese text outside po/ja.po")

    def test_desktop_file_keeps_japanese_name(self):
        with open(os.path.join(GUI_DIR, "io.github.jyz002xyz.Y2RemoteSettings.desktop"), encoding="utf-8") as f:
            text = f.read()
        self.assertRegex(text, r"(?m)^Name\[ja\]=.+")
        self.assertRegex(text, r"(?m)^Comment\[ja\]=.+")


class CommandLineTest(unittest.TestCase):
    """The launcher in both languages, without GTK and without any gateway (a socket path in a temporary dir)."""

    ENVS = {"en": {"LANGUAGE": "en", "LANG": "C.UTF-8"}, "ja": {"LANGUAGE": "ja", "LANG": "ja_JP.UTF-8"}}

    def run_launcher(self, lang, *args):
        return subprocess.run([sys.executable, LAUNCHER, *args], capture_output=True, text=True,
                              env=clean_env(**self.ENVS[lang]), timeout=30)

    def test_help(self):
        ja = {e.key: e.msgstr[0] for e in read_po()}
        for lang in ("en", "ja"):
            with self.subTest(lang=lang):
                r = self.run_launcher(lang, "--help")
                self.assertEqual(r.returncode, 0, r.stderr)
                for s in ("usage: ", "Settings of the y2-remote gateway", "print the settings without opening the window"):
                    self.assertIn(ja[(None, s)] if lang == "ja" else s, r.stdout)
                self.assertIn("--admin-socket PATH", r.stdout)

    def test_list_without_gateway(self):
        ja = {e.key: e.msgstr[0] for e in read_po()}
        with tempfile.TemporaryDirectory() as d:
            sock = os.path.join(d, "run", "y2-remote", "admin.sock")
            for lang in ("en", "ja"):
                with self.subTest(lang=lang):
                    r = self.run_launcher(lang, "--list", "--admin-socket", sock)
                    self.assertEqual(r.returncode, 3)
                    self.assertEqual(r.stdout, "")
                    lines = r.stderr.splitlines()
                    not_running = "The gateway is not running: {error}"
                    start = "To start it: {command}"
                    if lang == "ja":
                        not_running, start = ja[(None, not_running)], ja[(None, start)]
                    self.assertTrue(lines[0].startswith(not_running.split("{error}")[0]), r.stderr)
                    self.assertIn(sock, lines[0])
                    self.assertEqual(lines[1], start.format(command="systemctl --user start y2-remote-gateway.service"))


if __name__ == "__main__":
    unittest.main()
