#!/bin/bash
# ODYS history integration (revision 3). Run only after the live campaign has ended.
#
# Works only inside a NEW third clone. It never writes to, fetches into or adds a worktree to either source repository,
# never pushes (push URLs are disabled and a pre-push hook in the clone refuses) and never commits.
#
#   integrate.sh <directory> check     clone if needed; ancestry, inventory, ownership plan, conflict dry run, pin drift,
#                                      then the pin-file, frozen-module and catalog checks on the PLANNED tree
#   integrate.sh <directory> merge     after a clean check: `git merge --no-ff --no-commit` on a new branch, left staged
#   integrate.sh <directory> resolve   apply the ownership plan to the staged merge: one parent's bytes per rule
#   integrate.sh <directory> verify    the staged result: nothing unresolved, ownership audit, arena, pins, catalog.
#                                      The gate for the commit
#   integrate.sh <directory> bundle    one bundle of every ref as an offline copy (optional; checks disk first)
#   integrate.sh <directory> audit-commit <commit>
#                                      a COMMITTED merge: its parents are exactly the two tips, its tree is the one
#                                      `verify` recorded (when it recorded one) and passes every check of `verify`.
#                                      Only reads the clone; its reports go to $AUDIT_OUT
#                                      (default <directory>/reports/audit-commit-<commit>)
#
# Exit: 0 the mode fully succeeded | 4 INCOMPLETE: more work is required, NOT a success | 2 REFUSED
#
# Every path of the result is one parent's bytes, chosen by a rule in $OWNERSHIP, or is listed in $CONTENT_MERGED and
# reviewed by hand (merge_audit.py, the only parser of both files). A pin whose target changed under it is drift and
# refuses unless it is accepted: a document in $ACCEPTED_DRIFT, an enforcing holder with its reason in
# $ACCEPTED_ENFORCING (pin_census.py).
set -euo pipefail
ODYS_SRC=${ODYS_SRC:-$HOME/odys-integration}
FACTORY_SRC=${FACTORY_SRC:-$HOME/odys}
ODYS_TIP=${ODYS_TIP:-f778a42ec208921d29cb7899e57276c38792ea11}
FACTORY_TIP=${FACTORY_TIP:-2f86e503a2bee7c7ddebc76ce2f74f1cd0d6c8aa}
EXPECTED_BASE=${EXPECTED_BASE:-cae7bcb0cd942c3526cebb87eb8e65ea604a50e4}   # inferred from reflogs; verified below
RELEASE_REV=${RELEASE_REV:-3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53}
BRANCH=${BRANCH:-integration/odys-2026-11}
HERE=$(cd "$(dirname "$0")" && pwd)
PIN_CENSUS=${PIN_CENSUS:-$HERE/pin_census.py}
MERGE_AUDIT=${MERGE_AUDIT:-$HERE/merge_audit.py}
OWNERSHIP=${OWNERSHIP:-$HERE/ownership.rules}
CONTENT_MERGED=${CONTENT_MERGED:-$HERE/content-merged.txt}
ACCEPTED_DRIFT=${ACCEPTED_DRIFT:-$HERE/accepted-drift.txt}   # reviewed DOCUMENTS whose quoted hashes the merge makes stale
ACCEPTED_ENFORCING=${ACCEPTED_ENFORCING:-$HERE/accepted-enforcing.txt}   # enforcing holders with a broken pin, each with its reason
CHECK_PATHS=${CHECK_PATHS:-ops contracts apps/odys-demo}   # all that the file checks need on disk: no full checkout
HOLD_FILES=${HOLD_FILES:-$HOME/odys-work/completion/LIVE-HOLD:$HOME/factory-store/STOP}   # tools/odys-hold protocol
WORK=${1:?usage: integrate.sh <directory> check|merge|resolve|verify|bundle|audit-commit <commit>}
MODE=${2:?usage: integrate.sh <directory> check|merge|resolve|verify|bundle|audit-commit <commit>}
ANY='git -c uploadpack.allowAnySHA1InWant=true upload-pack'   # a detached worktree HEAD is not an advertised ref
refuse() { echo "REFUSED: $*" >&2; exit 2; }
incomplete() { echo "INCOMPLETE, NOT A SUCCESS: $*" >&2; exit 4; }

