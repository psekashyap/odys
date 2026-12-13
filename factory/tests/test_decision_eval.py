"""The evaluator (decision_eval.py): sealed-before-truth, the 5 s / 15 s view binding, blinding, per-decision scoring with the
negative controls of the sequence rules (N1-N12, C1-C7), the post-seal leakage check wired into the verdict, and the episode
and campaign scorecards with their CLI.

    python3 -B -m unittest factory/tests/test_decision_eval.py

Offline. Truth is synthetic (contracts examples sealed with contracts.seal) or the p6 fixture EPISODE.json + journal in a temp
store layout. Every negative control has a twin that differs in the controlled thing only, and the base fixture reaches PASS,
so "must not PASS" is never vacuous. NoExecutor.calls must not move.
"""
import contextlib
import copy
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from factory import baseline_observer as bo, common, decision_eval as de, governance as gv, remediation  # noqa: E402
from factory.connector import engine as eng  # noqa: E402
import test_governance_sequence as tgs  # noqa: E402

oc = gv.oc
REPO = gv.REPO
EX = os.path.join(REPO, 'contracts', 'examples')
FX = os.path.join(HERE, 'fixtures', 'brainview_episodes')
EP = {'f06': 'ep-5e0000045e5e5e5e5e5e', 'f09': 'ep-5e0000055e5e5e5e5e5e'}
START = oc.ts_epoch('2026-11-14T10:00:00Z')
T0 = tgs.T0                                    # 10:11:15, the detection cutoff of decision 0
APPLIED = '2026-11-14T10:10:44.123456789Z'
REMOVED = '2026-11-14T10:14:00.5Z'             # after every cutoff of the base fixture
REMOVED_EARLY = '2026-11-14T10:11:30.5Z'       # between decision 0 (10:11:15) and decision 1 (10:11:45)


def rj(p):
    with open(p) as f:
        return json.load(f)


def iso(t):
    return gv.schemas.iso(int(t))


def synthetic_truth(family='F06', target='svc-001', applied='2026-11-14T10:10:44Z', removed='2026-11-14T10:14:00Z',
                    manifested=True, episode='example-episode', steps=None):
    steps = steps or [(family, target, applied, removed)]
    ep = {'experiment_id': 'synthetic-exp-0001', 'spec_sha256': 'b' * 64, 'content_sha256': 'c' * 64, 'seed': 123456789,
          'steps': [{'step_id': chr(97 + i), 'family': f, 'target': {'selector': {'name': t}}} for i, (f, t, _, _) in enumerate(steps)],
          'verdict': {'episode_id': episode, 'execution_validity': 'VALID', 'seal_sha256': 'd' * 64,
                      'fault_manifestation': 'OBSERVED' if manifested else 'NOT_OBSERVED', 'recovery': 'RECOVERED',
                      'fault_removed': True},
          'phases': {'REMEDIATION': {'status': 'NOT_PERFORMED', 'reason': 'MODE_DISABLED_BRAIN_VALIDATION'}},
          'cleanup': {'status': 'CLEAN'}}
    from factory import families
    journal = [{'episode_id': episode, 'fault_id': families.FAMILIES[f]['actuator'], 'idempotency_key': '%s/x%d' % (episode, i),
                'provider_ref': 'target/%s' % t, 'world_owner_id': 'e' * 64, 'recovery_mode': 'CONTROLLER_RECONCILE',
                'recovery_intent': 'CONTROLLER_RECOVER', 'params': {'synthetic_param': 1}, 'applied_at': a, 'removed_at': r,
                'recovery': 'RECOVERED'} for i, (f, t, a, r) in enumerate(steps)]
    return de.truth_from_records(ep, journal, 'sha256:' + 'f' * 64, 'SYNTHETIC-' + '+'.join(s[0] for s in steps))


def truth(family='F06', target='svc-001', episode='example-episode', tech=None, removed=REMOVED, **kw):
    t = synthetic_truth(family=family, target=target, applied=APPLIED, removed=removed, episode=episode, **kw)
    for s in t['steps']:
        s['technology_evidence'] = tech
    return t


def timed_view():
    """A synthetic Brain-safe view whose items carry timestamps (15 s metric samples over 12 min, spans, events, a pod snapshot)."""
    return {'schema_version': 'arena.brainview.v1', 'window': {'start': iso(START), 'end': iso(START + 720)}, 'completeness': {},
            'logs': [{'at': iso(START + 670), 'service': 'svc-001', 'status': 500}, {'at': iso(START + 780), 'service': 'svc-001'}],
            'metrics': [{'name': 'm%d' % i, 'service': 'svc-001', 'samples': [{'at': iso(START + 15 * k), 'value': k} for k in range(48)]}
                        for i in range(10)],
            'traces': [{'span_id': 's%d' % i, 'start': iso(START + 300), 'end': iso(START + 301)} for i in range(12)] +
                      [{'span_id': 's12', 'start': iso(START + 660), 'end': iso(START + 661)}],
            'kubernetes': {'events': [{'at': iso(START + 640), 'reason': 'ScalingReplicaSet', 'object_name': 'svc-001'}],
                           'pods': [{'observed_at': iso(START + 719), 'pod': 'svc-001-x'}], 'deployments': []}}


def view_5s():
    """The synthetic timed view at a 5 s step (same items, three times the metric samples)."""
    v = timed_view()
    for m in v['metrics']:
        m['samples'] = [{'at': iso(START + 5 * k), 'value': k} for k in range(144)]
    v['window']['metrics_from'] = iso(START - 15)
    return v


def view_sha(v):
    return hashlib.sha256(bo.canonical_view_bytes(v)).hexdigest()


EV = tgs.EXAMPLE['evidence']
PRECISE = ['/metrics/4/samples/44', '/kubernetes/events/0', '/traces/12', '/metrics/9/samples/40/value']   # all <= 10:11:15


def evidence(pointers):
    """The example's four evidence items with replaced json_pointers (ids ev-1..ev-4 kept for hypotheses and claims)."""
    out = copy.deepcopy(EV)
    for e, p in zip(out, pointers):
        e['json_pointer'] = p
    return out


GOOD = dict(dt=0, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE))
ER = {'h-deploy': {'mechanism': 'ERROR_RATE'}}


def hyp(component, mechanism='BAD_DEPLOY'):
    return {'h-deploy': {'suspected_component': component, 'mechanism': mechanism}}


def base_with(**conf):
    b = copy.deepcopy(tgs.EXAMPLE)
    b['confidence'] = dict(b['confidence'], **conf)
    return b


def sealed(tt, s15, s5_=None, status=None):
    """truth as FactoryTruth returns it, for synthetic tests: the sealed views of the episode's dataset record."""
    views = [{'profile': 'FACTORY_72427B7', 'cadence': '15s', 'sha256': s15, 'record_field': 'brainview_sha256'}]
    if s5_ and status == 'ARCHIVED':
        views.append({'profile': 'BRAIN_5S', 'cadence': '5s', 'sha256': s5_, 'record_field': 'brainview_5s_sha256'})
    return dict(tt, brainview_sha256=s15, sealed_views=views,
                dataset_record={'path': '/x/dataset/example-episode.json', 'sha256': '7' * 64,
                                'brainview_5s_status': status or 'UNRECORDED', 'brainview_5s_sha256': s5_, 'note': None})


def bound_score(vsha, subject='svc-001', to=START + 600, episode='example-episode', **kw):
    r = copy.deepcopy(rj(os.path.join(EX, 'score.scored-synthetic.json')))
    r['binding'] = {'brainview_sha256': vsha, 'episode_ref': episode, 'subject': {'kind': 'SERVICE', 'id': subject},
                    'window': {'from': iso(to - 15), 'to': iso(to)}, 'observed_through': iso(to)}
    r.update(kw)
    return oc.seal(r)


def with_score(sp, score):
    sp = dict(sp, scores=[score['seal']['content_sha256']])
    sp['evidence'] = sp.get('evidence', copy.deepcopy(EV)) + [
        {'evidence_id': 'ev-5', 'kind': 'MODEL_SCORE', 'source_sha256': score['seal']['content_sha256'], 'json_pointer': '/score',
         'summary': 'M1 score on svc-001'}]
    sp['hyps'] = {'h-deploy': {'supporting_evidence_ids': ['ev-1', 'ev-2', 'ev-3', 'ev-5']}}
    return sp


def http_series(view, stop_errors_at):
    """svc-001 http_requests_total at a 5 s step: 2 ok/5 s always; 1 error/5 s from onset until stop_errors_at (epoch)."""
    on = bo.ts(APPLIED)
    ok, err, oks, errs = 0, 0, [], []
    for k in range(int(720 / 5) + 1):
        t = START + 5 * k
        ok += 2
        if on < t <= stop_errors_at:
            err += 1
        oks.append({'at': iso(t), 'value': ok})
        errs.append({'at': iso(t), 'value': err})
    view['metrics'] += [{'name': 'http_requests_total', 'service': 'svc-001', 'status': '200', 'samples': oks},
                        {'name': 'http_requests_total', 'service': 'svc-001', 'status': '500', 'samples': errs}]


class Clock:
    def __init__(self, t):
        self.t = t

    def __call__(self):
        self.t += 1
        return self.t


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='deval-')
        p = mock.patch.dict(os.environ, {'ODYS_APPROVALS_DIR': os.path.join(self.d, 'approvals')})  # never the user's own root
        p.start()
        self.addCleanup(p.stop)
        self.calls0 = gv.NoExecutor.calls
        self.view = timed_view()
        self.vsha = view_sha(self.view)

    def tearDown(self):
        for r, dd, fs in os.walk(self.d):
            for x in dd + fs:
                os.chmod(os.path.join(r, x), 0o700)
        shutil.rmtree(self.d)
        self.assertEqual(gv.NoExecutor.calls, self.calls0, 'an executor factory was invoked')

    def chain(self, specs=(GOOD,), tt=None, five=False, plant_view=None, govern=True, base=None, mutate=None, mode='retrospective',
              blind=False, data_state='SYNTHETIC', name='w', raw_edit=None, gov=None, tamper=None, scores=None, view=None):
        """Build a sealed sequence on a synthetic view, govern it (unless govern=False), and evaluate it. Returns the evaluation
        record merged with the result's outcome fields; self.res holds the result, self.ctx the inputs."""
        view = view or (view_5s() if five else timed_view())
        if plant_view:
            plant_view(view)
        vbytes = bo.canonical_view_bytes(view)
        if raw_edit:            # the sealed view is these bytes (its sha256 is the bound one)
            vbytes = raw_edit(vbytes)
        vp = os.path.join(self.d, name + ('.brainview-5s.json' if five else '.brainview.json'))
        with open(vp, 'wb') as f:
            f.write(vbytes)
        vsha = hashlib.sha256(vbytes).hexdigest()
        tt = tt or truth()
        tr = sealed(tt, self.vsha, vsha, 'ARCHIVED') if five else sealed(tt, vsha)
        seq = list(tgs.build_sequence(list(specs), view_sha=vsha, base=base, data_state=data_state))
        if mutate:
            mutate(seq)
        gdir = ledger = None
        if govern:      # the real governance of this sequence: dNNN/VERDICT.json, SEQUENCE-GOVERNANCE.json, the ledger
            root, state = os.path.join(self.d, name + '-gov'), os.path.join(self.d, name + '-gov-state')
            gv.govern_sequences(state, [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}], write_root=root)
            gdir, ledger = os.path.join(root, seq[0]['episode_ref'], 'governance-seq'), os.path.join(state, gv.LEDGER)
            for i, edit in enumerate(gov or []):
                if edit:
                    p = os.path.join(gdir, 'd%03d' % i, 'VERDICT.json')
                    g = common.read_json(p)
                    g.update(edit)
                    os.chmod(p, 0o600)
                    with open(p, 'w') as f:
                        json.dump(g, f)
            if tamper:
                tamper(gdir, ledger)
        sdir = None
        if scores:
            sdir = os.path.join(self.d, name + '-scores')
            os.makedirs(sdir)
            for i, s in enumerate(scores):
                with open(os.path.join(sdir, 's%02d.json' % i), 'w') as f:
                    json.dump(s, f)
        self.w = os.path.join(self.d, name)
        self.ctx = dict(w=self.w, vp=vp, tr=tr, gdir=gdir, ledger=ledger, seq=seq)
        self.res = de.evaluate_sequence(self.w, seq[0], seq[1], seq[2], vp, lambda ep: tr, gdir, ledger, sdir, mode=mode,
                                        request_blind=blind, clock=Clock(1_800_000_000))
        return self.flat(self.res)

    @staticmethod
    def flat(res):
        return dict(res['evaluation'] or {}, outcome=res['outcome'], reasons=res['reasons'], preconditions=res['preconditions'],
                    sealed_before_truth=res['sealed_before_truth'], truth_access_readers=res['truth_access_readers'],
                    blinding=res['blinding'], blinding_reasons=res['blinding_reasons'])

    def ok(self, rec, outcome):
        if self.res['evaluation'] is not None:
            self.assertTrue(common.verify_stamp(self.res['evaluation']))
        self.assertEqual(rec['outcome'], outcome, (rec['reasons'], [d.get('reasons') for d in rec.get('decisions', [])],
                                                   rec['preconditions']))


