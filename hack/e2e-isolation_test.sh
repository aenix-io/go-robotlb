#!/usr/bin/env bash
# e2e-isolation_test.sh — tests that make e2e-run and make e2e-down keep runs
# on different cluster names apart on the host. docker, kind, kubectl and go
# are stubs that record what the recipes ask of them; no cluster or image is
# touched.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Physical, like make's $(CURDIR): the paths the recipe passes on are compared.
repo_dir="$(cd "${script_dir}/.." && pwd -P)"
scratch="$(mktemp -d)"
stubs="${scratch}/stubs"
bin="${scratch}/bin"
log="${scratch}/log"
mkdir -p "${stubs}" "${bin}" "${log}"
# Cluster names unique to this run, so the kubeconfig files the recipe writes
# under tmp/ cannot be a developer's.
first="isolation-a-$$"
second="isolation-b-$$"
# Matches ${first} as a regular expression, not as a string.
dotted="isolation.a-$$"
third="isolation-c-$$"
fourth="isolation-d-$$"
trap 'rm -rf "${scratch}"; rm -f "${repo_dir}/tmp/${first}.kubeconfig" "${repo_dir}/tmp/${second}.kubeconfig" "${repo_dir}/tmp/${dotted}.kubeconfig" "${repo_dir}/tmp/${fourth}.kubeconfig"' EXIT

fail=0

cat > "${stubs}/docker" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  build)
    printf '%s\n' "$3" >> "${LOG}/build"
    ;;
  port)
    printf '%s\n' "$2" >> "${LOG}/port"
    # Answers only for the fake's NodePort, so a lookup of another port finds
    # nothing.
    if [[ "$3" != "30080/tcp" ]]; then
      echo "Error: No public port '$3' published for $2" >&2
      exit 1
    fi
    if [[ -f "${LOG}/port-$2" ]]; then
      cat "${LOG}/port-$2"
    fi
    ;;
  image)
    # Images listed in ${LOG}/images exist; removing any other one fails as
    # it does with a real daemon.
    present=0
    grep --quiet --line-regexp --fixed-strings "$3" "${LOG}/images" 2>/dev/null && present=1
    case "$2" in
      inspect)
        [[ "${present}" -eq 1 ]]
        ;;
      rm)
        # Records whether the removal happens while e2e-down holds the lock.
        if [[ -d "${LOCK:-}" ]]; then
          printf 'rm %s\n' "$3" >> "${LOG}/teardown"
        else
          printf 'rm %s unlocked\n' "$3" >> "${LOG}/teardown"
        fi
        [[ "${present}" -eq 1 ]] || { echo "No such image: $3" >&2; exit 1; }
        if grep --quiet --line-regexp --fixed-strings "$3" "${LOG}/busy" 2>/dev/null; then
          echo "image is in use: $3" >&2
          exit 1
        fi
        ;;
    esac
    ;;
esac
EOF

cat > "${bin}/kind" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
kubeconfig=""
for ((i = 1; i <= $#; i++)); do
  next=$((i + 1))
  case "${!i}" in
    --kubeconfig) kubeconfig="${!next}" ;;
  esac
done
case "$1 $2" in
  "get clusters")
    printf '%s\n' "${KNOWN_CLUSTERS}"
    ;;
  "get kubeconfig")
    printf 'kubeconfig of %s\n' "$4"
    ;;
  "create cluster")
    printf 'create %s\n' "$4" >> "${LOG}/create"
    printf 'create %s\n' "${kubeconfig}" >> "${LOG}/kind-kubeconfig"
    ;;
  "load docker-image")
    shift 2
    printf '%s\n' "$*" >> "${LOG}/load"
    ;;
  "delete cluster")
    printf 'delete %s\n' "$4" >> "${LOG}/teardown"
    printf 'delete %s\n' "${kubeconfig}" >> "${LOG}/kind-kubeconfig"
    ;;
esac
EOF