case "$MODE" in
  check | merge | resolve | verify | bundle) ;;
  audit-commit) [ -n "${3:-}" ] || refuse "usage: integrate.sh <directory> audit-commit <commit>" ;;
  *) refuse "mode must be check, merge, resolve, verify, bundle or audit-commit" ;;
esac
for t in git python3 sha256sum pgrep df du awk comm sort tar head tail tr realpath; do command -v "$t" >/dev/null || refuse "required tool missing: $t"; done
[ "${ODYS_CAMPAIGN_ENDED:-}" = "I-CONFIRM-THE-LIVE-CAMPAIGN-HAS-ENDED" ] ||
  refuse "export ODYS_CAMPAIGN_ENDED=I-CONFIRM-THE-LIVE-CAMPAIGN-HAS-ENDED (the operator's own statement)"
pgrep -f 'live_campaign\.py|live_scenario\.sh|post_episode\.sh|cli\.py factory' >/dev/null && prc=0 || prc=$?
case "$prc" in
  1) ;;   # pgrep: no process matched
  0) refuse "a campaign, launch or post-seal process is running" ;;
  *) refuse "pgrep failed (rc $prc): cannot tell whether a campaign, launch or post-seal process is running" ;;
esac
held=$(IFS=:; for f in $HOLD_FILES; do if [ -n "$f" ] && [ -e "$f" ]; then echo "$f"; fi; done)
[ -z "$held" ] || refuse "a host hold file is present: $held"
real() { realpath -m -- "$1"; }
# every tool and list by its real path: some checks run after a `cd`, where a relative name would be another file or none
for v in PIN_CENSUS MERGE_AUDIT OWNERSHIP CONTENT_MERGED ACCEPTED_DRIFT ACCEPTED_ENFORCING; do
  [ -f "${!v}" ] || refuse "required file not found: ${!v}"
  printf -v "$v" '%s' "$(real "${!v}")"
