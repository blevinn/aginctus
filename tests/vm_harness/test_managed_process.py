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

    def test_sigterm_translates_to_interrupt_and_restores_handler(self):
        previous = signal.getsignal(signal.SIGTERM)
        with self.assertRaises(KeyboardInterrupt), managed_process.interrupt_on_term():
            signal.raise_signal(signal.SIGTERM)
        self.assertEqual(signal.getsignal(signal.SIGTERM), previous)


if __name__ == "__main__":
    unittest.main()
