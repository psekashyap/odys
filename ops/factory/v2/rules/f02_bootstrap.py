"""F02-MTA-1-BOOTSTRAP-1: the PROPOSED evidence-bootstrap amendment to F02-MTA-1 (F02-MTA-1-LIFT-READINESS.md section 4).

STATUS: PROPOSED, DRAFT, INERT. Nothing here is adopted. Dossier: docs/factory-v2/F02-MTA-1-BOOTSTRAP-AMENDMENT-DOSSIER.md.

Why an amendment: F02-MTA-1 derives A from >= 5 MEASURED F02 E2 amplification observations on the world regime, and there are
0 V2 F02 episodes, so the ordinary rule refuses every F02 plan. The lane below is the only way to obtain those observations: at
most 5 sequential fresh F02 E2 episodes on small_sparse at 100 ms, screened in-episode at the raise-only V1 floor A = 6.43,
stress 1.25, ceiling 300 rps; each measured amp is recorded as MEASURED evidence; any amp > 6.43 or any breaching guard tick
voids the lane (f02_mta1.record_void), which re-imposes the hold through f02_mta1.admission_causes; after 5 recorded,
non-void observations the lane closes and the ordinary rule (f02_mta1.derive, n >= 5) derives A.

Activation (every condition, re-checked on EVERY call; any problem means the lane is INERT and the F02 hold stands):
  1. the operator's LIFT-F02-MTA-1.json verifies (f02_mta1.adoption, rules/lift.py: mode 0444, stamp, rule sha256 and the
     f02_mta1.py module bytes, decision / dossier / review re-hash, review VERDICT: NO BLOCKER);
  2. the lift record's `conditions` carry exactly one entry equal to condition() (this amendment's id, RULE_SHA256 and the
     sha256 of THIS module's bytes, so any later edit of this file voids the activation);
  3. the decision file the lift binds contains the exact line DECISION_LINE (the decision field this amendment requires);
  4. the review the lift binds names RULE_SHA256.
The lift's draft content_sha256 covers `conditions`, and the review must already name that draft sha (lift.adopt), so the
review binds these bytes twice.

What this module does NOT do: it does not compile experiment options, change the planner's selection, or make F02 runnable.
The one-command path still refuses F02 (planner.hold_problems): the sealed experiment-options.v2 the release requires for an
F02 factory-run cannot reproduce the default E2 experiment the other families run (dossier section 6).
"""
import os
import re
import sys

if __package__ in (None, ''):   # run as a script: python3 -I -B ops/factory/v2/rules/f02_bootstrap.py
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
    import v2.rules  # noqa: F401
    __package__ = 'v2.rules'

from .. import common, contract_builder as cb, executor_config as ec
from . import f02_mta1 as base

AMENDMENT_ID = 'F02-MTA-1-BOOTSTRAP-1'
OBS_SCHEMA = common.schema('f02-bootstrap-observation')
_A = base.RULE['amplification']['a_floor']
_STRESS = base.RULE['stress_floor']

