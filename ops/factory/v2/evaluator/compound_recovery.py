"""Compound recovery evaluator v1, revision r1 (odys.factory.v2.compound-recovery.v1 r1): FACTORY diagnostic recovery of the v2
compounds.

Scope: exactly the three versioned compound successors of release candidate dd843a6 (docs/factory-v2/RELEASE-CANDIDATE-V10.md):
IC-2v2 V2-IC-2:F03+F01/v2 (E3/v10), DC-2v2 V2-DC-2:F03>F01/v2 (E4/v11), QW-1v2 V2-QW-1:F07>F01/v2 (E4/v11). The Go Q01
evaluators fail closed on the new recovery anchors (MINOR-7), so without this contract nothing could credit or properly refuse a
recovery of these compounds. Specification and the candidate code each check mirrors: docs/factory-v2/COMPOUND-RECOVERY-EVAL-V1.md.
Revision r1 supersedes r0 (CONTRACT_SHA256 8566e165..., never adopted) after independent review 1.

Input: a SEALED stage ({'status': 'OK', 'stage_dir', 'sha256'}, as factory_episode records it) and the expected binding:
scenario identity, exact executor token, relationship, ordered members {actuator, service}, and the PLANNED episode: id, seed,
faults and the sha256 of the plan it was planned in (PLAN.json expected_episode, written by factory_episode.prepare before the
run). The plan sha is bound to the sealed STAGE-SUMMARY.json plan_sha256 (the plan the guarded backend executed), so the planned
id is independent of the manifest. The evaluator reads only that summary, the sealed manifest run/dataset/ep-*.json and the
journals run/journal/<episode>/<fault>.json, every byte hashed against the seal at read time. Result: per-check PASS / FAIL /
INCONCLUSIVE and an overall verdict (FAIL on any explicit contradiction, else INCONCLUSIVE on any missing, unknown or
OUT_OF_CONTRACT evidence, else PASS). No public function raises on bad input.

Governance: the evaluator only RECORDS a verdict. A recovery CLAIM for the three compounds (credit()) needs its PASS AND the
operator adoption record <store>/approved/EVAL-COMPOUND-RECOVERY-V1.ADOPTED.json binding CONTRACT_SHA256, this module's sha256
and evaluator/seal.py's sha256 (approver_is_human true). Nothing here writes that record. Any byte change to either module
invalidates an adoption.

This is FACTORY diagnostic recovery crediting. It is not QUALIFY qualification and never sets training eligibility.
"""
import calendar
import hashlib
import json
import os
import re
import stat

from . import seal as sealmod

PASS, FAIL, INCONCLUSIVE = 'PASS', 'FAIL', 'INCONCLUSIVE'
NOT_EVALUATED = 'NOT_EVALUATED'
OUT_OF_CONTRACT = 'OUT_OF_CONTRACT'

POD_CRASH = 'F-POD-CRASH'
SECOND = 1000000000

# episodeharness adaptive.go:66-78 DefaultPhasePolicy (dd843a6), in the manifest's nanosecond encoding
# (dataset/manifest.go PhasePolicy); its digest is adaptive.go:101-122 PhasePolicy.Digest of exactly these values.
_POLICY_ORDER = ('baseline_consecutive', 'baseline_poll_ns', 'baseline_timeout_ns', 'healthy_min_observation_ns',
                 'effect_min_evidence_ns', 'effect_consecutive', 'effect_poll_ns', 'recovery_min_evidence_ns',
                 'recovery_consecutive', 'recovery_poll_ns')
_POLICY = {'baseline_consecutive': 1, 'baseline_poll_ns': 15 * SECOND, 'baseline_timeout_ns': 300 * SECOND,
           'healthy_min_observation_ns': 120 * SECOND, 'effect_min_evidence_ns': 60 * SECOND, 'effect_consecutive': 2,
           'effect_poll_ns': 15 * SECOND, 'recovery_min_evidence_ns': 20 * SECOND, 'recovery_consecutive': 3,
           'recovery_poll_ns': 10 * SECOND}


def policy_digest(version, policy):
    """adaptive.go PhasePolicy.Digest: sha256 of Go's json.Marshal of {version, the ten fields in declaration order}."""
    canonical = '{"version":%s,%s}' % (json.dumps(version), ','.join('"%s":%d' % (k, policy[k]) for k in _POLICY_ORDER))
    return hashlib.sha256(canonical.encode()).hexdigest()


CONTRACT = {
    'contract_id': 'odys.factory.v2.compound-recovery.v1',
    'contract_version': 1,
    'contract_revision': 'r2',
    'supersedes': [{'revision': 'r0', 'contract_sha256': '8566e165daa7d39a2fc00941f65677d913700f9be7248f24a3d96524d12934d9',
                    'adopted': False},
                   {'revision': 'r1', 'contract_sha256': '01b892e98ec2beeba66d6f95f7efa9ae8727af4a54d5c8af71c167ad874fc108',
                    'adopted': False}],
    'scope': 'FACTORY diagnostic recovery of the v2 compound successors; not QUALIFY qualification, not training eligibility',
    'release_source_revision': 'dd843a6a63bba2dec26fe3a87ca237f022736644',
    'manifest_schema': 'arena.dataset.manifest.v1',
    'scenarios': {
        'V2-IC-2:F03+F01/v2': {'key': 'IC-2v2', 'token': 'E3/v10', 'shape': 'E3', 'scenario_version': 10,
                               'relationship': 'independent', 'actuators': ['F-ERROR-RATE', POD_CRASH],
                               'recovery_anchors': ['', 'EFFECT_END'], 'distinct_services': True},
        'V2-DC-2:F03>F01/v2': {'key': 'DC-2v2', 'token': 'E4/v11', 'shape': 'E4', 'scenario_version': 11,
                               'relationship': 'causal_chain', 'actuators': ['F-ERROR-RATE', POD_CRASH],
                               'recovery_anchors': ['', 'AFTER_CAUSE_REMOVAL'], 'distinct_services': False},
        'V2-QW-1:F07>F01/v2': {'key': 'QW-1v2', 'token': 'E4/v11', 'shape': 'E4', 'scenario_version': 11,
                               'relationship': 'causal_chain', 'actuators': ['F-KAFKA-CONSUMER-SLOWDOWN', POD_CRASH],
                               'recovery_anchors': ['', 'AFTER_CAUSE_REMOVAL'], 'distinct_services': False},
    },
    'effect_member': {'position': 2, 'actuator': POD_CRASH, 'recovery_mode': 'CONTROLLER_RECONCILE'},
    'phase_policy': {'version': 'arena.phase-policy.v1', 'values': _POLICY, 'digest': policy_digest('arena.phase-policy.v1', _POLICY)},
    # episodeharness CausalChainPostCauseOffset = dc1.PostReadOffset; dataset PostCauseOffsetNS
    'post_cause_offset_ns': 20 * SECOND,
    # the manifest cleared_at is the journal removed_at (one stored instant): any difference is inconsistent evidence
    'clearance_journal_equality': 'EXACT_ELSE_INCONCLUSIVE',
    'recovery_deferral_values': ['DEFERRED_CAUSE_NOT_REMOVED'],
    'out_of_contract': ['E3_F01_CLEARED_AFTER_ESTABLISHED_EFFECT', 'E4_EFFECT_START_AFTER_POST_CAUSE_INSTANT',
                        'RECOVERY_BEYOND_EPISODE_END'],
    'checks': ['CR-SEAL', 'CR-BINDING', 'CR-IDENTITY', 'CR-TIMESTAMPS', 'CR-POLICY', 'CR-MEMBERS', 'CR-RELATION',
               'CR-RECOVERY-A', 'CR-RECOVERY-B', 'CR-AGGREGATE'],
    'verdicts': [PASS, FAIL, INCONCLUSIVE],
    'adoption': {'path': 'approved/EVAL-COMPOUND-RECOVERY-V1.ADOPTED.json', 'schema': 'odys.factory.v2.evaluator-adoption.v1',
                 'decision': 'ADOPT_EVALUATOR', 'approver_is_human': True,
                 'binds': ['contract_sha256', 'contract_revision', 'module_sha256', 'seal_module_sha256']},
}
CONTRACT_SHA256 = hashlib.sha256(json.dumps(CONTRACT, sort_keys=True, separators=(',', ':')).encode()).hexdigest()
ADOPTION_RELPATH = CONTRACT['adoption']['path']
KEYS = {v['key']: k for k, v in CONTRACT['scenarios'].items()}   # planner key -> scenario identity

