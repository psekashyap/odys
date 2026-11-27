"""Experiment-specific scientific contract builder (odys.factory.v2.experiment-contract.v1), offline, stdlib only, DRAFT only.

build(environment, profile, steps, measured_inputs, safety, policy=None) derives ONE experiment's (or capability class's) contract
from the environment's measured capacity, the world's workload model, the members' measured fault effects and dependency
amplification, the required statistical power and the executor's window bounds, while applying the unchanged cluster safety
protections. Nothing here injects, selects, relaxes or adopts anything: the record is status DRAFT, effective=false, and becomes
binding only through the formal adoption route (independent review + operator authority).

Every number carries its provenance: {'value', 'provenance', 'source'} with provenance in
  MEASURED      derived here from sealed evidence (V1 guard ledgers, preflights, exports) or from discovery,
  V1_REFERENCE  a registered V1 value used as a starting reference (never as V2 law unless a SAFETY ceiling),
  ESTIMATE      a deterministic model value (worldgen) or a conservative bound not directly measured,
  DECLARED      a contract design parameter (alpha, power, interaction size, composition rule).

Front-door rate lam is the single workload knob; every guard metric is linear in lam:
  L(lam)          = lam x A x kappa                         namespace HTTP rate (A = sum HTTPMultiplicity, kappa = realized /
                                                             planned healthy namespace rate)
  member rates    = lam x m_t (target HTTP), lam x o_t (the member's own datastore-slot ops; o_t = slot ops per front-door request)
  internal peak   = L x M x stress                          M = max over the schedule's segments and removal instants of the
                                                             composed amplification (multiplicative by default: prod a_i over the
                                                             active members; at member i's removal r_i x prod a_j over the others)
  retry           = L x sum(retry_per_load) x stress
  cumulative      = L x stress x (sum over segments dur x mult + startup_equiv_s)          trace = cumulative x spans_per_request
  ingress         = max(lam x ingress_burst, lam + ingress_quantum)
  queue           = queue_depth reference (absolute)
Each is checked against the guard v4 ceiling (class SAFETY_CEILING, non-negotiable) and against margin x ceiling (the V2 planning
budget, which keeps the V1 0.9 margin as its reference, class V1_PLANNING_BUDGET).

Power (per member, on its own series; alpha two-sided, power 1 - beta):
  baseline band   >= band.min_windows of floor(baseline_s / band.step_s) windows each hold >= min_requests ops, with prob >= power
  effect window   the judged ALONE window holds >= max(min_requests, min_p95_ops) ops with prob >= power
  effect test     n >= ((z_{1-a/2} + z_{1-b}) sigma_base / (effect - criterion))^2 (effect <= criterion: unpowerable)
  interaction     own-slot mean contrast OVERLAP vs ALONE: n per window >= 2 ((z_{1-a/2} + z_{1-b}) sigma_int / delta_I)^2,
                  delta_I = interaction_delta_frac x criterion (DECLARED), sigma_int = max(baseline op sd, fault-phase sd bound)
  -> required op rate r_t, member floor lam >= r_t / o_t. A V1 per-target HTTP floor applies only if policy.target_http_floor is set.

Envelope: lam_lo = max(power floors, executor minimum), lam_hi = min(V2 budget caps, executor maximum, world load cap), plus any
family-adapter bounds in policy.extra_bounds (lower floors / upper caps, each classified; they only add bounds).
ADMISSIBLE_CANDIDATE when lam_lo <= lam_hi (and topology, capacity and every input are present); otherwise INADMISSIBLE with the
binding constraint named and classified SAFETY_CEILING | V1_PLANNING_BUDGET | STATISTICAL_POWER | TOPOLOGY | CAPACITY | EXECUTOR.
`conditions` lists what must hold before any live run (for example amplification measured on another regime than the world's).
"""
import json
import copy
import math
import os

from . import common, resources

SCHEMA = common.schema('experiment-contract')
PROVENANCES = ('MEASURED', 'V1_REFERENCE', 'ESTIMATE', 'DECLARED')
CLASSES = ('SAFETY_CEILING', 'V1_PLANNING_BUDGET', 'STATISTICAL_POWER', 'TOPOLOGY', 'CAPACITY', 'EXECUTOR')
VERDICTS = ('ADMISSIBLE_CANDIDATE', 'INADMISSIBLE')
GUARD_METRICS = ('ingress', 'internal', 'retry', 'cumulative', 'trace', 'queue')

# Guard v4 RUNNING ceilings (arena/internal/factory/guardbridge/guardbridge.go Ceilings; guard_v4_def010.py evaluate()).
GUARD_V4_CEILINGS = {'ingress': 3.0, 'internal': 300.0, 'retry': 30.0, 'cumulative': 120000.0, 'trace': 320000.0, 'queue': 500.0}

DEFAULT_POLICY = {
    'alpha': 0.05, 'power': 0.8,
    'planning_margin': {'value': 0.9, 'provenance': 'V1_REFERENCE', 'source': 'lr_traffic_budget.py MARGIN (0.9 x guard ceiling)'},
    'stress': {'value': 1.25, 'provenance': 'V1_REFERENCE', 'source': 'P3-D10 stress (records/p3_d10_rho.json)'},
    'composition': 'multiplicative',
    'min_requests': {'value': 30, 'provenance': 'V1_REFERENCE', 'source': 'ops/factory/v2/compound.py DEFAULTS min_requests'},
    'min_p95_ops': {'value': 20, 'provenance': 'V1_REFERENCE', 'source': 'worldgen LoadEvidenceRule (p95 of < 20 obs is the max)'},
    'band': {'step_s': 15.0, 'min_windows': 5, 'k': 3.0},
    'interaction_delta_frac': {'value': 0.25, 'provenance': 'DECLARED',
                               'source': 'interaction worth detecting: 25 % of the member registered effect criterion'},
    'min_evidence_n': 5,
    'target_http_floor': None,
    'executor': {'min_rps': {'value': 0.25, 'provenance': 'V1_REFERENCE',
                             'source': 'worldgen minDerivationPeakMilliRPS 1000 x lowPermille 250 (smallest closed load-profile plan)'},
                 'max_rps': {'value': 3.0, 'provenance': 'V1_REFERENCE',
                             'source': 'episodeharness IndependentCompoundIngressCeilingRPS = guard ingress_rps_max'},
                 'plans': 'world_own', 'plan_permilles': (250, 500, 750), 'load_cap_permille': 750,
                 'effect_offset_s': 15.0},
}

Z = {0.05: 1.959963984540054, 0.1: 1.6448536269514722, 0.01: 2.5758293035489004}
ZB = {0.8: 0.8416212335729143, 0.9: 1.2815515655446004, 0.95: 1.6448536269514722}


class ContractError(ValueError):
    pass


def num(value, provenance, source, **kw):
    if provenance not in PROVENANCES:
        raise ContractError('provenance %r not in %s' % (provenance, PROVENANCES))
    r = {'value': value, 'provenance': provenance, 'source': source}
    r.update(kw)
    return r


def _v(x, what):
    """Value of a provenance-carrying number; a bare number or a missing one refuses (fail closed)."""
    if not isinstance(x, dict) or 'value' not in x or x.get('provenance') not in PROVENANCES:
        raise ContractError('%s: a number with provenance {value, provenance, source} is required, got %r' % (what, x))
    if not isinstance(x['value'], (int, float)) or isinstance(x['value'], bool) or not math.isfinite(x['value']):
        raise ContractError('%s: value %r is not a finite number' % (what, x['value']))
    return float(x['value'])


def _merge(base, over):
    out = dict(base)
    for k, v in (over or {}).items():
        out[k] = _merge(base[k], v) if isinstance(v, dict) and isinstance(base.get(k), dict) and 'value' not in v else v
    return out


# ---------------------------------------------------------------- statistics

def poisson_sf(k, mu):
    """P(N >= k), N ~ Poisson(mu)."""
    if k <= 0:
        return 1.0
    if mu <= 0:
        return 0.0
    term, cdf = math.exp(-mu), 0.0
    for i in range(int(k)):
        cdf += term
        term *= mu / (i + 1)
    return max(0.0, 1.0 - cdf)


def binom_sf(k, n, p):
    """P(X >= k), X ~ Bin(n, p)."""
    return sum(math.comb(n, j) * p ** j * (1 - p) ** (n - j) for j in range(max(0, k), n + 1))


def _solve(f, target, lo=0.0, hi=1e7):
    """Smallest x in [lo, hi] with f(x) >= target for a non-decreasing f (bisection)."""
    if f(hi) < target:
        return math.inf
    for _ in range(200):
        mid = (lo + hi) / 2
        lo, hi = (lo, mid) if f(mid) >= target else (mid, hi)
    return hi


def mu_for(k, power):
    """Smallest Poisson mean with P(N >= k) >= power."""
    return _solve(lambda mu: poisson_sf(int(math.ceil(k)), mu), power)


def band_rate(baseline_s, step_s, min_windows, n_min, power):
    """Smallest event rate r with P(>= min_windows of floor(baseline_s/step_s) windows hold >= n_min events) >= power."""
    nw = int(math.floor(baseline_s / step_s + 1e-9))
    if nw < min_windows:
        return math.inf, nw
    return _solve(lambda r: binom_sf(min_windows, nw, poisson_sf(n_min, r * step_s)), power), nw


