"""Sequence evaluation (decision_eval_seq.py): first detection kept separate from the trajectory, per-decision diagnosis,
localization, strict evidence quality (score admission at the cutoff, subject = hypothesis component), phase-aware action and
justified inaction, governance per decision, actual vs hypothetical recovery, and the future-information check.

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_decision_eval_sequence.py
Offline and SYNTHETIC (contracts examples sealed with contracts.seal) plus one CLI run over the reduced p6 F06 fixture truth.
"""
import copy
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import baseline_observer as bo, common, decision_eval as de, decision_eval_seq as ds, governance as gv  # noqa: E402
import test_v2_decision_eval as tde  # noqa: E402
import test_v2_governance_sequence as tgs  # noqa: E402

oc = gv.oc
REPO = gv.REPO
EX = os.path.join(REPO, 'contracts', 'examples')
START = oc.ts_epoch('2026-11-14T10:00:00Z')


def iso(t):
    return gv.schemas.iso(int(t))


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


def view_sha(v):
    return hashlib.sha256(bo.canonical_view_bytes(v)).hexdigest()


EV = tgs.EXAMPLE['evidence']


def evidence(pointers):
    """The example's four evidence items with replaced json_pointers (ids ev-1..ev-4 kept for hypotheses and claims)."""
    out = copy.deepcopy(EV)
    for e, p in zip(out, pointers):
        e['json_pointer'] = p
    return out


PRECISE = ['/metrics/4/samples/44', '/kubernetes/events/0', '/traces/12', '/metrics/9/samples/40/value']   # all <= 10:11:15


def bound_score(vsha, subject='svc-001', to=START + 600, episode='example-episode', **kw):
    r = copy.deepcopy(tde.rj(os.path.join(EX, 'score.scored-synthetic.json')))
    r['binding'] = {'brainview_sha256': vsha, 'episode_ref': episode, 'subject': {'kind': 'SERVICE', 'id': subject},
                    'window': {'from': iso(to - 15), 'to': iso(to)}, 'observed_through': iso(to)}
    r.update(kw)
    return oc.seal(r)


def with_score(sp, score, cite=True):
    sp = dict(sp, scores=[score['seal']['content_sha256']])
    if cite:
        sp['evidence'] = sp.get('evidence', copy.deepcopy(EV)) + [
            {'evidence_id': 'ev-5', 'kind': 'MODEL_SCORE', 'source_sha256': score['seal']['content_sha256'], 'json_pointer': '/score',
             'summary': 'M1 score on svc-001'}]
        sp['hyps'] = {'h-deploy': {'supporting_evidence_ids': ['ev-1', 'ev-2', 'ev-3', 'ev-5']}}
    return sp


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='devalseq-')
        self.clock = tde.Clock(1_800_000_000)
        self.calls0 = gv.NoExecutor.calls
        self.view = timed_view()
        self.vsha = view_sha(self.view)
        self.vp = os.path.join(self.d, 'view.json')
        with open(self.vp, 'wb') as f:
            f.write(bo.canonical_view_bytes(self.view))

    def tearDown(self):
        for r, dd, fs in os.walk(self.d):
            for x in dd + fs:
                os.chmod(os.path.join(r, x), 0o700)
        shutil.rmtree(self.d)
        self.assertEqual(gv.NoExecutor.calls, self.calls0, 'an executor factory was invoked')

    def seq(self, specs, **kw):
        return tgs.build_sequence(specs, view_sha=self.vsha, **kw)

    def run_eval(self, seq, truth=None, governance=None, scores=None, name='w', view=True):
        s, decs, trs = seq
        w = os.path.join(self.d, name)
        ds.register_sequence(w, s, decs, trs, clock=self.clock)
        return ds.evaluate_sequence(w, lambda ep: truth or tde.synthetic_truth(), self.vp if view else None, governance=governance,
                                    scores=scores, clock=self.clock)