_TS = re.compile(r'^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$')
_REF = re.compile(r'^target/([a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?)(/[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?)?$')
_VERIFY = re.compile(r'fault (\S+) recovery (\S+), want RECOVERED')
_HEX64 = re.compile(r'^[0-9a-f]{64}$')
_ZERO = '0001-01-01T00:00:00Z'
_TS_KEYS = ('applied_at', 'cleared_at', 'removed_at', 'start', 'end', 'window_start', 'window_end', 'episode_start',
            'episode_end', 'after_verdict_at', 'target_cleared_at')


def _file_sha(path):
    try:
        return sealmod.sha256_file(path)
    except OSError:
        return None


def module_sha256():
    """sha256 of this module's bytes (the adoption binds it); None when unreadable (fails adoption closed)."""
    return _file_sha(os.path.abspath(__file__))


def seal_module_sha256():
    """sha256 of evaluator/seal.py, whose verify_structure this evaluator trusts (the adoption binds it too)."""
    return _file_sha(os.path.abspath(sealmod.__file__))


def _parse(value):
    """('ABSENT', None) for missing / Go zero time; ('OK', ns) for a strictly valid RFC 3339 instant; ('INVALID', None) else."""
    if value is None or value == _ZERO:
        return 'ABSENT', None
    if not isinstance(value, str):
        return 'INVALID', None
    m = _TS.match(value)
    if not m:
        return 'INVALID', None
    y, mo, d, h, mi, s, frac, tz = m.groups()
    y, mo, d, h, mi, s = int(y), int(mo), int(d), int(h), int(mi), int(s)
    if y < 1 or not 1 <= mo <= 12 or not 1 <= d <= calendar.monthrange(y, mo)[1] or h > 23 or mi > 59 or s > 59:
        return 'INVALID', None
    secs = calendar.timegm((y, mo, d, h, mi, s, 0, 0, 0))
    if tz != 'Z':
        oh, om = int(tz[1:3]), int(tz[4:6])
        if oh > 23 or om > 59:
            return 'INVALID', None
        off = (oh * 60 + om) * 60
        secs -= off if tz[0] == '+' else -off
    if y == 1 and secs <= calendar.timegm((1, 1, 1, 0, 0, 0, 0, 0, 0)):
        return 'ABSENT', None
    return 'OK', secs * SECOND + int((frac or '').ljust(9, '0'))


def ns(value):
    """RFC 3339 (Go time.Time JSON, up to nanoseconds, strict calendar and offset ranges) -> Unix nanoseconds; None for
    absent, Go zero time or invalid (CR-TIMESTAMPS makes an invalid instant INCONCLUSIVE before any check reads it)."""
    return _parse(value)[1]


def _invalid_instants(obj, where, out):
    if isinstance(obj, dict):
        for k, v in obj.items():
            if k in _TS_KEYS and _parse(v)[0] == 'INVALID':
                out.append('%s.%s = %r' % (where, k, v))
            elif isinstance(v, (dict, list)):
                _invalid_instants(v, '%s.%s' % (where, k), out)
    elif isinstance(obj, list):
        for i, v in enumerate(obj):
            _invalid_instants(v, '%s[%d]' % (where, i), out)
    return out


class _Checks:
    def __init__(self):
        self.items = []

    def add(self, cid, status, detail):
        self.items.append({'id': cid, 'status': status, 'detail': detail})
        return status


def _worst(problems):
    """[(status, text)] -> (status, '; '.join(texts of the worst status)); PASS when empty."""
    for st in (FAIL, INCONCLUSIVE):
        txt = [t for s, t in problems if s == st]
        if txt:
            return st, '; '.join(txt)
    return PASS, ''


def _ooc(why):
    return (INCONCLUSIVE, '%s: %s (never credited by this contract)' % (OUT_OF_CONTRACT, why))


def _read_sealed(stage, rel, entries):
    """JSON object of a sealed file, hashed from the bytes parsed; (obj, None) or (None, why)."""
    if rel not in entries:
        return None, '%s is not listed in the seal' % rel
    try:
        with open(os.path.join(stage, rel), 'rb') as f:
            raw = f.read()
    except OSError as e:
        return None, '%s unreadable: %s' % (rel, e)
    if sealmod.sha256_bytes(raw) != entries[rel]:
        return None, '%s does not match its seal entry' % rel
    try:
        obj = json.loads(raw.decode('utf-8'))
    except (UnicodeDecodeError, ValueError) as e:
        return None, '%s is not JSON: %s' % (rel, e)
    return (obj, None) if isinstance(obj, dict) else (None, '%s is not a JSON object' % rel)


