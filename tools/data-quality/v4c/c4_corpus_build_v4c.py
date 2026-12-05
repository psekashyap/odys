"""DQ v4c corpus builder (compound phase): c4_corpus_build_v4.py (3ac79e1b, unchanged in tools/day9/dq4) re-deriving with the v4c
siblings (ELIG_SHA / DQ_SHA), reading record schemas v1..v4c; a v4c record's actuator expectation is the ordered list. Compound
episodes never enter the DAY9-ML corpus; this copy exists so a v4c record can be re-derived and audited like every other record.

Day 9 LW-2 (v4) corpus builder. CHANGES vs v3 (tools/day9/dq3/c4_corpus_build_v3.py sha256
c2eba5d8589123681647fcdb73ce0f632337d275c147bb14663c31310de8091e), and nothing else:
  C4-1 (LW-2) reads record schemas v1..v4 and re-derives with c4_training_eligibility_v4.py + stage_evidence_dq_v4.py
              (pins ELIG_SHA/DQ_SHA); a v4 record's arm kind is checked as v3's. The contract scenario of a v4 record
              (expected_identity.scenario, else validator argv --expect-scenario; both must agree) is REQUIRED for the
              arm kinds healthy|fault and is passed to the re-derivation (never defaulted); a healthy|fault record of any
              other schema carries none and is REJECTED. Inventory schema ...ml-corpus-inventory.v4.
v3 header (unchanged):
Day 9 release closure (v3): build the ML training-corpus inventory from external eligibility (DIAGNOSTIC/UNQUALIFIED;
read-only on evidence). PROPOSED until a human adopts the v3 pins (externaldq.AuthorityV3Proposed).
CHANGES vs v2 (tools/day9/a4/dq/c4_corpus_build_v2.py sha256 f72270c1ddd4f49dbbff7f1f28afb4f580a309614c836b1601aab55fa76669a5),
and nothing else (Day 9 defect A4-P1-2):
  C3-1 (A4-P1-2) every verdict is re-derived with the cluster it was RECORDED for: v3 records carry
              expected_identity.cluster_uid; v1/v2 records carry it in validator.argv (--expect-cluster-uid). v1/v2 re-derived
              without it, so the eligibility tool fell back to the Day 8 cluster and every episode from any other cluster
              was REJECTED. A record with no recorded cluster expectation is REJECTED (never defaulted).
  C3-2        the arm kind (v3 arm_kind) and actuator (v3 expected_identity.actuator, else validator argv --expect-actuator)
              are re-applied too, so the re-derivation is the same question the verdict answered.
  C3-3        the sibling tools are PINNED (ELIG_SHA, DQ_SHA): a different eligibility tool or validator next to this file is
              a tool error (v2 only recorded their hashes).
  C3-4        reads eligibility records of schema v1, v2 and v3; re-derives with c4_training_eligibility_v3.py +
              stage_evidence_dq_v3.py; inventory schema ...ml-corpus-inventory.v3; the per-record decision is the pure
              function entry_reasons() (testable without a stage).
  C3-5 (R1-F6) the operator names the admissible cluster(s) with --expect-cluster-uid (required, repeatable): a record
              whose recorded cluster is not in that list is REJECTED (v2's Day 8 default was an accidental allowlist). A
              record is also REJECTED when its expected_identity cluster and its validator argv cluster disagree, when a
              v3 record has no arm_kind field or a blank/unknown one, or when a fault record names no actuator: the record
              cannot steer the re-derivation to a weaker question.
  C3-6 (R1-F7) the inventory records the exact re-derivation argv that ran (rederived_argv), not the record's claims.
  C3-7 (N1)   one malformed record is REJECTED alone and never aborts the build: a non-string expectation is a ValueError,
              and a record that is not valid JSON, nests too deeply (RecursionError), cannot be read (a directory, a
              dangling symlink; OSError; R2-F2) or lacks/mistypes a field the build needs (TypeError, KeyError,
              AttributeError) is REJECTED with the reason 'malformed record'. A JSON value that is not an object, or a record
              of another kind, is not an episode eligibility record and is skipped (R2-F5).
  C3-8 (R1-F6) by default only records with an explicit arm kind (v3 arm_kind healthy|fault) are admissible: a record that
              answers the arm-less `episode` question (every v1/v2 record, a v3 record with arm_kind null) is REJECTED,
              so a self-consistent unsigned record cannot steer the re-derivation to the weaker question (the Day 9
              controller always passes healthy|fault, D9-025). --admit-armless-records restores the arm-less question
              for legacy Day 8 corpora and is recorded in the inventory.
Usage: c4_corpus_build_v3.py ELIGIBILITY_DIR OUT_DIR(new) --expect-cluster-uid UID [--expect-cluster-uid UID ...]
       [--admit-armless-records] [--arena-gate-corpus EPISODE_IDS.json]
An episode is ADMITTED only if the re-derived verdict is ELIGIBLE and equals the recorded one. Everything else is REJECTED with its
reasons and stays preserved as evidence (nothing is deleted, nothing is fabricated). With --arena-gate-corpus, any episode the
embedded arena-gate corpus admitted but the external verdict rejected is a CONFLICT (exit 3; the external verdict wins).
Exit 0 built without conflict; 3 built with conflicts or mismatches; 1 tool/input error."""
import glob, hashlib, json, os, subprocess, sys, tempfile
HERE = os.path.dirname(os.path.abspath(__file__))
ELIG_FILE = os.path.join(HERE, 'c4_training_eligibility_v4c.py')
DQ_FILE = os.path.join(HERE, 'stage_evidence_dq_v4c.py')
ELIG_SHA = '05875acf18441cc2aedd4aa953031ac08f16b87bcfec88fac701368388474b80'
DQ_SHA = '31252f088c18e6fa098356012f647bca094428d46ee0ec0cb7e3534b3ca54bb2'
RECORD_SCHEMAS = ('day8-c4.training-eligibility.v1', 'day8-c4.training-eligibility.v2', 'day8-c4.training-eligibility.v3', 'day8-c4.training-eligibility.v4',
                  'day8-c4.training-eligibility.v4c')
