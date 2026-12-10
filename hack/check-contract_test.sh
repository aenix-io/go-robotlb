#!/usr/bin/env bash
# The backticks in single-quoted strings are Markdown, not command substitution.
# shellcheck disable=SC2016
# check-contract_test.sh — tests for check-contract.sh.
#
# Each case stages a contract and Go test files in a throwaway git repo and
# runs the guard there. Plain bash, no test framework.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
guard="${script_dir}/check-contract.sh"

# Each case sets what it needs; nothing comes from the caller.
unset CONTRACT_BASE CONTRACT_STRICT

fail=0

# new_repo <contract>: a repo with the contract at docs/dev/contract.md and
# a tracked, uncommitted test file declaring TestAlpha and TestAlphaBeta.
new_repo() {
  local repo
  repo="$(mktemp -d)"
  git -C "${repo}" init --quiet
  mkdir -p "${repo}/docs/dev" "${repo}/pkg"
  printf '%s\n' "$1" > "${repo}/docs/dev/contract.md"
  printf 'package pkg\n\nfunc TestAlpha(t *testing.T) {}\n\nfunc TestAlphaBeta(t *testing.T) {}\n' > "${repo}/pkg/pkg_test.go"
  git -C "${repo}" add --all
  printf '%s' "${repo}"
}

# check <expected-exit> <label> <repo> [<text the output must contain>]
# Runs the guard in <repo> with the caller's environment.
check() {
  local expected="$1" label="$2" repo="$3" want="${4:-}" actual=0 out
  out="$(cd "${repo}" && bash "${guard}" 2>&1)" || actual=$?
  rm -rf "${repo}"
  if [[ "${actual}" -ne "${expected}" ]]; then
    echo "FAIL - ${label}: expected exit ${expected}, got ${actual}"
    printf '%s\n' "${out}" | sed 's/^/       /'
    fail=1
  elif [[ -n "${want}" && "${out}" != *"${want}"* ]]; then
    echo "FAIL - ${label}: output lacks '${want}'"
    printf '%s\n' "${out}" | sed 's/^/       /'
    fail=1
  else
    echo "ok   - ${label} (exit ${actual})"
  fi
}

item() { # item <id> <status line> <tests line>
  printf '### %s\n\nA statement.\n\n%s\n\n%s\n\n' "$1" "$2" "$3"
}

covered="$(item M-X1 'Status: covered' 'Tests: `TestAlpha`, `TestAlphaBeta`')"
pending="$(item N-X2 'Status: pending (phase 3)' 'Tests: none')"
# Command substitution drops the trailing newline, so items are joined with one.
both="${covered}"$'\n'"${pending}"

check 0 "covered item whose tests exist passes" "$(new_repo "${covered}")"
check 0 "pending item without tests passes and is listed" "$(new_repo "${both}")" "pending: N-X2 (phase 3)"
check 1 "covered item naming a missing test fails" \
  "$(new_repo "$(item M-X1 'Status: covered' 'Tests: `TestAlpha`, `TestGamma`')")" "M-X1: lists TestGamma,"
check 1 "covered item without tests fails" "$(new_repo "$(item M-X1 'Status: covered' 'Tests: none')")" "M-X1: covered but lists no test"
check 1 "pending item naming a missing test fails" \
  "$(new_repo "$(item N-X2 'Status: pending (phase 3)' 'Tests: `TestGamma`')")" "N-X2: lists TestGamma,"
check 1 "a name is matched whole, not as a prefix" \
  "$(new_repo "$(item M-X1 'Status: covered' 'Tests: `TestAlph`')")" "M-X1: lists TestAlph,"
check 1 "item without a status line fails" "$(new_repo "$(printf '### M-X1\n\nA statement.\n\nTests: `TestAlpha`\n')")" "M-X1: no Status line"
check 1 "item without a tests line fails" "$(new_repo "$(printf '### M-X1\n\nA statement.\n\nStatus: covered\n')")" "M-X1: no Tests line"
check 1 "unknown status fails" "$(new_repo "$(item M-X1 'Status: done' 'Tests: `TestAlpha`')")" "M-X1: unknown status"
check 1 "a covered status with text after it is unknown" \
  "$(new_repo "$(item M-X1 'Status: covered (partly)' 'Tests: `TestAlpha`')")" "M-X1: unknown status: covered (partly)"
