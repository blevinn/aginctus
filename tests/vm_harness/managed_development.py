"""Run a fixed managed test from a Nix-owned development source snapshot.

This is development evidence, not a clean-revision acceptance receipt.
The path-flake evaluation deliberately has no Git revision claim.
"""

import hashlib
import json
import subprocess
import sys
from pathlib import Path

if __package__:
    from . import managed_process
    from . import managed_regression as managed
else:
    import managed_process
    import managed_regression as managed


def snapshot(root, env):
    result = managed_process.capture_client(
        ["nix", "flake", "archive", "--json", "--no-update-lock-file",
         "--no-write-lock-file", "."],
        cwd=root, env=env, timeout=600,
    )
    archive = json.loads(result.stdout)
    if not isinstance(archive, dict) or not isinstance(archive.get("path"), str):
        raise ValueError("missing Nix source snapshot")
    source = Path(managed.store_path(archive["path"]))
    if source.resolve(strict=True) != source or not source.is_dir():
        raise ValueError("invalid Nix source snapshot")
    lock = source / "flake.lock"
    if lock.is_symlink() or not lock.is_file():
        raise ValueError("missing snapshot lock")
    return source, hashlib.sha256(lock.read_bytes()).hexdigest()


def evaluate(root, env, source, target):
    result = managed_process.capture_client(
        ["nix", "eval", "--no-update-lock-file", "--no-write-lock-file", "--raw",
         f"path:{source}#{target}.drvPath"],
        cwd=root, env=env,
    )
    return managed.store_path(result.stdout, derivation=True)


def run(root, env, provenance, scenario, *, retain=False):
    return managed.finish(root, collect(root, env, provenance, scenario), retain=retain)


def collect(root, env, provenance, scenario):
    target = managed.MANAGED_SCENARIOS.get(scenario)
    selection = tuple(item for item in managed.SUITE if item[:2] == (target, scenario))
    if target is None or len(selection) != 1:
        raise ValueError("managed scenario unavailable")
    _, _, extra = selection[0]
    entry = {"target": target, "status": "not_run"}
    report = {
        "schema_version": 1, "profile": "managed_fixture_development",
        "status": "fail", "source_revision": "unavailable",
        "host_teardown": "not_verified", "agent_admission": "not_verified",
        "results": [entry],
    }
    stage = "source"
    try:
        initial = provenance()
        if (
            not isinstance(initial.git_revision, str)
            or not managed.REVISION.fullmatch(initial.git_revision)
            or type(initial.git_dirty) is not bool
        ):
            raise ValueError("Git development checkout required")
        report["checkout_head_before_snapshot"] = initial.git_revision
        report["checkout_dirty_before_snapshot"] = initial.git_dirty
        source, digest = snapshot(root, env)
        report["source_snapshot"] = str(source)
        report["flake_lock_sha256"] = digest
        stage = "evaluate"
        entry["derivation"] = evaluate(root, env, source, target)
        stage = "build"
        entry["output"], entry["freshness"] = managed.build(root, env, entry["derivation"])
        stage = "receipt"
        entry["receipt"] = managed.validate_receipt(
            managed.read_receipt(entry["output"], "testenv-fixture-receipt.json"),
            scenario, extra, "unavailable", digest,
        )
        entry["status"] = "pass"
        report["status"] = "pass"
        print(f"PASS: {target} ({entry['freshness']})", file=sys.stderr)
    except (OSError, ValueError, subprocess.SubprocessError, KeyboardInterrupt):
        entry["status"] = "fail"
        entry["failure_stage"] = stage
        print(f"FAIL: {target} ({stage})", file=sys.stderr)
    return report