def _binding_problems(binding):
    """(status, detail, scenario contract or None)."""
    if not isinstance(binding, dict):
        return INCONCLUSIVE, 'no expected binding', None
    sid = binding.get('scenario_identity')
    sc = CONTRACT['scenarios'].get(sid) if isinstance(sid, str) else None
    if sc is None:
        return FAIL, 'scenario identity %r is outside this contract (it covers only %s)' % (sid, sorted(CONTRACT['scenarios'])), None
    p = []
    if binding.get('executor_scenario') != sc['token']:
        p.append((FAIL, 'executor token %r, the contract binds %s to %s' % (binding.get('executor_scenario'), sid, sc['token'])))
    if binding.get('relationship') != sc['relationship']:
        p.append((FAIL, 'relationship %r, the contract binds %s to %s' % (binding.get('relationship'), sid, sc['relationship'])))
    mem = binding.get('members')
    if not isinstance(mem, (list, tuple)) or len(mem) != 2 or not all(isinstance(m, dict) for m in mem):
        p.append((INCONCLUSIVE, 'the binding does not name exactly two ordered members'))
        mem = None
    else:
        acts = [m.get('actuator') for m in mem]
        if acts != sc['actuators']:
            p.append((FAIL, 'binding members %r, the contract binds %s to %r in that order' % (acts, sid, sc['actuators'])))
        if not all(isinstance(m.get('service'), str) and m.get('service') for m in mem):
            p.append((INCONCLUSIVE, 'a binding member names no target service'))
        elif sc['distinct_services'] and mem[0]['service'] == mem[1]['service']:
            # compound_e3_member.go NewE3IndependentF01Member: two different services
            p.append((FAIL, '%s needs two distinct services, both members name %s' % (sid, mem[0]['service'])))
    planned = binding.get('planned_faults')
    if planned is not None and planned != sc['actuators']:
        p.append((FAIL, 'the plan expected faults %r, the contract needs %r' % (planned, sc['actuators'])))
    if not isinstance(binding.get('episode_id'), str) or not binding.get('episode_id'):
        p.append((INCONCLUSIVE, 'the binding names no planned episode id'))
    if not isinstance(binding.get('plan_sha256'), str) or not _HEX64.match(binding['plan_sha256']):
        p.append((INCONCLUSIVE, 'the binding names no planned plan sha256 (the planned episode cannot be bound to the stage)'))
    st, detail = _worst(p)
    return st, detail or '%s %s %s %r planned %s' % (sid, sc['token'], sc['relationship'],
                                                     [(m['actuator'], m['service']) for m in mem], binding['episode_id']), sc


def _recovery_record_ok(f, name):
    """Problems of an established, consecutive, dated RECOVERED phase record under the pinned policy
    (manifest.go PhaseRecord.validate RECOVERY; runner.go awaitCriterion minimum evidence)."""
    r = f.get('recovery')
    if not isinstance(r, dict):
        return [(FAIL, '%s has no recovery phase in the sealed manifest (recovery missing)' % name)], None, None
    crit, stop = r.get('criterion'), r.get('stop_reason')
    p = []
    if crit != 'RECOVERED':
        p.append((FAIL, '%s recovery %s (stop %s), not RECOVERED' % (name, crit, stop)))
    if stop != 'RECOVERY_ESTABLISHED':
        p.append((FAIL, '%s recovery stop reason %s, not RECOVERY_ESTABLISHED' % (name, stop)))
    s, e = ns(r.get('start')), ns(r.get('end'))
    if s is None or e is None:
        p.append((INCONCLUSIVE, '%s recovery phase is not dated' % name))
    elif not s < e:
        p.append((FAIL, '%s recovery phase [%s, %s) is not start < end' % (name, r.get('start'), r.get('end'))))
    elif r.get('duration_ns') != e - s:
        p.append((FAIL, '%s recovery duration_ns %r disagrees with its interval %d' % (name, r.get('duration_ns'), e - s)))
    need_c, need_e = _POLICY['recovery_consecutive'], _POLICY['recovery_min_evidence_ns']
    cons, samples = r.get('consecutive'), r.get('samples')
    if crit == 'RECOVERED':
        if type(cons) is not int or type(samples) is not int or cons < need_c or samples < cons:
            p.append((FAIL, '%s RECOVERED on %r consecutive of %r samples (policy needs %d)' % (name, cons, samples, need_c)))
        if s is not None and e is not None and e - s < need_e:
            p.append((FAIL, '%s RECOVERED after %d ns, less than the policy minimum evidence %d ns' % (name, e - s, need_e)))
    return p, s, e


def _confirmation_problems(f, journal, rec_start, cleared, name, anchored):
    """The anchored confirmation rule (runner.go scientificRecovery / confirmAnchoredRecovery; manifest.go validateConfirmation)."""
    p = []
    c = f.get('recovery_confirmation')
    crit = (f.get('recovery') or {}).get('criterion')
    jrec = journal.get('recovery')
    if c is None:
        if crit == 'RECOVERED' and jrec != 'RECOVERED':
            p.append((FAIL, '%s scientific RECOVERED over a controller verdict %s without the anchored confirmation' % (name, jrec)))
        return p
    if not anchored:
        return [(FAIL, '%s recovery confirmation recorded without an anchored recovery' % name)]
    if not isinstance(c, dict):
        return [(INCONCLUSIVE, '%s recovery confirmation is not an object' % name)]
    ws, we, av = ns(c.get('window_start')), ns(c.get('window_end')), ns(c.get('after_verdict_at'))
    if ws is None or we is None or av is None:
        return [(INCONCLUSIVE, '%s recovery confirmation is not dated' % name)]
    if ws != rec_start or we < ws or we < av:
        p.append((FAIL, '%s confirmation window [%s, %s) after %s is not bound to its recovery start' % (
            name, c.get('window_start'), c.get('window_end'), c.get('after_verdict_at'))))
    confirmed = c.get('confirmed') is True
    if confirmed and (c.get('outcome') != 'RECOVERED' or c.get('natural_evidence') is not True or c.get('target_replaced') is not False
                      or c.get('reason')):
        p.append((FAIL, '%s confirmation is inconsistent (outcome %r natural %r replaced %r reason %r)' % (
            name, c.get('outcome'), c.get('natural_evidence'), c.get('target_replaced'), c.get('reason'))))
    if (crit == 'RECOVERED') != confirmed:
        p.append((FAIL, '%s scientific recovery %s disagrees with its confirmation (confirmed %r)' % (name, crit, c.get('confirmed'))))
    if crit == 'RECOVERED' and jrec not in ('RECOVERED', 'RECOVERY_NOT_OBSERVED'):
        p.append((FAIL, '%s scientific RECOVERED over a controller verdict %s' % (name, jrec)))
    a = c.get('attribution')
    if confirmed:
        if not isinstance(a, dict):
            p.append((FAIL, '%s confirmed recovery without its attribution read' % name))
        elif ns(a.get('window_start')) != cleared or ns(a.get('window_end')) != rec_start:
            p.append((FAIL, '%s attribution read [%s, %s) is not [clearance, recovery start)' % (
                name, a.get('window_start'), a.get('window_end'))))
    return p


