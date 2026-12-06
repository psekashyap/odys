"""Contract-driven V2 queue admission (F07 / F08): the K0-K7 / R0-R5 queue-effect rules plus the contract's own queue checks, with
every acceptance threshold and window taken from the frozen I4 contract and the tolerance record it pins; never from a V1 record
(stdlib only; read-only).

  python3 -I -B factory/evaluator/run_evaluator.py queue-admission --contract C.json --stage DIR --seal-pin SHA \
      [--tolerances FILE] [--out FILE]
  exit 0 PASS, 1 FAIL, 2 MISSING, 3 REFUSED, 4 error or usage (fail closed; fo_case maps REFUSED / MISSING / error to HALT)

It replaces, for V2, the hidden V1 veto of the pinned V1 tool ops/factory/admission/lr_queue_effect_evidence.py (sha256 50958d7a...,
byte-identical for V1 / Cycle-1 use), which reads its growth threshold G, recovery ceiling and drain window D from the V1 Q01 v3 record
and hardcodes the V1 effect offset (15 s), pre-injection (180 s) and harness baseline (120 s).

Acceptance values (each from the contract or its record; refused, named, when the contract declares nothing usable):
  effect        every contract check of role effect on an I10 queue-series metric (I10 series 'queue'): slot_queue_depth_growth
                '>=' G drives K4 / K6 / R3 / R4 exactly as the V1 tool does; every other queue effect check (for example F08's
                slot_queue_consume_rate_ratio '<=', direction decrease) is judged as its own rule QE:<check id> on (B, X) by the
                v4 metric implementation. No queue effect check at all: QA_NO_EFFECT_CRITERION.
  recovery      every contract check of role recovery on an I10 queue-series metric: slot_queue_depth_growth '<=' ceiling drives
                K7's lag clause and R5; every other one is QR:<check id> on (B, RJ), RJ = [removal + D, harness recovery end].
                None at all: QA_NO_RECOVERY_CRITERION.
  D             record queue_drain.drain_seconds, else record recovery_observation.start_offset_seconds (both keys read exactly so);
                neither: QA_NO_DRAIN_WINDOW.
  gap           record telemetry.max_gap_seconds;   X = record families.<actuator>.effect_window (cleared = journal removal);
  B             [applied - timing.pre_injection_seconds - timing.min_baseline_seconds, applied];
  n             the check's n_required x the contract's n_effective_rule.inflation (observations: depth / lag samples in X;
                messages: consumed (R) / produced (K) in X).
A rule the contract gives no value for is NOT_APPLICABLE (named, never PASS, never counted).

Mechanism constants (lead ruling D-CONST-1, LEAD-RULING-V1-ORIGIN-CONSTANTS.md 3805e8c3; alpha = the policy alpha: design_alpha
of the contract's driving queue effect check (the slot_queue_depth_growth >= check, else the first queue effect check), z = the
one-sided normal quantile at 1 - alpha):
  #  constant                  value                         class                justification
  1  pause settle (K3)         export step_s                 DERIVED              a record fetched before the pause completes within one
                                                                                  scrape step; the export's own step_s (V1: 5 s)
  9  cover-before (K1)         2 x max_gap                   DERIVED              one full tolerated gap on each side of the application:
                                                                                  2 x record telemetry.max_gap_seconds (V1: 30 s)
  4  K3 pause limit           contract limit_records         FAMILY-DERIVED       review delta-3 MAJOR Q-1: C-F07's pause_advance_limit_records
     (#4 + #5)                 = pause_inflight_records +     (contract governs)   = pause_inflight_records (consumer_concurrency + poll_batch) +
                               pause_inflight_poisson_bound                        pause_inflight_poisson_bound (the least k with
                                                                                  P(Poisson(lambda_hi x h_hi) <= k) >= 1 - alpha, Little),
                                                                                  read from the contract (members planning measures
                                                                                  F07-E4-PAUSE-HELD); K3 PASS iff the position advance over
                                                                                  [applied + pause_settle_s, removed] <= limit_records.
                                                                                  The former F #5 (Poisson of log-end rate x step_s) is
                                                                                  removed: it let a never-paused consumer PASS (278 vs 17).
  6  R1 delay realised         hX - hB >= contract           FAMILY-DERIVED       C-F08's r1_handler_delta_min_s = d - z_(1-alpha) sigma
                               r1_handler_delta_min_s        (contract governs)   sqrt(1 / N_X + 1 / N_B) - res (r1_alpha, r1_se_s,
                                                                                  delay_resolution_s; D-CONST-2 res = 1 ms DECLARED in the
                                                                                  family record), read from F08-M-CONSUME-RATIO.
  7  R2 capacity               consumed(X) <= slack x C / hX FAMILY-DERIVED       C-F08's r2_capacity_slack = 1 + z_(1-alpha) sqrt(D /
                                                             (contract governs)   (mu_f,lo X')) + (h_hi + d) / X'; C = consumer_concurrency x
                                                                                  replicas from the contract members planning (or the I1
                                                                                  world profile with the I5 executor config replicas:
                                                                                  QA_REPLICAS_OVERRIDDEN / QA_REPLICAS_MISMATCH; absent:
                                                                                  MISSING, never FAIL); the I1 consumer_rps never enters.
     #4-#7 binding: where the contract carries a derived value's inputs, the value is recomputed and must agree (an integer
     exactly, a float to 1e-9 relative); an input present without its partners, or a disagreement, REFUSES (QA_DERIVED_INCOMPLETE
     / QA_DERIVED_MISMATCH); the old F formulas are never a fallback. Until a contract carries the family-derived values, K3 / R1
     / R2 do not govern admission: NOT_APPLICABLE (QA_NO_DERIVED_VALUES, named), never PASS, never counted.
  8  lag agreement (K5)        90 % of samples               KEPT, V1-origin      an evidence-integrity definition: queue_depth (consumer
                                                                                  gauge) and the broker offsets are two unaligned sample
                                                                                  grids; a shortfall is MISSING, never FAIL.

A contract that fails the I4 checks (evaluate.contract_problems, rev 1.3 rules included), pins a V1 record (contract.V1_RECORD_SHAS),
whose record bytes / schema do not match its pin, or whose checks are not the record's is REFUSED with a named reason; no rule is
judged. K6 is the I10 kafka_offset_lag_growth (I10 1.4: log_end - position, max over X - max over B) and its I6 row names it; K3
(absolute advance while paused) is a V1 mechanism rule, not the I10 kafka_position_advance (window / baseline), so its row carries
no I10 metric name. K5 (lag agreement) is a measurement-consistency rule: a shortfall is MISSING, never FAIL. With no explicit seal
pin the stage is never trusted from its sibling <stage>.SEAL.sha256 (QA_SEAL_PIN_UNTRUSTED).
"""
import datetime
import hashlib
import json
import math
import os
import re