sha = lambda p: hashlib.sha256(open(p, 'rb').read()).hexdigest()


def sha_or_none(p):
    try:
        return sha(p)
    except OSError:
        return None


def _after(argv, flag):
    argv = argv or []
    return argv[argv.index(flag) + 1] if flag in argv and argv.index(flag) + 1 < len(argv) else None


def recorded_expectations(r):
    """The exact expectations the recorded verdict was made under; raises ValueError when one is not recorded."""
    x = r.get('expected_identity') or {}
    argv = (r.get('validator') or {}).get('argv') or []
    out = {k: x.get(k) for k in ('source', 'gate', 'image', 'bundle', 'episode_id')}
    c_rec, c_argv = x.get('cluster_uid'), _after(argv, '--expect-cluster-uid')
    if c_rec and c_argv and c_rec != c_argv:
        raise ValueError('recorded cluster %r disagrees with the validator argv cluster %r' % (c_rec, c_argv))
    out['cluster_uid'] = c_rec or c_argv
    a_rec = x.get('actuator')
    a_all = [argv[i + 1] for i, v in enumerate(argv[:-1]) if v == '--expect-actuator']
    a_argv = (a_all or None) if isinstance(a_rec, list) or len(a_all) > 1 else _after(argv, '--expect-actuator')
    if a_rec and a_argv and a_rec != a_argv:
        raise ValueError('recorded actuator %r disagrees with the validator argv actuator %r' % (a_rec, a_argv))
    out['actuator'] = a_rec or a_argv
    out['seal_file'] = _after(argv, '--seal-file')
    s_rec, s_argv = x.get('scenario'), _after(argv, '--expect-scenario')    # C4-1
    if s_rec and s_argv and s_rec != s_argv:
        raise ValueError('recorded scenario %r disagrees with the validator argv scenario %r' % (s_rec, s_argv))
    out['scenario'] = s_rec or s_argv
    typed = [k for k, v in out.items() if v is not None and not isinstance(v, str) and not (k == 'actuator' and isinstance(v, list) and all(isinstance(a, str) for a in v))]
    if typed:      # C3-7 (N1): a ValueError rejects this record alone (an AttributeError aborted the whole build)
        raise ValueError('recorded expectation(s) %s are not strings' % ','.join(sorted(typed)))
    if r.get('schema') in ('day8-c4.training-eligibility.v3', 'day8-c4.training-eligibility.v4', 'day8-c4.training-eligibility.v4c'):
        if 'arm_kind' not in r:
            raise ValueError('v3 record has no arm_kind field')
        ak = r['arm_kind']
        if ak is not None and ak not in ('healthy', 'fault'):
            raise ValueError('recorded arm kind %r' % ak)
        argv_kind = argv[2] if len(argv) > 2 else None    # recorded argv = [validator, stage_dir, kind, ...]
        if argv_kind != (ak or 'episode'):
            raise ValueError('recorded arm kind %r disagrees with the validator argv kind %r' % (ak, argv_kind))
        out['kind'] = ak or 'episode'
    else:
        out['kind'] = 'episode'
    if out['kind'] in ('healthy', 'fault') and not (out.get('scenario') or '').strip():      # C4-1
        raise ValueError('%s record names no contract scenario (the arm would be judged without its scenario binding)' % out['kind'])
    if out['kind'] == 'fault' and not out['actuator']:
        raise ValueError('fault record names no actuator (the arm would be judged without its fault identity)')
    missing = [k for k in ('source', 'gate', 'image', 'bundle', 'episode_id', 'cluster_uid', 'seal_file') if not (out.get(k) or '').strip()]
    if missing:
        raise ValueError('recorded verdict lacks expectation(s) %s (never defaulted)' % ','.join(missing))
    return out


