"""Install a private OpenCode gateway configuration from trusted Incus stdin."""
import http.client
import ipaddress
import json
import os
import pwd
import stat
import sys
import tempfile
from pathlib import Path

from gateway_endpoint import validate_endpoint, validate_key, validate_model

DIRECTORY = Path("/var/lib/aginctus/opencode")


def atomic(directory, name, data, uid, gid):
    fd, tmp = tempfile.mkstemp(prefix=".gateway-", dir=directory)
    try:
        os.fchmod(fd, 0o600)
        os.fchown(fd, uid, gid)
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(data)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp, directory / name)
    finally:
        if os.path.exists(tmp):
            os.unlink(tmp)


def install(payload, directory=DIRECTORY):
    config = json.loads(payload)
    if not isinstance(config, dict) or set(config) != {"endpoint", "model", "key"}:
        raise ValueError("invalid input fields")
    endpoint, model, key = (config[k] for k in ("endpoint", "model", "key"))
    if not all(isinstance(v, str) for v in (endpoint, model, key)):
        raise ValueError("invalid types")
    validate_endpoint(endpoint)
    validate_model(model)
    validate_key(key)
    account = pwd.getpwnam("agent")
    directory.mkdir(parents=True, exist_ok=True, mode=0o700)
    info = directory.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_mode & 0o077:
        raise ValueError("unsafe directory")
    os.chown(directory, account.pw_uid, account.pw_gid)
    os.chmod(directory, 0o700)
    atomic(directory, "workload-key", key + "\n", account.pw_uid, account.pw_gid)
    atomic(directory, "gateway.json", json.dumps({"endpoint": endpoint, "model": model, "protocol": "responses"}) + "\n", account.pw_uid, account.pw_gid)


def native_payload(raw):
    config = json.loads(raw)
    if not isinstance(config, dict) or set(config) != {"endpoint", "model", "key"}:
        raise ValueError
    endpoint = validate_endpoint(config["endpoint"])
    address = ipaddress.IPv4Address(endpoint.hostname)
    if (endpoint.port != 4000 or endpoint.path != "/v1" or not any(
            address in ipaddress.ip_network(n) for n in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"))):
        raise ValueError
    validate_model(config["model"])
    validate_key(config["key"])
    return config, address


def native_probe(config, address, revoked):
    def request(key):
        conn = http.client.HTTPConnection(str(address), 4000, timeout=5)
        try:
            headers = {} if key is None else {"Authorization": "Bearer " + key}
            conn.request("GET", "/v1/models", headers=headers)
            response = conn.getresponse()
            return response.status, response.read(1048577) if response.status == 200 else b""
        finally:
            conn.close()
    if request(None)[0] not in (401, 403):
        raise ValueError
    status, body = request(config["key"])
    if revoked:
        if status not in (401, 403):
            raise ValueError
        return
    if status != 200 or len(body) > 1048576:
        raise ValueError
    rows = json.loads(body)["data"]
    if not isinstance(rows, list) or len(rows) != 1 or rows[0]["id"] != config["model"]:
        raise ValueError


def native_action(raw, action, directory=DIRECTORY):
    config, address = native_payload(raw)
    account = pwd.getpwnam("agent")
    expected = {
        "workload-key": (config["key"] + "\n").encode(),
        "gateway.json": (json.dumps({"endpoint": config["endpoint"], "model": config["model"], "protocol": "responses"}) + "\n").encode(),
    }
    # Hold the root-owned, non-writable parent and selected directory by fd.
    # The agent may alter its own files; do not follow links or overwrite them.
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    parent = os.open(directory.parent, flags)
    try:
        st = os.fstat(parent)
        if st.st_uid != 0 or st.st_mode & 0o022:
            raise ValueError
        try:
            dfd = os.open(directory.name, flags, dir_fd=parent)
        except FileNotFoundError:
            if action in ("--native-inspect", "--native-clear-inspect"):
                return 3
            if action != "--native":
                raise ValueError
            os.mkdir(directory.name, mode=0o700, dir_fd=parent)
            dfd = os.open(directory.name, flags, dir_fd=parent)
            os.fchown(dfd, account.pw_uid, account.pw_gid)
        try:
            st = os.fstat(dfd)
            if st.st_uid != account.pw_uid or stat.S_IMODE(st.st_mode) != 0o700:
                raise ValueError
            present = set()
            for name, data in expected.items():
                try:
                    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=dfd)
                except FileNotFoundError:
                    continue
                with os.fdopen(fd, "rb") as stream:
                    meta = os.fstat(stream.fileno())
                    if (not stat.S_ISREG(meta.st_mode) or meta.st_nlink != 1 or meta.st_uid != account.pw_uid
                            or stat.S_IMODE(meta.st_mode) != 0o600 or stream.read(len(data) + 1) != data):
                        raise ValueError
                present.add(name)
            if present and present != set(expected):
                raise ValueError
            if action in ("--native-inspect", "--native-clear-inspect"):
                if not present:
                    return 3
                native_probe(config, address, action == "--native-clear-inspect")
                return 0
            if action == "--native":
                if present:
                    raise ValueError
                native_probe(config, address, False)
                for name, data in expected.items():
                    fd = os.open(name, os.O_CREAT | os.O_EXCL | os.O_WRONLY | os.O_NOFOLLOW, 0o600, dir_fd=dfd)
                    with os.fdopen(fd, "wb") as stream:
                        os.fchown(stream.fileno(), account.pw_uid, account.pw_gid)
                        stream.write(data)
                        stream.flush()
                        os.fsync(stream.fileno())
                os.fsync(dfd)
            elif action == "--native-clear":
                if not present:
                    raise ValueError
                native_probe(config, address, True)
                for name in expected:
                    os.unlink(name, dir_fd=dfd)
                os.fsync(dfd)
            else:
                raise ValueError
            return 0
        finally:
            os.close(dfd)
    finally:
        os.close(parent)


if __name__ == "__main__":
    try:
        if os.geteuid() != 0:
            raise ValueError("root required")
        raw = sys.stdin.read(16385)
        if len(raw) > 16384:
            raise ValueError
        if len(sys.argv) == 1:
            install(raw)
        elif len(sys.argv) == 2 and sys.argv[1] in ("--native-inspect", "--native", "--native-clear-inspect", "--native-clear"):
            sys.exit(native_action(raw, sys.argv[1]))
        else:
            raise ValueError
    except (OSError, ValueError, KeyError, TypeError, json.JSONDecodeError):
        print("aginctus opencode: provisioning failed", file=sys.stderr)
        sys.exit(1)