from ..iface import contract as i4
from ..iface import metrics as i10
from . import evaluate as E
from . import prom
from . import q01
from . import seal
from . import tolerances as T
from . import q01_contract as v4

SCHEMA = 'odys.factory.v2.queue-admission.v1'   # evaluator-local output; per-rule rows are I6 CHECK-shaped
V1_TOOL_SHA256 = '50958d7aba086e36e03ad79d4a08e0626590a7f427835305c6458aab66de1264'
QUEUE_ACTUATORS = ('F-KAFKA-CONSUMER-SLOWDOWN', 'F-RABBIT-CONSUMER-SLOWDOWN')
QUEUE_METRICS = frozenset(n for n, e in i10.CATALOGUE.items() if e['series'] == 'queue' and not e.get('compound_only'))
MECHANISM = {'lag_agree_fraction': 0.9}   # D-CONST-1 #8: kept, V1-origin (evidence integrity; a shortfall is MISSING)
DERIVED = {'pause_settle_s': 'contract F07-E4-PAUSE-HELD pause_settle_s, else the export SUMMARY step_s',
           'cover_before_s': '2 x record telemetry.max_gap_seconds',
           'k3_limit_records': 'contract F07-E4-PAUSE-HELD limit_records (C-F07 pause_advance_limit_records)',
           'r1_handler_delta_min_s': 'contract F08-M-CONSUME-RATIO r1_handler_delta_min_s (C-F08)',
           'r2_capacity_slack': 'contract F08-M-CONSUME-RATIO r2_capacity_slack (C-F08)'}
# review delta-3 Q-1: the family-derived values queue admission reads, per actuator: the I2 measure whose params carry them
# (contract members.by_step.<m>.planning.measures.<measure id>, C's _measures params dict; a value is a number or {value, ...})
DERIVED_MEASURE = {'F-KAFKA-CONSUMER-SLOWDOWN': 'F07-E4-PAUSE-HELD', 'F-RABBIT-CONSUMER-SLOWDOWN': 'F08-M-CONSUME-RATIO'}
F07_REQUIRED = ('limit_records', 'pause_inflight_records', 'pause_inflight_poisson_bound')
F08_REQUIRED = ('r1_handler_delta_min_s', 'r1_alpha', 'r2_capacity_slack', 'delay_resolution_s')
RULE_METRICS = {'K3': 'position advance while paused (V1 mechanism rule; I10 kafka_position_advance is window / baseline)',
                'K6': 'I10 kafka_offset_lag_growth (log_end - position, max over X - max over B)'}
EXIT = {'PASS': 0, 'FAIL': 1, 'MISSING': 2, 'REFUSED': 3}
NA = 'NOT_APPLICABLE'


class Refused(Exception):
    pass


def parse_ts(s):
    m = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?Z', s or '')
    if not m:
        raise ValueError('not an RFC 3339 UTC instant: %r' % s)
    t = datetime.datetime.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    return t + (float('0' + m.group(2)) if m.group(2) else 0.0)


# ------------------------------------------------------------------ parameters from the contract