# ---------------------------------------------------------------- schedule

def segments(steps):
    """Elementary segments [(a, b, active step_ids)] of the fault schedule and the removal events [(t, step_id, others)]."""
    pts = sorted({s['offset_s'] for s in steps} | {s['offset_s'] + s['ttl_s'] for s in steps})
    seg = []
    for a, b in zip(pts, pts[1:]):
        mid = (a + b) / 2
        on = tuple(s['step_id'] for s in steps if s['offset_s'] <= mid < s['offset_s'] + s['ttl_s'])
        if on:
            seg.append((a, b, on))
    rem = []
    for s in steps:
        t = s['offset_s'] + s['ttl_s']
        others = tuple(o['step_id'] for o in steps if o is not s and o['offset_s'] <= t < o['offset_s'] + o['ttl_s'])
        rem.append((t, s['step_id'], others))
    return seg, rem


def compose(amps, active, composition, removal_of=None):
    """Composed namespace amplification for the active members (removal_of: that member contributes its removal value)."""
    vals = []
    for sid in active:
        a = amps[sid]
        vals.append(a['removal'] if sid == removal_of else a['fault'])
    if removal_of is not None and removal_of not in active:
        vals.append(amps[removal_of]['removal'])
    if composition == 'multiplicative':
        out = 1.0
        for v in vals:
            out *= max(1.0, v)
        return out
    if composition == 'additive':
        return 1.0 + sum(max(1.0, v) - 1.0 for v in vals)
    raise ContractError('composition %r' % composition)


def windows(steps, effect_offset_s):
    """Judged windows: baseline [0, first onset), each member ALONE (effect offset from its own apply) and the OVERLAP."""
    seg, _ = segments(steps)
    first = min(s['offset_s'] for s in steps)
    out = {'baseline': [0.0, float(first)], 'members': {}}
    for s in steps:
        sid, a0 = s['step_id'], s['offset_s'] + effect_offset_s
        alone = [(max(a, a0), b) for a, b, on in seg if on == (sid,) and b > a0]
        over = [(max(a, a0), b) for a, b, on in seg if sid in on and len(on) > 1 and b > a0]
        alone_s = sum(b - a for a, b in alone)
        if s.get('effect_window_s') is not None:   # e.g. F06 with remediation: the judged effect ends at the remediated clear
            alone_s = min(alone_s, float(s['effect_window_s']))
        out['members'][sid] = {'alone': alone, 'overlap': over, 'alone_s': alone_s, 'overlap_s': sum(b - a for a, b in over)}
        if s.get('judged_window_s') is not None:
            # the window the member is judged on (e.g. a TARGET_DISJOINT compound member that is never ALONE is judged over its own
            # target-disjoint window): its power is computed over that window, not only over its ALONE window (Compound Lead request)
            out['members'][sid]['judged_s'] = float(s['judged_window_s'])
            out['members'][sid]['alone_s'] = float(s['judged_window_s'])
    return out


# ---------------------------------------------------------------- build

def _amp_for(member, fam, policy, prov_out, sid):
    """Per-family measured amplification when its evidence n >= min_evidence_n; else the capability-class pool; else V1 rho."""
    ev = member.get('amplification') or {}
    fam_ev, cls_ev, v1 = ev.get('family'), ev.get('class'), ev.get('v1_rho')
    world_ev = ev.get('world')
    nmin = policy['min_evidence_n']
    if world_ev:
        # measured on THIS world (I1 pre-injection / single-member reference stage): always preferred over transferred evidence
        use, label = world_ev, 'measured on this world (%s)' % world_ev.get('source', 'world measurement')
    elif fam_ev and fam_ev.get('n', 0) >= nmin:
        use, label = fam_ev, 'family %s (n=%d)' % (fam, fam_ev['n'])
    elif cls_ev and cls_ev.get('n', 0) >= nmin:
        use, label = cls_ev, 'capability class %s (n=%d; family n=%d < %d)' % (
            cls_ev.get('class_id'), cls_ev['n'], (fam_ev or {}).get('n', 0), nmin)
    elif v1:
        use, label = {'fault': v1, 'removal': v1, 'n': 0, 'regime': None}, 'V1 reference rho (no measured evidence)'
    else:
        raise ContractError('%s: no amplification evidence and no V1 reference' % sid)
    a = {'fault': _v(use['fault'], sid + '.amplification.fault'), 'removal': _v(use['removal'], sid + '.amplification.removal')}
    prov_out['members.%s.amplification.fault' % sid] = use['fault']
    prov_out['members.%s.amplification.removal' % sid] = use['removal']
    return a, label, use.get('regime')


