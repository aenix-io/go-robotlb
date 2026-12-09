#!/usr/bin/env bash
# check-contract.sh — check docs/dev/contract.md against the Go tests.
#
# Every item is a "### M-S1"-style heading followed by exactly one
# "Status: covered" or "Status: pending (...)" line and exactly one
# "Tests:" line of backquoted test names or "none". The check fails on:
#   - a heading that starts like an item but is not an item ID;
#   - a Status or Tests line outside an item, which is what any other
#     malformed heading leaves behind;
#   - an item with no, or a second, Status or Tests line;
#   - an unknown status or a malformed Tests line;
#   - a duplicate item, or no items at all;
#   - a covered item that lists no test;
#   - a listed test that no _test.go file, tracked or untracked, declares
#     as `func TestName(`.
# It prints the pending items, and with CONTRACT_STRICT=1 fails on them
# too. Run from the repository root.
set -euo pipefail

contract="${1:-docs/dev/contract.md}"

# submodule.recurse=true in a user's git config makes --untracked fatal.
declared="$(git -c submodule.recurse=false grep --untracked -h -o -E '^func Test[A-Za-z0-9_]+\(' -- '*_test.go' |
  sed -E 's/^func (Test[A-Za-z0-9_]+)\($/\1/' | sort -u || true)"

# The test names go through the environment: awk -v rejects a value with a
# newline in the BSD awk macOS ships.
DECLARED="${declared}" awk -v strict="${CONTRACT_STRICT:-0}" '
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
  if (rest == "") { fail(id ": malformed Tests line, want backquoted test names or none, got nothing"); next }
  while (match(rest, /^`Test[A-Za-z0-9_]+`(, |$)/)) {
    name = substr(rest, 2, RLENGTH - 2)
    sub(/`(, )?$/, "", name)
    sub(/`.*/, "", name)
    count++
    if (!(name in exists)) fail(id ": lists " name ", which no _test.go file declares")
    rest = substr(rest, RLENGTH + 1)
  }
  if (rest != "") fail(id ": malformed Tests line, want backquoted test names or none: " substr($0, 8))
  next
}
END {
  finish()
  if (items == 0) fail("no items found in the contract")
  for (i = 1; i <= npending; i++) print "pending: " pending[i]
  if (npending > 0 && strict == "1") fail(npending " pending items with CONTRACT_STRICT=1")
  exit failed
}
' "${contract}"