def entry_reasons(r, now):
    """Reasons to reject one record given the re-derived verdict record `now` (None = re-derivation failed)."""
    if now is None:
        return ['re-derivation produced no verdict'], False
    why, mismatch = [], False
    if now.get('training_eligibility') != r.get('training_eligibility'):
        mismatch = True
        why.append('re-derived verdict %s differs from recorded %s' % (now.get('training_eligibility'), r.get('training_eligibility')))
    if now.get('training_eligibility') != 'ELIGIBLE':
        why.extend(now.get('reasons') or ['not ELIGIBLE'])
    return why, mismatch


def judge(rp, r, allowed, armless):
    """Decide one record: (entry, reasons, verdict_mismatch). A ValueError in the recorded expectations is a reason."""
    sd = r['stage_dir']
    entry = {'stage': r['stage'], 'episode_id': (r.get('expected_identity') or {}).get('episode_id'), 'stage_dir': sd, 'record': rp,
             'record_sha256': sha(rp), 'record_schema': r['schema'], 'outcomes': r.get('outcomes')}
    try:
        x = recorded_expectations(r)
        if x['cluster_uid'] not in allowed:
            raise ValueError('recorded cluster %r is not an admissible cluster %r' % (x['cluster_uid'], allowed))
        if x['kind'] == 'episode' and not armless:
            raise ValueError('record answers the arm-less episode question (no healthy/fault arm kind); '
                             'only --admit-armless-records (legacy Day 8 corpora) admits it')
    except ValueError as e:
        return entry, [str(e)], False
    if not os.path.isfile(os.path.join(sd, 'SHA256SUMS')) or sha(os.path.join(sd, 'SHA256SUMS')) != r.get('stage_seal_sha256') or \
            subprocess.run(['sha256sum', '--quiet', '-c', 'SHA256SUMS'], cwd=sd, capture_output=True).returncode != 0:
        return entry, ['stage seal changed or does not verify since the verdict was recorded'], False
    with tempfile.TemporaryDirectory() as td:
        out = os.path.join(td, 'e.json')
        cmd = [sys.executable, '-I', ELIG_FILE, r['stage'], sd, x['kind'], out, '--dq-tool', DQ_FILE, '--seal-file', x['seal_file'],
               '--expect-source', x['source'], '--expect-gate-sha', x['gate'], '--expect-image', x['image'], '--expect-bundle', x['bundle'],
               '--expect-episode-id', x['episode_id'], '--expect-cluster-uid', x['cluster_uid']]
        for a in ([x['actuator']] if isinstance(x['actuator'], str) else (x['actuator'] or [])):
            cmd += ['--expect-actuator', a]
        if x.get('scenario'):
            cmd += ['--expect-scenario', x['scenario']]
        entry['rederived_argv'] = cmd[2:6] + cmd[7:]      # everything but the interpreter and the temp output path
        p = subprocess.run(cmd, capture_output=True, text=True)
        now = json.load(open(out)) if os.path.isfile(out) else None
    why, mm = entry_reasons(r, now)
    if now is None:
        why = ['re-derivation failed: ' + (p.stdout + p.stderr).strip()[-200:]]
    return entry, why, mm


