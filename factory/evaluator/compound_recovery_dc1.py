"""Compound recovery evaluator, DC-1 v2 extension (odys.factory.v2.compound-recovery.dc1v2.v1 r4): FACTORY diagnostic recovery
of V2-DC-1:F02>F01/v2 (executor token E4/v11 behind the 72427b7 run-level pre-injection gate, rebound from af2ad14 with the gate source unchanged; cause F-SERVICE-LATENCY, effect
F-POD-CRASH). Specification: this docstring and evaluator/compound_recovery.py.

Why a separate module. The evaluator evaluator/compound_recovery.py (odys.factory.v2.compound-recovery.v1 r3) credits IC-2v2,
DC-2v2 and QW-1v2; its scenario table does not list DC-1 v2. This module never edits or mutates r2: it executes r2's source as a
PRIVATE module object (never registered in sys.modules, never the object `import compound_recovery` returns), refuses unless
that object's contract is the r3 contract content this extension extends (BASE_CONTRACT_SHA256: a hash of data, not of source),
and replaces its module-level CONTRACT / CONTRACT_SHA256 / KEYS by this contract's. No source file is pinned (Rule 6). Every r2 check (CR-SEAL
... CR-AGGREGATE) then runs unchanged against the DC-1 v2 scenario row, exactly as r2 runs them for DC-2v2 (E4/v11, causal_chain,
AFTER_CAUSE_REMOVAL at cause removal + 20 s). This module adds ONE check, CR-GATE: the sealed manifest's pre_injection_gate
record (schema arena.factory.pre-injection-screen.v1, sha256 equal to the plan's staged gate pin, K >= 1, an admitted screen
projected below a ceiling <= 300 rps, screened with the staged gate's A / stress / ceiling; r1: internally consistent
(metric internal_http_rps, B finite > 0, projected == B x A x K x stress, baseline window inside the episode and before the first
injection), K equal to the D-2 pre-signed K when bound, and the manifest produced by exactly the source revision the plan ran
(a full 40-hex revision) from an unmodified tree), cross-checked by rules/f02_gate_evidence.gate_evidence. That the executor implements
the gate is shown by the manifest's own admitted gate record, never by a table of release revisions. Revision r1 supersedes r0 (CONTRACT_SHA256 1cfa5fd6...,
never adopted) after independent review 1. Revision r3 supersedes r2 (CONTRACT_SHA256 d7e78ecd...): it extends base
r3 (BASE_CONTRACT_SHA256 d1ae6c45..., which supersedes r2 d1301d44...) and, like it, accepts the E4/v11 chain run under the
world's own load-profile plan (scenario version 14, FactoryCausalChainVersion: only the traffic plan differs) exactly as version
11; every other version still FAILs CR-IDENTITY. A normal reviewed code change: the owner waived the adoption ceremony.
Revision r4 supersedes r3 (CONTRACT_SHA256 2622de11...): it extends base r4 (BASE_CONTRACT_SHA256 00261aec..., cd189345, owner
instruction 2026-12-09: an E4 cause removed by an attributed ODYS remediation keeps the effect member's own later start in
contract) and states the same e4_remediated_cause. The base moved to r4 without this extension, so from cd189345 on every
DC-1 v2 evaluation was INCONCLUSIVE (CR-BASE); DC-1 v2 is an E4 chain run by the same base code, so it takes r4 unchanged.
Missing evidence is INCONCLUSIVE; an explicit contradiction is FAIL (the r2 conventions).

Credit: a DC-1 v2 recovery CLAIM (credit()) is this evaluator's PASS; no adoption record is read. rules/f02_gate_evidence.gate_evidence
is a downgrade-only cross-check (it can only turn PASS into INCONCLUSIVE).

This is FACTORY diagnostic recovery crediting. It is not QUALIFY qualification and never sets training eligibility.
"""
import copy
import hashlib
import importlib.util
import json
import os
import re

from . import compound_recovery as _r2   # read only: never mutated (tests assert its state and bytes are unchanged)
from . import seal as sealmod

