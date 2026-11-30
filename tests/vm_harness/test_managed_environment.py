"""Hostless checks for managed client scratch and ambient configuration."""

import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from tests.vm_harness import managed_environment, runner


class ManagedEnvironmentTests(unittest.TestCase):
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