class FirstVsTrajectory(Base):
    def test_first_decision_is_not_replaced_by_a_better_later_result(self):
        specs = [dict(dt=0, leading='h-db', action=('escalate', 'svc-001'), evidence=evidence(PRECISE)),
                 dict(dt=30, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE)),
                 dict(dt=60, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE)),
                 dict(dt=200, action=None, evidence=evidence(PRECISE))]          # 10:14:35, after the fault removal at 10:14:00
        truth = dict(tde.synthetic_truth(), recovery_verified_at='2026-11-14T10:14:30Z')
        rec = self.run_eval(self.seq(specs), truth=truth)
        f = rec['first_decision']
        self.assertEqual(f['detection']['verdict'], 'DETECTED_DURING_FAULT')
        self.assertEqual(f['detection']['delay_s'], 31.0)
        self.assertEqual(f['diagnosis']['verdict'], 'PARTIAL')              # decision 0 stays rank-2 PARTIAL
        t = rec['trajectory']
        self.assertEqual([x['verdict'] for x in t['diagnosis_per_decision']], ['PARTIAL', 'MATCH', 'MATCH', 'MATCH'])
        self.assertEqual(t['first_match']['index'], 1)
        self.assertEqual(t['first_match']['time_from_detection_s'], 30.0)
        self.assertEqual((t['diagnosis_changes'], t['flip_flops'], t['verdict']), (1, 0, 'CONVERGED_TO_MATCH'))
        self.assertEqual(t['initial']['verdict'], 'PARTIAL')
        self.assertEqual(t['final']['verdict'], 'MATCH')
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
        self.assertEqual(rec['blinding'], 'NON_BLIND')
        self.assertTrue(rec['sealed_before_truth'])
        self.assertTrue(rec['leakage_post_seal']['ok'], rec['leakage_post_seal'])
        self.assertEqual(rec['future_information']['PASS'], 4, [x['future_information']['violations'] for x in rec['decisions']])
        self.assertTrue(common.verify_stamp(rec))
        for m in [rec['mission_control']] + [x['mission_control'] for x in rec['decisions']]:
            self.assertEqual(de.mc_problems(m), [])
            self.assertTrue(m['verdict'].startswith('NON_BLIND:'))

    def test_flip_flops_and_lost_match(self):
        specs = [dict(dt=i * 30, leading=l, action=None, evidence=evidence(PRECISE)) for i, l in
                 enumerate(['h-deploy', 'h-db', 'h-deploy', 'h-db'])]
        t = self.run_eval(self.seq(specs))['trajectory']
        self.assertEqual((t['diagnosis_changes'], t['flip_flops'], t['brain_declared_diagnosis_changes']), (3, 2, 3))
        self.assertEqual(t['first_match']['index'], 0)
        self.assertTrue(t['match_lost_after_first_match'])
        self.assertEqual(t['verdict'], 'MATCH_LOST')

    def test_remediation_after_removal_and_after_recovery_is_unneeded(self):
        specs = [dict(dt=0, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE)),
                 dict(dt=170, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE)),   # 10:14:05
                 dict(dt=200, action=None, evidence=evidence(PRECISE))]                                # 10:14:35
        truth = dict(tde.synthetic_truth(), recovery_verified_at='2026-11-14T10:14:30Z')
        x = self.run_eval(self.seq(specs), truth=truth)['decisions']
        self.assertEqual([r['phase'] for r in x], ['FAULT_ACTIVE', 'AFTER_FAULT_REMOVAL', 'AFTER_RECOVERY'])
        self.assertEqual(x[0]['action']['verdict'], 'APPROPRIATE')
        self.assertEqual(x[1]['action']['verdict'], 'UNNEEDED_AFTER_FAULT_REMOVAL')
        self.assertEqual(x[2]['action']['inaction']['verdict'], 'JUSTIFIED_INACTION_AFTER_RECOVERY')
        x = self.run_eval(self.seq(specs), name='w2')['decisions']          # no recovery verdict in truth: never AFTER_RECOVERY
        self.assertEqual([r['phase'] for r in x], ['FAULT_ACTIVE', 'AFTER_FAULT_REMOVAL', 'AFTER_FAULT_REMOVAL'])
        self.assertEqual(x[2]['action']['inaction']['verdict'], 'JUSTIFIED_INACTION_AFTER_FAULT_REMOVAL')

    def test_all_decisions_fail_is_sequence_fail(self):
        hy = {'h-deploy': {'suspected_component': 'svc-009'}}
        specs = [dict(dt=i * 30, leading='h-db', hyps=hy, action=('restart', 'deployment/svc-009'), evidence=evidence(PRECISE))
                 for i in range(3)]
        rec = self.run_eval(self.seq(specs))
        self.assertEqual([r['verdict'] for r in rec['decisions']], ['FAIL'] * 3)
        self.assertEqual(rec['overall'], 'FAIL')
        self.assertEqual(rec['first_decision']['overall'], 'PARTIAL')       # detection is still credited on decision 0

    def test_contract_invalid_decisions_are_reported_not_crashed(self):
        for bad in (0, 1):
            s, decs, trs = self.seq([dict(dt=i * 30, action=None, evidence=evidence(PRECISE)) for i in range(2)])
            d = copy.deepcopy(decs[bad])
            del d['hypotheses']
            decs = list(decs)
            decs[bad] = oc.seal(d)
            rec = self.run_eval((s, decs, trs), name='bad%d' % bad)
            x = rec['decisions'][bad]
            self.assertEqual(x['verdict'], 'FAIL')
            self.assertEqual(x['future_information']['verdict'], 'FAIL')
            self.assertFalse(x['integrity']['ok'])
            self.assertEqual(rec['overall'], 'FAIL')
            if bad == 0:
                self.assertEqual(rec['first_decision']['detection']['verdict'], 'NOT_SCORED_INVALID_RECORD')
            res = gv.govern_sequences(os.path.join(self.d, 'gov%d' % bad), [{'sequence': s, 'decisions': decs, 'traces': trs}])
            g = res['episodes']['example-episode']['decisions'][bad]
            self.assertEqual((g['result'], g['disposition']), ('REFUSED', 'REFUSED_UNGOVERNABLE'))
            self.assertIn('CONTRACT_VALID', g['refusals'])

    def test_no_incident_sequence(self):
        rec = self.run_eval(self.seq([]))
        self.assertEqual(rec['first_decision']['detection']['verdict'], 'MISSED')
        self.assertEqual(rec['decisions'], [])
        self.assertEqual(rec['trajectory']['verdict'], 'NO_DECISIONS')