PASS, FAIL, INCONCLUSIVE, NOT_EVALUATED = _r2.PASS, _r2.FAIL, _r2.INCONCLUSIVE, _r2.NOT_EVALUATED
POD_CRASH = _r2.POD_CRASH
CAUSE = 'F-SERVICE-LATENCY'
DC1_ID = 'V2-DC-1:F02>F01/v2'          # rules/f02_path_a.DC1_ID
DC1_KEY = 'DC-1v2'                     # rules/f02_path_a.DC1_KEY, planner.COMPOUNDS
GATE_SCHEMA = 'arena.factory.pre-injection-screen.v1'   # executor_config.GATE_SCHEMA; af2ad14 dataset/manifest_gate.go:21
GATE_FILE = 'pre-injection-gate.json'                   # executor_config.GATE_FILE
REVISION_RE = re.compile(r'^[0-9a-f]{40}$')           # a full source revision, no suffix
GATE_METRIC = 'internal_http_rps'                     # executor_config.SCREEN_METRIC; harness ScreenMetric
PROJECTION_RTOL = 1e-9
GATE_CEILING_MAX = 300.0               # af2ad14 dataset/manifest_gate.go:31 GateInternalCeilingRPS (guard v4 internal max)

BASE_MODULE = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'compound_recovery.py')
BASE_CONTRACT_SHA256 = '00261aec32b6b92725e30bed9cdb2d239c714fbba9d87ada7f4be18cb5749234'   # base r4 (cd189345)

CONTRACT = {
    'contract_id': 'odys.factory.v2.compound-recovery.dc1v2.v1',
    'contract_version': 1,
    'contract_revision': 'r4',
    'supersedes': [{'revision': 'r0', 'contract_sha256': '1cfa5fd60addeb33b5e5a22a7ff37fc1e2715ca4c25f03e953609ec1388b1253'},
                   {'revision': 'r1', 'contract_sha256': '6ab14c547fbb3573057fd8c699b995c43255df7aa467a60f88379114e6e5c89c'},
                   {'revision': 'r2', 'contract_sha256': 'd7e78ecd62b8d92797d26f3e643dcca4af249aca7eda98d631ff07683c27c015'},
                   {'revision': 'r3', 'contract_sha256': '2622de11c681f082f5a7b8823aacf56522ce29416e2daf8b71c4ebea8bcb3726'}],
    'extends': {'contract_id': _r2.CONTRACT['contract_id'], 'contract_revision': 'r4', 'contract_sha256': BASE_CONTRACT_SHA256,
                'module': 'evaluator/compound_recovery.py',
                'reuse': 'r2 executed as a private module object with this contract table; r2 never mutated'},
    'scope': 'FACTORY diagnostic recovery of DC-1 v2 behind the release pre-injection gate; not QUALIFY qualification, not '
             'training eligibility',
    'manifest_schema': _r2.CONTRACT['manifest_schema'],
    'scenarios': {
        DC1_ID: {'key': DC1_KEY, 'token': 'E4/v11', 'shape': 'E4', 'scenario_version': 11, 'load_profile_version': 14,
                 'relationship': 'causal_chain',
                 'actuators': [CAUSE, POD_CRASH], 'recovery_anchors': ['', 'AFTER_CAUSE_REMOVAL'],
                 # f02_path_a.DC1_CONTRACT relationship: the effect on a distinct direct callee; the same service is refused
                 'distinct_services': True},
    },
    'effect_member': copy.deepcopy(_r2.CONTRACT['effect_member']),
    'e4_remediated_cause': _r2.CONTRACT['e4_remediated_cause'],   # base r4
    'phase_policy': copy.deepcopy(_r2.CONTRACT['phase_policy']),
    'post_cause_offset_ns': _r2.CONTRACT['post_cause_offset_ns'],
    'clearance_journal_equality': _r2.CONTRACT['clearance_journal_equality'],
    'recovery_deferral_values': list(_r2.CONTRACT['recovery_deferral_values']),
    'out_of_contract': list(_r2.CONTRACT['out_of_contract']),
    'gate': {'manifest_field': 'pre_injection_gate', 'schema': GATE_SCHEMA, 'file': GATE_FILE,
             'pin': 'manifest pre_injection_gate.sha256 == PLAN.json experiment.files[%s].sha256' % GATE_FILE,
             'retry_bound': 'K integer >= 1, record.retry_bound == K', 'verdict': 'SCREEN_ADMITTED, no unavailable_cause',
             'bounds': 'projected_rps < ceiling_rps <= %g' % GATE_CEILING_MAX,
             'screen': 'record (ceiling_rps, amplification, stress) == the staged gate file (executor_config.verify_gate_file)',
             'cross_check': 'rules/f02_gate_evidence.gate_evidence(compound=True): any problem it reports keeps CR-GATE from PASS',
             # r1 (review 1 MINOR-3): the record is internally consistent and bound to the D-2 pre-sign
             'consistency': {'metric': GATE_METRIC, 'baseline_median_rps': 'finite and > 0',
                             'projection': 'projected_rps == B x A x K x stress (relative tolerance %g)' % PROJECTION_RTOL,
                             'baseline_window': 'baseline_start <= baseline_end, inside [episode_start, episode_end], ending '
                                                'no later than the first member application',
                             'presign': 'K == the D-2 pre-signed K (the F02 step target.dc1_presign.retry_bound) when the '
                                        'record carries one'}},
    # the manifest itself was produced by the release the plan ran (exact 40-hex revision; any suffix, including the fixture
    # generator's -SCRATCH-HARNESS marker, is refused) from an unmodified source tree
    'provenance': {'source_revision': 'the plan\'s release revision (exact, 40 hex)', 'source_modified': 'not true'},
    'checks': list(_r2.CONTRACT['checks']) + ['CR-GATE'],
    'verdicts': [PASS, FAIL, INCONCLUSIVE],
}
CONTRACT_SHA256 = hashlib.sha256(json.dumps(CONTRACT, sort_keys=True, separators=(',', ':')).encode()).hexdigest()
KEYS = {v['key']: k for k, v in CONTRACT['scenarios'].items()}