def params_from_contract(contract_path, tolerances_path=None):
    """(params, info): every acceptance value with its source; raises Refused with a named reason."""
    try:
        with open(contract_path, 'rb') as f:
            c = json.loads(f.read())
    except (OSError, ValueError) as e:
        raise Refused('QA_CONTRACT_UNREADABLE: %s' % e)
    probs = E.contract_problems(c) if isinstance(c, dict) else ['not an object']
    if probs:
        if any('V1' in p and 'acceptance.tolerances.sha256' in p for p in probs):
            raise Refused('QA_V1_RECORD_GOVERNING: the contract pins a V1 record (%s)' % c['acceptance']['tolerances']['sha256'])
        raise Refused('QA_CONTRACT_INVALID: %s' % '; '.join(probs[:5]))
    acc = c['acceptance']['tolerances']
    if acc['sha256'] in i4.V1_RECORD_SHAS:
        raise Refused('QA_V1_RECORD_GOVERNING: %s' % i4.V1_RECORD_SHAS[acc['sha256']])
    if acc.get('path'):
        tpath = acc['path'] if os.path.isabs(acc['path']) else os.path.join(os.path.dirname(os.path.abspath(contract_path)), acc['path'])
    elif tolerances_path:
        tpath = tolerances_path   # pinned by sha only: verified below
    else:
        raise Refused('QA_NO_RECORD_PATH: acceptance.tolerances.path is absent and no tolerances file was given')
    try:
        with open(tpath, 'rb') as f:
            raw = f.read()
    except OSError as e:
        raise Refused('QA_RECORD_UNREADABLE: %s' % e)
    tsha = hashlib.sha256(raw).hexdigest()
    if tsha in i4.V1_RECORD_SHAS:
        raise Refused('QA_V1_RECORD_GOVERNING: the record bytes are the V1 %s record' % i4.V1_RECORD_SHAS[tsha])
    if tsha != acc['sha256']:
        raise Refused('QA_RECORD_PIN: record sha256 %s, pinned %s' % (tsha, acc['sha256']))
    try:
        t = T.parse(raw)
    except T.ToleranceError as e:
        raise Refused('QA_RECORD_INVALID: %s' % e)
    tp = T.validate(t)
    if t['schema'] != acc['schema']:
        tp.append('record schema %s is not acceptance.tolerances.schema %s' % (t['schema'], acc['schema']))
    tp += E.record_matches_contract(t, c['acceptance']['checks'])
    if tp:
        raise Refused('QA_RECORD_INVALID: %s' % '; '.join(tp[:5]))
    mem = list(c['members']['by_step'].values())
    if c['scope']['relationship'] != 'single' or len(mem) != 1 or mem[0]['actuator'] not in QUEUE_ACTUATORS:
        raise Refused('QA_NOT_A_QUEUE_CONTRACT: queue admission judges one F07 / F08 member (%s)' % [m['actuator'] for m in mem])
    act = mem[0]['actuator']
    fam = t['families'].get(act)
    if fam is None:
        raise Refused('QA_NO_FAMILY: the record has no %s family' % act)
    checks = c['acceptance']['checks']
    eff = [k for k in checks if k['role'] == 'effect' and k['metric'] in QUEUE_METRICS]
    rec = [k for k in checks if k['role'] == 'recovery' and k['metric'] in QUEUE_METRICS]
    if not eff:
        raise Refused('QA_NO_EFFECT_CRITERION: the contract has no effect check on an I10 queue-series metric %s' % sorted(QUEUE_METRICS))
    if not rec:
        raise Refused('QA_NO_RECOVERY_CRITERION: the contract has no recovery check on an I10 queue-series metric')
    qd, ro = t.get('queue_drain'), t.get('recovery_observation')
    if qd is not None:
        D, dsrc = float(qd['drain_seconds']), 'record queue_drain.drain_seconds'
    elif ro is not None:
        D, dsrc = float(ro['start_offset_seconds']), 'record recovery_observation.start_offset_seconds'
    else:
        raise Refused('QA_NO_DRAIN_WINDOW: the record has neither queue_drain.drain_seconds nor recovery_observation.start_offset_seconds')
    g = [k for k in eff if k['metric'] == 'slot_queue_depth_growth' and k['criterion']['op'] == '>=']
    ceil = [k for k in rec if k['metric'] == 'slot_queue_depth_growth' and k['criterion']['op'] == '<=']
    p = {'actuator': act, 'service': mem[0]['target']['service'], 'slot': mem[0]['target']['slot'],
         'G': float(g[0]['criterion']['value']) if g else None, 'g_check': g[0] if g else None,
         'ceiling': float(ceil[0]['criterion']['value']) if ceil else None,
         'effect_checks': [k for k in eff if k not in g], 'recovery_checks': [k for k in rec if k not in ceil],
         'D': D, 'gap': float(t['telemetry']['max_gap_seconds']), 'telemetry': dict(t['telemetry']),
         'effect_window': fam['effect_window'], 'pre_s': float(t['timing']['pre_injection_seconds']),
         'baseline_s': float(t['timing']['min_baseline_seconds'])}
    src = {'G': ('contract check %s criterion' % g[0]['id']) if g else None,
           'ceiling': ('contract check %s criterion' % ceil[0]['id']) if ceil else None, 'D': dsrc,
           'effect_checks': [k['id'] for k in p['effect_checks']], 'recovery_checks': [k['id'] for k in p['recovery_checks']],
           'gap': 'record telemetry.max_gap_seconds', 'effect_window': 'record families.%s.effect_window' % act,
           'pre_s': 'record timing.pre_injection_seconds', 'baseline_s': 'record timing.min_baseline_seconds'}
    p['capacity'], src['capacity'] = _contract_capacity(mem[0])
    p['derived'], src['derived'] = family_derived(mem[0], act)
    p['planning_replicas'] = _pval(((mem[0].get('planning') if isinstance(mem[0].get('planning'), dict) else {}) or {}).get('replicas'))
    p['world_profile_ref'] = (c['scope'].get('world_profile') or {}).get('sha256')
    p['executor_ref'] = (c.get('executor') or {}).get('sha256')
    info = {'contract_id': c['contract_id'], 'contract_sha256': i4.scientific_sha256(c), 'tolerances_sha256': tsha, 'sources': src}
    return p, info


def _pval(v):
    if isinstance(v, dict):
        v = v.get('value')
    return v if isinstance(v, int) and not isinstance(v, bool) and v >= 1 else None


def _contract_capacity(member):
    """(consumer_concurrency x replicas, provenance) from the contract member's planning, or (None, None)."""
    pl = member.get('planning') if isinstance(member.get('planning'), dict) else {}
    cc, rp = _pval(pl.get('consumer_concurrency')), _pval(pl.get('replicas'))
    if cc is None or rp is None:
        return None, None
    return cc * rp, 'contract members planning: consumer_concurrency %d x replicas %d' % (cc, rp)


def _dnum(params, key):
    """A family-derived value: a number or {value: number} (None when absent; a non-number refuses)."""
    v = params.get(key)
    if v is None:
        return None
    v = v.get('value') if isinstance(v, dict) else v
    if isinstance(v, bool) or not isinstance(v, (int, float)) or not math.isfinite(v):
        raise Refused('QA_DERIVED_INCOMPLETE: the contract derived value %s %r is not a number' % (key, params.get(key)))
    return v


def _int_exact(v, key):
    if v != math.floor(v):
        raise Refused('QA_DERIVED_MISMATCH: the contract derived value %s %r is not an integer' % (key, v))
    return int(v)


def _rel_eq(a, b):
    return abs(a - b) <= 1e-9 * max(abs(a), abs(b))


def _together(params, keys, what):
    """All of keys present, or none: an input present without its partners refuses (QA_DERIVED_INCOMPLETE)."""
    have = [k for k in keys if params.get(k) is not None]
    if have and len(have) != len(keys):
        raise Refused('QA_DERIVED_INCOMPLETE: the contract carries %s for %s without %s' % (have, what, [k for k in keys if k not in have]))
    return bool(have)


def poisson_upper(mean, conf):
    """The least k with P(Poisson(mean) <= k) >= conf (0 for mean <= 0): C-F07 poisson_upper, summed term by term."""
    if mean <= 0:
        return 0
    k, term = 0, math.exp(-mean)
    cdf = term
    while cdf < conf:
        k += 1
        term *= mean / k
        cdf += term
    return k


