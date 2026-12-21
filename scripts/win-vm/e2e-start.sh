#!/usr/bin/env bash
# Starts the end-to-end client against the gateway on the Windows test machine (scripts/win-vm/README.md):
# copies the probe and enrollment scripts to the machine, makes a one-time administrator enrollment URL there (label
# auto-e2e), moves it to a private local file (removed on the machine at once and locally once the client has read it),
# and starts e2e-client.mjs in the background with its command socket in DIR.
#
#   e2e-start.sh DIR
#
# Environment: Y2_VM (user@address, required), Y2_VM_KEY (the ssh key, required), Y2_VM_WORK (the work folder under
# the user's profile on the machine, default y2work; it must hold run-as-task.ps1). The tunnel to the gateway
# (127.0.0.1:28443 and 28444) must already be up. Stop with: curl --unix-socket DIR/client.sock -d '{"op":"quit"}' http://x/do
set -euo pipefail
dir=${1:?usage: e2e-start.sh DIR}
: "${Y2_VM:?set Y2_VM to user@address}" "${Y2_VM_KEY:?set Y2_VM_KEY to the ssh key}"
work=${Y2_VM_WORK:-y2work}
here=$(cd "$(dirname "$0")" && pwd)
ssh_opts=(-i "$Y2_VM_KEY" -o IdentitiesOnly=yes -o BatchMode=yes -o LogLevel=ERROR)
umask 077
mkdir -p "$dir"
scp -q "${ssh_opts[@]}" "$here/vm-probe.ps1" "$here/vm-enroll.ps1" "$Y2_VM:$work/"
ssh "${ssh_opts[@]}" "$Y2_VM" "powershell -NoProfile -ExecutionPolicy Bypass -File %USERPROFILE%\\$work\\run-as-task.ps1 vm-enroll.ps1 60"
url="$dir/enroll.txt"
trap 'rm -f "$url"' EXIT
scp -q "${ssh_opts[@]}" "$Y2_VM:$work/e2e-enroll.txt" "$url"
ssh "${ssh_opts[@]}" "$Y2_VM" "del /q %USERPROFILE%\\$work\\e2e-enroll.txt"
rm -f "$dir/client.sock"
nohup node "$here/e2e-client.mjs" --url-file "$url" --socket "$dir/client.sock" >"$dir/client.log" 2>&1 &
for _ in $(seq 1 60); do
  sleep 1
  if [ -S "$dir/client.sock" ]; then cat "$dir/client.log"; exit 0; fi
  if ! kill -0 $! 2>/dev/null; then cat "$dir/client.log"; exit 1; fi
done
echo 'the client did not get ready in 60 seconds' >&2
cat "$dir/client.log"
exit 1