def _base():
    """(private r2 module object configured with this contract, None) or (None, why). The object is never placed in
    sys.modules: r2's own module stays untouched."""
    try:
        with open(BASE_MODULE, 'rb') as f:
            raw = f.read()
    except OSError as e:
        return None, 'the base evaluator %s is unreadable: %s' % (BASE_MODULE, e)
    spec = importlib.util.spec_from_loader(__package__ + '._compound_recovery_r2_for_dc1v2', loader=None, origin=BASE_MODULE)
    mod = importlib.util.module_from_spec(spec)
    mod.__file__, mod.__package__ = BASE_MODULE, __package__
    exec(compile(raw, BASE_MODULE, 'exec'), mod.__dict__)   # noqa: S102 -- the repository's own r2 source
    if mod.CONTRACT_SHA256 != BASE_CONTRACT_SHA256:
        return None, 'the base evaluator contract is %s, not the r4 contract this extension extends %s' % (
            mod.CONTRACT_SHA256[:12], BASE_CONTRACT_SHA256[:12])
    mod.CONTRACT = CONTRACT
    mod.CONTRACT_SHA256 = CONTRACT_SHA256
    mod.KEYS = KEYS
    return mod, None


def _num(x):
    return isinstance(x, (int, float)) and not isinstance(x, bool) and x == x and x not in (float('inf'), float('-inf'))