check 1 "a pending status without a reason is unknown" \
  "$(new_repo "$(item N-X2 'Status: pending ()' 'Tests: none')")" "N-X2: unknown status: pending ()"
check 1 "test names outside backticks fail" "$(new_repo "$(item M-X1 'Status: covered' 'Tests: TestAlpha')")" "M-X1: malformed Tests line"
check 1 "a tests line with nothing after the colon fails" \
  "$(new_repo "$(item N-X2 'Status: pending (phase 3)' 'Tests: ')")" "N-X2: malformed Tests line"
check 1 "duplicate item fails" "$(new_repo "${covered}"$'\n'"${covered}")" "M-X1: duplicate item"
check 1 "a contract without items fails" "$(new_repo "# Contract")" "no items found"
check 1 "a malformed item heading fails instead of dropping the item" \
  "$(new_repo "${covered}"$'\n'"$(item M-s1 'Status: covered' 'Tests: `TestGamma`')")" "malformed item heading: ### M-s1"
check 1 "an item heading with text after the item ID fails" \
  "$(new_repo "$(item 'M-X1 extra' 'Status: covered' 'Tests: `TestAlpha`')")" "malformed item heading: ### M-X1 extra"
check 1 "an item under a heading of another level fails instead of merging into the previous one" \
  "$(new_repo "${pending}"$'\n'"$(printf '#### M-X3\n\nStatus: covered\n\nTests: `TestAlpha`\n')")" "outside an item"
check 1 "an item heading without a space fails instead of merging into the previous one" \
  "$(new_repo "${pending}"$'\n'"$(printf '###M-X3\n\nStatus: covered\n\nTests: `TestAlpha`\n')")" "outside an item"
check 1 "a status line outside any item fails" \
  "$(new_repo $'Status: covered\n\n'"${covered}")" "outside an item"
check 1 "a second status line in an item fails" \
  "$(new_repo "$(item M-X1 'Status: pending (phase 3)' 'Tests: `TestAlpha`')"$'\n'"Status: covered")" "M-X1: second Status line"
check 1 "a second tests line in an item fails" \
  "$(new_repo "${covered}"$'\n'"Tests: none")" "M-X1: second Tests line"

repo="$(new_repo "$(item M-X1 'Status: covered' 'Tests: `TestDelta`')")"
printf 'package pkg\n\nfunc TestDelta(t *testing.T) {}\n' > "${repo}/pkg/untracked_test.go"
check 0 "a test in an untracked file counts" "${repo}"

repo="$(new_repo "$(item M-X1 'Status: covered' 'Tests: `TestDelta`')")"
printf 'package pkg\n\nfunc TestDelta(t *testing.T) {}\n' > "${repo}/pkg/helpers.go"
git -C "${repo}" add --all
check 1 "a Test function outside a _test.go file does not count" "${repo}" "M-X1: lists TestDelta,"

repo="$(new_repo "${covered}")"
git -C "${repo}" config submodule.recurse true
check 0 "submodule.recurse in the git config does not break the lookup" "${repo}"

# chart_repo <contract>: new_repo plus a helm-unittest suite with two cases,
# one of them quoted.
chart_repo() {
  local repo
  repo="$(new_repo "$1")"
  mkdir -p "${repo}/charts/demo/tests"
  printf 'suite: demo\ntests:\n  - it: renders no Secret\n    asserts: []\n  - it: "rejects two, three or more replicas"\n    asserts: []\n' \
    > "${repo}/charts/demo/tests/demo_test.yaml"
  git -C "${repo}" add --all
  printf '%s' "${repo}"
}

check 0 "a chart test named by its suite file and its it: passes" \
  "$(chart_repo "$(item N-X3 'Status: covered' 'Tests: `charts/demo/tests/demo_test.yaml: renders no Secret`')")"