def build(environment, profile, steps, measured_inputs, safety, policy=None, contract_id=None):
    pol = _merge(DEFAULT_POLICY, policy)
    mi = measured_inputs
    prov = {}
    causes, conditions = [], []
    alpha, pw = float(pol['alpha']), float(pol['power'])
    holm_k = None
    if pol.get('alpha_allocation') == 'holm':
        # member power at the Holm design level alpha / K (I4 design_alpha = family_alpha / m), K = the members judged in the episode
        import statistics
        holm_k = len(steps)
        za, zb = statistics.NormalDist().inv_cdf(1 - alpha / holm_k / 2), statistics.NormalDist().inv_cdf(pw)
    elif pol.get('alpha_allocation') is not None:
        raise ContractError('alpha_allocation %r (holm or absent)' % pol.get('alpha_allocation'))
    else:
        if alpha not in Z or pw not in ZB:
            raise ContractError('alpha %r / power %r not tabulated' % (alpha, pw))
        za, zb = Z[alpha], ZB[pw]
    if not steps or len({s['step_id'] for s in steps}) != len(steps):
        raise ContractError('steps need distinct step_id values')
    for s in steps:
        for k in ('step_id', 'family', 'offset_s', 'ttl_s'):
            if k not in s:
                raise ContractError('step %r misses %s' % (s.get('step_id'), k))
    relationship = 'single' if len(steps) == 1 else mi.get('relationship', 'independent')

    # ---- safety ceilings (non-negotiable) and V2 planning parameters
    ceil = {}
    # The reference ceilings are the current environment's guard v4 set. Only an ADOPTED policy record that passes
    # safety_policy.live_admissible() for the given environment and store replaces them (review B-1: never caller-supplied
    # numbers; a 'policy_ceilings' key is ignored).
    ceil_ref, spol = GUARD_V4_CEILINGS, safety.get('policy_record')
    if spol is not None:
        from . import safety_policy
        # the policy is checked against THIS contract's environment (delta review D-M1), never a caller-supplied one
        why = safety_policy.live_admissible(spol, environment, safety.get('store'))
        if why:
            raise ContractError('safety policy %s is not admissible: %s' % (spol.get('policy_id'), '; '.join(why)))
        # until a release with matching compiled guard ceilings is bound, the runtime enforces guard v4: clamp (D-m1)
        ceil_ref = {m: min(GUARD_V4_CEILINGS[m], v) for m, v in safety_policy.adopted_ceilings(spol).items()}
    for m in GUARD_METRICS:
        c = (safety.get('ceilings') or {}).get(m)
        ceil[m] = _v(c, 'safety.ceilings.' + m)
        if m not in ceil_ref or ceil[m] > ceil_ref[m] + 1e-9:
            raise ContractError('safety.ceilings.%s %.6g exceeds the adopted ceiling %s of %s: a contract never raises a '
                                'safety ceiling' % (m, ceil[m], ceil_ref.get(m), (spol or {}).get('policy_id') or 'guard v4'))
        prov['safety.ceilings.' + m] = c
    margin, stress = _v(pol['planning_margin'], 'policy.planning_margin'), _v(pol['stress'], 'policy.stress')
    prov['policy.planning_margin'], prov['policy.stress'] = pol['planning_margin'], pol['stress']
    if not 0 < margin <= 1 or stress < 1:
        raise ContractError('planning margin must be in (0, 1] and stress >= 1')

    # ---- capacity
    capacity = None
    if environment is not None and profile is not None:
        ra = resources.assess(environment, profile, host=mi.get('host'), usage=mi.get('usage'),
                              namespace_usage=mi.get('namespace_usage'), families=[s['family'] for s in steps])
        capacity = {'verdict': ra['verdict'], 'free': ra['free'], 'need': ra['need'], 'shortfalls': ra['shortfalls'],
                    'amplification': ra['amplification'], 'sources': ra['sources']}
        for sh in ra['shortfalls']:
            causes.append({'class': 'CAPACITY', 'constraint': 'resources.' + sh['dimension'],
                           'detail': sh.get('detail') or 'free %s < need %s %s' % (sh['free'], sh['need'], sh['unit'])})
    else:
        conditions.append('capacity: resources.assess on a fresh discovery record of the target environment before admission')

    # ---- world and topology
    w = mi['world']
    A = _v(w['sum_http_mult'], 'world.sum_http_mult')
    prov['world.sum_http_mult'] = w['sum_http_mult']
    kappa = _v(mi['healthy']['internal_realized_over_planned'], 'healthy.internal_realized_over_planned')
    prov['healthy.internal_realized_over_planned'] = mi['healthy']['internal_realized_over_planned']
    if A <= 0:
        causes.append({'class': 'TOPOLOGY', 'constraint': 'world.sum_http_mult', 'detail': 'no request-amplification model'})
    if relationship == 'independent':
        ind = w.get('independence') or {}
        if not ind.get('proven'):
            causes.append({'class': 'TOPOLOGY', 'constraint': 'independence',
                           'detail': 'the world dependency graph does not prove the members independent: %s' %
                                     ind.get('detail', 'no proof supplied')})
    regime = (profile or {}).get('topology', {}).get('generator', {}).get('regime') or w.get('regime')

    # ---- schedule and windows
    ex = pol['executor']
    eff_off = float(ex['effect_offset_s'])
    win = windows(steps, eff_off)
    baseline_s = win['baseline'][1] - win['baseline'][0]
    seg, rem = segments(steps)

    # ---- members: workload, amplification, power
    members, amps, floors = {}, {}, {}
    nmin_req = _v(pol['min_requests'], 'policy.min_requests')
    nmin_p95 = _v(pol['min_p95_ops'], 'policy.min_p95_ops')
    prov['policy.min_requests'], prov['policy.min_p95_ops'] = pol['min_requests'], pol['min_p95_ops']
    dfrac = _v(pol['interaction_delta_frac'], 'policy.interaction_delta_frac')
    prov['policy.interaction_delta_frac'] = pol['interaction_delta_frac']
    band = pol['band']
    for s in steps:
        sid, fam = s['step_id'], s['family']
        mm = mi['members'][sid]
        m_t, o_t = _v(mm['http_mult'], sid + '.http_mult'), _v(mm['ops_per_entry'], sid + '.ops_per_entry')
        prov['members.%s.http_mult' % sid], prov['members.%s.ops_per_entry' % sid] = mm['http_mult'], mm['ops_per_entry']
        a, alabel, aregime = _amp_for(mm, fam, pol, prov, sid)
        amps[sid] = a
        if aregime and regime and aregime != regime:
            conditions.append('%s (%s): amplification evidence is from %s, the world is %s - a transfer, not a measurement; a live '
                              'single-member reference stage on this world must measure it before the compound' % (sid, fam, aregime, regime))
        b = mm['baseline']
        kk = {k: (k + '_s' if k + '_s' in b else k) for k in ('op_sd', 'effect', 'criterion', 'fault_sd_bound')}
        sd, eff, crit = (_v(b[kk['op_sd']], sid + '.op_sd'), _v(b[kk['effect']], sid + '.effect'), _v(b[kk['criterion']], sid + '.criterion'))
        sd_int = max(sd, _v(b[kk['fault_sd_bound']], sid + '.fault_sd_bound')) if b.get(kk['fault_sd_bound']) else sd
        for k in kk.values():
            if b.get(k):
                prov['members.%s.baseline.%s' % (sid, k)] = b[k]
        mw = win['members'][sid]
        req = {}
        if band:
            r_band, nw = band_rate(baseline_s, float(band['step_s']), int(band['min_windows']), int(nmin_req), pw)
            req['baseline_band'] = {'rate': r_band, 'windows': nw, 'step_s': band['step_s'], 'min_windows': band['min_windows']}
        n_eff = max(nmin_req, nmin_p95)
        req['effect_window'] = {'rate': mu_for(n_eff, pw) / mw['alone_s'] if mw['alone_s'] > 0 else math.inf,
                                'n': n_eff, 'window_s': mw['alone_s']}
        mode = pol.get('effect_test', 'significance')
        if eff <= crit:
            req['effect_test'] = {'rate': math.inf, 'detail': 'measured effect %.4g <= criterion %.4g' % (eff, crit)}
        else:
            # significance: the effect is shown above the criterion at two-sided alpha with power 1 - beta;
            # acceptance_threshold: a registered point criterion (observed >= criterion) is met with probability >= power when
            # the true effect is the measured one (no alpha: the acceptance record decides, the contract does not re-derive it).
            n_sig = math.ceil(((za + zb) * sd / (eff - crit)) ** 2)
            n_acc = max(1, math.ceil((zb * sd / (eff - crit)) ** 2))
            n_t = n_acc if mode == 'acceptance_threshold' else n_sig
            req['effect_test'] = {'rate': mu_for(n_t, pw) / mw['alone_s'] if mw['alone_s'] > 0 else math.inf, 'n': n_t, 'mode': mode,
                                  'n_significance': n_sig, 'n_acceptance_threshold': n_acc}
        delta = dfrac * crit
        if mw['overlap_s'] > 0 and relationship != 'single':
            n_i = max(nmin_req, math.ceil(2 * ((za + zb) * sd_int / delta) ** 2))
            wmin = min(mw['alone_s'], mw['overlap_s'])
            req['interaction_contrast'] = {'rate': mu_for(n_i, pw) / wmin if wmin > 0 else math.inf, 'n_per_window': n_i,
                                           'delta_s': delta, 'sigma_s': sd_int, 'window_s': wmin}
        r_req = max(x['rate'] for x in req.values())
        lam_floor = r_req / o_t if o_t > 0 else math.inf
        floors['power.' + sid] = (lam_floor, 'STATISTICAL_POWER',
                                  '%s needs %.3f ops/s on its own slot (%s) = lam >= %.4f at %.3f ops per front-door request' % (
                                      sid, r_req, max(req, key=lambda k: req[k]['rate']), lam_floor, o_t))
        if pol.get('target_http_floor'):
            fl = _v(pol['target_http_floor'], 'policy.target_http_floor')
            prov['policy.target_http_floor'] = pol['target_http_floor']
            floors['target_http_floor.' + sid] = (fl / m_t if m_t > 0 else math.inf, 'V1_PLANNING_BUDGET',
                                                  '%s target HTTP floor %.3g rps at multiplicity %.3g' % (sid, fl, m_t))
        members[sid] = {'family': fam, 'target': s.get('target'), 'http_mult': m_t, 'ops_per_entry': o_t,
                        'amplification': dict(a, basis=alabel, regime=aregime), 'power_requirements': req,
                        'required_op_rate': r_req, 'lam_floor': lam_floor}

    # ---- composed amplification over the schedule
    comp = pol['composition']
    phase = [{'segment': [a, b], 'active': list(on), 'mult': compose(amps, on, comp)} for a, b, on in seg]
    events = [{'t': t, 'removed': sid, 'others_active': list(o), 'mult': compose(amps, o, comp, removal_of=sid)} for t, sid, o in rem]
    M = max([p['mult'] for p in phase] + [e['mult'] for e in events] + [1.0])
    M_add = max([compose(amps, on, 'additive') for _, _, on in seg] + [compose(amps, o, 'additive', removal_of=sid) for _, sid, o in rem] + [1.0])

    # ---- guard metric coefficients (value = coef x lam [+ const])
    ref = mi['guard_reference']
    for k in ('ingress_burst', 'ingress_quantum', 'spans_per_request', 'startup_equiv_s', 'queue_depth'):
        prov['guard_reference.' + k] = ref[k]
    burst, quantum = _v(ref['ingress_burst'], 'ingress_burst'), _v(ref['ingress_quantum'], 'ingress_quantum')
    spr, start_s = _v(ref['spans_per_request'], 'spans_per_request'), _v(ref['startup_equiv_s'], 'startup_equiv_s')
    qd = _v(ref['queue_depth'], 'queue_depth')
    rpl = 0.0
    for sid in members:
        rp = mi['members'][sid]['retry_per_load']
        rpl += _v(rp, sid + '.retry_per_load')
        prov['members.%s.retry_per_load' % sid] = rp
    total_s = float(mi.get('window_s', {'value': 720.0})['value'])
    integ = sum((b - a) * p['mult'] for (a, b, _), p in zip(seg, phase)) + max(0.0, total_s - sum(b - a for a, b, _ in seg))
    coef = {'internal': A * kappa * M * stress, 'retry': A * kappa * rpl * stress,
            'cumulative': A * kappa * stress * (integ + start_s)}
    coef['trace'] = coef['cumulative'] * spr

    def caps_at(frac):
        c = {}
        for k in ('internal', 'retry', 'cumulative', 'trace'):
            c[k] = frac * ceil[k] / coef[k] if coef[k] > 0 else math.inf
        B = frac * ceil['ingress']
        c['ingress'] = min(B / burst, B - quantum)
        c['queue'] = math.inf if qd <= frac * ceil['queue'] else 0.0
        return c
    caps_ceiling, caps_budget = caps_at(1.0), caps_at(margin)

    # ---- executor and world load bounds
    lam_min_exec, lam_max_exec = _v(ex['min_rps'], 'executor.min_rps'), _v(ex['max_rps'], 'executor.max_rps')
    prov['executor.min_rps'], prov['executor.max_rps'] = ex['min_rps'], ex['max_rps']
    plans = None
    peak = None
    if w.get('safe_peak_rps') is not None:
        peak = _v(w['safe_peak_rps'], 'world.safe_peak_rps')
        prov['world.safe_peak_rps'] = w['safe_peak_rps']
    upper = {'executor.max_rps': (lam_max_exec, 'EXECUTOR', 'front-door executor bound: %s' % ex['max_rps'].get('source', ''))}
    if peak is not None:
        upper['world.load_cap'] = (ex['load_cap_permille'] / 1000.0 * peak, 'CAPACITY', 'world safe-peak load cap')
        if ex['plans'] == 'world_own':
            plans = sorted(p / 1000.0 * peak for p in ex['plan_permilles'])
    if ex['plans'] == 'fixed':
        plans = [_v(ex['fixed_rps'], 'executor.fixed_rps')]
        prov['executor.fixed_rps'] = ex['fixed_rps']
    for k, v in caps_budget.items():
        cls = 'SAFETY_CEILING' if caps_ceiling[k] <= v + 1e-12 else 'V1_PLANNING_BUDGET'
        upper['guard.%s' % k] = (v, cls, '%s at %.3g x ceiling %.6g' % (k, margin, ceil[k]))
    lower = dict(floors)
    lower['executor.min_rps'] = (lam_min_exec, 'EXECUTOR', 'smallest executable closed load-profile plan')
    # family-adapter bounds (optional): {'lower'|'upper': {name: {'lam': <number with provenance>, 'class': CLASSES, 'detail'}}},
    # e.g. a family's own acceptance-power floor or a registered queue cap. They only ADD bounds (never relax one).
    for side, dst in (('lower', lower), ('upper', upper)):
        for k, f in sorted(((pol.get('extra_bounds') or {}).get(side) or {}).items()):
            if f.get('class') not in CLASSES:
                raise ContractError('extra_bounds.%s.%s: class %r not in %s' % (side, k, f.get('class'), CLASSES))
            dst['adapter.' + k] = (_v(f['lam'], 'extra_bounds.%s.%s' % (side, k)), f['class'], f.get('detail', k))
            prov['extra_bounds.%s.%s' % (side, k)] = f['lam']

    lo_key = max(lower, key=lambda k: lower[k][0])
    hi_key = min(upper, key=lambda k: upper[k][0])
    lam_lo, lam_hi = lower[lo_key][0], upper[hi_key][0]
    chosen = None
    if lam_lo <= lam_hi:
        cand = [p for p in plans if lam_lo - 1e-12 <= p <= lam_hi + 1e-12] if plans is not None else [lam_lo]
        if cand:
            chosen = min(cand)
        elif ex['plans'] == 'fixed':
            p0 = plans[0]
            if p0 < lam_lo:
                k = max((k for k in lower if lower[k][0] > p0), key=lambda k: lower[k][0])
                causes.append({'class': lower[k][1], 'constraint': k, 'detail': 'the plan rate %.4f < lam_lo %.4f (%s)' % (
                    p0, lower[k][0], lower[k][2])})
            else:
                k = min((k for k in upper if upper[k][0] < p0), key=lambda k: upper[k][0])
                causes.append({'class': upper[k][1], 'constraint': k, 'detail': 'the plan rate %.4f > lam_hi %.4f (%s)' % (
                    p0, upper[k][0], upper[k][2])})
        else:
            causes.append({'class': 'EXECUTOR', 'constraint': 'executor.plans',
                           'detail': 'no world-own load-profile plan %s lies in [%.4f, %.4f]' % (
                               [round(p, 4) for p in plans], lam_lo, lam_hi)})
    else:
        k, (cap, cls, det) = hi_key, upper[hi_key]
        metric = k.split('.', 1)[1] if k.startswith('guard.') else None
        if metric and lam_lo > caps_ceiling[metric]:
            cls = 'SAFETY_CEILING'
            det += '; at lam_lo %.4f the predicted %s %.4g exceeds the guard ceiling %.6g itself' % (
                lam_lo, metric, lam_lo * coef.get(metric, 0.0), ceil[metric])
        elif metric:
            cls = 'V1_PLANNING_BUDGET'
            det += '; at lam_lo %.4f the predicted %s %.4g is under the ceiling %.6g but over the %.2f planning margin' % (
                lam_lo, metric, lam_lo * coef.get(metric, 0.0), ceil[metric], margin)
        causes.append({'class': cls, 'constraint': k, 'detail': 'lam_hi %.4f (%s) < lam_lo %.4f (%s: %s)' % (
            cap, det, lam_lo, lo_key, lower[lo_key][2]), 'lower_bound_class': lower[lo_key][1]})
    for k, (v, cls, det) in lower.items():
        if not math.isfinite(v):
            causes.append({'class': cls, 'constraint': k, 'detail': det + ' (not powerable)'})

    lam_eval = chosen if chosen is not None else lam_lo if math.isfinite(lam_lo) else None
    at = None
    if lam_eval is not None:
        at = {'lam': lam_eval, 'namespace_rps': lam_eval * A * kappa,
              'target_http_rps': {sid: lam_eval * m['http_mult'] for sid, m in members.items()},
              'member_op_rps': {sid: lam_eval * m['ops_per_entry'] for sid, m in members.items()},
              'predicted': {k: lam_eval * coef[k] for k in coef},
              'predicted_ingress': max(lam_eval * burst, lam_eval + quantum), 'queue_reference': qd,
              'internal_additive_estimate': lam_eval * A * kappa * M_add * stress,
              'system_requests_per_overlap_window': {sid: lam_eval * A * kappa * win['members'][sid]['overlap_s'] for sid in members},
              'system_slow_fraction_interaction_mde': {sid: (2 * za + zb) * math.sqrt(0.25 / max(1e-9, lam_eval * A * kappa *
                                                       min(win['members'][sid]['overlap_s'] or math.inf, win['members'][sid]['alone_s'] or math.inf)))
                                                       for sid in members}}
    verdict = 'INADMISSIBLE' if causes or chosen is None else 'ADMISSIBLE_CANDIDATE'
    binding = None
    if verdict == 'INADMISSIBLE':
        order = ('TOPOLOGY', 'CAPACITY', 'SAFETY_CEILING', 'STATISTICAL_POWER', 'V1_PLANNING_BUDGET', 'EXECUTOR')
        binding = sorted(causes, key=lambda c: order.index(c['class']))[0] if causes else None
    v1 = _v1_reference(mi.get('v1_reference'), A, members, ceil)
    rec = {'schema': SCHEMA, 'contract_id': contract_id or 'draft', 'status': 'DRAFT', 'effective': False,
           'adoption': 'requires independent review and the operator authority named by the V2 delegation; never automatic',
           'scope': {'relationship': relationship, 'families': [s['family'] for s in steps], 'regime': regime,
                     'profile_id': (profile or {}).get('profile_id'), 'environment_sha256': (environment or {}).get('content_sha256')},
           'capacity': capacity,
           'schedule': {'steps': [{k: s[k] for k in ('step_id', 'family', 'offset_s', 'ttl_s')} for s in steps],
                        'windows': win, 'baseline_s': baseline_s, 'onset': mi.get('onset')},
           'workload': {'model': 'open-loop front door lam; L = lam x A x kappa; member target = lam x m_t; member ops = lam x o_t',
                        'A': A, 'kappa': kappa, 'members': {sid: {'http_mult': m['http_mult'], 'ops_per_entry': m['ops_per_entry']}
                                                            for sid, m in members.items()}},
           'amplification': {'composition': comp, 'phases': phase, 'removal_events': events, 'peak_multiplier': M,
                             'additive_estimate_peak': M_add},
           'power': dict({'alpha': alpha, 'power': pw, 'members': {sid: {k: m[k] for k in ('power_requirements', 'required_op_rate', 'lam_floor')}
                                                                   for sid, m in members.items()}},
                         **({'alpha_allocation': {'rule': 'holm', 'K': holm_k, 'design_alpha': alpha / holm_k}} if holm_k else {})),
           'safety': {'ceilings': ceil, 'class': ('SAFETY_CEILING (guard v4, non-negotiable; enforced at runtime 15 s x 2)' if spol is None
                                                  else 'SAFETY_CEILING (adopted policy %s, non-negotiable)' % spol['policy_id']),
                      'planning_margin': margin, 'stress': stress, 'coefficients_per_rps': coef,
                      'caps_at_ceiling': caps_ceiling, 'caps_at_budget': caps_budget, 'abort_policy': safety.get('abort_policy'),
                      'invariants': safety.get('invariants'),
                      **({'policy_id': spol['policy_id'], 'policy_status': spol.get('status'),
                          'policy_sha256': common.sha256_obj({k: v for k, v in spol.items() if k != 'content_sha256'}),
                          'policy_tightened': safety.get('tightened')} if spol is not None else {})},
           'acceptance': mi.get('acceptance'),
           'envelope': {'lam_lo': lam_lo, 'lam_lo_from': lo_key, 'lam_hi': lam_hi, 'lam_hi_from': hi_key,
                        'world_plans_rps': plans, 'lam_chosen': chosen,
                        'lower_bounds': {k: {'lam': v[0], 'class': v[1], 'detail': v[2]} for k, v in lower.items()},
                        'upper_bounds': {k: {'lam': v[0], 'class': v[1], 'detail': v[2]} for k, v in upper.items()}},
           'at_rate': at, 'members': members, 'v1_reference': v1,
           'verdict': verdict, 'binding': binding, 'causes': causes, 'conditions': sorted(set(conditions)),
           'provenance': {k: prov[k] for k in sorted(prov)}}
    return common.stamp(_finite(rec))