def evaluate(sealed, binding):
    """Verdict of one sealed v2 compound stage against its expected binding. Never raises."""
    try:
        return _evaluate(sealed, binding)
    except Exception as e:   # noqa: BLE001 -- any unforeseen input shape is unknown evidence, never PASS
        return _result([{'id': 'CR-INTERNAL', 'status': INCONCLUSIVE, 'detail': 'evaluation error: %s: %s' % (type(e).__name__, e)}],
                       sealed, binding, None, [])


def _result(items, sealed, binding, episode_id, members):
    sts = [i['status'] for i in items]
    verdict = FAIL if FAIL in sts else INCONCLUSIVE if (INCONCLUSIVE in sts or NOT_EVALUATED in sts or not items) else PASS
    have = {i['id'] for i in items}
    for cid in CONTRACT['checks']:
        if cid not in have and verdict != PASS:
            items.append({'id': cid, 'status': NOT_EVALUATED, 'detail': 'not evaluated (an earlier check decided the verdict)'})
    return {'schema': CONTRACT['contract_id'] + '.result', 'contract_id': CONTRACT['contract_id'],
            'contract_revision': CONTRACT['contract_revision'], 'contract_sha256': CONTRACT_SHA256,
            'module_sha256': module_sha256(), 'seal_module_sha256': seal_module_sha256(), 'verdict': verdict, 'checks': items,
            'out_of_contract': any(OUT_OF_CONTRACT in str(i.get('detail')) for i in items if i['status'] == INCONCLUSIVE),
            'episode_id': episode_id, 'members': members,
            'scenario_identity': binding.get('scenario_identity') if isinstance(binding, dict) else None,
            'seal_sha256': sealed.get('sha256') if isinstance(sealed, dict) else None,
            'scope': 'FACTORY_DIAGNOSTIC_RECOVERY', 'scientific_qualification': 'NOT_CLAIMED',
            'recovery_claim': 'NOT_CLAIMED (the evaluator only records; a claim needs credit(): PASS and operator adoption)'}


def _policy_and_bounds(phases):
    """CR-POLICY: the pinned release phase policy and the Go Phases.validate interval bounds (manifest.go:414-470)."""
    p = []
    want = CONTRACT['phase_policy']
    pol = phases.get('policy')
    if phases.get('policy_version') != want['version']:
        p.append((FAIL, 'phase policy version %r, the contract pins %s' % (phases.get('policy_version'), want['version'])))
    if not isinstance(pol, dict) or set(pol) != set(_POLICY_ORDER) or any(type(pol[k]) is not int for k in _POLICY_ORDER):
        p.append((FAIL, 'the manifest phase policy %r is not the release policy shape' % (pol,)))
    else:
        if pol != want['values']:
            p.append((FAIL, 'the manifest phase policy differs from the release default: %r' % (
                {k: pol[k] for k in _POLICY_ORDER if pol[k] != want['values'][k]},)))
        if phases.get('policy_digest') != policy_digest(str(phases.get('policy_version')), pol):
            p.append((FAIL, 'phase policy digest %r does not recompute from its policy' % phases.get('policy_digest')))
    if phases.get('policy_digest') != want['digest']:
        p.append((FAIL, 'phase policy digest %r is not the pinned %s' % (phases.get('policy_digest'), want['digest'])))
    e0, e1 = ns(phases.get('episode_start')), ns(phases.get('episode_end'))
    if e0 is None or e1 is None:
        p.append((INCONCLUSIVE, 'the episode interval is not dated'))
        return p
    if e1 < e0 or phases.get('episode_duration_ns') != e1 - e0:
        p.append((FAIL, 'the episode interval [%s, %s) / duration %r is inconsistent' % (
            phases.get('episode_start'), phases.get('episode_end'), phases.get('episode_duration_ns'))))
    base, obs = phases.get('baseline'), phases.get('observation')
    first = e0
    if isinstance(base, dict):
        if ns(base.get('start')) != e0:
            p.append((FAIL, 'the baseline does not start the episode'))
    if isinstance(obs, dict):
        o0, o1 = ns(obs.get('start')), ns(obs.get('end'))
        if o0 is None or o1 is None:
            p.append((INCONCLUSIVE, 'the observation phase is not dated'))
        else:
            first = o0
            if not e0 <= o0 <= o1 <= e1:
                p.append((FAIL, 'the observation phase [%s, %s) lies outside the episode' % (obs.get('start'), obs.get('end'))))
            if isinstance(base, dict) and ns(base.get('end')) is not None and o0 < ns(base.get('end')):
                p.append((FAIL, 'the observation overlaps the baseline'))
    for f in phases.get('faults') or []:
        fid = f.get('fault_id')
        eff, rec = f.get('effect'), f.get('recovery')
        if isinstance(eff, dict):
            s, e = ns(eff.get('start')), ns(eff.get('end'))
            if s is None or e is None:
                p.append((INCONCLUSIVE, '%s effect phase is not dated' % fid))
            elif not (first <= s <= e <= e1) or eff.get('duration_ns') != e - s:
                p.append((FAIL, '%s effect phase [%s, %s) is outside [observation start, episode end) or inconsistent' % (
                    fid, eff.get('start'), eff.get('end'))))
            elif s != ns(f.get('applied_at')):
                p.append((FAIL, '%s effect does not start at its application' % fid))
        if isinstance(rec, dict):
            s, e = ns(rec.get('start')), ns(rec.get('end'))
            if s is not None and not first <= s <= e1:
                p.append((FAIL, '%s recovery starts %s, outside [observation start, episode end)' % (fid, rec.get('start'))))
            if s is not None and e is not None and e > e1:
                # manifest.go keeps a recovery-beyond-window edge valid; this contract does not credit it
                p.append(_ooc('%s recovery ends %s, after the episode end %s (RECOVERY_BEYOND_EPISODE_END)' % (
                    fid, rec.get('end'), phases.get('episode_end'))))
    return p


