#!/bin/sh
# Fixed PostgreSQL 17 guest script. The new secret arrives only on stdin.
# psql's password command computes the SCRAM verifier client-side. Never
# interpolate a plaintext password into SQL or an external command argument.
set -eu
umask 077
export LC_ALL=C
IFS= read -r password
case "$password" in *[!A-Za-z0-9_-]*|'') exit 1;; esac
[ "${#password}" -ge 32 ] && [ "${#password}" -le 255 ]
dir="$(mktemp -d /run/aginctus/gateway/.rotation.XXXXXXXX)"
trap 'rm -f -- "$dir/pgpass" "$dir/error"; rmdir -- "$dir"' EXIT
printf '127.0.0.1:5432:litellm:litellm:%s\n' "$password" > "$dir/pgpass"
conn='host=127.0.0.1 port=5432 user=litellm dbname=litellm require_auth=scram-sha-256 connect_timeout=3'
old=/run/aginctus/gateway/postgres.pgpass
PGPASSFILE="$old" psql -X -w -v ON_ERROR_STOP=1 -d "$conn" -tAc 'SELECT 1' >/dev/null 2>&1
# The distinct replacement must not authenticate before the change.
if PGPASSFILE="$dir/pgpass" psql -X -w -d "$conn" -tAc 'SELECT 1' >/dev/null 2>"$dir/error"; then exit 1; fi
grep -Fq 'password authentication failed for user' "$dir/error"
# Supply both prompts via stdin on the noninteractive exec transport.
printf '\\password litellm\n%s\n%s\n' "$password" "$password" | PGPASSFILE="$old" psql -X -w -v ON_ERROR_STOP=1 -d "$conn" >/dev/null 2>&1
unset password
PGPASSFILE="$dir/pgpass" psql -X -w -v ON_ERROR_STOP=1 -d "$conn" -tAc 'SELECT 1' >/dev/null 2>&1
if PGPASSFILE="$old" psql -X -w -d "$conn" -tAc 'SELECT 1' >/dev/null 2>"$dir/error"; then exit 1; fi
grep -Fq 'password authentication failed for user' "$dir/error"