def amplification_bound(environment, profile, steps, measured_inputs, safety, policy=None, hi=100.0):
    """Largest uniform per-member amplification x (fault-phase and removal, every member) at which the contract is still an
    ADMISSIBLE_CANDIDATE, all other inputs unchanged: the acceptance bound a live single-member reference stage must meet.
    Returns {'x_max', 'contract'} (contract built at x_max) or {'x_max': None, 'blocked_by'} when even x = 1 is refused."""
    import copy

    def at(x):
        mi = copy.deepcopy(measured_inputs)
        regime = (profile or {}).get('topology', {}).get('generator', {}).get('regime') or mi['world'].get('regime')
        for sid in mi['members']:
            h = num(x, 'ESTIMATE', 'hypothetical acceptance bound (amplification_bound)')
            mi['members'][sid]['amplification'] = {'family': {'n': 10 ** 6, 'regime': regime, 'fault': h, 'removal': h}}
        return build(environment, profile, steps, mi, safety, policy)
    r1 = at(1.0)
    if r1['verdict'] != 'ADMISSIBLE_CANDIDATE':
        return {'x_max': None, 'blocked_by': r1['binding']}
    lo = 1.0
    if at(hi)['verdict'] == 'ADMISSIBLE_CANDIDATE':
        return {'x_max': hi, 'contract': at(hi)}
    for _ in range(40):
        mid = (lo + hi) / 2
        lo, hi = (mid, hi) if at(mid)['verdict'] == 'ADMISSIBLE_CANDIDATE' else (lo, mid)
    return {'x_max': lo, 'contract': at(lo)}


