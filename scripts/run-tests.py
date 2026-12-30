#!/usr/bin/env python3
"""Run a test command and name the tests it skipped, one line each, in the same form for every language:

    SKIP go/ipc/conffile.TestX: the reason

    run-tests.py go [arguments of "go test"]        in the directory of the module
    run-tests.py js [arguments of "node --test"]
    run-tests.py python [arguments of "python3 -m unittest"]

The output of failed tests and the exit code are those of the test command. If its results cannot be read, that is a
failure too: a skipped test must not go unnoticed. The shell scripts print the same line themselves (SKIP script/<name>: ...).
Standard library only.
"""

import json
import os
import re
import subprocess
import sys
import tempfile

MODULE = "github.com/jyz002xyz/y2-remote/"


def line(kind, name, reason):
    """The line for one skipped test. Everything on one line, whatever the reason contains."""
    return f"SKIP {kind}/{' '.join(name.split())}: {' '.join(reason.split()) or 'no reason given'}"


class GoResults:
    """Reads the events of "go test -json" and prints what "go test" without -v prints."""

    def __init__(self, out):
        self.out = out
        self.output = {}  # (package, test) -> output that has not been printed
        self.skips = []

    def feed(self, text):
        if not text.startswith("{"):  # an error of the go command itself
            self.out.write(text)
            return
        e = json.loads(text)
        action, pkg, test = e["Action"], e.get("Package", ""), e.get("Test")
        if action == "build-output":
            self.out.write(e["Output"])
        elif action == "output":
            if test is not None:
                self.output.setdefault((pkg, test), []).append(e["Output"])
            elif e["Output"] != "PASS\n":
                self.output.setdefault((pkg, None), []).append(e["Output"])
        elif action == "skip" and test is not None:
            said = "".join(self.output.pop((pkg, test), []))
            m = re.search(r"^\s+\S+\.go:\d+: (.*?)(?=^\s*---|^\s+\S+\.go:\d+: |\Z)", said, re.M | re.S)
            self.skips.append(line("go", pkg.removeprefix(MODULE) + "." + test, m.group(1) if m else ""))
        elif action == "pass" and test is not None:
            self.output.pop((pkg, test), None)
        elif action == "fail" and test is not None:
            self.out.write("".join(self.output.pop((pkg, test), [])))
        elif action in ("pass", "fail", "skip"):  # the end of a package; what is left belongs to tests that did not end
            for key in [k for k in self.output if k[0] == pkg and k[1] is not None]:
                self.out.write("".join(self.output.pop(key)))
            self.out.write("".join(self.output.pop((pkg, None), [])))
        self.out.flush()

    def end(self):
        for said in self.output.values():
            self.out.write("".join(said))


def run_go(args):
    results = GoResults(sys.stdout)
    with subprocess.Popen(["go", "test", "-json", *args], stdout=subprocess.PIPE, text=True, encoding="utf-8",
                          errors="replace") as p:
        for text in p.stdout:
            results.feed(text)
    results.end()
    return p.returncode, results.skips


def tap_skips(text, file=""):
    """The skipped tests in the TAP output of node."""
    skips = []
    for m in re.finditer(r"^\s*ok \d+ - (.*?) # SKIP ?(.*)$", text, re.M):
        name, reason = (re.sub(r"\\([\\#])", r"\1", s) for s in m.groups())
        skips.append(line("js", (file + ": " if file else "") + name, reason))
    return skips


def run_js(args):
    with tempfile.TemporaryDirectory() as d:
        tap = os.path.join(d, "tap")
        code = subprocess.run(["node", "--test", "--test-reporter=spec", "--test-reporter-destination=stdout",
                               "--test-reporter=tap", "--test-reporter-destination=" + tap, *args]).returncode
        with open(tap, encoding="utf-8") as f:
            text = f.read()
    if not re.search(r"^# tests \d+$", text, re.M):
        raise ValueError("no results from node --test")
    files = [os.path.basename(a) for a in args if a.endswith(".js")]
    return code, tap_skips(text, files[0] if len(files) == 1 else "")


def run_python(args):
    import unittest

    sys.path[0] = os.getcwd()  # as with python3 -m unittest
    result = unittest.main(module=None, argv=["python3 -m unittest", *args], exit=False).result
    sys.stderr.flush()
    ok = result.wasSuccessful() and result.testsRun > 0
    return 0 if ok else 1, [line("python", test.id(), reason) for test, reason in result.skipped]


def main(argv):
    runners = {"go": run_go, "js": run_js, "python": run_python}
    if len(argv) < 2 or argv[1] not in runners:
        print(__doc__, file=sys.stderr)
        return 2
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")  # Windows: the code page may lack the characters
    code, skips = runners[argv[1]](argv[2:])
    for s in skips:
        print(s)
    return code


if __name__ == "__main__":
    sys.exit(main(sys.argv))
