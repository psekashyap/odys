"""Offline world sampler for docs/factory-v2/analysis/SEED-STREAM-AND-CAPACITY.md (analysis only, not a production path).

Derives candidate seeds EXACTLY as the one-command planner does (planner.candidate_seeds -> campaign.entry_seed, outcome
blind, consumed-seed skip off unless --skip-consumed) and runs the release's read-only `factory-plan` binary on them inside the
pinned toolchain image with no network, a read-only root, --cpus/--memory caps and the binary mounted read-only. Writes ONLY
the gzip JSONL given by --out (one factory-plan record per line, plus the candidate key). Contacts no cluster.

  python3 -I -B ops/factory/v2/tools/analysis/seed_capacity_sample.py --exe <factory-plan> --block <world-block.json> \
      --regime small_dense --stream scale-small_dense --start 1 --count 2000 --out <scratch>/small_dense.jsonl.gz \
      [--cluster-uid 5e5e0005-...] [--batch 100] [--cpus 2] [--memory 4g] [--sg-docker] [--raw-seeds 1,2,3]

--stream is the planner's candidate-key family (F01, f02v8, IC-2v2, scale-<regime>, ...): keys are '<stream lower>.<i>'.
--raw-seeds bypasses the derivation (used for the math/rand seed-collision check).
"""
import argparse
import gzip
import json
import os
import shlex
import subprocess
import sys
import tempfile
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.abspath(os.path.join(HERE, '..', '..', '..')))   # ops/factory
from v2 import planner  # noqa: E402

KEEP = ('seed', 'error', 'world_bundle_sha256', 'composition', 'load_profile', 'episode_traffic', 'amplification',
        'static_admission', 'static_admission_error', 'target_facts', 'facts_error')


def docker_argv(exe, block_dir, block_name, seeds, cpus, memory):
    a = ['docker', 'run', '--rm', '--network', 'none', '--read-only', '--cpus', str(cpus), '--memory', memory,
         '--user', '%d:%d' % (os.getuid(), os.getgid()), '-v', '%s:/fp:ro' % exe, '-v', '%s:/w:ro' % block_dir,
         planner.GOLANG_IMAGE, '/fp', '-world', '/w/' + block_name, '-episode-prefix', 'ep-plan']
    for s in seeds:
        a += ['-seed', str(s)]
    return a


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--exe', required=True)
    ap.add_argument('--block', required=True)
    ap.add_argument('--regime', required=True)
    ap.add_argument('--stream')
    ap.add_argument('--cluster-uid', default='5e5e0005-0000-4000-8000-5e5e00000005')
    ap.add_argument('--start', type=int, default=1)
    ap.add_argument('--count', type=int, default=100)
    ap.add_argument('--raw-seeds')
    ap.add_argument('--world-overrides', help='JSON file: world_overrides to add to the block (F04 lane)')
    ap.add_argument('--batch', type=int, default=100)
    ap.add_argument('--cpus', default='2')
    ap.add_argument('--memory', default='4g')
    ap.add_argument('--sg-docker', action='store_true', help='run docker through `sg docker -c` (user not in the docker group)')
    ap.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    if a.raw_seeds:
        cands = [('raw.%d' % i, int(s)) for i, s in enumerate(a.raw_seeds.split(','))]
    else:
        # n * 10 index bound of candidate_seeds is irrelevant with an empty skip set: exactly `count` keys start..start+count-1
        _, cands = planner.candidate_seeds(a.cluster_uid, a.stream, set(), n=a.count, start=a.start)
    block = json.load(open(a.block))
    block['regime'] = a.regime
    if a.world_overrides:
        block['world_overrides'] = json.load(open(a.world_overrides))
    t0 = time.time()
    with tempfile.TemporaryDirectory() as bd, gzip.open(a.out, 'wt') as out:
        with open(os.path.join(bd, 'block.json'), 'w') as f:
            json.dump(block, f, sort_keys=True)
        os.chmod(bd, 0o755)
        os.chmod(os.path.join(bd, 'block.json'), 0o644)
        by_seed = {}
        for i in range(0, len(cands), a.batch):
            chunk = cands[i:i + a.batch]
            argv2 = docker_argv(os.path.abspath(a.exe), bd, 'block.json', [s for _, s in chunk], a.cpus, a.memory)
            if a.sg_docker:
                argv2 = ['sg', 'docker', '-c', ' '.join(shlex.quote(x) for x in argv2)]
            p = subprocess.run(argv2, capture_output=True, text=True)
            if p.returncode != 0:
                raise SystemExit('factory-plan failed: %s' % p.stderr[-400:])
            recs = [json.loads(ln) for ln in p.stdout.splitlines() if ln.strip()]
            by_seed = {r['seed']: r for r in recs}
            for key, s in chunk:
                r = by_seed.get(s, {'seed': s, 'error': 'no planner output'})
                o = {k: r[k] for k in KEEP if k in r}
                o['key'] = key
                o['regime'] = a.regime
                out.write(json.dumps(o, sort_keys=True) + '\n')
            sys.stderr.write('%s %s: %d/%d worlds, %.0f s\n' % (a.regime, a.stream or 'raw', min(i + a.batch, len(cands)), len(cands), time.time() - t0))
    sys.stderr.write('done %s in %.1f s\n' % (a.out, time.time() - t0))


if __name__ == '__main__':
    main()
