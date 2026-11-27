#!/bin/bash
# ODYS post-seal shadow processing of one COMPLETED Factory campaign (path A: fresh-episode post-seal shadow replay).
#
# WHICH CHECKOUT. Run it from a clean checkout of the INTEGRATED CHAIN's frozen commit (the freeze-3 lineage: freeze-3
# b9caef1e, or the operator-frozen descendant that carries this version of the script), and pass that commit's sha as
# <FROZEN_SHA>. Never run it from freeze-2 (047296f3, ~/odys-wt/freeze-2): freeze-2's evidence_pack exports only the 15 s
# view and its pipeline has no 5 s binding or DECISION-EVAL-SEQ-5S-1. The integrated chain exports both sealed views
# (brain/<ep>.brainview.json and, when the dataset record names an ARCHIVED 5 s plane, brain/<ep>.brainview-5s.json), and
# run-seq binds an authenticated 5 s view and evaluates it with odys.decision-sequence-eval.5s.v1.
#
# Run it AFTER the Factory campaign has finished and released its writer lock. It never touches Kubernetes, never runs
# a Factory command, never writes to the store (ODYS_FACTORY_STORE, default ~/factory-store), and never calls an
# executor. It:
#   1. refuses unless this checkout is exactly the frozen ODYS source commit and the tree is clean;
#   2. refuses unless the store's WRITER.lock exists (it is never created here) and is not held (a campaign is running);
#   3. refuses unless the campaign record is COMPLETE, and refuses an existing <out-root>/<campaign_id> (write-once);
#   4. exports the campaign's VALID_EPISODE + CLEAN episodes (outcome-blind) into a write-once evidence pack;
#   5. runs pipeline.py run-seq over the pack: bound model scores, causal Brain investigation with reassessments,
#      governance (NoExecutor), and the independent sequence evaluation (v1 on the 15 s view, 5S-1 on a bound 5 s view);
#   6. evaluates the sequences again with DECISION-EVAL-SEQ-2 into $OUT/eval-seq2 (retrospective; frozen records kept);
#   7. evaluates them once more with DECISION-EVAL-SEQ-2.2 into $OUT/eval-seq2-2 (seq2_2_step.sh: sha256 pins checked
#      fail-closed; its own write-once dir; $OUT/run and $OUT/eval-seq2 are never rewritten);
#   8. on exit (success or failure), writes the Q1/Q2 episode-science record of every campaign episode, VALID or INVALID,
#      into $OUT/episode-science (episode_science_step.py; read-only store view; MISSING on failure, exit status unchanged);
#   9. prints the summary paths that exist. The records are REPLAY of fresh seeds, requested as BLIND_CANDIDATE (recorded
#      as blinding_requested; the evaluator's own label, NON_BLIND for REPLAY, stays authoritative): blind only if an
#      operator review confirms the frozen commit predates the GO and nothing was tuned after it. They are never LIVE.
#
#   apps/odys-demo/post_episode.sh <FROZEN_SHA> <store>/factory/<UTC>/campaign/CAMPAIGN.json <out-root>
set -euo pipefail
FROZEN=${1:?frozen ODYS source sha}
CAMPAIGN=${2:?CAMPAIGN.json of the completed campaign}
ROOT=${3:?output root outside the repository, e.g. ~/odys-work/live-shadow}
STORE=${ODYS_FACTORY_STORE:-$HOME/factory-store}
REPO=$(cd "$(dirname "$0")/../.." && pwd)
HEAD=$(git -C "$REPO" rev-parse HEAD)
if [ "$HEAD" != "$FROZEN" ]; then echo "refused: checkout is $HEAD, not the frozen source $FROZEN"; exit 2; fi
if [ -n "$(git -C "$REPO" status --porcelain --untracked-files=no)" ]; then echo "refused: tracked files differ from $FROZEN"; exit 2; fi
if [ ! -f "$STORE/WRITER.lock" ]; then echo "refused: no Factory writer lock file $STORE/WRITER.lock (not a Factory store?)"; exit 2; fi
if ! flock -n "$STORE/WRITER.lock" true; then echo "refused: the Factory writer lock is held (a campaign is running)"; exit 2; fi
CID=$(python3 -I -c 'import json,sys; c=json.load(open(sys.argv[1])); print(c["campaign_id"] if c.get("status")=="COMPLETE" else "")' "$CAMPAIGN")
if [ -z "$CID" ]; then echo "refused: $CAMPAIGN is not COMPLETE"; exit 2; fi
OUT="$ROOT/$CID"
mkdir -p "$ROOT"
if [ -e "$OUT" ]; then echo "refused: $OUT exists (write-once)"; exit 2; fi
cd "$REPO"
# Q1/Q2 episode-science record for EVERY episode of the campaign (VALID or INVALID): an EXIT trap set before the VALID+CLEAN
# export filter, so it runs after the evaluators when they succeed and still runs when anything below fails. It reads the
# store through a scoped read-only view, never writes into it, records Q1/Q2 MISSING on any failure and never changes this
# script's exit status. Summary: $OUT/episode-science/EPISODE-SCIENCE-STEP.json (its sha256 is printed).
science() {
  python3 -I -B apps/odys-demo/episode_science_step.py --store "$STORE" --campaign "$CAMPAIGN" --out "$OUT/episode-science" \
    --post-seal-root "$OUT/eval-seq2" --post-seal-root "$OUT/run" 2>&1 | tee "$ROOT/$CID.science.log" || true
}
trap science EXIT
python3 -I -B apps/odys-demo/evidence_pack.py build --store "$STORE" --campaign "$CAMPAIGN" --out "$OUT/evidence" 2>&1 | tee "$ROOT/$CID.pack.log"
python3 -I -B apps/odys-demo/pipeline.py run-seq --evidence "$OUT/evidence" --out "$OUT/run" --blinding BLIND_CANDIDATE 2>&1 | tee "$ROOT/$CID.run.log"
# DECISION-EVAL-SEQ-2 (product evaluator, preregistered; the frozen v1/5S-1 records above are kept unchanged beside it).
# Post-seal data is REPLAY, so the mode is retrospective and the label NON_BLIND unless every SEQ-2 blinding condition holds.
python3 -I -B ops/factory/v2/decision_eval_seq2.py run --brain-run "$OUT/run" --pack "$OUT/evidence" --governance-root "$OUT/run" \
  --scores-root "$OUT/run" --out "$OUT/eval-seq2" --mode retrospective 2>&1 | tee "$ROOT/$CID.seq2.log"