def _v1_reference(v1, A, members, ceil):
    """The registered V1 E3 rule for comparison only: P3-D10 internal with the rho product and the per-target HTTP floor."""
    if not v1:
        return None
    fac = 1.0
    rho = 1.0
    for sid in members:
        fac *= _v(v1['factor_internal'][sid], 'v1.factor_internal')
        rho *= max(1.0, _v(v1['rho_internal'][sid], 'v1.rho_internal'))
    smax, st, fl = (_v(v1['e3_stressed_max'], 'v1.e3_stressed_max'), _v(v1['stress'], 'v1.stress'),
                    _v(v1['floor_rps'], 'v1.floor_rps'))
    lam_hi = smax * ceil['internal'] / (st * rho * A * fac) if A > 0 else math.inf
    lam_lo = max(fl / m['http_mult'] if m['http_mult'] > 0 else math.inf for m in members.values())
    return {'rule': 'P3-D10 E3 internal: L x prod(factor) x stress x prod(rho) / ceiling <= e3_stressed_max; target floor',
            'lam_hi_p3d10': lam_hi, 'lam_lo_floor': lam_lo, 'empty': lam_lo > lam_hi, 'rho_product': rho, 'factor_product': fac}


def _finite(x):
    """JSON-safe: inf -> 'inf'."""
    if isinstance(x, float) and not math.isfinite(x):
        return 'inf' if x > 0 else '-inf'
    if isinstance(x, dict):
        return {k: _finite(v) for k, v in x.items()}
    if isinstance(x, (list, tuple)):
        return [_finite(v) for v in x]
    return x


def contract_text(rec):
    """The human-readable contract text of an ADMISSIBLE_CANDIDATE (or the refusal of an INADMISSIBLE) record."""
    e, at = rec['envelope'], rec['at_rate']
    lines = ['%s %s (%s, effective=%s)' % (rec['schema'], rec['contract_id'], rec['status'], rec['effective']),
             'scope: %s %s, regime %s' % (rec['scope']['relationship'], '+'.join(rec['scope']['families']), rec['scope']['regime']),
             'verdict: %s' % rec['verdict']]
    if rec['verdict'] == 'INADMISSIBLE':
        b = rec['binding'] or {}
        lines.append('binding: %s [%s] %s' % (b.get('constraint'), b.get('class'), b.get('detail')))
        return '\n'.join(lines)
    lines.append('front door: %.4f rps (%s; envelope [%.4f, %.4f], lower %s, upper %s)' % (
        e['lam_chosen'], 'the plan rate' if len(e.get('world_plans_rps') or []) == 1 else 'world plan', e['lam_lo'], e['lam_hi'],
        e['lam_lo_from'], e['lam_hi_from']))
    for sid, m in rec['members'].items():
        lines.append('member %s %s: target %.3f rps, own-slot ops %.3f/s (needs >= %.3f/s)' % (
            sid, m['family'], at['target_http_rps'][sid], at['member_op_rps'][sid], m['required_op_rate']))
    lines.append('predicted (stressed) internal %.1f / ceiling %.0f; retry %.2f; cumulative %.0f; trace %.0f; ingress %.3f' % (
        at['predicted']['internal'], rec['safety']['ceilings']['internal'], at['predicted']['retry'],
        at['predicted']['cumulative'], at['predicted']['trace'], at['predicted_ingress']))
    for c in rec['conditions']:
        lines.append('condition: ' + c)
    return '\n'.join(lines)


# ---------------------------------------------------------------- experiment-contract.v2 (I4)

SCHEMA_V2 = common.schema('experiment-contract', 2)
EVALUATOR = {'evaluator_id': 'odys-v2-independent-evaluator', 'version': '1'}
# Compiled acceptance check -> the I10 metric a contract check names. The namespace p95 / rate / level clauses of Q01 have no I10
# metric of their own (interface request A-1 to the lead); until the catalogue bump they carry the nearest catalogue metric and the
# exact Q01 record field in tolerance_ref (authoritative for the evaluator).
# episode-vs-Gate-A guards (any window): the I10 1.7 metric gate_a_departure (statistic two_sample_departure, series judged,
# dimensionless); I4 1.7: role baseline (the baseline window) or stationarity (pre-injection / recovery windows), guard, on_fail
# INCONCLUSIVE
GUARD_METRIC = 'gate_a_departure'
GUARD_SPEC_KEYS = ('statistic', 'series', 'window', 'length_s', 'step_s', 'base_windows', 'q', 'reference', 'se', 'z_crit', 'alpha',
                   'V_window', 'V_reference', 'V_between', 'nu', 'blocks', 'tau_hi_windows')


def guard_tolerance_ref(c):
    """The machine-readable gate_a_departure.v1 line the evaluator parses (space-separated key=value, repr floats)."""
    g = c['guard_spec']
    return 'gate_a_departure.v1 ' + ' '.join('%s=%s' % (k, repr(g[k]) if isinstance(g[k], float) else g[k]) for k in GUARD_SPEC_KEYS)
CHECK_METRIC = {'pre_injection.non2xx_abs_delta': 'ns_non2xx_ratio_delta', 'post_recovery.non2xx_abs_delta': 'ns_non2xx_ratio_delta',
                'pre_injection.p95_rel_delta': 'ns_http_p95_rel_delta', 'post_recovery.p95_rel_delta': 'ns_http_p95_rel_delta',
                'baseline.max_non2xx_ratio': 'baseline_non2xx_level', 'baseline.min_requests_per_second': 'ns_request_rate',
                'baseline.max_queue_depth': 'baseline_queue_level', 'pre_injection.queue_depth_add': 'slot_queue_depth_growth',
                'post_recovery.queue_depth_add': 'slot_queue_depth_growth'}
UNITS = {'guard': 'windows', 'slot_fraction': 'operations', 'ratio': 'requests', 'quantile': 'observations', 'rate_ratio': 'operations', 'gauge_growth': 'observations',
         'event': 'events', 'rate_guard': 'requests'}


def _crit_unit(metric):
    from .iface import metrics
    return metrics.CATALOGUE[metric]['unit']


GATE_A_ASSUMPTION = ('ASSUMPTION GATE_A_REPRESENTATIVE: the r6 R6-2.3 false-REJECT bound holds for worlds whose pooled Gate-A segments '
                     'are representative of the episode regime; a regime whose dwell is longer than the Gate-A span is a disclosed '
                     'limitation, not a controlled error (operator decision CAMP-V2-2: accept the conditional claim, or require a '
                     'world-level regime measurement)')


