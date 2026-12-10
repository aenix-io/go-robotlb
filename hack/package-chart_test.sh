#!/usr/bin/env bash
# package-chart_test.sh — tests for package-chart.sh.
#
# Each case packages charts/robotlb into a throwaway directory and reads
# Chart.yaml back out of the archive. Plain bash, no test framework.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
packager="${script_dir}/package-chart.sh"
root="$(cd "${script_dir}/.." && pwd)"

fail=0

# packaged <version>: packages the chart as <version> and prints the
# version and appVersion of the Chart.yaml inside the archive.
packaged() {
  local out
  out="$(mktemp -d)"
  (cd "${root}" && bash "${packager}" "$1" "${out}") >/dev/null
  tar --extract --gzip --to-stdout --file "${out}/robotlb-$1.tgz" robotlb/Chart.yaml |
    yq '.version + " " + .appVersion'
  rm -rf "${out}"
}

expect() { # expect <label> <want> <got>
  if [[ "$3" == "$2" ]]; then
    echo "ok   - $1"
  else
    echo "FAIL - $1: want '$2', got '$3'"
    fail=1
  fi
}

refuses() { # refuses <label> <version>
  local out status=0
  out="$(mktemp -d)"
  (cd "${root}" && bash "${packager}" "$2" "${out}") >/dev/null 2>&1 || status=$?
  if [[ "${status}" -ne 0 && -z "$(ls -A "${out}")" ]]; then
    echo "ok   - $1"
  else
    echo "FAIL - $1: exit ${status}, packaged: $(ls "${out}")"
    fail=1
  fi
  rm -rf "${out}"
}

before="$(cat "${root}/charts/robotlb/Chart.yaml")"

expect "a release stamps version and appVersion" "1.2.3 1.2.3" "$(packaged 1.2.3)"
expect "a pre-release keeps its suffix" "1.2.3-rc.1 1.2.3-rc.1" "$(packaged 1.2.3-rc.1)"
refuses "a version with the tag's leading v is refused" v1.2.3
refuses "a version without a patch number is refused" 1.2
refuses "a version with a leading zero is refused" 1.02.3
expect "the chart in the tree is left as it is" "${before}" "$(cat "${root}/charts/robotlb/Chart.yaml")"

exit "${fail}"