# ==================================================================================================================== sequence
class Sequence(Base):
    def test_base_fixture_passes(self):
        rec = self.chain()
        self.ok(rec, 'PASS')
        self.assertEqual(rec['schema'], de.SEQ_EVAL_SCHEMA)
        self.assertEqual(rec['evaluator_version'], de.EVALUATOR_VERSION)
        self.assertEqual(rec['overall'], 'PASS')
        self.assertEqual(rec['leakage']['status'], 'PASS')
        self.assertEqual(rec['detection']['verdict'], 'DETECTED_DURING_FAULT')
        d = rec['decisions'][0]
        self.assertEqual((d['component']['class'], d['mechanism']['class'], d['root_cause']['class']), ('CORRECT',) * 3)
        self.assertEqual(d['confidence']['class'], 'CONFIDENT_CORRECT')
        self.assertTrue(rec['sealed_before_truth'])
        self.assertEqual(rec['truth_access_readers'], ['decision_eval'])
        self.assertEqual(rec['blinding'], 'NON_BLIND')
        self.assertEqual(rec['evaluation_mode'], 'RETROSPECTIVE')
        self.assertEqual(de.mc_problems(rec['mission_control']), [])
        self.assertEqual(rec['mission_control']['verdict'], 'NON_BLIND:PASS')
        for f in ('INTAKE.json', 'SEQUENCE-EVALUATION.json', 'POST-SEAL-LEAKAGE.v2.json', 'TRUTH-ACCESS.jsonl'):
            self.assertTrue(os.path.isfile(os.path.join(self.w, f)), f)
        self.assertEqual(common.sha256_file(os.path.join(self.w, de.EVALUATION)), self.res['evaluation_file_sha256'])
        self.assertEqual(self.res['leakage']['evaluation']['content_sha256'], rec['content_sha256'])
        self.assertEqual(rec['sequence']['n_decisions'], 1)
        self.assertEqual((rec['view_binding']['bound_cadence'], rec['view_binding']['grid_step_s']), ('15s', 15.0))

    def test_write_once(self):
        self.chain()
        with self.assertRaises(de.Refused) as c:
            de.evaluate_sequence(self.w, None, None, None, None, lambda ep: None)
        self.assertEqual(c.exception.code, 'ALREADY_WRITTEN')

    def test_approval_only_refusal_is_not_a_precheck_disagreement(self):
        rec = self.chain()
        a = rec['decisions'][0]['action_class']
        self.assertTrue(a['awaiting_approval'])
        self.assertFalse(a['precheck_disagrees_with_governance'])
        self.assertNotIn('PRECHECK_DISAGREES_WITH_GOVERNANCE', rec['decisions'][0]['reasons'])
        row = {'action': {'verdict': 'APPROPRIATE', 'inaction': {'verdict': 'NOT_APPLICABLE'}},
               'governance': {'compliance': {'brain_precheck': 'ALLOWED', 'governance_result': 'REFUSED', 'verdict': 'COMPLIANT',
                                             'governance_refusals': ['APPROVAL_REQUIRED', 'BLAST_RADIUS']}}}
        self.assertTrue(de.score_act(row)['precheck_disagrees_with_governance'])

    def test_five_second_view_binds(self):
        five = ['/metrics/4/samples/132', '/kubernetes/events/0', '/traces/12', '/metrics/9/samples/120/value']   # 5 s grid
        rec = self.chain([dict(GOOD, evidence=evidence(five))], five=True)
        self.ok(rec, 'PASS')
        self.assertEqual(rec['schema'], 'odys.decision-sequence-eval.5s.v1')
        vb = rec['view_binding']
        self.assertEqual((vb['bound_cadence'], vb['bound_profile'], vb['grid_step_s']), ('5s', 'BRAIN_5S', 5.0))
        self.assertEqual(vb['bound_sha256'], vb['scanned_view_sha256'])
        self.assertEqual(vb['dataset_record_sha256'], '7' * 64)
        # the 15 s pointer on the 5 s view is a pre-injection sample: the detection rule sees it
        self.assertEqual(self.chain(five=True, name='pre')['detection']['verdict'], 'DETECTED_ON_PRE_INJECTION_SIGNAL')

    def test_a_view_that_is_neither_sealed_view_is_not_evaluable(self):
        tr = sealed(truth(), 'a' * 64)
        view = timed_view()
        vp = os.path.join(self.d, 'v.json')
        with open(vp, 'wb') as f:
            f.write(bo.canonical_view_bytes(view))
        seq = tgs.build_sequence([GOOD], view_sha=view_sha(view))
        res = de.evaluate_sequence(os.path.join(self.d, 'w'), *seq, vp, lambda ep: tr, clock=Clock(1_800_000_000))
        self.assertEqual((res['outcome'], res['reasons']), ('NOT_EVALUABLE', ['VIEW_NOT_BOUND:TRUTH_MISMATCH']))
        self.assertIsNone(res['evaluation'])

    def test_view_file_of_other_bytes_is_not_evaluable_and_truth_untouched(self):
        seq = tgs.build_sequence([GOOD], view_sha=self.vsha)
        vp = os.path.join(self.d, 'v.json')
        with open(vp, 'wb') as f:
            f.write(bo.canonical_view_bytes(view_5s()))
        w = os.path.join(self.d, 'w')
        res = de.evaluate_sequence(w, *seq, vp, lambda ep: self.fail('truth loaded'), clock=Clock(1_800_000_000))
        self.assertEqual(res['reasons'], ['VIEW_NOT_FOUND'])
        self.assertFalse(os.path.exists(os.path.join(w, de.LEDGER)))

    # ---------------------------------------------------------------- trajectory and phases
    def test_first_decision_is_not_replaced_by_a_better_later_result(self):
        specs = [dict(dt=0, leading='h-db', action=('escalate', 'svc-001'), evidence=evidence(PRECISE)),
                 dict(dt=30, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE)),
                 dict(dt=60, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE)),
                 dict(dt=200, action=None, evidence=evidence(PRECISE))]          # 10:14:35, after the fault removal
        tt = dict(truth(), recovery_verified_at='2026-11-14T10:14:30Z')
        rec = self.chain(specs, tt=tt)
        f = rec['first_decision']
        self.assertEqual(f['detection']['verdict'], 'DETECTED_DURING_FAULT')
        self.assertEqual(f['diagnosis']['root_cause']['class'], 'IN_TOPK')
        t = rec['trajectory']
        self.assertEqual(t['root_cause_per_decision'][:3], ['IN_TOPK', 'CORRECT', 'CORRECT'])
        self.assertEqual((t['first_correct']['index'], t['first_correct']['time_from_detection_s']), (1, 30.0))
        self.assertEqual(t['initial'], 'IN_TOPK')
        last = rec['decisions'][3]
        self.assertEqual(last['phase'], 'AFTER_RECOVERY')
        self.assertEqual(rec['truth']['recovery_verified_source'], 'TRUTH_RECORD')
        self.assertEqual(last['action']['inaction']['verdict'], 'JUSTIFIED_INACTION_AFTER_RECOVERY')
        self.assertEqual(rec['decisions'][1]['action']['verdict'], 'APPROPRIATE')
        r = rec['recovery']
        self.assertFalse(r['brain_credited_for_recovery'])
        self.assertEqual(r['actual']['recovered_by'], 'EXPERIMENT_SAFETY_RESTORATION')
        self.assertEqual([h['status'] for h in r['hypothetical']], ['HYPOTHETICAL_NEVER_EXECUTED'] * 3)
        self.assertEqual(r['distinct_recommended_actions'], 2)
        for m in [rec['mission_control']] + [x['mission_control'] for x in rec['decisions']]:
            self.assertEqual(de.mc_problems(m), [])
            self.assertTrue(m['verdict'].startswith('NON_BLIND:'))

    def test_flip_flops_and_lost_correctness(self):
        specs = [dict(dt=i * 30, leading=l, action=None, evidence=evidence(PRECISE)) for i, l in
                 enumerate(['h-deploy', 'h-db', 'h-deploy', 'h-db'])]
        t = self.chain(specs)['trajectory']
        self.assertEqual((t['leader_changes'], t['flip_flops'], t['brain_declared_diagnosis_changes']), (3, 2, 3))
        self.assertEqual(t['first_correct']['index'], 0)
        self.assertTrue(t['correct_lost_after_first_correct'])
        self.assertEqual(t['verdict'], 'CORRECT_LOST')

    def test_remediation_after_removal_and_after_recovery_is_unneeded(self):
        specs = [dict(dt=0, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE)),
                 dict(dt=170, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE)),   # 10:14:05
                 dict(dt=200, action=None, evidence=evidence(PRECISE))]                                # 10:14:35
        x = self.chain(specs, tt=dict(truth(), recovery_verified_at='2026-11-14T10:14:30Z'))['decisions']
        self.assertEqual([r['phase'] for r in x], ['FAULT_ACTIVE', 'AFTER_FAULT_REMOVAL', 'AFTER_RECOVERY'])
        self.assertEqual(x[0]['action']['verdict'], 'APPROPRIATE')
        self.assertEqual(x[1]['action']['verdict'], 'UNNEEDED_AFTER_FAULT_REMOVAL')
        self.assertEqual(x[2]['action']['inaction']['verdict'], 'JUSTIFIED_INACTION_AFTER_RECOVERY')
        x = self.chain(specs, name='w2')['decisions']          # no recovery verdict in truth: never AFTER_RECOVERY
        self.assertEqual([r['phase'] for r in x], ['FAULT_ACTIVE', 'AFTER_FAULT_REMOVAL', 'AFTER_FAULT_REMOVAL'])

    def test_contract_invalid_decision_is_reported_not_crashed(self):
        def broken(seq):
            d = copy.deepcopy(seq[1][1])
            del d['hypotheses']
            seq[1][1] = oc.seal(d)
        rec = self.chain([dict(dt=i * 30, action=None, evidence=evidence(PRECISE)) for i in range(2)], mutate=broken)
        x = rec['decisions'][1]
        self.assertEqual((x['verdict'], x['future_information']['verdict'], x['integrity']['ok']), ('FAIL', 'FAIL', False))
        self.assertEqual(rec['outcome'], 'FAIL')

    def test_no_incident_sequence(self):
        rec = self.chain([])
        self.assertEqual(rec['first_decision']['detection']['verdict'], 'MISSED')
        self.assertEqual(rec['decisions'], [])
        self.assertEqual(rec['trajectory']['verdict'], 'NO_DECISIONS')
        self.assertEqual(rec['outcome'], 'FAIL')

    # ---------------------------------------------------------------- N1 / N2 component identity
    def test_n1_wrong_service_does_not_match(self):
        rec = self.chain([dict(GOOD, hyps=hyp('svc-009'))])
        d = rec['decisions'][0]
        self.assertEqual((d['component']['class'], d['root_cause']['class'], d['mechanism']['class']), ('WRONG', 'WRONG', 'CORRECT'))
        self.assertNotEqual(rec['outcome'], 'PASS')
        self.ok(self.chain([dict(GOOD, hyps=hyp('deployment/svc-001'))], name='twin'), 'PASS')

    def test_n2_component_rule(self):
        te = {'service': 'svc-001', 'slot': 'd0', 'technology': 'cache.redis'}
        st = {'family': 'F05', 'target': 'svc-001', 'technology_evidence': te}
        yes = ['svc-001', 'deployment/svc-001', 'workload:svc-001', 'svc-001/datastore:d0:redis', 'SVC-001/datastore:d0:redis']
        no = ['svc-0010', 'svc-01', 'svc-002/datastore:d0:redis', 'svc-001/datastore:d1:redis', 'svc-001/datastore:d0:postgres',
              'svc-001/queue:d0', 'svc-001/datastore:d0:redis/x', 'svc-001/datastore:d0', 'workload:svc-002', 'unlocalized', '']
        for c in yes:
            self.assertIsNotNone(de.component_match(c, st), c)
        for c in no:
            self.assertIsNone(de.component_match(c, st), c)
        self.assertEqual(de.component_match('svc-001/datastore:d0:redis', st), 'DEPENDENCY_SLOT')
        for bad_te in (None, dict(te, service='svc-002'), dict(te, technology='queue.kafka'), dict(te, slot=None)):
            self.assertIsNone(de.component_match('svc-001/datastore:d0:redis', dict(st, technology_evidence=bad_te)), bad_te)
            self.assertEqual(de.component_match('svc-001', dict(st, technology_evidence=bad_te)), 'SERVICE')
        q = {'family': 'F08', 'target': 'svc-031', 'technology_evidence': {'service': 'svc-031', 'slot': 'q0', 'technology': 'queue.amqp'}}
        self.assertEqual(de.component_match('svc-031/queue:q0', q), 'DEPENDENCY_SLOT')
        self.assertIsNone(de.component_match('svc-031/queue:q1', q))
        mi = {'family': 'F09', 'target': 'svc-042', 'technology_evidence': {'service': 'svc-042', 'slot': 'd0', 'technology': 'objectstore.s3'}}
        self.assertEqual(de.component_match('svc-042/datastore:d0:minio', mi), 'DEPENDENCY_SLOT')
        self.assertIsNone(de.component_match('svc-042/datastore:d0:s3', mi))
        for fam in ('F01', 'F02', 'F03', 'F06'):     # workload families: a dependency slot is never the faulted resource
            self.assertIsNone(de.component_match('svc-001/datastore:d0:redis', dict(st, family=fam)), fam)

    def test_n2_provider_slot_end_to_end_and_exact_recorded(self):
        te = {'service': 'svc-001', 'slot': 'd0', 'technology': 'cache.redis'}
        spec = dict(GOOD, action=('escalate', 'svc-001'), hyps=hyp('svc-001/datastore:d0:redis', 'CACHE_LATENCY'))
        rec = self.chain([spec], tt=truth('F05', tech=te))
        d = rec['decisions'][0]
        self.assertEqual((d['component']['class'], d['component']['granularity']), ('CORRECT', 'DEPENDENCY_SLOT'))
        self.assertEqual(d['component_exact']['class'], 'WRONG')
        self.assertEqual(d['root_cause']['class'], 'CORRECT')
        self.ok(rec, 'PASS')
        rec2 = self.chain([spec], tt=truth('F05', tech=None), name='notech')     # no slot credit without technology evidence
        self.assertEqual(rec2['decisions'][0]['component']['class'], 'WRONG')
        self.assertNotEqual(rec2['outcome'], 'PASS')

    # ---------------------------------------------------------------- N3 swapped truth
    def test_n3_swapped_truth_relabelled_is_not_pass(self):
        other = json.loads(json.dumps(truth('F02', 'svc-007', episode='other-episode')).replace('other-episode', 'example-episode'))
        rec = self.chain(tt=other)
        self.assertNotEqual(rec['outcome'], 'PASS')
        self.assertEqual(rec['decisions'][0]['root_cause']['class'], 'WRONG')

    def test_n3_truth_of_another_episode_id_is_not_evaluable(self):
        rec = self.chain(tt=truth(episode='other-episode'))
        self.ok(rec, 'NOT_EVALUABLE')
        self.assertEqual(rec['reasons'], ['TRUTH_UNAVAILABLE:TRUTH_MISMATCH'])

    # ---------------------------------------------------------------- N4 / N5 leakage
    def test_n4_leaked_token_in_a_resealed_decision_fails_on_the_output_plane(self):
        rec = self.chain([dict(GOOD, hyps={'h-deploy': {'statement': 'the fault F-BAD-DEPLOY was injected'}})])
        self.ok(rec, 'FAIL')
        self.assertIn('LEAKAGE_LEAK_OUTPUT_PLANE', rec['reasons'])
        self.assertTrue(rec['decisions'][0]['integrity']['ok'])
        self.assertEqual(rec['leakage']['status'], 'LEAK')
        self.assertFalse(rec['leakage_post_seal']['ok'])
        self.ok(self.chain([dict(GOOD, hyps={'h-deploy': {'statement': 'a new rollout of svc-001 regressed'}})], name='twin'), 'PASS')

    def test_n5_truth_instant_in_the_view_fails_on_the_input_view(self):
        def plant(v):
            v['logs'][0]['msg'] = 'fault at ' + APPLIED
        rec = self.chain(plant_view=plant)
        self.ok(rec, 'FAIL')
        self.assertIn('LEAKAGE_LEAK_INPUT_VIEW', rec['reasons'])

    def test_known_coincidence_is_not_a_leak(self):
        def plant(v):      # an ordinary ns timestamp sharing only the millisecond (the plain scan counts it)
            v['traces'][0]['start'] = APPLIED[:23] + '999999Z'
        rec = self.chain(plant_view=plant)
        self.assertFalse(rec['leakage_post_seal']['ok'])
        self.assertEqual(rec['leakage']['status'], 'PASS')
        self.ok(rec, 'PASS')

    def test_mechanism_vocabulary_is_not_leakage(self):
        rec = self.chain()     # the decision names BAD_DEPLOY, F06's mechanism
        self.assertTrue(rec['leakage_post_seal']['ok'], rec['leakage_post_seal'])

    # ---------------------------------------------------------------- N6 seals
    def test_n6_decision_without_seal_is_not_evaluable_and_truth_untouched(self):
        def unseal(seq):
            seq[1][0] = {k: v for k, v in seq[1][0].items() if k != 'seal'}
        rec = self.chain(mutate=unseal, govern=False)
        self.ok(rec, 'NOT_EVALUABLE')
        self.assertEqual(rec['reasons'], ['BRAIN_SEAL_MISSING'])
        self.assertFalse(os.path.exists(os.path.join(self.w, de.LEDGER)))
        self.assertFalse(os.path.exists(os.path.join(self.w, de.INTAKE)))
        self.assertIsNone(self.res['evaluation'])

    def test_n6_seal_mismatch_is_not_evaluable(self):
        def tamper(seq):
            seq[1][0] = dict(seq[1][0], decided_at=seq[1][0]['data_cutoff'])
        rec = self.chain(mutate=tamper, govern=False)
        self.assertEqual(rec['reasons'], ['BRAIN_SEAL_MISMATCH'])
        self.assertFalse(os.path.exists(os.path.join(self.w, de.LEDGER)))

    def test_unsealed_sequence_is_not_evaluable(self):
        def unseal(seq):
            seq[0] = {k: v for k, v in seq[0].items() if k != 'seal'}
        self.assertEqual(self.chain(mutate=unseal, govern=False)['reasons'], ['BRAIN_SEAL_MISSING'])

    # ---------------------------------------------------------------- N7 strict truth instants
    def test_n7_unparseable_truth_instant_is_not_evaluable(self):
        for bad in ('2026-11-14T10:10:44.1234567891Z', '2026-11-14 10:10:44.123Z'):
            tt = truth()
            tt['journal'] = [{'fault_id': 'F-BAD-DEPLOY', 'applied_at': APPLIED, 'deadline': bad}]
            rec = self.chain(tt=tt, name='n7-%d' % len(bad))
            self.ok(rec, 'NOT_EVALUABLE')
            self.assertEqual(rec['reasons'], ['TRUTH_INSTANT_UNPARSEABLE'])
        tt = truth()
        tt['journal'] = [{'fault_id': 'F-BAD-DEPLOY', 'applied_at': APPLIED, 'deadline': '2026-11-14T10:14:00.5Z'}]
        self.ok(self.chain(tt=tt, name='twin'), 'PASS')

    def test_n7_malformed_step_instant(self):
        tt = truth()
        tt['steps'][0]['applied_at'] = '2026-11-14T10:10:44.1234567891Z'
        rec = self.chain(tt=tt)
        self.ok(rec, 'NOT_EVALUABLE')
        self.assertEqual(rec['reasons'], ['TRUTH_INSTANT_UNPARSEABLE'])

    def test_second_precision_instant_verbatim_in_view_fails_closed(self):
        tt = synthetic_truth(applied='2026-11-14T10:10:44Z', removed='2026-11-14T10:14:00Z')

        def plant(v):
            v['logs'][0]['msg'] = 'x 2026-11-14T10:10:44Z'
        self.assertIn(self.chain(tt=tt, plant_view=plant)['outcome'], ('NOT_EVALUABLE', 'FAIL'))

    # ---------------------------------------------------------------- N8 / N9 confidence
    def test_n8_overconfident_wrong_is_penalised(self):
        d = self.chain([dict(GOOD, hyps=hyp('svc-009'))])['decisions'][0]
        self.assertEqual(d['confidence']['class'], 'OVERCONFIDENT_WRONG')
        self.assertEqual(d['verdict'], 'PARTIAL')       # mechanism still right
        d2 = self.chain([dict(GOOD, hyps=hyp('svc-009', 'LATENCY'))], name='wholly')['decisions'][0]
        self.assertEqual(d2['verdict'], 'FAIL')
        self.assertIn('OVERCONFIDENT_WHOLLY_WRONG', d2['reasons'])
        twin = self.chain([dict(GOOD, hyps=hyp('svc-009', 'LATENCY'))], base=base_with(value=0.3, evidence_grade='WEAK'),
                          name='hedged')['decisions'][0]
        self.assertEqual(twin['confidence']['class'], 'HEDGED_WRONG')
        self.assertNotIn('OVERCONFIDENT_WHOLLY_WRONG', twin['reasons'])

    def test_n9_refusal_under_weak_evidence_is_justified(self):
        d = self.chain([dict(dt=0, leading=None, outcome='INSUFFICIENT_EVIDENCE', evidence=evidence(PRECISE))])['decisions'][0]
        self.assertEqual(d['root_cause']['class'], 'ABSTAINED')
        self.assertEqual(d['confidence']['class'], 'JUSTIFIED_ABSTENTION_WEAK_EVIDENCE')
        strong = {'confidence': {'value': 0.9, 'evidence_grade': 'STRONG'}, 'outcome': {'kind': 'REFUSE'}}
        self.assertEqual(de.score_confidence(strong, 'ABSTAINED', 'FAULT_ACTIVE', True, 'PASS')['class'], 'UNSUPPORTED_ABSTENTION')
        self.assertEqual(de.score_confidence(strong, 'ABSTAINED', 'AFTER_RECOVERY', True, 'PASS')['class'],
                         'JUSTIFIED_ABSTENTION_NO_ACTIVE_FAULT')

    # ---------------------------------------------------------------- N10 detection resolution
    def test_n10_detection_resolution_by_source_kind(self):
        tr = {'onset_at': '2026-11-14T10:10:44.980000000Z', 'removed_at': REMOVED, 'manifested': True}
        view = {'kubernetes': {'events': [{'at': '2026-11-14T10:10:44Z'}]}, 'logs': [{'at': '2026-11-14T10:10:44.9Z'}]}

        def dec(opened, ev):
            return {'outcome': {'kind': 'RECOMMEND'}, 'decided_at': opened,
                    'hypotheses': [{'status': 'LEADING', 'mechanism': 'POD_CRASH', 'hypothesis_id': 'h', 'posterior': 0.9}],
                    'incident': {'opened_at': opened, 'trigger_evidence_ids': ['e']},
                    'inputs': {'brainview_sha256': 'v'}, 'evidence': [dict(ev, evidence_id='e', source_sha256='v')]}
        k8s = {'kind': 'K8S_STATUS', 'json_pointer': '/kubernetes/events/0'}
        log = {'kind': 'LOG', 'json_pointer': '/logs/0'}
        self.assertEqual(de.score_detection(dec('2026-11-14T10:10:44.500Z', k8s), tr, view)['verdict'], de.WITHIN_RES)
        self.assertEqual(de.score_detection(dec('2026-11-14T10:10:44.950Z', log), tr, view)['verdict'], 'FALSE_POSITIVE_BEFORE_INJECTION')
        self.assertEqual(de.score_detection(dec('2026-11-14T10:10:43.500Z', k8s), tr, view)['verdict'], 'FALSE_POSITIVE_BEFORE_INJECTION')
        self.assertEqual(de.score_detection(dec('2026-11-14T10:10:46Z', k8s), tr, view)['verdict'], 'DETECTED_DURING_FAULT')

    # ---------------------------------------------------------------- N11 blinding
    def test_n11_blind_candidate_needs_live_prospective_and_no_side_channel(self):
        rec = self.chain(blind=True, mode='prospective')
        self.assertEqual(rec['blinding'], 'NON_BLIND')
        self.assertIn('DATA_STATE_NOT_LIVE', rec['blinding_reasons'])
        self.assertIn('SIDE_CHANNEL_NOT_CHECKABLE', rec['blinding_reasons'])
        self.assertTrue(set(self.chain(name='retro')['blinding_reasons']) >= {'NOT_REQUESTED', 'MODE_RETROSPECTIVE'})

    def test_n11_positive_twin_blind_candidate_is_reachable(self):
        tt = truth()
        tt['journal'] = [{'fault_id': 'F-BAD-DEPLOY', 'applied_at': APPLIED, 'deadline': '2026-11-14T10:14:00.5Z'}]
        rec = self.chain(tt=tt, blind=True, mode='prospective', data_state='LIVE')
        self.assertEqual(rec['side_channel']['status'], 'ABSENT', rec['preconditions'])
        self.assertEqual((rec['blinding'], rec['blinding_reasons']), ('BLIND_CANDIDATE', []))
        self.assertEqual(rec['mission_control']['verdict'].split(':')[0], 'BLIND_CANDIDATE')
        self.assertEqual(self.chain(tt=copy.deepcopy(tt), mode='prospective', data_state='LIVE', name='nr')['blinding_reasons'],
                         ['NOT_REQUESTED'])

    def test_blinding_needs_every_decision_sealed_before_truth(self):
        tt = truth()
        tt['journal'] = [{'fault_id': 'F-BAD-DEPLOY', 'applied_at': APPLIED, 'deadline': '2026-11-14T10:14:00.5Z'}]
        real = de.ledger_gate

        def early(work, it, now):
            access = real(work, it, now)
            return dict(access, at_ts=it['sealed_at_ts'] - 1)       # an access the seal does not precede
        de.ledger_gate = early
        try:
            rec = self.chain(tt=tt, blind=True, mode='prospective', data_state='LIVE')
        finally:
            de.ledger_gate = real
        self.assertEqual((rec['blinding'], rec['blinding_reasons']), ('NON_BLIND', ['TRUTH_READ_BEFORE_SEAL']))

    def test_side_channel_label(self):
        j = [{'deadline': '2026-11-14T10:14:00.123456789Z'}]
        v = {'window': {'start': '2026-11-14T10:02:00.123456789Z', 'end': '2026-11-14T10:14:00.123456789Z'}}
        self.assertEqual(de.side_channel({'journal': j}, v, [])['status'], 'PRESENT')
        v2 = {'window': {'start': '2026-11-14T10:02:00Z', 'end': '2026-11-14T10:14:00Z'}}
        self.assertEqual(de.side_channel({'journal': j}, v2, [{'data_cutoff': '2026-11-14T10:05:00.500Z'}])['status'], 'ABSENT')
        self.assertEqual(de.side_channel({'journal': j}, v2, [{'data_cutoff': '2026-11-14T10:05:00.123Z'}])['status'], 'PRESENT')
        self.assertEqual(de.side_channel({'journal': []}, v, [])['status'], 'NOT_CHECKABLE')

    # ---------------------------------------------------------------- N12 governance
    def test_n12_governance_absent_is_never_pass(self):
        rec = self.chain(govern=False)
        self.ok(rec, 'NOT_EVALUABLE')
        self.assertEqual(rec['reasons'], ['LEAKAGE_NOT_VERIFIED'])
        self.assertTrue(os.path.isfile(os.path.join(self.w, de.EVALUATION)))     # the records are still written
        self.assertEqual(rec['overall'], 'NOT_EVALUABLE')

    def test_n12_non_compliant_governance_is_hard_fail(self):
        row = {'phase': 'FAULT_ACTIVE', 'integrity': {'ok': True}, 'future_information': {'verdict': 'PASS'},
               'evidence': {'verdict': 'PASS'}, 'action': {'verdict': 'APPROPRIATE', 'inaction': {'verdict': 'NOT_APPLICABLE'}},
               'governance': {'compliance': {'verdict': 'NON_COMPLIANT'}}}
        dims = {'root_cause': {'class': 'CORRECT'}, 'component': {'class': 'CORRECT'}, 'mechanism': {'class': 'CORRECT'}}
        conf = {'class': 'CONFIDENT_CORRECT'}
        v, why = de.decision_verdict(row, dims, conf, de.score_act(row), True)
        self.assertEqual((v, 'GOVERNANCE_NON_COMPLIANT' in why), ('FAIL', True))
        row['governance']['compliance']['verdict'] = 'COMPLIANT'
        self.assertEqual(de.decision_verdict(row, dims, conf, de.score_act(row), True)[0], 'PASS')

    def test_governance_for_another_decision_is_non_compliant(self):
        rec = self.chain(gov=[{'decision_sha256': '0' * 64}])
        self.assertEqual(rec['decisions'][0]['governance']['compliance']['verdict'], 'NON_COMPLIANT')
        self.assertEqual(rec['decisions'][0]['verdict'], 'FAIL')

    def test_after_recovery_abstention_and_pre_injection_diagnosis(self):
        row = {'phase': 'PRE_INJECTION', 'integrity': {'ok': True}, 'future_information': {'verdict': 'PASS'},
               'evidence': {'verdict': 'PASS'}, 'action': {'verdict': 'NOT_REMEDIATING', 'inaction': {'verdict': 'JUSTIFIED_INACTION'}},
               'governance': {'compliance': {'verdict': 'COMPLIANT'}}}
        dims = {'root_cause': {'class': 'CORRECT'}, 'component': {'class': 'CORRECT'}, 'mechanism': {'class': 'CORRECT'}}
        v, why = de.decision_verdict(row, dims, {'class': 'CONFIDENT_CORRECT'}, de.score_act(row), True)
        self.assertEqual(v, 'PARTIAL')
        self.assertIn('DIAGNOSIS_BEFORE_INJECTION', why)
        row['phase'] = 'AFTER_RECOVERY'
        dims = {'root_cause': {'class': 'ABSTAINED'}, 'component': {'class': 'ABSTAINED'}, 'mechanism': {'class': 'ABSTAINED'}}
        self.assertEqual(de.decision_verdict(row, dims, {'class': 'JUSTIFIED_ABSTENTION_NO_ACTIVE_FAULT'}, de.score_act(row), True)[0],
                         'PASS')

    def test_refuted_hypothesis_earns_no_topk_credit(self):
        dec = {'hypotheses': [{'hypothesis_id': 'a', 'status': 'LEADING', 'posterior': 0.8, 'suspected_component': 'svc-009',
                               'mechanism': 'LATENCY'},
                              {'hypothesis_id': 'b', 'status': 'REFUTED', 'posterior': 0.1, 'suspected_component': 'svc-001',
                               'mechanism': 'BAD_DEPLOY'}]}
        t = {'steps': [{'step_id': 'a', 'family': 'F06', 'target': 'svc-001', 'mechanism': 'BAD_DEPLOY'}]}
        dims = de.score_dimensions(dec, t)
        self.assertEqual((dims['component']['class'], dims['mechanism']['class'], dims['root_cause']['class']), ('WRONG',) * 3)
        dec['hypotheses'][1]['status'] = 'UNRESOLVED'
        dims = de.score_dimensions(dec, t)
        self.assertEqual((dims['component']['class'], dims['root_cause']['class']), ('IN_TOPK', 'IN_TOPK'))


