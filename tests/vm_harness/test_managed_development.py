"""Hostless checks for development-source managed execution."""

import contextlib
import hashlib
import io
import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from tests.vm_harness import managed_development, runner, test_managed_regression

SOURCE = Path("/nix/store/" + "c" * 32 + "-source")


class ManagedDevelopmentTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        slot_root = Path(temporary.name) / "slots"
        slots = patch.object(runner.managed_environment.managed_capacity, "SLOT_ROOT", slot_root)
        slots.start()
        self.addCleanup(slots.stop)

    def test_dirty_checkout_uses_snapshot_not_mutable_worktree(self):
        record = test_managed_regression.receipt("native-instance", ("native_instance_scenario", *managed_development.managed.OUTER_GATES))
        record["source_revision"] = "unavailable"
        with (
            patch.object(managed_development, "snapshot", return_value=(SOURCE, test_managed_regression.DIGEST)),
            patch.object(managed_development, "evaluate", return_value=test_managed_regression.DRV) as evaluate,
            patch.object(managed_development.managed, "build", return_value=(test_managed_regression.OUTPUT, "fresh")) as build,
            patch.object(managed_development.managed, "read_receipt", return_value=record),
            contextlib.redirect_stdout(io.StringIO()) as stdout,
            contextlib.redirect_stderr(io.StringIO()),
        ):
            code = managed_development.run(
                Path("."), {}, lambda: runner.Provenance(test_managed_regression.REVISION, True, test_managed_regression.DIGEST), "native-instance",
            )
        self.assertEqual(code, 0)
        evaluate.assert_called_once_with(Path("."), {}, SOURCE, "testenv-managed-native-instance")
        build.assert_called_once_with(Path("."), {}, test_managed_regression.DRV)
        report = json.loads(stdout.getvalue())
        self.assertEqual(report["profile"], "managed_fixture_development")
        self.assertEqual(report["source_revision"], "unavailable")
        self.assertEqual(report["source_snapshot"], str(SOURCE))
        self.assertTrue(report["checkout_dirty_before_snapshot"])
        self.assertEqual(report["agent_admission"], "not_verified")
        self.assertEqual(report["host_teardown"], "not_verified")

    def test_clean_revision_receipt_cannot_substitute_for_snapshot(self):
        record = test_managed_regression.receipt("native-instance", ("native_instance_scenario", *managed_development.managed.OUTER_GATES))
        with (
            patch.object(managed_development, "snapshot", return_value=(SOURCE, test_managed_regression.DIGEST)),
            patch.object(managed_development, "evaluate", return_value=test_managed_regression.DRV),
            patch.object(managed_development.managed, "build", return_value=(test_managed_regression.OUTPUT, "fresh")),
            patch.object(managed_development.managed, "read_receipt", return_value=record),
            contextlib.redirect_stdout(io.StringIO()) as stdout,
            contextlib.redirect_stderr(io.StringIO()),
        ):
            code = managed_development.run(
                Path("."), {}, lambda: runner.Provenance(test_managed_regression.REVISION, True, test_managed_regression.DIGEST), "native-instance",
            )
        self.assertEqual(code, 1)
        self.assertEqual(json.loads(stdout.getvalue())["results"][0]["failure_stage"], "receipt")

    def test_retains_success_and_interrupted_build_reports(self):
        record = test_managed_regression.receipt("native-instance", ("native_instance_scenario", *managed_development.managed.OUTER_GATES))
        record["source_revision"] = "unavailable"
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for interrupted in (False, True):
                with (
                    self.subTest(interrupted=interrupted),
                    patch.object(managed_development, "snapshot", return_value=(SOURCE, test_managed_regression.DIGEST)),
                    patch.object(managed_development, "evaluate", return_value=test_managed_regression.DRV),
                    patch.object(managed_development.managed, "build",
                                 return_value=(test_managed_regression.OUTPUT, "fresh"),
                                 side_effect=KeyboardInterrupt if interrupted else None),
                    patch.object(managed_development.managed, "read_receipt", return_value=record),
                    contextlib.redirect_stdout(io.StringIO()) as stdout,
                    contextlib.redirect_stderr(io.StringIO()),
                ):
                    code = managed_development.run(
                        root, {}, lambda: runner.Provenance(test_managed_regression.REVISION, True, test_managed_regression.DIGEST),
                        "native-instance", retain=True,
                    )
                self.assertEqual(code, int(interrupted))
                copies = list(root.glob(".vm-harness-results/managed-*/managed-report.json"))
                self.assertEqual(len(copies), 2 if interrupted else 1)
                self.assertIn(stdout.getvalue(), [path.read_text() for path in copies])
                report = json.loads(stdout.getvalue())
                if interrupted:
                    self.assertEqual(report["results"][0]["failure_stage"], "build")
                self.assertEqual(report["host_teardown"], "not_verified")

    def test_snapshot_archives_and_checks_materialized_source(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / "source"
            source.mkdir()
            lock = source / "flake.lock"
            lock.write_bytes(b"locked")
            archive = json.dumps({"path": str(SOURCE), "inputs": {}})
            with (
                patch.object(managed_development.managed_process, "capture_client",
                             return_value=subprocess.CompletedProcess([], 0, archive, "")) as capture,
                patch.object(managed_development.managed, "store_path", return_value=str(source)) as validate,
            ):
                snapshot, digest = managed_development.snapshot(root, {})
                self.assertEqual(snapshot, source)
                self.assertEqual(digest, hashlib.sha256(b"locked").hexdigest())
                validate.assert_called_once_with(str(SOURCE))
                capture.assert_called_once_with(
                    ["nix", "flake", "archive", "--json", "--no-update-lock-file", "--no-write-lock-file", "."],
                    cwd=root, env={}, timeout=600,
                )
                lock.unlink()
                source.rmdir()
                with self.assertRaises(FileNotFoundError):
                    managed_development.snapshot(root, {})

    def test_snapshot_rejects_non_store_path(self):
        with (
            patch.object(managed_development.managed_process, "capture_client", return_value=subprocess.CompletedProcess(
                [], 0, '{"path":"/tmp/not-store"}', "",
            )),
            self.assertRaises(ValueError),
        ):
            managed_development.snapshot(Path("."), {})

    def test_evaluation_pins_path_and_disables_lock_writes(self):
        with patch.object(managed_development.managed_process, "capture_client", return_value=subprocess.CompletedProcess(
            [], 0, test_managed_regression.DRV, "",
        )) as run:
            self.assertEqual(managed_development.evaluate(Path("."), {}, SOURCE, "fixed"), test_managed_regression.DRV)
        command = run.call_args.args[0]
        self.assertIn(f"path:{SOURCE}#fixed.drvPath", command)
        self.assertIn("--no-write-lock-file", command)
        self.assertIn("--no-update-lock-file", command)

    def test_snapshot_and_evaluation_interruptions_retain_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for stage in ("source", "evaluate"):
                with (
                    self.subTest(stage=stage),
                    patch.object(managed_development, "snapshot",
                                 return_value=(SOURCE, test_managed_regression.DIGEST),
                                 side_effect=KeyboardInterrupt if stage == "source" else None),
                    patch.object(managed_development, "evaluate", side_effect=KeyboardInterrupt),
                    patch.object(managed_development.managed, "build") as build,
                    contextlib.redirect_stdout(io.StringIO()) as stdout,
                    contextlib.redirect_stderr(io.StringIO()),
                ):
                    code = managed_development.run(
                        root, {}, lambda: runner.Provenance(test_managed_regression.REVISION, True, test_managed_regression.DIGEST),
                        "native-instance", retain=True,
                    )
                self.assertEqual(code, 1)
                report = json.loads(stdout.getvalue())
                self.assertEqual(report["results"][0]["failure_stage"], stage)
                self.assertEqual(report["host_teardown"], "not_verified")
                build.assert_not_called()
                self.assertIn(stdout.getvalue(), [
                    path.read_text() for path in root.glob(".vm-harness-results/managed-*/managed-report.json")
                ])

    def test_dispatch_only_allows_managed_scenarios(self):
        with (
            patch.object(managed_development, "collect", return_value={"status": "pass"}) as run,
            patch.object(runner.managed_regression, "finish", return_value=0) as finish,
            contextlib.redirect_stderr(io.StringIO()),
        ):
            self.assertEqual(runner.main(["managed-development", "native-instance"]), 0)
            for scenario in ("smoke", "full-stack", "native-oci"):
                with self.subTest(scenario=scenario), self.assertRaises(SystemExit):
                    runner.main(["managed-development", scenario])
        run.assert_called_once()
        self.assertTrue(finish.call_args.kwargs["retain"])
        self.assertEqual(finish.call_args.args[1]["client_scratch_cleanup"], "pass")


if __name__ == "__main__":
    unittest.main()