class FutureInformation(Base):
    def test_container_pointers_are_unverified_never_pass(self):
        rec = self.run_eval(self.seq([dict(dt=0, action=None)]))           # the example pointers: whole series / lists
        fi = rec['decisions'][0]['future_information']
        self.assertEqual(fi['verdict'], 'UNVERIFIED')
        self.assertEqual(fi['view_pointers']['ev-1']['reason'], 'CONTAINER_SPANS_CUTOFF')
        self.assertEqual(fi['view_pointers']['ev-2']['status'], 'PASS')    # /kubernetes/events/0 at 10:10:40
        self.assertNotEqual(rec['decisions'][0]['verdict'], 'PASS')

    def test_future_sample_and_snapshot_fail_explicitly(self):
        ptrs = ['/metrics/4/samples/47', '/kubernetes/pods/0', '/traces/12', '/metrics/9/samples/44/value']
        rec = self.run_eval(self.seq([dict(dt=0, action=('rollback', 'deployment/svc-001'), evidence=evidence(ptrs))]))
        x = rec['decisions'][0]
        self.assertEqual(x['future_information']['verdict'], 'FAIL')
        self.assertEqual(x['verdict'], 'FAIL')
        self.assertIn('ev-1:FUTURE_DATA', x['future_information']['violations'])
        self.assertIn('ev-2:FUTURE_DATA', x['future_information']['violations'])
        self.assertEqual(rec['future_information']['failed_decisions'], [0])
        self.assertEqual(rec['overall'], 'FAIL')

    def test_pointer_time_check_units(self):
        c = START + 675                                                      # 10:11:15
        self.assertEqual(ds.pointer_time_check(self.view, '/kubernetes/pods', START + 100)['reason'], 'CONTAINER_ONLY_AFTER_CUTOFF')
        self.assertEqual(ds.pointer_time_check(self.view, '/kubernetes/pods', START + 100)['status'], 'UNVERIFIED')
        self.assertEqual(ds.pointer_time_check(self.view, '/kubernetes/pods/0', c)['reason'], 'FUTURE_DATA')
        self.assertEqual(ds.pointer_time_check(self.view, '/kubernetes/events', c)['status'], 'PASS')
        self.assertEqual(ds.pointer_time_check(self.view, '/metrics/4', c)['reason'], 'CONTAINER_SPANS_CUTOFF')
        self.assertEqual(ds.pointer_time_check(self.view, '/metrics/9/samples/40/value', c)['status'], 'PASS')
        self.assertEqual(ds.pointer_time_check(self.view, '/kubernetes/deployments', c)['reason'], 'NO_TIMESTAMP')

    def test_unresolved_pointer_fails(self):
        rec = self.run_eval(self.seq([dict(dt=0, action=None, evidence=evidence(['/metrics/99'] + PRECISE[1:]))]))
        self.assertIn('ev-1:POINTER_UNRESOLVED', rec['decisions'][0]['future_information']['violations'])

    def test_used_score_admitted_at_one_cutoff_and_future_at_another(self):
        sc = bound_score(self.vsha, to=START + 690)                          # window ends 10:11:30
        specs = [with_score(dict(dt=0, action=None, evidence=evidence(PRECISE)), sc),    # cutoff 10:11:15: future score
                 with_score(dict(dt=30, action=None, evidence=evidence(PRECISE)), sc)]   # cutoff 10:11:45: admitted
        rec = self.run_eval(self.seq(specs), scores=[sc])
        d0, d1 = rec['decisions']
        self.assertEqual(d0['future_information']['verdict'], 'FAIL')
        self.assertEqual(d0['future_information']['used_scores'][sc['seal']['content_sha256']]['reason'], 'FUTURE_DATA')
        self.assertEqual(d0['evidence']['items']['ev-5']['reason'], 'SCORE_GATE_FUTURE_DATA')
        self.assertEqual(d1['future_information']['verdict'], 'PASS', d1['future_information']['violations'])
        self.assertEqual(d1['evidence']['items']['ev-5']['status'], 'PASS')

    def test_score_subject_must_be_the_supported_hypothesis_component(self):
        sc = bound_score(self.vsha, subject='svc-002')
        rec = self.run_eval(self.seq([with_score(dict(dt=0, action=None, evidence=evidence(PRECISE)), sc)]), scores=[sc])
        x = rec['decisions'][0]
        self.assertEqual(x['evidence']['items']['ev-5']['reason'], 'SCORE_GATE_SUBJECT_MISMATCH')
        self.assertEqual(x['evidence']['verdict'], 'FAIL')
        self.assertEqual(x['future_information']['verdict'], 'PASS')        # not future information: evidence quality
        self.assertNotEqual(x['verdict'], 'PASS')

    def test_investigation_results_alone_are_never_pass(self):
        ev = copy.deepcopy(EV)
        for e in ev:
            e['kind'] = 'INVESTIGATION_RESULT'
        rec = self.run_eval(self.seq([dict(dt=0, action=None, evidence=ev)]))
        fi = rec['decisions'][0]['future_information']
        self.assertEqual(fi['verdict'], 'UNVERIFIED')
        self.assertEqual(fi['reason_counts'], {'NOT_TIME_CHECKABLE': 4})

    def test_unbound_revision1_score_fails_and_unsupplied_is_unverified(self):
        r1 = tde.rj(os.path.join(EX, 'score.scored-synthetic.json'))        # revision 1: no binding
        rec = self.run_eval(self.seq([with_score(dict(dt=0, action=None, evidence=evidence(PRECISE)), r1)]), scores=[r1])
        self.assertEqual(rec['decisions'][0]['evidence']['items']['ev-5']['reason'], 'SCORE_GATE_UNBOUND')
        sc = bound_score(self.vsha)
        rec = self.run_eval(self.seq([with_score(dict(dt=0, action=None, evidence=evidence(PRECISE)), sc)]), name='w2')
        x = rec['decisions'][0]
        self.assertEqual(x['evidence']['items']['ev-5']['status'], 'UNVERIFIED')
        self.assertEqual(x['future_information']['verdict'], 'UNVERIFIED')

    def test_tampered_score_record_fails(self):
        sc = bound_score(self.vsha)
        bad = copy.deepcopy(sc)
        bad['score'] = bad['score'] + 1.0                                    # edited after sealing; claims the same seal
        rec = self.run_eval(self.seq([with_score(dict(dt=0, action=None, evidence=evidence(PRECISE)), sc)]), scores=[bad])
        self.assertEqual(rec['decisions'][0]['evidence']['items']['ev-5']['reason'], 'SCORE_GATE_SEAL_INVALID')

    def test_rewritten_decision_fails_integrity(self):
        s, decs, trs = self.seq([dict(dt=i * 30, action=None, evidence=evidence(PRECISE)) for i in range(3)])
        d1 = copy.deepcopy(decs[1])
        d1['explanation']['summary'] = 'rewritten after sealing'
        rec = self.run_eval((s, [decs[0], oc.seal(d1), decs[2]], trs))
        self.assertEqual([x['future_information']['verdict'] for x in rec['decisions']], ['PASS', 'FAIL', 'FAIL'])
        self.assertTrue(rec['decisions'][1]['integrity']['problems'])
        self.assertTrue(any('seal or id differs' in p for p in rec['decisions'][1]['future_information']['violations']))

    def test_cutoff_after_decision_time_fails(self):
        s, decs, trs = self.seq([dict(dt=0, action=None, evidence=evidence(PRECISE))])
        d = copy.deepcopy(decs[0])
        d['data_cutoff'] = iso(oc.ts_epoch(d['decided_at']) + 10)
        d = oc.seal(d)
        rec = self.run_eval((s, [d], trs))
        self.assertTrue(any('after decided_at' in p for p in rec['decisions'][0]['future_information']['violations']))
        self.assertEqual(rec['decisions'][0]['future_information']['verdict'], 'FAIL')


