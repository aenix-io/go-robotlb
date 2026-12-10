#!/usr/bin/env bash
# check-kubeconfig.sh <name> — fails when ~/.kube/config holds a context,
# cluster or user called <name>, or makes it the current context, and says
# how to remove them. A file that cannot be read fails with exit 2.
#
# Anything else in the file belongs to other processes on the machine and
# is not checked. A missing file passes.
set -euo pipefail

name="${1:?usage: check-kubeconfig.sh <name>}"
config="${HOME}/.kube/config"

[[ -f "${config}" ]] || exit 0

escaped="$(printf '%s' "${name}" | sed 's#[][\.*^$+?(){}|]#\\&#g')"
status=0
grep --quiet --extended-regexp "^[[:space:]]*(- )?(name|current-context):[[:space:]]*\"?${escaped}\"?[[:space:]]*$" "${config}" || status=$?

case "${status}" in
  0)
    printf -v quoted '%q' "${config}"
    cat >&2 <<MESSAGE
${config} holds a context, cluster or user named ${name}, or makes it current. Remove them with:
  kubectl config --kubeconfig ${quoted} delete-context ${name}
  kubectl config --kubeconfig ${quoted} delete-cluster ${name}
  kubectl config --kubeconfig ${quoted} delete-user ${name}
and, when it is the current context:
  kubectl config --kubeconfig ${quoted} unset current-context
MESSAGE
    exit 1
    ;;
  1) ;;
  *)
    echo "cannot read ${config}" >&2
    exit 2
    ;;
esac
