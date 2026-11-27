"""Compound recovery evaluator, DC-1 v2 extension (odys.factory.v2.compound-recovery.dc1v2.v1 r1): FACTORY diagnostic recovery
of V2-DC-1:F02>F01/v2 (executor token E4/v11 behind the 72427b7 run-level pre-injection gate, rebound from af2ad14 with the gate source unchanged; cause F-SERVICE-LATENCY, effect
F-POD-CRASH). Specification: docs/factory-v2/COMPOUND-RECOVERY-EVAL-DC1V2.md.

Why a separate module. The adopted evaluator evaluator/compound_recovery.py (odys.factory.v2.compound-recovery.v1 r2) is bound
byte for byte by the operator's r2 adoption record (its own CONTRACT['adoption']['path']), which credits IC-2v2, DC-2v2 and
QW-1v2; any edit to it voids that adoption. Its scenario table does not list DC-1 v2. This module therefore never edits or
mutates r2: it reads r2's bytes, refuses unless they hash to the pinned BASE_MODULE_SHA256, and executes exactly those bytes as a
PRIVATE module object (never registered in sys.modules, never the object `import compound_recovery` returns) whose module-level
CONTRACT / CONTRACT_SHA256 / KEYS / module_sha256 are replaced by this contract's. Every r2 check (CR-SEAL
... CR-AGGREGATE) then runs unchanged against the DC-1 v2 scenario row, exactly as r2 runs them for DC-2v2 (E4/v11, causal_chain,
AFTER_CAUSE_REMOVAL at cause removal + 20 s). This module adds ONE check, CR-GATE: the sealed manifest's pre_injection_gate
record (schema arena.factory.pre-injection-screen.v1, sha256 equal to the plan's staged gate pin, K >= 1, an admitted screen
projected below a ceiling <= 300 rps, screened with the staged gate's A / stress / ceiling; r1: internally consistent
(metric internal_http_rps, B finite > 0, projected == B x A x K x stress, baseline window inside the episode and before the first
injection), K equal to the D-2 pre-signed K when bound, and the manifest produced by exactly one of the GATE_RELEASES source revisions (r2: 72427b7, f38adc38) from
an unmodified tree), cross-checked by rules/f02_lane.gate_evidence. Revision r1 supersedes r0 (CONTRACT_SHA256 1cfa5fd6...,
never adopted) after independent review 1. Missing evidence is INCONCLUSIVE; an explicit contradiction is FAIL (the r2 conventions).

Governance: the evaluator only RECORDS a verdict. A DC-1 v2 recovery CLAIM (credit()) needs its PASS AND the operator adoption
record <store>/approved/EVAL-COMPOUND-RECOVERY-DC1V2.ADOPTED.json binding CONTRACT_SHA256, this module's sha256, r2's sha256
(BASE_MODULE_SHA256), evaluator/seal.py's sha256 and executor_config.py's sha256 (the gate verifier whose result can PASS a
check), approver_is_human true. Nothing here writes that record. rules/f02_lane.gate_evidence is a downgrade-only cross-check
(it can only turn PASS into INCONCLUSIVE), so its bytes are recorded in every result but not bound.

This is FACTORY diagnostic recovery crediting. It is not QUALIFY qualification and never sets training eligibility.
"""
import copy
import hashlib
import importlib.util
import json
import os
import stat

from . import compound_recovery as _r2   # read only: never mutated (tests assert its state and bytes are unchanged)
from . import seal as sealmod

PASS, FAIL, INCONCLUSIVE, NOT_EVALUATED = _r2.PASS, _r2.FAIL, _r2.INCONCLUSIVE, _r2.NOT_EVALUATED
POD_CRASH = _r2.POD_CRASH
CAUSE = 'F-SERVICE-LATENCY'
DC1_ID = 'V2-DC-1:F02>F01/v2'          # rules/f02_path_a.DC1_ID
DC1_KEY = 'DC-1v2'                     # rules/f02_path_a.DC1_KEY, planner.COMPOUNDS
GATE_SCHEMA = 'arena.factory.pre-injection-screen.v1'   # executor_config.GATE_SCHEMA; af2ad14 dataset/manifest_gate.go:21
GATE_FILE = 'pre-injection-gate.json'                   # executor_config.GATE_FILE
# r2 (branch factory-catalog-f02-dc1-rebind): the gate contract accepts the historical 72427b7 (where DC-1 v2 ran; r1's only
# release) AND the installed f38adc38, whose gate, E4/v11 harness and manifest sources are object-identical
# (catalog.RELEASE_BINDINGS). rules/f02_path_a.RELEASE_REVISION is GATE_RELEASES[-1]. A new contract sha256: needs its own human
# adoption (a new record path, the r1 record is kept unchanged).
# Port factory-port-3f5b8d5f: + the consolidated candidate 3f5b8d5f (gate / harness / manifest sources object-identical). r2 was
# never adopted, so it is amended in place (a new CONTRACT_SHA256); 72427b7 and f38adc38 stay for sealed-evidence evaluation,
# new launches are bound to the installed release by rules/f02_lane._gate_hook_problems (RELEASE_REVISION = the last entry).
GATE_RELEASES = ('72427b77eb70b2c86df32ba21b2e254eab12db0c', 'f38adc3806a9a6f25007f8bdfbb67881e1d225ad',
                 '3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53')
