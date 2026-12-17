#!/usr/bin/env bash
# e2e-lock_test.sh — tests for the lock around make test-e2e.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_dir="$(cd "${script_dir}/.." && pwd)"
scratch="$(mktemp -d)"
home="${scratch}/home"
state="${scratch}/state"
lock="${scratch}/e2e.lock"
mkdir -p "${home}" "${state}"
trap 'rm -rf "${scratch}"' EXIT

fail=0

cat > "${state}/submake" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s:start\n' "${RUN_NAME}" >> "${STATE}/events"
: > "${STATE}/${RUN_NAME}.started"
if [[ "${RUN_NAME}" == "first" ]]; then
  while [[ ! -e "${STATE}/release-first" ]]; do
    sleep 0.02
  done
fi
printf '%s:end\n' "${RUN_NAME}" >> "${STATE}/events"
if [[ "${RUN_NAME}" == "deadline-success" ]]; then
  exit 0
fi
exit "${SUBMAKE_STATUS:-0}"
EOF
chmod +x "${state}/submake"

run_target() {
  local name="$1"
  HOME="${home}" RUN_NAME="${name}" STATE="${state}" SUBMAKE_STATUS="${2:-0}" \
    make --no-print-directory --directory "${repo_dir}" test-e2e MAKE="${state}/submake" E2E_LOCK="${3:-${lock}}" \
    > "${state}/${name}.output" 2>&1
}

process_tree() {
  local parent="$1" child
  for child in $(pgrep -P "${parent}" 2>/dev/null || true); do
    process_tree "${child}"
  done
  printf '%s\n' "${parent}"
}

terminate_tree() {
  local -a pids
  read -r -a pids <<< "$(process_tree "$1" | tr '\n' ' ')"
  kill -TERM "${pids[@]}" 2>/dev/null || true
}

# wait_with_deadline <pid> [what]: waits for pid and returns its status, or
# 124 past the deadline. The tree is collected before the first signal and
# gets KILL if it outlives TERM by a second, because the lock's cleanup
# ignores TERM. With what, a missed deadline fails the case.
wait_with_deadline() {
  local pid="$1" what="${2:-}" flag="${state}/deadline.$1" watchdog status=0
  rm -f "${flag}"
  (
    sleep 5
    : > "${flag}"
    read -r -a tree <<< "$(process_tree "${pid}" | tr '\n' ' ')"
    kill -TERM "${tree[@]}" 2>/dev/null || true
    for _ in {1..50}; do
      kill -0 "${tree[@]}" 2>/dev/null || exit 0
      sleep 0.02
    done
    kill -KILL "${tree[@]}" 2>/dev/null || true
  ) &
  watchdog=$!
  wait "${pid}" 2>/dev/null || status=$?
  # Past the deadline the waited PID can die on TERM while a descendant
  # ignores it; the watchdog must live on to send KILL.
  if [[ ! -e "${flag}" ]]; then
    terminate_tree "${watchdog}"
  fi
  wait "${watchdog}" 2>/dev/null || true
  if [[ ! -e "${flag}" ]]; then
    return "${status}"
  fi
  rm -f "${flag}"
  if [[ -n "${what}" ]]; then
    echo "FAIL - ${what} did not finish within the deadline"
    fail=1
  fi
  return 124
}

run_target_with_deadline() {
  run_target "$@" &
  wait_with_deadline $!
}

# A failed case can leave the lock behind; the next case starts without it.
remove_lock() {
  rm -rf "${lock}"
}

wait_for() {
  local path="$1"
  for _ in {1..250}; do
    [[ -e "${path}" ]] && return 0
    sleep 0.02
  done
  return 1
}

process_start_for_test() {
  local pid="$1" stat
  local -a stat_fields
  if [[ -r "/proc/${pid}/stat" ]]; then
    stat="$(< "/proc/${pid}/stat")"
    read -r -a stat_fields <<< "${stat##*) }"
    printf 'proc:%s\n' "${stat_fields[19]}"
  else
    printf 'ps:%s\n' "$(LC_ALL=C TZ=UTC0 ps -p "${pid}" -o lstart= 2>/dev/null)"
  fi
}

exercise_concurrent_run() {
  local signal="$1" label="$2" owner="" expected_wait first_pid second_pid
  rm -f "${state}/first.started" "${state}/second.started" "${state}/release-first"
  : > "${state}/events"
  run_target first &
  first_pid=$!
  if ! wait_for "${state}/first.started"; then
    echo "FAIL - ${label}: the first run did not start"
    fail=1
    : > "${state}/release-first"
    wait_with_deadline "${first_pid}" "${label}: the first run" || true
    return
  fi
  if [[ -r "${lock}/pid" ]]; then
    owner="$(cat "${lock}/pid")"
    if ! kill -0 "${owner}" 2>/dev/null; then
      echo "FAIL - ${label}: the owner PID is not alive during the run"
      fail=1
    fi
    if [[ ! -r "${lock}/start" ]]; then
      echo "FAIL - ${label}: the lock has no owner start marker"
      fail=1
    elif [[ "$(cat "${lock}/start")" != "$(process_start_for_test "${owner}")" ]]; then
      echo "FAIL - ${label}: the owner start marker does not match the process"
      fail=1
    fi
  else
    echo "FAIL - ${label}: the lock has no owner PID"
    fail=1
  fi
  expected_wait="waiting for PID ${owner}, holder of ${lock}"

  run_target second &
  second_pid=$!
  for _ in {1..250}; do
    [[ -e "${state}/second.started" ]] && break
    if [[ -n "${owner}" ]] && grep --quiet --fixed-strings "${expected_wait}" "${state}/second.output" 2>/dev/null; then
      break
    fi
    sleep 0.02
  done
  if [[ -e "${state}/second.started" ]]; then
    echo "FAIL - ${label}: the second run entered while the first was active"
    fail=1
  fi
  if [[ -n "${owner}" ]] && ! grep --quiet --fixed-strings "${expected_wait}" "${state}/second.output"; then
    echo "FAIL - ${label}: the waiting run did not name the owner and lock"
    fail=1
  fi

  if [[ -n "${signal}" && -n "${owner}" ]]; then
    kill "-${signal}" "${owner}" 2>/dev/null || true
    for _ in {1..25}; do
      [[ -e "${state}/second.started" || ! -d "${lock}" ]] && break
      sleep 0.02
    done
    if [[ -e "${state}/second.started" || ! -d "${lock}" ]]; then
      echo "FAIL - ${label}: the signal released the lock before the command exited"
      fail=1
    fi
  fi

  : > "${state}/release-first"
  if [[ -n "${signal}" ]]; then
    if wait_with_deadline "${first_pid}" "${label}: the first run"; then
      echo "FAIL - ${label}: the signalled run passed"
      fail=1
    fi
  elif ! wait_with_deadline "${first_pid}" "${label}: the first run"; then
    echo "FAIL - ${label}: the first run failed"
    fail=1
  fi
  if ! wait_with_deadline "${second_pid}" "${label}: the second run"; then
    echo "FAIL - ${label}: the second run failed"
    fail=1
  fi
  if [[ "$(cat "${state}/events")" != $'first:start\nfirst:end\nsecond:start\nsecond:end' ]]; then
    echo "FAIL - ${label}: unexpected events: $(cat "${state}/events")"
    fail=1
  fi
  if [[ -d "${lock}" ]]; then
    echo "FAIL - ${label}: the lock remains after both runs"
    fail=1
    rm -f "${lock}/pid" "${lock}/start"
    rmdir "${lock}"
  fi
}