def family_derived(member, actuator):
    """Review delta-3 Q-1: (the contract's family-derived K3 / R1 / R2 values, provenance), or (None, the NOT_APPLICABLE reason).
    The values govern; their inputs, where the contract carries them, are recomputed and must agree (Refused otherwise)."""
    mid = DERIVED_MEASURE.get(actuator)
    pl = member.get('planning') if isinstance(member.get('planning'), dict) else {}
    ms = pl.get('measures') if isinstance(pl.get('measures'), dict) else {}
    params = ms.get(mid)
    if mid is None or params is None:
        return None, ('QA_NO_DERIVED_VALUES: the contract carries no %s derived values (members planning measures.%s, review delta-3 '
                      'Q-1): this rule does not govern admission' % (mid, mid))
    if not isinstance(params, dict):
        raise Refused('QA_DERIVED_INCOMPLETE: members planning measures.%s is not an object' % mid)
    req = F07_REQUIRED if mid == 'F07-E4-PAUSE-HELD' else F08_REQUIRED
    missing = [k for k in req if params.get(k) is None]
    if missing:
        raise Refused('QA_DERIVED_INCOMPLETE: members planning measures.%s lacks %s' % (mid, missing))
    d = {k: _dnum(params, k) for k in req}
    why = []
    if mid == 'F07-E4-PAUSE-HELD':
        lim, inf_, bnd = (_int_exact(d[k], k) for k in F07_REQUIRED)
        if lim != inf_ + bnd:
            raise Refused('QA_DERIVED_MISMATCH: limit_records %d is not pause_inflight_records %d + pause_inflight_poisson_bound %d' % (lim, inf_, bnd))
        if _together(params, ('poll_batch_records',), 'pause_inflight_records'):
            cc = _pval(pl.get('consumer_concurrency'))
            pb = _int_exact(_dnum(params, 'poll_batch_records'), 'poll_batch_records')
            if cc is None:
                raise Refused('QA_DERIVED_INCOMPLETE: poll_batch_records without members planning consumer_concurrency')
            if inf_ != cc + pb:
                raise Refused('QA_DERIVED_MISMATCH: pause_inflight_records %d is not consumer_concurrency %d + poll_batch_records %d' % (inf_, cc, pb))
            why.append('pause_inflight_records = consumer_concurrency %d + poll_batch_records %d' % (cc, pb))
        if _together(params, ('lambda_hi', 'handler_hi_s'), 'pause_inflight_poisson_bound'):   # C's E4 params always carry alpha
            if params.get('alpha') is None:
                raise Refused('QA_DERIVED_INCOMPLETE: lambda_hi / handler_hi_s without alpha for pause_inflight_poisson_bound')
            lam, h, a = (_dnum(params, k) for k in ('lambda_hi', 'handler_hi_s', 'alpha'))
            got = poisson_upper(lam * h, 1 - a)
            if got != bnd:
                raise Refused('QA_DERIVED_MISMATCH: pause_inflight_poisson_bound %d is not the recomputed %d (lambda_hi %g x h_hi %g, alpha %g)'
                              % (bnd, got, lam, h, a))
            why.append('pause_inflight_poisson_bound recomputed (lambda_hi x h_hi %g, alpha %g)' % (lam * h, a))
        settle = _dnum(params, 'pause_settle_s')
        if settle is not None and not settle > 0:
            raise Refused('QA_DERIVED_MISMATCH: pause_settle_s %r is not positive' % settle)
        out = {'limit_records': lim, 'pause_inflight_records': inf_, 'pause_inflight_poisson_bound': bnd, 'pause_settle_s': settle}
    else:
        thr, a, slack, res = (d[k] for k in F08_REQUIRED)
        if not (0 < a <= 0.5) or not res > 0 or not slack > 0:
            raise Refused('QA_DERIVED_MISMATCH: r1_alpha %r in (0, 0.5], delay_resolution_s %r and r2_capacity_slack %r > 0' % (a, res, slack))
        old = pl.get('delay_resolution_s')   # a planning-level declaration (D-CONST-2) must agree with the family's
        if old is not None and not _rel_eq(_dnum(pl, 'delay_resolution_s'), res):
            raise Refused('QA_DERIVED_MISMATCH: members planning delay_resolution_s %r is not measures.%s delay_resolution_s %r' % (old, mid, res))
        z = v4._z(1 - a)
        delay_ms = _dnum(params, 'delay_ms')
        if _together(params, ('r1_se_s', 'delay_ms'), 'r1_handler_delta_min_s') if params.get('r1_se_s') is not None else False:
            got = delay_ms / 1000.0 - z * _dnum(params, 'r1_se_s') - res
            if not _rel_eq(got, thr):
                raise Refused('QA_DERIVED_MISMATCH: r1_handler_delta_min_s %r is not the recomputed %r' % (thr, got))
            why.append('r1_handler_delta_min_s recomputed')
        r2_in = ('fault_capacity_lo_per_s', 'effect_counter_span_s', 'handler_hi_s')
        if _together(params, r2_in, 'r2_capacity_slack'):
            _together(params, r2_in + ('arrival_dispersion', 'delay_ms'), 'r2_capacity_slack')
            D_, mu, xc, h = (_dnum(params, k) for k in ('arrival_dispersion', 'fault_capacity_lo_per_s', 'effect_counter_span_s', 'handler_hi_s'))
            got = 1.0 + z * math.sqrt(D_ / (mu * xc)) + (h + delay_ms / 1000.0) / xc
            if not _rel_eq(got, slack):
                raise Refused('QA_DERIVED_MISMATCH: r2_capacity_slack %r is not the recomputed %r' % (slack, got))
            why.append('r2_capacity_slack recomputed')
        out = {'r1_handler_delta_min_s': thr, 'r1_alpha': a, 'r2_capacity_slack': slack, 'delay_resolution_s': res, 'delay_ms': delay_ms}
    return out, 'contract members planning measures.%s (%s)' % (mid, '; '.join(why) or 'no inputs carried: the values govern as declared')


def k3_rule(adv_pos, adv_end, dv, source):
    """(status, detail, values) of K3 PAUSE_HELD on the contract's family-derived limit (review delta-3 Q-1): NOT_APPLICABLE without
    it; PASS iff the position advance while paused <= limit_records."""
    kv = dict(position_advance=adv_pos, log_end_advance=adv_end)
    if dv is None:
        return NA, source, kv
    kv.update(limit_records=float(dv['limit_records']), pause_inflight_records=float(dv['pause_inflight_records']),
              pause_inflight_poisson_bound=float(dv['pause_inflight_poisson_bound']))
    return ('PASS' if adv_pos <= dv['limit_records'] else 'FAIL',
            'position advanced %g records while paused (<= limit_records %d = %d in flight + %d Poisson bound; %s); log end advanced %g'
            % (adv_pos, dv['limit_records'], dv['pause_inflight_records'], dv['pause_inflight_poisson_bound'], source, adv_end), kv)


def capacity_override_check(p, executor_config_path):
    """(capacity, provenance): the contract members planning capacity cross-checked against the bound I5 executor config (review
    delta-2 NIT): a world_overrides.replicas for the service that differs from the planning replicas -> (None, QA_REPLICAS_MISMATCH),
    so R2 is MISSING, never judged on replicas the executor does not deploy."""
    over, prov = executor_replicas(executor_config_path, p['executor_ref'], p['service'])
    if over is not None and over != p['planning_replicas']:
        return None, 'QA_REPLICAS_MISMATCH: contract members planning replicas %s, but %s' % (p['planning_replicas'], prov)
    return p['capacity'], '%s; %s' % (p['capacity_source'], prov)