GATE_RELEASE = GATE_RELEASES[-1]
GATE_METRIC = 'internal_http_rps'                     # executor_config.SCREEN_METRIC; harness ScreenMetric
PROJECTION_RTOL = 1e-9
GATE_CEILING_MAX = 300.0               # af2ad14 dataset/manifest_gate.go:31 GateInternalCeilingRPS (guard v4 internal max)

BASE_MODULE = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'compound_recovery.py')
BASE_MODULE_SHA256 = '658969710867ee06448d0d2af626bd54a2b7ac4a51c64fbd30d9db6d4e4798a1'   # r2, as adopted
BASE_CONTRACT_SHA256 = 'd1301d440292d67f7107f8cc95ce0ed69904b6865d40d89f86eb3d7a26a47d07'
GATE_MODULE = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), 'executor_config.py')
LANE_MODULE = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), 'rules', 'f02_lane.py')

CONTRACT = {
    'contract_id': 'odys.factory.v2.compound-recovery.dc1v2.v1',
    'contract_version': 1,
    'contract_revision': 'r2',
    'supersedes': [{'revision': 'r0', 'contract_sha256': '1cfa5fd60addeb33b5e5a22a7ff37fc1e2715ca4c25f03e953609ec1388b1253',
                    'adopted': False},
                   {'revision': 'r1', 'contract_sha256': '6ab14c547fbb3573057fd8c699b995c43255df7aa467a60f88379114e6e5c89c',
                    'adopted': True, 'adoption': 'approved/EVAL-COMPOUND-RECOVERY-DC1V2.ADOPTED.json (kept unchanged)'}],
    'extends': {'contract_id': _r2.CONTRACT['contract_id'], 'contract_revision': 'r2', 'contract_sha256': BASE_CONTRACT_SHA256,
                'module': 'evaluator/compound_recovery.py', 'module_sha256': BASE_MODULE_SHA256,
                'reuse': 'the pinned r2 bytes executed as a private module object with this contract table; r2 never mutated'},
    'scope': 'FACTORY diagnostic recovery of DC-1 v2 behind the release pre-injection gate; not QUALIFY qualification, not '
             'training eligibility',
    'release_source_revisions': list(GATE_RELEASES),
    'manifest_schema': _r2.CONTRACT['manifest_schema'],
    'scenarios': {
        DC1_ID: {'key': DC1_KEY, 'token': 'E4/v11', 'shape': 'E4', 'scenario_version': 11, 'relationship': 'causal_chain',
                 'actuators': [CAUSE, POD_CRASH], 'recovery_anchors': ['', 'AFTER_CAUSE_REMOVAL'],
                 # f02_path_a.DC1_CONTRACT relationship: the effect on a distinct direct callee; the same service is refused
                 'distinct_services': True},
    },
    'effect_member': copy.deepcopy(_r2.CONTRACT['effect_member']),
    'phase_policy': copy.deepcopy(_r2.CONTRACT['phase_policy']),
    'post_cause_offset_ns': _r2.CONTRACT['post_cause_offset_ns'],
    'clearance_journal_equality': _r2.CONTRACT['clearance_journal_equality'],
    'recovery_deferral_values': list(_r2.CONTRACT['recovery_deferral_values']),
    'out_of_contract': list(_r2.CONTRACT['out_of_contract']),
    'gate': {'manifest_field': 'pre_injection_gate', 'schema': GATE_SCHEMA, 'releases': list(GATE_RELEASES), 'file': GATE_FILE,
             'pin': 'manifest pre_injection_gate.sha256 == PLAN.json experiment.files[%s].sha256' % GATE_FILE,
             'retry_bound': 'K integer >= 1, record.retry_bound == K', 'verdict': 'SCREEN_ADMITTED, no unavailable_cause',
             'bounds': 'projected_rps < ceiling_rps <= %g' % GATE_CEILING_MAX,
             'screen': 'record (ceiling_rps, amplification, stress) == the staged gate file (executor_config.verify_gate_file)',
             'cross_check': 'rules/f02_lane.gate_evidence(compound=True): any problem it reports keeps CR-GATE from PASS',
             # r1 (review 1 MINOR-3): the record is internally consistent and bound to the D-2 pre-sign
             'consistency': {'metric': GATE_METRIC, 'baseline_median_rps': 'finite and > 0',
                             'projection': 'projected_rps == B x A x K x stress (relative tolerance %g)' % PROJECTION_RTOL,
                             'baseline_window': 'baseline_start <= baseline_end, inside [episode_start, episode_end], ending '
                                                'no later than the first member application',
                             'presign': 'K == the D-2 pre-signed K (the F02 step target.dc1_presign.retry_bound) when the '
                                        'record carries one'}},
    # r1 (review 1 MINOR-4): the manifest itself was produced by the gate release (exact revision; any suffix, including the
    # fixture generator's -SCRATCH-HARNESS marker, is refused) from an unmodified source tree
    'provenance': {'source_revision': 'one of release_source_revisions (exact)', 'source_modified': 'not true'},
    'checks': list(_r2.CONTRACT['checks']) + ['CR-GATE'],
    'verdicts': [PASS, FAIL, INCONCLUSIVE],
    'adoption': {'path': 'approved/EVAL-COMPOUND-RECOVERY-DC1V2-R2.ADOPTED.json', 'schema': 'odys.factory.v2.evaluator-adoption.v1',
                 'decision': 'ADOPT_EVALUATOR', 'approver_is_human': True,
                 'binds': ['contract_sha256', 'contract_revision', 'module_sha256', 'base_module_sha256', 'seal_module_sha256',
                           'gate_module_sha256']},
}
CONTRACT_SHA256 = hashlib.sha256(json.dumps(CONTRACT, sort_keys=True, separators=(',', ':')).encode()).hexdigest()
ADOPTION_PATH = CONTRACT['adoption']['path']   # relative to the store
KEYS = {v['key']: k for k, v in CONTRACT['scenarios'].items()}