check 0 "a quoted it: name with a comma is matched without its quotes" \
  "$(chart_repo "$(item N-X3 'Status: covered' 'Tests: `TestAlpha`, `charts/demo/tests/demo_test.yaml: rejects two, three or more replicas`')")"
check 1 "a chart test that no suite declares fails" \
  "$(chart_repo "$(item N-X3 'Status: covered' 'Tests: `charts/demo/tests/demo_test.yaml: renders a Secret`')")" \
  "N-X3: lists charts/demo/tests/demo_test.yaml: renders a Secret,"
check 1 "a chart test is matched whole, not as a prefix" \
  "$(chart_repo "$(item N-X3 'Status: covered' 'Tests: `charts/demo/tests/demo_test.yaml: renders no`')")" \
  "N-X3: lists charts/demo/tests/demo_test.yaml: renders no,"
check 1 "a chart test is matched with its suite file" \
  "$(chart_repo "$(item N-X3 'Status: covered' 'Tests: `charts/demo/tests/other_test.yaml: renders no Secret`')")" \
  "N-X3: lists charts/demo/tests/other_test.yaml: renders no Secret,"

# based_repo <contract at the base> <contract now>: a repo with the
# second contract in the worktree and the tree of the first one in the
# file base, which the cases pass as CONTRACT_BASE.
based_repo() {
  local repo
  repo="$(chart_repo "$1")"
  git -C "${repo}" write-tree > "${repo}/base"
  printf '%s\n' "$2" > "${repo}/docs/dev/contract.md"
  printf '%s' "${repo}"
}

# check_based <expected-exit> <label> <repo> [<text with BASE for the tree>]
check_based() {
  local base want="${4:-}"
  base="$(cat "$3/base")"
  CONTRACT_BASE="${base}" check "$1" "$2" "$3" "${want//BASE/${base:0:12}}"
}

chart_item="$(item N-X3 'Status: covered' 'Tests: `charts/demo/tests/demo_test.yaml: renders no Secret`')"
alpha_only="$(item M-X1 'Status: covered' 'Tests: `TestAlpha`')"

check_based 1 "a test listed at the base that still exists but no item lists now fails" \
  "$(based_repo "${covered}" "${alpha_only}")" "TestAlphaBeta is listed at BASE"
check_based 1 "a chart test listed at the base that no item lists now fails" \
  "$(based_repo "${covered}"$'\n'"${chart_item}" "${covered}")" \
  "charts/demo/tests/demo_test.yaml: renders no Secret is listed at BASE"
check_based 0 "a test moved to another item passes" \
  "$(based_repo "${covered}" "${alpha_only}"$'\n'"$(item N-X2 'Status: pending (phase 3)' 'Tests: `TestAlphaBeta`')")"
check_based 1 "an item at the base that is gone fails, though another item lists its tests" \
  "$(based_repo "${covered}"$'\n'"$(item N-X3 'Status: covered' 'Tests: `TestAlpha`')" "${covered}")" \
  "N-X3 is an item at BASE"
check_based 1 "an item gone since the base fails when its heading there ends in spaces" \
  "$(based_repo "${covered}"$'\n'"$(item 'N-X3  ' 'Status: covered' 'Tests: `TestAlpha`')" "${covered}")" \
  "N-X3 is an item at BASE"
repo="$(based_repo "${covered}" "${alpha_only}")"
printf 'package pkg\n\nfunc TestAlpha(t *testing.T) {}\n' > "${repo}/pkg/pkg_test.go"
check_based 0 "a test deleted together with its listing passes" "${repo}"
check_based 0 "a test that was never listed is no concern" \
  "$(based_repo "${alpha_only}" "${alpha_only}")"
CONTRACT_BASE=no-such-ref check 1 "a base that git cannot resolve fails" "$(new_repo "${covered}")" \
  "cannot read docs/dev/contract.md at no-such-ref"

export CONTRACT_STRICT=1
check 1 "strict mode fails on a pending item" "$(new_repo "${both}")" "pending items with CONTRACT_STRICT=1"
check 0 "strict mode passes when every item is covered" "$(new_repo "${covered}")"
unset CONTRACT_STRICT

exit "${fail}"
