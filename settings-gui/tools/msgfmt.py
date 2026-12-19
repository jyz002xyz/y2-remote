#!/usr/bin/env python3
"""Compile a gettext .po file into a GNU .mo file (standard library only; for build machines without GNU msgfmt).

Usage:
  python3 settings-gui/tools/msgfmt.py -o OUT.mo IN.po
  python3 settings-gui/tools/msgfmt.py --check IN.po      (parse only)

The parser and the writer are y2remote_settings/pofile.py, the same code the GUI uses to load po/<lang>.po
when it runs from the source tree. Fuzzy entries and entries with an empty msgstr are left out, as GNU msgfmt does.
"""

import argparse
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))

from y2remote_settings import pofile  # noqa: E402


def main(argv=None):
    ap = argparse.ArgumentParser(prog="msgfmt.py", description="Compile a .po file into a GNU .mo file")
    ap.add_argument("input", help=".po file")
    ap.add_argument("-o", "--output", help=".mo file to write")
    ap.add_argument("--check", action="store_true", help="only parse the .po file")
    args = ap.parse_args(argv)
    if not args.check and not args.output:
        ap.error("-o OUTPUT is required (or use --check)")
    try:
        with open(args.input, encoding="utf-8") as f:
            entries = pofile.parse(f.read())
        data = pofile.compile_mo(entries)
    except (OSError, UnicodeDecodeError, pofile.PoError) as e:
        print(f"msgfmt.py: {args.input}: {e}", file=sys.stderr)
        return 1
    if args.check:
        return 0
    tmp = args.output + ".tmp"
    try:
        with open(tmp, "wb") as f:
            f.write(data)
        os.replace(tmp, args.output)
    except OSError as e:
        print(f"msgfmt.py: {args.output}: {e}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