def _file_sha(path):
    try:
        return sealmod.sha256_file(path)
    except OSError:
        return None


def module_sha256():
    """sha256 of this module's bytes (the adoption binds it); None when unreadable (fails adoption closed)."""
    return _file_sha(os.path.abspath(__file__))


def base_module_sha256():
    """sha256 of evaluator/compound_recovery.py as it is on disk now (must equal BASE_MODULE_SHA256)."""
    return _file_sha(BASE_MODULE)


def seal_module_sha256():
    return _file_sha(os.path.abspath(sealmod.__file__))


def gate_module_sha256():
    return _file_sha(GATE_MODULE)


def lane_module_sha256():
    return _file_sha(LANE_MODULE)


def _base():
    """(private r2 module object configured with this contract, None) or (None, why). The object executes exactly the bytes
    hashed here (no re-read between hash and exec) and is never placed in sys.modules: r2's own module stays untouched."""
    try:
        with open(BASE_MODULE, 'rb') as f:
            raw = f.read()
    except OSError as e:
        return None, 'the base evaluator %s is unreadable: %s' % (BASE_MODULE, e)
    got = hashlib.sha256(raw).hexdigest()
    if got != BASE_MODULE_SHA256:
        return None, 'the base evaluator compound_recovery.py hashes to %s, this contract extends the adopted r2 %s' % (
            got[:12], BASE_MODULE_SHA256[:12])
    spec = importlib.util.spec_from_loader(__package__ + '._compound_recovery_r2_for_dc1v2', loader=None, origin=BASE_MODULE)
    mod = importlib.util.module_from_spec(spec)
    mod.__file__, mod.__package__ = BASE_MODULE, __package__
    exec(compile(raw, BASE_MODULE, 'exec'), mod.__dict__)   # noqa: S102 -- the pinned, adopted r2 bytes only
    if mod.CONTRACT_SHA256 != BASE_CONTRACT_SHA256:
        return None, 'the base evaluator contract is %s, not the adopted r2 %s' % (mod.CONTRACT_SHA256[:12], BASE_CONTRACT_SHA256[:12])
    mod.CONTRACT = CONTRACT
    mod.CONTRACT_SHA256 = CONTRACT_SHA256
    mod.KEYS = KEYS
    mod.module_sha256 = module_sha256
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
    elif rev not in GATE_RELEASES:
        p.append((FAIL, 'the plan ran release %s, the gate contract needs one of %s' % (str(rev)[:12], [r[:12] for r in GATE_RELEASES])))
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
    elif srev not in GATE_RELEASES:
        p.append((FAIL, 'the manifest was produced by source revision %r, the gate contract needs exactly one of %s' % (
            srev, list(GATE_RELEASES))))
    elif rev in GATE_RELEASES and srev != rev:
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
    # the record screened with the STAGED gate (its ceiling, A and stress), as rules/f02_lane.gate_evidence (review r1 NIT-3)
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
        from ..rules import f02_lane
        _, lw = f02_lane.gate_evidence(os.path.dirname(os.path.abspath(stage)), man.get('episode_id'), compound=True,
                                       gate_sha256=pin)
        if lw:
            p.append((INCONCLUSIVE, 'rules/f02_lane.gate_evidence does not verify the gate: %s' % '; '.join(lw)))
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
                   'module_sha256': module_sha256(), 'seal_module_sha256': seal_module_sha256(),
                   'verdict': FAIL if any(i['status'] == FAIL for i in items) else INCONCLUSIVE, 'checks': items,
                   'out_of_contract': False, 'episode_id': None, 'members': [],
                   'scenario_identity': binding.get('scenario_identity') if isinstance(binding, dict) else None,
                   'seal_sha256': sealed.get('sha256') if isinstance(sealed, dict) else None,
                   'scope': 'FACTORY_DIAGNOSTIC_RECOVERY', 'scientific_qualification': 'NOT_CLAIMED',
                   'recovery_claim': 'NOT_CLAIMED (the evaluator only records; a claim needs credit(): PASS and operator adoption)'})


