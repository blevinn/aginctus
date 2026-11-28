"""Read-only caller-side diagnostics for disposable local VM tests.

The Nix daemon may use a different build identity. These observations do
not admit a worker, prove the effective sandbox, or predict a VM pass.
"""

import fcntl
import json
import os
import platform
import shutil
import stat
import tempfile
from pathlib import Path

KVM_GET_API_VERSION = 0xAE00


def kvm_status():
    try:
        fd = os.open("/dev/kvm", os.O_RDWR | os.O_CLOEXEC | os.O_NOFOLLOW)
        try:
            if not stat.S_ISCHR(os.fstat(fd).st_mode):
                return "not_character_device"
            return "available" if fcntl.ioctl(fd, KVM_GET_API_VERSION, 0) == 12 else "unsupported_api"
        finally:
            os.close(fd)
    except FileNotFoundError:
        return "missing"
    except PermissionError:
        return "permission_denied"
    except OSError:
        return "unavailable"


def free_bytes(path):
    try:
        return shutil.disk_usage(path).free
    except OSError:
        return None


def inspect(root: Path, env: dict[str, str]):
    supported = platform.system() == "Linux" and platform.machine() == "x86_64"
    # Match the sanitized child PATH; do not run or print tool paths.
    tools = {name: shutil.which(name, path=env.get("PATH", os.defpath)) is not None
             for name in ("nix", "git", "timeout")}
    source = all((root / name).is_file() for name in ("flake.nix", "flake.lock"))
    kvm = kvm_status()
    report = {
        "schema_version": 1,
        "profile": "local_vm_preflight",
        "status": "pass" if supported and all(tools.values()) and source else "fail",
        "supported_platform": supported,
        "tools": tools,
        "flake_files_present": source,
        "caller_kvm": kvm,
        "nix_store_free_bytes": free_bytes("/nix/store"),
        "scratch_free_bytes": free_bytes(tempfile.gettempdir()),
        "builder_kvm": "not_verified",
        "effective_sandbox": "not_verified",
        "agent_admission": "not_verified",
        "host_teardown": "not_verified",
    }
    return report


def run(root, env):
    report = inspect(root, env)
    print(json.dumps(report, sort_keys=True))
    return int(report["status"] != "pass")