def contract_checks(acc_rec, family, policy_sha, member=None):
    """The I4 acceptance.checks[] of a compiled acceptance record (one per compiled check; none dropped)."""
    from .iface import metrics
    out = []
    m_rej = acc_rec['holm']['m']
    m_guard = (acc_rec.get('guard_family') or {}).get('k') or 1
    fa = acc_rec['holm']['alpha_R']
    ga = (acc_rec.get('guard_family') or {}).get('guard_alpha', fa)
    for c in acc_rec['checks']:
        cid = c['id']
        metric = c['metric'] or (GUARD_METRIC if c['group'] == 'guard' else CHECK_METRIC[cid])
        role = ('effect' if c['group'] == 'effect' else 'recovery' if cid.startswith('recovery.') else
                'baseline' if cid.startswith(('baseline.', 'guard.')) else 'stationarity')     # guards: pre-injection, role baseline
        if role == 'effect':
            op, direction = c['op'], ('decrease' if c['op'] == '<=' else 'increase')
        elif role == 'recovery':
            op, direction = c['op'], ('decrease' if c['op'] == '>=' else 'increase')
        elif cid == 'baseline.min_requests_per_second':
            op, direction = '>=', 'decrease'
        elif c['group'] == 'guard':
            op, direction = '<=', 'increase'
        else:
            op, direction = '<=', 'increase'
        mde = c['mde']['value']
        sc = c.get('unit_scale_per_s')
        if c['group'] == 'guard':       # D = (S(W) - reference) / se: the standardized collateral departure (dimensionless)
            mde_v = c['guard_spec']['standardized_mde']
        elif sc:                        # a share of update attempts stated as refusals per second (I10 unit per_s)
            mde_v = mde * sc
        elif c['statistic'] == 'rate_ratio':
            mde_v = 1 - mde
        elif cid.endswith('p95_rel_delta'):
            mde_v = c['mde_rel']                                   # ns_http_p95_rel_delta: relative change, unit ratio
        elif c['statistic'] == 'rate_guard':
            mde_v = c['threshold'] - mde                           # ns_request_rate: the rate at the minimum deficit (per_s)
        elif cid == 'baseline.max_non2xx_ratio':
            mde_v = (c.get('p0') or 0.0) + mde                     # baseline_non2xx_level: the degraded level
        else:
            mde_v = mde
        hist = metrics.CATALOGUE[metric]['histogram']
        res = c.get('resolution') or {}
        nw = c['n_required']['window']
        # I4 1.7 amended (D-STAT-1): n_required is the EFFECTIVE count; the raw count needed is n_required x inflation, inflation =
        # the pinned upper-CI phi x tau the binomial statistics deflate k and n by (floor(k / infl), floor(n / infl))
        infl_c = max(1.0, c['ess_rule'].get('inflation') or 1.0)
        n_val = 1 if c['statistic'] == 'event' else max(1, int(math.floor((nw or 1) / infl_c + 1e-9)))
        g = c['group']
        notes = '; '.join(x for x in (
            'Q01 clause %s (%s)' % (cid, c['q01_check']),
            {'rejection': 'allocation: Bonferroni, a fixed per-check level family_alpha / m (Q01 applies fixed thresholds; this equals Holm '
                          'step 1 at the disposition level; no step-down is applied or claimed)',
             'guard': 'allocation: guard family, Bonferroni; a departure from the Gate-A reference %s gives INCONCLUSIVE, never REJECT'
                      % c.get('reference'),
             'effect': 'allocation: intersection-union, each effect criterion at family_alpha (all must hold); non-inferiority H0 '
                       'delta <= the partial-injection boundary %s' % (c['mde'] or {}).get('h0_boundary')}[g],
            'two-sided |delta| <= tolerance' if c.get('direction') == 'two-sided' else None,
            'measure %s (I2 measures[])' % c['measure_id'] if c.get('measure_id') else None,
            'H0/H1 meaning: ' + c['meaning']) if x)
        out.append({
            'id': cid, 'role': role, 'member': member, 'metric': metric, 'h0': c['H0'], 'h1': c['H1'], 'direction': direction,
            'criterion': {'op': op, 'value': c['guard_spec']['z_crit'] if c['group'] == 'guard' else (c['threshold'] * sc if sc else c['threshold']),
                          'unit': _crit_unit(metric)},
            # rejection family: Bonferroni (fixed alpha / m per check; = Holm step 1 at the disposition; no step-down is applied).
            # effect criteria: intersection-union, each its own family of one at alpha (all must hold; the size is alpha).
            # rejection family: Bonferroni (fixed alpha / m per check, Q01's rule); effect criteria: intersection-union, each its own
            # family of one at alpha; guard checks: their own Bonferroni family (INCONCLUSIVE on departure). rank_rule is the I4 enum.
            'alpha_allocated': ({'holm_family': 'rejection', 'family_alpha': fa, 'm': m_rej, 'design_alpha': fa / m_rej,
                                 'rank_rule': 'bonferroni'} if g == 'rejection' else
                                {'holm_family': 'guard', 'family_alpha': ga, 'm': m_guard, 'design_alpha': ga / m_guard,
                                 'rank_rule': 'bonferroni'} if g == 'guard' else
                                {'holm_family': 'effect.%s' % c['metric'], 'family_alpha': fa, 'm': 1, 'design_alpha': fa,
                                 'rank_rule': 'bonferroni'}),
            'power': {'target': c['power_required'], 'at_mde': min(1.0, max(0.0, c['power']))},
            'mde_ref': {'policy_sha256': policy_sha, 'family': family, 'metric': metric, 'value': mde_v},
            'n_required': {'value': n_val, 'unit': UNITS[c['statistic']],
                           'formula': 'effective count floor(n_w / inflation) of the compiled minimum window ops n_w = %s at count '
                                      'assurance %s (baseline %s raw); a binomial statistic is judged on floor(k / inflation) of '
                                      'floor(n / inflation), baseline and window alike' % (
                               nw, c['ess_rule']['count_assurance'], c['n_required']['baseline'])},
            'n_effective_rule': {'method': 'event' if c['statistic'] == 'event' else 'integrated_autocorrelation',
                                 'formula': 'variance = max(parametric model with n / (phi x tau), the measured variance of the '
                                            'window-level statistic at the judged lengths over >= %d healthy windows, upper CI); every '
                                            'judged window spans >= %d integrated autocorrelation times (Sokal windowing)' % (
                                                c['ess_rule'].get('K_REP', 10), c['ess_rule'].get('N_EFF_MIN', 10)),
                                 'inflation': infl_c},
            'histogram_resolution': ({'applies': True, 'bounds_s': [b for b in (acc_rec['measured_inputs']['series'].get(c['series'], {})
                                                                                 .get('le') or []) if b > 0] or None,
                                      'halfwidth_at_criterion': res.get('baseline_bucket_s') if res.get('baseline_bucket_s') is not None
                                      else res.get('half_width_s'),
                                      'rule': 'value = the FULL width of the bucket at the baseline quantile (the bias bound of one '
                                              'estimate); ' + res.get('rule', '')}
                                     if hist else {'applies': False, 'bounds_s': None, 'halfwidth_at_criterion': None,
                                                   'rule': 'counter / gauge / event statistic: no histogram resolution term'}),
            'disposition_rules': dict({'INFEASIBLE': ' | '.join(acc_rec['infeasible_rules']),
                                       'INCONCLUSIVE': ' | '.join(acc_rec['inconclusive_rules'])},
                                      **({} if c['statistic'] == 'event' else {'inconclusive': {'n_below': 'n_required_x_inflation'}})),
            'tolerance_ref': guard_tolerance_ref(c) if g == 'guard' else
            (cid if not cid.startswith(('effect.', 'recovery.')) else 'families.%s.%s[%s]' % (
                list(acc_rec['tolerances']['families'])[0], 'effect' if role == 'effect' else 'recovery', c['metric']))
            if c.get('in_q01_record', True) else 'NOT IN THE Q01 RECORD: contract check %s judged by the V2 evaluator (UNSUPPORTED)' % cid,
            'notes': notes})
        if g == 'guard':
            gs = c['guard_spec']
            out[-1].update(guard=True, on_fail='INCONCLUSIVE')
            out[-1]['n_required'] = {'value': gs['base_windows'], 'unit': 'windows',
                                     'formula': 'every %g s base window of the %g s %s window present (S(W) is the statistic of '
                                                'exactly these windows)' % (gs['step_s'], gs['length_s'], gs['window'])}
            out[-1]['n_effective_rule'] = {'method': 'batch_means', 'inflation': 1.0,
                                           'formula': 'Gate-A effective blocks of max(T, 2 tau) = %.4g, OBM dof nu = 1.5 (blocks - 1) '
                                                      '= %.4g; batch-means IAT tau_hi %.4g windows' % (
                                                          gs['blocks'], gs['nu'], gs['tau_hi_windows'])}
            out[-1]['disposition_rules'] = {
                'INFEASIBLE': 'refused at compile when the Gate-A evidence cannot measure the variance (plateau, memory, dof rules) or '
                              'the guard power is below target',
                'INCONCLUSIVE': 'a departure |D| > z_crit, or a missing base window: INCONCLUSIVE, never REJECT; it takes precedence '
                                'over a Q01 REJECT of the same episode',
                'inconclusive': {'n_below': 'n_required_x_inflation'}}
        if hist and out[-1]['histogram_resolution']['bounds_s'] is None:
            raise ContractError('%s: a histogram check without a measured bucket layout' % cid)
    return out


V1_FREE = ('world', 'healthy', 'members', 'guard_reference')


def _v1_inputs(mi):
    """Paths of V1_REFERENCE numbers in the planning inputs that would feed the admission envelope (review M-5)."""
    out = []

    def walk(x, path):
        if isinstance(x, dict):
            if x.get('provenance') == 'V1_REFERENCE' and 'value' in x:
                out.append(path)
                return
            for k, v in x.items():
                walk(v, '%s.%s' % (path, k))
    for k in V1_FREE:
        walk((mi or {}).get(k), k)
    return out


