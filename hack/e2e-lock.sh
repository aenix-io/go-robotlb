#!/usr/bin/env bash
# e2e-lock.sh <lock> <command>... — run command while holding the lock.
# A dead PID is stale only when a second read names the same PID, so a normal
# release is not an error. TERM and HUP traps run after the foreground command,
# keeping the wrapper's lock until the child exits. Cleanup ignores INT, TERM
# and HUP: a second interrupt there would leave the lock behind.
set -euo pipefail

lock="${1:?usage: e2e-lock.sh <lock> <command>...}"
shift
[[ $# -gt 0 ]] || { echo "usage: e2e-lock.sh <lock> <command>..." >&2; exit 2; }
printf -v recovery '%q' "${lock}"

announced=0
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
  if [[ "${owner}" =~ ^[0-9]+$ ]] && ! kill -0 "${owner}" 2>/dev/null; then
    current="$(cat "${lock}/pid" 2>/dev/null || true)"
    if [[ "${current}" == "${owner}" ]]; then
      echo "stale e2e lock ${lock}: owner PID ${owner} is not running; recover with: rm -r ${recovery}" >&2
      exit 1
    fi
    owner="${current}"
  fi
  if [[ "${announced}" -eq 0 ]]; then
    if [[ "${owner}" =~ ^[0-9]+$ ]]; then
      echo "waiting for PID ${owner}, holder of ${lock}"
    else
      echo "waiting for ${lock} (owner unknown); if the owner is gone, recover with: rm -r ${recovery}"
    fi
    announced=1
  fi
  sleep 1
done

trap 'trap "" INT TERM HUP; rm -f -- "${lock}/pid"; rmdir -- "${lock}"' EXIT
trap 'exit 143' TERM
trap 'exit 129' HUP
printf '%s\n' "$$" > "${lock}/pid"
"$@"
