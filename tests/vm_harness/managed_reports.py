"""Private, bounded copies of already validated managed-run reports."""

import json
import os
import secrets

if __package__:
    from . import evidence
else:
    import evidence

MAX_BYTES = 128 * 1024
FILENAME = "managed-report.json"


def retain(root, report):
    payload = (json.dumps(report, sort_keys=True) + "\n").encode("utf-8")
    if len(payload) > MAX_BYTES:
        raise ValueError("oversized managed report")
    output = root / ".vm-harness-results"
    output.mkdir(mode=0o700, exist_ok=True)
    parent = os.open(output, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        evidence.require_private(parent, directory=True)
        run_id = "managed-" + secrets.token_hex(12)
        os.mkdir(run_id, mode=0o700, dir_fd=parent)
        directory = os.open(run_id, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
        try:
            evidence.require_private(directory, directory=True)
            fd = os.open("pending.json", os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                         0o600, dir_fd=directory)
            try:
                with os.fdopen(fd, "wb") as target:
                    target.write(payload)
                    target.flush()
                    os.fsync(target.fileno())
                os.rename("pending.json", FILENAME, src_dir_fd=directory, dst_dir_fd=directory)
            except BaseException:
                try:
                    os.unlink("pending.json", dir_fd=directory)
                except FileNotFoundError:
                    pass
                raise
        finally:
            os.close(directory)
    finally:
        os.close(parent)
    return output / run_id / FILENAME
