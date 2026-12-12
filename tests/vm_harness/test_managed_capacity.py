"""Hostless cross-process capacity and foreign-file preservation checks."""

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from tests.vm_harness import managed_capacity


class ManagedCapacityTests(unittest.TestCase):
    def test_two_slots_and_cross_process_contention(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "slots"
            command = [
                sys.executable, "-c",
                "import sys; from pathlib import Path; "
                "from tests.vm_harness.managed_capacity import acquire; "
                "with_slot = acquire(Path(sys.argv[1])); with_slot.__enter__(); with_slot.__exit__(None, None, None)",
                str(root),
            ]
            with managed_capacity.acquire(root):
                with managed_capacity.acquire(root):
                    with self.assertRaises(managed_capacity.CapacityUnavailable):
                        with managed_capacity.acquire(root):
                            self.fail("third slot acquired")
                    child = subprocess.run(command, capture_output=True, text=True, timeout=10, check=False)
                    self.assertNotEqual(child.returncode, 0)
                    self.assertIn("CapacityUnavailable", child.stderr)
                subprocess.run(command, capture_output=True, timeout=10, check=True)
            files = sorted(root.iterdir())
            self.assertEqual([path.name for path in files], ["slot-0", "slot-1"])
            self.assertTrue(all(path.stat().st_mode & 0o777 == 0o600 for path in files))
            before = [path.stat().st_ino for path in files]
            with managed_capacity.acquire(root):
                pass
            self.assertEqual([path.stat().st_ino for path in files], before)

    def test_foreign_and_symlink_state_not_modified(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory) / "slots"
            foreign = Path(directory) / "foreign"
            foreign.mkdir()
            root.symlink_to(foreign, target_is_directory=True)
            with self.assertRaises(OSError), managed_capacity.acquire(root):
                self.fail("symlinked root accepted")
            self.assertEqual(list(foreign.iterdir()), [])
            root.unlink()
            root.mkdir(mode=0o700)
            sentinel = foreign / "sentinel"
            sentinel.write_text("preserve")
            (root / "slot-0").symlink_to(sentinel)
            with self.assertRaises(OSError), managed_capacity.acquire(root):
                self.fail("symlinked slot accepted")
            self.assertEqual(sentinel.read_text(), "preserve")
            (root / "slot-0").unlink()
            (root / "slot-0").write_text("unexpected")
            os.chmod(root / "slot-0", 0o600)
            with self.assertRaises(ValueError), managed_capacity.acquire(root):
                self.fail("unexpected slot content accepted")
            self.assertEqual((root / "slot-0").read_text(), "unexpected")


if __name__ == "__main__":
    unittest.main()
