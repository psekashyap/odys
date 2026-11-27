"""F03-C4-V2: the F03 (F-ERROR-RATE) V2 C4 rule, version 2 (re-drafted with the derived F03-C check of families/f03.py).

INERT until ~/day9-ops/factory-v2/approved/LIFT-F03-C4-V2.json verifies (rules/lift.py). Without it the F03 re-block (U123;
investigation 663007df report 49e6fc6e; V2-APPROVAL-DECISION-1 A8) stands and admission reports AUTHORIZATION_REQUIRED. The lift
itself stays an operator decision; version 2 changes the rule's sha256, so a lift drafted for version 1 does not verify.

  C (governing)            the realised-fraction consistency check F03-C of the FROZEN F03 design (families/f03.py design / judge,
                           pinned by its content_sha256): an exact binomial test at the fixed share alpha_C = alpha_fw / m of the
                           episode budget (m = 3: C, and the Holm pair E / R over the remaining 2 alpha_fw / 3). At the realised n
                           the case FAILs when min(P(X <= k | p), P(X >= k | p_hi)) <= alpha_C / 4 (p = error_ppm / 1e6, p_hi the
                           measured-baseline upper bound composed with p); the band is therefore set by alpha_C and the realised n,
                           never by a fixed tolerance. INCONCLUSIVE when the power at the design's minimum miscalibration is below
                           the policy power; an INCONCLUSIVE case never re-blocks and never qualifies.
  false re-block bound     an exact injector is falsely FAILed by C with probability <= alpha_C (alpha_fw / 3), so a false
                           permanent re-block cannot reach alpha_fw.
  V1 reference             the registered C4 band |k/n - p| <= 0.05 (factory_release.F03_FIRST_CASE_ACCEPTANCE, sha256 4c19f342,
                           still verified unchanged), its exact false-fail rate alpha(n) and the 0.85 % floor n_min = 710 are
                           reported beside every case as V1_REFERENCE labels only: they never set, floor, veto or re-block.
  power (refuse-only, pre-sign)
                           from the frozen design: the target's n_pred (planned rate x effect window) must reach the design's
                           n_required for C; no design = no admission (fail closed). The V1 floor is disclosed, never applied.
  FAIL ledger              C4 FAIL #1 is lr-d3-p23 (V1, unchanged). ANY V2 F03-C FAIL is the second and re-blocks F03 PERMANENTLY for
                           V2 (write-once REBLOCK record under <store>/registry/f03-c4v2/; admission refuses every F03 step and
                           registry.Registry every F03 attempt; no reviewer or operator lift within V2). A failing case is recorded,
                           never refit, never counted toward qualification (an F03 QUALIFIED result needs this ledger's PASS row).
  tripwire (refuse-only)   per p: |pooled k/N - p| > 3 sqrt(phi p (1 - p) / N), phi = max(1, sum z^2 / cases), pooled over every
                           C13-era F03 case (the 5 sealed V1 cases + every recorded V2 case); a breach re-blocks permanently.

CLI (offline, read-only except a scratch store):
  python3 -I -B ops/factory/v2/rules/f03_c4v2.py rule
  python3 -I -B ops/factory/v2/rules/f03_c4v2.py floor [--p 0.5] [--level 0.0085]
  python3 -I -B ops/factory/v2/rules/f03_c4v2.py retro          (the 5 sealed V1 F03 cases, recomputed read-only)
  python3 -I -B ops/factory/v2/rules/f03_c4v2.py state --store <dir>
"""
import glob
import hashlib
import importlib.util
import json
import math
import os
import re
import sys

if __package__ in (None, ''):   # run as a script
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
    import v2.rules  # noqa: F401
    __package__ = 'v2.rules'

from .. import common, contract_builder as cb, measurement
from . import lift

