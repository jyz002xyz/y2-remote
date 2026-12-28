"""Glyphs of the language that the windows use.

Pango takes the language of the text from LC_CTYPE. The windows can be in Japanese without that (LANGUAGE=ja where no
Japanese locale is installed); in the C locale, punctuation such as "。" then came from a font for another script, and
was drawn in the middle of its square. So the widgets are told the language.
"""

import gi

gi.require_version("Gtk", "4.0")
from gi.repository import GObject, Gtk, Pango  # noqa: E402

from .i18n import current_language  # noqa: E402

_done = False


def follow_language():
    """Tell the widgets that are shown from now on which language their text has. Call it when GTK has started."""
    global _done
    if _done:
        return
    _done = True
    language = Pango.Language.from_string(current_language())

    def on_map(widget, *_args):
        widget.get_pango_context().set_language(language)
        return True  # stay connected
    Gtk.Label()  # the signal is known only when there has been a widget
    GObject.add_emission_hook(Gtk.Widget, "map", on_map)