def _consistency_problems(r, k, man, presign_k):
    """r1 (review 1 MINOR-3): the screen record is internally consistent (metric, B, projection, baseline window) and its K
    is the D-2 pre-signed K when one is bound."""
    p = []
    if r.get('metric') != GATE_METRIC:
        p.append((FAIL if r.get('metric') is not None else INCONCLUSIVE,
                  'the gate record metric %r is not %s' % (r.get('metric'), GATE_METRIC)))
    b = r.get('baseline_median_rps')
    if b is None:
        p.append((INCONCLUSIVE, 'the gate record carries no baseline median B'))
    elif not _num(b) or not b > 0:
        p.append((FAIL, 'the gate record baseline median B %r is not finite and > 0' % (b,)))
    elif all(_num(x) for x in (r.get('amplification'), r.get('stress'), r.get('projected_rps'))) and type(k) is int:
        want = b * r['amplification'] * k * r['stress']
        if abs(r['projected_rps'] - want) > PROJECTION_RTOL * max(1.0, abs(want)):
            p.append((FAIL, 'the gate record projected %r rps, but B x A x K x stress = %r x %r x %r x %r = %r' % (
                r['projected_rps'], b, r['amplification'], k, r['stress'], want)))
    else:
        p.append((INCONCLUSIVE, 'the gate record projection cannot be recomputed (A %r, stress %r, projected %r, K %r)' % (
            r.get('amplification'), r.get('stress'), r.get('projected_rps'), k)))
    bs, be = _r2._parse(r.get('baseline_start')), _r2._parse(r.get('baseline_end'))
    ph = man.get('phases') if isinstance(man.get('phases'), dict) else {}
    e0, e1 = _r2.ns(ph.get('episode_start')), _r2.ns(ph.get('episode_end'))
    applied = [_r2.ns(f.get('applied_at')) for f in ph.get('faults') or [] if isinstance(f, dict)]
    applied = [a for a in applied if a is not None]
    if bs[0] != 'OK' or be[0] != 'OK':
        p.append((INCONCLUSIVE, 'the gate record baseline window [%r, %r) is not dated' % (r.get('baseline_start'), r.get('baseline_end'))))
    elif not bs[1] <= be[1]:
        p.append((FAIL, 'the gate record baseline window [%s, %s) ends before it starts' % (r['baseline_start'], r['baseline_end'])))
    elif e0 is None or e1 is None:
        p.append((INCONCLUSIVE, 'the episode interval is not dated (the screen baseline cannot be placed in it)'))
    elif not e0 <= bs[1] <= be[1] <= e1:
        p.append((FAIL, 'the gate record baseline window [%s, %s) lies outside the episode [%s, %s)' % (
            r['baseline_start'], r['baseline_end'], ph.get('episode_start'), ph.get('episode_end'))))
    elif applied and be[1] > min(applied):
        p.append((FAIL, 'the gate record baseline window ends %s, after the first member application (the screen precedes '
                        'injection)' % r['baseline_end']))
    if presign_k is not None and presign_k != k:
        p.append((FAIL, 'the manifest gate K %r is not the D-2 pre-signed K %r' % (k, presign_k)))
    return p