check_e2e_down_waits_for_the_run() {
  local first_pid down_pid
  cat > "${state}/kind" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'delete:start\n' >> "${STATE}/events"
: > "${STATE}/delete.started"
printf 'delete:end\n' >> "${STATE}/events"
EOF
  chmod +x "${state}/kind"
  # Teardown also removes the cluster's kubeconfig and images; the scratch
  # E2E_KUBECONFIG below and this stand-in keep the case away from the
  # developer's real ones.
  mkdir -p "${state}/dockerbin"
  cat > "${state}/dockerbin/docker" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [[ "$1 $2" == "image rm" ]]; then
  printf 'rm:%s\n' "$3" >> "${STATE}/events"
fi
EOF
  chmod +x "${state}/dockerbin/docker"
  rm -f "${state}/first.started" "${state}/delete.started" "${state}/release-first"
  : > "${state}/events"
  : > "${state}/kubeconfig"
  run_target first &
  first_pid=$!
  if ! wait_for "${state}/first.started"; then
    echo "FAIL - e2e-down waits for the run: the first run did not start"
    fail=1
    : > "${state}/release-first"
    wait_with_deadline "${first_pid}" "e2e-down waits for the run: the first run" || true
    return
  fi
  HOME="${home}" STATE="${state}" PATH="${state}/dockerbin:${PATH}" \
    make --no-print-directory --directory "${repo_dir}" e2e-down BIN_DIR="${state}" E2E_CLUSTER=robotlb-e2e E2E_TAG=robotlb-e2e \
    E2E_KUBECONFIG="${state}/kubeconfig" E2E_LOCK="${lock}" > "${state}/down.output" 2>&1 &
  down_pid=$!
  for _ in {1..25}; do
    [[ -e "${state}/delete.started" ]] && break
    sleep 0.02
  done
  if [[ -e "${state}/delete.started" ]]; then
    echo "FAIL - e2e-down waits for the run: deletion started while the run was active"
    fail=1
  fi
  : > "${state}/release-first"
  if ! wait_with_deadline "${first_pid}" "e2e-down waits for the run: the first run"; then
    echo "FAIL - e2e-down waits for the run: the first run failed"
    fail=1
  fi
  if ! wait_with_deadline "${down_pid}" "e2e-down waits for the run: teardown"; then
    echo "FAIL - e2e-down waits for the run: teardown failed"
    fail=1
  fi
  if [[ "$(cat "${state}/events")" != $'first:start\nfirst:end\ndelete:start\ndelete:end\nrm:robotlb:robotlb-e2e\nrm:fakehcloud:robotlb-e2e' ]]; then
    echo "FAIL - e2e-down waits for the run: unexpected events: $(cat "${state}/events")"
    fail=1
  fi
  if [[ -e "${state}/kubeconfig" ]]; then
    echo "FAIL - e2e-down waits for the run: teardown did not remove the scratch kubeconfig"
    fail=1
  fi
}

check_concurrent_runs_are_serialized() {
  exercise_concurrent_run "" "concurrent runs are serialized"
}

check_signalled_run_keeps_lock_until_command_exits() {
  exercise_concurrent_run TERM "SIGTERM keeps the lock until the command exits"
  exercise_concurrent_run HUP "SIGHUP keeps the lock until the command exits"
}

check_failed_run_releases_the_lock() {
  : > "${state}/events"
  run_target broken 23 &
  if wait_with_deadline $! "a failed run releases the lock: the failing run"; then
    echo "FAIL - a failed run releases the lock: the failing run passed"
    fail=1
  fi
  run_target following &
  if ! wait_with_deadline $! "a failed run releases the lock: the following run"; then
    echo "FAIL - a failed run releases the lock: the following run failed"
    fail=1
  fi
  if [[ -e "${lock}" ]]; then
    echo "FAIL - a failed run releases the lock: the lock remains"
    fail=1
  fi
}

check_deadline_returns_success_not_requested_status() {
  local status=0
  run_target_with_deadline deadline-success 23 || status=$?
  if [[ "${status}" -ne 0 ]]; then
    echo "FAIL - a successful deadline run returns success: got requested status ${status}"
    fail=1
  fi
}

check_owner_visible_through_ps_is_not_stale() {
  local dead_pid status=0 old_path
  mkdir -p "${state}/bin"
  cat > "${state}/bin/ps" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "${PS_START}"
EOF
  chmod +x "${state}/bin/ps"
  bash -c 'exit 0' &
  dead_pid=$!
  wait "${dead_pid}"
  mkdir "${lock}"
  printf '%s\n' "${dead_pid}" > "${lock}/pid"
  printf 'ps:recorded-owner-start\n' > "${lock}/start"
  old_path="${PATH}"
  export PATH="${state}/bin:${PATH}" PS_START='recorded-owner-start'
  run_target_with_deadline eperm || status=$?
  rm -f "${state}/bin/ps"
  PATH="${old_path}"
  unset PS_START
  if [[ "${status}" -ne 124 ]]; then
    echo "FAIL - an owner visible through ps is not stale: expected a waiting run, got ${status}"
    fail=1
  fi
  if grep --quiet 'stale e2e lock' "${state}/eperm.output"; then
    echo "FAIL - an owner visible through ps is not stale: reported a stale lock"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "waiting for PID ${dead_pid}" "${state}/eperm.output"; then
    echo "FAIL - an owner visible through ps is not stale: the owner was never evaluated"
    fail=1
  fi
  if [[ -d "${lock}" ]]; then
    rm -f "${lock}/pid" "${lock}/start"
    rmdir "${lock}"
  fi
}