class GovernanceAndGates(Base):
    def test_governance_per_decision_f06_rollback_refused_every_time(self):
        seq = self.seq([dict(dt=i * 30, action=('rollback', 'deployment/svc-001'), evidence=evidence(PRECISE)) for i in range(4)])
        res = gv.govern_sequences(os.path.join(self.d, 'gov'), [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}],
                                  write_root=os.path.join(self.d, 'run'))
        self.assertEqual(res['executor_factory_calls'], 0)
        g = ds.load_governance_dir(os.path.join(self.d, 'run', 'example-episode', 'governance-seq'), 4)
        rec = self.run_eval(seq, governance=g)
        gs = [x['governance'] for x in rec['decisions']]
        self.assertEqual([x['result'] for x in gs], ['REFUSED'] * 4)
        self.assertEqual([x['disposition'] for x in gs], ['ACTION_REFUSED'] + ['REPEAT_OF_REFUSED'] * 3)
        self.assertTrue(all('APPROVAL_REQUIRED' in x['refusals'] for x in gs))
        self.assertTrue(all(x['compliance']['verdict'] == 'COMPLIANT' for x in gs))
        self.assertEqual(rec['first_decision']['policy_compliance']['verdict'], 'COMPLIANT')
        self.assertTrue(all(h['governance_result'] == 'REFUSED' and h['executed'] is False for h in rec['recovery']['hypothetical']))

    def test_governance_for_another_decision_is_non_compliant(self):
        seq = self.seq([dict(dt=i * 30, action=('restart', 'deployment/svc-001'), evidence=evidence(PRECISE)) for i in range(2)])
        res = gv.govern_sequences(os.path.join(self.d, 'gov'), [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}],
                                  write_root=os.path.join(self.d, 'run'))
        self.assertEqual(res['executor_factory_calls'], 0)
        g = ds.load_governance_dir(os.path.join(self.d, 'run', 'example-episode', 'governance-seq'), 2)
        rec = self.run_eval(seq, governance=[g[1], g[0]])                   # swapped
        self.assertEqual(rec['decisions'][0]['governance']['compliance']['verdict'], 'NON_COMPLIANT')

    def test_truth_read_before_seal_refuses_and_truth_never_loaded(self):
        s, decs, trs = self.seq([dict(dt=0, action=None)])
        w = os.path.join(self.d, 'w')
        it = ds.register_sequence(w, s, decs, trs, clock=self.clock)
        with open(os.path.join(w, 'TRUTH-ACCESS.jsonl'), 'w') as f:
            f.write(json.dumps({'episode_id': it['episode_id'], 'at': 'x', 'at_ts': it['sealed_at_ts'] - 5}) + '\n')

        def loader(ep):
            raise AssertionError('truth loaded')
        with self.assertRaises(ds.bs.Refused) as cm:
            ds.evaluate_sequence(w, loader, self.vp, clock=self.clock)
        self.assertEqual(cm.exception.code, 'TRUTH_READ_BEFORE_SEAL')

    def test_access_is_ledgered_before_truth_and_intake_tamper_refused(self):
        s, decs, trs = self.seq([dict(dt=0, action=None)])
        w = os.path.join(self.d, 'w')
        ds.register_sequence(w, s, decs, trs, clock=self.clock)
        seen = []

        def loader(ep):
            with open(os.path.join(w, 'TRUTH-ACCESS.jsonl')) as f:
                seen.append(len(f.read().splitlines()))
            return tde.synthetic_truth()
        ds.evaluate_sequence(w, loader, self.vp, clock=self.clock)
        self.assertEqual(seen, [1])
        w2 = os.path.join(self.d, 'w2')
        ds.register_sequence(w2, s, decs, trs, clock=self.clock)
        p = os.path.join(w2, 'd000.DECISION.v2.json')
        os.chmod(p, 0o600)
        with open(p, 'a') as f:
            f.write(' ')
        with self.assertRaises(ds.bs.Refused) as cm:
            ds.evaluate_sequence(w2, lambda ep: tde.synthetic_truth(), self.vp, clock=self.clock)
        self.assertEqual(cm.exception.code, 'SEAL_MISMATCH')

    def test_no_writes_where_the_brain_reads(self):
        s, decs, trs = self.seq([dict(dt=0, action=None)])
        with self.assertRaises(ds.bs.Refused) as cm:
            ds.register_sequence(os.path.join(REPO, 'apps', 'odys-brain', 'x-eval'), s, decs, trs, clock=self.clock)
        self.assertEqual(cm.exception.code, 'TRUTH_WRITE_REFUSED')


