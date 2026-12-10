#!/usr/bin/env bash
# Set up the demo of docs/DEMO.md on kind, in order:
#   1. the kind cluster `guard`, unless it exists (tests/e2e/scripts/kind-up.sh);
#   2. the Guard image built from the Dockerfile and loaded into kind (tests/e2e/scripts/build-load.sh;
#      SKIP_BUILD=1 loads an image you built before, GUARD_IMAGE names it, default odys-guard:dev);
#   3. a check that no other Guard install uses the cluster (the kind end-to-end install shares the
#      release name, the namespaces and the cluster-scoped admission policies): it stops if one does;
#   4. the demo workloads in namespace guard-demo (demo/workloads.yaml), before the admission policies
#      enforce there, and the broken second release of `api`; a later run keeps them once they are
#      complete, and applies them again after an interrupted run;
#   5. tokens for agent:claude-code and operator:demo, generated here (demo/out/tokens, never committed),
#      in a Secret that holds only their SHA-256;
#   6. the chart with demo/values.yaml (admission policies enforcing), then EXTRA_VALUES if set: one more
#      Helm values file layered on top (the product video uses demo/video/values.yaml);
#   7. port-forwards: agent listener on 127.0.0.1:18080, admin listener on 127.0.0.1:18081
#      (AGENT_PORT, ADMIN_PORT);
#   8. on Linux, the guard CLI copied out of the image to demo/out/bin/guard, for the operator commands.
# It needs Linux tools: GNU coreutils (sha256sum, base32 -w0) and setsid (util-linux).
# The cluster is CLUSTER_NAME (or KIND_CLUSTER), default guard; the context is always kind-<name>.
# Run demo/down.sh first to start again from a fresh install.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${here}/lib.sh"
need kind kubectl helm docker curl sha256sum base32 setsid

started=${SECONDS}
cluster_exists || "${E2E_SCRIPTS_DIR}/kind-up.sh"
"${E2E_SCRIPTS_DIR}/build-load.sh"

refuse_other_install

# --- workloads ---------------------------------------------------------------------------------------
# Docker Hub rate-limits anonymous pulls and `kind load` fails on multi-platform images, hence the demo's
# own single-platform copy from the mirror, loaded into the nodes.
if ! docker image inspect "${BUSYBOX_IMAGE}" >/dev/null 2>&1; then
  printf 'FROM mirror.gcr.io/library/busybox:1.37\n' | docker build -q -t "${BUSYBOX_IMAGE}" - >/dev/null
fi
kind load docker-image "${BUSYBOX_IMAGE}" --name "${CLUSTER_NAME}" >/dev/null
# The namespace gets the annotation guard.odys.dev/demo-workloads=ready once the workloads are complete
# (api at its broken release 2). Without it an earlier run stopped part-way: apply everything again.
workloads_ready() {
  [[ "$(kc get namespace "${DEMO_NAMESPACE}" \
    -o jsonpath='{.metadata.annotations.guard\.odys\.dev/demo-workloads}' 2>/dev/null)" == ready ]] \
    && kc -n "${DEMO_NAMESPACE}" get deployment checkout api web >/dev/null 2>&1
}
if workloads_ready; then
  log "workloads in ${DEMO_NAMESPACE} are complete; keeping them as they are (demo/down.sh starts afresh)"
else
  if [[ -n "$(guard_admission_policies)" ]]; then
    die "the workloads in ${DEMO_NAMESPACE} are incomplete (an earlier demo/up.sh stopped part-way) and" \
      "the demo's admission policies now refuse changes there: run demo/down.sh, then demo/up.sh"
  fi
  kc apply -f "${here}/workloads.yaml" >/dev/null
  kc -n "${DEMO_NAMESPACE}" rollout status deployment/web --timeout=180s >/dev/null
  kc -n "${DEMO_NAMESPACE}" rollout status deployment/api --timeout=180s >/dev/null
  kc -n "${DEMO_NAMESPACE}" set env deployment/api RELEASE=2 >/dev/null
  kc annotate namespace "${DEMO_NAMESPACE}" guard.odys.dev/demo-workloads=ready --overwrite >/dev/null
  log "workloads applied in ${DEMO_NAMESPACE}: web (healthy), checkout (crash-looping), api (release 2 broken)"
fi
# Guard acts on checkout and api only once their rollouts no longer progress (POLICY.md section 13):
# finished, or stalled past the progress deadline.
settled() {
  local s
  s="$(kc -n "${DEMO_NAMESPACE}" get deployment "$1" -o jsonpath='{.metadata.generation}/{.status.observedGeneration}/{.status.conditions[?(@.type=="Progressing")].reason}')"
  [[ "${s%%/*}" == "$(cut -d/ -f2 <<<"${s}")" ]] \
    && [[ "${s##*/}" == ProgressDeadlineExceeded || "${s##*/}" == NewReplicaSetAvailable ]]
}
for d in checkout api; do
  for _ in $(seq 1 60); do
    settled "${d}" && break
    sleep 2
  done
  settled "${d}" || log "warning: the rollout of ${d} still progresses; Guard may answer rollout_in_progress"