# run_hidden_owner <output> [PATH prefix]: runs the lock script on a lock
# held by PID 1, which an empty proc root and a ps stand-in hide as hidepid
# hides another user's process, and returns its status, 124 while it waits.
# PID 1 belongs to root, so kill -0 fails with EPERM for anyone else.
run_hidden_owner() {
  local output="$1" prefix="${2:-}" real_ps status=0
  real_ps="$(command -v ps)"
  mkdir -p "${state}/hidden" "${state}/noproc"
  cat > "${state}/hidden/ps" <<'EOF'
#!/usr/bin/env bash
if [[ " $* " == *" -p 1 "* ]]; then
  exit 1
fi
exec "${REAL_PS}" "$@"
EOF
  chmod +x "${state}/hidden/ps"
  mkdir "${lock}"
  printf '1\n' > "${lock}/pid"
  # A /proc marker that a visible PID 1 would not match.
  printf 'proc:0\n' > "${lock}/start"
  PATH="${prefix}${state}/hidden:${PATH}" REAL_PS="${real_ps}" E2E_LOCK_PROC_ROOT="${state}/noproc" \
    "${script_dir}/e2e-lock.sh" "${lock}" true > "${output}" 2>&1 &
  wait_with_deadline $! || status=$?
  rm -rf "${state}/hidden" "${state}/noproc"
  return "${status}"
}

check_hidden_owner_of_another_user_waits() {
  local status=0
  write_foreign_id
  run_hidden_owner "${state}/hidden.output" "${state}/foreign:" || status=$?
  rm -rf "${state}/foreign"
  if [[ "${status}" -ne 124 ]]; then
    echo "FAIL - a hidden owner of another user waits: expected a waiting run, got ${status}"
    fail=1
  fi
  if grep --quiet 'stale e2e lock' "${state}/hidden.output"; then
    echo "FAIL - a hidden owner of another user waits: reported a stale lock"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "waiting for PID 1, holder of ${lock}" "${state}/hidden.output"; then
    echo "FAIL - a hidden owner of another user waits: the owner was not named"
    fail=1
  fi
}

# hidepid never hides a user's own processes, so an own lock whose owner
# neither /proc nor ps shows has lost it, even if kill -0 finds another
# user's process under that PID.
check_hidden_owner_of_own_lock_is_stale() {
  local status=0
  run_hidden_owner "${state}/hidden-own.output" || status=$?
  if [[ "${status}" -eq 0 || "${status}" -eq 124 ]]; then
    echo "FAIL - a hidden owner of an own lock is stale: expected refusal, got ${status}"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "owner PID 1 is not running; recover with: rm -r ${lock}" "${state}/hidden-own.output"; then
    echo "FAIL - a hidden owner of an own lock is stale: no stale diagnostic with the recovery command"
    fail=1
  fi
}

check_malformed_pid_is_stale() {
  local value status
  # kill -0 with 0 tests the caller's process group, with -1 every process.
  for value in 0 -1; do
    status=0
    mkdir "${lock}"
    printf '%s\n' "${value}" > "${lock}/pid"
    "${script_dir}/e2e-lock.sh" "${lock}" true > "${state}/malformed.output" 2>&1 &
    wait_with_deadline $! || status=$?
    if [[ "${status}" -eq 0 || "${status}" -eq 124 ]]; then
      echo "FAIL - a malformed pid is stale: PID ${value} was not refused, got ${status}"
      fail=1
    fi
    if ! grep --quiet --fixed-strings "not a PID; recover with: rm -r ${lock}" "${state}/malformed.output"; then
      echo "FAIL - a malformed pid is stale: PID ${value} got no stale diagnostic with the recovery command"
      fail=1
    fi
    remove_lock
  done
}

check_reused_pid_is_stale() {
  local live_pid status=0
  sleep 30 &
  live_pid=$!
  mkdir "${lock}"
  printf '%s\n' "${live_pid}" > "${lock}/pid"
  if [[ "$(process_start_for_test "${live_pid}")" == proc:* ]]; then
    printf 'proc:0\n' > "${lock}/start"
  else
    printf 'ps:original-owner-start\n' > "${lock}/start"
  fi
  run_target_with_deadline reused || status=$?
  terminate_tree "${live_pid}"
  wait "${live_pid}" 2>/dev/null || true
  if [[ "${status}" -eq 0 || "${status}" -eq 124 ]]; then
    echo "FAIL - a reused PID is stale: expected refusal, got ${status}"
    fail=1
  fi
  if ! grep --quiet 'was replaced' "${state}/reused.output"; then
    echo "FAIL - a reused PID is stale: the diagnostic does not identify replacement"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "rm -r ${lock}" "${state}/reused.output"; then
    echo "FAIL - a reused PID is stale: the recovery command is missing"
    fail=1
  fi
  if [[ -d "${lock}" ]]; then
    rm -f "${lock}/pid" "${lock}/start"
    rmdir "${lock}"
  fi
}

check_marker_written_between_reads_is_not_replaced() {
  local live_pid other_start status=0 old_path
  sleep 30 &
  live_pid=$!
  OWNER_START="$(process_start_for_test "${live_pid}")"
  other_start="${OWNER_START%%:*}:not-the-owner"
  mkdir -p "${state}/bin"
  cat > "${state}/bin/cat" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
output="$(/bin/cat "$@")"
if [[ "${1:-}" == "${LOCK_DIR}/start" && ! -e "${STATE}/start-rewritten" ]]; then
  : > "${STATE}/start-rewritten"
  printf '%s\n' "${OWNER_START}" > "${LOCK_DIR}/start"
fi
printf '%s\n' "${output}"
EOF
  chmod +x "${state}/bin/cat"
  rm -f "${state}/start-rewritten"
  mkdir "${lock}"
  printf '%s\n' "${other_start}" > "${lock}/start"
  printf '%s\n' "${live_pid}" > "${lock}/pid"
  old_path="${PATH}"
  export PATH="${state}/bin:${PATH}" LOCK_DIR="${lock}" OWNER_START
  run_target_with_deadline between || status=$?
  PATH="${old_path}"
  unset LOCK_DIR OWNER_START
  rm -f "${state}/bin/cat"
  terminate_tree "${live_pid}"
  wait "${live_pid}" 2>/dev/null || true
  if [[ ! -e "${state}/start-rewritten" ]]; then
    echo "FAIL - a marker written between reads is not replaced: the marker was never rewritten"
    fail=1
  fi
  if [[ "${status}" -ne 124 ]]; then
    echo "FAIL - a marker written between reads is not replaced: expected a waiting run, got ${status}"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "waiting for PID ${live_pid}" "${state}/between.output"; then
    echo "FAIL - a marker written between reads is not replaced: the owner was never named"
    fail=1
  fi
  if [[ -d "${lock}" ]]; then
    rm -f "${lock}/pid" "${lock}/start"
    rmdir "${lock}"
  fi
}