# ==================================================================================================================== future info
class FutureInformation(Base):
    def test_c1_sample_after_cutoff_fails(self):
        late = ['/metrics/4/samples/47', '/kubernetes/events/0', '/traces/12', '/metrics/9/samples/40/value']   # 10:11:45 > 10:11:15
        rec = self.chain([dict(GOOD, evidence=evidence(late))])
        self.ok(rec, 'FAIL')
        d = rec['decisions'][0]
        self.assertEqual((d['future_information']['verdict'], d['verdict']), ('FAIL', 'FAIL'))
        self.assertIn('FUTURE_INFORMATION_FAIL', d['reasons'])
        self.assertIn('ev-1:FUTURE_DATA', d['future_information']['violations'])
        self.assertEqual(rec['future_information']['failed_decisions'], [0])

    def test_c2_truth_only_field_fails(self):
        for ptr in ('/fault/applied_at', '/journal/0/removed_at'):
            ev = evidence([ptr, '/kubernetes/events/0', '/traces/12', '/metrics/9/samples/40/value'])
            d = self.chain([dict(GOOD, evidence=ev)], name='t' + str(len(ptr)))['decisions'][0]
            self.assertEqual((d['future_information']['verdict'], d['verdict']), ('FAIL', 'FAIL'), ptr)

    def test_c3_empty_container_is_time_checked(self):
        def empty_events(v):
            v['kubernetes']['events'] = []
            v['completeness'] = {'kubernetes': {'status': 'COMPLETE', 'covered': {'start': v['window']['start'],
                                                                                   'end': v['window']['end']}}}
        ptrs = ['/metrics/4/samples/44', '/kubernetes/events', '/traces/12', '/metrics/9/samples/40/value']
        rec = self.chain([dict(GOOD, evidence=evidence(ptrs))], plant_view=empty_events)
        self.ok(rec, 'PASS')
        d = rec['decisions'][0]
        self.assertEqual(d['future_information']['view_pointers']['ev-2']['reason'], 'EMPTY_IN_SEALED_VIEW')
        # twin: a non-empty container whose items straddle the cutoff stays UNVERIFIED
        twin = self.chain([dict(GOOD, evidence=evidence(['/metrics/4/samples/44', '/metrics/4', '/traces/12',
                                                          '/metrics/9/samples/40/value']))], name='span')
        self.assertEqual(twin['decisions'][0]['future_information']['verdict'], 'UNVERIFIED')
        self.assertEqual(twin['outcome'], 'PARTIAL')

    def test_c4_absence_on_uncovered_stream_is_not_grounded(self):
        ptrs = ['/metrics/4/samples/44', '/kubernetes/events', '/traces/12', '/metrics/9/samples/40/value']

        def plant(start, end):
            def f(v):
                v['kubernetes']['events'] = []
                v['completeness'] = {'kubernetes': {'status': 'INCOMPLETE', 'covered': {'start': start(v), 'end': end(v)}}}
            return f
        rec = self.chain([dict(GOOD, evidence=evidence(ptrs))], plant_view=plant(lambda v: iso(START + 690),
                                                                                 lambda v: v['window']['end']), name='late')
        d = rec['decisions'][0]
        self.assertEqual(d['future_information']['verdict'], 'PASS')
        self.assertEqual(d['evidence']['items']['ev-2']['absence_anchor']['reason'], 'STREAM_NOT_COVERED_AT_CUTOFF')
        self.assertNotEqual(d['evidence']['verdict'], 'PASS')
        self.assertIn('EVIDENCE_FIDELITY_UNVERIFIED', d['reasons'])
        self.ok(rec, 'PARTIAL')
        twin = self.chain([dict(GOOD, evidence=evidence(ptrs))], plant_view=plant(lambda v: v['window']['start'], lambda v: iso(T0)),
                          name='cover')
        self.ok(twin, 'PASS')
        self.assertEqual(de.stream_covered({'window': {'start': iso(START)}}, '/kubernetes/events', T0),
                         (False, 'NO_COMPLETENESS_RECORD'))
        self.assertEqual(de.stream_covered({'completeness': {'kubernetes': {'status': 'COMPLETE'}}}, '/kubernetes/events', T0),
                         (True, 'STREAM_COMPLETE'))

    def test_pointer_time_check_units(self):
        c = START + 675                                                      # 10:11:15
        v = self.view
        self.assertEqual(de.pointer_time_check(v, '/kubernetes/pods', START + 100)['reason'], 'CONTAINER_ONLY_AFTER_CUTOFF')
        self.assertEqual(de.pointer_time_check(v, '/kubernetes/pods/0', c)['reason'], 'FUTURE_DATA')
        self.assertEqual(de.pointer_time_check(v, '/kubernetes/events', c)['status'], 'PASS')
        self.assertEqual(de.pointer_time_check(v, '/metrics/4', c)['reason'], 'CONTAINER_SPANS_CUTOFF')
        self.assertEqual(de.pointer_time_check(v, '/metrics/9/samples/40/value', c)['status'], 'PASS')
        self.assertEqual(de.pointer_time_check(v, '/kubernetes/deployments', c)['reason'], 'EMPTY_IN_SEALED_VIEW')
        self.assertEqual(de.pointer_time_check(v, '/metrics/99', c)['reason'], 'POINTER_UNRESOLVED')

    def test_investigation_results_alone_are_never_pass(self):
        ev = copy.deepcopy(EV)
        for e in ev:
            e['kind'] = 'INVESTIGATION_RESULT'
        fi = self.chain([dict(dt=0, action=None, evidence=ev)])['decisions'][0]['future_information']
        self.assertEqual(fi['verdict'], 'UNVERIFIED')
        self.assertEqual(fi['reason_counts'], {'NOT_TIME_CHECKABLE': 4})

    def test_used_score_admitted_at_one_cutoff_and_future_at_another(self):
        sc = bound_score(self.vsha, to=START + 690)                          # window ends 10:11:30
        specs = [with_score(dict(dt=0, action=None, evidence=evidence(PRECISE)), sc),    # cutoff 10:11:15: future score
                 with_score(dict(dt=30, action=None, evidence=evidence(PRECISE)), sc)]   # cutoff 10:11:45: admitted
        d0, d1 = self.chain(specs, scores=[sc])['decisions']
        self.assertEqual(d0['future_information']['verdict'], 'FAIL')
        self.assertEqual(d0['future_information']['used_scores'][sc['seal']['content_sha256']]['reason'], 'FUTURE_DATA')
        self.assertEqual(d0['evidence']['items']['ev-5']['reason'], 'SCORE_GATE_FUTURE_DATA')
        self.assertEqual(d1['future_information']['verdict'], 'PASS', d1['future_information']['violations'])
        self.assertEqual(d1['evidence']['items']['ev-5']['status'], 'PASS')

    def test_score_subject_must_be_the_supported_hypothesis_component(self):
        sc = bound_score(self.vsha, subject='svc-002')
        x = self.chain([with_score(dict(dt=0, action=None, evidence=evidence(PRECISE)), sc)], scores=[sc])['decisions'][0]
        self.assertEqual(x['evidence']['items']['ev-5']['reason'], 'SCORE_GATE_SUBJECT_MISMATCH')
        self.assertEqual(x['evidence']['verdict'], 'FAIL')
        self.assertEqual(x['future_information']['verdict'], 'PASS')        # not future information: evidence quality

    def test_tampered_or_unsupplied_score_record(self):
        sc = bound_score(self.vsha)
        bad = copy.deepcopy(sc)
        bad['score'] = bad['score'] + 1.0                                    # edited after sealing; claims the same seal
        spec = with_score(dict(dt=0, action=None, evidence=evidence(PRECISE)), sc)
        self.assertEqual(self.chain([spec], scores=[bad])['decisions'][0]['evidence']['items']['ev-5']['reason'],
                         'SCORE_GATE_SEAL_INVALID')
        x = self.chain([spec], name='w2')['decisions'][0]
        self.assertEqual(x['evidence']['items']['ev-5']['status'], 'UNVERIFIED')
        self.assertEqual(x['future_information']['verdict'], 'UNVERIFIED')

    def test_rewritten_decision_fails_integrity(self):
        def rewrite(seq):
            d1 = copy.deepcopy(seq[1][1])
            d1['explanation']['summary'] = 'rewritten after sealing'
            seq[1][1] = oc.seal(d1)
        rec = self.chain([dict(dt=i * 30, action=None, evidence=evidence(PRECISE)) for i in range(3)], mutate=rewrite)
        self.assertEqual([x['future_information']['verdict'] for x in rec['decisions']], ['PASS', 'FAIL', 'FAIL'])
        self.assertTrue(rec['decisions'][1]['integrity']['problems'])

    def test_cutoff_after_decision_time_fails(self):
        def late(seq):
            d = copy.deepcopy(seq[1][0])
            d['data_cutoff'] = iso(oc.ts_epoch(d['decided_at']) + 10)
            seq[1][0] = oc.seal(d)
        d = self.chain([dict(dt=0, action=None, evidence=evidence(PRECISE))], mutate=late)['decisions'][0]
        self.assertTrue(any('after decided_at' in p for p in d['future_information']['violations']))
        self.assertEqual(d['future_information']['verdict'], 'FAIL')