def _gate_problems(base, sealed, binding, entries):
    """CR-GATE problems [(status, text)] and a summary. FAIL on an explicit contradiction, INCONCLUSIVE on missing evidence."""
    from .. import executor_config as ec   # lazy, as r2 imports planner lazily
    stage = sealed['stage_dir']
    b = binding if isinstance(binding, dict) else {}
    p = []
    pin, rev, gpath = b.get('gate_sha256'), b.get('release_revision'), b.get('gate_path')
    if not isinstance(pin, str) or not _r2._HEX64.match(pin):
        p.append((INCONCLUSIVE, 'the plan stages no pinned %s (the gate cannot be bound to the plan)' % GATE_FILE))
        pin = None
    if rev is None:
        p.append((INCONCLUSIVE, 'the plan names no release revision'))
    elif not isinstance(rev, str) or not REVISION_RE.match(rev):
        p.append((FAIL, 'the plan release %r is not a full source revision' % (rev,)))
    mans = sorted(r for r in entries if r.startswith('run/dataset/ep-') and r.endswith('.json') and r.count('/') == 2)
    if len(mans) != 1:
        return p + [(INCONCLUSIVE, '%d sealed episode manifests (exactly one is required)' % len(mans))], None
    man, why = base._read_sealed(stage, mans[0], entries)
    if man is None:
        return p + [(INCONCLUSIVE, why)], None
    prov = man.get('provenance') if isinstance(man.get('provenance'), dict) else {}
    srev = prov.get('source_revision')
    if not isinstance(srev, str) or not srev:
        p.append((INCONCLUSIVE, 'the manifest provenance names no source revision'))
    elif not REVISION_RE.match(srev):
        p.append((FAIL, 'the manifest was produced by source revision %r, not a full source revision' % (srev,)))
    elif isinstance(rev, str) and srev != rev:
        p.append((FAIL, 'the manifest source revision %s is not the release the plan ran (%s)' % (srev[:12], str(rev)[:12])))
    if prov.get('source_modified') is True:
        p.append((FAIL, 'the manifest was produced from a modified source tree (source_modified true)'))
    g = man.get('pre_injection_gate')
    if g is None:
        return p + [(INCONCLUSIVE, 'the sealed manifest carries no pre_injection_gate record (the run is not shown to have '
                                   'executed behind the gate)')], None
    if not isinstance(g, dict):
        return p + [(INCONCLUSIVE, 'the manifest pre_injection_gate is not an object')], None
    if g.get('schema') != GATE_SCHEMA:
        p.append((FAIL, 'the manifest gate schema %r is not %s' % (g.get('schema'), GATE_SCHEMA)))
    if pin is not None and g.get('sha256') != pin:
        p.append((FAIL, 'the manifest gate %s is not the staged gate pin %s' % (str(g.get('sha256'))[:12], pin[:12])))
    k = g.get('retry_bound')
    if type(k) is not int or k < 1:
        p.append((FAIL, 'the manifest gate retry bound K %r (E4/v11 needs an integer K >= 1)' % (k,)))
    r = g.get('record')
    if r is None:
        return p + [(INCONCLUSIVE, 'the manifest gate carries no screen record (nothing shows the screen admitted the run)')], None
    if not isinstance(r, dict):
        return p + [(INCONCLUSIVE, 'the manifest gate record is not an object')], None
    if r.get('retry_bound') != k:
        p.append((FAIL, 'the gate record retry bound %r differs from the gate K %r' % (r.get('retry_bound'), k)))
    v = r.get('verdict')
    if v == 'SCREEN_REFUSED':
        p.append((FAIL, 'the pre-injection screen REFUSED the run (%r rps against %r, cause %r)' % (
            r.get('projected_rps'), r.get('ceiling_rps'), r.get('unavailable_cause'))))
    elif v != 'SCREEN_ADMITTED':
        p.append((INCONCLUSIVE, 'the gate record verdict %r is neither SCREEN_ADMITTED nor SCREEN_REFUSED' % (v,)))
    elif r.get('unavailable_cause'):
        p.append((FAIL, 'an admitted screen with an unavailable cause %r' % r.get('unavailable_cause')))
    proj, ceil = r.get('projected_rps'), r.get('ceiling_rps')
    if not _num(proj) or not _num(ceil):
        p.append((INCONCLUSIVE, 'the gate record projection %r / ceiling %r is not numeric' % (proj, ceil)))
    elif not proj < ceil <= GATE_CEILING_MAX or not ceil > 0:
        p.append((FAIL, 'the gate record projected %r rps against ceiling %r: not projected < ceiling <= %g' % (
            proj, ceil, GATE_CEILING_MAX)))
    p += _consistency_problems(r, k, man, b.get('presign_retry_bound'))
    # the record screened with the STAGED gate (its ceiling, A and stress), as rules/f02_gate_evidence.gate_evidence (review r1 NIT-3)
    if pin is not None:
        doc, gw = ec.verify_gate_file(gpath, pin)
        if gw:
            p.append((INCONCLUSIVE, 'the staged gate does not re-verify: %s' % '; '.join(gw)))
        elif (r.get('ceiling_rps'), r.get('amplification'), r.get('stress')) != (
                min(float(doc['ceiling_rps']), GATE_CEILING_MAX), doc['amplification'], doc['stress']):
            p.append((FAIL, 'the gate record screened ceiling %r / A %r / stress %r, the staged gate is %r / %r / %r' % (
                r.get('ceiling_rps'), r.get('amplification'), r.get('stress'), doc['ceiling_rps'], doc['amplification'],
                doc['stress'])))
    # downgrade-only cross-check: the control plane's own verified helper must agree
    if not p:
        from ..rules import f02_gate_evidence
        _, lw = f02_gate_evidence.gate_evidence(os.path.dirname(os.path.abspath(stage)), man.get('episode_id'), compound=True,
                                       gate_sha256=pin)
        if lw:
            p.append((INCONCLUSIVE, 'rules/f02_gate_evidence.gate_evidence does not verify the gate: %s' % '; '.join(lw)))
    return p, {'gate_sha256': g.get('sha256'), 'retry_bound': k, 'verdict': v, 'projected_rps': proj, 'ceiling_rps': ceil}