check_marker_of_another_format_is_not_replaced() {
  local live_pid status=0
  sleep 30 &
  live_pid=$!
  mkdir "${lock}"
  printf '%s\n' "${live_pid}" > "${lock}/pid"
  printf 'foreign:value\n' > "${lock}/start"
  run_target_with_deadline foreign || status=$?
  terminate_tree "${live_pid}"
  wait "${live_pid}" 2>/dev/null || true
  if [[ "${status}" -ne 124 ]]; then
    echo "FAIL - a marker of another format is not replaced: expected a waiting run, got ${status}"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "waiting for PID ${live_pid}" "${state}/foreign.output"; then
    echo "FAIL - a marker of another format is not replaced: the owner was never evaluated"
    fail=1
  fi
  if [[ -d "${lock}" ]]; then
    rm -f "${lock}/pid" "${lock}/start"
    rmdir "${lock}"
  fi
}

write_holder_command() {
  cat > "${state}/hold" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s:start\n' "$1" >> "${STATE}/events"
if [[ "$1" == "holder" ]]; then
  : > "${STATE}/holder.started"
  while [[ ! -e "${STATE}/release-holder" ]]; do
    sleep 0.02
  done
fi
printf '%s:end\n' "$1" >> "${STATE}/events"
EOF
  chmod +x "${state}/hold"
  rm -f "${state}/holder.started" "${state}/release-holder"
  : > "${state}/events"
}

check_slow_marker_does_not_expose_an_ownerless_lock() {
  local real_ps holder_pid waiter_pid
  real_ps="$(command -v ps)"
  # An empty proc root makes the holder read its marker through ps on Linux
  # too.
  mkdir -p "${state}/slow" "${state}/noproc"
  # Longer than two checks of a waiter, which reports a lock without its
  # PID only on the second.
  cat > "${state}/slow/ps" <<'EOF'
#!/usr/bin/env bash
sleep 3
exec "${REAL_PS}" "$@"
EOF
  chmod +x "${state}/slow/ps"
  write_holder_command
  PATH="${state}/slow:${PATH}" REAL_PS="${real_ps}" STATE="${state}" E2E_LOCK_PROC_ROOT="${state}/noproc" \
    "${script_dir}/e2e-lock.sh" "${lock}" "${state}/hold" holder > "${state}/slow-holder.output" 2>&1 &
  holder_pid=$!
  if ! wait_for "${lock}"; then
    echo "FAIL - a slow marker does not expose an ownerless lock: the holder took no lock"
    fail=1
    : > "${state}/release-holder"
    wait_with_deadline "${holder_pid}" "a slow marker does not expose an ownerless lock: the holder" || true
    return
  fi
  STATE="${state}" "${script_dir}/e2e-lock.sh" "${lock}" "${state}/hold" waiter > "${state}/slow-waiter.output" 2>&1 &
  waiter_pid=$!
  for _ in {1..250}; do
    grep --quiet 'waiting for' "${state}/slow-waiter.output" 2>/dev/null && break
    sleep 0.02
  done
  : > "${state}/release-holder"
  wait_with_deadline "${holder_pid}" "a slow marker does not expose an ownerless lock: the holder" || true
  wait_with_deadline "${waiter_pid}" "a slow marker does not expose an ownerless lock: the waiter" || true
  if ! grep --quiet --fixed-strings "waiting for PID ${holder_pid}" "${state}/slow-waiter.output"; then
    echo "FAIL - a slow marker does not expose an ownerless lock: the waiter did not name the holder"
    fail=1
  fi
  if grep --quiet 'owner unknown' "${state}/slow-waiter.output"; then
    echo "FAIL - a slow marker does not expose an ownerless lock: a live lock was reported without an owner"
    fail=1
  fi
  rm -rf "${state}/slow" "${state}/noproc"
}

check_owner_is_named_once_known() {
  local live_pid waiter_pid
  sleep 30 &
  live_pid=$!
  mkdir "${lock}"
  run_target named &
  waiter_pid=$!
  for _ in {1..250}; do
    grep --quiet 'owner unknown' "${state}/named.output" 2>/dev/null && break
    sleep 0.02
  done
  process_start_for_test "${live_pid}" > "${lock}/start"
  printf '%s\n' "${live_pid}" > "${lock}/pid"
  for _ in {1..250}; do
    grep --quiet --fixed-strings "waiting for PID ${live_pid}" "${state}/named.output" && break
    sleep 0.02
  done
  if ! grep --quiet --fixed-strings "waiting for PID ${live_pid}" "${state}/named.output"; then
    echo "FAIL - the owner is named once known: the waiter never named PID ${live_pid}"
    fail=1
  fi
  rm -f "${lock}/pid" "${lock}/start"
  rmdir "${lock}" 2>/dev/null || true
  wait_with_deadline "${waiter_pid}" "the owner is named once known: the waiter" || true
  terminate_tree "${live_pid}"
  wait "${live_pid}" 2>/dev/null || true
}

check_lost_owner_is_announced() {
  local live_pid waiter_pid
  sleep 30 &
  live_pid=$!
  mkdir "${lock}"
  process_start_for_test "${live_pid}" > "${lock}/start"
  printf '%s\n' "${live_pid}" > "${lock}/pid"
  "${script_dir}/e2e-lock.sh" "${lock}" true > "${state}/lost.output" 2>&1 &
  waiter_pid=$!
  for _ in {1..250}; do
    grep --quiet --fixed-strings "waiting for PID ${live_pid}" "${state}/lost.output" 2>/dev/null && break
    sleep 0.02
  done
  if ! grep --quiet --fixed-strings "waiting for PID ${live_pid}" "${state}/lost.output"; then
    echo "FAIL - a lost owner is announced: the waiter never named PID ${live_pid}"
    fail=1
  fi
  # As if the owner were killed between removing its files and the lock.
  rm -f "${lock}/pid" "${lock}/start"
  for _ in {1..250}; do
    grep --quiet 'owner unknown' "${state}/lost.output" && break
    sleep 0.02
  done
  if ! grep --quiet --fixed-strings "waiting for ${lock} (owner unknown)" "${state}/lost.output"; then
    echo "FAIL - a lost owner is announced: the waiter that named PID ${live_pid} stayed silent"
    fail=1
  fi
  rmdir "${lock}" 2>/dev/null || true
  wait_with_deadline "${waiter_pid}" "a lost owner is announced: the waiter" || true
  terminate_tree "${live_pid}"
  wait "${live_pid}" 2>/dev/null || true
}