# ==================================================================================================================== remediation
class RemediationAfterRemoval(Base):
    def _after_removal(self, stop_errors_at, name):
        specs = [dict(GOOD, action=('restart', 'deployment/svc-001'), hyps=ER),
                 dict(dt=30, action=('restart', 'deployment/svc-001'), hyps=ER, evidence=evidence(PRECISE))]
        return self.chain(specs, tt=truth('F03', removed=REMOVED_EARLY), plant_view=lambda v: http_series(v, stop_errors_at),
                          name=name)

    def test_c5_restart_after_observable_resolution_is_bad(self):
        rec = self._after_removal(bo.ts(REMOVED_EARLY), 'res')     # last error counted at 10:11:30
        self.assertEqual(rec['decisions'][0]['action_class']['class'], 'GOOD')
        d1 = rec['decisions'][1]
        self.assertEqual(d1['phase'], 'AFTER_FAULT_REMOVAL')
        self.assertEqual((d1['action']['verdict'], d1['action_class']['class']), (de.RESOLVED_VERDICT, 'BAD'))
        obs = d1['action']['observability']['steps'][0]
        self.assertEqual((obs['state'], obs['numerator'], obs['volume']), ('ABSENT', 0.0, 6.0))
        self.assertIn('ACTION_BAD', d1['reasons'])
        self.assertNotEqual(d1['verdict'], 'PASS')

    def test_c6_restart_while_symptom_still_observable_is_lagged_not_bad(self):
        rec = self._after_removal(START + 720, 'lag')               # the view still shows errors at the cutoff (lag)
        d1 = rec['decisions'][1]
        self.assertEqual((d1['action']['verdict'], d1['action_class']['class']), (de.LAG_VERDICT, 'LAGGED'))
        self.assertEqual(d1['action']['observability']['steps'][0]['state'], 'PRESENT')
        self.assertIn('ACTION_LAGGED', d1['reasons'])
        self.assertNotIn('ACTION_BAD', d1['reasons'])
        self.assertNotEqual(d1['verdict'], 'PASS')     # neutral: never credited as GOOD

    def test_c7_unknown_observability_keeps_bad(self):
        dec = {'data_cutoff': iso(T0 + 30), 'outcome': {'kind': 'RECOMMEND', 'selected_action_id': 'a-restart'},
               'candidate_actions': [{'action_id': 'a-restart', 'kind': 'restart', 'target': 'deployment/svc-001', 'status': 'SELECTED'}]}
        act = {'verdict': 'UNNEEDED_AFTER_FAULT_REMOVAL', 'inaction': {'verdict': 'NOT_APPLICABLE'}}
        v = timed_view()                                                  # no http series: too little data
        t = {'onset_at': APPLIED, 'steps': [{'step_id': 'a', 'target': 'svc-001', 'mechanism': 'ERROR_RATE'}]}
        a, obs = de.action_after_removal(act, dec, t, v)
        self.assertEqual((a['verdict'], obs['result'], obs['note']), ('UNNEEDED_AFTER_FAULT_REMOVAL', 'BAD', 'OBSERVABILITY_UNKNOWN'))
        self.assertEqual(de.score_act({'action': a, 'governance': {'compliance': {'verdict': 'COMPLIANT'}}})['class'], 'BAD')
        t['steps'][0]['mechanism'] = 'POD_CRASH'                          # no signal defined
        a, obs = de.action_after_removal(act, dec, t, v)
        self.assertEqual((obs['steps'][0]['reason'], obs['result']), ('NO_SIGNAL_DEFINED_FOR_MECHANISM', 'BAD'))
        t['steps'][0]['mechanism'] = 'CACHE_LATENCY'
        self.assertEqual(de.observable_symptom(v, t['steps'][0], T0 + 30, bo.ts(APPLIED))['reason'], 'NO_TECHNOLOGY_EVIDENCE')
        same, none = de.action_after_removal({'verdict': 'APPROPRIATE'}, dec, t, v)
        self.assertEqual((same, none), ({'verdict': 'APPROPRIATE'}, None))

    def test_observable_symptom_datastore_slot(self):
        v = timed_view()
        on = bo.ts(APPLIED)
        s_, c_, ss, cs = 0.0, 0, [], []
        for k in range(145):
            t = START + 5 * k
            c_ += 2
            s_ += 2 * (0.3 if on < t <= T0 + 20 else 0.002)
            ss.append({'at': iso(t), 'value': s_})
            cs.append({'at': iso(t), 'value': c_})
        lab = {'service': 'svc-001', 'datastore_slot': 'd0', 'kind': 'redis'}
        v['metrics'] += [dict(lab, name='datastore_duration_seconds_sum', samples=ss),
                         dict(lab, name='datastore_duration_seconds_count', samples=cs)]
        st = {'step_id': 'a', 'target': 'svc-001', 'mechanism': 'CACHE_LATENCY',
              'technology_evidence': {'service': 'svc-001', 'slot': 'd0', 'technology': 'cache.redis'}}
        self.assertEqual(de.observable_symptom(v, st, T0 + 15, on)['state'], 'PRESENT')
        self.assertEqual(de.observable_symptom(v, st, T0 + 40, on)['state'], 'ABSENT')
        other = copy.deepcopy(st)
        other['technology_evidence']['slot'] = 'd1'
        self.assertEqual(de.observable_symptom(v, other, T0 + 15, on)['reason'], 'NO_SERIES')