def executor_replicas(path, ref_sha, service):
    """(replicas override or None, provenance) from an I5 executor config bound to the contract's executor ref (N-4)."""
    from .. import common
    from ..iface import executor as i5
    try:
        with open(path, 'rb') as f:
            ec = json.loads(f.read())
    except (OSError, ValueError) as e:
        raise Refused('QA_EXECUTOR_CONFIG_UNREADABLE: %s' % e)
    if not isinstance(ec, dict) or i5.validate(ec) or not common.verify_stamp(ec) or ec.get('content_sha256') != ref_sha:
        raise Refused('QA_EXECUTOR_CONFIG_NOT_BOUND: the executor config is not the contract executor %s' % ref_sha)
    for o in ((ec.get('world_overrides') or {}).get('replicas') or []):
        if o.get('service') == service:
            return o['replicas'], 'I5 executor config %s world_overrides.replicas[%s] = %d' % (ref_sha[:12], service, o['replicas'])
    return None, 'I5 executor config %s: no world_overrides.replicas for %s' % (ref_sha[:12], service)


def world_profile_capacity(path, ref_sha, service, slot, executor_config_path=None, executor_ref=None):
    """(consumer_concurrency x replicas, provenance) from an I1 world profile bound to the contract's scope.world_profile ref, with
    the replicas the executor config deploys (N-4): its world_overrides.replicas for the service, else the I1 value once the bound
    executor config shows no override; without an executor config the I1 (pre-override) replicas are refused (None, reason)."""
    from .. import common
    try:
        with open(path, 'rb') as f:
            wp = json.loads(f.read())
    except (OSError, ValueError) as e:
        raise Refused('QA_WORLD_PROFILE_UNREADABLE: %s' % e)
    if not isinstance(wp, dict) or not common.verify_stamp(wp) or wp.get('content_sha256') != ref_sha:
        raise Refused('QA_WORLD_PROFILE_NOT_BOUND: the world profile is not the contract scope.world_profile %s' % ref_sha)
    for sv in wp.get('services') or []:
        if sv.get('name') == service:
            for q in sv.get('queue_slots') or []:
                if q.get('slot') == slot and _pval(q.get('consumer_concurrency')) and _pval(sv.get('replicas')):
                    cc, rp = _pval(q['consumer_concurrency']), _pval(sv['replicas'])
                    if executor_config_path is None:
                        return None, ('QA_REPLICAS_OVERRIDDEN: only the I1 (pre-override) replicas %d are available; the executor config '
                                      'that may override them (world_overrides.replicas) was not given' % rp)
                    over, prov = executor_replicas(executor_config_path, executor_ref, service)
                    rp, rsrc = (over, prov) if over is not None else (rp, 'I1 replicas %d (%s)' % (rp, prov))
                    return cc * rp, 'I1 world profile %s: services[%s].queue_slots[%s].consumer_concurrency %d x replicas %d (%s)' % (
                        ref_sha[:12], service, slot, cc, rp, rsrc)
    return None, None


def _need(k):
    return k['n_required']['value'] * ((k.get('n_effective_rule') or {}).get('inflation') or 1.0), k['n_required']['unit']


# ------------------------------------------------------------------ evidence

def _series(read, export, name, **labels):
    path = os.path.join(export, name + '.json')
    if not os.path.isfile(path):
        return []
    d = json.loads(read(path))
    return [(s['metric'], [(float(t), float(v)) for t, v in s['values']]) for s in d['data']['result']
            if all(s['metric'].get(k) == v for k, v in labels.items())]


def at_or_before(vals, t):
    v = [x for x in vals if x[0] <= t]
    return v[-1] if v else None


def first_at_or_after(vals, t):
    v = [x for x in vals if x[0] >= t]
    return v[0] if v else None


def window(vals, a, b):
    return [x for x in vals if a <= x[0] <= b]


def max_gap(vals, a, b):
    pts = sorted({a, b} | {t for t, _ in vals if a <= t <= b})
    return max((y - x for x, y in zip(pts, pts[1:])), default=b - a)


class Rules(object):
    def __init__(self):
        self.rules = []

    def put(self, rid, status, detail, **values):
        self.rules.append({'id': rid, 'status': status, 'detail': detail, 'values': values})
        return status == 'PASS'

    def verdict(self):
        st = {r['status'] for r in self.rules} - {NA}
        return 'FAIL' if 'FAIL' in st else ('MISSING' if 'MISSING' in st or not st else 'PASS')


def _stage(read, stage):
    tg = json.loads(read(os.path.join(stage, 'plan', 'targets.json')))
    faults = tg['episode']['faults']
    if len(faults) != 1:
        raise ValueError('expected exactly one episode fault, got %s' % sorted(faults))
    fid, f = next(iter(faults.items()))
    jdir = os.path.join(stage, 'run', 'journal')
    js = [os.path.join(jdir, e, fid + '.json') for e in sorted(os.listdir(jdir)) if os.path.isfile(os.path.join(jdir, e, fid + '.json'))]
    if len(js) != 1:
        raise ValueError('expected one journal record for %s, got %d' % (fid, len(js)))
    return fid, f, tg['targets'][f['ref']], json.loads(read(js[0]))


def _recovery_end(read, stage, episode_id):
    """The harness recovery end from the sealed dataset manifest (None when unreadable)."""
    try:
        m = json.loads(read(os.path.join(stage, 'run', 'dataset', episode_id + '.json')))
        return parse_ts(m['phases']['faults'][0]['recovery']['end'])
    except (OSError, ValueError, KeyError, IndexError, TypeError):
        return None