check_brief_ownerless_lock_is_not_announced() {
  local live_pid waiter_pid round reads
  sleep 30 &
  live_pid=$!
  mkdir -p "${state}/blank"
  # Reads the PID as missing once, like a check that falls between a
  # release removing the files and the lock, or a take creating them, and
  # counts the reads that find it.
  cat > "${state}/blank/cat" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == */pid ]]; then
  if [[ -e "${STATE}/blank-pid" ]]; then
    rm -f "${STATE}/blank-pid"
    exit 1
  fi
  printf 'read\n' >> "${STATE}/pid-reads"
fi
exec "${REAL_CAT}" "$@"
EOF
  chmod +x "${state}/blank/cat"
  : > "${state}/pid-reads"
  mkdir "${lock}"
  process_start_for_test "${live_pid}" > "${lock}/start"
  printf '%s\n' "${live_pid}" > "${lock}/pid"
  PATH="${state}/blank:${PATH}" REAL_CAT="$(command -v cat)" STATE="${state}" \
    "${script_dir}/e2e-lock.sh" "${lock}" true > "${state}/brief.output" 2>&1 &
  waiter_pid=$!
  for _ in {1..250}; do
    grep --quiet --fixed-strings "waiting for PID ${live_pid}" "${state}/brief.output" 2>/dev/null && break
    sleep 0.02
  done
  # Twice, with a check that reads the PID in between: the two misses are
  # not consecutive.
  for round in first second; do
    : > "${state}/blank-pid"
    for _ in {1..250}; do
      [[ -e "${state}/blank-pid" ]] || break
      sleep 0.02
    done
    if [[ -e "${state}/blank-pid" ]]; then
      echo "FAIL - a brief ownerless lock is not announced: the waiter never read the PID as missing the ${round} time"
      fail=1
    fi
    # Until the next check has read the PID again.
    reads="$(wc -l < "${state}/pid-reads")"
    for _ in {1..250}; do
      [[ "$(wc -l < "${state}/pid-reads")" -gt "${reads}" ]] && break
      sleep 0.02
    done
    if [[ "$(wc -l < "${state}/pid-reads")" -le "${reads}" ]]; then
      echo "FAIL - a brief ownerless lock is not announced: the waiter did not check again after the ${round} miss"
      fail=1
    fi
    if grep --quiet 'owner unknown' "${state}/brief.output"; then
      echo "FAIL - a brief ownerless lock is not announced: a check without the PID was reported the ${round} time"
      fail=1
    fi
  done
  rm -f "${lock}/pid" "${lock}/start" "${state}/blank-pid"
  rmdir "${lock}" 2>/dev/null || true
  wait_with_deadline "${waiter_pid}" "a brief ownerless lock is not announced: the waiter" || true
  terminate_tree "${live_pid}"
  wait "${live_pid}" 2>/dev/null || true
  rm -rf "${state}/blank"
}

check_start_is_timezone_independent() {
  local live_pid status=0 previous_tz="${TZ-}"
  sleep 30 &
  live_pid=$!
  mkdir -p "${state}/noproc"
  mkdir "${lock}"
  printf '%s\n' "${live_pid}" > "${lock}/pid"
  # A ps marker on Linux too, where an empty proc root sends the waiter to ps.
  printf 'ps:%s\n' "$(LC_ALL=C TZ=UTC0 ps -p "${live_pid}" -o lstart=)" > "${lock}/start"
  export TZ=EST5EDT E2E_LOCK_PROC_ROOT="${state}/noproc"
  run_target_with_deadline timezone || status=$?
  unset E2E_LOCK_PROC_ROOT
  rm -rf "${state}/noproc"
  if [[ -n "${previous_tz}" ]]; then
    export TZ="${previous_tz}"
  else
    unset TZ
  fi
  terminate_tree "${live_pid}"
  wait "${live_pid}" 2>/dev/null || true
  if [[ "${status}" -ne 124 ]]; then
    echo "FAIL - owner start is timezone independent: expected a waiting run, got ${status}"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "waiting for PID ${live_pid}" "${state}/timezone.output"; then
    echo "FAIL - owner start is timezone independent: the owner was never evaluated"
    fail=1
  fi
  if grep --quiet 'stale e2e lock' "${state}/timezone.output"; then
    echo "FAIL - owner start is timezone independent: reported a stale lock"
    fail=1
  fi
  if [[ -d "${lock}" ]]; then
    rm -f "${lock}/pid" "${lock}/start"
    rmdir "${lock}"
  fi
}

check_dead_owner_with_marker_is_stale() {
  local dead_pid status=0
  bash -c 'exit 0' &
  dead_pid=$!
  wait "${dead_pid}"
  mkdir "${lock}"
  process_start_for_test "$$" > "${lock}/start"
  printf '%s\n' "${dead_pid}" > "${lock}/pid"
  run_target_with_deadline deadmarked || status=$?
  if [[ "${status}" -eq 0 || "${status}" -eq 124 ]]; then
    echo "FAIL - a dead owner with a marker is stale: expected refusal, got ${status}"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "owner PID ${dead_pid} is not running; recover with: rm -r ${lock}" "${state}/deadmarked.output"; then
    echo "FAIL - a dead owner with a marker is stale: the diagnostic does not name the dead owner and recovery"
    fail=1
  fi
  if [[ -d "${lock}" ]]; then
    rm -f "${lock}/pid" "${lock}/start"
    rmdir "${lock}"
  fi
}

check_stale_lock_refuses_to_run() {
  : > "${state}/events"
  bash -c 'exit 0' &
  local dead_pid=$!
  wait "${dead_pid}"
  mkdir "${lock}"
  printf '%s\n' "${dead_pid}" > "${lock}/pid"
  if run_target_with_deadline stale; then
    echo "FAIL - a stale lock refuses to run: the run passed"
    fail=1
  fi
  if [[ -e "${state}/stale.started" ]]; then
    echo "FAIL - a stale lock refuses to run: the end-to-end run started"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "stale e2e lock ${lock}" "${state}/stale.output"; then
    echo "FAIL - a stale lock refuses to run: the error does not name the stale lock path"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "rm -r ${lock}" "${state}/stale.output"; then
    echo "FAIL - a stale lock refuses to run: the recovery command is missing"
    fail=1
  fi
  if [[ -d "${lock}" ]]; then
    rm -f "${lock}/pid"
    rmdir "${lock}"
  fi
}