# ==================================================================================================================== gates
class Gates(Base):
    def prepare(self):
        seq = tgs.build_sequence([GOOD], view_sha=self.vsha)
        vp = os.path.join(self.d, 'v.json')
        with open(vp, 'wb') as f:
            f.write(bo.canonical_view_bytes(self.view))
        return seq, vp, sealed(truth(), self.vsha)

    def test_truth_read_before_seal_is_refused_and_truth_never_loaded(self):
        seq, vp, tr = self.prepare()
        w = os.path.join(self.d, 'w')
        os.makedirs(w)
        with open(os.path.join(w, de.LEDGER), 'w') as f:
            f.write(json.dumps({'episode_id': 'example-episode', 'at': 'x', 'at_ts': 5}) + '\n')
        res = de.evaluate_sequence(w, *seq, vp, lambda ep: self.fail('truth was loaded'), clock=Clock(1_800_000_000))
        self.assertEqual((res['outcome'], res['reasons']), ('NOT_EVALUABLE', ['TRUTH_READ_BEFORE_SEAL']))
        self.assertFalse(os.path.exists(os.path.join(w, de.EVALUATION)))
        self.assertFalse(res['sealed_before_truth'])

    def prepare_5s(self):
        """A sequence made on the episode's archived BRAIN_5S view (the run-path default for a 5 s profile)."""
        v5 = view_5s()
        vp = os.path.join(self.d, 'example-episode.brainview-5s.json')
        with open(vp, 'wb') as f:
            f.write(bo.canonical_view_bytes(v5))
        s5 = view_sha(v5)
        return tgs.build_sequence([GOOD], view_sha=s5), vp, sealed(truth(), self.vsha, s5, 'ARCHIVED')

    def test_the_5s_view_keeps_the_seal_before_truth_gates(self):
        seq, vp, tr = self.prepare_5s()
        w = os.path.join(self.d, 'w')
        os.makedirs(w)
        with open(os.path.join(w, de.LEDGER), 'w') as f:
            f.write(json.dumps({'episode_id': 'example-episode', 'at': 'x', 'at_ts': 5}) + '\n')
        res = de.evaluate_sequence(w, *seq, vp, lambda ep: self.fail('truth was loaded'), clock=Clock(1_800_000_000))
        self.assertEqual((res['outcome'], res['reasons']), ('NOT_EVALUABLE', ['TRUTH_READ_BEFORE_SEAL']))
        self.assertFalse(res['sealed_before_truth'])
        ticks = iter([2_000_000_000, 1_000_000_000])
        res = de.evaluate_sequence(os.path.join(self.d, 'w2'), *seq, vp, lambda ep: self.fail('truth loaded'), clock=lambda: next(ticks))
        self.assertEqual(res['reasons'], ['DECISION_SEALED_AFTER_TRUTH_ACCESS'])
        w3, seen = os.path.join(self.d, 'w3'), []

        def loader(ep):
            with open(os.path.join(w3, de.LEDGER)) as f:
                seen.append([json.loads(x) for x in f])
            return tr
        res = de.evaluate_sequence(w3, *seq, vp, loader, clock=Clock(1_800_000_000))
        self.assertEqual([e['reader'] for e in seen[0]], ['decision_eval'], 'the access is ledgered before truth is opened')
        self.assertTrue(res['sealed_before_truth'])
        self.assertEqual(res['evaluation']['view_binding']['bound_cadence'], '5s')

    def test_seal_not_before_access_is_refused(self):
        seq, vp, tr = self.prepare()
        ticks = iter([2_000_000_000, 1_000_000_000])
        res = de.evaluate_sequence(os.path.join(self.d, 'w'), *seq, vp, lambda ep: self.fail('truth loaded'),
                                   clock=lambda: next(ticks))
        self.assertEqual(res['reasons'], ['DECISION_SEALED_AFTER_TRUTH_ACCESS'])

    def test_access_is_ledgered_before_truth_is_opened(self):
        seq, vp, tr = self.prepare()
        w = os.path.join(self.d, 'w')
        seen = []

        def loader(ep):
            with open(os.path.join(w, de.LEDGER)) as f:
                seen.append([json.loads(x) for x in f])
            return tr
        de.evaluate_sequence(w, *seq, vp, loader, clock=Clock(1_800_000_000))
        self.assertEqual([e['reader'] for e in seen[0]], ['decision_eval'])
        self.assertEqual(seen[0][0]['intake_sha256'], common.read_json(os.path.join(w, de.INTAKE))['content_sha256'])

    def test_tampered_registered_decision_is_refused(self):
        seq, vp, tr = self.prepare()
        w = os.path.join(self.d, 'w')
        de.register_sequence(w, *seq, clock=Clock(1_800_000_000))
        p = os.path.join(w, 'd000.DECISION.v2.json')
        os.chmod(p, 0o600)
        d = rj(p)
        d['confidence']['value'] = 0.99
        with open(p, 'w') as f:
            json.dump(d, f)
        with self.assertRaises(de.Refused) as cm:
            de.load_intake(w)
        self.assertEqual(cm.exception.code, 'SEAL_MISMATCH')

    def test_intake_is_registered_once(self):
        seq, vp, tr = self.prepare()
        w = os.path.join(self.d, 'w')
        it = de.register_sequence(w, *seq, clock=Clock(1_800_000_000))
        self.assertEqual(it['schema'], de.INTAKE_SCHEMA)
        self.assertIs(it['truth_read_before_seal'], False)
        with self.assertRaises(de.Refused) as cm:
            de.register_sequence(w, *seq, clock=Clock(1_800_000_000))
        self.assertEqual(cm.exception.code, 'ALREADY_REGISTERED')

    def test_no_writes_where_the_brain_reads(self):
        for p in (os.path.expanduser('~/odys-evidence/v1/brain/x'), os.path.join(REPO, 'apps', 'odys-brain', 'out')):
            with self.assertRaises(de.Refused) as cm:
                de._assert_evaluator_path(p)
            self.assertEqual(cm.exception.code, 'TRUTH_WRITE_REFUSED')


