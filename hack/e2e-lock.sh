#!/usr/bin/env bash
# e2e-lock.sh <lock> <command>... — run command while holding the lock.
# A start marker beside the PID tells a dead or replaced owner from a live one,
# also when another user owns it, unless /proc hides other users' processes
# (hidepid). proc ticks survive clock steps; the ps fallback uses UTC. Both
# files are re-read before refusal, so a normal release is not an error. TERM
# and HUP traps run after the foreground command, keeping the wrapper's lock
# until the child exits. Cleanup ignores INT, TERM and HUP: a second interrupt
# there would leave the lock behind.
set -euo pipefail

lock="${1:?usage: e2e-lock.sh <lock> <command>...}"
shift
[[ $# -gt 0 ]] || { echo "usage: e2e-lock.sh <lock> <command>..." >&2; exit 2; }
printf -v recovery '%q' "${lock}"

process_start() {
  local pid="$1" stat start
  local -a fields
  if [[ -r "/proc/${pid}/stat" ]]; then
    stat="$(< "/proc/${pid}/stat")"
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

# Computed before mkdir: the lock must not exist without its owner for as
# long as ps takes to run.
self_start="$(process_start "$$")"
announced=""
ownerless=""
while true; do
  # mkdir has no distinct EEXIST exit status. Its C-locale diagnostic
  # separates contention from path errors without a racy directory check.
  if error="$(LC_ALL=C mkdir -- "${lock}" 2>&1)"; then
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
  if [[ "${owner}" =~ ^[0-9]+$ ]]; then
    actual_start="$(process_start "${owner}" 2>/dev/null || true)"
    # Empty means no live owner is visible. Markers of different formats, a
    # legacy lock's empty one included, are never compared.
    if [[ -z "${actual_start}" ]] ||
      [[ "${owner_start%%:*}" == "${actual_start%%:*}" && "${actual_start}" != "${owner_start}" ]]; then
      current_pid="$(cat "${lock}/pid" 2>/dev/null || true)"
      current_start="$(cat "${lock}/start" 2>/dev/null || true)"
      if [[ "${current_pid}" == "${owner}" && "${current_start}" == "${owner_start}" ]]; then
        if [[ -n "${actual_start}" ]]; then
          echo "stale e2e lock ${lock}: owner PID ${owner} was replaced; recover with: rm -r ${recovery}" >&2
        else
          echo "stale e2e lock ${lock}: owner PID ${owner} is not running; recover with: rm -r ${recovery}" >&2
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
    echo "waiting for ${lock} (owner unknown); if the owner is gone, recover with: rm -r ${recovery}"
    announced=unknown
  fi
  sleep 1
done

trap 'trap "" INT TERM HUP; rm -f -- "${lock}/pid" "${lock}/start"; rmdir -- "${lock}"' EXIT
trap 'exit 143' TERM
trap 'exit 129' HUP
printf '%s\n' "${self_start}" > "${lock}/start"
printf '%s\n' "$$" > "${lock}/pid"
"$@"