check_missing_lock_parent_fails() {
  local missing="${scratch}/missing/e2e.lock" status=0
  run_target_with_deadline missing 0 "${missing}" || status=$?
  if [[ "${status}" -eq 0 ]]; then
    echo "FAIL - a missing lock parent fails: the run passed"
    fail=1
  elif [[ "${status}" -eq 124 ]]; then
    echo "FAIL - a missing lock parent fails: the run did not finish"
    fail=1
  fi
  if [[ -e "${state}/missing.started" ]]; then
    echo "FAIL - a missing lock parent fails: the end-to-end run started"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "cannot create e2e lock ${missing}" "${state}/missing.output"; then
    echo "FAIL - a missing lock parent fails: the error does not name the lock path"
    fail=1
  fi
}

exercise_release_race() {
  local mode="$1" holder_pid waiter_pid holder_status=0 waiter_status=0
  mkdir -p "${state}/bin"
  cat > "${state}/command" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s:start\n' "$1" >> "${STATE}/events"
if [[ "$1" == "holder" ]]; then
  : > "${STATE}/holder.started"
  while [[ ! -e "${STATE}/release-holder" ]]; do
    sleep 0.02
  done
fi
printf '%s:end\n' "$1" >> "${STATE}/events"
EOF
  cat > "${state}/bin/cat" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
output="$(/bin/cat "$@")"
if [[ "${RACE_MODE}" == "cat" && "${1:-}" == "${LOCK_DIR}/pid" && ! -e "${STATE}/cat-read" ]]; then
  : > "${STATE}/cat-read"
  while [[ -d "${LOCK_DIR}" ]] || kill -0 "${HOLDER_PID}" 2>/dev/null; do
    sleep 0.02
  done
fi
printf '%s\n' "${output}"
EOF
  cat > "${state}/bin/mkdir" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
status=0
output="$(/bin/mkdir "$@" 2>&1)" || status=$?
if [[ "${RACE_MODE}" == "mkdir" && "${status}" -ne 0 && ! -e "${STATE}/mkdir-read" ]]; then
  : > "${STATE}/mkdir-read"
  while [[ -d "${LOCK_DIR}" ]]; do
    sleep 0.02
  done
fi
if [[ -n "${output}" ]]; then
  printf '%s\n' "${output}" >&2
fi
exit "${status}"
EOF
  chmod +x "${state}/command" "${state}/bin/cat" "${state}/bin/mkdir"
  rm -f "${state}/holder.started" "${state}/release-holder" "${state}/cat-read" "${state}/mkdir-read"
  : > "${state}/events"

  STATE="${state}" "${script_dir}/e2e-lock.sh" "${lock}" "${state}/command" holder \
    > "${state}/holder.output" 2>&1 &
  holder_pid=$!
  if ! wait_for "${state}/holder.started"; then
    echo "FAIL - ${mode} release race: the holder did not start"
    fail=1
    : > "${state}/release-holder"
    wait_with_deadline "${holder_pid}" "${mode} release race: the holder" || true
    rm -f "${state}/bin/cat" "${state}/bin/mkdir"
    return
  fi
  PATH="${state}/bin:${PATH}" STATE="${state}" LOCK_DIR="${lock}" RACE_MODE="${mode}" HOLDER_PID="${holder_pid}" \
    "${script_dir}/e2e-lock.sh" "${lock}" "${state}/command" waiter \
    > "${state}/waiter.output" 2>&1 &
  waiter_pid=$!
  if ! wait_for "${state}/${mode}-read"; then
    echo "FAIL - ${mode} release race: the delayed ${mode} call did not happen"
    fail=1
    : > "${state}/release-holder"
    wait_with_deadline "${holder_pid}" "${mode} release race: the holder" || true
    wait_with_deadline "${waiter_pid}" "${mode} release race: the waiter" || true
    rm -f "${state}/bin/cat" "${state}/bin/mkdir"
    return
  fi
  : > "${state}/release-holder"
  wait_with_deadline "${holder_pid}" "${mode} release race: the holder" || holder_status=$?
  wait_with_deadline "${waiter_pid}" "${mode} release race: the waiter" || waiter_status=$?
  if [[ "${holder_status}" -ne 0 || "${waiter_status}" -ne 0 ]]; then
    echo "FAIL - ${mode} release race: a normal release became an error (holder ${holder_status}, waiter ${waiter_status})"
    fail=1
  fi
  if [[ "$(cat "${state}/events")" != $'holder:start\nholder:end\nwaiter:start\nwaiter:end' ]]; then
    echo "FAIL - ${mode} release race: unexpected events: $(cat "${state}/events")"
    fail=1
  fi
  rm -f "${state}/bin/cat" "${state}/bin/mkdir"
}

check_stale_check_ignores_a_normal_release() {
  exercise_release_race cat
}

check_mkdir_error_check_ignores_a_normal_release() {
  exercise_release_race mkdir
}

check_second_interrupt_during_cleanup_releases_lock() {
  local wrapper_pid status=0
  mkdir -p "${state}/bin"
  cat > "${state}/bin/rm" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
trap 'exit 130' INT
printf '%s\n' "$$" > "${STATE}/cleanup-child-pid"
: > "${STATE}/rm-started"
sleep 1
exec /bin/rm "$@"
EOF
  chmod +x "${state}/bin/rm"
  rm -f "${state}/rm-started" "${state}/cleanup-child-pid"
  PATH="${state}/bin:${PATH}" STATE="${state}" \
    perl -e '$SIG{INT}="DEFAULT"; exec @ARGV' "${script_dir}/e2e-lock.sh" "${lock}" true \
    > "${state}/interrupt.output" 2>&1 &
  wrapper_pid=$!
  if ! wait_for "${state}/rm-started"; then
    echo "FAIL - a second interrupt during cleanup: cleanup did not start"
    fail=1
    terminate_tree "${wrapper_pid}"
    wait_with_deadline "${wrapper_pid}" "a second interrupt during cleanup: the wrapper" || true
    if [[ -d "${lock}" ]]; then
      rm -f "${lock}/pid" "${lock}/start"
      rmdir "${lock}"
    fi
    return
  fi
  kill -INT "${wrapper_pid}" "$(cat "${state}/cleanup-child-pid")"
  wait_with_deadline "${wrapper_pid}" "a second interrupt during cleanup: the wrapper" || status=$?
  if [[ "${status}" -ne 0 ]]; then
    echo "FAIL - a second interrupt during cleanup: the wrapper exited with ${status}"
    fail=1
  fi
  if [[ -d "${lock}" ]]; then
    echo "FAIL - a second interrupt during cleanup: the lock remains"
    fail=1
    rm -f "${lock}/pid" "${lock}/start"
    rmdir "${lock}"
  fi
  rm -f "${state}/bin/rm"
}

