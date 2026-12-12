"""Bounded cancellation of the local managed-build client, not the Nix daemon."""

import contextlib
import os
import selectors
import signal
import subprocess
import threading
import time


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


def capture_client(command, *, cwd, env, timeout=120):
    """Capture one bounded Nix evaluation/metadata client, not daemon cleanup."""
    with interrupt_on_term():
        process = subprocess.Popen(
            command, cwd=cwd, env=env, stdout=subprocess.PIPE,
            stderr=subprocess.PIPE, text=True, start_new_session=True,
        )
        try:
            stdout, stderr = process.communicate(timeout=timeout)
            result = subprocess.CompletedProcess(command, process.returncode, stdout, stderr)
            result.check_returncode()
            return result
        finally:
            try:
                stop_client(process)
            finally:
                process.stdout.close()
                process.stderr.close()


def diagnostic_lines(process, *, timeout):
    """Stream bounded chunks under a single read-and-reap deadline.

    Only local pipe and client waiting are bounded here; the caller owns
    cancellation, and a blocked diagnostic consumer is outside this deadline.
    """
    deadline = time.monotonic() + timeout
    pending = bytearray()

    def remaining():
        seconds = deadline - time.monotonic()
        if seconds <= 0:
            raise subprocess.TimeoutExpired(process.args, timeout)
        return seconds

    with selectors.DefaultSelector() as selector:
        selector.register(process.stderr, selectors.EVENT_READ)
        while True:
            if not selector.select(remaining()):
                raise subprocess.TimeoutExpired(process.args, timeout)
            data = os.read(process.stderr.fileno(), 8192)
            if not data:
                break
            pending.extend(data)
            while pending:
                newline = pending.find(b"\n", 0, 8192)
                if newline >= 0:
                    end = newline + 1
                elif len(pending) >= 8192:
                    end = 8192
                else:
                    break
                yield bytes(pending[:end])
                del pending[:end]
        if pending:
            yield bytes(pending)
    process.wait(timeout=remaining())
