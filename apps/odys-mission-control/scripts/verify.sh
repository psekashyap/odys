#!/usr/bin/env bash
# ODYS local gate: the checks a reviewer re-runs before accepting a change.
# Never run on the Day 9 factory VM. All outputs go to $ODYS_VERIFY_OUT
# (default: outside the repository).
#
#   scripts/verify.sh            everything, including Playwright in Chromium
#   scripts/verify.sh --no-e2e   skip the browser suite
set -uo pipefail
here="$(cd "$(dirname "$0")/.." && pwd -P)"
repo="$(cd "$here/../.." && pwd -P)" # physical: the "outside the repository" checks compare resolved paths (review F4)
# The output directory is private to this run (scripts/lib/privdir.sh): a
# fresh mktemp directory, or ODYS_VERIFY_OUT when it is absolute, outside the
# repository, and absent or an empty 0700 directory of this uid; it is never
# adopted or repaired. Steps get their sub-directories through the
# environment, never interpolated into a command string.
# shellcheck source=lib/privdir.sh
PRIVDIR_REPO="$repo" . "$here/scripts/lib/privdir.sh"
out="${ODYS_VERIFY_OUT:-}"
private_dir out odys-verify || exit 2
e2e=1
[[ "${1:-}" == "--no-e2e" ]] && e2e=0
summary="$out/SUMMARY.txt"
: >"$summary"
fail=0
incomplete=()

# step runs one check. Exit 0 is PASS. Exit 3 is a genuine SKIP (the check
# could not execute here, e.g. no root for uid separation): it is reported
# with its reason and makes the gate INCOMPLETE, never green. Anything else
# is FAIL.
step() {
  local name="$1"
  shift
  local log="$out/$(echo "$name" | tr ' /' '__').log"
  ODYS_STEP_OUT="$out" "$@" >"$log" 2>&1
  local rc=$?
  if (( rc == 0 )); then
    printf 'PASS  %s\n' "$name" | tee -a "$summary"
  elif (( rc == 3 )); then
    printf 'SKIP  %s   (%s)\n' "$name" "$(grep -m1 '^SKIPPED' "$log" || echo 'not executed')" | tee -a "$summary"
    incomplete+=("$name")
  else
    printf 'FAIL  %s   (log: %s)\n' "$name" "$log" | tee -a "$summary"
    tail -25 "$log" | sed 's/^/      /'
    fail=1
  fi
}

boundary() {
  # every change in the working tree must be inside apps/odys-mission-control/
  local bad
  bad="$(git -C "$repo" status --porcelain --untracked-files=all | awk '{print $NF}' | grep -v '^apps/odys-mission-control/' || true)"
  if [[ -n "$bad" ]]; then echo "changes outside apps/odys-mission-control/:"; echo "$bad"; return 1; fi
  bad="$(git -C "$repo" diff --cached --name-only | grep -v '^apps/odys-mission-control/' || true)"
  if [[ -n "$bad" ]]; then echo "staged outside apps/odys-mission-control/:"; echo "$bad"; return 1; fi
}

ignored_sources() {
  # no source file of the app may be silently dropped by a .gitignore rule
  local list
  list="$(cd "$repo" && find apps/odys-mission-control -type f \
    -not -path '*/node_modules/*' -not -path '*/web/dist/*' -not -path '*/test-results/*' -not -path '*/playwright-report/*' -not -name '*.tsbuildinfo')"
  local hits
  hits="$(cd "$repo" && echo "$list" | git check-ignore --stdin || true)"
  if [[ -n "$hits" ]]; then echo "ignored source files:"; echo "$hits"; return 1; fi
}

