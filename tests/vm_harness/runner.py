"""Opt-in NixOS VM test launcher; never connects to host Incus.

The interactive NixOS test driver is a Python REPL running as the calling
UNPRIVILEGED Unix account. It is NOT a security sandbox for that account:
run untrusted agents as a separate worker account, ideally on a dedicated host.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import secrets
import subprocess
import sys
import tempfile
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path

if __package__:
    from . import (
        evidence,
        managed_development,
        managed_environment,
        managed_recovery,
        managed_regression,
        preflight,
    )
else:
    import evidence
    import managed_development
    import managed_environment
    import managed_recovery
    import managed_regression
    import preflight

ROOT = Path(__file__).resolve().parents[2]
STORE_ROOT = Path("/nix/store")
SCENARIOS = {
    "smoke": "vm-harness-smoke",
    "storage-network": "vm-harness-storage-network",
    "runtime-lifecycle": "vm-harness-runtime-lifecycle",
    "gateway-topology": "vm-harness-gateway-topology",
    "native-oci": "vm-harness-native-oci",
    "native-instance": "vm-harness-native-instance",
    "native-gateway-stopped-pair": "vm-harness-native-gateway-stopped-pair",
    "native-gateway-stop-retention": "vm-harness-native-gateway-stop-retention",
    "native-joined-lifecycle": "vm-harness-native-joined-lifecycle",
    "acceptance-project-image": "vm-harness-acceptance-project-image",
    "acceptance-nft": "vm-harness-acceptance-nft",
    "acceptance-egress-denial": "vm-harness-acceptance-egress-denial",
    "acceptance-firewalld": "vm-harness-acceptance-firewalld",
    "acceptance-state-boundary": "vm-harness-acceptance-state-boundary",
    "synthetic-gateway": "vm-harness-synthetic-gateway",
    "synthetic-tool-gateway": "vm-harness-synthetic-tool-gateway",
    "full-stack": "vm-harness-full-stack",
    "opencode-tool-loopback": "vm-harness-opencode-tool-loopback",
    "ownership-recovery": "vm-harness-ownership-recovery",
    "acceptance-project-authority": "vmTests.x86_64-linux.incus-project-authority",
    "acceptance-environment-state": "vmTests.x86_64-linux.environment-project-state-incus",
    "protected-gateway-start": "vmTests.x86_64-linux.protected-gateway-start",
    "acceptance-accepted-state": "vmTests.x86_64-linux.accepted-state-incus",
    "acceptance-home-manager": "vmTests.x86_64-linux.home-manager-operator",
}
NETWORKED_SCENARIOS = {
    "gateway-topology",
    "synthetic-gateway",
    "synthetic-tool-gateway",
    "native-oci",
    "protected-gateway-start",
    "full-stack",
}
DISABLED_SCENARIOS = {
    "full-stack": "disabled pending the native orchestration port (#1115)",
}
# Explicit allowlist: do not propagate secrets, Incus remotes, Nix build hooks,
# QEMU arguments, inherited integration flags or SSH agents to test processes.
PASSTHROUGH = ("PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TERM")


def clean_environment(source: dict[str, str]) -> dict[str, str]:
    clean = {key: source[key] for key in PASSTHROUGH if key in source}
    clean["AGINCTUS_INCUS_INTEGRATION"] = "0"
    clean["AGINCTUS_INCUS_DISPOSABLE"] = "NO"
    clean["AGINCTUS_ACCEPTANCE_LIVE"] = ""
    return clean


def build_arguments(scenario: str, interactive: bool) -> list[str]:
    target = SCENARIOS[scenario]
    suffix = ".driver" if interactive or scenario in NETWORKED_SCENARIOS else ""
    return [
        "nix",
        "--quiet",
        "build",
        "--no-link",
        "--no-update-lock-file",
        "--print-out-paths",
        f".#{target}{suffix}",
    ]


def driver_from_build(output: str) -> Path:
    paths = output.strip().splitlines()
    if len(paths) != 1:
        raise ValueError("expected exactly one VM driver store path")
    store_path = Path(paths[0])
    if not store_path.is_absolute() or not store_path.is_relative_to(STORE_ROOT):
        raise ValueError("VM driver is not in the Nix store")
    try:
        store_path = store_path.resolve(strict=True)
        driver = (store_path / "bin" / "nixos-test-driver").resolve(strict=True)
    except (OSError, RuntimeError) as exc:
        raise ValueError("VM driver executable is missing or invalid") from exc
    if not store_path.is_relative_to(STORE_ROOT) or not driver.is_relative_to(
        STORE_ROOT
    ):
        raise ValueError("VM driver resolves outside the Nix store")
    if not driver.is_file() or not os.access(driver, os.X_OK):
        raise ValueError("VM driver executable is missing")
    return driver


@dataclass(frozen=True)
class Provenance:
    git_revision: str | None = None
    git_dirty: bool | None = None
    flake_lock_sha256: str | None = None


def capture_provenance(env: dict[str, str]) -> Provenance:
    """Capture best-effort source metadata before launching the build."""

    def git_output(*arguments: str) -> str | None:
        try:
            result = subprocess.run(
                ["git", *arguments],
                cwd=ROOT,
                env=env,
                text=True,
                capture_output=True,
                check=False,
            )
        except OSError:
            return None
        return result.stdout.strip() if result.returncode == 0 else None

    revision = git_output("rev-parse", "HEAD")
    # Nix's Git source includes tracked changes, not untracked worker files.
    status = git_output("status", "--porcelain=v1", "--untracked-files=no")
    try:
        lock_hash = hashlib.sha256((ROOT / "flake.lock").read_bytes()).hexdigest()
    except OSError:
        lock_hash = None
    return Provenance(revision, None if status is None else bool(status), lock_hash)


def write_report(
    scenario: str,
    exit_code: int,
    provenance: Provenance,
    output_root: Path,
    *,
    launch_failed: bool = False,
    runtime_failed: bool = False,
    full_stack: dict | None = None,
) -> Path:
    """Write synthetic-only, independently owned outcome metadata.

    Do not copy VM stdout/stderr, provider payloads, headers or credentials.
    A green Nix derivation never proves live upstream model inference.
    """
    if output_root.is_symlink():
        raise ValueError("refusing symlinked VM evidence root")
    output_root.mkdir(mode=0o700, exist_ok=True)
    run_id = secrets.token_hex(12)
    run_dir = output_root / run_id
    record = {
        "schema_version": 1,
        "run_id": run_id,
        "scenario": scenario,
        "status": "pass" if exit_code == 0 else "fail",
        "exit_code": exit_code,
        "created_utc": datetime.now(timezone.utc).isoformat(),
        "failure_stage": "launch"
        if launch_failed
        else ("runtime" if runtime_failed else ("build" if exit_code else None)),
        "git_revision": provenance.git_revision,
        "git_dirty": provenance.git_dirty,
        "flake_lock_sha256": provenance.flake_lock_sha256,
        "verification_tier": "disposable_guest_no_live_provider",
        "upstream_inference": "not_verified",
        "cleanup": "not_verified",
    }
    if full_stack is not None:
        if scenario != "full-stack":
            raise ValueError("full-stack evidence on another scenario")
        record["full_stack"] = evidence.normalize(full_stack)
    report = run_dir / "result.json"
    parent = os.open(output_root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        evidence.require_private(parent, directory=True)
        os.mkdir(run_id, mode=0o700, dir_fd=parent)
        directory = os.open(run_id, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
        try:
            evidence.require_private(directory, directory=True)
            fd = os.open("result.json", os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                         0o600, dir_fd=directory)
            with os.fdopen(fd, "w", encoding="utf-8") as out:
                json.dump(record, out, indent=2, sort_keys=True)
                out.write("\n")
        finally:
            os.close(directory)
    finally:
        os.close(parent)
    return report


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("test", "debug", "managed-regression", "managed-test", "preflight", "managed-development", "managed-recovery"))
    parser.add_argument("scenario", choices=tuple(SCENARIOS), nargs="?")
    args = parser.parse_args(argv)
    if args.mode == "managed-recovery":
        if args.scenario is not None:
            parser.error("managed-recovery does not take a scenario")
        return managed_recovery.run()
    if args.mode == "preflight":
        if args.scenario is not None:
            parser.error("preflight does not take a scenario")
        return preflight.run(ROOT, clean_environment(dict(os.environ)))
    if args.mode == "managed-regression":
        if args.scenario is not None:
            parser.error("managed-regression uses a fixed suite, not a scenario argument")
        report = managed_environment.collect_with_cleanup(
            clean_environment(dict(os.environ)),
            lambda env: managed_regression.collect(ROOT, env, lambda: capture_provenance(env)),
            profile="managed_fixture_regression",
            targets=tuple(target for target, _, _ in managed_regression.SUITE),
        )
        return managed_regression.finish(ROOT, report, retain=True)
    if args.mode in ("managed-test", "managed-development"):
        if (
            args.scenario not in managed_regression.MANAGED_SCENARIOS
            or args.scenario in DISABLED_SCENARIOS
            or args.scenario in NETWORKED_SCENARIOS
        ):
            parser.error("managed scenario unavailable")
        if args.mode == "managed-development":
            collect = managed_development.collect
            profile = "managed_fixture_development"
        else:
            collect = managed_regression.collect_scenario
            profile = "managed_fixture_scenario"
        report = managed_environment.collect_with_cleanup(
            clean_environment(dict(os.environ)),
            lambda env: collect(ROOT, env, lambda: capture_provenance(env), args.scenario),
            profile=profile, targets=(managed_regression.MANAGED_SCENARIOS[args.scenario],),
        )
        return managed_regression.finish(ROOT, report, retain=True)
    if args.scenario is None:
        parser.error("test and debug require a scenario")

    if reason := DISABLED_SCENARIOS.get(args.scenario):
        parser.error(f"{args.scenario}: {reason}")
    if args.mode == "debug" and not sys.stdin.isatty():
        parser.error("debug requires an interactive terminal")
    env = clean_environment(dict(os.environ))
    try:
        provenance = capture_provenance(env) if args.mode == "test" else Provenance()
        command = build_arguments(args.scenario, args.mode == "debug")
        launch_failed = False
        runtime_failed = False
        full_stack = None
        try:
            result = subprocess.run(
                command,
                cwd=ROOT,
                env=env,
                text=True,
                capture_output=True,
                check=False,
            )
        except OSError as exc:
            if args.mode != "test":
                raise
            launch_failed = True
            result = subprocess.CompletedProcess(
                command, 1, "", f"VM launcher failed: {exc}\n"
            )
        if (
            args.mode == "test"
            and args.scenario in NETWORKED_SCENARIOS
            and result.returncode == 0
        ):
            driver = driver_from_build(result.stdout)
            # OCI provisioning needs worker network access, unavailable in a
            # Nix build sandbox. Run only the immutable allowlisted driver.
            with tempfile.TemporaryDirectory(prefix="aginctus-vm-") as state:
                # native-oci's guest test permits 25 minutes for networked
                # image acquisition and lifecycle work; leave startup margin
                # outside that guest-side timeout.
                runtime_timeout = 3600 if args.scenario == "protected-gateway-start" else (1800 if args.scenario == "native-oci" else 900)
                try:
                    result = subprocess.run(
                        [str(driver), "--output_directory", state, "--no-interactive"],
                        cwd=state,
                        env=env,
                        text=True,
                        capture_output=True,
                        check=False,
                        timeout=runtime_timeout,
                    )
                except subprocess.TimeoutExpired:
                    result = subprocess.CompletedProcess(
                        [], 1, "", "VM runtime timed out\n"
                    )
                except OSError:
                    result = subprocess.CompletedProcess(
                        [], 1, "", "VM runtime could not start\n"
                    )
                if args.scenario == "full-stack":
                    try:
                        full_stack = evidence.read_artifact(Path(state))
                    except (OSError, ValueError, UnicodeError):
                        pass
                    if result.returncode == 0 and (
                        full_stack is None or not evidence.complete(full_stack)
                    ):
                        result = subprocess.CompletedProcess(
                            [], 1, "", "Full-stack evidence missing, invalid or incomplete\n"
                        )
            runtime_failed = result.returncode != 0
        if args.mode == "test":
            report = write_report(
                args.scenario,
                result.returncode,
                provenance,
                ROOT / ".vm-harness-results",
                launch_failed=launch_failed,
                runtime_failed=runtime_failed,
                full_stack=full_stack,
            )
            print(f"VM evidence: {report}")
        if result.returncode != 0:
            print(result.stderr, file=sys.stderr, end="")
            return result.returncode
        if args.mode == "test":
            if args.scenario in NETWORKED_SCENARIOS:
                print(f"PASS: networked VM scenario: {args.scenario}")
                return 0
            print(f"PASS: VM test derivation: {result.stdout.strip()}")
            return 0
        driver = driver_from_build(result.stdout)
        print(
            "Interactive VM driver: Python runs as your worker account.",
            file=sys.stderr,
        )
        print(
            "Use machine.succeed(...) for guest-only diagnostics; never use pilot secrets.",
            file=sys.stderr,
        )
        return subprocess.run(
            [str(driver), "--interactive"], cwd=ROOT, env=env, check=False
        ).returncode
    except (OSError, ValueError) as exc:
        print(f"VM launcher failed: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
