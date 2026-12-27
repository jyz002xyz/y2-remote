# shellcheck shell=bash
# Sandbox helpers for test scripts: run tests with temporary XDG directories and refuse to touch the resident
# (installed and running) y2-remote's sockets, configuration and state.
#
# Usage (in a bash script, before starting anything):
#   . "$(dirname "$0")/lib/test-sandbox.sh"
#   y2_sandbox_init                      # remember the resident paths from the current environment
#   tmp=$(mktemp -d)
#   y2_sandbox_env "$tmp"                # creates $tmp/{run,config,state} (0700) and fills the array y2_sandbox_envs
#   y2_sandbox_guard "$sock" "$conf" ... # aborts (exit 1) if a path is, contains, or is inside a resident path
#   env "${y2_sandbox_envs[@]}" ./bin/gateway ...
#
# y2_sandbox_export "$tmp" does the same as y2_sandbox_env and also exports the variables into the current shell,
# so that every later command (go test, the gateway, the CLI) uses the temporary directories by default.
# The resident paths are computed only for comparison; nothing here opens, connects to or modifies them.

y2_sandbox_resident=()

# y2_sandbox_init records the resident y2-remote paths derived from the environment the script was started with.
y2_sandbox_init() {
  local run=${XDG_RUNTIME_DIR:-} cfg=${XDG_CONFIG_HOME:-$HOME/.config} st=${XDG_STATE_HOME:-$HOME/.local/state}
  y2_sandbox_resident=("$cfg/y2-remote" "$st/y2-remote" "$HOME/.y2-remote" /etc/y2-remote)
  if [[ -n $run ]]; then
    y2_sandbox_resident+=("$run/y2-remote")
  fi
  # The defaults (in case the variables were already changed by the caller)
  y2_sandbox_resident+=("$HOME/.config/y2-remote" "$HOME/.local/state/y2-remote" "/run/user/$(id -u)/y2-remote")
  y2_sandbox_sweep /tmp
}

# y2_sandbox_sweep dir: remove the test directories in dir that an earlier run could not remove (killed, power cut):
# only this user's own real directories with the names the test scripts use, untouched for more than a day (a run
# takes minutes). /tmp may be in memory, so they would take that until the next restart.
y2_sandbox_sweep() {
  local names='(selftest(-int|-hl|-big)?|test-settings(-chrome)?|cleanuptest|keeptest|colortest|virtualtest|inputtest|ibus-sandbox)'
  find "$1" -mindepth 1 -maxdepth 1 -type d -user "$(id -u)" -mmin +1440 -regextype posix-extended \
    -regex ".*/y2-$names\.[A-Za-z0-9]{6}" -exec rm -rf -- {} + 2>/dev/null || true
}

_y2_real() { realpath -m -- "$1"; }

# _y2_overlaps a b: true when a equals b, or one is inside the other.
_y2_overlaps() {
  local a b
  a=$(_y2_real "$1")
  b=$(_y2_real "$2")
  [[ $a == "$b" || $a == "$b"/* || $b == "$a"/* ]]
}

# y2_sandbox_guard path...: abort when any path overlaps a resident path.
y2_sandbox_guard() {
  local p r
  if [[ ${#y2_sandbox_resident[@]} -eq 0 ]]; then
    echo "test-sandbox: y2_sandbox_init was not called" >&2
    exit 1
  fi
  for p in "$@"; do
    [[ -z $p ]] && continue
    for r in "${y2_sandbox_resident[@]}"; do
      if _y2_overlaps "$p" "$r"; then
        echo "test-sandbox: refusing to use $p: it overlaps the resident y2-remote path $r" >&2
        exit 1
      fi
    done
  done
}

# y2_sandbox_env dir: create dir/{run,config,state} (0700), check them, and set y2_sandbox_envs.
y2_sandbox_env() {
  local d=$1
  mkdir -p "$d/run" "$d/config" "$d/state"
  chmod 700 "$d/run" "$d/config" "$d/state"
  y2_sandbox_guard "$d" "$d/run/y2-remote" "$d/config/y2-remote" "$d/state/y2-remote"
  # shellcheck disable=SC2034 # used by the scripts that source this file
  y2_sandbox_envs=(XDG_RUNTIME_DIR="$d/run" XDG_CONFIG_HOME="$d/config" XDG_STATE_HOME="$d/state")
}

# y2_sandbox_export dir: like y2_sandbox_env, and export the variables into the current shell.
# Note: programs that need the real desktop session (Wayland, D-Bus) find it through XDG_RUNTIME_DIR; scripts that
# drive the real desktop must use y2_sandbox_env and pass explicit socket paths instead.
y2_sandbox_export() {
  y2_sandbox_env "$1"
  export XDG_RUNTIME_DIR="$1/run" XDG_CONFIG_HOME="$1/config" XDG_STATE_HOME="$1/state"
}