cat > "${stubs}/kubectl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
context=""
manifest=""
kubeconfig=""
for ((i = 1; i <= $#; i++)); do
  next=$((i + 1))
  case "${!i}" in
    --context) context="${!next}" ;;
    --filename) manifest="${!next}" ;;
    --kubeconfig) kubeconfig="${!next}" ;;
  esac
done
printf '%s\n' "${kubeconfig}" >> "${LOG}/kubectl-kubeconfig"
if [[ " $* " == *" apply "* ]]; then
  if [[ "${manifest}" == "-" ]]; then
    cat > "${LOG}/apply-${context}"
  else
    cat "${manifest}" > "${LOG}/apply-${context}"
  fi
fi
EOF

cat > "${stubs}/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [[ "$1" == "install" ]]; then
  printf '%s\n' "${GOBIN:-}" >> "${LOG}/gobin"
fi
if [[ "$1" == "test" ]]; then
  {
    printf 'E2E_KUBECONFIG=%s\n' "${E2E_KUBECONFIG:-}"
    printf 'E2E_CONTEXT=%s\n' "${E2E_CONTEXT:-}"
    printf 'E2E_FAKE_URL=%s\n' "${E2E_FAKE_URL:-}"
    printf 'E2E_IMAGE_TAG=%s\n' "${E2E_IMAGE_TAG:-}"
  } > "${LOG}/test-${E2E_CONTEXT:-none}"
fi
EOF

cat > "${bin}/setup-envtest" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "${LOG}/assets"
EOF
chmod +x "${stubs}/docker" "${bin}/kind" "${stubs}/kubectl" "${stubs}/go" "${bin}/setup-envtest"

# The checkout the recipes run in; a case may set its own with local.
checkout="${repo_dir}"

# run_recipe <cluster> [make arguments...]: runs make e2e-run for the cluster
# with the stubs, its output in ${log}/run-<cluster>. An exported E2E_TAG or
# E2E_FAKE_URL, or an outer make's MAKEFLAGS, would otherwise override the
# defaults under test.
run_recipe() {
  local cluster="$1"
  shift
  PATH="${stubs}:${PATH}" LOG="${log}" KNOWN_CLUSTERS="${first}"$'\n'"${second}" \
    env -u E2E_TAG -u E2E_FAKE_URL -u MAKEFLAGS -u MFLAGS \
    make --no-print-directory --directory "${checkout}" e2e-run \
    E2E_CLUSTER="${cluster}" BIN_DIR="${bin}" "$@" < /dev/null > "${log}/run-${cluster}" 2>&1
}

# run_down <cluster>: runs make e2e-down for the cluster with the stubs and a
# scratch lock, its output in ${log}/down-<cluster>.
run_down() {
  local cluster="$1"
  PATH="${stubs}:${PATH}" LOG="${log}" LOCK="${scratch}/down.lock" \
    env -u E2E_TAG -u MAKEFLAGS -u MFLAGS \
    make --no-print-directory --directory "${checkout}" e2e-down \
    E2E_CLUSTER="${cluster}" BIN_DIR="${bin}" E2E_LOCK="${scratch}/down.lock" \
    < /dev/null > "${log}/down-${cluster}" 2>&1
}