check_recovery_command_quotes_the_path() {
  local dir="${scratch}/dir with 'quote" path dead_pid status=0 expected
  path="${dir}/e2e.lock"
  mkdir -p "${dir}"
  bash -c 'exit 0' &
  dead_pid=$!
  wait "${dead_pid}"
  mkdir "${path}"
  printf '%s\n' "${dead_pid}" > "${path}/pid"
  "${script_dir}/e2e-lock.sh" "${path}" true > "${state}/quoted.output" 2>&1 &
  wait_with_deadline $! "the recovery command quotes the path: the stale lock check" || status=$?
  printf -v expected 'rm -r %q' "${path}"
  if [[ "${status}" -eq 0 ]]; then
    echo "FAIL - the recovery command quotes the path: the stale lock was not refused"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "${expected}" "${state}/quoted.output"; then
    echo "FAIL - the recovery command quotes the path: missing '${expected}'"
    fail=1
  fi
  if [[ -d "${path}" ]]; then
    rm -f "${path}/pid" "${path}/start"
    rmdir "${path}"
  fi
  rmdir "${dir}"
}

check_lock_is_readable_under_restrictive_umask() {
  local holder_pid
  rm -f "${state}/holder.started" "${state}/release-holder" "${state}/umask"
  cat > "${state}/umask-holder" <<'EOF'
#!/usr/bin/env bash
umask > "${STATE}/umask"
: > "${STATE}/holder.started"
while [[ ! -e "${STATE}/release-holder" ]]; do
  sleep 0.02
done
EOF
  chmod +x "${state}/umask-holder"
  (
    umask 077
    STATE="${state}" "${script_dir}/e2e-lock.sh" "${lock}" "${state}/umask-holder"
  ) > "${state}/umask.output" 2>&1 &
  holder_pid=$!
  if ! wait_for "${state}/holder.started"; then
    echo "FAIL - the lock is readable under a restrictive umask: the holder did not start"
    fail=1
  fi
  if [[ -z "$(find "${lock}" -maxdepth 0 -perm 0755 2>/dev/null)" ]]; then
    echo "FAIL - the lock is readable under a restrictive umask: the lock directory is not 0755"
    fail=1
  fi
  if [[ -z "$(find "${lock}/pid" -perm 0644 2>/dev/null)" || -z "$(find "${lock}/start" -perm 0644 2>/dev/null)" ]]; then
    echo "FAIL - the lock is readable under a restrictive umask: pid and start are not both 0644"
    fail=1
  fi
  if [[ "$(cat "${state}/umask" 2>/dev/null)" != "0077" ]]; then
    echo "FAIL - the lock is readable under a restrictive umask: the command did not keep the caller's umask"
    fail=1
  fi
  : > "${state}/release-holder"
  wait_with_deadline "${holder_pid}" "the lock is readable under a restrictive umask: the holder" || true
}

# write_foreign_id: an id that reports a user who owns nothing here, as if
# the lock belonged to another user.
write_foreign_id() {
  mkdir -p "${state}/foreign"
  cat > "${state}/foreign/id" <<'EOF'
#!/usr/bin/env bash
echo 2147483646
EOF
  chmod +x "${state}/foreign/id"
}

check_stale_hint_names_another_users_lock() {
  local dead_pid status=0
  write_foreign_id
  bash -c 'exit 0' &
  dead_pid=$!
  wait "${dead_pid}"
  mkdir "${lock}"
  printf '%s\n' "${dead_pid}" > "${lock}/pid"
  PATH="${state}/foreign:${PATH}" "${script_dir}/e2e-lock.sh" "${lock}" true > "${state}/foreign-stale.output" 2>&1 &
  wait_with_deadline $! "the stale hint names another user's lock: the stale lock check" || status=$?
  if [[ "${status}" -eq 0 ]]; then
    echo "FAIL - the stale hint names another user's lock: the stale lock was not refused"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "rm -r ${lock} as the user who owns it, or as root" "${state}/foreign-stale.output"; then
    echo "FAIL - the stale hint names another user's lock: the hint does not say who can remove it"
    fail=1
  fi
  rm -rf "${state}/foreign"
}

check_stale_hint_for_own_lock_is_plain() {
  local dead_pid status=0
  bash -c 'exit 0' &
  dead_pid=$!
  wait "${dead_pid}"
  mkdir "${lock}"
  printf '%s\n' "${dead_pid}" > "${lock}/pid"
  "${script_dir}/e2e-lock.sh" "${lock}" true > "${state}/own-stale.output" 2>&1 &
  wait_with_deadline $! "the stale hint for an own lock is plain: the stale lock check" || status=$?
  if ! grep --quiet --fixed-strings "recover with: rm -r ${lock}" "${state}/own-stale.output"; then
    echo "FAIL - the stale hint for an own lock is plain: the recovery command is missing"
    fail=1
  fi
  if grep --quiet 'as the user who owns it' "${state}/own-stale.output"; then
    echo "FAIL - the stale hint for an own lock is plain: an own lock was called another user's"
    fail=1
  fi
}

check_ownerless_hint_names_another_users_lock() {
  local waiter_pid
  write_foreign_id
  mkdir "${lock}"
  PATH="${state}/foreign:${PATH}" "${script_dir}/e2e-lock.sh" "${lock}" true > "${state}/foreign-ownerless.output" 2>&1 &
  waiter_pid=$!
  for _ in {1..250}; do
    grep --quiet 'owner unknown' "${state}/foreign-ownerless.output" 2>/dev/null && break
    sleep 0.02
  done
  if ! grep --quiet --fixed-strings "rm -r ${lock} as the user who owns it, or as root" "${state}/foreign-ownerless.output"; then
    echo "FAIL - the ownerless hint names another user's lock: the hint does not say who can remove it"
    fail=1
  fi
  rmdir "${lock}" 2>/dev/null || true
  wait_with_deadline "${waiter_pid}" "the ownerless hint names another user's lock: the waiter" || true
  rm -rf "${state}/foreign"
}