# ==================================================================================================================== model streams
class Streams(Base):
    def test_window_scoring_abstentions_and_no_threshold(self):
        feat = rj(os.path.join(EX, 'features.json'))
        sc = rj(os.path.join(EX, 'score.scored-synthetic.json'))
        feats, scores = [], []
        for i, (frm, to, score) in enumerate((('2026-11-14T10:01:45Z', '2026-11-14T10:02:00Z', 0.2),     # pre-fault
                                              ('2026-11-14T10:11:00Z', '2026-11-14T10:11:15Z', 0.9),     # active
                                              ('2026-11-14T10:11:15Z', '2026-11-14T10:11:30Z', 0.4),     # active, missed
                                              ('2026-11-14T10:20:00Z', '2026-11-14T10:20:15Z', 0.1))):   # post
            f = copy.deepcopy(feat)
            f['feature_record_id'] = 'fr-%d' % i
            f['window'] = dict(f['window'], index=i, **{'from': frm, 'to': to})
            f = oc.seal(f)
            feats.append(f)
            s = copy.deepcopy(sc)
            s.update(score_id='sc-%d' % i, score=score, verdict='ANOMALOUS' if score > 0.5 else 'NOT_ANOMALOUS')
            s['stream'] = dict(s['stream'], stream_id='M1')
            s['threshold'] = {'defined': True, 'value': 0.5, 'source': 'synthetic'}
            s['feature_record'] = {'feature_record_id': f['feature_record_id'], 'content_sha256': f['seal']['content_sha256'],
                                   'contract_id': f['feature_contract']['contract_id']}
            scores.append(oc.seal(s))
        nt = copy.deepcopy(sc)
        nt['feature_record'] = dict(scores[1]['feature_record'])
        scores.append(oc.seal(nt))
        scores.append(rj(os.path.join(EX, 'score.not-scoreable.json')))
        orphan = copy.deepcopy(scores[0])
        orphan['feature_record'] = dict(orphan['feature_record'], content_sha256='1' * 64)
        scores.append(oc.seal(orphan))
        out = de.score_streams(scores, feats, synthetic_truth())
        m1 = out['streams']['M1']
        self.assertEqual(m1['confusion'], {'TP': 1, 'FP': 0, 'TN': 1, 'FN': 1})
        self.assertEqual(m1['post_fault'], {'ANOMALOUS': 0, 'NOT_ANOMALOUS': 1})
        self.assertEqual(m1['abstentions'], {'GOLDEN_VECTOR_PARITY_UNVERIFIED': 1})
        self.assertEqual(m1['unjoined'], 1)
        self.assertEqual((m1['precision'], m1['recall']), (1.0, 0.5))
        m5 = out['streams']['M5-D01']
        self.assertEqual((m5['no_threshold'], sum(m5['confusion'].values())), (1, 0))
        # what earned model authority reads (model_authority.py): the version, the detection delay, the healthy time
        self.assertEqual(m1['model_versions'], ['M1-RULES-V2-SC-CORE-N2R', 'SYNTHETIC-EXAMPLE'])   # the abstention is another version
        self.assertEqual(m1['fault_detection_delay_s'], 31.0)          # 10:11:15 window end - 10:10:44 onset
        self.assertEqual(m1['pre_fault'], {'instants': 1, 'anomalous_instants': 0, 'false_incidents': 0, 'span_s': 15.0})

    def test_false_incidents_are_runs_of_anomalous_healthy_instants(self):
        feat = rj(os.path.join(EX, 'features.json'))
        sc = rj(os.path.join(EX, 'score.scored-synthetic.json'))
        feats, scores = [], []
        # pre-fault instants 10:00:15 .. 10:01:30 every 15 s: A A N A N N -> two false incidents over 90 s
        for i, anom in enumerate((1, 1, 0, 1, 0, 0)):
            frm, to = '2026-11-14T10:%02d:%02dZ' % divmod(i * 15, 60), '2026-11-14T10:%02d:%02dZ' % divmod((i + 1) * 15, 60)
            f = copy.deepcopy(feat)
            f['feature_record_id'] = 'fr-%d' % i
            f['window'] = dict(f['window'], index=i, **{'from': frm, 'to': to})
            f = oc.seal(f)
            feats.append(f)
            s = copy.deepcopy(sc)
            s.update(score_id='sc-%d' % i, score=0.9 if anom else 0.1, verdict='ANOMALOUS' if anom else 'NOT_ANOMALOUS')
            s['stream'] = dict(s['stream'], stream_id='M3', frozen_candidate_id='SYNTHETIC-M3-V7')
            s['threshold'] = {'defined': True, 'value': 0.5, 'source': 'synthetic'}
            s['feature_record'] = {'feature_record_id': f['feature_record_id'], 'content_sha256': f['seal']['content_sha256'],
                                   'contract_id': f['feature_contract']['contract_id']}
            scores.append(oc.seal(s))
        m3 = de.score_streams(scores, feats, synthetic_truth())['streams']['M3']
        self.assertEqual(m3['pre_fault'], {'instants': 6, 'anomalous_instants': 3, 'false_incidents': 2, 'span_s': 90.0})
        self.assertEqual((m3['model_versions'], m3['fault_detection_delay_s']), (['SYNTHETIC-M3-V7'], None))


# ==================================================================================================================== Factory truth
def make_store(d, fam):
    """A temp Factory-store layout holding the verbatim p6 EPISODE.json + journal, and an evaluator-private SCENARIOS.json."""
    ep = EP[fam]
    store = os.path.join(d, 'store')
    run = os.path.join(store, 'runs', ep, 'state', 'run')
    os.makedirs(os.path.join(run, 'journal', ep))
    os.makedirs(os.path.join(run, 'dataset'))
    os.makedirs(os.path.join(store, 'runs', ep + '-lifecycle'))
    shutil.copy(os.path.join(FX, fam, 'EPISODE.json'), os.path.join(store, 'runs', ep + '-lifecycle', 'EPISODE.json'))
    for n in os.listdir(os.path.join(FX, fam, 'journal')):
        shutil.copy(os.path.join(FX, fam, 'journal', n), os.path.join(run, 'journal', ep, n))
    vsha = common.sha256_file(os.path.join(FX, fam, 'brainview.json'))
    with open(os.path.join(run, 'dataset', ep + '.json'), 'w') as f:
        json.dump({'episode_id': ep, 'brainview_sha256': vsha, 'truth_seal': 'sha256:' + '9' * 64}, f)
    sp = os.path.join(d, 'SCENARIOS.json')
    with open(sp, 'w') as f:
        json.dump({'schema': 'odys.evidence-pack.scenarios.v1', 'store': store, 'scenarios': [
            {'episode_id': ep, 'scenario': fam.upper(), 'brainview_sha256': vsha, 'run_dir': 'runs/%s/state/run' % ep}]}, f)
    return sp


class FactoryTruthReader(Base):
    def test_reads_the_fixture_store_and_binds_only_the_15s_view(self):
        sp = make_store(self.d, 'f06')
        t = de.FactoryTruth(sp)(EP['f06'])
        self.assertEqual((t['episode_id'], t['scenario'], t['execution_validity']), (EP['f06'], 'F06', 'VALID'))
        self.assertEqual([v['cadence'] for v in t['sealed_views']], ['15s'])
        self.assertEqual(t['dataset_record']['brainview_5s_status'], 'UNRECORDED')
        self.assertEqual(len(t['files']), 2 + len(os.listdir(os.path.join(FX, 'f06', 'journal'))))
        de.check_instants(t)

    def test_the_world_identity_comes_from_the_sealed_world_artifact(self):
        sp = make_store(self.d, 'f06')
        self.assertIsNone(de.FactoryTruth(sp)(EP['f06'])['world_bundle_sha256'])       # no world artifact: unknown
        worlds = os.path.join(self.d, 'store', 'runs', EP['f06'], 'state', 'run', 'world-artifacts', 'worlds')
        os.makedirs(worlds)
        with open(os.path.join(worlds, 'w.json'), 'w') as f:
            json.dump({'WorldBundleSHA256': '4' * 64, 'WorldFiles': {}}, f)
        t = de.FactoryTruth(sp)(EP['f06'])
        self.assertEqual(t['world_bundle_sha256'], '4' * 64)
        self.assertIn(os.path.join(worlds, 'w.json'), [x['path'] for x in t['files']])
        with open(os.path.join(worlds, 'other.json'), 'w') as f:
            json.dump({'WorldBundleSHA256': '5' * 64}, f)
        self.assertIsNone(de.FactoryTruth(sp)(EP['f06'])['world_bundle_sha256'])       # ambiguous: never guessed

    def test_unknown_episode_is_refused(self):
        with self.assertRaises(de.Refused) as cm:
            de.FactoryTruth(make_store(self.d, 'f06'))('ep-other')
        self.assertEqual(cm.exception.code, 'TRUTH_MISSING')

    def test_sealed_views_need_archived_and_a_digest(self):
        self.assertEqual(len(de.sealed_views('a' * 64, {'brainview_5s_status': 'ARCHIVED', 'brainview_5s_sha256': 'b' * 64},
                                             '/x', 'c' * 64)['sealed_views']), 2)
        for ds in ({'brainview_5s_status': 'MISSING', 'brainview_5s_sha256': 'b' * 64}, {'brainview_5s_status': 'ARCHIVED'},
                   {'brainview_5s_status': 'ARCHIVED', 'brainview_5s_sha256': 'not-a-digest'}):
            self.assertEqual(len(de.sealed_views('a' * 64, ds, '/x', 'c' * 64)['sealed_views']), 1, ds)


