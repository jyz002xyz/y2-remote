"""Translation of the user interface (gettext domain "y2-remote-settings"). Standard library only.

The source strings are English. The language follows the environment the way gettext does
(LANGUAGE, then LC_ALL, LC_MESSAGES, LANG; "C", "POSIX" or unset means English); strings that are
not translated are shown in English.

Where the catalog comes from:
  - $Y2REMOTE_SETTINGS_LOCALEDIR, if set (tests): <dir>/<lang>/LC_MESSAGES/y2-remote-settings.mo
  - running from the source tree (settings-gui/po exists next to the package): po/<lang>.po,
    compiled in memory with the same code as tools/msgfmt.py
  - installed: /usr/share/locale/<lang>/LC_MESSAGES/y2-remote-settings.mo

Mark strings with _() (translate now), ngettext() (plural forms), pgettext() (with a context) or
N_() (mark only; translate later with _()). tests/test_i18n.py checks that every marked string has
a Japanese translation in po/ja.po.
"""

import gettext as _gettext
import io
import os
import sys

from . import pofile

DOMAIN = "y2-remote-settings"
SOURCE_LANGUAGE = "en"
LOCALEDIR_ENV = "Y2REMOTE_SETTINGS_LOCALEDIR"
DEFAULT_LOCALEDIR = "/usr/share/locale"
SOURCE_PO_DIR = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "po")

_translation = None
_language = SOURCE_LANGUAGE


def environment_languages(environ=None):
    """The language list from the environment, as gettext reads it (the first variable that is set)."""
    environ = os.environ if environ is None else environ
    for var in ("LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"):
        val = environ.get(var)
        if val:
            return [v for v in val.split(":") if v]
    return []


def expand(lang):
    """Catalog names to try for one locale name: "ja_JP.UTF-8@x" -> ["ja_JP", "ja"]."""
    base = lang.split("@", 1)[0].split(".", 1)[0]
    out = [base]
    if "_" in base:
        out.append(base.split("_", 1)[0])
    return out


def resolve(environ=None):
    """Catalog names to try, in order. An empty list means English.

    "C", "POSIX" and English (the source language) end the list: LANGUAGE=en:ja shows English.
    """
    out = []
    for lang in environment_languages(environ):
        names = expand(lang)
        if names[-1] in ("C", "POSIX", SOURCE_LANGUAGE):
            break
        for name in names:
            if name not in out:
                out.append(name)
    return out


def _load_one(lang):
    """A GNUTranslations for one catalog name, or None if there is none."""
    localedir = os.environ.get(LOCALEDIR_ENV)
    if not localedir and os.path.isdir(SOURCE_PO_DIR):
        po = os.path.join(SOURCE_PO_DIR, lang + ".po")
        if not os.path.isfile(po):
            return None
        with open(po, encoding="utf-8") as f:
            data = pofile.compile_mo(pofile.parse(f.read()))
        return _gettext.GNUTranslations(io.BytesIO(data))
    mo = os.path.join(localedir or DEFAULT_LOCALEDIR, lang, "LC_MESSAGES", DOMAIN + ".mo")
    if not os.path.isfile(mo):
        return None
    with open(mo, "rb") as f:
        return _gettext.GNUTranslations(f)


def load(languages=None, environ=None):
    """Return (translations, language) for the given catalog names, or for the environment if None."""
    names = resolve(environ) if languages is None else languages
    for lang in names:
        try:
            t = _load_one(lang)
        except (OSError, ValueError, UnicodeDecodeError) as e:
            print(f"y2-remote-settings: cannot load the {lang} translation, using English: {e}", file=sys.stderr)
            continue
        if t is not None:
            return t, lang
    return _gettext.NullTranslations(), SOURCE_LANGUAGE


def set_language(languages=None, environ=None):
    """Choose the catalog (None: from the environment). Returns the language in use ("en" if none)."""
    global _translation, _language
    _translation, _language = load(languages, environ)
    return _language


def current_language():
    _tr()
    return _language


def _tr():
    if _translation is None:
        set_language()
    return _translation


def gettext(message):
    return _tr().gettext(message)


def ngettext(singular, plural, n):
    return _tr().ngettext(singular, plural, n)


def pgettext(context, message):
    return _tr().pgettext(context, message)


def N_(message):
    """Mark a string for translation without translating it (translate it later with _())."""
    return message


_ = gettext


def join(parts):
    """Join words into a list in the current language ("a, b" in English)."""
    return pgettext("list separator", ", ").join(parts)