RULE = {
    'amendment_id': AMENDMENT_ID, 'version': 1,
    'amends': {'rule_id': base.RULE_ID, 'rule_sha256': base.RULE_SHA256},
    'nature': 'evidence-bootstrap lane: the ONLY change to F02-MTA-1 is that, while the lane is OPEN, the L2 screen uses the '
              'raise-only floor A instead of an A derived from >= min_evidence_n MEASURED observations; every other F02-MTA-1 '
              'refusal, the guard, its ceilings, stress, Q01, DQ and acceptance are unchanged; it can only refuse or record',
    'lane': {'max_episodes': base.RULE['amplification']['min_evidence_n'], 'order': 'sequential: one lane episode at a time, the '
             'next only after the previous one is recorded (record())', 'attempts_per_episode': 1, 'fresh_world': True,
             'family': base.FAMILY, 'actuator': base.ACTUATOR, 'scenario': 'E2', 'regime': 'small_sparse',
             'params': {'latency_ms': 100}},
    'screen': {'metric': ec.SCREEN_METRIC, 'amplification': _A['value'], 'amplification_provenance': _A['provenance'],
               'amplification_source': _A['source'], 'stress': _STRESS['value'], 'ceiling_rps': ec.INTERNAL_CEILING_RPS,
               'missing_telemetry': 'refused (release episodeharness.screen: ErrScreenRefused, no injection)'},
    'planner_budget_share': 0.5,
    'recording': 'each lane episode E2 stage -> f02_mta1.stage_evidence (amp MEASURED, regime small_sparse), recorded write-once '
                 '0444 as OBS-<seq>-<id>.json under <store>/registry/f02-mta1/bootstrap',
    'void': 'any recorded amp > the screen amplification or any breaching guard tick: f02_mta1.record_void (the hold is re-imposed '
            'without further decision) and the lane is VOID; no further lane episode',
    'after': 'after max_episodes recorded non-void observations the lane is CLOSED; A = f02_mta1.derive(regime small_sparse, those '
             'observations) under the ordinary rule (n >= min_evidence_n), never below the floor',
    'activation': 'LIFT-F02-MTA-1 verifies; its conditions carry condition() (amendment id, this rule sha256, this module sha256); '
                  'its decision file contains DECISION_LINE exactly; its review names this rule sha256',
}
RULE_SHA256 = common.sha256_obj(RULE)
DECISION_LINE = 'ADOPT-AMENDMENT: %s rule_sha256=%s' % (AMENDMENT_ID, RULE_SHA256)
MODULE = os.path.abspath(__file__)

INERT, OPEN, CLOSED, VOID = 'INERT', 'OPEN', 'CLOSED', 'VOID'


class LaneRefused(ValueError):
    pass


def condition(module_path=MODULE):
    """The lift `conditions` entry that adopts this amendment (lift.draft(..., conditions=[condition()]))."""
    return {'amendment_id': AMENDMENT_ID, 'rule_sha256': RULE_SHA256, 'module': base.lift.ref(module_path)}


def activation(approved_root, module_path=MODULE):
    """[] when the amendment is adopted and binds; otherwise the exact problems (the lane is INERT, the hold stands)."""
    rec, p = base.adoption(approved_root)
    if p:
        return ['HOLD_IN_FORCE %s: %s' % (base.LIFT_ID, x) for x in p]
    conds = [c for c in rec.get('conditions') or [] if isinstance(c, dict) and c.get('amendment_id') == AMENDMENT_ID]
    if len(conds) != 1:
        return ['the verified %s lift carries %d %s condition(s); the bootstrap lane needs exactly one (the operator decision did '
                'not adopt the amendment)' % (base.LIFT_ID, len(conds), AMENDMENT_ID)]
    c, why = conds[0], []
    if c.get('rule_sha256') != RULE_SHA256:
        why.append('the lift adopts amendment rule %s, the installed rule is %s (a rule change needs a new review and decision)' % (
            str(c.get('rule_sha256'))[:12], RULE_SHA256[:12]))
    mod = c.get('module') or {}
    if not os.path.isfile(module_path) or common.sha256_file(module_path) != mod.get('sha256'):
        why.append('the amendment module %s is not the reviewed bytes %s' % (module_path, str(mod.get('sha256'))[:12]))
    dec = (rec.get('decision') or {}).get('path')
    if not dec or DECISION_LINE not in common.read_text(dec).splitlines():
        why.append('the decision file does not contain the exact line %r' % DECISION_LINE)
    rv = (rec.get('review') or {}).get('path')
    if not rv or RULE_SHA256 not in common.read_text(rv):
        why.append('the review does not name the amendment rule sha256 %s' % RULE_SHA256[:12])
    return why