done

# --- tokens ------------------------------------------------------------------------------------------
# A Guard token is ogd_<class>_ followed by 256 random bits in base32; Guard stores only its SHA-256.
mkdir -p "${E2E_OUT}/tokens"
chmod 700 "${E2E_OUT}/tokens"
new_token() { # <file> <class>: created once, kept on later runs
  if [[ ! -s "$1" ]]; then
    (umask 077 && printf 'ogd_%s_%s' "$2" \
      "$(head -c 32 /dev/urandom | base32 -w0 | tr -d '=' | tr '[:upper:]' '[:lower:]')" > "$1")
  fi
}
hash_line() { # <principal> <token file>
  printf '%s sha256:%s\n' "$1" "$(tr -d '\n' < "$2" | sha256sum | cut -d' ' -f1)"
}
new_token "${AGENT_TOKEN_FILE}" agent
new_token "${OPERATOR_TOKEN_FILE}" op
hash_line "${AGENT_PRINCIPAL}" "${AGENT_TOKEN_FILE}" > "${E2E_OUT}/tokens/agents"
hash_line "${OPERATOR_PRINCIPAL}" "${OPERATOR_TOKEN_FILE}" > "${E2E_OUT}/tokens/operators"
# Labelled as the demo's: demo/down.sh deletes only namespaces that carry the label.
kc create namespace "${GUARD_NAMESPACE}" --dry-run=client -o yaml \
  | kc label --local -f - guard.odys.dev/demo=true -o yaml | kc apply -f - >/dev/null
kc -n "${GUARD_NAMESPACE}" create secret generic "${GUARD_RELEASE}-tokens" \
  --from-file=agents="${E2E_OUT}/tokens/agents" \
  --from-file=operators="${E2E_OUT}/tokens/operators" \
  --dry-run=client -o yaml | kc apply -f - >/dev/null
log "tokens for ${AGENT_PRINCIPAL} and ${OPERATOR_PRINCIPAL} in ${E2E_OUT}/tokens"

# --- chart -------------------------------------------------------------------------------------------
repo="${GUARD_IMAGE%:*}"
tag="${GUARD_IMAGE##*:}"
[[ "${repo}" != "${GUARD_IMAGE}" && "${tag}" != */* ]] || die "GUARD_IMAGE must be <repository>:<tag>"
cat > "${E2E_OUT}/image-values.yaml" <<EOF
image:
  repository: ${repo}
  tag: "${tag}"
  pullPolicy: Never
tokens:
  existingSecret: ${GUARD_RELEASE}-tokens
EOF
extra=()
if [[ -n "${EXTRA_VALUES:-}" ]]; then
  [[ -f "${EXTRA_VALUES}" ]] || die "EXTRA_VALUES=${EXTRA_VALUES}: no such file"
  extra=(-f "${EXTRA_VALUES}")
  log "extra values: ${EXTRA_VALUES}"
fi
log "installing release ${GUARD_RELEASE} into ${GUARD_NAMESPACE}"
helm upgrade --install "${GUARD_RELEASE}" "${GUARD_ROOT}/deploy/helm/odys-guard" \
  --kube-context "${KUBE_CONTEXT}" --namespace "${GUARD_NAMESPACE}" \
  -f "${here}/values.yaml" "${extra[@]}" -f "${E2E_OUT}/image-values.yaml" >/dev/null
"${E2E_SCRIPTS_DIR}/port-forward.sh"

# --- the guard CLI -----------------------------------------------------------------------------------
if [[ "$(uname -s)" == Linux ]]; then
  mkdir -p "${E2E_OUT}/bin"
  cid="$(docker create "${GUARD_IMAGE}")"
  docker cp "${cid}:/usr/local/bin/guard" "${E2E_OUT}/bin/guard" >/dev/null
  docker rm "${cid}" >/dev/null
  log "guard CLI: ${E2E_OUT}/bin/guard"
fi

curl -sf --noproxy '*' -H "Authorization: Bearer $(cat "${AGENT_TOKEN_FILE}")" "${AGENT_URL}/v1/version" \
  >/dev/null || die "Guard does not answer the agent token on ${AGENT_URL}"
log "ready in $((SECONDS - started)) s. Agent: ${AGENT_URL}/mcp (token ${AGENT_TOKEN_FILE});" \
  "operator: GUARD_SERVER=${ADMIN_URL} GUARD_TOKEN_FILE=${OPERATOR_TOKEN_FILE}"
# Claude Code's Bash tool runs kubectl in the current context (moments c and d of docs/DEMO.md).
current="$(kubectl config current-context 2>/dev/null || true)"
if [[ "${current}" != "${KUBE_CONTEXT}" ]]; then
  log "note: kubectl's current context is '${current:-none}', not ${KUBE_CONTEXT}. Before you start" \
    "Claude Code, run: kubectl config use-context ${KUBE_CONTEXT}"
fi