def _stamp(res, gate=None):
    res['base_module_sha256'] = base_module_sha256()
    res['gate_module_sha256'] = gate_module_sha256()
    res['lane_module_sha256'] = lane_module_sha256()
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


# ---------------------------------------------------------------- governance (inert until the operator adopts this contract)
def adoption_status(store_root):
    """{'adopted', 'path', 'problems'}: the operator's DC-1 v2 adoption record, fail closed and total. Never written here.
    The same rules as r2's adoption_status (every path component a real directory / regular file, the field set, a human
    approver), plus base_module_sha256 (r2's bytes, which this module executes) and gate_module_sha256 (executor_config.py)."""
    try:
        return _adoption_status(store_root)
    except Exception as e:   # noqa: BLE001 -- any malformed input is "not adopted", never a crash
        return {'adopted': False, 'path': None, 'problems': ['adoption could not be evaluated: %s: %s' % (type(e).__name__, e)]}


def _adoption_status(store_root):
    path = os.path.join(store_root, ADOPTION_PATH) if isinstance(store_root, str) and store_root else None
    out = {'adopted': False, 'path': path, 'problems': []}
    if path is None:
        out['problems'].append('no store: the adoption record cannot be located')
        return out
    cur = store_root
    parts = ADOPTION_PATH.split('/')
    for i, part in enumerate(parts):
        cur = os.path.join(cur, part)
        try:
            st = os.lstat(cur)
        except OSError:
            out['problems'].append('no operator adoption record %s (the contract is PROPOSED, not adopted)' % ADOPTION_PATH)
            return out
        last = i == len(parts) - 1
        if (last and not stat.S_ISREG(st.st_mode)) or (not last and not stat.S_ISDIR(st.st_mode)):
            out['problems'].append('%s is not a %s (symlinks are refused)' % (
                os.path.relpath(cur, store_root), 'regular file' if last else 'directory'))
            return out
    try:
        with open(path, 'rb') as f:
            doc = json.loads(f.read().decode('utf-8'))
    except (OSError, UnicodeDecodeError, ValueError) as e:
        out['problems'].append('the adoption record is unreadable: %s' % e)
        return out
    if not isinstance(doc, dict):
        out['problems'].append('the adoption record is not a JSON object')
        return out
    want = CONTRACT['adoption']
    req = {'contract_sha256': CONTRACT_SHA256, 'module_sha256': module_sha256(), 'base_module_sha256': base_module_sha256(),
           'seal_module_sha256': seal_module_sha256(), 'gate_module_sha256': gate_module_sha256(),
           'contract_revision': CONTRACT['contract_revision'], 'scenarios': sorted(CONTRACT['scenarios'])}
    scen = doc.get('scenarios')
    approver = doc.get('approver')
    shas = [(k, req[k] is not None and doc.get(k) == req[k]) for k in ('module_sha256', 'base_module_sha256',
                                                                       'seal_module_sha256', 'gate_module_sha256')]
    for field, ok in [('schema', doc.get('schema') == want['schema']),
                      ('decision', doc.get('decision') == want['decision']),
                      ('contract_id', doc.get('contract_id') == CONTRACT['contract_id']),
                      ('contract_revision', doc.get('contract_revision') == CONTRACT['contract_revision']),
                      ('contract_sha256', doc.get('contract_sha256') == CONTRACT_SHA256)] + shas + [
                      ('approver_is_human', doc.get('approver_is_human') is True),
                      ('approver', isinstance(approver, str) and bool(approver.strip())),
                      ('adopted_at', _r2._parse(doc.get('adopted_at'))[0] == 'OK'),
                      ('scenarios', isinstance(scen, list) and all(isinstance(x, str) for x in scen) and len(scen) == len(set(scen))
                       and sorted(scen) == sorted(CONTRACT['scenarios']))]:
        if not ok:
            out['problems'].append('adoption field %s is %r (required: %s)' % (
                field, doc.get(field), req.get(field, want.get(field, 'present'))))
    if req['base_module_sha256'] != BASE_MODULE_SHA256:
        out['problems'].append('the base evaluator compound_recovery.py on disk hashes to %s, not the pinned adopted r2 %s (this '
                               'extension cannot be adopted over another base)' % (req['base_module_sha256'], BASE_MODULE_SHA256))
    out['adopted'] = not out['problems']
    return out


