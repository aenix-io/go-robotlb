#!/usr/bin/env bash
# package-chart.sh — stamp the chart with a release version and package it.
#
# Usage: package-chart.sh <version> <directory>
#
# <version> is a semantic version without the tag's leading v; it becomes
# both version and appVersion. The chart is stamped in a copy, so the one
# in the tree stays as it is, and the archive lands in <directory>. Needs
# helm and yq. Run from the repository root.
set -euo pipefail

version="${1:?usage: package-chart.sh <version> <directory>}"
destination="${2:?usage: package-chart.sh <version> <directory>}"
chart="charts/robotlb"

semver='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$'
if [[ ! "${version}" =~ ${semver} ]]; then
  echo "package-chart: ${version} is not a semantic version without a leading v" >&2
  exit 1
fi

work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT

cp -R "${chart}" "${work}/"
stamped="${work}/$(basename "${chart}")"
VERSION="${version}" yq --inplace '.version = strenv(VERSION) | .appVersion = strenv(VERSION)' "${stamped}/Chart.yaml"

mkdir -p "${destination}"
helm package "${stamped}" --destination "${destination}"
