"""Fixed loopback-only LiteLLM administrative operations for pinned runtime.

All request data travels over authenticated Incus exec stdin. Master key stays
in the protected guest file. Only key issuance returns a bounded secret reply
to its trusted administrator; no exception or upstream response is printed.
"""
import datetime
import http.client
import json
import math
import os
import re
import stat
import sys

ALIAS = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}\Z", re.ASCII)
SOURCE = re.compile(r"openai/[A-Za-z0-9][A-Za-z0-9_.-]{0,127}\Z", re.ASCII)
SECRET = re.compile(r"[!-~]{16,4096}\Z", re.ASCII)


def master_key():
    fd = os.open("/run/aginctus/gateway/master-key", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as handle:
        st = os.fstat(handle.fileno())
        if (not stat.S_ISREG(st.st_mode) or st.st_nlink != 1 or st.st_uid != os.geteuid()
                or stat.S_IMODE(st.st_mode) not in (0o400, 0o600)):
            raise ValueError
        key = handle.read(257).removesuffix(b"\n").decode("ascii")
    if not re.fullmatch(r"[A-Za-z0-9_-]{1,255}", key):
        raise ValueError
    return key


def request(path, key, payload=None):
    conn = http.client.HTTPConnection("127.0.0.1", 4000, timeout=15)
    headers = {"Authorization": "Bearer " + key, "Accept": "application/json"}
    body = None
    if payload is not None:
        headers["Content-Type"] = "application/json"
        body = json.dumps(payload)
    try:
        conn.request("GET" if body is None else "POST", path, body=body, headers=headers)
        response = conn.getresponse()
        status = response.status
        if status not in (200, 201):
            return status, None
        raw = response.read(1048577)
        if len(raw) > 1048576:
            raise ValueError
        return status, json.loads(raw)
    finally:
        conn.close()


def require(path, key, payload=None):
    status, data = request(path, key, payload)
    if status not in (200, 201):
        raise ValueError
    return data


def models(key):
    data = require("/v1/models", key)
    items = data.get("data")
    if not isinstance(items, list) or any(not isinstance(row, dict) or not isinstance(row.get("id"), str) for row in items):
        raise ValueError
    return {row["id"] for row in items}


def issued_key(data, master):
    key = data.get("key")
    if not isinstance(key, str) or not key.startswith("sk-") or not SECRET.fullmatch(key) or key == master:
        raise ValueError
    return key


def verify_issue(data, alias, key):
    budget = data.get("max_budget")
    if (data.get("models") != [alias] or isinstance(budget, bool) or not isinstance(budget, (float, int))
            or not math.isfinite(budget) or not 0 < budget <= 1):
        return False
    when = datetime.datetime.fromisoformat(data["expires"].replace("Z", "+00:00"))
    now = datetime.datetime.now(datetime.timezone.utc)
    return when.tzinfo is not None and now < when <= now + datetime.timedelta(minutes=65) and models(key) == {alias}


def execute(action, data):
    if not isinstance(data, dict) or not ALIAS.fullmatch(data["model"]):
        raise ValueError
    alias = data["model"]
    master = master_key()
    if action == "register-model":
        if set(data) != {"model", "source", "key"} or not SOURCE.fullmatch(data["source"]) or not SECRET.fullmatch(data["key"]) or data["key"] == master:
            raise ValueError
        if alias in models(master):
            raise ValueError
        require("/model/new", master, {
            "model_name": alias,
            "litellm_params": {"model": data["source"], "api_key": data["key"]},
            "model_info": {"mode": "responses"},
        })
        return {"verified": alias in models(master)}
    if action == "issue-key":
        if set(data) != {"model", "keyAlias"} or not ALIAS.fullmatch(data["keyAlias"]) or alias not in models(master):
            raise ValueError
        response = require("/key/generate", master, {
            "models": [alias], "duration": "1h", "max_budget": 1,
            "max_parallel_requests": 1, "rpm_limit": 5, "key_alias": data["keyAlias"],
            "allowed_routes": ["llm_api_routes", "/v1/models"],
        })
        key = issued_key(response, master)
        # Preserve a usable key even if subsequent scope verification fails;
        # caller retains it in the protected store for explicit investigation.
        try:
            verified = verify_issue(response, alias, key)
        except Exception:
            verified = False
        return {"verified": verified, "key": key}
    if action == "verify-key":
        if set(data) != {"model", "key"} or not SECRET.fullmatch(data["key"]) or data["key"] == master:
            raise ValueError
        return {"verified": models(data["key"]) == {alias}}
    if action == "verify-revoked":
        if set(data) != {"model", "key"} or not SECRET.fullmatch(data["key"]) or data["key"] == master:
            raise ValueError
        status, _ = request("/v1/models", data["key"])
        return {"verified": status in (401, 403)}
    if action == "revoke-key":
        if set(data) != {"model", "key"} or not SECRET.fullmatch(data["key"]) or not data["key"].startswith("sk-") or data["key"] == master:
            raise ValueError
        key = data["key"]
        response = require("/key/delete", master, {"keys": [key]})
        deleted = response.get("deleted_keys")
        if not isinstance(deleted, list) or not deleted:
            raise ValueError
        status, _ = request("/v1/models", key)
        return {"verified": status in (401, 403)}
    raise ValueError


if __name__ == "__main__":
    try:
        if os.geteuid() != 0 or len(sys.argv) != 2:
            raise ValueError
        raw = sys.stdin.buffer.read(16385)
        if len(raw) > 16384:
            raise ValueError
        result = execute(sys.argv[1], json.loads(raw))
        sys.stdout.write(json.dumps(result, separators=(",", ":")))
    except Exception:
        sys.exit(1)
