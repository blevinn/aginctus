"""Hostless checks for the exact outer-driver observation boundary."""

import importlib.util
import shutil
import socket
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace

SPEC = importlib.util.spec_from_file_location(
    "outer_teardown",
    Path(__file__).resolve().parents[2] / "internal/testing/testenv/nix/outer_teardown.py",
)
observer = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(observer)


class OuterTeardownTests(unittest.TestCase):
    def test_real_peer_exit_and_scoped_disk_removal(self):
        for missing, forced in ((False, False), (False, True), (True, False)):
            with self.subTest(missing=missing, forced=forced), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                state = root / "vm-state-machine"
                state.mkdir()
                for name in ("machine.qcow2", "empty0.qcow2"):
                    (state / name).touch()
                foreign = root / "foreign"
                foreign.write_text("preserve")
                with socket.socket(socket.AF_UNIX) as listener:
                    listener.bind(str(root / "monitor"))
                    listener.listen(2)
                    listener.settimeout(5)
                    code = (
                        "import socket, sys; from pathlib import Path; "
                        "root = Path(sys.argv[1]); "
                        "files = [p.open('rb') for p in (root / 'vm-state-machine').glob('*.qcow2') "
                        "if not (sys.argv[2] == 'True' and p.name == 'empty0.qcow2')]; "
                        "sockets = [socket.socket(socket.AF_UNIX) for _ in range(2)]; "
                        "[s.connect(str(root / 'monitor')) for s in sockets]; sys.stdin.read()"
                    )
                    process = subprocess.Popen(
                        [sys.executable, "-c", code, str(root), str(missing)],
                        stdin=subprocess.PIPE,
                    )
                    try:
                        with listener.accept()[0] as monitor, listener.accept()[0] as shell:
                            calls = []

                            def shutdown():
                                calls.append("shutdown")
                                process.stdin.close()
                                process.wait(timeout=5)

                            def crash():
                                calls.append("crash")
                                process.stdin.close()
                                process.wait(timeout=5)

                            machine = SimpleNamespace(
                                state_dir=state, tmp_dir=root, keep_machine_state=False,
                                monitor=monitor, shell=shell, process=process,
                                shutdown=shutdown, crash=crash,
                                cleanup_statedir=lambda: shutil.rmtree(state),
                            )
                            if missing:
                                with self.assertRaises(ValueError):
                                    observer.observe_outer_teardown(machine)
                                self.assertTrue(state.is_dir())
                                self.assertIsNone(process.poll())
                            else:
                                checks = observer.observe_outer_teardown(machine, forced=forced)
                                self.assertEqual(calls, ["crash" if forced else "shutdown"])
                                self.assertEqual(len(checks), 4 if forced else 3)
                                self.assertEqual(any(item["id"] == "outer_forced_exit" for item in checks), forced)
                                self.assertTrue(all(item["status"] == "pass" for item in checks))
                                self.assertFalse(state.exists())
                            self.assertEqual(foreign.read_text(), "preserve")
                    finally:
                        if process.poll() is None:
                            process.kill()
                        process.wait(timeout=5)
                        process.stdin.close()


if __name__ == "__main__":
    unittest.main()
