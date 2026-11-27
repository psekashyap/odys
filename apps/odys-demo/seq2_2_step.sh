#!/bin/bash
# DECISION-EVAL-SEQ-2.2 post-seal step (adoption record: docs/odys-integration/DECISION-EVAL-SEQ-2.2-ADOPTION.md).
# An ADDITIONAL step after DECISION-EVAL-SEQ-2 (rule set 2.1): it writes only <out> (its own dir, e.g. $OUT/eval-seq2-2) and
# never reads-for-write, replaces or rewrites the SEQ-2.1 ($OUT/eval-seq2) or v1/5S-1 ($OUT/run) outputs. Fail closed:
#   1. every file in seq2_2_pins.sha256 (the SEQ-2.2 module and the frozen modules it layers on) must match its sha256;
#   2. <out> must not exist (write-once) and must not be or lie inside <brain-run>, <pack> or <seq2-dir>.
#   apps/odys-demo/seq2_2_step.sh <brain-run> <pack> <seq2-dir> <out>
set -euo pipefail
RUN=${1:?brain run dir}; PACK=${2:?evidence pack}; SEQ2=${3:?SEQ-2.1 output dir (kept unchanged)}; OUT=${4:?SEQ-2.2 output dir}
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../.." && pwd)
if ! (cd "$REPO" && sha256sum --quiet --strict -c "$HERE/seq2_2_pins.sha256"); then
  echo "refused: DECISION-EVAL-SEQ-2.2 pin mismatch (seq2_2_pins.sha256); nothing evaluated"; exit 2
fi
abs() { python3 -I -c 'import os,sys; print(os.path.abspath(os.path.expanduser(sys.argv[1])))' "$1"; }
O=$(abs "$OUT")
for r in "$RUN" "$PACK" "$SEQ2"; do
  R=$(abs "$r")
  case "$O/" in "$R"/*) echo "refused: $O is or lies inside $R"; exit 2;; esac
done
if [ -e "$O" ]; then echo "refused: $O exists (write-once)"; exit 2; fi
cd "$REPO"
python3 -I -B ops/factory/v2/decision_eval_seq2_2.py run --brain-run "$RUN" --pack "$PACK" --governance-root "$RUN" \
  --scores-root "$RUN" --out "$O" --mode retrospective
