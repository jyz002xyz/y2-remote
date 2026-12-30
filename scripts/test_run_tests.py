"""Tests for run-tests.py (the line for each skipped test, and that a failure stays a failure).

Run: make test-runner
"""

import importlib.util
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
import unittest.mock

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "run-tests.py")
spec = importlib.util.spec_from_file_location("run_tests", SCRIPT)
run_tests = importlib.util.module_from_spec(spec)
spec.loader.exec_module(run_tests)


def run(kind, *args, cwd):
    p = subprocess.run([sys.executable, SCRIPT, kind, *args], cwd=cwd, capture_output=True, text=True)
    return p.returncode, p.stdout, p.stderr


def skips(out):
    return [s for s in out.splitlines() if s.startswith("SKIP ")]


class Files(unittest.TestCase):
    def setUp(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        self.dir = d.name

    def write(self, name, text):
        with open(os.path.join(self.dir, name), "w", encoding="utf-8") as f:
            f.write(text)


class GoEvents(unittest.TestCase):
    def feed(self, *events):
        out = io.StringIO()
        r = run_tests.GoResults(out)
        for e in events:
            r.feed(e if isinstance(e, str) else json.dumps(e) + "\n")
        r.end()
        return out.getvalue(), r.skips

    def test_skip_is_named_and_passed_output_is_dropped(self):
        pkg = run_tests.MODULE + "ipc/conffile"
        out, skipped = self.feed(
            {"Action": "output", "Package": pkg, "Test": "TestA", "Output": "=== RUN   TestA\n"},
            {"Action": "output", "Package": pkg, "Test": "TestA", "Output": "    a_test.go:1: no\n        tmux\n"},
            {"Action": "output", "Package": pkg, "Test": "TestA", "Output": "--- SKIP: TestA (0.00s)\n"},
            {"Action": "skip", "Package": pkg, "Test": "TestA"},
            {"Action": "output", "Package": pkg, "Test": "TestB", "Output": "    b_test.go:1: chatter\n"},
            {"Action": "pass", "Package": pkg, "Test": "TestB"},
            {"Action": "output", "Package": pkg, "Output": "PASS\n"},
            {"Action": "output", "Package": pkg, "Output": "ok  \tpkg\t0.1s\n"},
            {"Action": "pass", "Package": pkg})
        self.assertEqual(skipped, ["SKIP go/ipc/conffile.TestA: no tmux"])
        self.assertEqual(out, "ok  \tpkg\t0.1s\n")

    def test_failures_and_crashes_are_shown(self):
        out, skipped = self.feed(
            "go: cannot find module\n",
            {"Action": "build-output", "ImportPath": "p", "Output": "x.go:1: syntax error\n"},
            {"Action": "output", "Package": "p", "Test": "TestA", "Output": "    a_test.go:1: wrong\n"},
            {"Action": "fail", "Package": "p", "Test": "TestA"},
            {"Action": "output", "Package": "p", "Test": "TestB", "Output": "panic: boom\n"},
            {"Action": "output", "Package": "p", "Output": "FAIL\tp\t0.1s\n"},
            {"Action": "fail", "Package": "p"},
            {"Action": "output", "Package": "q", "Test": "TestC", "Output": "cut off\n"})
        for s in ("cannot find module", "syntax error", "wrong", "panic: boom", "FAIL\tp", "cut off"):
            self.assertIn(s, out)
        self.assertEqual(skipped, [])

    def test_a_package_without_tests_is_no_skipped_test(self):
        out, skipped = self.feed(
            {"Action": "output", "Package": "p", "Output": "?   \tp\t[no test files]\n"},
            {"Action": "skip", "Package": "p"})
        self.assertEqual((out, skipped), ("?   \tp\t[no test files]\n", []))

    def test_unreadable_results_are_an_error(self):
        with self.assertRaises(ValueError):
            self.feed('{"Action": "ou')


@unittest.skipUnless(shutil.which("go"), "no go")
class Go(Files):
    def test_run(self):
        self.write("go.mod", "module example.net/m\n\ngo 1.21\n")
        self.write("a_test.go", 'package m\n\nimport "testing"\n\nfunc TestS(t *testing.T) { t.Run("x", func(t *testing.T) { t.Skip("not here") }) }\n')
        env = os.environ | {"GOWORK": "off", "GOFLAGS": "-mod=mod"}
        with unittest.mock.patch.dict(os.environ, env):
            code, out, err = run("go", "./...", cwd=self.dir)
            self.assertEqual((code, skips(out)), (0, ["SKIP go/example.net/m.TestS/x: not here"]), err)
            self.write("b_test.go", 'package m\n\nimport "testing"\n\nfunc TestF(t *testing.T) { t.Fatal("wrong") }\n')
            code, out, _ = run("go", "./...", cwd=self.dir)
            self.assertEqual(code, 1)
            self.assertIn("b_test.go:5: wrong", out)
            self.write("b_test.go", "package m\n\nfunc broken( {\n")
            code, out, err = run("go", "./...", cwd=self.dir)
            self.assertNotEqual(code, 0)
            self.assertIn("b_test.go:3", out + err)


@unittest.skipUnless(shutil.which("node"), "no node")
class Js(Files):
    def test_run(self):
        self.write("a.test.js", "const test = require('node:test');\ntest('a # b', (t) => t.skip('not here'));\ntest('c', () => {});\n")
        code, out, err = run("js", "a.test.js", cwd=self.dir)
        self.assertEqual((code, skips(out)), (0, ["SKIP js/a.test.js: a # b: not here"]), err)
        self.write("b.test.js", "require('node:test')('f', () => { throw new Error('wrong'); });\n")
        code, out, _ = run("js", "b.test.js", cwd=self.dir)
        self.assertEqual(code, 1)
        self.assertIn("wrong", out)


class Python(Files):
    def test_run(self):
        self.write("test_a.py", "import unittest\n\n\nclass A(unittest.TestCase):\n    @unittest.skip('not here')\n    def test_s(self):\n        pass\n\n    def test_p(self):\n        pass\n")
        code, out, err = run("python", "discover", "-p", "test_a.py", cwd=self.dir)
        self.assertEqual((code, skips(out)), (0, ["SKIP python/test_a.A.test_s: not here"]), err)
        self.write("test_b.py", "import unittest\n\n\nclass B(unittest.TestCase):\n    def test_f(self):\n        self.fail('wrong')\n")
        code, _, err = run("python", "discover", "-p", "test_b.py", cwd=self.dir)
        self.assertEqual(code, 1)
        self.assertIn("wrong", err)
        self.assertEqual(run("python", "discover", "-p", "none*.py", cwd=self.dir)[0] != 0, True)


class Usage(unittest.TestCase):
    def test_unknown_kind(self):
        self.assertEqual(run("ruby", cwd=".")[0], 2)


if __name__ == "__main__":
    unittest.main()