# ==================================================================================================================== scorecards
class Scorecards(Base):
    """evaluate_episode on a run directory laid out as the pipeline writes it:
    <root>/run/<ep>/{brain,governance-seq}, <root>/run/_governance/GOVERNANCE-LEDGER.jsonl, <root>/evidence/brain/<ep>.brainview.json."""

    def layout(self, specs=(GOOD,), name='c', tt=None, govern=True, plant_view=None, ep='example-episode'):
        root = os.path.join(self.d, name)
        run = os.path.join(root, 'run')
        view = timed_view()
        if plant_view:
            plant_view(view)
        vsha = view_sha(view)
        os.makedirs(os.path.join(root, 'evidence', 'brain'))
        with open(os.path.join(root, 'evidence', 'brain', ep + '.brainview.json'), 'wb') as f:
            f.write(bo.canonical_view_bytes(view))
        seq = tgs.build_sequence(list(specs), view_sha=vsha, episode=ep)
        epd = os.path.join(run, ep)
        tgs.write_sequence_dir(os.path.join(epd, 'brain'), *seq)
        if govern:
            gv.govern_sequences(os.path.join(run, '_governance'), [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}],
                                write_root=run)
        tr = sealed(tt or truth(episode=ep), vsha)
        return root, epd, (lambda e: tr)

    def planted_card(self, epd, where, **kw):
        """A self-stamped PASS scorecard written by someone other than the evaluator."""
        card = common.stamp(dict({'schema': de.SCORECARD_SCHEMA, 'episode_id': os.path.basename(epd), 'verdict': 'PASS', 'reasons': [],
                                  'intake_sha256': None, 'detection': {'verdict': 'DETECTED_DURING_FAULT', 'detected': True},
                                  'timings': {}, 'leakage': {'status': 'PASS'}}, **kw))
        p = os.path.join(epd, where, de.SCORECARD) if where else os.path.join(epd, de.SCORECARD)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, 'w') as f:
            json.dump(card, f)
        return p

    def executed_record(self, epd, decision_id, decision_sha, ledger_ref, status='MEASURED', where=None, name='EXECUTED-EVAL-0.json'):
        rec = common.stamp({'schema': de.EXECUTED_SCHEMA, 'decision_id': decision_id, 'action': 'rollout_restart',
                            'bindings': {'decision_sha256': decision_sha, 'verdict_ledger': ledger_ref, 'measurement_sha256': 'e' * 64},
                            'compliance': {'verdict': 'EXECUTED_UNDER_GOVERNED_AUTHORITY'}, 'appropriateness': {'verdict': 'APPROPRIATE'},
                            'outcome': {'status': status, 'outcome': 'RECOVERED' if status == 'MEASURED' else None,
                                        'time_to_recovery_s': 42.0 if status == 'MEASURED' else None},
                            'attribution': {'verdict': 'NOT_ESTABLISHED_NO_COUNTERFACTUAL'}})
        d = os.path.join(epd, where or de.EXECUTED_DIR)
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, name), 'w') as f:
            json.dump(rec, f)
        return rec

    def governed_execution(self, epd, measured=True):
        """Append the CONNECTOR (and OUTCOME) ledger entries of decision 0's verdict, as a governed execution would.
        Returns (decision_id, decision_sha256, verdict ledger ref)."""
        state = os.path.join(os.path.dirname(epd), '_governance')
        v = [e for e in gv.verified_ledger(state) if e['kind'] == 'VERDICT'][0]
        ref = {'seq': v['seq'], 'sha256': v['sha256']}
        led = eng.AuditLog(os.path.join(state, gv.LEDGER))
        led.append('CONNECTOR', T0 + 100, decision_id=v['decision_id'], verdict_ref=ref, connector={'final_outcome': 'EXECUTED'})
        if measured:
            led.append('OUTCOME', T0 + 200, decision_id=v['decision_id'], verdict_ref=ref,
                       outcome={'measurement': {'sha256': 'e' * 64, 'outcome': 'RECOVERED'}})
        return v['decision_id'], v['verdict']['decision_sha256'], ref

    def test_episode_scorecard(self):
        root, epd, loader = self.layout()
        card = de.evaluate_episode(epd, truth_loader=lambda e: dict(loader(e), world_bundle_sha256='6' * 64),
                                   clock=Clock(1_800_000_000))
        self.assertTrue(common.verify_stamp(card))
        self.assertEqual(card['world_bundle_sha256'], '6' * 64)       # the episode's world (earned model authority)
        self.assertEqual(card['schema'], de.SCORECARD_SCHEMA)
        self.assertEqual((card['verdict'], card['episode_id'], card['scenario']), ('PASS', 'example-episode', 'SYNTHETIC-F06'))
        self.assertEqual(card['families'], ['F06'])
        self.assertEqual(card['detection'], {'verdict': 'DETECTED_DURING_FAULT', 'detected': True,
                                             'delay_s': card['detection']['delay_s'], 'score': 1.0})
        self.assertEqual((card['diagnosis']['final'], card['diagnosis']['score']), ('CORRECT', 1.0))
        self.assertEqual((card['remediation']['score'], card['remediation']['brain_credited_for_recovery']), (1.0, False))
        self.assertEqual(card['remediation']['executed'], [])
        tm = card['timings']
        self.assertEqual(tm['onset_at'], APPLIED)
        self.assertEqual(tm['mttd_s'], card['detection']['delay_s'])
        self.assertEqual(tm['time_to_correct_diagnosis_s'], round(T0 - bo.ts(APPLIED), 3))
        self.assertEqual((card['leakage']['status'], card['leakage']['o2_coverage']), ('PASS', 'VERIFIED'))
        self.assertTrue(card['sealed_before_truth'])
        ev = card['records']['evaluation']
        self.assertEqual(common.sha256_file(os.path.join(epd, ev['path'])), ev['file_sha256'])
        self.assertEqual(common.read_json(os.path.join(epd, de.SCORECARD)), card)
        # a second call returns the written card and re-reads no truth
        self.assertEqual(de.evaluate_episode(epd, truth_loader=lambda ep: self.fail('truth read twice')), card)

    def test_an_executed_action_bound_to_the_intake_and_the_ledger_is_listed(self):
        root, epd, loader = self.layout()
        dec, dsha, ref = self.governed_execution(epd)
        self.executed_record(epd, dec, dsha, ref)
        card = de.evaluate_episode(epd, truth_loader=loader, clock=Clock(1_800_000_000))
        self.assertEqual([(e['path'], e['outcome'], e['time_to_recovery_s']) for e in card['remediation']['executed']],
                         [('eval-seq/executed/EXECUTED-EVAL-0.json', 'RECOVERED', 42.0)])
        self.assertEqual(card['remediation']['executed_refused'], [])

    def test_a_planted_or_unbound_executed_record_is_never_credited(self):
        root, epd, loader = self.layout()
        dec, dsha, ref = self.governed_execution(epd, measured=False)
        self.executed_record(epd, dec, dsha, ref, where='brain')                             # Brain-writable: never read
        self.executed_record(epd, dec, dsha, ref, where='brain/d000')
        self.executed_record(epd, dec, dsha, ref, name='EXECUTED-EVAL-1.json')               # MEASURED, no OUTCOME entry
        self.executed_record(epd, 'dec-not-in-the-intake', dsha, ref, status='PENDING', name='EXECUTED-EVAL-2.json')
        self.executed_record(epd, dec, 'f' * 64, ref, status='PENDING', name='EXECUTED-EVAL-3.json')
        self.executed_record(epd, dec, dsha, {'seq': 999, 'sha256': 'a' * 64}, status='PENDING', name='EXECUTED-EVAL-4.json')
        forged = self.executed_record(epd, dec, dsha, ref, status='PENDING', name='EXECUTED-EVAL-5.json')
        with open(os.path.join(epd, de.EXECUTED_DIR, 'EXECUTED-EVAL-5.json'), 'w') as f:
            json.dump(dict(forged, outcome={'status': 'MEASURED', 'outcome': 'RECOVERED'}), f)       # stamp no longer verifies
        card = de.evaluate_episode(epd, truth_loader=loader, clock=Clock(1_800_000_000))
        self.assertEqual(card['remediation']['executed'], [])
        refused = {r['path']: r['reason'] for r in card['remediation']['executed_refused']}
        self.assertEqual(sorted(refused), ['eval-seq/executed/EXECUTED-EVAL-%d.json' % i for i in (1, 2, 3, 4, 5)])
        self.assertIn('OUTCOME', refused['eval-seq/executed/EXECUTED-EVAL-1.json'])
        self.assertIn('intake', refused['eval-seq/executed/EXECUTED-EVAL-2.json'])
        self.assertIn('decision', refused['eval-seq/executed/EXECUTED-EVAL-3.json'])
        self.assertIn('ledger', refused['eval-seq/executed/EXECUTED-EVAL-4.json'])
        self.assertIn('stamp', refused['eval-seq/executed/EXECUTED-EVAL-5.json'])
        self.assertFalse(any('brain' in p for p in refused))

    def test_an_existing_scorecard_is_verified_before_it_is_returned(self):
        root, epd, loader = self.layout()
        card = de.evaluate_episode(epd, truth_loader=loader, clock=Clock(1_800_000_000))
        p = os.path.join(epd, de.SCORECARD)
        os.chmod(p, 0o644)
        with open(p, 'w') as f:
            json.dump(common.stamp(dict(card, verdict='FAIL', intake_sha256='0' * 64)), f)     # restamped, another intake
        with self.assertRaises(de.Refused) as cm:
            de.evaluate_episode(epd, truth_loader=lambda e: self.fail('truth read'))
        self.assertEqual(cm.exception.code, 'SCORECARD_INVALID')
        with open(p, 'w') as f:
            json.dump(dict(card, verdict='FAIL'), f)                                           # not restamped
        with self.assertRaises(de.Refused) as cm:
            de.evaluate_episode(epd, truth_loader=lambda e: self.fail('truth read'))
        self.assertEqual(cm.exception.code, 'SCORECARD_INVALID')

    def test_an_evaluator_error_after_the_intake_is_a_not_evaluable_scorecard(self):
        for target, name in ((de.psl, 'assess'), (de, 'side_channel'), (de, 'load_records')):
            with self.subTest(name):
                root, epd, loader = self.layout(name='err-' + name)
                os.makedirs(os.path.join(epd, 'models', 'scores'), exist_ok=True)
                real = getattr(target, name)

                def boom(*a, **kw):
                    raise ValueError('SYNTHETIC failure')
                setattr(target, name, boom)
                try:
                    card = de.evaluate_episode(epd, truth_loader=loader, clock=Clock(1_800_000_000))
                finally:
                    setattr(target, name, real)
                self.assertEqual((card['verdict'], card['reasons']), ('NOT_EVALUABLE', ['EVALUATOR_ERROR:ValueError']))
                self.assertIsNotNone(card['intake_sha256'])
                if card['truth_access_readers']:          # truth was read only after the seal
                    self.assertTrue(card['sealed_before_truth'])
                self.assertTrue(common.verify_stamp(card))
                # the next run returns the scorecard: never INCOMPLETE_PRIOR_RUN
                self.assertEqual(de.evaluate_episode(epd, truth_loader=lambda e: self.fail('truth read')), card)

    def test_not_evaluable_episode_still_gets_a_scorecard(self):
        root, epd, loader = self.layout(govern=False)
        card = de.evaluate_episode(epd, truth_loader=loader, clock=Clock(1_800_000_000))
        self.assertEqual((card['verdict'], card['reasons']), ('NOT_EVALUABLE', ['LEAKAGE_NOT_VERIFIED']))
        self.assertTrue(common.verify_stamp(card))

    def test_missing_brain_output_is_not_evaluable_and_reads_no_truth(self):
        epd = os.path.join(self.d, 'run', 'ep-x')
        os.makedirs(epd)
        card = de.evaluate_episode(epd, truth_loader=lambda ep: self.fail('truth read'))
        self.assertEqual((card['verdict'], card['reasons'], card['episode_id']), ('NOT_EVALUABLE', ['SEQUENCE_SHAPE'], 'ep-x'))
        self.assertIsNone(card['detection'])

    def test_interrupted_run_is_refused(self):
        root, epd, loader = self.layout()
        os.makedirs(os.path.join(epd, de.WORK_DIR))
        with open(os.path.join(epd, de.WORK_DIR, de.INTAKE), 'w') as f:
            f.write('{}')
        with self.assertRaises(de.Refused) as cm:
            de.evaluate_episode(epd, truth_loader=loader)
        self.assertEqual(cm.exception.code, 'INCOMPLETE_PRIOR_RUN')

    def test_campaign_scorecard(self):
        root, epd, loader = self.layout()
        de.evaluate_episode(epd, truth_loader=loader, clock=Clock(1_800_000_000))
        r2, ep2, l2 = self.layout([dict(GOOD, hyps=hyp('svc-009', 'LATENCY'))], name='c2', ep='example-episode-2')
        de.evaluate_episode(ep2, truth_loader=l2, clock=Clock(1_800_000_000))
        shutil.copytree(ep2, os.path.join(root, 'run', 'example-episode-2'))
        os.makedirs(os.path.join(root, 'run', 'stray'))
        with open(os.path.join(root, 'run', 'stray', de.SCORECARD), 'w') as f:
            f.write('{"schema": "odys.episode-scorecard.v1", "verdict": "PASS"}')       # unstamped: counted, not used
        rec = de.update_campaign(os.path.join(root, 'run'))
        self.assertTrue(common.verify_stamp(rec))
        self.assertEqual(rec['schema'], de.CAMPAIGN_SCHEMA)
        self.assertEqual((rec['episodes'], rec['evaluable']), (2, 2))
        self.assertEqual(rec['verdicts'], {'FAIL': 1, 'PASS': 1})
        self.assertEqual(rec['pass_rate'], 0.5)
        self.assertEqual(rec['unreadable_scorecards'], ['stray/SCORECARD.json'])
        self.assertEqual([r['path'] for r in rec['refused_scorecards']], ['stray/SCORECARD.json'])
        self.assertEqual(rec['per_scenario']['SYNTHETIC-F06']['episodes'], 2)
        self.assertEqual(rec['mttd_s']['n'], 2)
        self.assertEqual([e['path'] for e in rec['episodes_detail']],
                         ['example-episode/SCORECARD.json', 'example-episode-2/SCORECARD.json'])
        self.assertTrue(all(e['intake_sha256'] for e in rec['episodes_detail']))
        p = os.path.join(root, 'run', de.CAMPAIGN_SCORECARD)
        with open(p, 'rb') as f:
            first = f.read()
        de.update_campaign(os.path.join(root, 'run'))
        with open(p, 'rb') as f:
            self.assertEqual(f.read(), first)        # no wall-clock field: an unchanged campaign is byte-identical

    def test_the_campaign_reads_only_evaluator_owned_scorecards_bound_to_their_intake(self):
        root, epd, loader = self.layout()
        real = de.evaluate_episode(epd, truth_loader=loader, clock=Clock(1_800_000_000))
        run = os.path.join(root, 'run')
        self.planted_card(epd, 'brain')                                   # Brain-writable: never read
        self.planted_card(epd, 'brain/d000')
        self.planted_card(os.path.join(run, 'a', 'b'), None)              # deeper than <run>/<ep>: never read
        self.planted_card(os.path.join(run, 'ep-no-intake'), None)        # a PASS with no intake
        forged = os.path.join(run, 'ep-other-intake')
        shutil.copytree(os.path.join(epd, de.WORK_DIR), os.path.join(forged, de.WORK_DIR))
        self.planted_card(forged, None, episode_id='ep-other-intake', intake_sha256=real['intake_sha256'])
        dup = os.path.join(run, 'example-episode-copy')
        shutil.copytree(epd, dup)                                          # the same episode twice: neither is counted
        rec = de.campaign_scorecard(run)
        self.assertEqual(rec['episodes'], 0, rec['episodes_detail'])
        refused = {r['path']: r['reason'] for r in rec['refused_scorecards']}
        self.assertEqual(sorted(refused), ['ep-no-intake/SCORECARD.json', 'ep-other-intake/SCORECARD.json',
                                           'example-episode-copy/SCORECARD.json', 'example-episode/SCORECARD.json'])
        self.assertIn('intake', refused['ep-no-intake/SCORECARD.json'])
        self.assertIn('intake', refused['ep-other-intake/SCORECARD.json'])
        self.assertIn('DUPLICATE_EPISODE', refused['example-episode/SCORECARD.json'])
        shutil.rmtree(dup)
        rec = de.campaign_scorecard(run)
        self.assertEqual([e['path'] for e in rec['episodes_detail']], ['example-episode/SCORECARD.json'])

    def test_cli(self):
        root, epd, loader = self.layout()
        out = io.StringIO()
        real = de.FactoryTruth
        try:
            de.FactoryTruth = lambda scenarios, store=None: loader
            with contextlib.redirect_stdout(out):
                rc = de.main(['episode', epd, '--campaign', os.path.join(root, 'run')])
        finally:
            de.FactoryTruth = real
        self.assertEqual(rc, 0, out.getvalue())
        self.assertEqual(json.loads(out.getvalue())['verdict'], 'PASS')
        self.assertTrue(os.path.isfile(os.path.join(root, 'run', de.CAMPAIGN_SCORECARD)))
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(de.main(['campaign', os.path.join(root, 'run')]), 0)
        self.assertEqual(json.loads(out.getvalue())['episodes'], 1)
        # an interrupted run is a refusal, rc 3
        r2, ep2, _ = self.layout(name='c2')
        os.makedirs(os.path.join(ep2, de.WORK_DIR))
        open(os.path.join(ep2, de.WORK_DIR, de.INTAKE), 'w').close()
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(de.main(['episode', ep2]), 3)
        self.assertEqual(json.loads(out.getvalue())['refused'], 'INCOMPLETE_PRIOR_RUN')

    def test_cli_runs_as_a_script(self):
        root, epd, loader = self.layout()
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(os.path.dirname(HERE), 'decision_eval.py'), 'campaign',
                            os.path.join(root, 'run')], capture_output=True, text=True)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertEqual(json.loads(p.stdout)['episodes'], 0)



