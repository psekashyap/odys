#!/usr/bin/env bash
# Build the Guard image from the Dockerfile at the repository root and load it into the kind cluster.
# DOCKER_BUILD_ARGS adds arguments to `docker build` (for example --build-arg BUILDER_IMAGE=<mirror>).
# SKIP_BUILD=1 only loads an image that is already built.
set -euo pipefail
# shellcheck source=tests/e2e/scripts/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need docker kind

if [[ "${SKIP_BUILD:-0}" != "1" ]]; then
  log "building ${GUARD_IMAGE}"
  # shellcheck disable=SC2086 # DOCKER_BUILD_ARGS is a list of arguments on purpose.
  docker build ${DOCKER_BUILD_ARGS:-} -t "${GUARD_IMAGE}" "${GUARD_ROOT}"
fi

docker image inspect "${GUARD_IMAGE}" >/dev/null || die "image ${GUARD_IMAGE} not found"
# The image's entrypoint is the binary; a binary that cannot start fails here, before any test.
docker run --rm "${GUARD_IMAGE}" --version

cluster_exists || die "kind cluster ${CLUSTER_NAME} does not exist (run kind-up.sh)"
log "loading ${GUARD_IMAGE} into kind cluster ${CLUSTER_NAME}"
kind load docker-image "${GUARD_IMAGE}" --name "${CLUSTER_NAME}"
