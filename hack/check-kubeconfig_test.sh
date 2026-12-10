#!/usr/bin/env bash
# check-kubeconfig_test.sh — tests for check-kubeconfig.sh.
#
# Each case writes a kubeconfig into a throwaway HOME and runs the check
# against it; the user's own kubeconfig is never read. Plain bash, no test
# framework.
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
if [[ "$(id -u)" -ne 0 ]]; then
  unreadable "a kubeconfig that cannot be read fails"
fi

exit "${fail}"