done
W=$(real "$WORK")
H=$(cd "$HOME" && pwd -P)
outside_sources() {   # outside_sources <real path>: refuse a place this script writes to inside a source repository or the store
  local p=$1 s S c sc
  for s in "$ODYS_SRC" "$FACTORY_SRC" "$H/factory-store" "$H/odys-work/live-shadow"; do
    [ -e "$s" ] || continue
    S=$(cd "$s" && pwd -P)
    case "$p/" in "$S"/*) refuse "$p lies inside $S" ;; esac
  done
  # a linked worktree of a source repository is that repository too: it shares the source's git directory
  while [ ! -d "$p" ]; do p=$(dirname "$p"); done
  if c=$(git -C "$p" rev-parse --path-format=absolute --git-common-dir 2>/dev/null); then
    for s in "$ODYS_SRC" "$FACTORY_SRC"; do
      sc=$(git -C "$s" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || continue
      [ "$(real "$c")" != "$(real "$sc")" ] || refuse "$1 lies inside a worktree of the source repository $s"
    done
  fi
}
outside_sources "$W"

# ---- disk: this work must never take space the Factory needs, and never live in RAM
reserve_gib() {   # the Factory host gate's own floor (safety_policy.py: min(50, max(12, 25 % of the disk))), plus 1 GiB
  if [ -n "${ODYS_DISK_RESERVE_GIB:-}" ]; then echo "$ODYS_DISK_RESERVE_GIB"; return; fi
  df -Pk "$1" | awk 'NR==2 { f = int(0.25 * $2 / 1048576 + 0.5); if (f < 12) f = 12; if (f > 50) f = 50; print f + 1 }'
}
space() {   # space <existing path> <KiB needed> <what for>
  local fs free reserve
  fs=$(df -PT "$1" | awk 'NR==2 {print $2}')
  case "$fs" in tmpfs | ramfs | devtmpfs) refuse "$1 is on $fs (RAM-backed): choose a disk-backed directory" ;; esac
  free=$(df -Pk "$1" | awk 'NR==2 {print $4}')
  reserve=$(reserve_gib "$1")
  [ $((free - $2)) -ge $((reserve * 1048576)) ] ||
    refuse "not enough disk for $3: about $(($2 / 1024)) MiB needed, $((free / 1024)) MiB free, and $reserve GiB must remain free"
  echo "disk: $3 needs about $(($2 / 1024)) MiB; $((free / 1024)) MiB free; $reserve GiB must remain free" >&2
}
git_kb() { du -sk "$(git -C "$1" rev-parse --path-format=absolute --git-common-dir)" | cut -f1; }

if [ ! -e "$W" ]; then
  [ "$MODE" = check ] || refuse "$W does not exist: run check first"
  [ -d "$(dirname "$W")" ] || refuse "$(dirname "$W") does not exist"
  space "$(dirname "$W")" $(($(git_kb "$ODYS_SRC") + $(git_kb "$FACTORY_SRC"))) "the clone (both object stores, upper bound)"
  mkdir -p "$W/reports"
  git clone --quiet --no-local --no-checkout "$ODYS_SRC" "$W/repo"
  git -C "$W/repo" remote rename origin odys-src
  git -C "$W/repo" remote add factory-src "$FACTORY_SRC"
  git -C "$W/repo" fetch --quiet --no-tags factory-src '+refs/heads/*:refs/remotes/factory-src/*' '+refs/tags/*:refs/factory-tags/*'
  for r in odys-src factory-src; do git -C "$W/repo" remote set-url --push "$r" DISABLED-NO-PUSH-TO-A-SOURCE-REPOSITORY; done
  printf '%s\n' '#!/bin/sh' 'echo "REFUSED: pushing from the integration clone needs explicit operator approval" >&2' 'exit 1' \
    > "$W/repo/.git/hooks/pre-push"
  chmod +x "$W/repo/.git/hooks/pre-push"
  if ! git -C "$W/repo" config user.name >/dev/null; then   # the author of the preservation tags: the source repository's own
    n=$(git -C "$ODYS_SRC" config user.name || true)
    e=$(git -C "$ODYS_SRC" config user.email || true)
    if [ -z "$n" ] || [ -z "$e" ]; then refuse "no git identity: set user.name and user.email"; fi
    git -C "$W/repo" config user.name "$n"
    git -C "$W/repo" config user.email "$e"
  fi
  touch "$W/.odys-integration-clone"          # written last: an interrupted clone is never mistaken for a finished one
fi
[ -f "$W/.odys-integration-clone" ] || refuse "$W exists and was not completed by this script"
G() { git -C "$W/repo" "$@"; }
R="$W/reports"
M="$W/merge"
tree_kb() { G ls-tree -r -l "$1" | awk '{ if ($4 ~ /^[0-9]+$/) s += $4 } END { print int(s / 1024) + 1 }'; }

if [ "$MODE" = audit-commit ]; then
  export GIT_OPTIONAL_LOCKS=0   # this mode only reads the clone: no fetch, no tag, no index refresh
else
  G cat-file -e "$ODYS_TIP^{commit}" 2>/dev/null || G fetch --quiet --no-tags --upload-pack "$ANY" odys-src "$ODYS_TIP"
  G cat-file -e "$FACTORY_TIP^{commit}" 2>/dev/null || G fetch --quiet --no-tags --upload-pack "$ANY" factory-src "$FACTORY_TIP"
fi
G cat-file -e "$ODYS_TIP^{commit}" || refuse "commit $ODYS_TIP is not available"
G cat-file -e "$FACTORY_TIP^{commit}" || refuse "commit $FACTORY_TIP is not available"
if [ "$MODE" != audit-commit ]; then
  for pair in "odys-campaign-freeze:$ODYS_TIP" "factory-control-plane:$FACTORY_TIP"; do
    name="preserve/${pair%%:*}-$(printf '%s' "${pair##*:}" | cut -c1-8)"
    G rev-parse -q --verify "refs/tags/$name" >/dev/null || G tag -a "$name" -m "preserved source of the 3f5b8d5f campaign" "${pair##*:}"
    [ "$(G rev-parse "$name^{commit}")" = "${pair##*:}" ] || refuse "tag $name does not point at ${pair##*:}"
  done
fi

if [ "$MODE" = bundle ]; then
  [ ! -e "$W/all-refs.bundle" ] || refuse "$W/all-refs.bundle exists"
  space "$W" "$(du -sk "$W/repo/.git" | cut -f1)" "the bundle"
  G bundle create "$W/all-refs.bundle" --all
  G bundle verify "$W/all-refs.bundle" >/dev/null 2>&1 || refuse "the bundle does not verify: delete it and investigate"
  sha256sum "$W/all-refs.bundle" > "$W/all-refs.bundle.sha256"
  echo "BUNDLE WRITTEN AND VERIFIED: $W/all-refs.bundle"
  exit 0
fi

file_checks() {   # file_checks <directory holding the tree>: 0 only when all three pass
  local d=$1 bad=0
  (cd "$d" && sha256sum --quiet --strict -c apps/odys-demo/seq2_2_pins.sha256) > "$R/seq2_2_pins.txt" 2>&1 || bad=1
  (cd "$d" && python3 -I -B -c 'import sys; sys.path.insert(0, "ops/factory"); import v2.decision_eval_seq2') > "$R/frozen-modules.txt" 2>&1 || bad=1
  (cd "$d" && python3 -I -B -c 'import sys; sys.path.insert(0, "ops/factory"); from v2 import catalog
w = catalog.validate(sys.argv[1]); print(w); sys.exit(1 if w else 0)' "$RELEASE_REV") > "$R/catalog-validate.txt" 2>&1 || bad=1
  return "$bad"
}

BASES=$(G merge-base --all "$ODYS_TIP" "$FACTORY_TIP" || true)
[ -n "$BASES" ] || refuse "no merge base: the histories are unrelated. Do NOT use --allow-unrelated-histories; re-plan"
[ "$(printf '%s\n' "$BASES" | wc -l)" -eq 1 ] || refuse "more than one merge base: $BASES"
[ "$BASES" = "$EXPECTED_BASE" ] || refuse "merge base is $BASES, expected $EXPECTED_BASE. Review it, then re-run with EXPECTED_BASE=$BASES"
audit_args=(--base "$BASES" --odys "$ODYS_TIP" --factory "$FACTORY_TIP" --rules "$OWNERSHIP" --content-merged "$CONTENT_MERGED")

staged_merge() {   # the staged merge must be exactly ODYS_TIP + FACTORY_TIP, uncommitted
  [ -d "$M" ] || refuse "no staged merge at $M"
  [ "$(git -C "$M" rev-parse HEAD)" = "$ODYS_TIP" ] || refuse "HEAD of $M is not $ODYS_TIP (the merge must still be uncommitted)"
  [ "$(git -C "$M" rev-parse -q --verify MERGE_HEAD || true)" = "$FACTORY_TIP" ] || refuse "MERGE_HEAD of $M is not $FACTORY_TIP"
}

if [ "$MODE" = resolve ]; then
  staged_merge
  [ -s "$R/ownership-plan.json" ] || refuse "no ownership plan in $R: run check first"
  git -C "$M" diff --name-only --diff-filter=U -z > "$R/unmerged.z"
  python3 -I -B "$MERGE_AUDIT" lists "$R/ownership-plan.json" --unmerged-z "$R/unmerged.z" --out-prefix "$R/resolve" > "$R/resolve-counts.json"
  export GIT_LITERAL_PATHSPECS=1
  if [ -s "$R/resolve.remove.z" ]; then
    git -C "$M" rm -q -f --ignore-unmatch --pathspec-from-file="$R/resolve.remove.z" --pathspec-file-nul
  fi
  if [ -s "$R/resolve.take-odys.z" ]; then
    git -C "$M" checkout "$ODYS_TIP" --pathspec-from-file="$R/resolve.take-odys.z" --pathspec-file-nul
  fi
  if [ -s "$R/resolve.take-factory.z" ]; then
    git -C "$M" checkout "$FACTORY_TIP" --pathspec-from-file="$R/resolve.take-factory.z" --pathspec-file-nul
  fi
  git -C "$M" diff --name-only --diff-filter=U > "$R/unresolved.txt"
  echo "applied the ownership plan: $(cat "$R/resolve-counts.json")"
  if [ -s "$R/unresolved.txt" ]; then
    cat "$R/unresolved.txt"
    incomplete "$(wc -l < "$R/unresolved.txt") path(s) listed for a merge by content are still unresolved. Merge them by hand, stage them, then run: integrate.sh $WORK verify"
  fi
  echo "RESOLVED BY RULE (staged, not committed). Now run: integrate.sh $WORK verify"
  exit 0
fi

result_checks() {   # result_checks <tree> <report prefix> <directory holding that tree's files>: every check of a RESULT tree
  local t=$1 pre=$2 d=$3 p marks rc
  : > "$R/$pre-content-merged.z"   # never a list left by an earlier run
  python3 -I -B "$MERGE_AUDIT" audit "$W/repo" "${audit_args[@]}" --result "$t" --listed-z-out "$R/$pre-content-merged.z" \
    > "$R/$pre-ownership-audit.json" || note "the ownership audit failed: $R/$pre-ownership-audit.json"
  # Conflict markers, in exactly the paths the audit let through as merged by content (its own parse of the listing, never
  # a second one), in the lines the result adds to the ODYS tip. `git diff --check` exits 2 on a hit: every status is read.
  while IFS= read -r -d '' p; do
    if marks=$(LC_ALL=C GIT_LITERAL_PATHSPECS=1 G diff --no-ext-diff --no-textconv --check "$ODYS_TIP" "$t" -- "$p" 2>&1); then rc=0; else rc=$?; fi
    case "$marks" in *"leftover conflict marker"*) note "conflict markers remain in $p: $(printf '%s\n' "$marks" | grep -c 'leftover conflict marker') line(s)" ;; esac
    case "$rc" in 0 | 2) ;; *) note "git diff --check failed for $p (rc $rc): $marks" ;; esac
  done < "$R/$pre-content-merged.z"
  if G rev-parse -q --verify "$FACTORY_TIP:arena" >/dev/null; then
    [ "$(G rev-parse "$t:arena" 2>/dev/null || echo none)" = "$(G rev-parse "$FACTORY_TIP:arena")" ] || note "arena is not the Factory tip's tree"
  fi
  python3 -I -B "$PIN_CENSUS" drift "$W/repo" --parent "$ODYS_TIP" --parent "$FACTORY_TIP" --result "$t" --accepted "$ACCEPTED_DRIFT" \
    --accepted-enforcing "$ACCEPTED_ENFORCING" > "$R/$pre-pin-drift.json" || note "pin drift: $R/$pre-pin-drift.json"
  file_checks "$d" || note "a pin-file, frozen-module or catalog check failed: see $R"
}

if [ "$MODE" = verify ]; then
  staged_merge
  bad=0
  note() { echo "VERIFY FAILED: $*" >&2; bad=1; }
  unmerged=$(git -C "$M" ls-files -u) || refuse "git ls-files -u failed in $M: the staged merge cannot be read"
  [ -z "$unmerged" ] || note "unmerged paths remain"
  unstaged=$(git -C "$M" diff --name-only) || refuse "git diff failed in $M: the staged merge cannot be read"
  [ -z "$unstaged" ] || note "the working tree differs from the index: stage every resolution"
  T=$(git -C "$M" write-tree 2>/dev/null) || { note "the index cannot be written as a tree"; T=; }
  [ -z "$T" ] || result_checks "$T" verify "$M"
  [ "$bad" -eq 0 ] || refuse "the staged merge is NOT verified. Do not commit"
  echo "$T" > "$R/verified-tree.txt"
  echo "VERIFIED tree $T. The merge may now be committed in $M. Nothing was committed or pushed."
  exit 0
fi

if [ "$MODE" = audit-commit ]; then
  C=$(G rev-parse -q --verify "$3^{commit}") || refuse "$3 is not a commit of $W/repo"
  T=$(G rev-parse "$C^{tree}")
  VERIFIED=$W/reports/verified-tree.txt
  R=$(real "${AUDIT_OUT:-$R/audit-commit-$C}")
  outside_sources "$R"
  mkdir -p "$R"
  bad=0
  note() { echo "AUDIT FAILED: $*" >&2; bad=1; }
  have=$(G rev-list --parents -n1 "$C" | cut -d' ' -f2- -s | tr ' ' '\n' | sort | tr '\n' ' ')
  want=$(G rev-parse "$ODYS_TIP^{commit}" "$FACTORY_TIP^{commit}" | sort | tr '\n' ' ')
  [ "$have" = "$want" ] || note "the parents of $C are not exactly the two tips $ODYS_TIP and $FACTORY_TIP: ${have:-none}"
  if [ -s "$VERIFIED" ]; then
    [ "$(cat "$VERIFIED")" = "$T" ] || note "the tree of $C is $T, but verify recorded $(cat "$VERIFIED") in $VERIFIED"
  else
    echo "no tree recorded by verify in $VERIFIED: the commit is judged by the checks alone" >&2
  fi
  for p in $CHECK_PATHS; do G cat-file -e "$T:$p" 2>/dev/null || refuse "the tree of $C has no $p (CHECK_PATHS)"; done
  # shellcheck disable=SC2086
  space "$R" "$(G ls-tree -r -l "$T" -- $CHECK_PATHS | awk '{ if ($4 ~ /^[0-9]+$/) s += $4 } END { print int(s / 1024) + 1 }')" "the files of the check paths"
  D=$(mktemp -d "$R/tree.XXXXXX")
  trap 'rm -rf -- "${D:?}"' EXIT
  # shellcheck disable=SC2086
  G archive "$T" $CHECK_PATHS | tar -x -C "$D"
  result_checks "$T" commit "$D"
  [ "$bad" -eq 0 ] || refuse "commit $C is NOT a verified integration merge: see $R"
  echo "COMMIT AUDITED: $C (tree $T) has exactly the two tips as parents and passes the ownership audit, the arena, pin-drift and file checks. Reports: $R. Nothing else was written."
  exit 0
fi

# ---- check (also the first half of merge)
G rev-list --left-right --count "$ODYS_TIP...$FACTORY_TIP" > "$R/ahead-behind.txt"
G diff --no-renames --name-only "$BASES" "$ODYS_TIP" | sort > "$R/changed-odys.txt"
G diff --no-renames --name-only "$BASES" "$FACTORY_TIP" | sort > "$R/changed-factory.txt"
comm -12 "$R/changed-odys.txt" "$R/changed-factory.txt" > "$R/changed-both.txt"
PUB=$({ git -C "$ODYS_SRC" for-each-ref --format='%(objectname)' refs/remotes/origin
        git -C "$FACTORY_SRC" for-each-ref --format='%(objectname)' refs/remotes/origin; } | sort -u)
# shellcheck disable=SC2086
G rev-list --ignore-missing "$ODYS_TIP" "$FACTORY_TIP" --not $PUB > "$R/unpublished-commits.txt"

set +e   # -z: git quotes a name with a non-ASCII byte otherwise, and a quoted name equals no path of any listing
G merge-tree --write-tree --name-only --no-messages -z "$ODYS_TIP" "$FACTORY_TIP" > "$R/merge-tree.z"
rc=$?
set -e
[ "$rc" -le 1 ] || refuse "git merge-tree failed (rc $rc; Git 2.38 or newer is required)"
TREE=$(head -z -n1 "$R/merge-tree.z" | tr -d '\0')
G cat-file -e "$TREE^{tree}" || refuse "git merge-tree did not return a tree"
tail -z -n +2 "$R/merge-tree.z" > "$R/conflicts.z"                 # compared in merge_audit.py; conflicts.txt is for the reader
tr '\0' '\n' < "$R/conflicts.z" | sort -u > "$R/conflicts.txt"
if [ "$rc" -eq 1 ] && [ ! -s "$R/conflicts.z" ]; then refuse "git merge-tree reported conflicts but listed none"; fi

PROBLEMS=0
TODO=0
: > "$R/manual-conflicts.txt"   # never a list left by an earlier run
set +e
python3 -I -B "$MERGE_AUDIT" plan "$W/repo" "${audit_args[@]}" --merged-tree "$TREE" --index-info-out "$R/plan.index-info" \
  --conflicts-z "$R/conflicts.z" --manual-conflicts-out "$R/manual-conflicts.txt" > "$R/ownership-plan.json"
prc=$?
set -e
[ "$prc" -le 1 ] || refuse "merge_audit.py refused the rules or the content-merged listing, or failed (rc $prc)"
if [ "$prc" -eq 1 ]; then
  echo "paths changed on both sides with NO ownership rule (add a rule to $OWNERSHIP or list them in $CONTENT_MERGED):"
  python3 -I -c 'import json,sys; print("\n".join("  " + p for p in json.load(open(sys.argv[1]))["unruled"]))' "$R/ownership-plan.json"
  PROBLEMS=1
fi

# the PLANNED tree: git's textual merge with every ruled path replaced by its owner's entry. No worktree is touched.
rm -f "$W/plan.index"
GIT_INDEX_FILE="$W/plan.index" G read-tree "$TREE"
GIT_INDEX_FILE="$W/plan.index" G update-index -z --index-info < "$R/plan.index-info"
PLANNED=$(GIT_INDEX_FILE="$W/plan.index" G write-tree)
rm -f "$W/plan.index"
echo "$PLANNED" > "$R/planned-tree.txt"

if [ -s "$R/manual-conflicts.txt" ]; then echo "$(wc -l < "$R/manual-conflicts.txt") conflicted path(s) are listed for a merge by content (by hand)"; TODO=1; fi

set +e
python3 -I -B "$PIN_CENSUS" drift "$W/repo" --parent "$ODYS_TIP" --parent "$FACTORY_TIP" --result "$TREE" > "$R/pin-drift-textual-merge.json" 2>/dev/null
python3 -I -B "$PIN_CENSUS" drift "$W/repo" --parent "$ODYS_TIP" --parent "$FACTORY_TIP" --result "$PLANNED" --accepted "$ACCEPTED_DRIFT" \
  --accepted-enforcing "$ACCEPTED_ENFORCING" --pending "$R/manual-conflicts.txt" > "$R/pin-drift.json"
drc=$?
set -e
case "$drc" in
  0) ;;
  3) echo "pin drift only on paths still to be merged by hand: $R/pin-drift.json"; TODO=1 ;;
  1) echo "PIN DRIFT introduced by the merge, or live in one parent and broken in the result, on the planned tree; not accepted: $R/pin-drift.json"; PROBLEMS=1 ;;
  *) refuse "pin_census.py refused an acceptance list or failed (rc $drc)" ;;
esac
if G rev-parse -q --verify "$FACTORY_TIP:arena" >/dev/null &&
  [ "$(G rev-parse "$PLANNED:arena" 2>/dev/null || echo none)" != "$(G rev-parse "$FACTORY_TIP:arena")" ]; then
  echo "the planned arena/ is not the Factory tip's tree: the ownership rules must force it"; PROBLEMS=1
fi
RAN=0
if [ "$PROBLEMS" -eq 0 ] && [ "$TODO" -eq 0 ]; then
  for p in $CHECK_PATHS; do G cat-file -e "$PLANNED:$p" 2>/dev/null || refuse "the planned tree has no $p (CHECK_PATHS)"; done
  D=$(mktemp -d "$W/check.XXXXXX")
  trap 'rm -rf -- "$D"' EXIT
  # shellcheck disable=SC2086
  G archive "$PLANNED" $CHECK_PATHS | tar -x -C "$D"
  if file_checks "$D"; then RAN=1; else echo "a pin-file, frozen-module or catalog check failed on the planned tree: see $R"; PROBLEMS=1; fi
fi
echo "reports: $R  (merge base $BASES, textual merge $TREE, planned tree $PLANNED)"
[ "$PROBLEMS" -eq 0 ] || refuse "integration checks failed; nothing merged"

if [ "$MODE" = check ]; then
  if [ "$TODO" -eq 0 ] && [ "$RAN" -eq 1 ]; then
    echo "CHECK PASSED: every path is decided by a rule and every check is green on the planned tree. Nothing merged."
    exit 0
  fi
  incomplete "a merge by content is required; the pin-file and catalog checks are not final until 'verify' passes on the resolved tree"
fi

# ---- merge: stage, never commit; never call an unfinished merge a success
[ ! -e "$M" ] || refuse "$M exists: a merge is already staged (use resolve, then verify)"
space "$W" $(($(tree_kb "$ODYS_TIP") + $(tree_kb "$FACTORY_TIP"))) "the merge worktree"
G worktree add --quiet -b "$BRANCH" "$M" "$ODYS_TIP"
set +e
git -C "$M" merge --no-ff --no-commit "$FACTORY_TIP" > "$R/merge.log" 2>&1
mrc=$?
set -e
git -C "$M" rev-parse -q --verify MERGE_HEAD >/dev/null ||
  refuse "git merge did not start (rc $mrc): see $R/merge.log. Nothing is staged"
git -C "$M" diff --name-only --diff-filter=U > "$R/unresolved.txt"
if [ "$mrc" -ne 0 ] || [ -s "$R/unresolved.txt" ] || [ -s "$R/plan.index-info" ] || [ "$TODO" -ne 0 ]; then
  incomplete "the merge is staged but NOT resolved and NOT committed (git merge rc $mrc, $(wc -l < "$R/unresolved.txt") unmerged path(s)). Now run: integrate.sh $WORK resolve, then verify"
fi
echo "MERGE STAGED WITH NOTHING TO RESOLVE (not committed). Now run: integrate.sh $WORK verify"