def governance_problems(contract, policy, proposal=None, adopted_proposal_sha256=None, ledger=None):
    """Why a contract may not be FROZEN (review M-6): the science policy must be the pinned one, ADOPTED, decided before freeze_at;
    the governing proposal (V2-SC-1 r6) must be recorded and be the proposal the adoption record adopted
    (adopted_proposal_sha256, from the GO record); the measurement seal must precede the freeze. [] = may be FROZEN."""
    from . import acceptance as acc
    why = []
    pin = contract['acceptance']['tolerances']['policy_sha256']
    if (policy or {}).get('content_sha256') != pin:
        why.append('the science policy %s is not the pinned %s' % ((policy or {}).get('content_sha256'), pin))
    ad = (policy or {}).get('adoption') or {}
    fz = acc._t(contract['freeze_at'])
    if (policy or {}).get('status') != 'ADOPTED' or acc._t(ad.get('decided_at')) is None or acc._t(ad.get('decided_at')) >= fz:
        why.append('the science policy is %s (adoption decided_at %s): FROZEN needs ADOPTED with decided_at < freeze_at %s' % (
            (policy or {}).get('status'), ad.get('decided_at'), contract['freeze_at']))
    if not proposal or not proposal.get('sha256'):
        why.append('the governing proposal (V2-SC-1 r6) sha256 is not recorded')
    elif proposal.get('sha256') != adopted_proposal_sha256:
        why.append('the governing proposal sha %s is not the adopted r6 sha %s' % (proposal.get('sha256'), adopted_proposal_sha256))
    if not ((contract.get('provenance') or {}).get('gate_a_coverage') or {}).get('meets'):
        why.append('D-STAT-4: the pooled Gate-A evidence is below the FROZEN coverage rule (provenance.gate_a_coverage)')
    ms = contract.get('measurement_seal') or {}
    if acc._t(ms.get('sealed_at')) is None or acc._t(ms.get('sealed_at')) >= fz:
        why.append('measurement_seal.sealed_at %s is not strictly before freeze_at' % ms.get('sealed_at'))
    # D-STAT-3: the contract's attempts against the anchored subject ledger (production unless a test ledger is passed); FROZEN
    # needs the PRODUCTION ledger in every case (re-review #4): a test-ledger contract is never FROZEN
    from . import attempts as at_
    led = ledger if ledger is not None else at_.AttemptLedger()
    why += ['attempts: %s' % w for w in at_.verify_contract_attempts(contract, led)]
    if not led.production or ((contract.get('provenance') or {}).get('attempts') or {}).get('ledger') != 'production':
        why.append('FROZEN needs the production attempt ledger: this contract was compiled or is verified through a test ledger')
    return why