def evaluate(sealed, binding):
    """Verdict of one sealed DC-1 v2 stage against its expected binding: every r2 check plus CR-GATE. Never raises."""
    try:
        return _evaluate(sealed, binding)
    except Exception as e:   # noqa: BLE001 -- any unforeseen input shape is unknown evidence, never PASS
        return _plain([{'id': 'CR-INTERNAL', 'status': INCONCLUSIVE, 'detail': 'evaluation error: %s: %s' % (type(e).__name__, e)}],
                      sealed, binding)


def _plain(items, sealed, binding):
    """A result without the base (it could not be loaded): never PASS."""
    have = {i['id'] for i in items}
    items = items + [{'id': c, 'status': NOT_EVALUATED, 'detail': 'not evaluated (an earlier check decided the verdict)'}
                     for c in CONTRACT['checks'] if c not in have]
    return _stamp({'schema': CONTRACT['contract_id'] + '.result', 'contract_id': CONTRACT['contract_id'],
                   'contract_revision': CONTRACT['contract_revision'], 'contract_sha256': CONTRACT_SHA256,
                   'verdict': FAIL if any(i['status'] == FAIL for i in items) else INCONCLUSIVE, 'checks': items,
                   'out_of_contract': False, 'episode_id': None, 'members': [],
                   'scenario_identity': binding.get('scenario_identity') if isinstance(binding, dict) else None,
                   'seal_sha256': sealed.get('sha256') if isinstance(sealed, dict) else None,
                   'scope': 'FACTORY_DIAGNOSTIC_RECOVERY', 'scientific_qualification': 'NOT_CLAIMED',
                   'recovery_claim': 'NOT_CLAIMED (the evaluator only records; a claim is credit(): its PASS)'})


def _stamp(res, gate=None):
    """The gate record on a result; r2's own source-hash fields are not carried (no source is pinned or recorded)."""
    for k in ('module_sha256', 'seal_module_sha256'):
        res.pop(k, None)
    res['gate'] = gate
    return res


def _evaluate(sealed, binding):
    base, why = _base()
    if base is None:
        return _plain([{'id': 'CR-BASE', 'status': INCONCLUSIVE, 'detail': why}], sealed, binding)
    res = base.evaluate(sealed, binding)   # the r2 checks, against this contract's DC-1 v2 row; never raises
    items = [c for c in res['checks'] if c['status'] != NOT_EVALUATED]
    gate = None
    if any(c['id'] == 'CR-SEAL' and c['status'] == PASS for c in items):
        chk = sealmod.verify_structure(sealed['stage_dir'], pin=sealed['sha256'], full=True)
        if not chk['ok']:
            items.append({'id': 'CR-GATE', 'status': INCONCLUSIVE, 'detail': 'seal verification failed: %s' % '; '.join(chk['problems'][:5])})
        else:
            p, gate = _gate_problems(base, sealed, binding, chk['entries'])
            st, detail = base._worst(p)
            items.append({'id': 'CR-GATE', 'status': st, 'detail': detail or 'admitted pre-injection screen K=%s, %s < %s rps, gate %s '
                          'pinned by the plan' % (gate['retry_bound'], gate['projected_rps'], gate['ceiling_rps'],
                                                  str(gate['gate_sha256'])[:12])})
    return _stamp(base._result(items, sealed, binding, res.get('episode_id'), res.get('members') or []), gate)


