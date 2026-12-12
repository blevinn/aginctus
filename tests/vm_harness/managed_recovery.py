"""Non-destructive inventory of managed launcher scratch after interruption.

Only inspect the private per-user coordination root. An available slot does
not establish that a Nix client or daemon-owned build has exited.
"""

import json
import os
import re
import stat

if __package__:
    from . import managed_capacity
else:
    import managed_capacity

SCRATCH_NAME = re.compile(r"aginctus-managed-[a-z0-9_]{8}")
MAX_ENTRIES = 128


def inspect():
    report = {
        "schema_version": 1, "profile": "managed_client_recovery",
        "status": "fail", "client_slots": "not_verified",
        "scratch_candidates": [], "inventory_complete": False,
        "host_teardown": "not_verified", "agent_admission": "not_verified",
    }
    root = managed_capacity.SLOT_ROOT
    try:
        root.lstat()
    except FileNotFoundError:
        report.update(status="pass", inventory_complete=True)
        return report
    except OSError:
        return report
    try:
        with managed_capacity.acquire(), managed_capacity.acquire():
            report["client_slots"] = "available_at_observation"
            fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
            try:
                managed_capacity._private(fd, directory=True)
                with os.scandir(fd) as entries:
                    for number, entry in enumerate(entries):
                        if number >= MAX_ENTRIES:
                            return report
                        if entry.name in ("slot-0", "slot-1"):
                            continue
                        if not SCRATCH_NAME.fullmatch(entry.name):
                            return report
                        info = entry.stat(follow_symlinks=False)
                        if (
                            not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid()
                            or info.st_mode & 0o077
                        ):
                            return report
                        report["scratch_candidates"].append(entry.name)
            finally:
                os.close(fd)
            report["inventory_complete"] = True
    except managed_capacity.CapacityUnavailable:
        report["client_slots"] = "busy"
    except (OSError, ValueError):
        pass
    report["scratch_candidates"].sort()
    if report["inventory_complete"] and not report["scratch_candidates"]:
        report["status"] = "pass"
    return report


def run():
    report = inspect()
    print(json.dumps(report, sort_keys=True))
    return int(report["status"] != "pass")
