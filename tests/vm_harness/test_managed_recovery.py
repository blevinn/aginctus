"""Hostless crash inventory checks; never mutate foreign resources."""

import contextlib
import io
import json
import select
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from tests.vm_harness import managed_capacity, managed_recovery, runner


class ManagedRecoveryTests(unittest.TestCase):
    def test_actual_abrupt_death_leaves_inspectable_scratch(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "slots"
            code = (
                "import sys; from pathlib import Path; "
                "from tests.vm_harness import managed_capacity, managed_environment; "
                "managed_capacity.SLOT_ROOT = Path(sys.argv[1]); "
                "\nwith managed_capacity.acquire(), "
                "managed_environment.isolated_client({}, parent=managed_capacity.SLOT_ROOT) as env:"
                "\n print(Path(env['HOME']).parent, flush=True); sys.stdin.read()"
            )
            with patch.object(managed_capacity, "SLOT_ROOT", root):
                process = subprocess.Popen(
                    [sys.executable, "-c", code, str(root)],
                    stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True,
                )
                try:
                    # Child has no Nix calls; readiness is bounded by a pipe poll.
                    self.assertTrue(select.select([process.stdout], [], [], 10)[0])
                    scratch = Path(process.stdout.readline().strip())
                    self.assertEqual(scratch.parent, root)
                    self.assertTrue(scratch.is_dir())
                    live = managed_recovery.inspect()
                    self.assertEqual(live["client_slots"], "busy")
                    self.assertFalse(live["inventory_complete"])
                    process.kill()
                    self.assertEqual(process.wait(timeout=5), -9)
                    with contextlib.redirect_stdout(io.StringIO()) as stdout:
                        self.assertEqual(runner.main(["managed-recovery"]), 1)
                    report = json.loads(stdout.getvalue())
                    self.assertEqual(report["scratch_candidates"], [scratch.name])
                    self.assertTrue(report["inventory_complete"])
                    self.assertEqual(report["client_slots"], "available_at_observation")
                    self.assertEqual(report["host_teardown"], "not_verified")
                    self.assertTrue(scratch.is_dir())
                finally:
                    if process.poll() is None:
                        process.kill()
                    process.wait(timeout=5)
                    process.stdin.close()
                    process.stdout.close()

    def test_empty_root_and_foreign_entry_refusal(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "slots"
            with patch.object(managed_capacity, "SLOT_ROOT", root):
                self.assertEqual(managed_recovery.inspect()["status"], "pass")
                self.assertFalse(root.exists())
                with managed_capacity.acquire():
                    pass
                self.assertEqual(managed_recovery.inspect()["status"], "pass")
                foreign = Path(directory) / "foreign"
                foreign.mkdir()
                sentinel = foreign / "sentinel"
                sentinel.write_text("preserve")
                (root / "aginctus-managed-abcdefgh").symlink_to(foreign)
                report = managed_recovery.inspect()
                self.assertEqual(report["status"], "fail")
                self.assertFalse(report["inventory_complete"])
                self.assertEqual(sentinel.read_text(), "preserve")


if __name__ == "__main__":
    unittest.main()
