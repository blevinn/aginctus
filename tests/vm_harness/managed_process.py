"""Bounded cancellation of the local managed-build client, not the Nix daemon."""

import contextlib
import os
import signal
import subprocess
import threading


@contextlib.contextmanager
def interrupt_on_term():
    # The CLI runs on the main thread. Library callers on other threads
    # retain their own process-level signal policy.
    if threading.current_thread() is not threading.main_thread():
        yield
        return

    def interrupted(_signum, _frame):
        raise KeyboardInterrupt

    previous = signal.signal(signal.SIGTERM, interrupted)
    try:
        yield
    finally:
        signal.signal(signal.SIGTERM, previous)


def stop_client(process):
    """Signal only the session created for this invocation and bound waiting."""
    if process.poll() is not None:
        return
    try:
        os.killpg(process.pid, signal.SIGTERM)
    except ProcessLookupError:
        pass
    try:
        process.wait(timeout=20)
        return
    except subprocess.TimeoutExpired:
        pass
    try:
        os.killpg(process.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    # A failure to reap the client is an unknown outcome, not a cleanup pass.
    process.wait(timeout=5)
