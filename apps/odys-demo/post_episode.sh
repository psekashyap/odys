#!/bin/bash
# ODYS post-seal shadow processing of one COMPLETED Factory campaign (path A: fresh-episode post-seal shadow replay).
#
# WHICH CHECKOUT. Run it from a clean checkout of the INTEGRATED CHAIN's frozen commit (the freeze-3 lineage: freeze-3
# b9caef1e, or the operator-frozen descendant that carries this version of the script), and pass that commit's sha as
# <FROZEN_SHA>. The evidence pack exports both sealed views (brain/<ep>.brainview.json and, when the dataset record names
# an ARCHIVED 5 s plane, brain/<ep>.brainview-5s.json); the evaluator binds each sequence to the sealed view it names.
#
# Run it AFTER the Factory campaign has finished and released its writer lock. It never touches Kubernetes, never runs
# a Factory command, never writes to the store (ODYS_FACTORY_STORE, default ~/factory-store), and never calls an
# executor. It:
#   1. refuses unless this checkout is exactly the frozen ODYS source commit and the tree is clean;
#   2. refuses unless the store's WRITER.lock exists (it is never created here) and is not held (a campaign is running);
#   3. refuses unless the campaign record is COMPLETE, and refuses an existing <out-root>/<campaign_id> (write-once);
#   4. exports the campaign's VALID_EPISODE + CLEAN episodes (outcome-blind) into a write-once evidence pack;
#   5. runs pipeline.py run-seq over the pack: bound model scores, causal Brain investigation with reassessments,
#      governance (NoExecutor), and the evaluator (ops/factory/v2/decision_eval.py): $OUT/run/<ep>/SCORECARD.json per
#      episode and $OUT/run/CAMPAIGN-SCORECARD.json;
#   6. on exit (success or failure), writes the Q1/Q2 episode-science record of every campaign episode, VALID or INVALID,
#      into $OUT/episode-science (episode_science_step.py; read-only store view; MISSING on failure, exit status unchanged);
#   7. prints the summary paths that exist. The records are REPLAY of fresh seeds, requested as BLIND_CANDIDATE (recorded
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
    --post-seal-root "$OUT/run" 2>&1 | tee "$ROOT/$CID.science.log" || true
}
trap science EXIT
python3 -I -B apps/odys-demo/evidence_pack.py build --store "$STORE" --campaign "$CAMPAIGN" --out "$OUT/evidence" 2>&1 | tee "$ROOT/$CID.pack.log"
python3 -I -B apps/odys-demo/pipeline.py run-seq --evidence "$OUT/evidence" --out "$OUT/run" --blinding BLIND_CANDIDATE 2>&1 | tee "$ROOT/$CID.run.log"
echo "Brain plane:     $OUT/run/SUMMARY.brain.json"
echo "Evaluator plane: $OUT/run/evaluator/SUMMARY.json"
if [ -f "$OUT/run/CAMPAIGN-SCORECARD.json" ]; then echo "Scorecards:      $OUT/run/CAMPAIGN-SCORECARD.json"
else echo "Scorecards:      none written (see $OUT/run/evaluator/SUMMARY.json: evaluation)"; fi
echo "Frozen source:   $FROZEN    data_state REPLAY (post-seal); blinding_requested BLIND_CANDIDATE, evaluator label authoritative"
