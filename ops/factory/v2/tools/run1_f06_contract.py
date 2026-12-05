"""Run 1 (A5 F06 smoke) experiment contract: odys.factory.v2.experiment-contract.v1 for ONE fault-only F-BAD-DEPLOY E2 slot.

  DRAFT (plan not written yet):
    nice python3 -I -B ops/factory/v2/tools/run1_f06_contract.py --dry-run ~/day9-ops/factory-v2/smoke/DRY-RUN-2.txt \
        --amp ~/day9-ops/factory-v2/proposals/run1-f06-contract-evidence/V1-F06-AMPLIFICATION.json \
        --env ~/day9-ops/factory-v2/environments/ENV-kind-arena-day9-2026-11-03T193050Z.json \
        --out ~/day9-ops/factory-v2/proposals/RUN1-F06-EXPERIMENT-CONTRACT.DRAFT.json
  FINAL (at plan freeze, from the written plan; deterministic, no clock):
    nice python3 -I -B ops/factory/v2/tools/run1_f06_contract.py --plan ~/day9-ops/factory-v2/smoke/lr-d4-fo-p00/PLAN.json \
        --amp <same> --env <same> --out ~/day9-ops/factory-v2/approved/RUN1-F06-EXPERIMENT-CONTRACT.json

World facts are regenerated with the RELEASE binaries only (read-only, nothing written, no cluster):
  factory-target   -> verdict, eligible targets, the target's expected rps, safe peak, target (front-door) milli-rps; its canonical
                 output (f06_smoke.enc) must equal the plan's V2-TARGET.json sha256 (refused otherwise)
  world-judge judge -> per-service expected rps (= lam x HTTPMultiplicity): A = sum / lam (method reproduces the signed V1 preflight
                 A for lr-d4-p14, lr-d2-p02, lr-d3-p56)
Measured F06 inputs come from sealed V1 evidence (tools/v1_dependency_amplification.py --actuators F-BAD-DEPLOY; the V1 Q01 v2
verdict records of the same cases). Class B acceptance (C12 Q01 v2 ddf3e512, DQ v4, FRESHNESS-POLICY-V1, trace check, R-REM-1)
is CITED, never re-derived. The output's `scientific_sha256` excludes the plan binding and the capacity snapshot, so the DRAFT and
the FINAL agree on it exactly when the plan's world, target, rate and schedule are the DRAFT's.
"""
import argparse
import glob
import hashlib
import json
import math
import os
import re
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common, contract_builder as cb, profile as prof  # noqa: E402

