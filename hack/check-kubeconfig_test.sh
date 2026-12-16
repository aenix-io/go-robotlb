#!/usr/bin/env bash
# check-kubeconfig_test.sh — tests for check-kubeconfig.sh.
#
# Each case writes a kubeconfig into a throwaway HOME and runs the check
# against it; the user's own kubeconfig is never read. Recipe cases run the
# real test-e2e target with $(MAKE) replaced by a stub and the lock redirected
# to scratch files. Plain bash, no test framework.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
checker="${script_dir}/check-kubeconfig.sh"
name="kind-robotlb-e2e"

fail=0

# check <expected-exit> <label> [<kubeconfig> [<name> [<text in stderr>]]]:
# runs the check for <name>, ${name} by default, with a HOME that holds
# <kubeconfig>, or no kubeconfig at all when it is omitted.
check() {
  local home actual=0 err
  home="$(mktemp -d)"
  if [[ $# -ge 3 ]]; then
    mkdir -p "${home}/.kube"
    printf '%s\n' "$3" > "${home}/.kube/config"
  fi
  err="$(HOME="${home}" bash "${checker}" "${4:-${name}}" 2>&1 >/dev/null)" || actual=$?
  rm -rf "${home}"
  if [[ "${actual}" -ne "$1" ]]; then
    echo "FAIL - $2: expected exit $1, got ${actual}"
    fail=1
  elif [[ -n "${5:-}" && "${err}" != *"$5"* ]]; then
    echo "FAIL - $2: stderr lacks '$5': ${err}"
    fail=1
  else
    echo "ok   - $2"
  fi
}

# unreadable <label>: runs the check against a kubeconfig nobody can read.
unreadable() {
  local home actual=0
  home="$(mktemp -d)"
  mkdir -p "${home}/.kube"
  kubeconfig stub "${name}" > "${home}/.kube/config"
  chmod 000 "${home}/.kube/config"
  HOME="${home}" bash "${checker}" "${name}" >/dev/null 2>&1 || actual=$?
  rm -rf "${home}"
  if [[ "${actual}" -eq 2 ]]; then
    echo "ok   - $1"
  else
    echo "FAIL - $1: expected exit 2, got ${actual}"
    fail=1
  fi
}

# kubeconfig <current-context> <name>: a kubeconfig with one cluster, user
# and context called <name>.
kubeconfig() {
  cat <<EOF
apiVersion: v1
kind: Config
current-context: $1
clusters:
- cluster:
    server: https://127.0.0.1:6443
  name: $2
contexts:
- context:
    cluster: $2
    user: $2
  name: $2
users:
- name: $2
  user: {}
EOF
}

quoted_path_case() {
  local root home config err actual=0 quoted action expected case_fail=0
  root="$(mktemp -d)"
  home="${root}/dir with 'quote"
  config="${home}/.kube/config"
  mkdir -p "${home}/.kube"
  kubeconfig stub "${name}" > "${config}"
  err="$(HOME="${home}" bash "${checker}" "${name}" 2>&1 >/dev/null)" || actual=$?
  printf -v quoted '%q' "${config}"
  if [[ "${actual}" -ne 1 ]]; then
    echo "FAIL - the kubeconfig path is quoted: expected exit 1, got ${actual}"
    case_fail=1
  fi
  for action in delete-context delete-cluster delete-user; do
    expected="kubectl config --kubeconfig ${quoted} ${action} ${name}"
    if [[ "${err}" != *"${expected}"* ]]; then
      echo "FAIL - the kubeconfig path is quoted: missing '${expected}'"
      case_fail=1
    fi
  done
  expected="kubectl config --kubeconfig ${quoted} unset current-context"
  if [[ "${err}" != *"${expected}"* ]]; then
    echo "FAIL - the kubeconfig path is quoted: missing '${expected}'"
    case_fail=1
  fi
  if [[ "${case_fail}" -eq 0 ]]; then
    echo "ok   - the kubeconfig path is quoted in every removal command"
  else
    fail=1
  fi
  rm -rf "${root}"
}

recipe_case() {
  local label="$1" mode="$2" requested="$3" expected_exit="$4" expected_calls="$5" required="$6" forbidden="${7:-}"
  local home state actual=0 calls=0 case_fail=0
  home="$(mktemp -d)"
  state="$(mktemp -d)"
  cat > "${state}/make" <<'EOF'
#!/bin/sh
set -eu
printf 'call\n' >> "${STATE}/calls"
if [ "${RECIPE_MODE}" = "appeared" ] || [ "${RECIPE_MODE}" = "unreadable" ]; then
  mkdir -p "${HOME}/.kube"
  printf 'users:\n- name: %s\n  user: {}\n' "${E2E_NAME}" > "${HOME}/.kube/config"
fi
if [ "${RECIPE_MODE}" = "unreadable" ]; then
  chmod 000 "${HOME}/.kube/config"
fi
exit "${RECIPE_STATUS}"
EOF
  chmod +x "${state}/make"
  if [[ "${mode}" == "stale" ]]; then
    mkdir -p "${home}/.kube"
    kubeconfig stub "${name}" > "${home}/.kube/config"
  fi
  HOME="${home}" STATE="${state}" RECIPE_MODE="${mode}" RECIPE_STATUS="${requested}" E2E_NAME="${name}" \
    make --no-print-directory --directory "${script_dir}/.." test-e2e MAKE="${state}/make" E2E_CLUSTER=robotlb-e2e \
    E2E_LOCK="${state}/e2e.lock" > "${state}/output" 2>&1 || actual=$?
  if [[ -f "${state}/calls" ]]; then
    calls="$(wc -l < "${state}/calls")"
  fi
  if [[ "${actual}" -ne "${expected_exit}" ]]; then
    echo "FAIL - ${label}: expected exit ${expected_exit}, got ${actual}"
    case_fail=1
  fi
  if [[ "${calls}" -ne "${expected_calls}" ]]; then
    echo "FAIL - ${label}: expected ${expected_calls} submake calls, got ${calls}"
    case_fail=1
  fi
  if [[ -n "${required}" ]] && ! grep --quiet --fixed-strings "${required}" "${state}/output"; then
    echo "FAIL - ${label}: missing '${required}'"
    case_fail=1
  fi
  if [[ -n "${forbidden}" ]] && grep --quiet --fixed-strings "${forbidden}" "${state}/output"; then
    echo "FAIL - ${label}: unexpectedly printed '${forbidden}'"
    case_fail=1
  fi
  if [[ "${case_fail}" -eq 0 ]]; then
    echo "ok   - ${label}"
  else
    fail=1
  fi
  rm -rf "${home}" "${state}"
}

delete_cluster_case() {
  check 1 "the delete-cluster command is printed" "$(kubeconfig stub "${name}")" "${name}" \
    "delete-cluster ${name}"
}

delete_user_case() {
  check 1 "the delete-user command is printed" "$(kubeconfig stub "${name}")" "${name}" \
    "delete-user ${name}"
}

clean_recipe_case() {
  recipe_case "a clean recipe runs the submake once" clean 0 0 1 ""
}

stale_recipe_case() {
  recipe_case "stale entries stop the recipe before anything runs" stale 0 2 0 "nothing was run"
}

appeared_recipe_case() {
  recipe_case "entries written during the run fail the recipe" appeared 0 2 1 "they appeared there during the run"
}

status_recipe_case() {
  recipe_case "the submake status reaches the recipe exit" clean 23 2 1 "test-e2e] Error 23"
}

unreadable_recipe_case() {
  if [[ "$(id -u)" -ne 0 ]]; then
    recipe_case "a post-run read error is not reported as new entries" unreadable 0 2 1 "cannot read" "they appeared there during the run"
  fi
}

all_cases() {
  check 0 "no kubeconfig passes"
  check 0 "a kubeconfig of other clusters passes" "$(kubeconfig stub other)"
  check 0 "a current-context changed to another cluster passes" "$(kubeconfig other other)"
  check 0 "a removed current-context passes" "$(kubeconfig other other | grep --invert-match '^current-context:')"
  check 0 "a cluster whose name starts with ours passes" "$(kubeconfig stub "${name}-2")"
  check 1 "our context, cluster and user fail, naming the commands that remove them" "$(kubeconfig stub "${name}")" "${name}" \
    "delete-context ${name}"
  check 1 "a current-context switched to ours fails, naming how to unset it" "$(kubeconfig "${name}" other)" "${name}" \
    "unset current-context"
  check 1 "a quoted name of ours fails" "$(kubeconfig stub "\"${name}\"")"
  check 1 "our user alone fails" "$(printf 'users:\n- name: %s\n  user: {}\n' "${name}")"
  check 0 "our name in another field passes" "$(printf 'users:\n- name: other\n  user:\n    username: %s\n' "${name}")"
  check 0 "a dot in the name matches only a dot" "$(kubeconfig stub robotlbXe2e)" robotlb.e2e
  check 1 "a name with a dot matches itself" "$(kubeconfig stub robotlb.e2e)" robotlb.e2e
  delete_cluster_case
  delete_user_case
  quoted_path_case
  clean_recipe_case
  stale_recipe_case
  appeared_recipe_case
  status_recipe_case
  unreadable_recipe_case
  if [[ "$(id -u)" -ne 0 ]]; then
    unreadable "a kubeconfig that cannot be read fails"
  fi
}

case "${1:-all}" in
  all)
    all_cases
    ;;
  delete_cluster_case | delete_user_case | quoted_path_case | clean_recipe_case | stale_recipe_case | appeared_recipe_case | status_recipe_case | unreadable_recipe_case)
    "$1"
    ;;
  *)
    echo "usage: $0 [all|delete_cluster_case|delete_user_case|quoted_path_case|clean_recipe_case|stale_recipe_case|appeared_recipe_case|status_recipe_case|unreadable_recipe_case]" >&2
    exit 2
    ;;
esac

exit "${fail}"
