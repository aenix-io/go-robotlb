#!/usr/bin/env bash
# check-contract.sh — check docs/dev/contract.md against the tests.
#
# Every item is a "### M-S1"-style heading followed by exactly one
# "Status: covered" or "Status: pending (...)" line and exactly one
# "Tests:" line of backquoted tests or "none". A test is a Go test name,
# or a helm-unittest case as its suite file and its it: name, as in
# `charts/robotlb/tests/secrets_test.yaml: renders no Secret`. The check
# fails on:
#   - a heading that starts like an item but is not an item ID;
#   - a Status or Tests line outside an item, which is what any other
#     malformed heading leaves behind;
#   - an item with no, or a second, Status or Tests line;
#   - an unknown status or a malformed Tests line;
#   - a duplicate item, or no items at all;
#   - a covered item that lists no test;
#   - a listed test that no _test.go file, tracked or untracked, declares
#     as `func TestName(`, or that no charts/*/tests/*_test.yaml suite
#     declares as `- it: name`;
#   - with CONTRACT_BASE set to a git revision, a test the contract lists
#     there that still exists but no item lists any more, or an item the
#     contract has there that it no longer has;
#   - a CONTRACT_BASE that git cannot read the contract at.
# It prints the pending items, and with CONTRACT_STRICT=1 fails on them
# too. Run from the repository root.
set -euo pipefail

contract="${1:-docs/dev/contract.md}"

# submodule.recurse=true in a user's git config makes --untracked fatal.
declared="$(git -c submodule.recurse=false grep --untracked -h -o -E '^func Test[A-Za-z0-9_]+\(' -- '*_test.go' |
  sed -E 's/^func (Test[A-Za-z0-9_]+)\($/\1/' | sort -u || true)"
# A chart case is "<suite file>: <it name>", the name without its quotes.
charts="$(git -c submodule.recurse=false grep --untracked -o -E '^[[:space:]]*- it: .+$' -- 'charts/*/tests/*_test.yaml' |
  sed -E -e 's/^([^:]+):[[:space:]]*- it: (.*[^[:space:]])[[:space:]]*$/\1: \2/' \
    -e "s/^([^:]+): (['\"])(.*)\\2\$/\\1: \\3/" | sort -u || true)"

base_listed=""
base_items=""
if [[ -n "${CONTRACT_BASE:-}" ]]; then
  base_contract="$(git show "${CONTRACT_BASE}:${contract}" 2>/dev/null)" || {
    echo "contract: cannot read ${contract} at ${CONTRACT_BASE}" >&2
    exit 1
  }
  # shellcheck disable=SC2016 # the backquotes are Markdown, not command substitution
  base_listed="$(printf '%s\n' "${base_contract}" | grep -E '^Tests: ' |
    grep -o -E '`(Test[A-Za-z0-9_]+|charts/[^`:]+_test\.yaml: [^`]+)`' | tr -d '`' | sort -u || true)"
  base_items="$(printf '%s\n' "${base_contract}" | grep -E '^### [MN]-[A-Z][0-9]+[[:space:]]*$' | awk '{print $2}' | sort -u || true)"
fi

# The test names go through the environment: awk -v rejects a value with a
# newline in the BSD awk macOS ships.
DECLARED="${declared}"$'\n'"${charts}" BASE_LISTED="${base_listed}" BASE_ITEMS="${base_items}" BASE="${CONTRACT_BASE:-}" \
  awk -v strict="${CONTRACT_STRICT:-0}" '
function fail(message) { print "contract: " message > "/dev/stderr"; failed = 1 }
function finish(   rest, name) {
  if (id == "") return
  if (!has_status) fail(id ": no Status line")
  if (!has_tests) fail(id ": no Tests line")
  if (status == "covered" && count == 0) fail(id ": covered but lists no test")
  if (status == "pending") pending[++npending] = id " " note
}
BEGIN {
  n = split(ENVIRON["DECLARED"], names, "\n")
  for (i = 1; i <= n; i++) if (names[i] != "") exists[names[i]] = 1
  nbase = split(ENVIRON["BASE_LISTED"], base_listed, "\n")
  nitems = split(ENVIRON["BASE_ITEMS"], base_items, "\n")
}
/^#/ {
  finish()
  id = ""
  if ($0 !~ /^### / || toupper($2) !~ /^[MN]-/) next
  if ($2 !~ /^[MN]-[A-Z][0-9]+$/ || NF != 2) { fail("malformed item heading: " $0); next }
  id = $2; status = ""; note = ""; has_status = 0; has_tests = 0; count = 0; items++
  if (id in seen) fail(id ": duplicate item")
  seen[id] = 1
  next
}
id == "" && /^(Status|Tests): / {
  fail("a Status or Tests line outside an item: " $0)
  next
}
/^Status: / {
  if (has_status) { fail(id ": second Status line"); next }
  has_status = 1
  if ($0 == "Status: covered") status = "covered"
  else if ($0 ~ /^Status: pending \(.+\)$/) { status = "pending"; note = substr($0, 17) }
  else fail(id ": unknown status: " substr($0, 9))
  next
}
/^Tests: / {
  if (has_tests) { fail(id ": second Tests line"); next }
  has_tests = 1
  rest = substr($0, 8)
  if (rest == "none") next
  if (rest == "") { fail(id ": malformed Tests line, want backquoted tests or none, got nothing"); next }
  while (match(rest, /^`(Test[A-Za-z0-9_]+|charts\/[^`:]+_test\.yaml: [^`]+)`(, |$)/)) {
    name = substr(rest, 2, RLENGTH - 2)
    sub(/`(, )?$/, "", name)
    sub(/`.*/, "", name)
    count++
    listed[name] = 1
    if (!(name in exists)) fail(id ": lists " name ", which no test file declares")
    rest = substr(rest, RLENGTH + 1)
  }
  if (rest != "") fail(id ": malformed Tests line, want backquoted tests or none: " substr($0, 8))
  next
}
END {
  finish()
  if (items == 0) fail("no items found in the contract")
  for (i = 1; i <= nbase; i++) {
    if (base_listed[i] != "" && (base_listed[i] in exists) && !(base_listed[i] in listed))
      fail(base_listed[i] " is listed at " ENVIRON["BASE"] " and still exists, but no item lists it")
  }
  for (i = 1; i <= nitems; i++) {
    if (base_items[i] != "" && !(base_items[i] in seen))
      fail(base_items[i] " is an item at " ENVIRON["BASE"] ", but the contract no longer has it")
  }
  for (i = 1; i <= npending; i++) print "pending: " pending[i]
  if (npending > 0 && strict == "1") fail(npending " pending items with CONTRACT_STRICT=1")
  exit failed
}
' "${contract}"