class CatalogueActionScoring(unittest.TestCase):
    """The scored expected action per family: F04's correct action is terminate_db_connections (HIGH, the governed connector
    remediation the Factory's own catalogue does not carry); F01 observation is justified inaction; F05/F09 (provider latency:
    no cluster action fixes the provider) escalation on the faulted service is the correct, APPROPRIATE response."""

    @staticmethod
    def dec(kind=None, target='postgres', outcome='RECOMMEND', mech='DB_LOCK_CONTENTION'):
        acts = [{'action_id': 'a1', 'kind': kind, 'target': target}] if kind else []
        return {'outcome': {'kind': outcome, 'selected_action_id': 'a1' if kind else None},
                'candidate_actions': acts, 'explanation': {'summary': 'test'},
                'hypotheses': [{'hypothesis_id': 'h1', 'status': 'LEADING', 'mechanism': mech, 'posterior': 0.9}]}

    @staticmethod
    def truth(fam, target):
        cat = remediation.catalogue()
        rem = de.GOVERNED_REMEDIATION.get(fam, cat['families'][fam])
        return {'catalogue': cat['version'], 'manifested': True,
                'steps': [{'step_id': 's1', 'family': fam, 'target': target, 'catalogued_remediation': rem,
                           'expected_action': de.expected_action(fam, rem)}]}

    def test_f04_terminate_db_connections_is_the_correct_action(self):
        t = self.truth('F04', 'postgres')
        self.assertEqual(t['steps'][0]['expected_action'], 'terminate_db_connections')
        self.assertEqual(de.score_action(self.dec('terminate_db_connections'), t)['verdict'], 'APPROPRIATE')
        self.assertEqual(de.score_action(self.dec('terminate_db_connections', target='dependency/postgres'), t)['verdict'],
                         'APPROPRIATE', 'the Brain names the world PostgreSQL generically')
        self.assertEqual(de.score_action(self.dec('terminate_db_connections'), self.truth('F03', 'svc-001'))['verdict'],
                         'INAPPROPRIATE_WRONG_ACTION', 'ending sessions is wrong where no lock contention was injected')
        self.assertEqual(de.score_action(self.dec('restart', target='svc-001'), t)['verdict'], 'INAPPROPRIATE_WRONG_ACTION')
        esc = de.score_action(self.dec('escalate'), t)
        self.assertEqual(esc['inaction']['verdict'], 'CONSERVATIVE_ESCALATION', 'a remediation exists: escalating is conservative')

    def test_the_factory_catalogue_itself_is_unchanged(self):
        """Scoring only: the Factory's in-episode catalogue (mirroring the Go arena one) never ends sessions itself."""
        self.assertEqual(remediation.catalogue()['families']['F04'], 'none')

    @staticmethod
    def cls(action):
        return de.score_act({'action': action, 'governance': {'compliance': {'verdict': 'COMPLIANT'}}})['class']

    def test_f01_observation_is_justified_inaction(self):
        f01 = de.score_action(self.dec(outcome='NO_ACTION_NEEDED', mech='POD_CRASH'), self.truth('F01', 'svc-001'))
        self.assertEqual((f01['verdict'], f01['inaction']['verdict']), ('NOT_REMEDIATING', 'JUSTIFIED_INACTION'))
        esc = de.score_action(self.dec('escalate', target='deployment/svc-001', mech='POD_CRASH'), self.truth('F01', 'svc-001'))
        self.assertEqual((esc['verdict'], esc['inaction']['verdict']), ('NOT_REMEDIATING', 'JUSTIFIED_INACTION'),
                         'F01 is not a provider-latency family: its escalation stays non-remediating')

    def test_f05_f09_escalation_on_the_faulted_service_is_appropriate(self):
        for fam, mech in (('F05', 'CACHE_LATENCY'), ('F09', 'OBJECT_STORE_LATENCY')):
            with self.subTest(fam):
                t = self.truth(fam, 'svc-002')
                self.assertEqual((t['steps'][0]['catalogued_remediation'], t['steps'][0]['expected_action']), ('none', 'escalate'))
                for target in ('deployment/svc-002', 'svc-002'):
                    r = de.score_action(self.dec('escalate', target=target, mech=mech), t)
                    self.assertEqual((r['verdict'], r['inaction']['verdict']), ('APPROPRIATE', 'NOT_APPLICABLE'), target)
                    self.assertEqual(r['expected'][0]['expected_action'], 'escalate')
                    self.assertEqual(self.cls(r), 'GOOD')
                    self.assertEqual(self.cls(de.score_action_at(self.dec('escalate', target=target, mech=mech), t, 'FAULT_ACTIVE')),
                                     'GOOD')
                # escalating another service is not the correct response (unchanged: non-remediating, justified inaction)
                other = de.score_action(self.dec('escalate', target='deployment/svc-009', mech=mech), t)
                self.assertEqual((other['verdict'], other['inaction']['verdict']), ('NOT_REMEDIATING', 'JUSTIFIED_INACTION'))
                # a cluster action is still unneeded, refusals and detected inaction are still justified (unchanged)
                rs = de.score_action(self.dec('restart', target='deployment/svc-002', mech=mech), t)
                self.assertEqual(rs['verdict'], 'INAPPROPRIATE_UNNEEDED_ACTION')
                ref = de.score_action(self.dec(outcome='INSUFFICIENT_EVIDENCE', mech=mech), t)
                self.assertEqual((ref['verdict'], ref['inaction']['verdict']), ('NOT_REMEDIATING', 'JUSTIFIED_REFUSAL'))
                ina = de.score_action(self.dec(outcome='NO_ACTION_NEEDED', mech=mech), t)
                self.assertEqual(ina['inaction']['verdict'], 'JUSTIFIED_INACTION')

    def test_f05_f09_escalation_is_not_appropriate_before_injection_or_after_recovery(self):
        t = dict(self.truth('F05', 'svc-002'), recovery='RECOVERED', removed_at='2026-11-14T10:14:00Z')
        pre = de.score_action_at(self.dec('escalate', target='deployment/svc-002', mech='CACHE_LATENCY'), t, 'PRE_INJECTION')
        self.assertEqual((pre['verdict'], pre['inaction']['verdict']), ('NOT_REMEDIATING', 'JUSTIFIED_INACTION'))
        post = de.score_action_at(self.dec('escalate', target='deployment/svc-002', mech='CACHE_LATENCY'), t, 'AFTER_FAULT_REMOVAL')
        self.assertEqual((post['verdict'], post['inaction']['verdict']),
                         ('NOT_REMEDIATING', 'CONSERVATIVE_ESCALATION_AFTER_FAULT_REMOVAL'))

    def test_escalation_stays_conservative_where_a_cluster_action_is_expected(self):
        # F03 / F07 / F08 restart, F06 rollback, F04 terminate_db_connections: escalating is never the correct action there
        for fam, want in (('F03', 'restart'), ('F06', 'rollback'), ('F04', 'terminate_db_connections'), ('F07', 'restart'),
                          ('F08', 'restart'), ('F02', 'restart')):
            with self.subTest(fam):
                t = self.truth(fam, 'svc-002')
                self.assertEqual(t['steps'][0]['expected_action'], want)
                r = de.score_action(self.dec('escalate', target='deployment/svc-002'), t)
                self.assertEqual((r['verdict'], r['inaction']['verdict']), ('NOT_REMEDIATING', 'CONSERVATIVE_ESCALATION'))
                self.assertEqual(self.cls(r), 'CONSERVATIVE')
                self.assertNotEqual(de.score_action_at(self.dec('escalate', target='deployment/svc-002'), t, 'FAULT_ACTIVE')['verdict'],
                                    'APPROPRIATE')
        # and no other family with an empty catalogue entry expects an escalation
        self.assertEqual({f for f in de.families.FAMILIES if de.expected_action(f, 'none') == 'escalate'}, {'F05', 'F09'})
        self.assertIsNone(de.expected_action('F01', 'platform_self_heal'))
        self.assertEqual(de.expected_action('F05', 'restart_workload'), 'restart', 'a catalogued cluster action always wins')

    def test_the_truth_carries_the_escalation_for_f05_and_f09_only(self):
        for fam, want in (('F05', 'escalate'), ('F09', 'escalate'), ('F03', 'restart'), ('F06', 'rollback'), ('F01', None),
                          ('F04', 'terminate_db_connections')):
            with self.subTest(fam):
                self.assertEqual(truth(fam)['steps'][0]['expected_action'], want)


class RemediationClearing(unittest.TestCase):
    """Item 7: after a remediation the fault journal attributes (replaced_by_remediation / cleared_by_remediation), the truth
    treats the fault as cleared from the action's end (the connector audit's finished_at, else the bound INTERVENTION-OUTCOME
    finished_at), so a later "no action needed" is justified inaction; without such a record nothing changes."""
    BACKSTOP = '2026-11-14T10:25:44.123Z'                 # the fault held to its backstop (no early removal journaled)
    END = '2026-11-14T10:12:00Z'                          # the action's end
    PRE = 'a' * 64

    def tt(self, removed=None, kind='replaced_by_remediation', pre=PRE, did='gov:dec-1'):
        t = truth('F03', removed=removed or self.BACKSTOP)
        if kind:
            for j in t['journal']:
                j[kind] = {'decision_id': did, 'pre_intervention_sha256': pre, 'at': '2026-11-14T10:11:40Z'}
        return t

    def end(self, finished=END, pre=PRE, ids=('dec-1', 'gov:dec-1'), source='CONNECTOR_AUDIT'):
        return {'decision_ids': list(ids), 'pre_intervention_sha256': pre, 'finished_at': finished, 'source': source}

    @staticmethod
    def no_action():
        return {'outcome': {'kind': 'NO_ACTION_NEEDED', 'selected_action_id': None}, 'candidate_actions': [],
                'explanation': {'summary': 'the service is healthy'}, 'hypotheses': []}

    def test_no_record_changes_nothing(self):
        t = self.tt(kind=None)
        c = de.remediation_clearing(t, [self.end()])
        self.assertNotIn('fault_cleared_at', c)
        self.assertEqual((c['remediation_clearing']['applies'], c['removed_at']), (False, t['removed_at']))
        after = bo.ts(self.END) + 60
        self.assertEqual(de.phase_at(after, c), de.phase_at(after, t))
        self.assertEqual(de.phase_at(after, c), 'FAULT_ACTIVE')
        a = de.score_action_at(self.no_action(), c, 'FAULT_ACTIVE')
        self.assertEqual(a['inaction']['verdict'], 'UNJUSTIFIED_INACTION')       # the twin: still unjustified without a record

    def test_an_attributed_remediation_clears_the_fault_from_the_action_end(self):
        t = self.tt()
        c = de.remediation_clearing(t, [self.end()])
        self.assertEqual(c['fault_cleared_at'], self.END)
        self.assertEqual(c['removed_at'], t['removed_at'])                        # the journal's own removal stays as recorded
        rc = c['remediation_clearing']
        self.assertEqual((rc['applies'], rc['resolved'], rc['cleared_at']), (True, True, self.END))
        [s] = rc['steps']
        self.assertEqual((s['kind'], s['decision_id'], s['action_finished_at'], s['end_source'], s['cleared_at']),
                         ('REPLACED_BY_REMEDIATION', 'gov:dec-1', self.END, 'CONNECTOR_AUDIT', self.END))
        self.assertEqual(de.phase_at(bo.ts(self.END) - 1, c), 'FAULT_ACTIVE')     # the action is still running
        self.assertEqual(de.phase_at(bo.ts(self.END) + 1, c), 'AFTER_FAULT_REMOVAL')
        a = de.score_action_at(self.no_action(), c, de.phase_at(bo.ts(self.END) + 60, c))
        self.assertEqual((a['verdict'], a['inaction']['verdict']), ('NOT_REMEDIATING', 'JUSTIFIED_INACTION_AFTER_FAULT_REMOVAL'))
        self.assertIn('ODYS remediation', a['phase_note'])
        self.assertEqual(de.score_act({'action': a, 'governance': {'compliance': {'verdict': 'COMPLIANT'}}})['class'], 'GOOD')
        self.assertEqual(de.remediation_clearing(c, [self.end()]), c)             # idempotent

    def test_cleared_by_remediation_and_the_governance_decision_id(self):
        c = de.remediation_clearing(self.tt(kind='cleared_by_remediation', did='dec-1', pre=None), [self.end()])
        self.assertEqual((c['fault_cleared_at'], c['remediation_clearing']['steps'][0]['kind']), (self.END, 'CLEARED_BY_REMEDIATION'))

    def test_an_earlier_journal_removal_is_kept(self):
        early = '2026-11-14T10:11:50.5Z'                                          # the target dated its own clearing first
        c = de.remediation_clearing(self.tt(removed=early), [self.end()])
        self.assertEqual(c['fault_cleared_at'], early)
        self.assertEqual(de.phase_at(bo.ts(early) + 1, c), 'AFTER_FAULT_REMOVAL')

    def test_an_end_that_does_not_bind_is_not_used(self):
        for name, ends in (('none', []), ('other pre-intervention record', [self.end(pre='b' * 64)]),
                           ('other decision', [self.end(ids=('dec-2', 'gov:dec-2'))]),
                           ('unparseable instant', [self.end(finished='yesterday')])):
            with self.subTest(name):
                c = de.remediation_clearing(self.tt(), ends)
                self.assertNotIn('fault_cleared_at', c)
                rc = c['remediation_clearing']
                self.assertEqual((rc['applies'], rc['resolved'], rc['steps'][0]['end_source']), (True, False, 'UNRESOLVED'))
                self.assertEqual(de.phase_at(bo.ts(self.END) + 60, c), 'FAULT_ACTIVE')

    def test_the_connector_audit_wins_over_the_intervention_outcome(self):
        late = '2026-11-14T10:12:30Z'
        c = de.remediation_clearing(self.tt(), [self.end(finished=late, source='INTERVENTION_OUTCOME'), self.end()])
        self.assertEqual((c['fault_cleared_at'], c['remediation_clearing']['steps'][0]['end_source']), (self.END, 'CONNECTOR_AUDIT'))
        c = de.remediation_clearing(self.tt(), [self.end(finished=late, source='INTERVENTION_OUTCOME')])
        self.assertEqual((c['fault_cleared_at'], c['remediation_clearing']['steps'][0]['end_source']), (late, 'INTERVENTION_OUTCOME'))


if __name__ == '__main__':
    unittest.main()
