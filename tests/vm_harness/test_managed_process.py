"""Hostless local client cancellation checks (no Nix or VM execution)."""

import os
import signal
import subprocess
import sys
import unittest
from unittest.mock import Mock, call, patch

from tests.vm_harness import managed_process


class ManagedProcessTests(unittest.TestCase):
    def test_already_exited_process_is_not_signaled(self):
        process = Mock()
        process.poll.return_value = 0
        with patch.object(managed_process.os, "killpg") as kill:
            managed_process.stop_client(process)
        kill.assert_not_called()
        process.wait.assert_not_called()

    def test_escalation_is_bounded_and_scoped(self):
        process = Mock(pid=123)
        process.poll.return_value = None
        process.wait.side_effect = [subprocess.TimeoutExpired("client", 20), -9]
        with patch.object(managed_process.os, "killpg") as kill:
            managed_process.stop_client(process)
        self.assertEqual(kill.call_args_list, [
            call(123, signal.SIGTERM), call(123, signal.SIGKILL),
        ])
        self.assertEqual(process.wait.call_args_list, [call(timeout=20), call(timeout=5)])

    def test_cannot_reap_is_not_silently_successful(self):
        process = Mock(pid=123)
        process.poll.return_value = None
        process.wait.side_effect = subprocess.TimeoutExpired("client", 5)
        with patch.object(managed_process.os, "killpg"), self.assertRaises(subprocess.TimeoutExpired):
            managed_process.stop_client(process)

    def test_real_local_client_is_reaped(self):
        process = subprocess.Popen(
            [sys.executable, "-c", "import time; time.sleep(60)"],
            start_new_session=True,
        )
        try:
            managed_process.stop_client(process)
            self.assertIsNotNone(process.poll())
        finally:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait(timeout=5)

    def test_capture_preserves_stdout_and_stderr(self):
        result = managed_process.capture_client(
            [sys.executable, "-c", "import sys; print('ok'); print('diagnostic', file=sys.stderr)"],
            cwd=None, env=None,
        )
        self.assertEqual(result.stdout, "ok\n")
        self.assertEqual(result.stderr, "diagnostic\n")

    def test_capture_timeout_stops_owned_client(self):
        with self.assertRaises(subprocess.TimeoutExpired):
            managed_process.capture_client(
                [sys.executable, "-c", "import time; time.sleep(60)"],
                cwd=None, env=None, timeout=0.1,
            )

    def test_capture_interrupt_reaps_and_closes_pipes(self):
        process = Mock(pid=123)
        process.communicate.side_effect = KeyboardInterrupt
        with (
            patch.object(managed_process.subprocess, "Popen", return_value=process) as popen,
            patch.object(managed_process, "stop_client") as stop,
            self.assertRaises(KeyboardInterrupt),
        ):
            managed_process.capture_client(["nix", "eval"], cwd=None, env={})
        self.assertTrue(popen.call_args.kwargs["start_new_session"])
        stop.assert_called_once_with(process)
        process.stdout.close.assert_called_once()
        process.stderr.close.assert_called_once()

    def test_diagnostic_stream_preserves_lines_and_reaps(self):
        process = subprocess.Popen(
            [sys.executable, "-c",
             "import sys; sys.stderr.buffer.write(b'first\\n' + b'x' * 9000 + b'\\nlast')"],
            stderr=subprocess.PIPE, start_new_session=True,
        )
        try:
            chunks = list(managed_process.diagnostic_lines(process, timeout=10))
            self.assertEqual(b"".join(chunks), b"first\n" + b"x" * 9000 + b"\nlast")
            self.assertTrue(all(len(chunk) <= 8192 for chunk in chunks))
            self.assertEqual(process.returncode, 0)
        finally:
            managed_process.stop_client(process)
            process.stderr.close()

    def test_diagnostic_deadline_covers_silent_pipe_and_reap(self):
        for code in ("import time; time.sleep(60)",
                     "import os, time; os.close(2); time.sleep(60)"):
            with self.subTest(code=code):
                process = subprocess.Popen(
                    [sys.executable, "-c", code], stderr=subprocess.PIPE,
                    start_new_session=True,
                )
                try:
                    with self.assertRaises(subprocess.TimeoutExpired):
                        list(managed_process.diagnostic_lines(process, timeout=0.2))
                finally:
                    managed_process.stop_client(process)
                    process.stderr.close()
                self.assertIsNotNone(process.returncode)

    def test_sigterm_translates_to_interrupt_and_restores_handler(self):
        previous = signal.getsignal(signal.SIGTERM)
        with self.assertRaises(KeyboardInterrupt), managed_process.interrupt_on_term():
            signal.raise_signal(signal.SIGTERM)
        self.assertEqual(signal.getsignal(signal.SIGTERM), previous)


if __name__ == "__main__":
    unittest.main()
