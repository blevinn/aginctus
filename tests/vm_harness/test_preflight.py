"""Hostless checks for read-only local VM capability diagnostics."""

import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from tests.vm_harness import preflight, runner


class PreflightTests(unittest.TestCase):
    def test_caller_kvm_denial_does_not_admit_or_block_daemon(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in ("flake.nix", "flake.lock"):
                (root / name).touch()
            with (
                patch.object(preflight.platform, "system", return_value="Linux"),
                patch.object(preflight.platform, "machine", return_value="x86_64"),
                patch.object(preflight.shutil, "which", return_value="/bin/tool"),
                patch.object(preflight, "kvm_status", return_value="permission_denied"),
                patch.object(preflight, "free_bytes", return_value=100),
            ):
                report = preflight.inspect(root, {"PATH": "/bin", "INCUS_SOCKET": "secret"})
            self.assertEqual(report["status"], "pass")
            self.assertEqual(report["caller_kvm"], "permission_denied")
            for name in ("builder_kvm", "effective_sandbox", "agent_admission", "host_teardown"):
                self.assertEqual(report[name], "not_verified")
            self.assertNotIn("secret", json.dumps(report))

    def test_missing_tools_or_source_fail(self):
        with (
            tempfile.TemporaryDirectory() as tmp,
            patch.object(preflight.shutil, "which", return_value=None),
            patch.object(preflight, "kvm_status", return_value="missing"),
            patch.object(preflight, "free_bytes", return_value=None),
        ):
            report = preflight.inspect(Path(tmp), {})
        self.assertEqual(report["status"], "fail")
        self.assertFalse(report["flake_files_present"])

    def test_missing_kvm_is_reported_without_mutation(self):
        with patch.object(preflight.os, "open", side_effect=FileNotFoundError):
            self.assertEqual(preflight.kvm_status(), "missing")

    def test_runner_dispatch_is_read_only_and_fixed(self):
        with (
            patch.object(preflight, "run", return_value=0) as run,
            patch.object(runner.subprocess, "run") as process,
            contextlib.redirect_stderr(io.StringIO()),
        ):
            self.assertEqual(runner.main(["preflight"]), 0)
            with self.assertRaises(SystemExit):
                runner.main(["preflight", "smoke"])
        run.assert_called_once()
        process.assert_not_called()


if __name__ == "__main__":
    unittest.main()
