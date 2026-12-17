#!/usr/bin/env bash
# e2e-lock.sh <lock> <command>... — run command while holding the lock.
# A start marker beside the PID tells a dead or replaced owner from a live one,
# also when another user owns it. When /proc hides other users' processes
# (hidepid), kill -0 still tells a live owner from a dead one, but a replaced
# owner then passes for the original. proc ticks survive clock steps; the ps
# fallback uses UTC. Both files are re-read before a dead or replaced owner
# is refused, so a normal release is not an error. TERM and HUP traps run
# after the foreground command, keeping the wrapper's lock until the child
# exits. Cleanup ignores INT, TERM and HUP: a second interrupt there would
# leave the lock behind.
# E2E_LOCK_PROC_ROOT replaces /proc for the tests only.
set -euo pipefail

lock="${1:?usage: e2e-lock.sh <lock> <command>...}"
shift
[[ $# -gt 0 ]] || { echo "usage: e2e-lock.sh <lock> <command>..." >&2; exit 2; }
printf -v recovery '%q' "${lock}"
proc_root="${E2E_LOCK_PROC_ROOT:-/proc}"

lock_is_mine() {
  [[ -n "$(find "${lock}" -maxdepth 0 -user "$(id -u)" 2>/dev/null)" ]]
}

# Only its owner or root can remove another user's lock.
recovery_command() {
  if lock_is_mine; then
    printf 'rm -r %s' "${recovery}"
  else
    printf 'rm -r %s as the user who owns it, or as root' "${recovery}"
  fi
}

process_start() {
  local pid="$1" stat start
  local -a fields
  if [[ -r "${proc_root}/${pid}/stat" ]]; then
    stat="$(< "${proc_root}/${pid}/stat")"
    [[ -n "${stat}" ]] || return 1
    # proc(5) starttime is field 22; fields after the last ')' start at 3.
    read -r -a fields <<< "${stat##*) }"
    [[ "${#fields[@]}" -gt 19 ]] || return 1
    printf 'proc:%s\n' "${fields[19]}"
  else
    start="$(LC_ALL=C TZ=UTC0 ps -p "${pid}" -o lstart= 2>/dev/null)" || return 1
    printf 'ps:%s\n' "${start}"
  fi
}

# kill -0 fails with EPERM, not ESRCH, for another user's live process, also
# one that hidepid hides from /proc and ps.
process_exists() {
  local error
  error="$(export LC_ALL=C; kill -0 "$1" 2>&1)" && return 0
  [[ "${error}" == *"Operation not permitted"* ]]
}

# Computed before mkdir: the lock must not exist without its owner for as
# long as ps, or the subshell that reads the umask, takes to run.
self_start="$(process_start "$$")"
caller_umask="$(umask)"
announced=""
ownerless=""
while true; do
  # mkdir has no distinct EEXIST exit status. Its C-locale diagnostic
  # separates contention from path errors without a racy directory check.
  if error="$(LC_ALL=C mkdir -m 755 -- "${lock}" 2>&1)"; then
    break
  fi
  if [[ "${error}" != *": File exists" ]]; then
    printf 'cannot create e2e lock %s: %s\n' "${lock}" "${error}" >&2
    exit 1
  fi
  if [[ ! -d "${lock}" && ( -e "${lock}" || -L "${lock}" ) ]]; then
    printf 'cannot create e2e lock %s: not a directory\n' "${lock}" >&2
    exit 1
  fi
  owner="$(cat "${lock}/pid" 2>/dev/null || true)"
  owner_start="$(cat "${lock}/start" 2>/dev/null || true)"
  # Only this script writes the file, with a positive PID. kill -0 with 0
  # checks the caller's process group, and with -1 every process, so only a
  # positive PID is passed to it.
  if [[ -n "${owner}" && ! "${owner}" =~ ^[1-9][0-9]*$ ]]; then
    printf -v shown '%q' "${owner}"
    echo "stale e2e lock ${lock}: its pid file holds ${shown}, not a PID; recover with: $(recovery_command)" >&2
    exit 1
  fi
  if [[ "${owner}" =~ ^[0-9]+$ ]]; then
    actual_start="$(process_start "${owner}" 2>/dev/null || true)"
    # Empty means neither /proc nor ps shows the owner. Markers of different
    # formats, a legacy lock's empty one included, are never compared.
    if [[ -z "${actual_start}" ]] && ! lock_is_mine && process_exists "${owner}"; then
      # Another user's owner, alive but hidden: its start cannot be compared,
      # so it stays the owner. hidepid never hides this user's own processes,
      # so on an own lock an owner neither shows has gone.
      :
    elif [[ -z "${actual_start}" ]] ||
      [[ "${owner_start%%:*}" == "${actual_start%%:*}" && "${actual_start}" != "${owner_start}" ]]; then
      current_pid="$(cat "${lock}/pid" 2>/dev/null || true)"
      current_start="$(cat "${lock}/start" 2>/dev/null || true)"
      if [[ "${current_pid}" == "${owner}" && "${current_start}" == "${owner_start}" ]]; then
        if [[ -n "${actual_start}" ]]; then
          echo "stale e2e lock ${lock}: owner PID ${owner} was replaced; recover with: $(recovery_command)" >&2
        else
          echo "stale e2e lock ${lock}: owner PID ${owner} is not running; recover with: $(recovery_command)" >&2
        fi
        exit 1
      fi
      owner="${current_pid}"
    fi
  fi
  if [[ "${owner}" =~ ^[0-9]+$ ]]; then
    ownerless=""
    if [[ "${owner}" != "${announced}" ]]; then
      echo "waiting for PID ${owner}, holder of ${lock}"
      announced="${owner}"
    fi
  elif [[ -z "${ownerless}" ]]; then
    # A lock is without its PID for a moment while it is taken or released;
    # one still without it a check later has lost its owner.
    ownerless=1
  elif [[ "${announced}" != unknown ]]; then
    echo "waiting for ${lock} (owner unknown); if the owner is gone, recover with: $(recovery_command)"
    announced=unknown
  fi
  sleep 1
done

trap 'trap "" INT TERM HUP; rm -f -- "${lock}/pid" "${lock}/start"; rmdir -- "${lock}"' EXIT
trap 'exit 143' TERM
trap 'exit 129' HUP
# Readable whatever the caller's umask, so another user's run can name the
# owner and tell a dead one from a live one; the command keeps that umask.
umask 022
printf '%s\n' "${self_start}" > "${lock}/start"
printf '%s\n' "$$" > "${lock}/pid"
umask "${caller_umask}"
"$@"
