"""Hostless checks for durable, private managed-report copies."""

import contextlib
import io
import json
import os
import stat
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from tests.vm_harness import managed_regression, managed_reports, runner


class ManagedReportTests(unittest.TestCase):
    def test_unique_private_reports(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            report = {"profile": "managed_fixture_scenario", "status": "fail"}
            first = managed_reports.retain(root, report)
            second = managed_reports.retain(root, report)
            self.assertNotEqual(first, second)
            self.assertEqual(json.loads(first.read_text()), report)
            self.assertEqual(stat.S_IMODE(first.stat().st_mode), 0o600)
            self.assertEqual(stat.S_IMODE(first.parent.stat().st_mode), 0o700)

    def test_rejects_symlink_public_directory_and_oversize(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            target = root / "foreign"
            target.mkdir()
            output = root / ".vm-harness-results"
            output.symlink_to(target, target_is_directory=True)
            with self.assertRaises(OSError):
                managed_reports.retain(root, {})
            self.assertEqual(list(target.iterdir()), [])
            output.unlink()
            output.mkdir()
            os.chmod(output, 0o755)
            with self.assertRaises(ValueError):
                managed_reports.retain(root, {})
            with self.assertRaises(ValueError):
                managed_reports.retain(root, {"large": "x" * managed_reports.MAX_BYTES})

    def test_source_failure_retained_without_vm_execution(self):
        with (
            tempfile.TemporaryDirectory() as temporary,
            patch.object(managed_regression, "evaluate") as evaluate,
            contextlib.redirect_stdout(io.StringIO()) as stdout,
            contextlib.redirect_stderr(io.StringIO()),
        ):
            root = Path(temporary)
            code = managed_regression.run(
                root, {}, lambda: runner.Provenance("a" * 40, True, "b" * 64),
                retain=True,
            )
            self.assertEqual(code, 1)
            path = next(root.glob(".vm-harness-results/managed-*/managed-report.json"))
            self.assertEqual(json.loads(path.read_text()), json.loads(stdout.getvalue()))
            evaluate.assert_not_called()

    def test_retention_failure_is_not_success(self):
        report = {"status": "pass", "host_teardown": "not_verified"}
        with (
            patch.object(managed_reports, "retain", side_effect=OSError("secret")),
            contextlib.redirect_stdout(io.StringIO()) as stdout,
            contextlib.redirect_stderr(io.StringIO()) as stderr,
        ):
            code = managed_regression.finish(Path("."), report, retain=True)
        self.assertEqual(code, 1)
        self.assertEqual(json.loads(stdout.getvalue())["failure_stage"], "report")
        self.assertNotIn("secret", stderr.getvalue())


if __name__ == "__main__":
    unittest.main()
