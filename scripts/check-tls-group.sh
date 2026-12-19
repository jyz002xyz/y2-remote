#!/usr/bin/env bash
# After joining the y2-remote-tls group and logging in again (or rebooting), checks that the gateway can read the
# certificate without sg (no sudo needed).
#
# Usage:
#   ./scripts/check-tls-group.sh
#
# Briefly starts a direct-TLS gateway on its own ports (18473/18474 by default) with a temporary directory
# (credentials, audit log, sockets, XDG directories), checks the following and stops it at once. The real credentials
# and audit log are not touched, and no mock is started.
#   1. The gateway process's /proc/<pid>/status Groups (supplementary groups) contain the GID of y2-remote-tls
#      (when started through sg it is the primary group (the effective GID in Gid); that is accepted too and shown as "via sg")
#   2. The log has "TLS certificate loaded" and the gateway started listening
#   3. curl from this machine (without -k) connects, the certificate verifies, and 200 is returned
# The result is printed as "OK" or "NG with reasons"; on NG the exit code is 1.
# Settings: Y2_RP_ID (required; the certificate's domain, e.g. rd.example.net), Y2_DIRECT_HOST, Y2_SERVE_IP,
#           Y2_CHECK_PORT, Y2_CHECK_ICE_PORT
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init

group=y2-remote-tls
rp=${Y2_RP_ID:-}
[[ -n $rp ]] || { echo "set Y2_RP_ID (the certificate's domain, e.g. rd.example.net)" >&2; exit 2; }
host=${Y2_DIRECT_HOST:-$(hostname -s | tr '[:upper:]' '[:lower:]').$rp}
ip=${Y2_SERVE_IP:-$(tailscale ip -4 2>/dev/null | head -n 1 || true)}
port=${Y2_CHECK_PORT:-18473}
iceport=${Y2_CHECK_ICE_PORT:-18474}

ng=()
fail() {
  echo "NG"
  printf '  - %s\n' "$@"
  exit 1
}

gid=$(getent group "$group" | cut -d: -f3 || true)
[[ -n $gid ]] || fail "the group $group does not exist (see the TLS steps in docs/CONFIGURATION.md)"
[[ -n $ip ]] || fail "cannot get the Tailscale IP (it can be set with Y2_SERVE_IP)"

# Does this shell itself have the group (if not, the gateway started from it does not either)
shell_has=no
for g in $(id -G); do
  [[ $g == "$gid" ]] && shell_has=yes
done

tmp=$(mktemp -d)
pid=
# shellcheck disable=SC2329 # called from the trap
cleanup() {
  if [[ -n $pid ]] && kill -0 "$pid" 2>/dev/null; then
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT INT TERM
y2_sandbox_env "$tmp"
envs=("${y2_sandbox_envs[@]}")
y2_sandbox_guard "$tmp/credentials" "$tmp/audit.log" "$tmp/admin.sock" "$tmp/helper.sock"

CGO_ENABLED=0 go build -o "$tmp/gateway" ./gateway/cmd/gateway

# Ports, sockets, credentials and audit log are all separate, so as not to overlap a running gateway
env "${envs[@]}" "$tmp/gateway" -config none -web web -listen "$ip:$port" -ice-ip "$ip" -ice-port "$iceport" \
  -rp-id "$rp" -allow-host "$host" \
  -cred-dir "$tmp/credentials" -audit-log "$tmp/audit.log" \
  -admin-socket "$tmp/admin.sock" -socket "$tmp/helper.sock" \
  >"$tmp/gateway.log" 2>&1 &
pid=$!

# Wait until it starts listening or the process exits (refused to start), up to 15 s
started=no
for _ in $(seq 1 60); do
  if grep -q 'msg=listening listen=' "$tmp/gateway.log"; then
    started=yes
    break
  fi
  kill -0 "$pid" 2>/dev/null || break
  sleep 0.25
done

# 1. The process's groups
proc_groups=
how=
if kill -0 "$pid" 2>/dev/null; then
  proc_groups=$(awk '/^Groups:/ { $1 = ""; sub(/^ /, ""); print }' "/proc/$pid/status")
  proc_egid=$(awk '/^Gid:/ { print $3 }' "/proc/$pid/status")
  for g in $proc_groups; do
    [[ $g == "$gid" ]] && how="in Groups (supplementary groups); effective without sg"
  done
  if [[ -z $how && $proc_egid == "$gid" ]]; then
    how="effective as the primary group (effective GID); started through sg, not in Groups (to check after a reboot, run without sg)"
  fi
  if [[ -z $how ]]; then
    ng+=("the gateway process's Groups do not contain $gid ($group) (Groups: ${proc_groups:-none}, effective GID: $proc_egid)")
  fi
else
  ng+=("the gateway exited right after starting (see the log below)")
fi
if [[ $shell_has != yes ]]; then
  ng+=("this shell's groups (id -G) do not contain $gid ($group); probably before a reboot or without logging in again (for now it can be started with sg $group -c)")
fi

# 2. Certificate loaded and listening
if grep -q 'msg="TLS certificate loaded"' "$tmp/gateway.log"; then
  cert_line=$(grep 'msg="TLS certificate loaded"' "$tmp/gateway.log" | grep -oE 'names=[^ ]+ not_after="[^"]*"' || true)
else
  ng+=("the log has no \"TLS certificate loaded\"")
fi
[[ $started == yes ]] || ng+=("it did not start listening")

# 3. Connection with certificate verification (the name is pointed at the Tailscale IP; check DNS separately with getent ahosts)
http=
if [[ $started == yes ]]; then
  http=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
    --resolve "$host:$port:$ip" "https://$host:$port/" 2>"$tmp/curl.err" || true)
  [[ $http == 200 ]] || ng+=("curl (without -k) to https://$host:$port/ does not return 200 (HTTP ${http:-none}: $(tr '\n' ' ' <"$tmp/curl.err"))")
fi

# Stop it, and check that nothing is left listening
kill -TERM "$pid" 2>/dev/null || true
wait "$pid" 2>/dev/null || true
pid=
if ss -ltn 2>/dev/null | grep -q "$ip:$port "; then
  ng+=("$ip:$port is still listening after the stop")
fi

if ((${#ng[@]} == 0)); then
  echo "OK"
  echo "  - $gid ($group) is effective in the gateway process: $how"
  echo "  - the certificate was loaded (${cert_line:-})"
  echo "  - curl (without -k) to https://$host:$port/ returned 200; nothing is left listening after the stop"
  exit 0
fi
echo "NG"
printf '  - %s\n' "${ng[@]}"
echo "  gateway log:"
sed 's/^/    /' "$tmp/gateway.log"
exit 1
