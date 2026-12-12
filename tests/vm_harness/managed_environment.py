"""Private scratch and user configuration for managed Nix/Git clients.

This is a trusted local launcher, not a security sandbox for arbitrary code.
The system Nix daemon and repository-local configuration remain trusted.
"""

import contextlib
import tempfile
from pathlib import Path

if __package__:
    from . import managed_capacity
else:
    import managed_capacity


@contextlib.contextmanager
def isolated_client(environment, *, parent=None):
    """Use a unique home and cache for this invocation without changing os.environ."""
    with tempfile.TemporaryDirectory(prefix="aginctus-managed-", dir=parent) as scratch:
        root = Path(scratch)
        paths = {
            "HOME": "home",
            "XDG_CONFIG_HOME": "config",
            "XDG_CACHE_HOME": "cache",
            "XDG_DATA_HOME": "data",
            "XDG_STATE_HOME": "state",
            "TMPDIR": "tmp",
        }
        env = dict(environment)
        for key, name in paths.items():
            directory = root / name
            directory.mkdir(mode=0o700)
            env[key] = str(directory)
        nix_config = root / "nix.conf"
        nix_config.touch(mode=0o600)
        env.update({
            "NIX_USER_CONF_FILES": str(nix_config),
            "NIX_REMOTE": "daemon",
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": "/dev/null",
            "GIT_TERMINAL_PROMPT": "0",
        })
        yield env


def collect_with_cleanup(environment, collect, *, profile, targets):
    """Return a report only after observing the owned client directory's absence.

    Never infer daemon-side teardown from this filesystem observation.
    """
    scratch = None
    report = None
    failed = False
    slot = "not_verified"
    failure_stage = "client_environment"
    try:
        with managed_capacity.acquire():
            slot = "acquired"
            with isolated_client(environment, parent=managed_capacity.SLOT_ROOT) as env:
                scratch = Path(env["HOME"]).parent
                report = collect(env)
    except managed_capacity.CapacityUnavailable:
        slot = "busy"
        failure_stage = "client_capacity"
        failed = True
    except (OSError, ValueError, KeyboardInterrupt):
        failed = True
    if report is None:
        report = {
            "schema_version": 1, "profile": profile, "status": "fail",
            "source_revision": "unavailable", "host_teardown": "not_verified",
            "agent_admission": "not_verified", "failure_stage": failure_stage,
            "results": [{"target": target, "status": "not_run"} for target in targets],
        }
    cleanup = "not_verified"
    if scratch is not None:
        try:
            scratch.lstat()
        except FileNotFoundError:
            cleanup = "pass"
        except OSError:
            cleanup = "not_verified"
        else:
            cleanup = "fail"
    report["client_slot"] = slot
    report["client_scratch_cleanup"] = cleanup
    if failed or cleanup != "pass":
        if report["status"] == "pass":
            report["failure_stage"] = "client_cleanup"
        else:
            report.setdefault("failure_stage", "client_cleanup")
        report["status"] = "fail"
    return report
