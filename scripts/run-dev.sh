#!/usr/bin/env bash
# Builds and starts the mock helper and the gateway (for development). Ctrl-C stops both.
#
# Usage:
#   ./scripts/run-dev.sh [extra gateway arguments...]
#       Local setup. Open http://localhost:8443/ (the RP ID is localhost)
#   ./scripts/run-dev.sh --serve [extra gateway arguments...]
#       serve setup. Still listens on 127.0.0.1:8443; tailscale serve terminates TLS, and ICE is received on this
#       machine's Tailscale address. The RP ID and -allow-host are the MagicDNS name.
#       The gateway and the helper stop automatically after 60 minutes (start tailscale serve separately; docs/CONFIGURATION.md)
#       The name and IP come from tailscale (override with Y2_SERVE_HOST / Y2_SERVE_IP)
#   ./scripts/run-dev.sh --direct [extra gateway arguments...]
#       Direct TLS setup (phase 1b). The gateway listens with TLS on the Tailscale address:8443 and receives ICE on the
#       same address. The RP ID is Y2_RP_ID (required, e.g. rd.example.net); the allowed Host is <hostname>.<RP ID>
#       (Origin https://<name>:8443). The certificate is the default /etc/y2-remote/tls/{fullchain,privkey}.pem
#       (issued and renewed by something else; the gateway only reads it). For another certificate, pass -tls-cert /
#       -tls-key as extra arguments. The gateway and the helper stop automatically after 60 minutes
#       (override with Y2_RP_ID / Y2_DIRECT_HOST / Y2_SERVE_IP / Y2_DIRECT_PORT)
#   --helper-linux (combined with a setup above, e.g. ./scripts/run-dev.sh --direct --helper-linux -debug)
#       Uses helper-linux (phase 2a) instead of the mock, and really shares and controls this user's GNOME desktop.
#       While screen sharing, GNOME's top bar shows an indicator. Extra helper-linux arguments go in Y2_HELPER_ARGS
#       (e.g. Y2_HELPER_ARGS="-max-width 1280 -debug"). Started from SSH, it connects to the same user's session bus and works
set -euo pipefail
cd "$(dirname "$0")/.."

mode=local
helper=mock
while (($# > 0)); do
  case $1 in
    --serve) mode=serve ;;
    --direct) mode=direct ;;
    --helper-linux) helper=linux ;;
    *) break ;;
  esac
  shift
done

mkdir -p bin
# If the resident gateway (phase 2b, y2-remote-gateway.service) is running, do not stop it. It could not listen on the
# same port, and moreover the resident gateway would connect to the helper started here (default socket), making the
# seat0 desktop remotely controllable (sharing seat0 is limited to development and tests at the machine; decided 2026-12-15)
if systemctl --user is-active --quiet y2-remote-gateway.service 2>/dev/null; then
  echo "The resident gateway (y2-remote-gateway.service) is running. Stop it first:" >&2
  echo "  systemctl --user stop y2-remote-gateway.service (start it again when done)" >&2
  exit 1
fi
CGO_ENABLED=0 go build -o bin/gateway ./gateway/cmd/gateway
if [[ $helper == linux ]]; then
  CGO_ENABLED=0 go build -o bin/helper-linux ./helper-linux/cmd/helper-linux
  # shellcheck disable=SC2206 # pass the space-separated extra arguments as they are
  helper_cmd=(./bin/helper-linux -config none ${Y2_HELPER_ARGS:-})
else
  CGO_ENABLED=0 go build -o bin/mockhelper ./mockhelper
  helper_cmd=(./bin/mockhelper)
fi

args=()
stop=()
if [[ $mode == serve ]]; then
  host=${Y2_SERVE_HOST:-$(tailscale status --json | python3 -c 'import json,sys; print(json.load(sys.stdin)["Self"]["DNSName"].rstrip("."))')}
  ip=${Y2_SERVE_IP:-$(tailscale ip -4 | head -n 1)}
  if [[ -z $host || -z $ip ]]; then
    echo "cannot get the Tailscale MagicDNS name or IP (they can be set with Y2_SERVE_HOST / Y2_SERVE_IP)" >&2
    exit 1
  fi
  args=(-allow-host "$host" -ice-ip "$ip" -rp-id "$host")
  stop=(timeout --signal=TERM --kill-after=10s 60m)
elif [[ $mode == direct ]]; then
  rp=${Y2_RP_ID:-}
  if [[ -z $rp ]]; then
    echo "the direct TLS setup needs Y2_RP_ID (the certificate's domain, e.g. rd.example.net)" >&2
    exit 1
  fi
  host=${Y2_DIRECT_HOST:-$(hostname -s | tr '[:upper:]' '[:lower:]').$rp}
  ip=${Y2_SERVE_IP:-$(tailscale ip -4 | head -n 1)}
  dport=${Y2_DIRECT_PORT:-8443}
  if [[ -z $ip ]]; then
    echo "cannot get the Tailscale IP (it can be set with Y2_SERVE_IP)" >&2
    exit 1
  fi
  args=(-listen "$ip:$dport" -ice-ip "$ip" -rp-id "$rp" -allow-host "$host")
  stop=(timeout --signal=TERM --kill-after=10s 60m)
fi

# Start both in the background and stop them explicitly on Ctrl-C (INT), TERM and exit
# (timeout creates its own process group, so the terminal's Ctrl-C does not reach the children).
# Stop in the reverse order of starting (gateway -> mock): wait for the gateway's shutdown (release_all on disconnect,
# etc.) to finish before stopping the mock. Stopping both at once lets the mock end first, and the gateway logs a
# connection reset
pids=()
# shellcheck disable=SC2329 # called from the trap
stop_all() {
  trap - EXIT INT TERM
  local i
  for ((i = ${#pids[@]} - 1; i >= 0; i--)); do
    kill "${pids[i]}" 2>/dev/null || true
    wait "${pids[i]}" 2>/dev/null || true
  done
}
trap stop_all EXIT INT TERM

"${stop[@]}" "${helper_cmd[@]}" &
pids+=($!)
if [[ $helper == linux ]]; then
  echo "The helper is helper-linux. While the gateway is connected, it shares this user's GNOME desktop (the top bar shows an indicator)"
fi

if [[ $mode == serve ]]; then
  echo "Starting in the serve setup (stops automatically at $(date -d '+60 minutes' '+%H:%M:%S'))"
  echo "  1. In another terminal, start tailscale serve (https://$host/ -> http://127.0.0.1:8443; docs/CONFIGURATION.md)"
  echo "  2. Issue an enrollment URL: ./bin/gateway enroll --admin --label phone"
  echo "  3. On the phone, open the printed https://$host/enroll#token=... and register a passkey"
elif [[ $mode == direct ]]; then
  echo "Starting in the direct TLS setup (stops automatically at $(date -d '+60 minutes' '+%H:%M:%S'); RP ID $rp)"
  echo "  1. The first time, issue an enrollment URL: ./bin/gateway enroll --admin --label NAME (one per passkey)"
  echo "  2. On the phone or another device, open https://$host:$dport/ (enroll with the printed https://$host:$dport/enroll#token=...)"
  echo "  If it refuses to start because it cannot read the certificate, check the printed reason (membership of the y2-remote-tls group, etc.)"
else
  echo "Open http://localhost:8443/ in a browser (localhost, not 127.0.0.1, because of WebAuthn)"
  echo "  The first time, run ./bin/gateway enroll --admin --label NAME in another terminal and open the printed URL to enroll"
fi
"${stop[@]}" ./bin/gateway -config none -web web "${args[@]}" "$@" &
pids+=($!)
wait "${pids[1]}" || true
