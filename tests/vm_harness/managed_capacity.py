"""Cooperative per-user capacity for managed local client invocations.

This is not a daemon scheduler, security boundary, or aggregate VM quota.
Lock files must keep stable inodes while any other launcher can use them.
"""

import contextlib
import fcntl
import os
import stat
from pathlib import Path

SLOT_COUNT = 2
SLOT_ROOT = Path("/tmp") / f"aginctus-managed-slots-{os.getuid()}"


class CapacityUnavailable(ValueError):
    """No cooperative client slot could be acquired."""


def _private(fd, *, directory):
    info = os.fstat(fd)
    if (
        not (stat.S_ISDIR(info.st_mode) if directory else stat.S_ISREG(info.st_mode))
        or info.st_uid != os.getuid() or info.st_mode & 0o077
        or (not directory and (info.st_nlink != 1 or info.st_size != 0))
    ):
        raise ValueError("invalid managed slot ownership or permissions")


@contextlib.contextmanager
def acquire(root=None):
    """Fail promptly when two other clients hold the same user's slots."""
    root = SLOT_ROOT if root is None else root
    root.mkdir(mode=0o700, exist_ok=True)
    parent = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
    try:
        _private(parent, directory=True)
        for number in range(SLOT_COUNT):
            fd = os.open(
                f"slot-{number}", os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC | os.O_NONBLOCK,
                0o600, dir_fd=parent,
            )
            try:
                _private(fd, directory=False)
                try:
                    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except BlockingIOError:
                    continue
                yield
                return
            finally:
                os.close(fd)
        raise CapacityUnavailable("managed client capacity exhausted")
    finally:
        os.close(parent)