forbidden_files() {
  local hits
  hits="$(cd "$here" && find . \( -path ./web/node_modules -o -path ./web/dist \) -prune -o -type f \( -name '*.jsonl' -o -name '*.key' -o -name '*.pem' -o -name '*.crt' -o -name '.env*' -o -name 'kubeconfig*' -o -name '*.tar' -o -name '*.tar.zst' \) -print)"
  if [[ -n "$hits" ]]; then echo "forbidden files:"; echo "$hits"; return 1; fi
  hits="$(cd "$here" && find . \( -path ./web/node_modules -o -path ./web/dist \) -prune -o -type d \( -name evidence -o -name approved -o -name custody -o -name secrets -o -name logs -o -name build \) -print)"
  if [[ -n "$hits" ]]; then echo "forbidden directories:"; echo "$hits"; return 1; fi
  # no compiled binary (ELF), tracked or not, belongs in the application tree
  hits="$(cd "$here" && find . \( -path ./web/node_modules -o -path ./web/dist \) -prune -o -type f -size +3c -print0 |
    xargs -0 -r sh -c 'for f; do [ "$(head -c 4 "$f" | od -An -tx1 | tr -d " \n")" = "7f454c46" ] && echo "$f"; done' sh)"
  if [[ -n "$hits" ]]; then echo "compiled binaries:"; echo "$hits"; return 1; fi
  # an approval signing key never belongs in the repository
  hits="$(cd "$here" && grep -rl --exclude-dir=node_modules --exclude-dir=dist -e '"schema": *"odys.signing-key.v1"' -e '"schema": *"odys.release-signing-key.v1"' . || true)"
  if [[ -n "$hits" ]]; then echo "signing keys:"; echo "$hits"; return 1; fi
}

fences() {
  local f n bad=0
  while IFS= read -r f; do
    n="$(grep -c '^[[:space:]]*```' "$f" || true)"
    if (( n % 2 )); then echo "unbalanced code fences: $f"; bad=1; fi
  done < <(find "$here" -name '*.md' -not -path '*/node_modules/*')
  return $bad
}

gofmt_clean() { local l; l="$(cd "$here" && gofmt -l .)"; [[ -z "$l" ]] || { echo "$l"; return 1; }; }
api_drift() {
  (cd "$here/web" && npx openapi-typescript ../api/openapi.yaml -o "$ODYS_STEP_OUT/schema.gen.ts" >/dev/null) && diff -u "$here/web/src/api/schema.gen.ts" "$ODYS_STEP_OUT/schema.gen.ts"
}
bundle_budget() {
  local js gz
  js="$(ls "$here"/web/dist/assets/index-*.js | head -1)"
  gz="$(gzip -c "$js" | wc -c)"
  echo "initial JS gzip: $gz bytes (budget 358400)"
  (( gz <= 358400 ))
}