H = os.path.expanduser('~')
N = cb.num
V1 = 'V1_REFERENCE'
V2ROOT = os.path.join(H, 'day9-ops', 'factory-v2')
LR = os.path.join(H, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1')
ROOTS = os.path.join(H, 'day9-live-roots', 'LOCAL-RESEARCH-V1')
RELEASE = os.path.join(V2ROOT, 'release', '2244f550623d')
TEMPLATE = os.path.join(ROOTS, 'lr-d4-p14', 'episodes', 'P000002')
AUTHORITY = os.path.join(LR, 'approved', 'factory', 'FACTORY-PV1-PROD-S05-C12', 'authority', 'lr-d4-p14.BAD_DEPLOY.LOW.json')
FACTORS = os.path.join(LR, 'traffic-v2.1', 'TRAFFIC-FACTORS.json')
SC1 = os.path.join(V2ROOT, 'approved', 'V2-SC-1-r3.md')
SC1_GO = os.path.join(V2ROOT, 'approved', 'GO-ADOPT-V2-SC-1-r3.json')
ACCEPTANCE = {
    'statement': 'Class B acceptance is cited unchanged (V2-SC-1 r3 section 1, C-A4-2); this contract adds no acceptance check and '
                 're-derives none. Its power section only states whether the planned workload lets the cited criteria be met.',
    'q01': {'record': os.path.join(LR, 'approved', 'C12', 'Q01-V2-TOLERANCES.json'),
            'sha256': 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b', 'contract': 'arena.d9.q01.v2',
            'family': 'F-BAD-DEPLOY: target_non2xx_ratio_delta >= 0.12 over [applied+15 s, cleared]; recovery delta <= 0.05',
            'command': 'release out-a/bin/quiescence-eval with -tolerances <this path> (pinned path + sha; any other file refused)'},
    'dq_v4': {'adoption_sha256': 'a6da8a50818a803d234ccbf77188732102a20280dc0ffe7e898352de52c0a989',
              'tools': {'stage_evidence_dq_v4.py': '982973ef58ae813399bf53afba72e8d4787685dcdd3806856e5faa7812bdee4b',
                        'c4_training_eligibility_v4.py': '9003b82c372aa707df9e5decdfa06e842bdee73ec7d09af4b775fb5d7be1d61e'}},
    'freshness': {'policy': 'FRESHNESS-POLICY-V1', 'sha256': '3bc1eeb3e2b9c77a2871b4d4397ef313f1f55c57bb51b0cce28f2b2da8e5b6dd',
                  'tool_sha256': 'f83193fe5e15dc9967c8e04e01ae6750bf2f96e28f02d304cca5758218e076df', 'checks': 'C-1 on both stages (C-2 is vacuous on the V2 layout and covered by C-1)'},
    'trace': {'binding': 'GO-1B B-1', 'tool_sha256': '218f2d7a92e86ddc45bb435cd43de6243afc4281115d556a35aaf05019961554'},
    'r_rem_1': {'checker_sha256': '05030e7f95a4598c304c0308b8efba03402627cdc6763358c6afaabe95a908a4',
                'catalogue_digest': 'fe5f7fc3602a47288f9b302806550ced88cc6c000ba7a1b2eafcb85f38102aba', 'mode': 'true',
                'clauses': 'V2-SC-1 r3 section 3: 1a ordering, 1b scope, 1c outcome label, 1d backstop, 1e measurement, 1f'},
    'dispositions': {
        'source': 'FO-1 r2 section 1.3 + V2-SC-1 r3 sections 2/3 (cited, not new rules)',
        'INADMISSIBLE': 'refused before any injection (admission, preflight, plan blocker); no seed consumed; does not count as a live run',
        'INTERRUPTED': 'guard abort, STOP, step timeout or Gate-A->E2 gap breach after injection started; seed consumed; never retried; '
                       'counts as the live run; evidence preserved',
        'GATE_A_NOT_QUALIFIED': 'in-slot Gate-A did not qualify; E2 not run; seed consumed; recorded and continued',
        'REJECT': 'Q01 or DQ v4 not passing on a completed E2; recorded and continued; evidence preserved; never re-judged',
        'INCONCLUSIVE': 'a bound check returned MISSING / not runnable (other than the R2-6 item); recorded; not VALID',
        'INVALID': 'integrity class -> HALT: R-REM-1 1a/1b/1f violation, truth/seal/custody failure, FAILED_CLEANUP',
        'PASS': 'every conformance row passes; validity PENDING_R2_6 until the first-case review records the R2-6 AGREE'},
    'episode_shape': {'record': 'FO-1 r2', 'sha256': 'd0ec42f0afa56b485bcf8e824e2524de19218cec513a34d7d3b9a36a3b90322e',
                      'binding': 'R2-1..R2-6 (R2-6 independent evaluation AGREE: first-case human review item for a V2 stage)'},
}


def sha_bytes(b):
    return hashlib.sha256(b).hexdigest()


def enc(obj):
    """f06_smoke.enc: sorted keys, 2-space indent, trailing newline."""
    return (json.dumps(obj, indent=2, sort_keys=True, ensure_ascii=False) + '\n').encode()


def parse_dry_run(path):
    t = open(path).read()
    g = lambda rx: re.search(rx, t, re.M).group(1)
    return {'source': 'DRY_RUN', 'path': path, 'file_sha256': sha_bytes(t.encode()),
            'case': g(r'^# case (\S+)'), 'seed': int(g(r'^# case \S+\s+seed (\d+)')), 'plan_sha256': g(r'plan sha256 ([0-9a-f]{64})'),
            'release_rev': g(r'^# release \S+ \(([0-9a-f]{40})\)'), 'target': g(r'; target (svc-\d+) '),
            'expected_rps': float(g(r'\(expected ([0-9.]+) rps')), 'eligible': int(g(r'; (\d+) eligible;')),
            'episode_id': g(r'^# episode (ep-[0-9a-f]+)'), 'gate_a_episode_id': g(r'gate-a world (ep-[0-9a-f]+)'),
            'v2_target_sha256': g(r'^  ([0-9a-f]{64})  \S+/V2-TARGET\.json'),
            'skipped': re.findall(r'^#   skipped (c=\d+ seed \d+: .*)$', t, re.M),
            'blockers': re.findall(r'^#   - (.*)$', t, re.M)}


def parse_plan(path):
    raw = open(path, 'rb').read()
    p = json.loads(raw)
    return {'source': 'PLAN', 'path': path, 'file_sha256': sha_bytes(raw), 'plan_sha256': sha_bytes(raw),
            'case': p['seed_record']['case_id'], 'seed': p['seed'], 'release_rev': p['revision'], 'target': p['target']['service'],
            'expected_rps': p['target']['expected_rps'], 'eligible': p['v2_target']['eligible_targets'],
            'episode_id': p['episode']['episode_id'], 'gate_a_episode_id': p['episode']['gate_a_episode_id'],
            'v2_target_sha256': p['v2_target']['output_sha256'],
            'skipped': ['c=%d seed %d: %s' % (s['c'], s['seed'], s['reason']) for s in p['seed_record']['skipped_candidates']],
            'blockers': p['blockers'], 'pins': _plan_pins(p)}


def _plan_pins(p):
    """The plan's own pins that must equal the cited Class B records (contract review B-1 follow-up)."""
    ct = p.get('checks_toolchain') or {}
    why = []
    q = (p.get('q01') or {}).get('sha256') or (p.get('q01_record') or {}).get('sha256')
    if q is not None and q != ACCEPTANCE['q01']['sha256']:
        why.append('plan Q01 %s != cited %s' % (q, ACCEPTANCE['q01']['sha256']))
    for k, want in (('freshness', ACCEPTANCE['freshness']['tool_sha256']), ('trace_check', ACCEPTANCE['trace']['tool_sha256']),
                    ('remediation_check', ACCEPTANCE['r_rem_1']['checker_sha256'])):
        got = (ct.get(k) or {}).get('sha256')
        if got != want:
            why.append('plan %s %s != cited %s' % (k, got, want))
    dig = p.get('remediation_catalogue_digest') or (p.get('remediation') or {}).get('catalogue_digest')
    if dig is not None and dig != ACCEPTANCE['r_rem_1']['catalogue_digest']:
        why.append('plan catalogue digest %s != cited %s' % (dig, ACCEPTANCE['r_rem_1']['catalogue_digest']))
    if why:
        raise SystemExit('plan pins do not match the cited Class B records: ' + '; '.join(why))
    return 'MATCH'


def world_facts(b, release):
    man = json.load(open(os.path.join(release, 'RELEASE-MANIFEST.json')))
    if man['rev'] != b['release_rev']:
        raise SystemExit('release %s is not the plan revision %s' % (man['rev'], b['release_rev']))
    digest = man['runtime_image']['id']
    repo = man['runtime_image']['ref'].split('@', 1)[0]
    tw = json.load(open(os.path.join(TEMPLATE, 'plan', 'targets.json')))['episode']['world']
    world = dict(tw, seed=b['seed'], generator_sha=b['release_rev'], arena_image_digest=digest, arena_image_repository=repo)
    bin_dir = os.path.join(release, 'out-a', 'bin')
    env = {'ARENA_MINIO_IMAGE_CONTRACT': 'arena.minio-image.v2', 'PATH': '/usr/bin:/bin'}
    argv = [os.path.join(bin_dir, 'factory-target'), '-authority', AUTHORITY, '-world', '/dev/stdin', '-family', 'BAD_DEPLOY', '-seed',
            str(b['seed']), '-generator-sha', b['release_rev'], '-image-digest', digest, '-episode-id', b['episode_id'],
            '-gate-a-episode-id', b['gate_a_episode_id']]
    p = subprocess.run(argv, input=enc({'episode': {'world': world}}), capture_output=True, timeout=120, env=env, check=True)
    tgt = json.loads(p.stdout)
    variants = {'as_emitted': sha_bytes(enc(tgt))}
    if b['blockers']:
        variants['with_blocker_note'] = sha_bytes(enc(dict(tgt, note='judged under generator %s; a plan with blockers is illustrative '
                                                               'only' % b['release_rev'])))
    match = [k for k, v in variants.items() if v == b['v2_target_sha256']]
    if not match:
        raise SystemExit('regenerated factory-target output %s does not match the plan V2-TARGET.json %s' % (variants, b['v2_target_sha256']))
    dargv = [os.path.join(bin_dir, 'world-judge'), 'judge', world['regime'], world['load_profile'], str(b['seed']), b['release_rev'],
             repo, digest]
    d = json.loads(subprocess.run(dargv, capture_output=True, timeout=120, env=env, check=True).stdout)
    lam = tgt['target_milli_rps'] / 1000.0
    per = {}
    for t in d['nine_family_targets']:
        per[t['service']] = max(per.get(t['service'], 0.0), t['expected_rps'])
    if len(per) != tgt['service_count'] or d['judgment']['world_bundle_sha256'] != tgt['world_bundle_sha256']:
        raise SystemExit('world-judge does not cover every service of the same world bundle')
    first = tgt['first_eligible_target']
    if first['service'] != b['target'] or abs(first['expected_rps'] - b['expected_rps']) > 1e-9 or len(tgt['eligible_targets']) != b['eligible']:
        raise SystemExit('the regenerated target is not the plan target')
    return {'tgt': tgt, 'v2_target_argv': [os.path.basename(argv[0])] + argv[1:], 'v2_target_sha256_matched': match[0],
            'diagplan_argv': [os.path.basename(dargv[0])] + dargv[1:], 'lam': lam, 'A': sum(per.values()) / lam,
            'per_service_expected_rps': per, 'release_manifest_sha256': open(os.path.join(release, 'RELEASE-MANIFEST.json.sha256')).read().split()[0],
            'bin_sha256': {n: common.sha256_file(os.path.join(bin_dir, n)) for n in ('factory-target', 'world-judge')}}


def v1_q01_f06(amp):
    """Q01-EFFECT / Q01-WINDOWS / Q01-BASELINE values and the outcome of every sealed V1 F06 E2 case (read-only)."""
    rows = []
    for c in amp['cases']:
        q = json.load(open(os.path.join(ROOTS, c['case'], 'evaluator-private', 'P000002', 'q01', 'Q01-VERDICT.json')))
        ch = {x['id']: x for x in q['checks']}
        val = lambda i, k: (ch.get(i, {}).get('values') or {}).get(k)
        rows.append({'case': c['case'], 'outcome': q['outcome'], 'tolerances_sha256': q['tolerances_sha256'],
                     'effect': val('Q01-EFFECT', 'target_non2xx_ratio_delta'), 'effect_s': val('Q01-WINDOWS', 'effect_s'),
                     'baseline_non2xx': val('Q01-BASELINE', 'non2xx_ratio'), 'baseline_rps': val('Q01-BASELINE', 'requests_per_s'),
                     'failed_checks': [x['id'] for x in q['checks'] if x['status'] != 'PASS']})
    return rows


def binom_pass(n, p, crit):
    """P(K/n >= crit), K ~ Bin(n, p) (exact)."""
    k0 = math.ceil(crit * n - 1e-12)
    return sum(math.comb(n, k) * p ** k * (1 - p) ** (n - k) for k in range(k0, n + 1))


def main(argv=None):
    ap = argparse.ArgumentParser()
    g = ap.add_mutually_exclusive_group(required=True)
    g.add_argument('--plan')
    g.add_argument('--dry-run')
    ap.add_argument('--release', default=RELEASE)
    ap.add_argument('--amp', required=True)
    ap.add_argument('--env', required=True)
    ap.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    b = parse_plan(a.plan) if a.plan else parse_dry_run(a.dry_run)
    wf = world_facts(b, a.release)
    tgt = wf['tgt']
    amp = common.read_json(a.amp)
    if set(amp['families']) != {'F06'}:
        raise SystemExit('--amp must be the F06 amplification record')
    q = v1_q01_f06(amp)
    eff = sorted(r['effect'] for r in q)
    effs = sorted(r['effect_s'] for r in q)
    if any(r['tolerances_sha256'] != ACCEPTANCE['q01']['sha256'] for r in q):
        raise SystemExit('a V1 F06 Q01 record is not judged under ddf3e512')
    emin, emed, wmin = eff[0], eff[len(eff) // 2], effs[0]
    fam, hr = amp['families']['F06'], amp['families']['F06']['healthy_ratio']
    m_t = b['expected_rps'] / wf['lam']
    amp_src = 'V1-F06-AMPLIFICATION.json (sha256 %s): guard v4 ledgers of %d sealed V1 F06 E2 stages + %d traffic captures' % (
        common.sha256_file(a.amp), len(amp['cases']), len(amp['stages']) - len(amp['cases']))
    qsrc = 'V1 Q01 v2 verdicts (evaluator-private/P000002/q01/Q01-VERDICT.json) of the %d sealed V1 F06 cases' % len(q)
    rel = 'release %s %s' % (b['release_rev'][:12], '%s')
    mi = {'relationship': 'single',
          'world': {'sum_http_mult': N(round(wf['A'], 6), 'ESTIMATE', rel % 'world-judge judge: sum(per-service expected rps) / target rate '
                                       '(reproduces signed V1 preflight A 3/3)'),
                    'safe_peak_rps': N(tgt['safe_peak_milli_rps'] / 1000.0, 'ESTIMATE', rel % 'factory-target safe_peak_milli_rps'),
                    'regime': tgt['world']['regime']},
          'healthy': {'internal_realized_over_planned': N(hr['max'], 'MEASURED', amp_src + '; pre-fault internal / signed L, max (%s)' % hr['argmax'])},
          'members': {'a': {
              'http_mult': N(round(m_t, 6), 'ESTIMATE', rel % 'factory-target target expected_rps / target_milli_rps'),
              'ops_per_entry': N(round(m_t, 6), 'ESTIMATE', 'the F06 signal is the target HTTP request ratio: own series = target requests'),
              'amplification': {'family': {'n': fam['amp_fault']['n'], 'regime': 'small_sparse', 'class_id': 'F06',
                                           'fault': N(fam['amp_fault']['max'], 'MEASURED', amp_src + ', argmax ' + fam['amp_fault']['argmax']),
                                           'removal': N(fam['amp_removal']['max'], 'MEASURED', amp_src + ', argmax ' + fam['amp_removal']['argmax'])}},
              'baseline': {'op_sd': N(round(math.sqrt(emin * (1 - emin)), 6), 'MEASURED',
                                      'Bernoulli sd of a target request at the smallest V1 effect %.4f (%s); V1 baseline non2xx 0 in %d/%d' % (
                                          emin, qsrc, sum(1 for r in q if r['baseline_non2xx'] == 0), len(q))),
                           'effect': N(emin, 'MEASURED', 'smallest Q01-EFFECT target_non2xx_ratio_delta, ' + qsrc + ' (median %.4f)' % emed),
                           'criterion': N(0.12, V1, 'C12 Q01 v2 ddf3e512 F-BAD-DEPLOY effect (cited, unchanged)')},
              'retry_per_load': N(0.1384, V1, FACTORS + ' E2 F06 retry_per_load')}},
          'guard_reference': {'ingress_burst': N(1.344, V1, FACTORS + ' E2 F06 ingress_burst'),
                              'ingress_quantum': N(0.15, V1, 'lr_traffic_budget.py INGRESS_QUANTUM'),
                              'spans_per_request': N(3.6011, 'MEASURED', FACTORS + ' spans_per_request'),
                              'startup_equiv_s': N(1407.82 - 720.0, V1, FACTORS + ' E1 cumulative_s minus the 720 s window'),
                              'queue_depth': N(3.6, V1, FACTORS + ' E2 F06 queue_depth_max')},
          'v1_reference': {'factor_internal': {'a': N(2.6787, V1, FACTORS + ' E2 F06 internal')},
                           'rho_internal': {'a': N(1.0, V1, 'records/p3_d10_rho.json default (F06 has no row)')},
                           'e3_stressed_max': N(1.0, V1, 'P3-D10 single stage: stressed fraction < 1'),
                           'stress': N(1.25, V1, 'P3-D10'), 'floor_rps': N(1.15, V1, 'lr_traffic_budget.py MIN_TARGET_RPS_PLANNED')},
          'window_s': N(720.0, V1, 'episodeharness ObservationWindow 12 min (release 2244f550623d)'),
          'onset': {'fault_offset_s': [180, 300], 'ttl_s': 240, 'source': 'release scenario.go NewE2 schedule(3m, 4m) + FactoryFaultVersion '
                    '(FactoryFaultMinPreInjection 180 s); onset.go bounds [0, 720-120-60-420] = [0, 120] s'},
          'acceptance': ACCEPTANCE}
    steps = [{'step_id': 'a', 'family': 'F06', 'offset_s': 180.0, 'ttl_s': 240.0, 'effect_window_s': round(wmin, 6)}]
    safety = {'ceilings': {k: N(v, V1, 'guard v4 (guardbridge.go Ceilings, pin bdaf7c99); (S) V2-SC-1 r3 section 0') for k, v in cb.GUARD_V4_CEILINGS.items()},
              'abort_policy': {'interval_s': 15, 'consecutive': 2, 'mem_available_floor_gib': 4, 'disk_floor_gib': 12,
                               'source': 'guard v4 GUARD_STARTED thresholds (unchanged)'},
              'invariants': {
                  'class': 'SAFETY (S), class A: non-negotiable, closed list, tighten-only (V2-SC-1 r3 section 0; sha256 %s, adopted by '
                           'GO %s)' % (common.sha256_file(SC1), common.sha256_file(SC1_GO)),
                  'host_gate_at_case_start': {'mem_available_min_gib': N(50, V1, 'V1 HOST_GATE_DEFAULTS'), 'balloon_kb_max': N(0, V1, 'V1 HOST_GATE_DEFAULTS'),
                                              'nodes_ready': N(3, V1, 'V1 HOST_GATE_DEFAULTS'), 'disk_free_min_gib': N(50, V1, 'V1 HOST_GATE_DEFAULTS'),
                                              'git_lock_in_protected_repos': 'none', 'held_start_max_s': N(1800, 'DECLARED', 'V2-SC-1 r3 section 0 (S)')},
                  'guard_v4_pin': 'bdaf7c99ef3580ee55430c0d5fab3f59ed567b5fcb6d14a9c54ce07ad1ea0102',
                  'resource_admission': 'resources.assess floored at resource_envelope.prior (re-run at case start)',
                  'f06_images': 'release good/bad digests + IMAGE-VERIFY / NODES-VERIFY (NODES-VERIFY must exist before the plan is written)',
                  'remediation_allowlist': 'R-REM-1 1b: catalogued rollout_undo only, namespace arena-<episode-id>',
                  'wall_clock_s': {'gate_a_max': N(4196, V1, 'V2-SC-1 r3'), 'e2_max': N(3599, V1, 'V2-SC-1 r3'),
                                   'gate_a_to_e2_gap': [N(125, V1, 'Q01 min 120 s + 5 s'), N(1800, 'DECLARED', 'V2-SC-1 r3 section 0 (S): Gate-A->E2 gap maximum')]},
                  'cleanup_stop_writer_seed': 'mandatory namespace destroy; V2 STOP and V1 STOP polled; V1 + V2 writer locks; V2 seed ledger, '
                                              'one seed per episode, never reused'}}
    policy = {'band': None, 'effect_test': 'acceptance_threshold',
              'executor': {'plans': 'fixed', 'fixed_rps': N(wf['lam'], 'ESTIMATE', rel % 'factory-target target_milli_rps (the world LOW plan, '
                                                         '0.25 x safe peak); the plan front-door rate'),
                           'min_rps': N(0.25, V1, 'worldgen smallest closed load-profile plan'),
                           'max_rps': N(3.0, V1, 'guard ingress_rps_max (M1 traffic-ceiling rule)')}}
    env = common.read_json(a.env)
    rec = cb.build(env, prof.builtin_profiles()['small-sparse'], steps, mi, safety, policy,
                   contract_id='run1-f06-%s-s%d' % (b['case'], b['seed']))
    # informational: the significance-test variant and the exact pass probability of the cited Q01 effect criterion
    sig = cb.build(env, prof.builtin_profiles()['small-sparse'], steps, mi, safety, dict(policy, effect_test='significance'))
    n_eff = int(math.floor(b['expected_rps'] * wmin))
    info = {'q01_effect_pass_probability': {'n_target_requests_in_effect_window': n_eff, 'window_s': wmin,
                                            'at_min_v1_effect': binom_pass(n_eff, emin, 0.12), 'at_median_v1_effect': binom_pass(n_eff, emed, 0.12)},
            'significance_variant': {'verdict': sig['verdict'], 'binding': sig['binding'],
                                     'n_required': sig['members']['a']['power_requirements']['effect_test']['n_significance'],
                                     'note': 'a one-sided alpha 0.05 test (needs lambda >= ~1.514 rps on this world; its fixed LOW plan is 1.136) that the effect exceeds 0.12 is NOT the Class B acceptance (Q01 is a '
                                             'registered point criterion); reported for the reviewer only'},
            'v1_f06_q01': q, 'v1_f06_q01_outcomes': {o: sum(1 for r in q if r['outcome'] == o) for o in sorted({r['outcome'] for r in q})},
            'known_acceptance_risk': 'V1 F06 Q01 v2 REJECTs are non-effect checks (POST-RECOVERY scrape-phase sensitivity; one RECOVERY): '
                                     'they do not depend on the planned workload and are not a contract parameter'}
    body = {k: v for k, v in rec.items() if k != 'content_sha256'}
    sci = {k: v for k, v in body.items() if k not in ('capacity',)}
    sci['scope'] = {k: v for k, v in sci['scope'].items() if k != 'environment_sha256'}
    out = dict(body, informational=info, scientific_sha256=common.sha256_obj(sci),
               binds={'plan_source': b['source'], 'plan_path': b['path'], 'plan_sha256': b['plan_sha256'], 'plan_file_sha256': b['file_sha256'],
                      'case': b['case'], 'seed': b['seed'], 'release_rev': b['release_rev'], 'target': b['target'],
                      'episode_id': b['episode_id'], 'gate_a_episode_id': b['gate_a_episode_id'],
                      'v2_target_sha256': b['v2_target_sha256'], 'v2_target_regenerated': wf['v2_target_sha256_matched'],
                      'v2_target_argv': wf['v2_target_argv'], 'diagplan_argv': wf['diagplan_argv'], 'release_bin_sha256': wf['bin_sha256'],
                      'release_manifest_sha256': wf['release_manifest_sha256'], 'skipped_candidates': b['skipped'], 'plan_blockers': b['blockers'],
                      'environment_record': {'path': a.env, 'sha256': common.sha256_file(a.env)},
                      'amplification_record': {'path': a.amp, 'sha256': common.sha256_file(a.amp)},
                      'per_service_expected_rps': wf['per_service_expected_rps'],
                      'freeze': 'the FINAL contract is this tool run with --plan <written PLAN.json> and the same --amp/--env; it is byte-identical '
                                'on re-run, and its scientific_sha256 equals this DRAFT\'s iff the written plan keeps this world, target, rate '
                                'and schedule'})
    if b['source'] == 'DRY_RUN':
        out['status'] = 'DRAFT'
    if b.get('pins'):
        out['binds']['plan_pins'] = b['pins']
    final = common.stamp(cb._finite(out))
    raw = (json.dumps(final, indent=1, sort_keys=True) + '\n').encode()
    with open(a.out, 'wb') as f:
        f.write(raw)
    md = a.out[:-5] + '.md' if a.out.endswith('.json') else a.out + '.md'
    lines = ['# Run 1 F06 experiment contract (%s)' % final['status'], '', '```', cb.contract_text(final), '```', '',
             '- binds: %s plan sha256 `%s` (case %s, seed %d, target %s, release %s); V2-TARGET `%s` regenerated (%s)' % (
                 b['source'], b['plan_sha256'], b['case'], b['seed'], b['target'], b['release_rev'][:12], b['v2_target_sha256'][:12],
                 wf['v2_target_sha256_matched']),
             '- content_sha256 `%s`; scientific_sha256 `%s`' % (final['content_sha256'], final['scientific_sha256']),
             '- Class B acceptance cited unchanged: Q01 v2 `ddf3e512`, DQ v4 `a6da8a50`, FRESHNESS-POLICY-V1 `3bc1eeb3`, trace check '
             '`218f2d7a`, R-REM-1 checker `05030e7f` (catalogue `fe5f7fc3`), FO-1 r2 `d0ec42f0`; dispositions cited in acceptance.dispositions',
             '- Q01-EFFECT pass probability at the plan rate: %.4f (min V1 effect), %.4f (median); %d target requests in %.1f s' % (
                 info['q01_effect_pass_probability']['at_min_v1_effect'], info['q01_effect_pass_probability']['at_median_v1_effect'], n_eff, wmin),
             '- significance variant (informational, not the acceptance): %s' % sig['verdict'],
             '- freeze: ' + out['binds']['freeze'],
             '- FINAL command (repo ops/factory/v2 at this tool\'s commit): `nice python3 -I -B ops/factory/v2/tools/run1_f06_contract.py '
             '--plan ~/day9-ops/factory-v2/smoke/%s/PLAN.json --amp %s --env %s --out ~/day9-ops/factory-v2/approved/RUN1-F06-EXPERIMENT-CONTRACT.json`' % (
                 b['case'], a.amp, a.env)]
    with open(md, 'w') as f:
        f.write('\n'.join(lines) + '\n')
    print(cb.contract_text(final))
    print('content_sha256', final['content_sha256'], 'scientific_sha256', final['scientific_sha256'], 'file', sha_bytes(raw))


if __name__ == '__main__':
    main()