RULE_ID = 'F03-C4-V2'
LIFT_ID = 'F03-C4-V2'
FAMILY = 'F03'
ACTUATOR = 'F-ERROR-RATE'
HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(HERE))
RELEASE_PY = os.path.join(FACTORY, 'records', 'factory_release.py')
ACCEPTANCE_SHA256 = '4c19f3427840f0514f8908fd0526bcc262bdbcc5e66f3d6a3c0f142ea0ab1b28'
DOSSIER = os.path.join(lift.V2_ROOT, 'proposals', 'F03-V2-RESOLUTION.PROPOSED.md')
_LR = os.path.join(lift.H, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1')
_ROOTS = os.path.join(lift.H, 'day9-live-roots', 'LOCAL-RESEARCH-V1')

RULE = {
    'rule_id': RULE_ID, 'family': FAMILY, 'actuator': ACTUATOR, 'version': 2,
    'nature': 'version 2: the governing C is the derived F03-C of the frozen F03 design (alpha_C fixed share, band from alpha_C and '
              'the realised n); the +-0.05 C4 band is a V1 reference only; re-block semantics kept (any V2 C FAIL is permanent); '
              'refuse-only power from the design and the pooled-calibration tripwire; nothing is refit after a result',
    'c4': {'governing': 'F03-C of families/f03.py judge(design, service, k, n): exact binomial, FAIL when min(P(X <= k | p), '
                        'P(X >= k | p_hi)) <= alpha_C / 4, alpha_C = alpha_fw / m of the frozen design; INCONCLUSIVE when the power at '
                        'the design minimum miscalibration < policy power',
           'design': 'the frozen F03 design record (content_sha256 verified) the case was planned and signed under',
           'p': 'error_ppm / 1e6',
           'false_reblock_bound': 'an exact injector is falsely FAILed with probability <= alpha_C (< alpha_fw)',
           'v1_reference': {'acceptance_block_sha256': ACCEPTANCE_SHA256, 'tolerance_non2xx': 0.05, 'governing': False,
                            'use': 'reported beside each case (V1_REFERENCE label); never sets, floors, vetoes or re-blocks'}},
    'false_fail_level': {'value': 0.0085, 'provenance': 'V1_REFERENCE',
                         'source': 'F03-V2-RESOLUTION.PROPOSED.md section 3 item 2 (the V1 +-0.05 band false-fail rate 0.85 %); disclosure only'},
    'floor': 'power from the frozen design: n_pred (planned target rate x effect window) >= n_required[C] of the design; the V1 floor '
             'n_min (sup alpha(n >= n_min) <= 0.85 %) is disclosed as a V1 reference',
    'fail_ledger': {'initial': [{'case': 'lr-d3-p23', 'k': 312, 'n': 564, 'ratio': 0.5532, 'status': 'FAIL', 'scope': 'V1',
                                 'source': 'proposals/PRODUCTION-CONTINUOUS-V1/g8/work/f03-acceptance-lr-d3-p23.json 88be9d68'}],
                    'reblock': 'any V2 F03-C FAIL (the second FAIL) re-blocks F03 permanently for V2; no lift within V2'},
    'tripwire': {'k_sigma': 3.0, 'phi': 'max(1, sum z^2 / cases) per p', 'pool': 'every C13-era F03 case (V1 sealed + V2 recorded)'},
}
RULE_SHA256 = common.sha256_obj(RULE)

# The 5 sealed C13-era V1 F03 cases (k / n recomputed from the sealed Q01 windows; dossier section 2). They enter the refuse-only
# tripwire pool; they set no threshold.
V1_CASES = {
    'lr-d2-p17': {'k': 715, 'n': 1415, 'p': 0.5, 'campaign': 'FACTORY-PV1-PROD-1-C13'},
    'lr-d3-p04': {'k': 420, 'n': 821, 'p': 0.5, 'campaign': 'FACTORY-PV1-PROD-S02-C13'},
    'lr-d3-p20': {'k': 323, 'n': 675, 'p': 0.5, 'campaign': 'FACTORY-PV1-PROD-S02-C13'},
    'lr-d3-p23': {'k': 312, 'n': 564, 'p': 0.5, 'campaign': 'FACTORY-PV1-PROD-S04-C13'},
    'lr-d3-p24': {'k': 385, 'n': 785, 'p': 0.5, 'campaign': 'FACTORY-PV1-PROD-S04-C13'},
}
V1_REFERENCE = {'provenance': 'V1_REFERENCE', 'dossier_floor_n': 700, 'dossier_sup_alpha_n_ge_700': 0.0085,
                'note': 'the dossier rounds sup alpha(n >= 700) = alpha(709) = 0.8520 % to 0.85 %; the declared level 0.85 % derives 710'}


class RuleError(ValueError):
    pass


# ------------------------------------------------------------------ registered acceptance (class B)

def acceptance_block(path=RELEASE_PY):
    """(block, problems) of the registered F03 acceptance block; a block other than the pinned sha refuses (class B)."""
    try:
        s = importlib.util.spec_from_file_location('f03c4v2_release', path)
        m = importlib.util.module_from_spec(s)
        s.loader.exec_module(m)
        blk = m.F03_FIRST_CASE_ACCEPTANCE
    except Exception as e:   # noqa: BLE001 - fail closed on any load problem
        return None, ['the registered F03 acceptance block is not loadable from %s: %s' % (path, e)]
    sha = hashlib.sha256(json.dumps(blk, sort_keys=True, separators=(',', ':')).encode()).hexdigest()
    p = []
    if sha != ACCEPTANCE_SHA256:
        p.append('the registered F03 acceptance block hashes to %s, not the pinned %s (class B is immutable)' % (sha[:12], ACCEPTANCE_SHA256[:12]))
    if blk.get('tolerance_non2xx') != RULE['c4']['v1_reference']['tolerance_non2xx']:
        p.append('tolerance_non2xx %r is not %r' % (blk.get('tolerance_non2xx'), RULE['c4']['v1_reference']['tolerance_non2xx']))
    return blk, p


# ------------------------------------------------------------------ statistics

def alpha(n, p, tol=RULE['c4']['v1_reference']['tolerance_non2xx']):
    """Exact binomial false-fail rate of the C4 band at n target calls for an exact injector."""
    return measurement.binom_tail_outside(int(n), float(p), float(tol))


def derive_floor(p, tol=RULE['c4']['v1_reference']['tolerance_non2xx'], level=None):
    """n_min: the smallest n0 with sup_{n >= n0} alpha(n) <= level. Exact scan over [1, N_H]; beyond N_H, Hoeffding
    P(|X/n - p| > tol) <= 2 exp(-2 n tol^2) <= level bounds the sup."""
    level = float(level if level is not None else RULE['false_fail_level']['value'])
    if not 0 < level < 1 or not 0 < p < 1 or not 0 < tol < 1:
        raise RuleError('level %r, p %r, tol %r out of range' % (level, p, tol))
    n_h = int(math.ceil(math.log(2.0 / level) / (2 * tol * tol)))
    vals = [None] + [alpha(n, p, tol) for n in range(1, n_h + 1)]
    n0 = 1
    for n in range(n_h, 0, -1):
        if vals[n] > level:
            n0 = n + 1
            break
    sup = max(vals[n0:]) if n0 <= n_h else 2 * math.exp(-2 * n_h * tol * tol)
    arg = max(range(n0, n_h + 1), key=lambda n: vals[n]) if n0 <= n_h else None
    return {'n_min': n0, 'level': level, 'p': p, 'tol': tol, 'sup_alpha_n_ge_n_min': sup, 'argsup': arg,
            'alpha_at_n_min_minus_1': vals[n0 - 1] if n0 > 1 else None, 'hoeffding_from_n': n_h,
            'hoeffding_bound_at_n_h': 2 * math.exp(-2 * n_h * tol * tol),
            'proof': 'exact alpha(n) over [1, %d]; Hoeffding 2 exp(-2 n tol^2) <= level for n >= %d' % (n_h, n_h)}


def judge_c4(k, n, p, tol=RULE['c4']['v1_reference']['tolerance_non2xx'], floor=None):
    """The V1 REFERENCE C4 band on realised counts (k non-2xx of n target calls), with alpha(n): a label beside the governing
    F03-C (judge_c); it never re-blocks, floors or vetoes anything."""
    if not isinstance(n, int) or isinstance(n, bool) or n <= 0 or not isinstance(k, int) or not 0 <= k <= n:
        return {'status': 'MISSING', 'reason': 'counts k=%r n=%r are not valid' % (k, n)}
    r = k / n
    fl = floor or derive_floor(p, tol)
    return {'status': 'FAIL' if abs(r - p) > tol + 1e-12 else 'PASS', 'k': k, 'n': n, 'ratio': r, 'p': p, 'tolerance': tol,
            'z': (r - p) / math.sqrt(p * (1 - p) / n), 'alpha_n': alpha(n, p, tol), 'n_min': fl['n_min'],
            'below_power_floor': n < fl['n_min'],
            'disclosure': 'exact false-fail rate alpha(%d) = %.4f %% for an exact injector' % (n, 100 * alpha(n, p, tol))}


def design_problems(design, service=None):
    """[] when design is a stamped F03 design record (families/f03.py) carrying the target service; otherwise the reasons."""
    if not isinstance(design, dict) or not common.verify_stamp(design):
        return ['the F03 design is missing or its content_sha256 does not verify (the frozen design governs C)']
    if service is not None and not [r for r in design.get('targets') or [] if r.get('service') == service]:
        return ['the F03 design %s names no target %r' % (design['content_sha256'][:12], service)]
    return []


def judge_c(design, service, k, n):
    """The governing F03-C on realised counts under the frozen design (families/f03.py judge): PASS / FAIL / INCONCLUSIVE with its
    exact tail probability, level alpha_C / 4 and power at n; k, n, p carried for the ledger and the tripwire."""
    if not isinstance(n, int) or isinstance(n, bool) or n <= 0 or not isinstance(k, int) or not 0 <= k <= n:
        return {'status': 'MISSING', 'reason': 'counts k=%r n=%r are not valid' % (k, n)}
    why = design_problems(design, service)
    if why:
        raise RuleError('; '.join(why))
    from ..families import f03
    c = f03.judge(design, service, k, n, k, n)['F03-C']
    return dict(c, k=k, n=n, p=design['mechanism']['p'], design_sha256=design['content_sha256'], service=service,
                alpha_c=design['family_wise']['alpha_c'], check='F03-C (derived; governing)')


def tripwire(cases, k_sigma=RULE['tripwire']['k_sigma']):
    """cases: [{'id', 'k', 'n', 'p'}]. Per p: pooled offset vs 3 sqrt(phi p (1-p) / N). Any group over the bound trips."""
    groups = {}
    for c in cases:
        groups.setdefault(float(c['p']), []).append(c)
    out = {'tripped': False, 'groups': []}
    for p, cs in sorted(groups.items()):
        K, N = sum(c['k'] for c in cs), sum(c['n'] for c in cs)
        z2 = sum(((c['k'] / c['n'] - p) / math.sqrt(p * (1 - p) / c['n'])) ** 2 for c in cs)
        phi = max(1.0, z2 / len(cs))
        bound = k_sigma * math.sqrt(phi * p * (1 - p) / N)
        off = abs(K / N - p)
        g = {'p': p, 'cases': len(cs), 'K': K, 'N': N, 'pooled': K / N, 'offset': off, 'sum_z2': z2, 'phi': phi, 'bound': bound,
             'tripped': off > bound}
        out['groups'].append(g)
        out['tripped'] = out['tripped'] or g['tripped']
    return out


def screen_power(inputs, p):
    """Pre-sign power from the FROZEN F03 design (inputs['design'], inputs['service']): the target's n_pred must reach the design's
    n_required for C. No design = CANNOT_MEET (fail closed). The V1 floor (+-0.05 band, 0.85 %) is disclosed, never applied."""
    out = {'rule_id': RULE_ID, 'rule_sha256': RULE_SHA256, 'verdict': 'CANNOT_MEET', 'reasons': []}
    d, svc = (inputs or {}).get('design'), (inputs or {}).get('service')
    why = design_problems(d, svc)
    if why:
        out['reasons'] += ['%s: n cannot be sized without it (fail closed)' % x for x in why]
        return out
    (row,) = [r for r in d['targets'] if r['service'] == svc]
    if abs(float(d['mechanism']['p']) - float(p)) > 1e-12:
        out['reasons'].append('the step p %r is not the design p %r' % (p, d['mechanism']['p']))
        return out
    n_pred, n_req = (row.get('n_pred') or {}).get('C'), (row.get('n_required') or {}).get('C')
    fl = derive_floor(p)
    out.update(n_pred=n_pred, n_required=n_req, design_sha256=d['content_sha256'], service=svc,
               v1_reference={'n_min': fl['n_min'], 'level': fl['level'], 'governing': False,
                             'alpha_at_n_pred': alpha(max(1, int(math.floor(n_pred or 1))), p)})
    if not isinstance(n_pred, (int, float)) or not isinstance(n_req, (int, float)):
        out['reasons'].append('the design carries no n_pred / n_required for C at %s (fail closed)' % svc)
    elif n_pred < n_req:
        out['reasons'].append('n_pred %.1f < the design n_required[C] %s at %s (alpha_C %.4g, power %.2f): CANNOT_MEET'
                              % (n_pred, n_req, svc, d['family_wise']['alpha_c'], d['policy']['power']))
    if not out['reasons']:
        out['verdict'] = 'PASS'
    return out


# ------------------------------------------------------------------ counts from a sealed stage (read-only)

def counts_from_export(export_dir, service, a, b):
    """(k, n) target non-2xx / all over [a, b] from <export>/http_requests_total.json (counter increase per series, resets from 0)."""
    path = os.path.join(export_dir, 'http_requests_total.json')
    doc = common.read_json(path)
    tot = bad = 0.0
    nser = 0
    for s in doc['data']['result']:
        if (s.get('metric') or {}).get('service') != service:
            continue
        x, _ = measurement.increase(s.get('values') or [], a, b)
        if x is None:
            continue
        nser += 1
        tot += x
        if not str(s['metric'].get('status', '')).startswith('2'):
            bad += x
    if not nser or tot <= 0:
        raise RuleError('no target request in the window')
    return int(round(bad)), int(round(tot))


def v1_case_counts(case_id, lr=_LR, roots=_ROOTS):
    """The sealed V1 counts of one C13 F03 case, by the registered acceptance tool's window definition (read-only)."""
    from . import f02_mta1
    c = V1_CASES[case_id]
    camp = common.read_json(os.path.join(lr, 'approved', 'factory', c['campaign'], 'CAMPAIGN.json'))
    pre = common.read_json(os.path.join(lr, 'approved', 'factory', c['campaign'], 'preflight', '%s.preflight.json' % case_id))
    fault = [s for s in pre['traffic_budget']['slots'] if s.get('episode_mode') == 'CONTROLLED_FAULT']
    e2 = os.path.join(roots, case_id, 'episodes', fault[0]['production_id'])
    tg = common.read_json(e2 + '/plan/targets.json')['episode']['faults'][ACTUATOR]
    man = common.read_json(sorted(glob.glob(e2 + '/run/dataset/*.json'))[0])
    f = [x for x in man['phases']['faults'] if x.get('fault_id') == ACTUATOR][0]
    fw = common.read_json(camp['q01']['path'])['families'][ACTUATOR]['effect_window']
    anchor = {'applied': f02_mta1.parse_ts(f['applied_at']), 'cleared': f02_mta1.parse_ts(f['cleared_at'])}
    a, b = anchor[fw['from']] + fw['start_offset_seconds'], anchor[fw['to']] + fw['end_offset_seconds']
    k, n = counts_from_export(e2 + '/prometheus-export', tg['service'], a, b)
    return {'case': case_id, 'k': k, 'n': n, 'p': float(tg['params']['error_ppm']) / 1e6, 'window': [a, b], 'window_s': b - a,
            'service': tg['service']}


# ------------------------------------------------------------------ FAIL ledger and permanent re-block

def _dir(store):
    return os.path.join(store or lift.V2_ROOT, 'registry', 'f03-c4v2')


def _slug(x):
    return re.sub(r'[^A-Za-z0-9._-]', '_', str(x))[:80]


def _rows(store, prefix):
    d = _dir(store)
    out = []
    for n in sorted(os.listdir(d)) if os.path.isdir(d) else ():
        if n.startswith(prefix) and n.endswith('.json'):
            r = common.read_json(os.path.join(d, n))
            if not common.verify_stamp(r):
                raise RuleError('%s/%s does not verify (edited): fail closed' % (d, n))
            out.append(dict(r, _path=os.path.join(d, n)))
    return out


def pool(store):
    """Every C13-era F03 case for the tripwire: the 5 sealed V1 cases + every recorded V2 C4 outcome."""
    cs = [dict(v, id=k, scope='V1') for k, v in sorted(V1_CASES.items())]
    cs += [{'id': r['case_id'], 'k': r['c4']['k'], 'n': r['c4']['n'], 'p': r['c4']['p'], 'scope': 'V2'}
           for r in _rows(store, 'C4-') if r['c4'].get('status') in ('PASS', 'FAIL', 'INCONCLUSIVE')]
    return cs


def state(store):
    """{'reblocked', 'fail_count' (V1 FAIL #1 included), 'reblocks', 'v2_outcomes', 'tripwire'}. Never lifts anything."""
    try:
        rb, c4 = _rows(store, 'REBLOCK-'), _rows(store, 'C4-')
        tw = tripwire(pool(store))
    except (OSError, ValueError, RuleError) as e:
        return {'reblocked': True, 'reasons': ['the F03 C4 ledger is unreadable: %s (fail closed)' % e]}
    fails = [r for r in c4 if r['c4'].get('status') == 'FAIL']
    why = ['permanent V2 re-block %s: %s' % (os.path.basename(r['_path']), r['reason']) for r in rb]
    if fails and not rb:
        why.append('V2 C4 FAIL recorded without its re-block record: re-blocked (fail closed)')
    if tw['tripped']:
        why.append('pooled-calibration tripwire breached: %s' % [g for g in tw['groups'] if g['tripped']])
    return {'reblocked': bool(why), 'reasons': why, 'fail_count': len(RULE['fail_ledger']['initial']) + len(fails),
            'reblocks': [r['_path'] for r in rb], 'v2_outcomes': [{'case': r['case_id'], 'seed': r['seed'], 'status': r['c4']['status']}
                                                                 for r in c4], 'tripwire': tw}


def record_c4(store, case_id, seed, k, n, p, sources=None, design=None, service=None):
    """Record a V2 F03 case's outcome (write-once): the governing F03-C of the frozen design (judge_c) and the V1 reference band
    beside it. A C FAIL (or a tripwire breach) writes the permanent REBLOCK record; INCONCLUSIVE never re-blocks."""
    d = _dir(store)
    if any(lift.under(d, x) for x in lift.PROTECTED):
        raise RuleError('refusing to write under a protected V1 root')
    if case_id in V1_CASES:
        raise RuleError('%s is a V1 case: V1 outcomes are never re-recorded in V2' % case_id)
    why = design_problems(design, service)
    if why:
        raise RuleError('a V2 F03 outcome is judged by the frozen design: ' + '; '.join(why))
    if abs(float(design['mechanism']['p']) - float(p)) > 1e-12:
        raise RuleError('p %r is not the design p %r' % (p, design['mechanism']['p']))
    os.makedirs(d, exist_ok=True)
    blk, bp = acceptance_block()
    if bp:
        raise RuleError('; '.join(bp))
    c4 = judge_c(design, service, k, n)
    ref = dict(judge_c4(k, n, p, blk['tolerance_non2xx']), provenance='V1_REFERENCE', governing=False)
    rec = common.stamp({'schema': common.schema('f03-c4v2-outcome'), 'rule_id': RULE_ID, 'rule_sha256': RULE_SHA256,
                        'case_id': case_id, 'seed': seed, 'c4': c4, 'c4_v1_reference': ref, 'sources': sources or {},
                        'recorded_at': common.utcnow(),
                        'policy': 'recorded, never refit; a FAIL is never counted toward qualification'})
    path = os.path.join(d, 'C4-%s.json' % _slug(case_id))
    try:
        common.write_once(path, rec)
    except FileExistsError:
        raise RuleError('%s exists (write once)' % path)
    out = {'outcome': path, 'c4': c4, 'reblock': None}
    reason = None
    if c4['status'] == 'FAIL':
        reason = ('V2 C4 FAIL on %s (F03-C: k/n %d/%d = %.4f vs p %.2f, exact tail %.3g <= alpha_C / 4 = %.3g, design %s): C4 FAIL '
                  '#%d; F03 is re-blocked permanently for V2' % (case_id, k, n, c4['ratio'], p, c4['tail_p'], c4['level'],
                                                                  c4['design_sha256'][:12],
                                           len(RULE['fail_ledger']['initial']) + 1 + sum(1 for r in _rows(store, 'C4-') if r['c4'].get('status') == 'FAIL' and r['case_id'] != case_id)))
    else:
        tw = tripwire(pool(store))
        if tw['tripped']:
            reason = 'pooled-calibration tripwire breached after %s: %s' % (case_id, [g for g in tw['groups'] if g['tripped']])
    if reason:
        rb = common.stamp({'schema': common.schema('f03-c4v2-reblock'), 'rule_id': RULE_ID, 'rule_sha256': RULE_SHA256,
                           'case_id': case_id, 'outcome_sha256': rec['content_sha256'], 'reason': reason, 'at': common.utcnow(),
                           'permanent': 'no F03 plan, sign, attempt or qualification for the rest of V2; no reviewer or operator lift '
                                        'within V2; only a new pre-registered contract may revisit it'})
        rp = os.path.join(d, 'REBLOCK-%s.json' % _slug(case_id))
        common.write_once(rp, rb)
        out['reblock'] = rp
    return out


def registry_refusal(store, subject_families, status=None, seed=None):
    """registry.Registry hook: the reason an F03 attempt / QUALIFIED result is refused, or None."""
    if FAMILY not in subject_families:
        return None
    st = state(store)
    if st['reblocked']:
        return 'F03 is re-blocked permanently for V2 (%s)' % '; '.join(st['reasons'])[:600]
    if status == 'QUALIFIED':
        ok = [o for o in st['v2_outcomes'] if o['seed'] == seed and o['status'] == 'PASS']
        if not ok:
            return 'an F03 QUALIFIED result needs a recorded F03-C4-V2 C4 PASS for seed %r (none)' % (seed,)
    return None


# ------------------------------------------------------------------ adoption and admission

def adoption(approved_root=None):
    return lift.verify(approved_root or lift.V2_APPROVED, LIFT_ID, FAMILY, RULE_ID, RULE_SHA256, os.path.abspath(__file__))


HOLD_TEXT = ('F03 re-block (U123; investigation 663007df report 49e6fc6e; V2-APPROVAL-DECISION-1 A8) stands for V2: rule %s is '
             'inert' % RULE_ID)


def admission_causes(step, inputs, store=None, approved_root=None):
    sid = step.get('step_id', '?')
    st = state(store)
    if st['reblocked']:
        return [('SCIENTIFICALLY_UNSUPPORTED', sid + '.F03-C4-V2.reblocked', x) for x in st['reasons']]
    out = []
    _, bp = acceptance_block()
    out += [('SCIENTIFICALLY_UNSUPPORTED', sid + '.F03-C4-V2.class_b', x) for x in bp]
    ppm = (step.get('params') or {}).get('error_ppm')
    if isinstance(ppm, bool) or not isinstance(ppm, (int, float)) or not 0 < ppm < 1e6:
        return out + [('SCIENTIFICALLY_UNSUPPORTED', sid + '.F03-C4-V2.p', 'params.error_ppm %r is required in (0, 1e6) (fail closed)' % (ppm,))]
    pw = screen_power(inputs, ppm / 1e6)
    out += [('SCIENTIFICALLY_UNSUPPORTED', sid + '.F03-C4-V2.power', x) for x in pw['reasons']]
    return out


def retro(lr=_LR, roots=_ROOTS):
    rows, fl = [], derive_floor(0.5)
    for c in sorted(V1_CASES):
        x = v1_case_counts(c, lr, roots)
        j = judge_c4(x['k'], x['n'], x['p'], floor=fl)
        rows.append(dict(x, c4_v1_reference=j['status'], ratio=j['ratio'], z=j['z'], alpha_n=j['alpha_n'],
                         v1_floor_met=x['n'] >= fl['n_min'],
                         matches_dossier=(x['k'], x['n']) == (V1_CASES[c]['k'], V1_CASES[c]['n'])))
    probs = [1 - r['alpha_n'] for r in rows]
    return {'rule_id': RULE_ID, 'rule_sha256': RULE_SHA256, 'floor': fl, 'cases': rows,
            'p_at_least_one_fail_if_exact': 1 - math.prod(probs), 'tripwire': tripwire([dict(r, id=r['case']) for r in rows]),
            'v1_reference': V1_REFERENCE}


def main(argv):
    if not argv:
        print(__doc__)
        return 2
    cmd, rest = argv[0], argv[1:]
    _, lp = adoption()
    opts = dict(zip(rest[::2], rest[1::2]))
    if cmd == 'rule':
        doc = {'rule': RULE, 'rule_sha256': RULE_SHA256, 'v1_reference': V1_REFERENCE}
    elif cmd == 'floor':
        doc = derive_floor(float(opts.get('--p', 0.5)), level=float(opts['--level']) if '--level' in opts else None)
    elif cmd == 'retro':
        doc = retro()
    elif cmd == 'state':
        doc = state(opts.get('--store'))
    else:
        print(__doc__)
        return 2
    doc = dict(doc, binding=not lp, lift_problems=lp)
    print(json.dumps(doc, indent=1, sort_keys=True, default=str))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