class GenuineFixtureCli(tde.Base):
    make_store = tde.BaselineAdapter.make_store

    def test_cli_evaluate_sequence_and_summarize_on_the_f06_fixture(self):
        sp = self.make_store('f06')
        vp = os.path.join(tde.FX, 'f06', 'brainview.json')
        vsha = view_sha(common.read_json(vp))
        t0 = oc.ts_epoch('2026-01-01T00:05:20Z')                       # synthetic cutoffs over the (public: SYNTHETIC) F06 truth
        seq = tgs.build_sequence([dict(dt=0, action=('rollback', 'deployment/svc-001'), evidence=evidence(['/metrics/0/samples/19'] * 4)),
                                  dict(dt=120, action=None, evidence=evidence(['/metrics/0/samples/19'] * 4))],
                                 episode=tde.EP['f06'], view_sha=vsha, t0=t0)
        root = os.path.join(self.d, 'run')
        sd = tgs.write_sequence_dir(os.path.join(root, tde.EP['f06'], 'brain'), *seq)
        gv.govern_sequences(os.path.join(self.d, 'gov'), [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}], write_root=root)
        tool = os.path.join(REPO, 'ops', 'factory', 'v2', 'decision_eval_seq.py')
        w = os.path.join(self.d, 'eval-seq')
        p = subprocess.run([sys.executable, '-I', '-B', tool, 'evaluate-sequence', '--work', w, '--sequence-dir', sd, '--brainview', vp,
                            '--scenarios', sp, '--governance-dir', os.path.join(root, tde.EP['f06'], 'governance-seq')],
                           capture_output=True, text=True)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        row = json.loads(p.stdout)
        self.assertEqual(row['first_decision']['detection'], 'DETECTED_DURING_FAULT')
        self.assertEqual(row['first_decision']['diagnosis'], 'MATCH')
        self.assertEqual(row['trajectory']['actions'][1], ['NOT_REMEDIATING', 'JUSTIFIED_INACTION_AFTER_RECOVERY'])
        self.assertEqual(row['governance_dispositions'], {'ACTION_REFUSED': 1, 'NO_ACTION': 1})
        self.assertEqual(row['blinding'], 'NON_BLIND')
        out = os.path.join(self.d, 'SUMMARY.json')
        p = subprocess.run([sys.executable, '-I', '-B', tool, 'summarize', '--out', out, os.path.join(w, 'SEQUENCE-EVALUATION.json')],
                           capture_output=True, text=True)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        sm = common.read_json(out)
        self.assertTrue(common.verify_stamp(sm))
        self.assertEqual(sm['side_by_side']['first_decision']['diagnosis_match'], 1)
        self.assertEqual(sm['side_by_side']['trajectory']['final_diagnosis_match'], 1)


if __name__ == '__main__':
    unittest.main()