def lane_constants():
    """The constants the lane screens and voids against (the f02_mta1.void_check shape)."""
    return {'A': cb.num(RULE['screen']['amplification'], _A['provenance'], '%s bootstrap floor (%s)' % (AMENDMENT_ID, _A['source'])),
            'stress': dict(_STRESS), 'ceilings': {'internal': cb.num(RULE['screen']['ceiling_rps'], 'V1_REFERENCE', 'guard v4 internal')},
            'rule_sha256': RULE_SHA256}


def _dir(store):
    if not store:
        raise LaneRefused('a lab store is required')
    return os.path.join(store, 'registry', 'f02-mta1', 'bootstrap')


def observations(store):
    """(records in seq order, problems). An edited, unreadable or out-of-sequence record fails closed."""
    d, out, why = _dir(store), [], []
    for n in sorted(os.listdir(d)) if os.path.isdir(d) else ():
        if not (n.startswith('OBS-') and n.endswith('.json')):
            continue
        try:
            r = common.read_json(os.path.join(d, n))
        except (OSError, ValueError) as e:
            why.append('%s is unreadable: %s' % (n, e))
            continue
        if r.get('schema') != OBS_SCHEMA or not common.verify_stamp(r) or r.get('rule_sha256') != RULE_SHA256:
            why.append('%s is not an intact %s record of rule %s' % (n, OBS_SCHEMA, RULE_SHA256[:12]))
            continue
        out.append(r)
    if [r['seq'] for r in out] != list(range(1, len(out) + 1)):
        why.append('lane records are not the sequence 1..%d: %s' % (len(out), [r.get('seq') for r in out]))
    return out, why


def status(store, approved_root):
    """{'state': INERT | OPEN | CLOSED | VOID, 'used', 'remaining', 'problems'}."""
    act = activation(approved_root)
    if act:
        return {'state': INERT, 'used': 0, 'remaining': 0, 'problems': act}
    obs, why = observations(store)
    vs = base.voids(store)
    n, cap = len(obs), RULE['lane']['max_episodes']
    if why:
        return {'state': VOID, 'used': n, 'remaining': 0, 'problems': why}
    if vs or any(r['void'] for r in obs):
        return {'state': VOID, 'used': n, 'remaining': 0,
                'problems': ['the F02 hold is re-imposed by %d void record(s) %s' % (len(vs), [os.path.basename(v) for v in vs])]}
    if n >= cap:
        return {'state': CLOSED, 'used': n, 'remaining': 0, 'problems': []}
    return {'state': OPEN, 'used': n, 'remaining': cap - n, 'problems': []}


def check_screen(x, floor_a):
    """A pre_injection_screen through executor_config._screen (the Go bounds) plus the rule's own floors: A >= floor_a,
    stress >= the registered 1.25, ceiling <= the guard internal ceiling 300 rps. Returns the canonical screen."""
    try:
        s = ec._screen(x)
    except ec.ExecutorConfigError as e:
        raise LaneRefused(str(e))
    if s['amplification'] < floor_a - 1e-12:
        raise LaneRefused('pre_injection_screen.amplification %g is below the rule floor %g' % (s['amplification'], floor_a))
    if s['stress'] < _STRESS['value'] - 1e-12:
        raise LaneRefused('pre_injection_screen.stress %g is below the registered %g' % (s['stress'], _STRESS['value']))
    return s


def screen(store, approved_root):
    """(pre_injection_screen, basis) for the next F02 E2 episode, or LaneRefused with the exact reason.
    OPEN: the bootstrap floor A = 6.43. CLOSED: A = f02_mta1.derive over the lane's MEASURED observations (ordinary rule)."""
    st = status(store, approved_root)
    if st['state'] == OPEN:
        x = {k: RULE['screen'][k] for k in ('amplification', 'stress', 'ceiling_rps')}
        return check_screen(x, _A['value']), 'BOOTSTRAP %d/%d (%s)' % (st['used'] + 1, RULE['lane']['max_episodes'], AMENDMENT_ID)
    if st['state'] == CLOSED:
        obs, _ = observations(store)
        k, p = base.derive({'regime': RULE['lane']['regime'], 'evidence': [r['observation'] for r in obs]})
        if p:
            raise LaneRefused('the ordinary F02-MTA-1 rule refuses after the lane: %s' % '; '.join(p))
        x = {'amplification': k['A']['value'], 'stress': k['stress']['value'], 'ceiling_rps': k['ceilings']['internal']['value']}
        return check_screen(x, _A['value']), 'DERIVED n=%d (%s, %s)' % (k['evidence_n'], base.RULE_ID, k['A']['provenance'])
    raise LaneRefused('F02 bootstrap lane %s: %s' % (st['state'], '; '.join(st['problems'])))