def credit(sealed, binding, store_root):
    """The DC-1 v2 recovery claim: this evaluator's own PASS; anything else is no claim. No operator adoption record is read.
    Total."""
    try:
        ev = evaluate(sealed, binding)
        ok = ev['verdict'] == PASS
        why = 'recovery credited under %s %s (%s)' % (CONTRACT['contract_id'], CONTRACT['contract_revision'], CONTRACT_SHA256[:12]) \
            if ok else 'evaluator %s: %s' % (ev['verdict'], '; '.join('%s %s' % (c['id'], c['detail']) for c in ev['checks']
                                                                       if c['status'] in (FAIL, INCONCLUSIVE))[:400])
        return {'recovery_credited': ok, 'reason': why, 'evaluation': ev}
    except Exception as e:   # noqa: BLE001
        return {'recovery_credited': False, 'reason': 'credit could not be evaluated: %s: %s' % (type(e).__name__, e),
                'evaluation': {'verdict': INCONCLUSIVE, 'checks': []}}


def recovery_credit_text(credited_episodes):
    """r1 (review 1 NIT-7): the DC-1 v2 recovery-credit text family_status / classify print: credit is this evaluator's PASS
    (the bound Path A note, written before this extension existed, is superseded by it)."""
    who = '%s %s (%s)' % (CONTRACT['contract_id'], CONTRACT['contract_revision'], CONTRACT_SHA256[:12])
    if credited_episodes:
        return 'CREDITED under %s for %s' % (who, ', '.join(sorted(credited_episodes)))
    return 'credited only on a PASS of %s; no episode is credited yet' % who


def binding_from_record(key, rec, plan_path=None):
    """r2's binding_from_record for DC-1 v2 (identity, token, relationship, ordered members, planned episode, plan sha256) plus
    the plan's staged gate pin and path (experiment.files[GATE_FILE]) and release revision, read from the SAME plan bytes whose
    sha256 the binding carries (re-hashed here: a plan that changed in between gives no gate pin). Total."""
    try:
        base, why = _base()
        if base is None:
            return {'scenario_identity': None}
        out = base.binding_from_record(key, rec, plan_path)
        out.update(gate_sha256=None, gate_path=None, release_revision=None, presign_retry_bound=None)
        # the D-2 pre-sign the planner bound into the spec's F02 (cause) step (planner.dc1_presign)
        f02 = [st for st in (_r2._d(rec).get('steps') or []) if isinstance(st, dict) and st.get('family') == 'F02']
        if len(f02) == 1:
            out['presign_retry_bound'] = _r2._d(_r2._d(f02[0].get('target')).get('dc1_presign')).get('retry_bound')
        if out.get('plan_sha256') and isinstance(plan_path, str) and os.path.isfile(plan_path) and not os.path.islink(plan_path):
            with open(plan_path, 'rb') as f:
                raw = f.read()
            if sealmod.sha256_bytes(raw) == out['plan_sha256']:
                plan = json.loads(raw.decode('utf-8'))
                plan = plan if isinstance(plan, dict) else {}
                ref = ((plan.get('experiment') or {}).get('files') or {}).get(GATE_FILE)
                ref = ref if isinstance(ref, dict) else {}
                out.update(gate_sha256=ref.get('sha256'), gate_path=ref.get('path'),
                           release_revision=(plan.get('release') or {}).get('revision') if isinstance(plan.get('release'), dict)
                           else None)
        return out
    except Exception:   # noqa: BLE001
        return {'scenario_identity': None}


def credit_record(key, rec, store_root, stage_dir=None, plan_path=None):
    """credit() for a DC-1 v2 lifecycle record, exactly as r2's credit_record (recorded seal, optional re-root, PLAN.json next
    to the stage by default). Total."""
    try:
        sealed = dict(_r2._d(_r2._d(_r2._d(rec).get('evidence')).get('sealed')))
        if stage_dir is not None and sealed:
            sealed['stage_dir'] = stage_dir
        if plan_path is None and isinstance(sealed.get('stage_dir'), str):
            plan_path = os.path.join(os.path.dirname(os.path.abspath(sealed['stage_dir'])), 'PLAN.json')
        return credit(sealed or None, binding_from_record(key, rec, plan_path), store_root)
    except Exception as e:   # noqa: BLE001
        return {'recovery_credited': False, 'reason': 'credit could not be evaluated: %s: %s' % (type(e).__name__, e),
                'evaluation': {'verdict': INCONCLUSIVE, 'checks': []}}