def build_v2(environment, profile, steps, measured_inputs, safety, acceptance_rec, records, tolerances_path, contract_id,
             policy=None, executor_ref=None, lifecycle_by=None, targets=None, proposal=None, adopted_proposal_sha256=None,
             ledger=None):
    """odys.factory.v2.experiment-contract.v2 for ONE single-family experiment from a COMPILED acceptance record.

    records: {world_profile, world_measurement, fault_requirements, derivation_input, science_policy} (the stamped I1/I2/I3 records).
    The acceptance is the compiled record only (no passthrough: a measured_inputs['acceptance'] is refused); the v1 envelope sections
    are build()'s, with its V1 power floors replaced by the compiled acceptance (min ops, offsets, judged windows) and member power
    at the Holm design level. Returns the stamped contract; status FROZEN when an executor config is attached, else DRAFT."""
    from . import acceptance as acc
    from .iface import contract as ic, metrics
    if 'acceptance' in (measured_inputs or {}):
        raise ContractError('measured_inputs.acceptance: acceptance is compiled (acceptance.py), never passed through')
    if os.path.isabs(tolerances_path or '') or '..' in (tolerances_path or '').split('/'):
        raise ContractError('acceptance.tolerances.path must be relative to the contract directory (review M-10): %r' % tolerances_path)
    v1in = _v1_inputs(measured_inputs)
    if v1in:
        raise ContractError('INFEASIBLE V1_INPUT: V1_REFERENCE numbers may not feed the admission envelope (review M-5): %s; measure '
                            'them on this world or obtain an explicit operator adoption as a retained safety-planning constraint' % v1in)
    if (acceptance_rec or {}).get('status') not in ('COMPILED', 'COMPILED_PARTIAL') or not acc.verify(acceptance_rec):
        raise ContractError('a contract needs a COMPILED, digest-verified acceptance record (got %s)' % (acceptance_rec or {}).get('status'))
    # D-STAT-3: only a governing record (compiled through the anchored subject ledger) and only as the ledger records it
    from . import attempts as at_
    ledger = ledger if ledger is not None else at_.AttemptLedger()
    att_why = at_.verify_acceptance(acceptance_rec, ledger)
    if att_why:
        raise ContractError('acceptance attempts do not verify against the subject ledger: %s' % '; '.join(att_why))
    if acceptance_rec['attempts']['subject'] != at_.subject_id(records['world_profile']['content_sha256'], acceptance_rec['family']):
        raise ContractError('acceptance attempts subject %s is not this world profile and family' % acceptance_rec['attempts']['subject'])
    tol = acceptance_rec['tolerances']
    tol_bytes = acc.tolerances_bytes(acceptance_rec)
    import hashlib
    tol_sha = hashlib.sha256(tol_bytes).hexdigest()
    if tol_sha in ic.V1_RECORD_SHAS:
        raise ContractError('the V1 %s record is never the governing tolerances' % ic.V1_RECORD_SHAS[tol_sha])
    if len(steps) != 1:
        raise ContractError('build_v2 compiles a single-family contract; compounds go through compound_spec (I7)')
    W = acceptance_rec['windows']
    fam = acceptance_rec['family']
    pol_rec = records['science_policy']
    eff = [c for c in acceptance_rec['checks'] if c['group'] == 'effect']
    prim = eff[0]
    n_min = max(1, int(math.ceil((prim['n_required']['window'] or 1))))
    st = [dict(steps[0], ttl_s=W['ttl_s'], offset_s=max(float(steps[0].get('offset_s', 0.0)), W['baseline_s'] + W['pre_injection_s']),
               judged_window_s=W['effect_s'])]
    mi = dict(measured_inputs)
    mi['members'] = {k: dict(v) for k, v in mi['members'].items()}
    sid = st[0]['step_id']
    if not (mi['members'][sid].get('amplification') or {}).get('world'):
        raise ContractError('INFEASIBLE CAPACITY: no amplification measured on this world for %s (review M-5: the class-pool / V1-rho '
                            'fallbacks are not used for a v2 contract)' % sid)
    mi['members'][sid]['amplification'] = {'world': mi['members'][sid]['amplification']['world']}
    # m-6: the executor load is the Gate-A load the acceptance was compiled at (front-door plan of the measured world profile)
    wp_ = records['world_profile']
    plan = ((wp_.get('traffic_plan') or {}).get('front_door') or {}).get('plan_milli_rps') or []
    if len(plan) != 1:
        raise ContractError('INFEASIBLE EXECUTOR: the world profile must carry the single front-door plan the Gate-A stage ran (got %s)' % plan)
    lam_g = plan[0] / 1000.0
    nsr = acceptance_rec['measured_inputs']['series']['namespace']
    stress_m = max(1.0, nsr['rate_hi'] / nsr['rate']) if nsr.get('rate') else None
    if stress_m is None:
        raise ContractError('INFEASIBLE CAPACITY: no measured namespace rate for the stress factor')
    nwb = 1 / (prim['n_required']['window'] or 1) + 1 / (prim['n_required']['baseline'] or 1)
    se0 = prim.get('se0') or 0.0
    sd_op = se0 / math.sqrt(nwb) if nwb > 0 and se0 > 0 else 1e-6
    if prim['statistic'] == 'rate_ratio':
        eff_v, crit_v = prim['mde']['value'], 1 - prim['threshold']
    elif prim['statistic'] == 'event':
        eff_v, crit_v = 1.0, 0.5
    else:
        eff_v, crit_v = prim['mde']['value'], prim['threshold']
    mi['members'][sid]['baseline'] = {
        'op_sd': num(max(sd_op, 1e-9), 'MEASURED', 'per-op sd of the primary effect statistic from the pre-injection measurement (compiled)'),
        'effect': num(eff_v, 'DECLARED', 'justified minimum effect (science policy %s)' % pol_rec['content_sha256'][:12]),
        'criterion': num(crit_v, 'DECLARED', 'compiled acceptance threshold (acceptance %s)' % acceptance_rec['digest'][:12])}
    gate_src = 'the Gate-A front-door plan of world profile %s (the load the acceptance was compiled at)' % wp_['content_sha256'][:12]
    pv2 = _merge({'band': None, 'effect_test': 'acceptance_threshold', 'alpha_allocation': 'holm',
                  'min_requests': num(n_min, 'MEASURED', 'compiled n_required of %s' % prim['id']),
                  'min_p95_ops': num(n_min, 'MEASURED', 'compiled n_required of %s' % prim['id']),
                  'alpha': acceptance_rec['holm']['alpha_R'],
                  # M-5: no V1 planning margin / stress on the veto path: the class-S ceiling itself at the measured upper-CI load
                  'planning_margin': num(1.0, 'DECLARED', 'no planning margin: the class-S guard ceiling is compared with the measured '
                                                          'upper-CI load (stress)'),
                  'stress': num(stress_m, 'MEASURED', 'namespace rate upper 95 %% CI (with the measured dispersion x autocorrelation) / '
                                                      'mean over the Gate-A evidence'),
                  'executor': {'effect_offset_s': W['effect_offset_s'], 'plans': 'fixed', 'load_cap_permille': 1000,
                               'fixed_rps': num(lam_g, 'MEASURED', gate_src),
                               'min_rps': num(lam_g, 'MEASURED', gate_src + ' (the executor runs exactly this load)'),
                               'max_rps': num(lam_g, 'MEASURED', gate_src)}}, policy or {})
    # the envelope's count assurance equals the compiler's (m-6)
    pv2['power'] = float(acceptance_rec['checks'][0]['ess_rule']['count_assurance'])
    v1rec = build(environment, profile, st, mi, safety, pv2, contract_id=contract_id)
    wp, wm, fr, di = records['world_profile'], records['world_measurement'], records['fault_requirements'], records['derivation_input']
    ref = lambda r: {'schema': r['schema'], 'sha256': r['content_sha256']}  # noqa: E731
    checks = contract_checks(acceptance_rec, fam, pol_rec['content_sha256'])
    by = lifecycle_by or {}
    lc = {'discovery': {'at': wp['produced_at'], 'inputs': {'world_profile_sha256': wp['content_sha256']},
                        'by': by.get('discovery', wp.get('producer', 'world profile producer'))},
          'pre_injection_measurement': {'at': wm['measured_at'], 'inputs': {'world_measurement_sha256': wm['content_sha256'],
                                                                           'stage_sha256sums_sha256': wm['stage']['sha256sums_sha256']},
                                        'by': wm['exporter']['tool'], 'evidence_ids': [s['evidence_id'] for s in wm['segments']]},
          'derivation': {'at': di['produced_at'], 'inputs': {'derivation_input_sha256': di['content_sha256'],
                                                             'fault_requirements_sha256': fr['content_sha256'],
                                                             'science_policy_sha256': pol_rec['content_sha256'],
                                                             'acceptance_digest': acceptance_rec['digest']},
                         'by': 'ops/factory/v2/acceptance.py'},
          'freeze': {'at': acceptance_rec['freeze_at'], 'inputs': {'tolerances_sha256': tol_sha, 'derivation_sha256': acceptance_rec['digest']},
                     'by': by.get('freeze', 'ops/factory/v2/tools/contract_cli.py')},
          'admission': None}
    labels = {c['id']: {'value': c['v1_reference']['value'], 'source': 'V1 Q01 class-B value (label only)'} for c in
              acceptance_rec['checks'] if c.get('v1_reference')}
    tg = (targets or {}).get(sid) or {'service': (fr['target_eligibility']['eligible'] or [{}])[0].get('service'),
                                      'slot': (fr['target_eligibility']['eligible'] or [{}])[0].get('slot')}
    keep = ('capacity', 'schedule', 'workload', 'amplification', 'power', 'safety', 'envelope', 'at_rate', 'verdict', 'binding', 'causes',
            'conditions', 'provenance')
    rec = {k: v1rec[k] for k in keep}
    rec['capacity'] = rec['capacity'] or {}
    conds = list(rec['conditions'])
    for u in acceptance_rec.get('unsupported') or []:
        conds.append('UNSUPPORTED %s %s (%s): %s -> %s' % (u['role'], u['metric'], u['family'], u['reason'], u['disposition']))
    # lead ruling (RS5 cs5): every contract records the representativeness assumption its false-REJECT bound is conditional on
    conds.append(GATE_A_ASSUMPTION)
    rec['conditions'] = sorted(set(conds))
    cov = acceptance_rec.get('gate_a_coverage') or {}
    rec['provenance'] = dict(rec['provenance'], compiler=acceptance_rec.get('compiler'),
                             attempts=at_.contract_view(acceptance_rec['attempts']), gate_a_coverage=cov,
                             assumptions={'gate_a_representative': GATE_A_ASSUMPTION})
    rec.update({
        'schema': SCHEMA_V2, 'contract_id': contract_id, 'status': 'DRAFT', 'effective': False,
        'adoption': ('governing proposal %s sha256 %s; science policy %s sha256 %s status %s, adoption %s; acceptance intent %s. FROZEN only '
                     'with an ADOPTED policy decided before freeze_at (governance_problems); effective only through the operator authority, '
                     'never automatically' % ((proposal or {}).get('id', 'V2-SC-1 r6 (not supplied)'), (proposal or {}).get('sha256'),
                                              pol_rec['policy_id'], pol_rec['content_sha256'], pol_rec['status'],
                                              json.dumps(pol_rec.get('adoption'), sort_keys=True), acceptance_rec.get('intent'))),
        'scope': dict(v1rec['scope'], world_profile=ref(wp)),
        'lifecycle': lc, 'freeze_at': acceptance_rec['freeze_at'],
        'acceptance': {'tolerances': {'path': tolerances_path, 'sha256': tol_sha, 'schema': tol['schema'],
                                      'derivation_sha256': acceptance_rec['digest'], 'policy_sha256': pol_rec['content_sha256']},
                       'metric_catalogue': {'schema': metrics.SCHEMA, 'sha256': metrics.example()['content_sha256']},
                       'family_wise': {'method': 'bonferroni', 'alpha': acceptance_rec['holm']['alpha_R'],
                                       'controlled': pol_rec['family_wise']['controlled'] + ' ' + acceptance_rec['controlled']},
                       'checks': checks},
        'v1_reference': {'governing': False, 'source': 'V1 C12 Q01 v2 ddf3e512 / C13 Q01 v3 b0a354d3 class-B values: comparison labels only '
                                                       '(V2-SC-1 r6: never a floor, ceiling, fallback or veto)',
                         'labels': labels, 'envelope_rule': v1rec.get('v1_reference')},
        'executor': executor_ref or {'schema': common.schema('executor-config'), 'sha256': '0' * 64},
        'policy_adoption': dict({'policy_sha256': pol_rec['content_sha256'], 'status': pol_rec['status'],
                                 'proposal': {'id': (proposal or {}).get('id', 'V2-SC-1-r6 (not supplied)'),
                                              'sha256': (proposal or {}).get('sha256') or '0' * 64}},
                                **({'adoption_record': {'schema': 'odys.factory.v2.go-record', 'sha256': common.sha256_obj(pol_rec['adoption'])},
                                    'decided_at': pol_rec['adoption']['decided_at'], 'decided_by': pol_rec['adoption']['decided_by']}
                                   if pol_rec.get('adoption') else {})),
        'measurement_seal': {'sealed_at': wm['stage']['sealed_at'], 'stage_sums_sha256': wm['stage']['sha256sums_sha256'],
                             'evidence_ids': [s_['evidence_id'] for s_ in wm['segments']]},
        'evaluation': dict(EVALUATOR),
        'members': {'compound_spec': None, 'by_step': {sid: {'family': fam, 'actuator': fr['actuator'],
                                                             'target': {'service': tg['service'], 'slot': tg.get('slot')},
                                                             'fault_requirements': ref(fr), 'derivation_input': ref(di),
                                                             # M-4 residual: the planned actuator parameters that fed the minimum
                                                             # effects; the I5 executor config reads this same field
                                                             'planning': dict(v1rec['members'][sid], actuator_params=_finite(
                                                                 acceptance_rec.get('planned_params') or {}),
                                                                 # Q-1 carrier: the I2 measures[] (e.g. F07-E4-PAUSE-HELD,
                                                                 # F08-M-CONSUME-RATIO) the V2 evaluator reads, copied verbatim
                                                                 **({'measures': copy.deepcopy(records['fault_requirements'][
                                                                     'measures'])} if records['fault_requirements'].get('measures')
                                                                    else {}))}}},
        'notes': ['acceptance compiled by acceptance.py from the pre-injection measurement; tolerances record = Q01 shape %s' % tol['schema'],
                  'the I5 executor config is attached after the freeze (attach_executor; status DRAFT -> FROZEN); a placeholder executor '
                  'sha of 64 zeros means not yet attached; executor is outside the scientific_sha256']})
    if v1rec['verdict'] == 'INADMISSIBLE':
        rec['notes'].append('envelope INADMISSIBLE: %s' % (v1rec.get('binding') or {}).get('detail'))
    if not cov.get('meets'):
        rec['notes'].append('D-STAT-4: the pooled Gate-A evidence (%s segments, span %s s, min gap %s s) is below the FROZEN coverage '
                            'rule %s: this contract can only be DRAFT' % (cov.get('segments'), cov.get('span_s'), cov.get('min_gap_s'),
                                                                         cov.get('required')))
    rec['scientific_sha256'] = ic.scientific_sha256(rec)
    rec = common.stamp(_finite(rec))
    problems = ic.validate(rec)
    if problems:
        raise ContractError('experiment-contract.v2 does not validate: %s' % '; '.join(problems[:20]))
    if executor_ref:
        rec = attach_executor(rec, executor_ref, pol_rec, proposal, acceptance_rec.get('intent'), adopted_proposal_sha256, ledger)
    return rec


def attach_executor(contract, executor_ref, policy=None, proposal=None, intent=None, adopted_proposal_sha256=None, ledger=None):
    """Attach the I5 executor-config reference (scientific_sha256 unchanged). The contract becomes FROZEN only when the acceptance was
    compiled with intent FROZEN and governance_problems() is empty (an ADOPTED policy decided before freeze_at, the governing
    proposal recorded); otherwise it stays DRAFT with the executor attached."""
    from .iface import contract as ic
    rec = {k: v for k, v in contract.items() if k != 'content_sha256'}
    rec['executor'] = executor_ref
    why = governance_problems(contract, policy, proposal, adopted_proposal_sha256, ledger)
    if intent != 'FROZEN':
        why.append('the acceptance was compiled with intent %s (FROZEN needs intent FROZEN)' % intent)
    rec['status'] = 'DRAFT' if why else 'FROZEN'
    out = common.stamp(rec)
    if out['scientific_sha256'] != ic.scientific_sha256(out):
        raise ContractError('attaching the executor changed the scientific view')
    return out
