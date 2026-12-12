"""Hostless checks for managed client scratch and ambient configuration."""

import contextlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from tests.vm_harness import managed_environment, runner


class ManagedEnvironmentTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        slot_root = Path(temporary.name) / "slots"
        slots = patch.object(runner.managed_environment.managed_capacity, "SLOT_ROOT", slot_root)
        slots.start()
        self.addCleanup(slots.stop)

    def test_overlapping_invocations_have_private_disjoint_scratch(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            canary = home / ".gitconfig"
            canary.write_text("host config sentinel")
            inherited = {
                "HOME": str(home), "PATH": os.environ["PATH"],
                "NIX_CONFIG": "sandbox = false",
                "NIX_REMOTE": "ssh://foreign", "SSH_AUTH_SOCK": "/foreign",
                "XDG_CONFIG_HOME": str(home), "GIT_CONFIG_GLOBAL": str(canary),
                "INCUS_SOCKET": "/foreign", "TMPDIR": str(home),
            }
            clean = runner.clean_environment(inherited)
            with (
                managed_environment.isolated_client(clean) as first,
                managed_environment.isolated_client(clean) as second,
            ):
                for name in ("HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME",
                             "XDG_DATA_HOME", "XDG_STATE_HOME", "TMPDIR"):
                    self.assertNotEqual(first[name], second[name])
                    self.assertEqual(Path(first[name]).stat().st_mode & 0o777, 0o700)
                    self.assertEqual(Path(second[name]).stat().st_mode & 0o777, 0o700)
                for env in (first, second):
                    for name in ("NIX_CONFIG", "SSH_AUTH_SOCK", "INCUS_SOCKET"):
                        self.assertNotIn(name, env)
                    self.assertEqual(env["NIX_REMOTE"], "daemon")
                    self.assertEqual(env["GIT_CONFIG_GLOBAL"], "/dev/null")
                    self.assertEqual(env["GIT_CONFIG_NOSYSTEM"], "1")
                    self.assertEqual(env["GIT_TERMINAL_PROMPT"], "0")
                    self.assertEqual(Path(env["NIX_USER_CONF_FILES"]).read_bytes(), b"")
                    subprocess.run(
                        [sys.executable, "-c",
                         "import os; from pathlib import Path; "
                         "Path(os.environ['HOME'], 'sentinel').write_text('local')"],
                        env=env, check=True,
                    )
                self.assertEqual(canary.read_text(), "host config sentinel")
                self.assertFalse((home / "sentinel").exists())
            self.assertFalse(Path(first["HOME"]).exists())
            self.assertFalse(Path(second["HOME"]).exists())

    def test_cli_publishes_after_observing_scratch_absence(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            observed = []

            def collect(_root, env, _provenance, _scenario):
                observed.append(Path(env["HOME"]).parent)
                self.assertEqual(observed[0].parent, runner.managed_environment.managed_capacity.SLOT_ROOT)
                self.assertTrue(observed[0].is_dir())
                return {"status": "pass", "host_teardown": "not_verified"}

            with (
                patch.object(runner, "ROOT", root),
                patch.object(runner.managed_regression, "collect_scenario", side_effect=collect),
                contextlib.redirect_stdout(io.StringIO()) as stdout,
                contextlib.redirect_stderr(io.StringIO()),
            ):
                self.assertEqual(runner.main(["managed-test", "native-instance"]), 0)
            report = json.loads(stdout.getvalue())
            self.assertEqual(report["client_scratch_cleanup"], "pass")
            self.assertEqual(report["host_teardown"], "not_verified")
            self.assertFalse(observed[0].exists())
            retained = next(root.glob(".vm-harness-results/managed-*/managed-report.json"))
            self.assertEqual(retained.read_text(), stdout.getvalue())

    def test_residual_scratch_cannot_be_reported_as_success(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            home = root / "home"
            home.mkdir()
            with patch.object(managed_environment, "isolated_client",
                              return_value=contextlib.nullcontext({"HOME": str(home)})):
                report = managed_environment.collect_with_cleanup(
                    {}, lambda _env: {"status": "pass", "host_teardown": "not_verified"},
                    profile="managed_fixture_scenario", targets=("fixed",),
                )
            self.assertEqual(report["status"], "fail")
            self.assertEqual(report["failure_stage"], "client_cleanup")
            self.assertEqual(report["client_scratch_cleanup"], "fail")
            self.assertEqual(report["host_teardown"], "not_verified")
            self.assertTrue(home.exists())

    def test_interrupted_collection_still_observes_cleanup(self):
        def interrupted(_env):
            raise KeyboardInterrupt

        report = managed_environment.collect_with_cleanup(
            {}, interrupted, profile="managed_fixture_development", targets=("fixed",),
        )
        self.assertEqual(report["status"], "fail")
        self.assertEqual(report["client_scratch_cleanup"], "pass")
        self.assertEqual(report["results"], [{"target": "fixed", "status": "not_run"}])

    def test_busy_capacity_does_not_start_collection(self):
        capacity = managed_environment.managed_capacity
        with (
            capacity.acquire(), capacity.acquire(),
            patch.object(managed_environment, "isolated_client") as isolated,
        ):
            report = managed_environment.collect_with_cleanup(
                {}, lambda _env: self.fail("collection must not start"),
                profile="managed_fixture_scenario", targets=("fixed",),
            )
            isolated.assert_not_called()
        self.assertEqual(report["status"], "fail")
        self.assertEqual(report["failure_stage"], "client_capacity")
        self.assertEqual(report["client_slot"], "busy")
        self.assertEqual(report["client_scratch_cleanup"], "not_verified")
        self.assertEqual(report["agent_admission"], "not_verified")

    def test_exception_removes_only_owned_scratch(self):
        with (
            self.assertRaises(RuntimeError),
            managed_environment.isolated_client({}) as env,
        ):
            root = Path(env["HOME"]).parent
            raise RuntimeError("synthetic failure")
        self.assertFalse(root.exists())


if __name__ == "__main__":
    unittest.main()
