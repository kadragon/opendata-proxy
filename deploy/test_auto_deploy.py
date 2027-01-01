import errno
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import DEFAULT, patch

import auto_deploy as deploy


class Checks(unittest.TestCase):
    def setUp(self):
        success = dict(status="completed", conclusion="success", head_sha="abc")
        self.workflow = dict(success, path=".github/workflows/ci.yml",
                             event="push", head_branch="main")
        self.check = dict(success, app={"slug": "github-actions"}, name="ci")
        self.status = dict(total_count=0, state="pending")
        self.checks = dict(total_count=1, check_runs=[self.check])

    def passed(self):
        workflows = dict(total_count=1, workflow_runs=[self.workflow])
        with patch.object(deploy, "api", side_effect=[workflows, self.status, self.checks]):
            return deploy.ci_passed("abc")

    def test_ci_required_for_exact_main_push(self):
        self.assertTrue(self.passed())
        for field, value in (("event", "pull_request"), ("head_branch", "feature"),
                             ("head_sha", "other"), ("status", "queued"),
                             ("conclusion", "failure")):
            with patch.dict(self.workflow, {field: value}):
                self.assertFalse(self.passed())

    def test_all_checks_required(self):
        with patch.dict(self.status, total_count=1):
            self.assertFalse(self.passed())
        with patch.dict(self.checks, total_count=2):
            self.assertFalse(self.passed())
        for change in (dict(status="in_progress"), dict(conclusion="failure"),
                       dict(name="other"), dict(app={"slug": "other"}), dict(head_sha="other")):
            with patch.dict(self.check, change):
                self.assertFalse(self.passed())

    def test_health_requires_both_endpoints(self):
        unavailable = '{"status":"ok"}\n503'
        for bad, response in (("local", unavailable), ("public", unavailable),
                              ("public", '{"status":"degraded"}\n200')):
            def fake_run(*args, **kwargs):
                if args[0] == "docker":
                    return ""
                endpoint = "public" if args[-1].startswith("https") else "local"
                return response if endpoint == bad else '{"status":"ok"}\n200'

            with patch.object(deploy, "run", fake_run), patch("time.sleep"):
                with self.assertRaises(RuntimeError):
                    deploy.rebuild()

    def test_health_recovers_after_invalid_json(self):
        local = "http://127.0.0.1:18081/health"
        public = "https://opendata-proxy.kadragon.work/health"
        urls = []
        responses = iter(['<html>starting</html>\n200', '{"status":"ok"}\n200', '{"status":"ok"}\n200'])

        def fake_run(*args, **kwargs):
            if args[:2] == ("docker", "compose"):
                return ""
            self.assertEqual(args[0], "curl")
            urls.append(args[-1])
            return next(responses)

        with patch.object(deploy, "run", fake_run), patch("time.sleep"):
            deploy.rebuild()
        self.assertEqual(urls, [local, local, public])


