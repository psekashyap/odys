"""Day 8 c4 (v2): build the ML training-corpus inventory from AUTHORITATIVE external eligibility (DIAGNOSTIC/UNQUALIFIED; read-only on evidence).
CHANGES vs v1 (c4_corpus_build.py sha256 8ac09978800a7cc188a87b5e67c6927f7b84666c9520b5fa11256eef295feb5c), and nothing else:
  * re-derives every verdict with c4_training_eligibility_v2.py + stage_evidence_dq_v2.py (R10) from this directory;
  * reads eligibility records of schema v1 (the 12 admitted C2 records) and v2; inventory schema ...ml-corpus-inventory.v2
    and it records the DQ validator sha256 next to the eligibility tool sha256.
Usage: c4_corpus_build.py ELIGIBILITY_DIR OUT_DIR(new) [--arena-gate-corpus EPISODE_IDS.json]
For every eligibility record: the stage seal must still be the recorded one, and the verdict is RE-DERIVED now by re-running
c4_training_eligibility.py with the recorded expectations (a stored verdict is never trusted alone). An episode is ADMITTED only
if the re-derived verdict is ELIGIBLE and equals the recorded one. Everything else is REJECTED with its reasons and stays
preserved as evidence (nothing is deleted, nothing is fabricated). With --arena-gate-corpus, any episode the embedded
arena-gate corpus admitted but the external verdict rejected is a CONFLICT (exit 3; the external verdict wins).
Exit 0 built without conflict; 3 built with conflicts or mismatches; 1 tool/input error."""
import glob, hashlib, json, os, subprocess, sys, tempfile
ELIG_SHA_FILE = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'c4_training_eligibility_v2.py')
DQ_FILE = os.path.join(os.path.dirname(ELIG_SHA_FILE), 'stage_evidence_dq_v2.py')
RECORD_SCHEMAS = ('day8-c4.training-eligibility.v1', 'day8-c4.training-eligibility.v2')
sha = lambda p: hashlib.sha256(open(p, 'rb').read()).hexdigest()
args = sys.argv[1:]
ED, OUT = args[0], args[1]
agc = json.load(open(args[args.index('--arena-gate-corpus') + 1])) if '--arena-gate-corpus' in args else None
if os.path.exists(OUT):
    print('TOOL_ERROR: %s exists' % OUT); sys.exit(1)
admitted, rejected, mismatches = [], [], []
for rp in sorted(glob.glob(os.path.join(ED, '*.json'))):
    r = json.load(open(rp))
    if r.get('schema') not in RECORD_SCHEMAS or r.get('kind') != 'episode':
        continue
    sd = r['stage_dir']
    entry = {'stage': r['stage'], 'episode_id': r['expected_identity']['episode_id'], 'stage_dir': sd, 'record': rp, 'record_sha256': sha(rp),
             'outcomes': r['outcomes']}
    why = []
    if not os.path.isfile(os.path.join(sd, 'SHA256SUMS')) or sha(os.path.join(sd, 'SHA256SUMS')) != r['stage_seal_sha256'] or \
            subprocess.run(['sha256sum', '--quiet', '-c', 'SHA256SUMS'], cwd=sd, capture_output=True).returncode != 0:
        why.append('stage seal changed or does not verify since the verdict was recorded')
    else:
        v = r['validator']['argv']
        flag = lambda f: v[v.index(f) + 1]
        with tempfile.TemporaryDirectory() as td:
            out = os.path.join(td, 'e.json')
            cmd = [sys.executable, '-I', ELIG_SHA_FILE, r['stage'], sd, 'episode', out, '--dq-tool', DQ_FILE,
                   '--seal-file', flag('--seal-file'), '--expect-source', r['expected_identity']['source'], '--expect-gate-sha', r['expected_identity']['gate'],
                   '--expect-image', r['expected_identity']['image'], '--expect-bundle', r['expected_identity']['bundle'], '--expect-episode-id', r['expected_identity']['episode_id']]
            p = subprocess.run(cmd, capture_output=True, text=True)
            now = json.load(open(out)) if os.path.isfile(out) else None
        if now is None:
            why.append('re-derivation failed: ' + (p.stdout + p.stderr).strip()[-200:])
        else:
            if now['training_eligibility'] != r['training_eligibility']:
                mismatches.append(r['stage'])
                why.append('re-derived verdict %s differs from recorded %s' % (now['training_eligibility'], r['training_eligibility']))
            if now['training_eligibility'] != 'ELIGIBLE':
                why.extend(now['reasons'] or ['not ELIGIBLE'])
    if why:
        entry['reasons'] = why; rejected.append(entry)
    else:
        admitted.append(entry)
conflicts = []
if agc is not None:
    ok = {e['episode_id'] for e in admitted}
    conflicts = sorted(set(agc.get('episodes', [])) - ok)
os.makedirs(OUT)
man = {'schema': 'day8-c4.ml-corpus-inventory.v2', 'classification': 'DIAGNOSTIC/UNQUALIFIED', 'h27_formal_acceptance': 'NOT_GRANTED',
       'rule': 'ADMITTED only on an authoritative external ELIGIBLE verdict re-derived at build time; external rejection overrides any embedded TRAINABLE; rejected episodes are preserved as evidence with reasons',
       'eligibility_tool_sha256': sha(ELIG_SHA_FILE), 'dq_tool_sha256': sha(DQ_FILE), 'admitted': admitted, 'rejected': rejected, 'verdict_mismatches': mismatches,
       'arena_gate_corpus_conflicts': conflicts}
json.dump(man, open(os.path.join(OUT, 'CORPUS-INVENTORY.json'), 'x'), indent=1, sort_keys=True)
print(json.dumps({'admitted': [e['stage'] for e in admitted], 'rejected': [e['stage'] for e in rejected], 'mismatches': mismatches, 'conflicts': conflicts}))
sys.exit(3 if (conflicts or mismatches) else 0)