def _contract_rule(r, prefix, k, stage, read, svc, slot, episode_id, telemetry, B, win):
    """One contract queue check judged on the stage by the v4 metric implementation (threshold on the point estimate)."""
    x = prom.Export(os.path.join(stage, 'prometheus-export'), ('queue_depth', 'queue_depth_known', 'up') + v4.EXPORT_METRICS, read=read)
    sub = {'target_service': svc, 'target_slot': slot, 'stage_dir': stage, 'episode_id': episode_id}
    ctx = q01.Context(x, sub, telemetry, (B[1], B[1]), read=read)
    m = v4.measure(ctx, {'metric': k['metric'], 'check': {}}, B, win, win, win)
    need, unit = _need(k)
    op, value = k['criterion']['op'], k['criterion']['value']
    vals = {'n_needed': need}
    if m.why:
        return r.put(prefix + k['id'], 'MISSING', '%s: %s' % (k['metric'], m.why), **vals)
    vals.update(value=m.v, n=m.n)
    if unit != v4.SPEC.get(k['metric'], (None, None))[1]:
        return r.put(prefix + k['id'], 'MISSING', 'n_required.unit %s does not count %s' % (unit, k['metric']), **vals)
    if m.n < need:
        return r.put(prefix + k['id'], 'MISSING', 'n %g < n_required x inflation %g %s' % (m.n, need, unit), **vals)
    ok = (op == '>=' and m.v >= value) or (op == '<=' and m.v <= value)
    return r.put(prefix + k['id'], 'PASS' if ok else 'FAIL', '%s = %.6g, contract criterion %s %g' % (k['metric'], m.v, op, value), **vals)


