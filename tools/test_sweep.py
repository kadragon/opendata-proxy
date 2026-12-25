import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

TOOLS = Path(__file__).parent
DOCS = ("architecture", "conventions", "delegation", "eval-criteria", "runbook", "workflows")
CHECK_ERROR = "check could not run"
GIN_LOGGERS = ("r := gin.Default()", "r.Use(gin.Logger())",
               "r.Use(gin.LoggerWithWriter(os.Stdout))",
               "r.Use(gin.LoggerWithConfig(gin.LoggerConfig{}))",
               "r.Use(gin.LoggerWithFormatter(f))")


class SweepTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name) / "repo"
        self.bin = Path(tmp.name) / "bin"
        self.bin.mkdir()
        for name in ("sweep.sh", "keylog/main.go"):
            self.write(f"tools/{name}", (TOOLS / name).read_text())
        self.write("AGENTS.md", "rules\n")
        for doc in DOCS:
            self.write(f"docs/{doc}.md", "doc\n")
        self.write("internal/services/a.go", "package services\n\nvar A = ServiceSpec{}\n")
        self.main()
        # The project's own tests are not under test here, and would be slow.
        self.stub("go", f"[ \"$1\" = test ] || exec '{shutil.which('go')}' \"$@\"")
        self.stub("gofmt", "exit 0")

    def write(self, name, text):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def main(self, line=""):
        self.write("cmd/server/main.go", "package main\n\nfunc main() {\n"
                   f"\tr.Use(proxy.AuthMiddleware(k))\n\t{line}\n}}\n")

    def stub(self, name, body):
        path = self.bin / name
        path.write_text(f"#!/bin/bash\n{body}\n")
        path.chmod(0o755)

    def fail_grep(self, argument):
        """Make only the grep call whose arguments contain `argument` exit 2."""
        self.stub("grep", f"case \"$*\" in *'{argument}'*) exit 2;; esac\n"
                          f"exec '{shutil.which('grep')}' \"$@\"")

    def sweep(self):
        env = dict(os.environ, PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}")
        result = subprocess.run(["bash", str(self.root / "tools/sweep.sh")], env=env,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        return result.returncode, result.stdout

    def test_clean_tree_passes(self):
        code, output = self.sweep()
        self.assertEqual(code, 0, output)

    def test_harmless_code_passes(self):
        for line in ('http.Error(w, "missing serviceKey", 400)',
                     'serviceKeyErr.Error()',
                     'logger.Info("a", "k", redactKey(serviceKey))',
                     's.logger.Warn("a", "k", scrubServiceKey(authKey))',
                     'slog.Info("a", "k", redactKey(serviceKey))',
                     'slog.Info("a",\n\t\t"k", redactKey(\n\t\t\tserviceKey,\n\t\t))',
                     'slog.Info("a",\n\t\t"k", proxy.scrubServiceKey(trim(raw), serviceKey))',
                     'slog.Info("a",\n\t\t"serviceKey", redactKey(serviceKey))',
                     'slog.Info("a",\n\t\tslog.String("serviceKey", redactKey(serviceKey)))',
                     'slog.Info("a",\n\t\t"k", 1)\n\tuse(serviceKey)',
                     'log := slog.With("serviceKey", redactKey(serviceKey))',
                     'slog.With("k", redactKey(serviceKey)).Info("a", "k", scrubServiceKey(raw))',
                     'slog.Log(ctx, slog.LevelInfo, "a", "k", redactKey(serviceKey))',
                     'slog.LogAttrs(ctx, slog.LevelInfo, "a", slog.String("k", redactKey(serviceKey)))'):
            with self.subTest(line=line):
                self.main(line)
                code, output = self.sweep()
                self.assertEqual(code, 0, output)

    def test_testing_diagnostics_pass(self):
        self.write("internal/proxy/a_test.go", 'package proxy\nfunc TestKey(t *testing.T) {\n'
                   't.Error("missing serviceKey")\nt.Log("checking authKey")\n}\n')
        code, output = self.sweep()
        self.assertEqual(code, 0, output)

    def test_leaks_fail(self):
        for line in ('audit.Printf("%s", serviceKey)',
                     's.Logger.Fatal(authKey)',
                     'reqLogger.Panicln(serviceKey)',
                     'logger.Info("a", "k", serviceKey)',
                     's.logger.Warn("a", "k", authKey)',
                     'audit.Debug("a", "k", serviceKey)',
                     'slog.Info("a", "k", serviceKey)',
                     'slog.Info("a",\n\t\t"k", serviceKey)',
                     'log.Printf(\n\t\t"%s :) %s",\n\t\tredactKey(serviceKey),\n\t\tcfg.authKey,\n\t)',
                     'slog.Info("a",\n\t\t"k", os.Getenv("AUTH_API_KEY"))',
                     'slog.Info("a",\n\t\t"k", redactKey(raw), "url", "?serviceKey="+raw)',
                     'log.Printf("safe=%s ?serviceKey=%s", redactKey(other), raw)',
                     'slog.Info("a",\n\t\tserviceKey, redactKey(serviceKey))',
                     'slog.With("k", serviceKey)',
                     'slog.With("k", serviceKey).Info("a")',
                     'slog.With("k", 1).Info("a", "k", serviceKey)',
                     'slog.Default().With("k", 1).WithGroup("g").Warn("a", "k", serviceKey)',
                     'slog.Log(ctx, slog.LevelInfo, "a", "k", serviceKey)',
                     'slog.LogAttrs(ctx, slog.LevelInfo, "a", slog.String("k", serviceKey))',
                     *GIN_LOGGERS):
            with self.subTest(line=line):
                self.main(line)
                code, output = self.sweep()
                self.assertEqual(code, 1, output)
                self.assertIn(line, output)
                self.assertNotIn(CHECK_ERROR, output)

    def test_aliased_gin_logger_fails(self):
        self.write("internal/proxy/a.go", 'package proxy\nimport g "github.com/gin-gonic/gin"\n'
                   'func a() { r.Use(g.Logger()) }\n')
        code, output = self.sweep()
        self.assertEqual(code, 1, output)
        self.assertIn("internal/proxy/a.go", output)
        self.assertNotIn(CHECK_ERROR, output)

    def test_gin_loggers_in_internal_fail(self):
        for line in GIN_LOGGERS:
            with self.subTest(line=line):
                self.write("internal/proxy/a.go", f"package proxy\n\nfunc a() {{\n\t{line}\n}}\n")
                code, output = self.sweep()
                self.assertEqual(code, 1, output)
                self.assertIn(line, output)
                self.assertNotIn(CHECK_ERROR, output)

    def test_failing_go_run_fails(self):
        self.stub("go", '[ "$1" = test ] || exit 127')
        code, output = self.sweep()
        self.assertEqual(code, 1, output)
        self.assertIn(CHECK_ERROR, output)

    def test_unparsable_code_fails(self):
        self.main('slog.Info("a", "k", serviceKey')
        code, output = self.sweep()
        self.assertEqual(code, 1, output)
        self.assertIn(CHECK_ERROR, output)

    def test_failing_grep_fails(self):
        for argument in ("gin.Default()", r"gin\.Logger"):
            with self.subTest(argument=argument):
                self.fail_grep(argument)
                code, output = self.sweep()
                self.assertEqual(code, 1, output)
                self.assertIn(CHECK_ERROR, output)

    def test_failing_gofmt_fails(self):
        self.stub("gofmt", "exit 127")
        code, output = self.sweep()
        self.assertEqual(code, 1, output)
        self.assertIn(CHECK_ERROR, output)

    def test_failing_spec_count_fails(self):
        self.fail_grep("-c ServiceSpec")
        code, output = self.sweep()
        self.assertEqual(code, 1, output)
        self.assertIn(CHECK_ERROR, output)

    def test_file_without_spec_fails(self):
        self.write("internal/services/b.go", "package services\n")
        code, output = self.sweep()
        self.assertEqual(code, 1, output)
        self.assertIn("found 0", output)
        self.assertNotIn(CHECK_ERROR, output)


if __name__ == "__main__":
    unittest.main()