def credit(sealed, binding, store_root):
    """The DC-1 v2 recovery claim: this evaluator's PASS AND its operator adoption; anything else is no claim. Total."""
    try:
        ev = evaluate(sealed, binding)
        ad = adoption_status(store_root)
        ok = ev['verdict'] == PASS and ad['adopted'] is True
        why = 'recovery credited under %s %s (%s)' % (CONTRACT['contract_id'], CONTRACT['contract_revision'], CONTRACT_SHA256[:12]) \
            if ok else '; '.join(
                (['evaluator %s: %s' % (ev['verdict'], '; '.join('%s %s' % (c['id'], c['detail']) for c in ev['checks']
                                                                  if c['status'] in (FAIL, INCONCLUSIVE))[:400])]
                 if ev['verdict'] != PASS else []) + (['not adopted: %s' % '; '.join(ad['problems'])] if not ad['adopted'] else []))
        return {'recovery_credited': ok, 'reason': why, 'evaluation': ev, 'adoption': ad}
    except Exception as e:   # noqa: BLE001
        return {'recovery_credited': False, 'reason': 'credit could not be evaluated: %s: %s' % (type(e).__name__, e),
                'evaluation': {'verdict': INCONCLUSIVE, 'checks': []}, 'adoption': {'adopted': False, 'problems': []}}


def recovery_credit_text(adopted, credited_episodes, path_a_note):
    """r1 (review 1 NIT-7): the DC-1 v2 recovery-credit text family_status / classify print. path_a_note is the bound
    f02_path_a.DC1_CONTRACT['recovery_credit'] text (written before this extension existed; never edited, only superseded here
    once this contract is adopted)."""
    who = '%s %s (%s)' % (CONTRACT['contract_id'], CONTRACT['contract_revision'], CONTRACT_SHA256[:12])
    if credited_episodes:
        return ('CREDITED under %s, operator-adopted, for %s (the Path A note "%s" is superseded by this adopted extension)'
                % (who, ', '.join(sorted(credited_episodes)), path_a_note))
    if adopted:
        return 'credited only on a PASS of %s (operator-adopted); no episode is credited yet' % who
    return '%s; the extension %s exists but is NOT adopted, so nothing is credited' % (path_a_note, who)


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
        # the D-2 pre-sign the planner bound into the spec's F02 (cause) step (f02_lane.dc1_presign / planner.dc1_presign)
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
                'evaluation': {'verdict': INCONCLUSIVE, 'checks': []}, 'adoption': {'adopted': False, 'problems': []}}