def _observation_problems(o, seen):
    L = RULE['lane']
    if not isinstance(o, dict) or not isinstance(o.get('id'), str) or not o['id']:
        return ['the observation carries no id']
    why = []
    if o.get('actuator') != L['actuator'] or o.get('stage') != L['scenario']:
        why.append('%s is %s %s, not an %s %s observation' % (o['id'], o.get('actuator'), o.get('stage'), L['actuator'], L['scenario']))
    if o.get('regime') != L['regime']:
        why.append('%s regime %r is not %s' % (o['id'], o.get('regime'), L['regime']))
    if not isinstance(o.get('amp'), dict) or o['amp'].get('provenance') != 'MEASURED':
        why.append('%s amp is not MEASURED evidence' % o['id'])
    else:
        try:
            cb._v(o['amp'], 'amp')
        except cb.ContractError as e:
            why.append(str(e))
    if not isinstance(o.get('breaching_ticks'), int) or isinstance(o.get('breaching_ticks'), bool) or o['breaching_ticks'] < 0:
        why.append('%s carries no breaching-tick count (fail closed)' % o['id'])
    if o['id'] in seen:
        why.append('%s is already recorded' % o['id'])
    return why


def record(store, approved_root, observation):
    """Record one lane episode's MEASURED E2 observation (f02_mta1.stage_evidence output). Refused unless the lane is OPEN.
    A void observation first writes f02_mta1.record_void (the hold returns), then the lane record. Returns the lane status after."""
    st = status(store, approved_root)
    if st['state'] != OPEN:
        raise LaneRefused('F02 bootstrap lane %s: nothing is recorded (%s)' % (st['state'], '; '.join(st['problems']) or 'closed'))
    obs, _ = observations(store)
    why = _observation_problems(observation, {r['observation']['id'] for r in obs})
    if why:
        raise LaneRefused('observation refused: %s' % '; '.join(why))
    k = lane_constants()
    vc = base.void_check(observation, k)
    void_path = base.record_void(store, observation, k) if vc['void'] else None
    seq = len(obs) + 1
    d = _dir(store)
    if any(base.lift.under(d, p) for p in base.lift.PROTECTED):
        raise LaneRefused('refusing to write under a protected V1 root')
    os.makedirs(d, exist_ok=True)
    rec = common.stamp({'schema': OBS_SCHEMA, 'amendment_id': AMENDMENT_ID, 'rule_sha256': RULE_SHA256, 'seq': seq,
                        'observation': observation, 'void': vc['void'], 'void_reasons': vc['reasons'], 'void_record': void_path,
                        'recorded_at': common.utcnow()})
    common.write_once(os.path.join(d, 'OBS-%02d-%s.json' % (seq, re.sub(r'[^A-Za-z0-9._-]', '_', observation['id'])[:60])), rec)
    return dict(status(store, approved_root), recorded=seq, void=vc['void'], void_record=void_path)


def main(argv):
    import json
    if argv[:1] == ['rule']:
        print(json.dumps({'rule': RULE, 'rule_sha256': RULE_SHA256, 'decision_line': DECISION_LINE,
                          'module_sha256': common.sha256_file(MODULE)}, indent=1, sort_keys=True))
        return 0
    print(__doc__)
    return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