# DECISION-EVAL-SEQ-2.2 (additional versioned step; adoption record docs/odys-integration/DECISION-EVAL-SEQ-2.2-ADOPTION.md).
bash apps/odys-demo/seq2_2_step.sh "$OUT/run" "$OUT/evidence" "$OUT/eval-seq2" "$OUT/eval-seq2-2" 2>&1 | tee "$ROOT/$CID.seq2-2.log"
echo "Brain plane:     $OUT/run/SUMMARY.brain.json"
echo "Evaluator plane: $OUT/run/evaluator/SUMMARY.json"
n=0
for s in SEQUENCE-SUMMARY.json SEQUENCE-SUMMARY.5s.json; do
  if [ -f "$OUT/run/evaluator/$s" ]; then echo "Sequence eval:   $OUT/run/evaluator/$s"; n=$((n + 1)); fi
done
[ "$n" -gt 0 ] || echo "Sequence eval:   none written (see $OUT/run/evaluator/SUMMARY.json: evaluation)"
echo "SEQ-2 eval:       $OUT/eval-seq2"
echo "SEQ-2.2 eval:     $OUT/eval-seq2-2"
echo "Frozen source:   $FROZEN    data_state REPLAY (post-seal); blinding_requested BLIND_CANDIDATE, evaluator label authoritative"