def _evaluate(sealed, binding):
    ck = _Checks()
    # CR-SEAL: the stage the factory sealed, re-verified against its pin (arena_episode.independent_verdict)
    if not isinstance(sealed, dict) or sealed.get('status') != 'OK' or not isinstance(sealed.get('stage_dir'), str) \
            or not isinstance(sealed.get('sha256'), str):
        ck.add('CR-SEAL', INCONCLUSIVE, 'the stage was not sealed')
        return _result(ck.items, sealed, binding, None, [])
    stage = sealed['stage_dir']
    chk = sealmod.verify_structure(stage, pin=sealed['sha256'], full=True)
    if not chk['ok']:
        ck.add('CR-SEAL', INCONCLUSIVE, 'seal verification failed: %s' % '; '.join(chk['problems'][:5]))
        return _result(ck.items, sealed, binding, None, [])
    entries = chk['entries']
    ck.add('CR-SEAL', PASS, 'SHA256SUMS %s, %d files' % (chk['manifest_sha256'], chk['files']))

    # CR-BINDING: the expected binding is one of the contract's three scenarios, with a planned episode
    st, detail, sc = _binding_problems(binding)
    ck.add('CR-BINDING', st, detail)
    if st != PASS:
        return _result(ck.items, sealed, binding, None, [])
    mem = binding['members']

    # CR-IDENTITY: the sealed stage ran the planned plan; the manifest is exactly the planned episode, token and members
    p = []
    summ, why = _read_sealed(stage, 'STAGE-SUMMARY.json', entries)
    if summ is None:
        p.append((INCONCLUSIVE, 'sealed stage summary: %s' % why))
    elif summ.get('plan_sha256') != binding['plan_sha256']:
        p.append((FAIL, 'the stage executed plan %r, the planned episode is plan %s' % (summ.get('plan_sha256'), binding['plan_sha256'])))
    mans = sorted(r for r in entries if re.match(r'^run/dataset/ep-[^/]+\.json$', r))
    if len(mans) != 1:
        ck.add('CR-IDENTITY', INCONCLUSIVE, '%d sealed episode manifests in run/dataset (exactly one is required)' % len(mans))
        return _result(ck.items, sealed, binding, None, [])
    man, why = _read_sealed(stage, mans[0], entries)
    if man is None:
        ck.add('CR-IDENTITY', INCONCLUSIVE, why)
        return _result(ck.items, sealed, binding, None, [])
    ep = man.get('episode_id')
    phases = man.get('phases')
    faults = phases.get('faults') if isinstance(phases, dict) else None
    if man.get('schema') != CONTRACT['manifest_schema']:
        p.append((INCONCLUSIVE, 'manifest schema %r is not %s' % (man.get('schema'), CONTRACT['manifest_schema'])))
    if not isinstance(ep, str) or os.path.basename(mans[0]) != '%s.json' % ep:
        p.append((INCONCLUSIVE, 'manifest file %s holds episode %r' % (mans[0], ep)))
    if binding['episode_id'] != ep:
        p.append((FAIL, 'the manifest is episode %r, the planned episode is %r' % (ep, binding['episode_id'])))
    if binding.get('episode_seed') is not None and binding['episode_seed'] != man.get('episode_seed'):
        p.append((FAIL, 'the manifest seed is %r, the planned seed is %r' % (man.get('episode_seed'), binding['episode_seed'])))
    got = (man.get('catalogue_id'), man.get('scenario_shape'), man.get('scenario_version'))
    if got != (sc['token'], sc['shape'], sc['scenario_version']):
        p.append((FAIL, 'manifest catalogue_id/shape/version %r, the contract needs %r' % (got, (sc['token'], sc['shape'], sc['scenario_version']))))
    if not isinstance(faults, list) or not all(isinstance(f, dict) for f in faults):
        p.append((INCONCLUSIVE, 'the manifest carries no fault phase records'))
    elif len(faults) != 2:
        p.append((FAIL, 'the manifest records %d faults, the contract needs exactly two' % len(faults)))
    elif [f.get('fault_id') for f in faults] != sc['actuators']:
        p.append((FAIL, 'manifest members %r, the contract needs %r in that order (second member %s)' % (
            [f.get('fault_id') for f in faults], sc['actuators'], POD_CRASH)))
    st, detail = _worst(p)
    ck.add('CR-IDENTITY', st, detail or '%s %s v%d, members %r, plan %s' % (ep, sc['token'], sc['scenario_version'], sc['actuators'],
                                                                          binding['plan_sha256'][:12]))
    if st != PASS:
        return _result(ck.items, sealed, binding, ep if isinstance(ep, str) else None, [])

    # the journals: exactly the two member journals of this episode, nothing else under run/journal
    want_j = ['run/journal/%s/%s.json' % (ep, f['fault_id']) for f in faults]
    extra = sorted(r for r in entries if r.startswith('run/journal/') and r not in want_j)
    journals, jread = [], []
    for rel in want_j:
        j, why = _read_sealed(stage, rel, entries)
        journals.append(j or {})
        jread.append(why)

    # CR-TIMESTAMPS: every instant consumed is strictly valid RFC 3339 (or absent / Go zero time)
    bad = _invalid_instants(man, 'manifest', []) + sum((_invalid_instants(j, 'journal[%d]' % i, []) for i, j in enumerate(journals)), [])
    if bad:
        ck.add('CR-TIMESTAMPS', INCONCLUSIVE, 'invalid instants: %s' % '; '.join(bad[:6]))
        return _result(ck.items, sealed, binding, ep, [])
    ck.add('CR-TIMESTAMPS', PASS, 'every instant is strictly valid RFC 3339')

    # CR-POLICY: the pinned release phase policy, its recomputed digest, and the phase interval bounds
    st, detail = _worst(_policy_and_bounds(phases))
    ck.add('CR-POLICY', st, detail or 'release default phase policy %s; every phase inside the episode' % CONTRACT['phase_policy']['digest'][:12])

    # CR-MEMBERS: both members' journals: bound to the episode and target, applied, removed; effect OBSERVED for both
    p = []
    if extra:
        p.append((FAIL, 'the sealed stage holds journals other than the two members: %s' % ', '.join(extra[:6])))
    for i, f in enumerate(faults):
        fid, j = f['fault_id'], journals[i]
        if jread[i]:
            p.append((INCONCLUSIVE, 'member %s journal: %s' % (fid, jread[i])))
            continue
        if j.get('episode_id') != ep or j.get('fault_id') != fid:
            p.append((FAIL, 'member %s journal names episode %r fault %r' % (fid, j.get('episode_id'), j.get('fault_id'))))
        m = _REF.match(str(j.get('provider_ref') or ''))
        if not m:
            p.append((INCONCLUSIVE, 'member %s provider_ref %r names no target service' % (fid, j.get('provider_ref'))))
        elif m.group(1) != mem[i]['service']:
            p.append((FAIL, 'member %s targets %s, expected %s' % (fid, m.group(1), mem[i]['service'])))
        if j.get('actuation') != 'APPLIED' or ns(j.get('applied_at')) is None:
            p.append((FAIL if j.get('actuation') not in (None, 'APPLIED') else INCONCLUSIVE,
                      'member %s actuation %r applied_at %r (not applied)' % (fid, j.get('actuation'), j.get('applied_at'))))
        jr_i, mc_i = ns(j.get('removed_at')), ns(f.get('cleared_at'))
        if jr_i is None and mc_i is None:
            p.append((FAIL, 'member %s was not removed (journal removed_at %r, state %r)%s' % (
                fid, j.get('removed_at'), j.get('state'), ' (cause not removed)' if sc['shape'] == 'E4' and i == 0 else '')))
        elif jr_i != mc_i:
            # runner.go mirrors the journal RemovedAt into the manifest ClearedAt: one stored instant, two copies that differ
            p.append((INCONCLUSIVE, 'member %s manifest cleared_at %r != journal removed_at %r (inconsistent records of one instant)'
                      % (fid, f.get('cleared_at'), j.get('removed_at'))))
        eff = f.get('effect')
        crit = eff.get('criterion') if isinstance(eff, dict) else None
        if crit == 'NOT_OBSERVED':
            p.append((FAIL, 'member %s effect NOT_OBSERVED (not manifested)' % fid))
        elif crit != 'OBSERVED':
            p.append((INCONCLUSIVE, 'member %s effect %r (manifestation unknown)' % (fid, crit)))
    eff_j = journals[1]
    if eff_j and eff_j.get('recovery_mode') != CONTRACT['effect_member']['recovery_mode']:
        p.append((FAIL, '%s member recovery mode %r, not %s' % (POD_CRASH, eff_j.get('recovery_mode'),
                                                               CONTRACT['effect_member']['recovery_mode'])))
    rem = man.get('remediation')
    if isinstance(rem, dict) and isinstance(rem.get('faults'), list):
        svc = {f['fault_id']: mem[i]['service'] for i, f in enumerate(faults)}
        for rf in rem['faults']:
            rf = rf if isinstance(rf, dict) else {}
            fid = rf.get('fault_id')
            d = rf.get('decision') if isinstance(rf.get('decision'), dict) else {}
            if fid not in svc:
                p.append((FAIL, 'manifest remediation record for %r, which is not a member' % (fid,)))
            elif d.get('target') not in (None, svc[fid]):
                p.append((FAIL, 'manifest remediation record targets %r for %s, expected %s' % (d.get('target'), fid, svc[fid])))
    st, detail = _worst(p)
    summary = [{'actuator': f['fault_id'], 'service': mem[i]['service'], 'applied_at': journals[i].get('applied_at'),
                'removed_at': journals[i].get('removed_at'), 'effect': (f.get('effect') or {}).get('criterion')
                if isinstance(f.get('effect'), dict) else None,
                'recovery': f['recovery'].get('criterion') if isinstance(f.get('recovery'), dict) else None,
                'recovery_anchor': f.get('recovery_anchor', ''),
                'recovery_deferral': f.get('recovery_deferral'), 'controller_recovery': journals[i].get('recovery')}
               for i, f in enumerate(faults)]
    ck.add('CR-MEMBERS', st, detail or 'exactly the two member journals; applied, removed and OBSERVED on their bound targets')

    # CR-RELATION: the relationship's timing from the journal instants
    ja = [ns(j.get('applied_at')) for j in journals]
    jr = [ns(j.get('removed_at')) for j in journals]
    w0, w1 = ns(man.get('window_start')), ns(man.get('window_end'))
    p = []
    if None in ja or w0 is None or w1 is None:
        p.append((INCONCLUSIVE, 'member application or the observation window is not dated'))
    else:
        if not ja[0] < ja[1]:
            p.append((FAIL, 'member b applied at %s, not after member a (%s); the plan applies a first' % (
                journals[1].get('applied_at'), journals[0].get('applied_at'))))
        for i in (0, 1):
            if not w0 <= ja[i] < w1:
                p.append((FAIL, 'member %s applied at %s, outside the observation window [%s, %s)' % (
                    faults[i]['fault_id'], journals[i].get('applied_at'), man.get('window_start'), man.get('window_end'))))
            if jr[i] is not None and not jr[i] > ja[i]:
                p.append((FAIL, 'member %s removed at %s, not after its application' % (faults[i]['fault_id'], journals[i].get('removed_at'))))
        if sc['relationship'] == 'causal_chain' and jr[0] is not None and not ja[1] < jr[0]:
            p.append((FAIL, 'the effect was applied at %s, after the cause was removed (%s): no causal overlap' % (
                journals[1].get('applied_at'), journals[0].get('removed_at'))))
    st, detail = _worst(p)
    ck.add('CR-RELATION', st, detail or ('effect applied while the cause was active' if sc['shape'] == 'E4'
                                         else 'members applied in plan order inside the window'))

    # CR-RECOVERY-A: the first (non-F01) member: the plain clearance anchor
    a, aj = faults[0], journals[0]
    p, s, _ = _recovery_record_ok(a, a['fault_id'])
    cleared_a = ns(a.get('cleared_at'))
    if a.get('recovery_anchor', '') != '' or a.get('recovery_deferral'):
        p.append((FAIL, '%s recovery anchor %r / deferral %r (the first member keeps its clearance anchor)' % (
            a['fault_id'], a.get('recovery_anchor'), a.get('recovery_deferral'))))
    if s is not None:
        if cleared_a is None:
            p.append((FAIL, '%s recovery read without a dated clearance' % a['fault_id']))
        elif s != cleared_a:
            p.append((FAIL, '%s recovery starts %s, not at its clearance %s' % (a['fault_id'], a['recovery'].get('start'), a.get('cleared_at'))))
        # the journal removed_at equals cleared_at exactly (CR-MEMBERS), so start == cleared_at is start == removal
        eff_a = a.get('effect') if isinstance(a.get('effect'), dict) else {}
        if ns(eff_a.get('end')) is not None and ns(eff_a.get('end')) > s:
            p.append((FAIL, '%s effect overlaps its recovery' % a['fault_id']))
    if isinstance(a.get('recovery'), dict) and a['recovery'].get('criterion') == 'RECOVERED' and aj and aj.get('recovery') != 'RECOVERED':
        p.append((FAIL, '%s scientific RECOVERED but the controller verdict is %r (no anchored upgrade exists for it)' % (
            a['fault_id'], aj.get('recovery'))))
    st, detail = _worst(p)
    ck.add('CR-RECOVERY-A', st, detail or '%s RECOVERED from its clearance' % a['fault_id'])

    # CR-RECOVERY-B: the F01 member: EFFECT_END (E3/v10) or AFTER_CAUSE_REMOVAL (E4/v11), anchored confirmation
    b, bj = faults[1], journals[1]
    want_anchor = sc['recovery_anchors'][1]
    mode = CONTRACT['effect_member']['recovery_mode']
    p = []
    if b.get('recovery_deferral'):
        p.append((FAIL, '%s recovery deferred (%s): no post-cause read was taken' % (b['fault_id'], b.get('recovery_deferral'))))
    rp, s, _ = _recovery_record_ok(b, b['fault_id'])
    p += rp
    anchor = b.get('recovery_anchor', '')
    cleared_b = ns(b.get('cleared_at'))
    eff_b = b.get('effect') if isinstance(b.get('effect'), dict) else {}
    e_end = ns(eff_b.get('end'))
    off = CONTRACT['post_cause_offset_ns']
    post = cleared_a + off if cleared_a is not None else None
    ooc = False
    if s is not None and not b.get('recovery_deferral'):
        if sc['shape'] == 'E3' and anchor == '' and eff_b.get('stop_reason') == 'EFFECT_ESTABLISHED' and cleared_b is not None \
                and e_end is not None and cleared_b >= e_end and s == cleared_b and not b.get('recovery_mode'):
            # runner.go:1147-1155 recoveryStart keeps the removal anchor when the replacement is Ready after the effect end
            ooc = True
            p.append(_ooc('%s cleared at %s, after its established effect ended (%s): the executor keeps the clearance anchor; '
                          'E3_F01_CLEARED_AFTER_ESTABLISHED_EFFECT' % (b['fault_id'], b.get('cleared_at'), eff_b.get('end'))))
        if sc['shape'] == 'E4' and anchor in ('', 'EFFECT_END') and post is not None and jr[0] is not None and s > post \
                and s == (cleared_b if anchor == '' else e_end) and (anchor == '') == (not b.get('recovery_mode')):
            # compound_e4_causal.go:222-226 awaitCauseRemoval keeps the member's own start (and anchor) when it is later
            ooc = True
            p.append(_ooc('%s own recovery start %s (anchor %r) is after cause removal + 20 s (%s): '
                          'E4_EFFECT_START_AFTER_POST_CAUSE_INSTANT' % (b['fault_id'], b['recovery'].get('start'), anchor,
                                                                      a.get('cleared_at'))))
    if not ooc:
        if anchor != want_anchor:
            p.append((FAIL, '%s recovery anchor %r, the contract needs %s' % (b['fault_id'], anchor, want_anchor)))
        if b.get('recovery_mode') != mode:
            p.append((FAIL, '%s manifest recovery mode %r, not %s' % (b['fault_id'], b.get('recovery_mode'), mode)))
    if s is not None:
        if cleared_b is None:
            p.append((FAIL, '%s recovery read without a dated clearance' % b['fault_id']))
        if e_end is None:
            p.append((INCONCLUSIVE, '%s effect phase is not dated' % b['fault_id']))
        elif s < e_end:
            p.append((FAIL, '%s recovery starts %s, before its effect end %s (premature)' % (b['fault_id'], b['recovery'].get('start'), eff_b.get('end'))))
        if sc['shape'] == 'E3':
            # runner.go recoveryStart (EFFECT_END) + manifest.go validateRecoveryStart
            if eff_b.get('stop_reason') != 'EFFECT_ESTABLISHED':
                p.append((FAIL, '%s effect stop %r: the F01 member rule needs an established effect' % (b['fault_id'], eff_b.get('stop_reason'))))
            if type(eff_b.get('duration_ns')) is not int or eff_b['duration_ns'] < _POLICY['effect_min_evidence_ns']:
                p.append((FAIL, '%s effect established on less than the policy minimum evidence' % b['fault_id']))
            if not ooc:
                if e_end is not None and s != e_end:
                    p.append((FAIL, '%s recovery starts %s, not at its effect end %s' % (b['fault_id'], b['recovery'].get('start'), eff_b.get('end'))))
                applied_b = ns(b.get('applied_at'))
                if cleared_b is not None and e_end is not None and (applied_b is None or not applied_b < cleared_b <= e_end):
                    p.append((FAIL, '%s was not cleared by its controller during its effect phase' % b['fault_id']))
        else:
            # compound_e4_causal.go awaitCauseRemoval + manifest_causal.go validateCausalChain
            if post is None and jr[0] is None:
                p.append((FAIL, 'the cause %s was not removed: no post-cause recovery read can exist' % a['fault_id']))
            elif post is None or jr[0] is None:
                p.append((INCONCLUSIVE, 'the cause %s removal is dated in only one of its two records' % a['fault_id']))
            else:
                if s < post:
                    p.append((FAIL, '%s recovery read opens %s, before the cause removal + %d s (premature)' % (
                        b['fault_id'], b['recovery'].get('start'), off // SECOND)))
                elif s != post and not ooc:
                    p.append((FAIL, '%s recovery starts %s, not exactly %d s after the cause clearance %s' % (
                        b['fault_id'], b['recovery'].get('start'), off // SECOND, a.get('cleared_at'))))
            if cleared_b is not None and not s > cleared_b and not ooc:
                p.append((FAIL, '%s recovery does not start after its own clearance' % b['fault_id']))
            if ooc and anchor == 'EFFECT_END':
                # r2 (review 2 N1): a kept EFFECT_END anchor carries manifest.go validateRecoveryStart's EFFECT_END
                # preconditions; OUT_OF_CONTRACT only when they all hold, FAIL when the manifest contradicts them
                if eff_b.get('stop_reason') != 'EFFECT_ESTABLISHED':
                    p.append((FAIL, '%s anchor EFFECT_END with effect stop %r: it needs an established effect' % (
                        b['fault_id'], eff_b.get('stop_reason'))))
                if type(eff_b.get('duration_ns')) is not int or eff_b['duration_ns'] < _POLICY['effect_min_evidence_ns']:
                    p.append((FAIL, '%s anchor EFFECT_END on less than the policy minimum effect evidence' % b['fault_id']))
                applied_b = ns(b.get('applied_at'))
                if cleared_b is None or e_end is None or applied_b is None or not applied_b < cleared_b <= e_end:
                    p.append((FAIL, '%s anchor EFFECT_END but not cleared by its controller during its effect phase' % b['fault_id']))
        if bj:
            p += _confirmation_problems(b, bj, s, cleared_b, b['fault_id'], anchor != '')
    st, detail = _worst(p)
    ck.add('CR-RECOVERY-B', st, detail or '%s RECOVERED, anchor %s, start %s' % (b['fault_id'], anchor, b['recovery'].get('start')))

    # CR-AGGREGATE: all members RECOVERED and the manifest's own decision does not say otherwise
    p = []
    rec = [f['recovery'].get('criterion') if isinstance(f.get('recovery'), dict) else None for f in faults]
    if rec != ['RECOVERED', 'RECOVERED']:
        p.append((FAIL, 'member recoveries %r: the aggregate is not RECOVERED' % rec))
    dec = man.get('decision') if isinstance(man.get('decision'), dict) else None
    if dec is None:
        p.append((INCONCLUSIVE, 'the manifest carries no decision'))
    else:
        if dec.get('recovery_class') not in (None, 'RECOVERED'):
            p.append((FAIL, 'the manifest decision recovery_class is %s' % dec.get('recovery_class')))
        if 'RECOVERY_INVALID' in (dec.get('reasons') if isinstance(dec.get('reasons'), list) else []):
            p.append((FAIL, 'the manifest decision records RECOVERY_INVALID'))
    for d in man.get('diagnostics') if isinstance(man.get('diagnostics'), list) else []:
        for fid, got in _VERIFY.findall(str(d)):
            p.append((FAIL, 'the manifest verification says fault %s recovery %s, want RECOVERED' % (fid, got)))
    st, detail = _worst(p)
    ck.add('CR-AGGREGATE', st, detail or 'aggregate RECOVERED; the manifest decision agrees')
    return _result(ck.items, sealed, binding, ep, summary)


# ---------------------------------------------------------------- governance (inert until the operator adopts the contract)
def adoption_status(store_root):
    """{'adopted', 'path', 'problems'}: the operator's adoption record, fail closed and total. Never written by this module."""
    try:
        return _adoption_status(store_root)
    except Exception as e:   # noqa: BLE001 -- any malformed input is "not adopted", never a crash
        return {'adopted': False, 'path': None, 'problems': ['adoption could not be evaluated: %s: %s' % (type(e).__name__, e)]}


def _adoption_status(store_root):
    path = os.path.join(store_root, ADOPTION_RELPATH) if isinstance(store_root, str) and store_root else None
    out = {'adopted': False, 'path': path, 'problems': []}
    if path is None:
        out['problems'].append('no store: the adoption record cannot be located')
        return out
    # every component under the store is a real directory / regular file: a symlinked approved/ or record is refused
    cur = store_root
    parts = ADOPTION_RELPATH.split('/')
    for i, part in enumerate(parts):
        cur = os.path.join(cur, part)
        try:
            st = os.lstat(cur)
        except OSError:
            out['problems'].append('no operator adoption record %s (the contract is PROPOSED, not adopted)' % ADOPTION_RELPATH)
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
    msha, ssha = module_sha256(), seal_module_sha256()
    scen = doc.get('scenarios')
    approver = doc.get('approver')
    for field, ok in (('schema', doc.get('schema') == want['schema']),
                      ('decision', doc.get('decision') == want['decision']),
                      ('contract_id', doc.get('contract_id') == CONTRACT['contract_id']),
                      ('contract_revision', doc.get('contract_revision') == CONTRACT['contract_revision']),
                      ('contract_sha256', doc.get('contract_sha256') == CONTRACT_SHA256),
                      ('module_sha256', msha is not None and doc.get('module_sha256') == msha),
                      ('seal_module_sha256', ssha is not None and doc.get('seal_module_sha256') == ssha),
                      ('approver_is_human', doc.get('approver_is_human') is True),
                      ('approver', isinstance(approver, str) and bool(approver.strip())),
                      ('adopted_at', _parse(doc.get('adopted_at'))[0] == 'OK'),
                      ('scenarios', isinstance(scen, list) and all(isinstance(x, str) for x in scen) and len(scen) == len(set(scen))
                       and sorted(scen) == sorted(CONTRACT['scenarios']))):
        if not ok:
            out['problems'].append('adoption field %s is %r (required: %s)' % (
                field, doc.get(field), {'contract_sha256': CONTRACT_SHA256, 'module_sha256': msha, 'seal_module_sha256': ssha,
                                        'contract_revision': CONTRACT['contract_revision'],
                                        'scenarios': sorted(CONTRACT['scenarios'])}.get(field, want.get(field, 'present'))))
    out['adopted'] = not out['problems']
    return out


def credit(sealed, binding, store_root):
    """The recovery claim for one v2 compound episode: the evaluator's PASS AND the operator adoption; anything else is no claim.
    Total: never raises."""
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


def _d(x):
    return x if isinstance(x, dict) else {}


def binding_from_record(key, rec, plan_path=None):
    """The expected binding of a lifecycle record (EPISODE.json) of the v2 compound `key`.

    Independent of the manifest: the identity, token and relationship from planner.COMPOUNDS; the ordered members from the
    record's steps (the spec) and planner.FAMILIES; the planned episode id, seed and faults from PLAN.json expected_episode
    (factory_episode.prepare, before any run), with that plan's sha256, which CR-IDENTITY binds to the sealed STAGE-SUMMARY.json
    plan_sha256. NOT independent: nothing; without a readable plan the binding has no planned episode (INCONCLUSIVE).
    Total: malformed input gives a binding CR-BINDING refuses, never an exception."""
    try:
        from .. import planner   # lazy: the evaluator package stays importable on its own
        sid = KEYS.get(key)
        comp = _d(planner.COMPOUNDS.get(key))
        steps = _d(rec).get('steps')
        members = []
        for stp in steps if isinstance(steps, list) else []:
            fam = _d(stp).get('family')
            members.append({'actuator': _d(planner.FAMILIES.get(fam) if isinstance(fam, str) else None).get('actuator'),
                            'service': _d(_d(_d(stp).get('target')).get('selector')).get('name')})
        out = {'scenario_identity': comp.get('id', sid), 'executor_scenario': comp.get('scenario'),
               'relationship': comp.get('relationship'), 'members': members, 'episode_id': None, 'episode_seed': None,
               'plan_sha256': None}
        if isinstance(plan_path, str) and os.path.isfile(plan_path) and not os.path.islink(plan_path):
            with open(plan_path, 'rb') as f:
                raw = f.read()
            exp = _d(_d(json.loads(raw.decode('utf-8'))).get('expected_episode'))
            out.update(episode_id=exp.get('episode_id'), episode_seed=exp.get('episode_seed'), planned_faults=exp.get('faults'),
                       plan_sha256=sealmod.sha256_bytes(raw))
        return out
    except Exception:   # noqa: BLE001
        return {'scenario_identity': None}


def credit_record(key, rec, store_root, stage_dir=None, plan_path=None):
    """credit() for a lifecycle record: its recorded seal (evidence.sealed), optionally re-rooted at stage_dir (the pin binds the
    content, not the location), and the planned episode from plan_path (default: PLAN.json next to the stage). Total."""
    try:
        sealed = _d(_d(_d(rec).get('evidence')).get('sealed'))
        sealed = dict(sealed)
        if stage_dir is not None and sealed:
            sealed['stage_dir'] = stage_dir
        if plan_path is None and isinstance(sealed.get('stage_dir'), str):
            plan_path = os.path.join(os.path.dirname(os.path.abspath(sealed['stage_dir'])), 'PLAN.json')
        return credit(sealed or None, binding_from_record(key, rec, plan_path), store_root)
    except Exception as e:   # noqa: BLE001
        return {'recovery_credited': False, 'reason': 'credit could not be evaluated: %s: %s' % (type(e).__name__, e),
                'evaluation': {'verdict': INCONCLUSIVE, 'checks': []}, 'adoption': {'adopted': False, 'problems': []}}