def main(args):
    ED, OUT = args[0], args[1]
    armless = '--admit-armless-records' in args
    allowed = [args[i + 1] for i, a in enumerate(args) if a == '--expect-cluster-uid' and i + 1 < len(args) and args[i + 1].strip()]
    if not allowed:
        print('TOOL_ERROR: at least one --expect-cluster-uid (the admissible cluster) is required'); return 1
    if sha(ELIG_FILE) != ELIG_SHA or sha(DQ_FILE) != DQ_SHA:
        print('TOOL_ERROR: sibling eligibility tool or validator is not the pinned v4c tool'); return 1
    agc = json.load(open(args[args.index('--arena-gate-corpus') + 1])) if '--arena-gate-corpus' in args else None
    if os.path.exists(OUT):
        print('TOOL_ERROR: %s exists' % OUT); return 1
    admitted, rejected, mismatches = [], [], []
    for rp in sorted(glob.glob(os.path.join(ED, '*.json'))):
        try:
            with open(rp) as fh:
                r = json.load(fh)
        except (ValueError, RecursionError, OSError) as e:     # C3-7: not valid JSON / UTF-8, too deep, or unreadable (R2-F2)
            rejected.append({'stage': None, 'record': rp, 'record_sha256': sha_or_none(rp), 'reasons': ['malformed record: %s %s' % (type(e).__name__, str(e)[:200])]})
            continue
        if isinstance(r, dict) and isinstance((r.get('expected_identity') or {}).get('actuator'), list) and len(r['expected_identity']['actuator']) > 1:
            rejected.append({'stage': r.get('stage'), 'record': rp, 'record_sha256': sha_or_none(rp), 'reasons': ['COMPOUND_EXCLUDED_Q9: a compound episode never enters the DAY9-ML corpus']})
            continue
        if not isinstance(r, dict) or r.get('schema') not in RECORD_SCHEMAS or r.get('kind') != 'episode':
            continue
        try:
            entry, why, mm = judge(rp, r, allowed, armless)
        except (TypeError, KeyError, AttributeError) as e:     # C3-7: a missing or mistyped field rejects this record only
            entry, why, mm = {'stage': r.get('stage'), 'record': rp, 'record_sha256': sha(rp), 'record_schema': r.get('schema')}, \
                ['malformed record: %s %s' % (type(e).__name__, e)], False
        if mm:
            mismatches.append(r.get('stage'))
        if why:
            entry['reasons'] = why; rejected.append(entry)
        else:
            admitted.append(entry)
    conflicts = []
    if agc is not None:
        ok = {e['episode_id'] for e in admitted}
        conflicts = sorted(set(agc.get('episodes', [])) - ok)
    os.makedirs(OUT)
    man = {'schema': 'day8-c4.ml-corpus-inventory.v4c', 'classification': 'DIAGNOSTIC/UNQUALIFIED', 'h27_formal_acceptance': 'NOT_GRANTED',
           'rule': 'ADMITTED only on an external ELIGIBLE verdict re-derived at build time under the recorded expectations (incl. cluster); external '
                   'rejection overrides any embedded TRAINABLE; rejected episodes are preserved as evidence with reasons',
           'eligibility_tool_sha256': ELIG_SHA, 'dq_tool_sha256': DQ_SHA, 'admissible_clusters': allowed, 'armless_records_admissible': armless, 'admitted': admitted, 'rejected': rejected, 'verdict_mismatches': mismatches,
           'arena_gate_corpus_conflicts': conflicts}
    json.dump(man, open(os.path.join(OUT, 'CORPUS-INVENTORY.json'), 'x'), indent=1, sort_keys=True)
    print(json.dumps({'admitted': [e['stage'] for e in admitted], 'rejected': [e.get('stage') for e in rejected], 'mismatches': mismatches, 'conflicts': conflicts}))
    return 3 if (conflicts or mismatches) else 0


if __name__ == '__main__':
    try:
        sys.exit(main(sys.argv[1:]))
    except SystemExit:
        raise
    except BaseException as e:
        print('TOOL_ERROR: %r' % e); sys.exit(1)