# reset: forgets what the stubs recorded and publishes a port for each cluster.
reset() {
  rm -f "${log:?}"/*
  printf '127.0.0.1:41001\n' > "${log}/port-${first}-control-plane"
  printf '127.0.0.1:41002\n' > "${log}/port-${second}-control-plane"
}

# failed <label>: records a failure.
failed() {
  echo "FAIL - $1"
  fail=1
}

check_clusters_build_and_load_their_own_tags() {
  local expected_load
  reset
  run_recipe "${first}" || true
  run_recipe "${second}" || true
  if [[ "$(head -n 2 "${log}/build" | sort | tr '\n' ' ')" != "fakehcloud:${first} robotlb:${first} " ]]; then
    failed "the first cluster builds its own tags"
  fi
  if [[ "$(tail -n 2 "${log}/build" | sort | tr '\n' ' ')" != "fakehcloud:${second} robotlb:${second} " ]]; then
    failed "the second cluster builds its own tags"
  fi
  expected_load="--name ${first} robotlb:${first} fakehcloud:${first}"$'\n'"--name ${second} robotlb:${second} fakehcloud:${second}"
  if [[ "$(cat "${log}/load")" != "${expected_load}" ]]; then
    failed "each cluster loads the tags it built"
  fi
}

check_fake_manifest_names_the_cluster_tag() {
  reset
  run_recipe "${first}" || true
  if ! grep --quiet --fixed-strings "image: fakehcloud:${first}" "${log}/apply-kind-${first}"; then
    failed "the fake is applied with the cluster's image"
  fi
  if grep --quiet --fixed-strings "fakehcloud:e2e" "${log}/apply-kind-${first}"; then
    failed "the fake is not applied with the shared tag"
  fi
}

check_fake_url_is_the_published_port() {
  reset
  run_recipe "${first}" || true
  run_recipe "${second}" || true
  if ! grep --quiet --line-regexp "E2E_FAKE_URL=http://127.0.0.1:41001" "${log}/test-kind-${first}"; then
    failed "the first cluster's tests reach its published port"
  fi
  if ! grep --quiet --line-regexp "E2E_FAKE_URL=http://127.0.0.1:41002" "${log}/test-kind-${second}"; then
    failed "the second cluster's tests reach its published port"
  fi
}

check_explicit_fake_url_is_kept() {
  reset
  run_recipe "${first}" E2E_FAKE_URL=http://127.0.0.1:5555 || true
  if ! grep --quiet --line-regexp "E2E_FAKE_URL=http://127.0.0.1:5555" "${log}/test-kind-${first}"; then
    failed "an explicit fake URL reaches the tests"
  fi
  if [[ -s "${log}/port" ]]; then
    failed "an explicit fake URL is not looked up"
  fi
}

check_missing_port_stops_the_run() {
  local status=0
  reset
  rm -f "${log}/port-${first}-control-plane"
  run_recipe "${first}" || status=$?
  if [[ "${status}" -eq 0 ]]; then
    failed "a cluster without a published port fails the run"
  fi
  if [[ -e "${log}/test-kind-${first}" ]]; then
    failed "a cluster without a published port runs no tests"
  fi
  if ! grep --quiet --fixed-strings "${first}-control-plane publishes no host port" "${log}/run-${first}"; then
    failed "a cluster without a published port is named in the error"
  fi
}

check_clusters_get_their_own_kubeconfig() {
  reset
  run_recipe "${first}" || true
  run_recipe "${second}" || true
  if ! grep --quiet --line-regexp "E2E_KUBECONFIG=${repo_dir}/tmp/${first}.kubeconfig" "${log}/test-kind-${first}"; then
    failed "the first cluster's tests use its own kubeconfig"
  fi
  if ! grep --quiet --line-regexp "E2E_KUBECONFIG=${repo_dir}/tmp/${second}.kubeconfig" "${log}/test-kind-${second}"; then
    failed "the second cluster's tests use its own kubeconfig"
  fi
  if [[ "$(cat "${repo_dir}/tmp/${first}.kubeconfig" 2>/dev/null)" != "kubeconfig of ${first}" ]]; then
    failed "the first cluster's kubeconfig holds that cluster"
  fi
}

check_tests_receive_the_image_tag() {
  reset
  run_recipe "${first}" || true
  if ! grep --quiet --line-regexp "E2E_IMAGE_TAG=${first}" "${log}/test-kind-${first}"; then
    failed "the tests install the cluster's image tag"
  fi
}

check_cluster_name_is_matched_literally() {
  reset
  run_recipe "${first}" || true
  run_recipe "${dotted}" || true
  if [[ "$(cat "${log}/create" 2>/dev/null)" != "create ${dotted}" ]]; then
    failed "a cluster is created unless one of exactly its name exists"
  fi
}

check_kubeconfig_path_with_a_space() {
  local checkout="${scratch}/with space/checkout" physical path
  mkdir -p "${checkout}/test/e2e"
  cp -R "${repo_dir}/Makefile" "${repo_dir}/hack" "${checkout}/"
  cp "${repo_dir}"/test/e2e/*.yaml "${checkout}/test/e2e/"
  # The first word of the path, which an unquoted path would write or remove.
  printf 'sentinel\n' > "${scratch}/with"
  physical="$(cd "${checkout}" && pwd -P)"
  path="${physical}/tmp/${third}.kubeconfig"
  reset
  printf '127.0.0.1:41003\n' > "${log}/port-${third}-control-plane"
  run_recipe "${third}" || true
  if [[ "$(cat "${path}" 2>/dev/null)" != "kubeconfig of ${third}" ]]; then
    failed "a checkout path with a space gets the kubeconfig written there"
  fi
  if [[ "$(cat "${log}/gobin" 2>/dev/null)" != "${physical}/${bin}" ]]; then
    failed "a checkout path with a space reaches go install whole"
  fi
  if ! grep --quiet --line-regexp --fixed-strings "E2E_KUBECONFIG=${path}" "${log}/test-kind-${third}" 2>/dev/null; then
    failed "a checkout path with a space reaches the tests whole"
  fi
  if [[ "$(sort -u "${log}/kubectl-kubeconfig" 2>/dev/null)" != "${path}" ]]; then
    failed "a checkout path with a space reaches kubectl whole"
  fi
  run_down "${third}" || true
  if [[ -e "${path}" ]]; then
    failed "a checkout path with a space gets the kubeconfig removed there"
  fi
  if [[ "$(cat "${log}/kind-kubeconfig" 2>/dev/null)" != "create ${path}"$'\n'"delete ${path}" ]]; then
    failed "a checkout path with a space reaches kind whole"
  fi
  : > "${log}/gobin"
  PATH="${stubs}:${PATH}" LOG="${log}" env -u MAKEFLAGS -u MFLAGS \
    make --no-print-directory --directory "${checkout}" test-envtest BIN_DIR="${bin}" \
    < /dev/null > "${log}/envtest" 2>&1 || true
  if [[ "$(cat "${log}/gobin" 2>/dev/null)" != "${physical}/${bin}" ]]; then
    failed "a checkout path with a space reaches go install whole in test-envtest"
  fi
  if [[ "$(cat "${scratch}/with")" != "sentinel" ]]; then
    failed "a checkout path with a space leaves the file at its first word alone"
  fi
}

check_kubeconfig_is_private() {
  reset
  (umask 022 && run_recipe "${fourth}") || true
  if [[ -z "$(find "${repo_dir}/tmp/${fourth}.kubeconfig" -perm 0600 2>/dev/null)" ]]; then
    failed "the kubeconfig the recipe writes is readable only by its owner"
  fi
}

check_down_removes_the_cluster_images() {
  local status=0 expected
  reset
  printf 'robotlb:%s\nfakehcloud:%s\nrobotlb:%s\n' "${first}" "${first}" "${second}" > "${log}/images"
  run_down "${first}" || status=$?
  if [[ "${status}" -ne 0 ]]; then
    failed "e2e-down removes the cluster's images: teardown failed with ${status}"
  fi
  expected="delete ${first}"$'\n'"rm robotlb:${first}"$'\n'"rm fakehcloud:${first}"
  if [[ "$(cat "${log}/teardown" 2>/dev/null)" != "${expected}" ]]; then
    failed "e2e-down removes the cluster's images after deleting the cluster"
  fi
}

check_down_removes_the_cluster_kubeconfig() {
  reset
  mkdir -p "${repo_dir}/tmp"
  printf 'kubeconfig of %s\n' "${first}" > "${repo_dir}/tmp/${first}.kubeconfig"
  printf 'kubeconfig of %s\n' "${second}" > "${repo_dir}/tmp/${second}.kubeconfig"
  run_down "${first}" || true
  if [[ -e "${repo_dir}/tmp/${first}.kubeconfig" ]]; then
    failed "e2e-down removes the deleted cluster's kubeconfig"
  fi
  if [[ ! -e "${repo_dir}/tmp/${second}.kubeconfig" ]]; then
    failed "e2e-down keeps the other cluster's kubeconfig"
  fi
}

check_down_tolerates_images_already_gone() {
  local status=0
  reset
  : > "${log}/images"
  run_down "${first}" || status=$?
  if [[ "${status}" -ne 0 ]]; then
    failed "e2e-down tolerates images already gone: teardown failed with ${status}"
  fi
  if [[ "$(cat "${log}/teardown" 2>/dev/null)" != "delete ${first}" ]]; then
    failed "e2e-down tolerates images already gone: it tried to remove a missing image"
  fi
}

check_down_reports_a_failed_removal() {
  local status=0
  reset
  printf 'robotlb:%s\nfakehcloud:%s\n' "${first}" "${first}" > "${log}/images"
  printf 'robotlb:%s\n' "${first}" > "${log}/busy"
  run_down "${first}" || status=$?
  if [[ "${status}" -eq 0 ]]; then
    failed "e2e-down reports a failed removal: teardown passed although an image stayed"
  fi
  if [[ "$(cat "${log}/teardown" 2>/dev/null)" != "delete ${first}"$'\n'"rm robotlb:${first}" ]]; then
    failed "e2e-down reports a failed removal: the removal was not the step that failed"
  fi
  if ! grep --quiet --fixed-strings "image is in use: robotlb:${first}" "${log}/down-${first}"; then
    failed "e2e-down reports a failed removal: the removal's error is not shown"
  fi
}

case "${1:-all}" in
  all)
    check_clusters_build_and_load_their_own_tags
    check_fake_manifest_names_the_cluster_tag
    check_fake_url_is_the_published_port
    check_explicit_fake_url_is_kept
    check_missing_port_stops_the_run
    check_clusters_get_their_own_kubeconfig
    check_tests_receive_the_image_tag
    check_cluster_name_is_matched_literally
    check_kubeconfig_path_with_a_space
    check_kubeconfig_is_private
    check_down_removes_the_cluster_images
    check_down_removes_the_cluster_kubeconfig
    check_down_tolerates_images_already_gone
    check_down_reports_a_failed_removal
    ;;
  check_clusters_build_and_load_their_own_tags | check_fake_manifest_names_the_cluster_tag | check_fake_url_is_the_published_port | check_explicit_fake_url_is_kept | check_missing_port_stops_the_run | check_clusters_get_their_own_kubeconfig | check_tests_receive_the_image_tag | check_cluster_name_is_matched_literally | check_kubeconfig_path_with_a_space | check_kubeconfig_is_private | check_down_removes_the_cluster_images | check_down_removes_the_cluster_kubeconfig | check_down_tolerates_images_already_gone | check_down_reports_a_failed_removal)
    "$1"
    ;;
  *)
    echo "usage: $0 [all|check_clusters_build_and_load_their_own_tags|check_fake_manifest_names_the_cluster_tag|check_fake_url_is_the_published_port|check_explicit_fake_url_is_kept|check_missing_port_stops_the_run|check_clusters_get_their_own_kubeconfig|check_tests_receive_the_image_tag|check_cluster_name_is_matched_literally|check_kubeconfig_path_with_a_space|check_kubeconfig_is_private|check_down_removes_the_cluster_images|check_down_removes_the_cluster_kubeconfig|check_down_tolerates_images_already_gone|check_down_reports_a_failed_removal]" >&2
    exit 2
    ;;
esac

if [[ "${fail}" -eq 0 ]]; then
  echo "ok   - e2e isolation"
fi
exit "${fail}"
