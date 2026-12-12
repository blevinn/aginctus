"""Observe the fixed outer QEMU fixture from its trusted driver sandbox.

No global process scan, guest-supplied paths, or host teardown attestation.
"""

import os
import select
import socket
import stat
import struct
import tempfile
from pathlib import Path


def _peer_pid(connection):
    credentials = connection.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i"))
    pid, uid, _gid = struct.unpack("3i", credentials)
    if pid <= 1 or uid != os.getuid():
        raise ValueError("unexpected fixture socket peer")
    return pid


def _identity(info):
    return info.st_dev, info.st_ino


def _absent(path):
    try:
        path.lstat()
    except FileNotFoundError:
        return
    raise ValueError("fixture state remains after teardown")


def observe_outer_teardown(machine, *, forced=False):
    """Require actual process and disk observations before and after shutdown."""
    state = Path(machine.state_dir)
    parent = Path(machine.tmp_dir).resolve(strict=True)
    if state.resolve(strict=True) != parent / "vm-state-machine" or state.is_symlink():
        raise ValueError("unexpected fixture state directory")
    state_info = state.lstat()
    if not stat.S_ISDIR(state_info.st_mode) or state_info.st_uid != os.getuid() or machine.keep_machine_state:
        raise ValueError("fixture state is not disposable")
    pid = _peer_pid(machine.monitor)
    if _peer_pid(machine.shell) != pid:
        raise ValueError("fixture socket peers disagree")
    pidfd = os.pidfd_open(pid)
    try:
        poll = select.poll()
        poll.register(pidfd, select.POLLIN)
        if poll.poll(0):
            raise ValueError("fixture process already exited")
        disks = {}
        for path in state.glob("*.qcow2"):
            info = path.lstat()
            if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_nlink != 1:
                raise ValueError("unexpected fixture disk ownership or type")
            disks[path.name] = _identity(info)
        if len(disks) != 2 or "empty0.qcow2" not in disks or len(set(disks.values())) != 2:
            raise ValueError("expected two distinct fixture disk images")
        opened = set()
        for fd in Path(f"/proc/{pid}/fd").iterdir():
            try:
                info = fd.stat()
            except FileNotFoundError:
                continue
            if stat.S_ISREG(info.st_mode):
                opened.add(_identity(info))
        if not set(disks.values()) <= opened or poll.poll(0):
            raise ValueError("fixture disks not observed open by live socket peer")
        with tempfile.TemporaryDirectory(prefix="foreign-control-", dir=parent) as foreign:
            sentinel = Path(foreign) / "sentinel"
            sentinel.write_bytes(b"preserve")
            sentinel_identity = _identity(sentinel.stat())
            if forced:
                machine.crash()
            else:
                machine.shutdown()
            if not poll.poll(10000):
                raise ValueError("fixture socket peer did not exit")
            if machine.process is None or machine.process.poll() != 0:
                raise ValueError("fixture launcher did not exit successfully")
            if _identity(state.lstat()) != _identity(state_info):
                raise ValueError("fixture state identity changed")
            for name, identity in disks.items():
                if _identity((state / name).lstat()) != identity:
                    raise ValueError("fixture disk identity changed")
            machine.cleanup_statedir()
            for name in disks:
                _absent(state / name)
            _absent(state)
            if sentinel.read_bytes() != b"preserve" or _identity(sentinel.stat()) != sentinel_identity:
                raise ValueError("foreign fixture sentinel changed")
    finally:
        os.close(pidfd)
    checks = [
        {"id": "outer_qemu_exit", "status": "pass"},
        {"id": "outer_disk_paths_absent", "status": "pass"},
        {"id": "outer_foreign_preserved", "status": "pass"},
    ]
    if forced:
        checks.append({"id": "outer_forced_exit", "status": "pass"})
    return checks
