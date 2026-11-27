#!/usr/bin/env bash
# Reproduces the world samples of docs/factory-v2/analysis/SEED-STREAM-AND-CAPACITY.md (offline; no cluster).
#   OUT=<scratch dir> EXE=<factory-plan binary of arena tree 7a1d4d3d4879257c> BLOCK=<world-block.json> \
#       bash ops/factory/v2/tools/analysis/run_samples.sh
# EXE: <store>/planner/factory-plan-7a1d4d3d4879257c (copied, never executed in place), the planner the lab builds from
# the release dd843a6 arena tree (planner.ensure_planner). BLOCK: the lab's episode.world block (any regime; the sampler
# replaces regime and seed). Two samplers at a time, each docker --cpus 2 --memory 4g --network none --read-only.
set -euo pipefail
: "${OUT:?}" "${EXE:?}" "${BLOCK:?}"
HERE=$(cd "$(dirname "$0")" && pwd)
S="python3 -I -B $HERE/seed_capacity_sample.py --exe $EXE --block $BLOCK --sg-docker"
mkdir -p "$OUT"
export TMPDIR="$OUT"
# A: regime samples on the scale-ladder streams (planner.scale_ladder campaign ids odys-factory/<uid8>/scale-<regime>)
$S --regime small_sparse --stream scale-small_sparse --count 2000 --batch 100 --out "$OUT/regime-small_sparse.jsonl.gz" &
$S --regime small_dense  --stream scale-small_dense  --count 2000 --batch 100 --out "$OUT/regime-small_dense.jsonl.gz"
wait
$S --regime medium_mixed --stream scale-medium_mixed --count 1000 --batch 50 --out "$OUT/regime-medium_mixed.jsonl.gz" &
$S --regime large_sparse --stream scale-large_sparse --count 400 --batch 20 --out "$OUT/regime-large_sparse.jsonl.gz"
wait
$S --regime large_dense  --stream scale-large_dense  --count 400 --batch 20 --out "$OUT/regime-large_dense.jsonl.gz" &
# B: the real planner streams (exact candidate keys the one-command planner tries, consumed-skip off)
$S --regime small_sparse --stream F01 --count 1280 --batch 128 --out "$OUT/stream-F01.jsonl.gz"
$S --regime small_sparse --stream F07 --count 1280 --batch 128 --out "$OUT/stream-F07.jsonl.gz"
wait
$S --regime small_sparse --stream DC-2v2 --count 1280 --batch 128 --out "$OUT/stream-DC-2v2.jsonl.gz" &
$S --regime small_dense --stream IC-2v2 --start 100001 --count 1280 --batch 128 --out "$OUT/stream-IC-2v2-small_dense.jsonl.gz"
wait
# C: math/rand seed folding (rngSource.Seed: seed % (2^31-1), 0 -> 89482311)
M=2147483647
$S --regime small_sparse --raw-seeds "12345,$((12345+M)),$((12345+2*M)),$((12345+1000000*M)),89482311,$M,$((2*M)),777,778" \
   --out "$OUT/fold-small_sparse.jsonl.gz"
$S --regime medium_mixed --raw-seeds "4242,$((4242+M)),$((4242+3*M))" --out "$OUT/fold-medium_mixed.jsonl.gz"
echo "samples complete in $OUT"
