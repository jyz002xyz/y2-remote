#!/usr/bin/env bash
# Tells whether the executables in bin/ (what the resident units run, see install-user-units.sh) are built from the
# sources of a revision, so that a change is not called "web only" while the running gateway is older than the web
# page it serves (2026-12-22: the gateway built three days earlier did not serve the web's new files and the page
# stayed black).
#
#   ./scripts/check-deployed.sh            compare with HEAD
#   ./scripts/check-deployed.sh <rev>      compare with another revision (e.g. origin/main)
#   ./scripts/check-deployed.sh -C <dir> [<rev>]   the bin/ and the repository at <dir> (e.g. from a git worktree,
#                                          which has no bin/ of its own)
#
# Read only: it reads the build information of bin/gateway and bin/helper-linux (go version -m) and the git history.
# It does not connect to the gateway or the helper, and does not touch systemd. The web page is served from web/ as it
# is (no build), so it is always the working tree's.
#
# Exit status: 0 when nothing needs a rebuild, 1 when a rebuild is needed (or a build's source is unknown), 2 on a
# usage error.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
if [[ ${1:-} == -C ]]; then
  [[ -n ${2:-} ]] || { echo "usage: $0 [-C <dir>] [<rev>]" >&2; exit 2; }
  repo=$(cd "$2" && pwd)
  shift 2
fi
rev=${1:-HEAD}
cd "$repo"
target=$(git rev-parse --verify --quiet "$rev^{commit}") || { echo "unknown revision: $rev" >&2; exit 2; }

status=0
# check NAME PATHS...: the executable bin/NAME and the source paths it is built from
check() {
  local name=$1
  shift
  local exe=bin/$name built modified
  if [[ ! -x $exe ]]; then
    echo "$name: not built (bin/$name is missing)"
    return
  fi
  built=$(go version -m "$exe" 2>/dev/null | awk -F'=' '/vcs.revision=/{print $2}')
  modified=$(go version -m "$exe" 2>/dev/null | awk -F'=' '/vcs.modified=/{print $2}')
  if [[ -z $built ]] || ! git cat-file -e "$built^{commit}" 2>/dev/null; then
    echo "$name: REBUILD NEEDED (the source revision of bin/$name is unknown: ${built:-none})"
    status=1
    return
  fi
  local changed
  changed=$(git diff --name-only "$built" "$target" -- "$@" | wc -l)
  if [[ $modified == true ]]; then
    echo "$name: REBUILD NEEDED (built from ${built:0:7} with uncommitted changes)"
    status=1
  elif ((changed > 0)); then
    echo "$name: REBUILD NEEDED (built from ${built:0:7}; $changed file(s) it is built from changed up to ${target:0:7})"
    status=1
  else
    echo "$name: up to date (built from ${built:0:7}; nothing it is built from changed up to ${target:0:7})"
  fi
}

# The Go workspace: the gateway and the Linux helper use the ipc module too
check gateway gateway ipc go.work go.work.sum
check helper-linux helper-linux ipc go.work go.work.sum
# y2-capture (C) carries no build information: compare its time with the last change of its sources
if [[ -x bin/y2-capture ]]; then
  last=$(git log -1 --format=%ct "$target" -- capture)
  built_at=$(stat -c %Y bin/y2-capture)
  if [[ -n $last ]] && ((built_at < last)); then
    echo "y2-capture: REBUILD NEEDED (bin/y2-capture is older than the last change of capture/ up to ${target:0:7})"
    status=1
  else
    echo "y2-capture: up to date (bin/y2-capture is newer than the last change of capture/ up to ${target:0:7})"
  fi
fi
# A running process started before bin/ was rebuilt still runs the old executable (shown as deleted in /proc)
for name in gateway helper-linux; do
  for pid in $(pgrep -u "$(id -u)" -f "^$repo/bin/$name( |$)" || true); do
    exe=$(readlink "/proc/$pid/exe" 2>/dev/null || true)
    if [[ $exe == *" (deleted)" ]]; then
      echo "$name: RESTART NEEDED (PID $pid still runs the executable that bin/$name replaced)"
      status=1
    fi
  done
done
if ((status != 0)); then
  echo "-> rebuild with ./scripts/install-user-units.sh (and restart the helper as it says)"
fi
exit "$status"