check_non_directory_lock_fails() {
  local status=0
  : > "${lock}"
  run_target_with_deadline nondirectory || status=$?
  if [[ "${status}" -eq 0 ]]; then
    echo "FAIL - a non-directory lock fails: the run passed"
    fail=1
  elif [[ "${status}" -eq 124 ]]; then
    echo "FAIL - a non-directory lock fails: the run did not finish"
    fail=1
  fi
  if [[ -e "${state}/nondirectory.started" ]]; then
    echo "FAIL - a non-directory lock fails: the end-to-end run started"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "cannot create e2e lock ${lock}" "${state}/nondirectory.output"; then
    echo "FAIL - a non-directory lock fails: the error does not name the lock path"
    fail=1
  fi
  rm -f "${lock}"
}

check_lock_without_owner_announces_path() {
  local status=0
  mkdir "${lock}"
  run_target_with_deadline ownerless || status=$?
  if [[ "${status}" -ne 124 ]]; then
    echo "FAIL - a lock without an owner announces its path: expected a waiting run, got ${status}"
    fail=1
  fi
  if [[ -e "${state}/ownerless.started" ]]; then
    echo "FAIL - a lock without an owner announces its path: the end-to-end run started"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "waiting for ${lock} (owner unknown)" "${state}/ownerless.output"; then
    echo "FAIL - a lock without an owner announces its path: no waiting diagnostic"
    fail=1
  fi
  if ! grep --quiet --fixed-strings "rm -r ${lock}" "${state}/ownerless.output"; then
    echo "FAIL - a lock without an owner announces its path: the recovery command is missing"
    fail=1
  fi
}

case "${1:-all}" in
  all)
    check_e2e_down_waits_for_the_run; remove_lock
    check_concurrent_runs_are_serialized; remove_lock
    check_signalled_run_keeps_lock_until_command_exits; remove_lock
    check_failed_run_releases_the_lock; remove_lock
    check_deadline_returns_success_not_requested_status; remove_lock
    check_owner_visible_through_ps_is_not_stale; remove_lock
    check_hidden_owner_of_another_user_waits; remove_lock
    check_hidden_owner_of_own_lock_is_stale; remove_lock
    check_malformed_pid_is_stale; remove_lock
    check_reused_pid_is_stale; remove_lock
    check_marker_written_between_reads_is_not_replaced; remove_lock
    check_start_is_timezone_independent; remove_lock
    check_marker_of_another_format_is_not_replaced; remove_lock
    check_slow_marker_does_not_expose_an_ownerless_lock; remove_lock
    check_owner_is_named_once_known; remove_lock
    check_lost_owner_is_announced; remove_lock
    check_brief_ownerless_lock_is_not_announced; remove_lock
    check_dead_owner_with_marker_is_stale; remove_lock
    check_stale_lock_refuses_to_run; remove_lock
    check_missing_lock_parent_fails; remove_lock
    check_stale_check_ignores_a_normal_release; remove_lock
    check_mkdir_error_check_ignores_a_normal_release; remove_lock
    check_second_interrupt_during_cleanup_releases_lock; remove_lock
    check_recovery_command_quotes_the_path; remove_lock
    check_lock_is_readable_under_restrictive_umask; remove_lock
    check_stale_hint_names_another_users_lock; remove_lock
    check_stale_hint_for_own_lock_is_plain; remove_lock
    check_ownerless_hint_names_another_users_lock; remove_lock
    check_non_directory_lock_fails; remove_lock
    check_lock_without_owner_announces_path; remove_lock
    ;;
  check_e2e_down_waits_for_the_run | check_concurrent_runs_are_serialized | check_signalled_run_keeps_lock_until_command_exits | check_failed_run_releases_the_lock | check_deadline_returns_success_not_requested_status | check_owner_visible_through_ps_is_not_stale | check_hidden_owner_of_another_user_waits | check_hidden_owner_of_own_lock_is_stale | check_malformed_pid_is_stale | check_reused_pid_is_stale | check_marker_written_between_reads_is_not_replaced | check_start_is_timezone_independent | check_marker_of_another_format_is_not_replaced | check_slow_marker_does_not_expose_an_ownerless_lock | check_owner_is_named_once_known | check_lost_owner_is_announced | check_brief_ownerless_lock_is_not_announced | check_dead_owner_with_marker_is_stale | check_stale_lock_refuses_to_run | check_missing_lock_parent_fails | check_stale_check_ignores_a_normal_release | check_mkdir_error_check_ignores_a_normal_release | check_second_interrupt_during_cleanup_releases_lock | check_recovery_command_quotes_the_path | check_lock_is_readable_under_restrictive_umask | check_stale_hint_names_another_users_lock | check_stale_hint_for_own_lock_is_plain | check_ownerless_hint_names_another_users_lock | check_non_directory_lock_fails | check_lock_without_owner_announces_path)
    "$1"
    remove_lock
    ;;
  *)
    echo "usage: $0 [all|check_e2e_down_waits_for_the_run|check_concurrent_runs_are_serialized|check_signalled_run_keeps_lock_until_command_exits|check_failed_run_releases_the_lock|check_deadline_returns_success_not_requested_status|check_owner_visible_through_ps_is_not_stale|check_hidden_owner_of_another_user_waits|check_hidden_owner_of_own_lock_is_stale|check_malformed_pid_is_stale|check_reused_pid_is_stale|check_marker_written_between_reads_is_not_replaced|check_start_is_timezone_independent|check_marker_of_another_format_is_not_replaced|check_slow_marker_does_not_expose_an_ownerless_lock|check_owner_is_named_once_known|check_lost_owner_is_announced|check_brief_ownerless_lock_is_not_announced|check_dead_owner_with_marker_is_stale|check_stale_lock_refuses_to_run|check_missing_lock_parent_fails|check_stale_check_ignores_a_normal_release|check_mkdir_error_check_ignores_a_normal_release|check_second_interrupt_during_cleanup_releases_lock|check_recovery_command_quotes_the_path|check_lock_is_readable_under_restrictive_umask|check_stale_hint_names_another_users_lock|check_stale_hint_for_own_lock_is_plain|check_ownerless_hint_names_another_users_lock|check_non_directory_lock_fails|check_lock_without_owner_announces_path]" >&2
    exit 2
    ;;
esac

if [[ "${fail}" -eq 0 ]]; then
  echo "ok   - e2e lock"
fi
exit "${fail}"