class Release(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.addCleanup(os.chdir, Path.cwd())
        os.chdir(tmp.name)
        Path("origin").mkdir()
        self.origin("init", "-b", "main", ".")
        self.origin("config", "user.email", "test@example.org")
        self.origin("config", "user.name", "Test")
        self.before = self.commit("docker-compose.yaml")
        deploy.run("git", "clone", "origin", "src")
        Path("docker-compose.yaml").write_text("initial")
        self.build = self.mock("rebuild")
        self.ci = self.mock("ci_passed")

    def mock(self, name):
        p = patch.object(deploy, name)
        self.addCleanup(p.stop)
        return p.start()

    def origin(self, *args):
        return deploy.run("git", "-C", "origin", *args)

    def commit(self, name, content="initial"):
        Path("origin", name).write_text(content)
        self.origin("add", name)
        self.origin("-c", "commit.gpgsign=false", "commit", "-m", "release")
        return self.origin("rev-parse", "HEAD")

    def test_no_change_and_compose_stop_before_ci(self):
        deploy.deploy()
        self.commit("docker-compose.yaml", "changed")
        with self.assertRaisesRegex(SystemExit, "Compose"):
            deploy.deploy()
        self.ci.assert_not_called()
        self.build.assert_not_called()

    def test_local_edits_block_release(self):
        self.commit("first")
        Path("src/local.txt").write_text("uncommitted")
        with self.assertRaisesRegex(SystemExit, "clean and on main"):
            deploy.deploy()
        self.assertEqual(deploy.git("rev-parse", "HEAD"), self.before)
        self.build.assert_not_called()

    def test_pending_then_new_push_during_ci(self):
        checked = self.commit("first")
        self.ci.return_value = False
        deploy.deploy()
        self.build.assert_not_called()
        self.assertEqual(deploy.git("rev-parse", "HEAD"), self.before)
        self.ci.side_effect = lambda sha: bool(self.commit("second"))
        deploy.deploy()
        self.ci.assert_called_with(checked)
        self.assertEqual(deploy.git("rev-parse", "HEAD"), checked)
        self.build.assert_called_once()

    def test_failed_release_rolls_back_and_pauses(self):
        self.commit("first")
        self.build.side_effect = [subprocess.CalledProcessError(1, "compose"), None]
        with self.assertRaisesRegex(SystemExit, "rollback complete"):
            deploy.deploy()
        self.assertEqual(deploy.git("rev-parse", "HEAD"), self.before)
        self.assertEqual(self.build.call_count, 2)
        with self.assertRaisesRegex(SystemExit, "clean and on main"):
            deploy.deploy()

    def test_failed_rollback_retains_previous_commit(self):
        self.commit("first")
        self.build.side_effect = RuntimeError("unhealthy")
        with self.assertRaises(RuntimeError):
            deploy.deploy()
        self.assertEqual(deploy.PENDING.read_text().strip(), self.before)
        with self.assertRaisesRegex(SystemExit, "interrupted"):
            deploy.deploy()


class Alerts(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.addCleanup(os.chdir, Path.cwd())
        os.chdir(tmp.name)
        p = patch.object(subprocess, "Popen")
        self.addCleanup(p.stop)
        self.send = p.start()
        self.send.return_value.wait.return_value = 0

    def finish(self, outcome=None):
        with patch.object(deploy, "deploy", side_effect=outcome):
            if outcome is None:
                deploy.main()
                return
            with self.assertRaises(SystemExit) as stopped:
                deploy.main()
        expected = outcome.code if isinstance(outcome, SystemExit) else deploy.ERROR
        self.assertEqual(stopped.exception.code, expected)

    def test_each_reason_sent_once_until_success(self):
        for reason in ("review abc", "review abc", "review def"):
            self.finish(SystemExit(reason))
        self.assertEqual(self.send.call_count, 2)
        self.assertIn("review def", self.send.call_args.args[0][-1])
        self.finish()
        self.finish(SystemExit("review def"))
        self.assertEqual(self.send.call_count, 3)

    def test_transient_error_sent_when_repeated(self):
        self.finish(RuntimeError("secret"))
        self.finish()
        self.finish(RuntimeError("secret"))
        self.send.assert_not_called()
        self.finish(RuntimeError("secret"))
        self.finish(RuntimeError("secret"))
        self.send.assert_called_once()
        self.assertNotIn("secret", self.send.call_args.args[0][-1])

    def test_errors_between_blocked_runs_do_not_resend(self):
        blocked = SystemExit("review abc")
        for outcome in (blocked, RuntimeError(), blocked, RuntimeError(), blocked):
            self.finish(outcome)
        self.send.assert_called_once()

    def test_error_during_deployment_sent_at_once(self):
        deploy.PENDING.write_text("abc")
        self.finish(RuntimeError())
        self.send.assert_called_once()

    def test_failed_alert_keeps_exit_and_retries(self):
        self.send.side_effect = [FileNotFoundError(), DEFAULT]
        self.finish(SystemExit("review abc"))
        self.finish(SystemExit("review abc"))
        self.assertEqual(self.send.call_count, 2)

    def test_failed_launch_retried_after_recovery(self):
        self.send.side_effect = [FileNotFoundError(), PermissionError(), DEFAULT]
        self.finish(SystemExit("review abc"))
        self.finish()
        self.finish()
        self.finish()
        self.assertEqual(self.send.call_count, 3)
        for call in self.send.call_args_list:
            self.assertIn("review abc", call.args[0][-1])
        self.assertFalse(deploy.ALERTED.exists())

    def test_sent_but_record_failed_does_not_resend(self):
        reason = SystemExit("review abc")
        replace = Path.replace

        def fail_after_send(path, target):
            if self.send.called:
                raise OSError("disk full")
            return replace(path, target)

        with patch.object(Path, "replace", fail_after_send):
            self.finish(reason)
        self.send.assert_called_once()
        self.finish(reason)
        self.assertIn("unknown: review abc", deploy.ALERTED.read_text().splitlines())
        self.finish()
        self.finish()
        self.send.assert_called_once()
        self.assertIn("past unknown: review abc", deploy.ALERTED.read_text().splitlines())

    def test_ambiguous_delivery_held_across_recovery(self):
        process = self.send.return_value
        process.wait.side_effect = [subprocess.TimeoutExpired("hermes", 90), 1, 0]
        for reason in ("review abc", "review def"):
            self.finish(SystemExit(reason))
            self.finish(SystemExit(reason))
        self.finish()
        self.finish()
        process.kill.assert_called_once()
        self.assertEqual(self.send.call_count, 2)
        self.finish(SystemExit("review abc"))
        self.assertEqual(self.send.call_count, 3)
        self.assertIn("review abc", self.send.call_args.args[0][-1])
        self.assertEqual(set(deploy.ALERTED.read_text().splitlines()),
                         {"past unknown: review abc", "past unknown: review def", "review abc"})

    def test_launch_error_restores_queue_without_another_write(self):
        save = deploy.save_alerts

        def disk_full_after_launch(entries):
            if self.send.called:
                raise OSError(errno.ENOSPC, "disk full")
            save(entries)

        self.send.side_effect = [OSError(errno.ENOEXEC, "exec format error"), DEFAULT]
        with patch.object(deploy, "save_alerts", disk_full_after_launch):
            self.finish(SystemExit("review abc"))
        self.assertEqual(deploy.ALERTED.read_text(), "retry: review abc")
        self.finish()
        self.assertEqual(self.send.call_count, 2)
        self.assertFalse(deploy.ALERTED.exists())

    def test_failed_directory_sync_restores_queue_before_launch(self):
        deploy.ALERTED.write_text("retry: review abc")
        with patch.object(deploy, "sync_directory", side_effect=[OSError(), None]):
            self.finish()
        self.send.assert_not_called()
        self.assertEqual(deploy.ALERTED.read_text(), "retry: review abc")
        self.finish()
        self.send.assert_called_once()

    def test_failed_initial_record_blocks_send_and_keeps_stop_reason(self):
        with patch.object(Path, "replace", side_effect=OSError("disk full")):
            self.finish(SystemExit("review abc"))
        self.send.assert_not_called()
        self.assertFalse(deploy.ALERTED.exists())

    def test_failed_reservation_preserves_queue_and_blocks_send(self):
        deploy.ALERTED.write_text("retry: review abc")
        with patch.object(Path, "replace", side_effect=OSError("disk full")):
            self.finish()
        self.send.assert_not_called()
        self.assertEqual(deploy.ALERTED.read_text(), "retry: review abc")
        self.finish()
        self.send.assert_called_once()

    def test_legacy_state_and_retry_with_different_stop(self):
        deploy.ALERTED.write_text(f"review abc\nunsent: {deploy.ERROR}")
        self.send.side_effect = [FileNotFoundError(), DEFAULT]
        self.finish(RuntimeError())
        self.finish(SystemExit("review abc"))
        self.assertEqual(self.send.call_count, 2)
        for call in self.send.call_args_list:
            self.assertIn(deploy.ERROR, call.args[0][-1])
        self.assertEqual(set(deploy.ALERTED.read_text().splitlines()),
                         {"review abc", deploy.ERROR})