def judge(stage, p, read):
    """The K / R rules (same structure and ids as the V1 tool) with the contract's values, plus QE / QR contract checks."""
    fid, f, target, j = _stage(read, stage)
    if fid != p['actuator']:
        raise Refused('QA_STAGE_NOT_THE_CONTRACT: the stage fault %s is not the contract member %s' % (fid, p['actuator']))
    if (f['service'], f['slot']) != (p['service'], p['slot']):
        raise Refused('QA_STAGE_NOT_THE_CONTRACT: the stage target %s/%s is not the contract member %s/%s' % (f['service'], f['slot'], p['service'], p['slot']))
    mc = MECHANISM
    export = os.path.join(stage, 'prometheus-export')
    svc, slot, D, gap, ceiling, G = f['service'], f['slot'], p['D'], p['gap'], p['ceiling'], p['G']
    summary = json.loads(read(os.path.join(export, 'SUMMARY.json')))
    settle, cover_before = float(summary['step_s']), 2.0 * gap   # derived constants (module docstring)
    r = Rules()
    applied = parse_ts(j.get('applied_at')) if j.get('applied_at') else None
    removed = parse_ts(j.get('removed_at')) if j.get('removed_at') else None
    ident_ok = j.get('fault_id') == fid and j.get('actuation') == 'APPLIED' and applied is not None and removed is not None and removed > applied
    X = B = None
    if ident_ok:
        ew = p['effect_window']
        anchor = {'applied': applied, 'cleared': removed}
        X = (anchor[ew['from']] + ew['start_offset_seconds'], anchor[ew['to']] + ew['end_offset_seconds'])
        B = (applied - p['pre_s'] - p['baseline_s'], applied)
    doc = {'fault_id': fid, 'service': svc, 'queue_slot': slot, 'criterion': G, 'ceiling': ceiling, 'drain_s': D,
           'applied_at': j.get('applied_at'), 'removed_at': j.get('removed_at'), 'pause_settle_s': settle, 'cover_before_s': cover_before}
    depth = _series(read, export, 'queue_depth', service=svc, queue_slot=slot)
    dvals = depth[0][1] if len(depth) == 1 else []
    nG, uG = _need(p['g_check']) if p['g_check'] else (0, None)
    no_g = 'the contract declares no slot_queue_depth_growth >= effect check'

    def contract_checks():
        for k in p['effect_checks']:
            _contract_rule(r, 'QE:', k, stage, read, svc, slot, j.get('episode_id', ''), p['telemetry'], B, X)
        rend = _recovery_end(read, stage, j.get('episode_id', ''))
        for k in p['recovery_checks']:
            if rend is None or not rend > removed + D:
                r.put('QR:' + k['id'], 'MISSING', 'no recovery window [removal + %gs, harness recovery end] in the sealed manifest' % D)
            else:
                _contract_rule(r, 'QR:', k, stage, read, svc, slot, j.get('episode_id', ''), p['telemetry'], B, (removed + D, rend))

    if fid == 'F-KAFKA-CONSUMER-SLOWDOWN':
        part = (f.get('params') or {}).get('partition')
        topic = target.get('topic') or ''
        ok0 = ident_ok and target.get('kind') == 'kafka' and re.fullmatch(r'[A-Za-z0-9._-]{1,249}', topic) is not None and isinstance(part, int) and part >= -1
        r.put('K0', 'PASS' if ok0 else 'FAIL', 'kafka target topic %r, partition %r, journal %s %s..%s' % (topic, part, j.get('actuation'), j.get('applied_at'), j.get('removed_at')))
        if not ok0:
            return doc, r
        off = _series(read, export, 'queue_kafka_partition_offset', service=svc, queue_slot=slot)
        by = {}
        for m, vals in off:
            by.setdefault(int(m['partition']), {})[m['offset']] = vals
        need = (applied - cover_before, removed + D)
        cover = by and all(k in by[q] and window(by[q][k], *need) and max_gap(by[q][k], *need) <= gap for q in by for k in ('log_end', 'position'))
        if not r.put('K1', 'PASS' if cover else 'MISSING', ('broker offsets of %s/%s cover [applied - %gs, removed + %gs]' % (svc, slot, cover_before, D)) if cover else
                     'no complete queue_kafka_partition_offset evidence for %s/%s over [applied - %gs, removed + %gs]' % (svc, slot, cover_before, D),
                     partitions=sorted(by)):
            return doc, r
        parts = sorted(by)
        stamps = [{t for t, _ in by[q]['log_end'] if need[0] <= t <= need[1]} for q in parts]
        ok2 = all(s == stamps[0] for s in stamps) and (part == -1 or part in parts)
        if not r.put('K2', 'PASS' if ok2 else 'FAIL', 'partitions %s sampled together; paused scope %s' % (parts, 'whole topic' if part == -1 else part)):
            return doc, r
        paused = parts if part == -1 else [part]
        dv = p.get('derived')
        a, b = applied + (dv['pause_settle_s'] if dv and dv.get('pause_settle_s') else settle), removed
        adv_pos = adv_end = 0.0
        for q in paused:
            p0, p1 = first_at_or_after(by[q]['position'], a), at_or_before(by[q]['position'], b)
            e0, e1 = first_at_or_after(by[q]['log_end'], a), at_or_before(by[q]['log_end'], b)
            if not (p0 and p1 and e0 and e1) or p1[0] <= p0[0]:
                r.put('K3', 'MISSING', 'partition %d has no two offset samples inside the pause' % q)
                return doc, r
            adv_pos += p1[1] - p0[1]
            adv_end += e1[1] - e0[1]
        st, why, kv = k3_rule(adv_pos, adv_end, dv, p.get('derived_source'))
        r.put('K3', st, why, **kv)
        if G is None:
            r.put('K4', NA, no_g)
        else:
            r.put('K4', 'PASS' if adv_end >= G else 'FAIL', 'production during the pause %g records against >= %g (contract criterion)' % (adv_end, G), log_end_advance=adv_end)

        def lag_at(t):
            tot = 0.0
            for q in parts:
                e, z = at_or_before(by[q]['log_end'], t), at_or_before(by[q]['position'], t)
                if e is None or z is None:
                    return None
                tot += e[1] - z[1]
            return tot
        rate = adv_end / max(1.0, b - a)
        tol = 1 + math.ceil(rate * 10.0)
        pts = [(t, v, lag_at(t)) for t, v in window(dvals, applied, removed)]
        pts = [x for x in pts if x[2] is not None]
        agree = [x for x in pts if abs(x[1] - x[2]) <= tol]
        frac = len(agree) / len(pts) if pts else 0.0
        r.put('K5', 'PASS' if pts and frac >= mc['lag_agree_fraction'] else 'MISSING',   # a consistency shortfall: MISSING, never FAIL
              'queue_depth agrees with sum(log_end - position) within %d at %d of %d samples (>= %g needed)' % (tol, len(agree), len(pts), mc['lag_agree_fraction']),
              agree_fraction=frac, tolerance=tol)
        grid = sorted({t for q in parts for t, _ in by[q]['log_end']})
        lx = [v for v in (lag_at(t) for t in grid if X[0] <= t <= X[1]) if v is not None]
        lb = [v for v in (lag_at(t) for t in grid if B[0] <= t <= B[1]) if v is not None]
        if not lx or not lb:
            r.put('K6', 'MISSING', 'no offset-derived lag in the effect or baseline window')
        else:
            if G is None:
                r.put('K6', NA, no_g)
            elif not (uG in ('observations', 'messages') and (len(lx) if uG == 'observations' else adv_end) >= nG):
                r.put('K6', 'MISSING', 'n_required %g %s not met (%d lag samples, %g produced)' % (nG, uG, len(lx), adv_end))
            else:
                growth = max(lx) - max(lb)
                r.put('K6', 'PASS' if growth >= G else 'FAIL', 'offset-derived lag growth %g against >= %g' % (growth, G), growth=growth, baseline_max=max(lb))
            caught_all = True
            for q in paused:
                end_at_removal = at_or_before(by[q]['log_end'], removed)
                caught = [x for x in by[q]['position'] if removed < x[0] <= removed + D and x[1] >= end_at_removal[1]] if end_at_removal else []
                caught_all &= bool(caught)
            lj = [v for v in (lag_at(t) for t in grid if removed + D <= t <= removed + D + 5.0) if v is not None]
            if ceiling is not None:
                ok7 = caught_all and bool(lj) and lj[0] <= max(lb) + ceiling
                r.put('K7', 'PASS' if ok7 else 'FAIL', 'the group consumed every record produced during the pause and the lag is <= %g + %g by removal + %gs (lag then %s)'
                      % (max(lb), ceiling, D, lj[0] if lj else None))
            else:
                r.put('K7', 'PASS' if caught_all else 'FAIL', 'the group consumed every record produced during the pause by removal + %gs '
                      '(no contract depth ceiling: the lag clause is not judged)' % D)
        contract_checks()
    else:
        delay = float((f.get('params') or {}).get('delay_ms') or 0) / 1000.0
        ok0 = ident_ok and target.get('kind') == 'rabbitmq' and delay > 0 and len(depth) == 1
        r.put('R0', 'PASS' if ok0 else 'FAIL', 'rabbitmq target %s/%s, delay %gs, journal %s, %d queue_depth series' % (svc, slot, delay, j.get('actuation'), len(depth)))
        if not ok0:
            return doc, r
        cnt = _series(read, export, 'queue_consume_duration_seconds_count', service=svc, queue_slot=slot)
        sm = _series(read, export, 'queue_consume_duration_seconds_sum', service=svc, queue_slot=slot)
        if len(cnt) != 1 or len(sm) != 1:
            r.put('R1', 'MISSING', 'no single consume-duration series for %s/%s' % (svc, slot))
            return doc, r
        cv, sv = cnt[0][1], sm[0][1]

        def delta(vals, w):
            a, b = first_at_or_after(vals, w[0]), at_or_before(vals, w[1])
            return (b[1] - a[1], b[0] - a[0]) if a and b and b[0] > a[0] else (None, None)
        nX, tX = delta(cv, X)
        sX, _ = delta(sv, X)
        nB, _ = delta(cv, B)
        sB, _ = delta(sv, B)
        if not nX or not nB:
            r.put('R1', 'MISSING', 'no consumption in the effect or baseline window')
            return doc, r
        hX, hB = sX / nX, sB / nB
        dv = p.get('derived')
        if dv is None:
            r.put('R1', NA, p.get('derived_source'), handler_s=hX, baseline_handler_s=hB)
        elif dv['delay_ms'] is not None and abs(dv['delay_ms'] / 1000.0 - delay) > 1e-12:
            r.put('R1', 'MISSING', 'QA_DELAY_NOT_THE_CONTRACT: the stage delay %gs is not the contract delay_ms %g' % (delay, dv['delay_ms']),
                  handler_s=hX, baseline_handler_s=hB)
        else:
            thr = dv['r1_handler_delta_min_s']
            r.put('R1', 'PASS' if hX - hB >= thr else 'FAIL',
                  'mean handler time %.4fs under the fault, %.4fs in the baseline: added %.4fs (>= r1_handler_delta_min_s %.4fs, %s)' % (
                      hX, hB, hX - hB, thr, p.get('derived_source')), handler_s=hX, baseline_handler_s=hB, r1_handler_delta_min_s=thr,
                  delay_resolution_s=dv['delay_resolution_s'])
        mu = nX / tX
        if dv is None:
            r.put('R2', NA, p.get('derived_source'), consumed_per_s=mu)
        elif p.get('capacity') is None:
            r.put('R2', 'MISSING', '%s (the handler-limited capacity is not known; never assumed to be one consumer)' % (
                p.get('capacity_source') or 'no consumer_concurrency x replicas in the contract members planning or the I1 world profile'),
                consumed_per_s=mu)
        else:
            cap = p['capacity'] / hX
            slack = dv['r2_capacity_slack']
            r.put('R2', 'PASS' if mu <= slack * cap else 'FAIL', 'consumed %.4f/s under the fault <= r2_capacity_slack %.6g x capacity %d / '
                  'handler %.4fs = %.4f/s (%s; %s)' % (mu, slack, p['capacity'], hX, slack * cap, p.get('capacity_source'), p.get('derived_source')),
                  consumed_per_s=mu, capacity_per_s=cap, r2_capacity_slack=slack)
        if G is None:
            r.put('R3', NA, no_g)
        else:
            d0, d1 = at_or_before(dvals, X[0]), at_or_before(dvals, X[1])
            lam = (nX + ((d1[1] - d0[1]) if d0 and d1 else 0.0)) / tX
            needr = G / (X[1] - X[0])
            ok3 = lam - mu >= needr
            r.put('R3', 'PASS' if ok3 else 'FAIL', ('measured arrivals %.4f/s exceed consumption %.4f/s by %.4f/s (>= %.4f/s for %g in %gs)' if ok3 else
                                                   'INSUFFICIENT_ARRIVAL: measured arrivals %.4f/s, consumption %.4f/s, excess %.4f/s < %.4f/s needed for %g in %gs')
                  % (lam, mu, lam - mu, needr, G, X[1] - X[0]), arrival_per_s=lam, consumed_per_s=mu)
        dx, db = window(dvals, *X), window(dvals, *B)
        if G is None:
            r.put('R4', NA, no_g)
        elif not dx or not db:
            r.put('R4', 'MISSING', 'no queue depth in the effect or baseline window')
        elif not (uG in ('observations', 'messages') and (len(dx) if uG == 'observations' else nX) >= nG):
            r.put('R4', 'MISSING', 'n_required %g %s not met (%d depth samples, %g consumed)' % (nG, uG, len(dx), nX))
        else:
            growth = max(v for _, v in dx) - max(v for _, v in db)
            r.put('R4', 'PASS' if growth >= G else 'FAIL', 'queue depth growth %g against >= %g' % (growth, G), growth=growth, baseline_max=max(v for _, v in db))
            if ceiling is not None:
                dj = first_at_or_after(dvals, removed + D)
                r.put('R5', 'PASS' if dj and dj[1] <= max(v for _, v in db) + ceiling else 'FAIL', 'depth %s at removal + %gs against <= %g'
                      % (dj[1] if dj else None, D, max(v for _, v in db) + ceiling))
        if ceiling is None:
            r.put('R5', NA, 'the contract declares no slot_queue_depth_growth <= recovery check')
        elif G is None:
            if not db:
                r.put('R5', 'MISSING', 'no queue depth in the baseline window')
            else:
                dj = first_at_or_after(dvals, removed + D)
                r.put('R5', 'PASS' if dj and dj[1] <= max(v for _, v in db) + ceiling else 'FAIL', 'depth %s at removal + %gs against <= %g'
                      % (dj[1] if dj else None, D, max(v for _, v in db) + ceiling))
        contract_checks()
    return doc, r