step "boundary: only apps/odys-mission-control changed" boundary
step "no source file ignored by .gitignore" ignored_sources
step "no forbidden files or directories" forbidden_files
step "markdown fences balanced" fences
step "gofmt" gofmt_clean
step "go vet" bash -c "cd '$here' && go vet ./..."
step "proposed CI in sync with the gate" bash -c "cd '$here' && go test -count=1 -run TestVerifyGateRunsEveryCheck ./internal"
# the gate builds the PINNED oracle: an inherited ODYS_ORACLE_REV is dropped,
# and the built record must name the pinned revision and tree (review F9)
pinned_oracle_build() {
  env -u ODYS_ORACLE_REV ODYS_ORACLE_DIR="$ODYS_STEP_OUT/oracle" "$here/scripts/build-oracle.sh" || return 1
  local rev tree
  rev="$(sed -n 's/.*"arena_revision": "\([0-9a-f]*\)".*/\1/p' "$ODYS_STEP_OUT/oracle/ORACLE.json")"
  tree="$(sed -n 's/.*"arena_tree": "\([0-9a-f]*\)".*/\1/p' "$ODYS_STEP_OUT/oracle/ORACLE.json")"
  [[ "$rev" == 614ed667c29a4ca94f823b64965d1bf25f6b3009 && "$tree" == 65f45b86ccd30a103d739f1eebad069a5f480c51 ]] ||
    { echo "built oracle is not the pinned source: revision $rev tree $tree"; return 1; }
}
step "pinned oracle build (off-repo scratch)" pinned_oracle_build
oracle_bin="$out/oracle/bin"
step "go test (oracle required)" env -C "$here" ODYS_ORACLE_BIN="$oracle_bin" ODYS_REQUIRE_ORACLE=1 ODYS_PARITY_REPORT="$out/ORACLE-PARITY.json" go test -count=1 ./...
step "fuzz: streaming vs whole-view BrainView verdicts (30 s)" bash -c "cd '$here' && go test -run '^$' -fuzz FuzzArenaStream -fuzztime 30s ./internal/brainplane"
step "go test -race" bash -c "cd '$here' && ODYS_ORACLE_BIN='$oracle_bin' ODYS_REQUIRE_ORACLE=1 go test -race -count=1 ./..."
step "release trust tests (TEST policy, build tag odys_testpolicy)" bash -c "cd '$here' && go test -count=1 -tags odys_testpolicy ./internal/release/... ./internal/trustconfig/... ./internal/brainserve/... ./internal/releasegate/... ./internal/evalserve/... ./internal/evalplane/... ./internal/releasedemo/..."
# real odys-brain-server process, default API limits, every request counted
latency_step() { # the latency scratch is a fresh private subdirectory of this run's output
  local d="$ODYS_STEP_OUT/latency"
  mkdir -m 0700 "$d" || return 1
  (cd "$here" && go run ./testsrc/gen large "$d/data" >/dev/null && go run ./testsrc/gen stress "$d/data" >/dev/null &&
    go run ./testsrc/measure serve-latency "$d" "$d/data/large-v1" "$d/data/stress-v1" >"$ODYS_STEP_OUT/SERVER-LATENCY.json")
}
step "server chunk latency p95 < 50 ms (large, stress)" latency_step
step "OS isolation (uid separation, synthetic fixtures)" env ODYS_VERIFY_OUT="$out" "$here/scripts/isolation-test.sh"
step "isolation cleanup on EXIT/INT/TERM/HUP" env ODYS_VERIFY_OUT="$out" "$here/scripts/isolation-cleanup-test.sh"
step "npm ci (--ignore-scripts)" bash -c "cd '$here/web' && npm ci --ignore-scripts --no-audit --no-fund"
step "typescript" bash -c "cd '$here/web' && npx tsc -b --pretty false"
step "eslint" bash -c "cd '$here/web' && npx eslint . --max-warnings 0"
step "vitest" bash -c "cd '$here/web' && npx vitest run"
step "openapi types in sync" api_drift
step "web build" bash -c "cd '$here/web' && npm run build"
step "bundle budget" bundle_budget
# dev.sh runtime state (H-3): disposable accounts, previous exploit reproduced, refusals, non-root start
step "dev.sh private state (disposable accounts)" env ODYS_VERIFY_OUT="$out" "$here/scripts/dev-state-test.sh"
if (( e2e )); then
  step "playwright (chromium)" env -C "$here/web" ODYS_E2E_OUT="$out/e2e" ODYS_E2E_STATE="$out/e2e-state" npx playwright test
else
  printf 'SKIP  playwright (--no-e2e)\n' | tee -a "$summary"
  incomplete+=("playwright (--no-e2e)")
fi
step "npm audit (production deps)" bash -c "cd '$here/web' && npm audit --omit=dev --audit-level=high"

if (( fail )); then
  echo "security gate: FAIL" | tee -a "$summary"
elif (( ${#incomplete[@]} )); then
  echo "security gate: INCOMPLETE (not executed: $(IFS=';'; echo "${incomplete[*]}"))" | tee -a "$summary"
else
  echo "security gate: PASS (every check executed)" | tee -a "$summary"
fi
echo
echo "summary: $summary"
sha256sum "$summary" | tee "$out/SUMMARY.sha256"
(( fail )) && exit 1
(( ${#incomplete[@]} )) && exit 4
exit 0
