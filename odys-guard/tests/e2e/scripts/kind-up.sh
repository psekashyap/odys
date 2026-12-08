#!/usr/bin/env bash
# Create the kind cluster for the end-to-end tests, unless it already exists.
set -euo pipefail
# shellcheck source=tests/e2e/scripts/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need kind kubectl docker

if cluster_exists; then
  log "kind cluster ${CLUSTER_NAME} already exists; using it"
else
  log "creating kind cluster ${CLUSTER_NAME} (${KIND_NODE_IMAGE})"
  kind create cluster \
    --name "${CLUSTER_NAME}" \
    --image "${KIND_NODE_IMAGE}" \
    --config "${E2E_DIR}/kind-config.yaml" \
    --wait 180s
fi

kc wait --for=condition=Ready nodes --all --timeout=180s
kc version