PROVISIONAL_OF = {'K3': (None, 'position_advance'), 'K6': ('kafka_offset_lag_growth', 'growth'),
                  'R1': ('slot_queue_handler_mean_s', 'handler_s'), 'R4': ('slot_queue_depth_growth', 'growth')}


def i6_rows(rules, driver_rules=None):
    """I6 CHECK-shaped rows (QA:<rule>, NOT_APPLICABLE rules omitted); driver_rules: the same rules from a driver side, if any."""
    d = {x['id']: x for x in (driver_rules or [])}
    out = []
    for x in rules:
        if x['status'] == NA:
            continue
        metric, key = PROVISIONAL_OF.get(x['id'], (None, None))
        if x['id'].startswith(('QE:', 'QR:')):
            key = 'value'
        iv = x['values'].get(key) if key else None
        dx = d.get(x['id'])
        dv = (dx['values'].get(key) if dx and key else None)
        out.append(E._row('QA:' + x['id'], metric, dv if isinstance(dv, (int, float)) else None,
                          iv if isinstance(iv, (int, float)) else None, dx['status'] if dx else 'MISSING', x['status'], x['detail']))
    return out


def evaluate(contract_path, stage, seal_pin=None, tolerances_path=None, world_profile_path=None, executor_config_path=None):
    out = {'schema': SCHEMA, 'stage': os.path.abspath(stage), 'mechanism_constants': MECHANISM, 'derived_constants': DERIVED,
           'rule_metrics': RULE_METRICS}
    try:
        p, info = params_from_contract(contract_path, tolerances_path)
        p['capacity_source'] = info['sources']['capacity']
        p['derived_source'] = info['sources']['derived']
        if p['capacity'] is not None and executor_config_path:
            p['capacity'], p['capacity_source'] = capacity_override_check(p, executor_config_path)
            info['sources']['capacity'] = p['capacity_source']
        elif p['capacity'] is None and world_profile_path:
            p['capacity'], p['capacity_source'] = world_profile_capacity(world_profile_path, p['world_profile_ref'], p['service'], p['slot'],
                                                                         executor_config_path, p['executor_ref'])
            info['sources']['capacity'] = p['capacity_source']
        out.update(info, parameters={k: v for k, v in p.items() if k not in ('g_check', 'effect_checks', 'recovery_checks', 'planning_replicas')})
        if seal_pin is None:   # never the sibling <stage>.SEAL.sha256 alone (it would vouch for its own stage)
            raise Refused('QA_SEAL_PIN_UNTRUSTED: no explicit stage seal pin')
        st = seal.verify_structure(stage, pin=seal_pin)
        if st['problems']:
            raise Refused('QA_SEAL: %s' % '; '.join(st['problems'][:3]))
        reader = seal.SealedReader(stage, st['entries'])
        doc, r = judge(stage, p, reader)
        if reader.violations:
            raise Refused('QA_SEAL: %s' % '; '.join(reader.violations[:3]))
        out.update(doc, stage_seal_sha256=st['manifest_sha256'], rules=r.rules, verdict=r.verdict(), i6_checks=i6_rows(r.rules))
    except Refused as e:
        out.update(verdict='REFUSED', reason=str(e), rules=[], i6_checks=[])
    except (OSError, ValueError, KeyError, IndexError, TypeError, prom.ExportError) as e:
        out.update(verdict='REFUSED', reason='QA_EVIDENCE_UNREADABLE: %s: %s' % (type(e).__name__, e), rules=[], i6_checks=[])
    return out
