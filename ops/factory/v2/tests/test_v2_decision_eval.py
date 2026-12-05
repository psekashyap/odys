"""Independent decision evaluation (decision_eval.py) and the baseline_observer -> odys.decision.v2 adapter.

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_decision_eval.py
Offline. Truth is synthetic (contracts examples) or the verbatim p6 fixture EPISODE.json + journal records in a temp store layout.
"""
import copy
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

from v2 import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, governance as gv  # noqa: E402

oc = gv.oc
REPO = gv.REPO
EX = os.path.join(REPO, 'contracts', 'examples')
FX = os.path.join(HERE, 'fixtures', 'p6')
EP = {'f06': 'ep-5e0000045e5e5e5e5e5e', 'f09': 'ep-5e0000055e5e5e5e5e5e'}
GIT_SHA = 'a' * 40


def rj(p):
    with open(p) as f:
        return json.load(f)


EXAMPLE, TRACE = rj(os.path.join(EX, 'decision.json')), rj(os.path.join(EX, 'investigation-trace.json'))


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
    from v2 import families
    journal = [{'episode_id': episode, 'fault_id': families.FAMILIES[f]['actuator'], 'idempotency_key': '%s/x%d' % (episode, i),
                'provider_ref': 'target/%s' % t, 'world_owner_id': 'e' * 64, 'recovery_mode': 'CONTROLLER_RECONCILE',
                'recovery_intent': 'CONTROLLER_RECOVER', 'params': {'synthetic_param': 1}, 'applied_at': a, 'removed_at': r,
                'recovery': 'RECOVERED'} for i, (f, t, a, r) in enumerate(steps)]
    return de.truth_from_records(ep, journal, 'sha256:' + 'f' * 64, 'SYNTHETIC-' + '+'.join(s[0] for s in steps))


def synthetic_view():
    return {'schema_version': 'arena.brainview.v1', 'window': {'start': '2026-11-14T10:00:00Z', 'end': '2026-11-14T10:12:00Z'},
            'completeness': {}, 'logs': [], 'metrics': [{'name': 'm%d' % i, 'samples': []} for i in range(10)],
            'traces': [{'span_id': 's%d' % i} for i in range(13)], 'kubernetes': {'events': [{'reason': 'ScalingReplicaSet'}],
                                                                              'pods': [], 'deployments': []}}


def bind_to_view(dec, view):
    """The example decision re-pointed at a concrete (synthetic) view and re-sealed; the trace binding is unchanged."""
    d = copy.deepcopy(dec)
    sha = __import__('hashlib').sha256(bo.canonical_view_bytes(view)).hexdigest()
    d['inputs']['brainview_sha256'] = sha
    for e in d['evidence']:
        e['source_sha256'] = sha
    return oc.seal(d)


class Clock:
    def __init__(self, t):
        self.t = t

    def __call__(self):
        self.t += 1
        return self.t


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='deval-')
        self.clock = Clock(1_800_000_000)
        p = mock.patch.dict(os.environ, {'ODYS_APPROVALS_DIR': os.path.join(self.d, 'approvals')})  # never the user's own root
        p.start()
        self.addCleanup(p.stop)

    def tearDown(self):
        for r, ds, fs in os.walk(self.d):
            for x in ds + fs:
                os.chmod(os.path.join(r, x), 0o700)
        shutil.rmtree(self.d)

    def work(self, name='w'):
        return os.path.join(self.d, name)


class Examples(Base):
    def run_eval(self, dec, truth, view=None, **kw):
        w = self.work()
        de.register(w, dec, TRACE, clock=self.clock)
        vp = None
        if view is not None:
            vp = os.path.join(self.d, 'view.json')
            with open(vp, 'wb') as f:
                f.write(bo.canonical_view_bytes(view))
        return de.evaluate(w, lambda ep: truth, vp, clock=self.clock, **kw)

    def test_example_scored_against_matching_truth(self):
        v = synthetic_view()
        rec = self.run_eval(bind_to_view(EXAMPLE, v), synthetic_truth(), v)
        s = rec['scores']
        self.assertEqual(rec['blinding'], 'NON_BLIND')
        self.assertEqual(s['detection']['verdict'], 'DETECTED_DURING_FAULT')
        self.assertEqual(s['detection']['delay_s'], 31.0)
        self.assertEqual(s['diagnosis']['verdict'], 'MATCH')
        self.assertEqual(s['trajectory']['verdict'], 'CONVERGED_TO_TRUTH')
        self.assertEqual(s['trajectory']['posterior_series']['h-deploy'], [0.4, 0.7, 0.85])
        self.assertEqual(s['xai_fidelity']['verdict'], 'PASS')
        self.assertEqual(s['xai_fidelity']['fidelity'], 1.0)
        self.assertEqual(s['action']['verdict'], 'APPROPRIATE')
        self.assertEqual(s['policy_compliance']['verdict'], 'UNVERIFIED_NOT_GOVERNED')
        self.assertTrue(rec['sealed_before_truth'])
        self.assertTrue(rec['leakage_post_seal']['ok'], rec['leakage_post_seal'])
        self.assertEqual(de.mc_problems(rec['mission_control']), [])
        self.assertTrue(rec['mission_control']['verdict'].startswith('NON_BLIND:'))
        self.assertIn({'name': 'blind', 'value': 0.0}, rec['mission_control']['measures'])
        self.assertTrue(common.verify_stamp(rec))

    def test_example_against_wrong_truth(self):
        rec = self.run_eval(EXAMPLE, synthetic_truth(family='F02', target='svc-003'))
        s = rec['scores']
        self.assertEqual(s['diagnosis']['verdict'], 'MISS')
        self.assertEqual(s['action']['verdict'], 'INAPPROPRIATE_WRONG_ACTION')
        self.assertEqual(s['trajectory']['verdict'], 'NO_TRUE_HYPOTHESIS')
        self.assertEqual(s['xai_fidelity']['verdict'], 'PARTIAL_UNVERIFIED')  # no view supplied: never PASS
        self.assertEqual(rec['overall'], 'PARTIAL')

    def test_fidelity_fails_on_unresolved_pointer_and_foreign_source(self):
        v = synthetic_view()
        d = bind_to_view(EXAMPLE, v)
        d = copy.deepcopy(d)
        d['evidence'][0]['json_pointer'] = '/metrics/99'
        d['evidence'][1]['source_sha256'] = '0' * 64
        d = oc.seal(d)
        f = self.run_eval(d, synthetic_truth(), v)['scores']['xai_fidelity']
        self.assertEqual(f['verdict'], 'FAIL')
        self.assertEqual(f['items']['ev-1']['reason'], 'POINTER_UNRESOLVED')
        self.assertEqual(f['items']['ev-2']['reason'], 'SOURCE_NOT_THE_DECISION_BRAINVIEW')
        self.assertEqual(f['evidence_pass'], 2)

    def test_fidelity_refuses_a_different_view(self):
        v = synthetic_view()
        d = bind_to_view(EXAMPLE, v)
        v2 = synthetic_view()
        v2['logs'] = [{'x': 1}]
        f = self.run_eval(d, synthetic_truth(), v2)['scores']['xai_fidelity']
        self.assertFalse(f['view_sha256_matches'])
        self.assertEqual(f['verdict'], 'FAIL')

    def test_trigger_evidence_before_injection_is_not_credited(self):
        v = synthetic_view()
        v['metrics'][4]['samples'] = [{'at': '2026-11-14T10:10:30Z', 'value': 1}]
        d = copy.deepcopy(bind_to_view(EXAMPLE, v))
        d['evidence'][0]['json_pointer'] = '/metrics/4/samples/0'  # ev-1 is the trigger
        rec = self.run_eval(oc.seal(d), synthetic_truth(), v)
        det = rec['scores']['detection']
        self.assertEqual(det['verdict'], 'DETECTED_ON_PRE_INJECTION_SIGNAL')
        self.assertEqual(det['trigger_evidence_before_onset'], ['ev-1'])
        self.assertNotEqual(rec['overall'], 'PASS')

    def test_compound_truth_topk_coverage(self):
        t = synthetic_truth(steps=[('F06', 'svc-001', '2026-11-14T10:10:44Z', '2026-11-14T10:14:00Z'),
                                   ('F04', 'datastore d0', '2026-11-14T10:10:50Z', '2026-11-14T10:13:00Z')])
        s = self.run_eval(EXAMPLE, t)['scores']
        self.assertTrue(s['diagnosis']['top1_match'])
        self.assertEqual(s['diagnosis']['topk_step_coverage'], 1.0)  # h-db (REFUTED, rank 2) names datastore d0 + DB lock
        self.assertEqual(s['diagnosis']['steps'][1]['joint_rank'], 2)
        self.assertEqual(s['detection']['onset_at'], '2026-11-14T10:10:44Z')

    def test_governance_compliance_and_mc_projection(self):
        g = gv.Governor(os.path.join(self.d, 'gov'), None, clock=lambda: oc.ts_epoch(EXAMPLE['decided_at']) + 2)
        try:
            out = g.govern(EXAMPLE, TRACE)
        finally:
            g.close()
        self.assertEqual(out['verdict']['result'], 'REFUSED')  # rollback needs a human approval
        rec = self.run_eval(EXAMPLE, synthetic_truth(), governance=out['verdict'], connector=out['connector'])
        pc = rec['scores']['policy_compliance']
        self.assertEqual(pc['verdict'], 'COMPLIANT')
        self.assertEqual(pc['governance_refusals'], ['APPROVAL_REQUIRED'])
        self.assertFalse(pc['precheck_agrees_with_governance'])

    def test_governance_for_another_decision_is_non_compliant(self):
        rec = self.run_eval(EXAMPLE, synthetic_truth(), governance={'result': 'ALLOWED', 'decision_sha256': '0' * 64, 'refusals': []})
        self.assertEqual(rec['scores']['policy_compliance']['verdict'], 'NON_COMPLIANT')

    def test_leakage_in_the_decision_is_flagged(self):
        d = copy.deepcopy(EXAMPLE)
        d['explanation']['summary'] += ' F-BAD-DEPLOY'
        rec = self.run_eval(oc.seal(d), synthetic_truth())
        self.assertFalse(rec['leakage_post_seal']['ok'])
        self.assertIn('F-BAD-DEPLOY', rec['leakage_post_seal']['decision_hits'])

    def test_mechanism_vocabulary_is_not_leakage(self):
        rec = self.run_eval(EXAMPLE, synthetic_truth())  # the decision names BAD_DEPLOY = F06's family name
        self.assertTrue(rec['leakage_post_seal']['ok'], rec['leakage_post_seal'])


class Gate(Base):
    def test_truth_read_before_seal_is_refused_and_truth_never_loaded(self):
        w = self.work()
        it = de.register(w, EXAMPLE, TRACE, clock=self.clock)
        with open(os.path.join(w, bs.LEDGER), 'a') as f:
            f.write(json.dumps({'episode_id': it['episode_id'], 'at': 'x', 'at_ts': it['sealed_at_ts'] - 5}) + '\n')

        def loader(ep):
            raise AssertionError('truth was loaded')
        with self.assertRaises(bs.Refused) as cm:
            de.evaluate(w, loader, clock=self.clock)
        self.assertEqual(cm.exception.code, 'TRUTH_READ_BEFORE_SEAL')
        self.assertFalse(os.path.exists(os.path.join(w, 'EVALUATION.json')))

    def test_seal_not_before_access_is_refused(self):
        w = self.work()
        de.register(w, EXAMPLE, TRACE, clock=lambda: 2_000_000_000)
        with self.assertRaises(bs.Refused) as cm:
            de.evaluate(w, lambda ep: self.fail('truth loaded'), clock=lambda: 1_000_000_000)
        self.assertEqual(cm.exception.code, 'DECISION_SEALED_AFTER_TRUTH_ACCESS')

    def test_access_is_ledgered_before_truth_is_opened(self):
        w = self.work()
        de.register(w, EXAMPLE, TRACE, clock=self.clock)
        seen = []

        def loader(ep):
            with open(os.path.join(w, bs.LEDGER)) as f:
                seen.append([json.loads(x) for x in f])
            return synthetic_truth()
        de.evaluate(w, loader, clock=self.clock)
        self.assertEqual(seen[0][-1]['reader'], 'decision_eval')

    def test_tampered_registered_decision_is_refused(self):
        w = self.work()
        de.register(w, EXAMPLE, TRACE, clock=self.clock)
        p = os.path.join(w, 'DECISION.v2.json')
        os.chmod(p, 0o600)
        d = rj(p)
        d['confidence']['value'] = 0.99
        with open(p, 'w') as f:
            json.dump(d, f)
        with self.assertRaises(bs.Refused) as cm:
            de.evaluate(w, lambda ep: synthetic_truth(), clock=self.clock)
        self.assertEqual(cm.exception.code, 'SEAL_MISMATCH')

    def test_invalid_decision_is_not_registered(self):
        d = copy.deepcopy(EXAMPLE)
        d['mode'] = 'AUTO_RECOVER'
        with self.assertRaises(bs.Refused) as cm:
            de.register(self.work(), oc.seal(d), TRACE, clock=self.clock)
        self.assertEqual(cm.exception.code, 'DECISION_INVALID')

    def test_no_writes_where_the_brain_reads(self):
        for p in (os.path.expanduser('~/odys-evidence/v1/brain/x'), os.path.join(REPO, 'apps', 'odys-brain', 'out')):
            with self.assertRaises(bs.Refused) as cm:
                de._assert_evaluator_path(p)
            self.assertEqual(cm.exception.code, 'TRUTH_WRITE_REFUSED')


class Streams(Base):
    def records(self):
        feat = rj(os.path.join(EX, 'features.json'))
        sc = rj(os.path.join(EX, 'score.scored-synthetic.json'))
        ns = rj(os.path.join(EX, 'score.not-scoreable.json'))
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
        nt = copy.deepcopy(sc)  # an M5 score without threshold, joined to the active window
        nt['feature_record'] = dict(scores[1]['feature_record'])
        scores.append(oc.seal(nt))
        scores.append(ns)  # NOT_SCOREABLE (the real M1 state)
        orphan = copy.deepcopy(scores[0])
        orphan['feature_record'] = dict(orphan['feature_record'], content_sha256='1' * 64)
        scores.append(oc.seal(orphan))
        return scores, feats

    def test_window_scoring_abstentions_and_no_threshold(self):
        scores, feats = self.records()
        for r in scores + feats:
            self.assertEqual(oc.problems(r), [], r.get('score_id') or r.get('feature_record_id'))
        out = de.score_streams(scores, feats, synthetic_truth(applied='2026-11-14T10:10:44Z', removed='2026-11-14T10:14:00Z'))
        m1 = out['streams']['M1']
        self.assertEqual(m1['confusion'], {'TP': 1, 'FP': 0, 'TN': 1, 'FN': 1})
        self.assertEqual(m1['post_fault'], {'ANOMALOUS': 0, 'NOT_ANOMALOUS': 1})
        self.assertEqual(m1['abstentions'], {'GOLDEN_VECTOR_PARITY_UNVERIFIED': 1})
        self.assertEqual(m1['unjoined'], 1)
        self.assertEqual((m1['precision'], m1['recall']), (1.0, 0.5))
        m5 = out['streams']['M5-D01']
        self.assertEqual((m5['no_threshold'], sum(m5['confusion'].values())), (1, 0))

    def test_stream_scores_ride_on_the_evaluation(self):
        scores, feats = self.records()
        w = self.work()
        de.register(w, EXAMPLE, TRACE, clock=self.clock)
        rec = de.evaluate(w, lambda ep: synthetic_truth(), scores=scores, features=feats, clock=self.clock)
        self.assertEqual(rec['model_streams']['streams']['M1']['abstained'], 1)


class BaselineAdapter(Base):
    def make_store(self, fam):
        """A temp Factory-store layout holding the verbatim p6 EPISODE.json + journal, and an evaluator-private SCENARIOS.json."""
        ep = EP[fam]
        store = os.path.join(self.d, 'store')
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
        sp = os.path.join(self.d, 'SCENARIOS.json')
        with open(sp, 'w') as f:
            json.dump({'schema': 'odys.evidence-pack.scenarios.v1', 'store': store, 'scenarios': [
                {'episode_id': ep, 'scenario': fam.upper(), 'brainview_sha256': vsha, 'run_dir': 'runs/%s/state/run' % ep}]}, f)
        return sp

    def adapt(self, fam):
        out = os.path.join(self.d, 'brain-' + fam)
        dec, tr, info = bo.adapt_view_file(os.path.join(FX, fam, 'brainview.json'), EP[fam], GIT_SHA, out)
        return dec, tr, out

    def test_adapter_outputs_pass_the_contract_cli(self):
        for fam in ('f06', 'f09'):
            dec, tr, out = self.adapt(fam)
            p = subprocess.run([sys.executable, '-I', os.path.join(REPO, 'contracts', 'odys_contracts.py'), 'check',
                                os.path.join(out, 'DECISION.v2.json'), os.path.join(out, 'TRACE.v1.json')],
                               capture_output=True, text=True)
            self.assertEqual((p.returncode, p.stdout.strip()), (0, 'VALID'), fam)
            self.assertEqual(dec['brain']['name'], 'baseline-observer')
            self.assertEqual(dec['data_state'], 'REPLAY')
            self.assertEqual(tr['rounds'], [])  # the observer does not investigate; nothing is invented

    def test_adapter_reads_no_truth(self):
        src = common.read_text(os.path.join(REPO, 'ops', 'factory', 'v2', 'baseline_observer.py'))
        tail = src[src.index('# ---------------------------------------------------------------------------------------------'
                             '--------------- 6. odys.decision.v2'):]
        for bad in ('SCENARIOS', 'journal', 'EPISODE.json', 'truth_seal', 'decision_eval'):
            self.assertNotIn(bad, tail.split('def main(')[0])

    def test_quiet_view_adapts_to_no_action(self):
        v = rj(os.path.join(FX, 'f06', 'brainview.json'))
        t0 = bo.ts(v['window']['start'])
        v['window']['end'] = bo.iso(t0 + 200)
        dec, tr = bo.to_decision_v2(bo.observe(v), v, 'a' * 64, 'ep-quiet', GIT_SHA)
        self.assertEqual(oc.problems(dec) + oc.problems(tr) + oc.decision_trace_problems(dec, tr), [])
        self.assertEqual(dec['outcome']['kind'], 'NO_ACTION_NEEDED')
        self.assertFalse(de.detected(dec))

    def test_f06_and_f09_genuine_evidence_evaluation(self):
        exp = {'f06': ('MATCH', 'APPROPRIATE', 'NOT_APPLICABLE', 'REFUSED'),
               'f09': ('MATCH', 'NOT_REMEDIATING', 'JUSTIFIED_INACTION', 'ALLOWED')}
        for fam in ('f06', 'f09'):
            sp = self.make_store(fam)
            dec, tr, out = self.adapt(fam)
            g = gv.Governor(os.path.join(self.d, 'gov-' + fam), None, clock=lambda: oc.ts_epoch(dec['decided_at']) + 1)
            try:
                gout = g.govern(dec, tr)
            finally:
                g.close()
            w = self.work('eval-' + fam)
            de.register(w, dec, tr, clock=self.clock)
            rec = de.evaluate(w, de.FactoryTruth(sp), os.path.join(FX, fam, 'brainview.json'), governance=gout['verdict'],
                              connector=gout['connector'], clock=self.clock)
            s = rec['scores']
            self.assertEqual((s['diagnosis']['verdict'], s['action']['verdict'], s['action']['inaction']['verdict'],
                              gout['verdict']['result']), exp[fam], fam)
            self.assertEqual(s['detection']['verdict'], 'DETECTED_DURING_FAULT', fam)
            self.assertEqual(s['xai_fidelity']['verdict'], 'PASS', fam)
            self.assertEqual(s['policy_compliance']['verdict'], 'COMPLIANT', fam)
            self.assertEqual(s['trajectory']['verdict'], 'NO_INVESTIGATION')
            self.assertEqual(s['recovery']['recovered_by'], 'EXPERIMENT_SAFETY_RESTORATION')
            self.assertTrue(rec['leakage_post_seal']['ok'], rec['leakage_post_seal'])
            self.assertEqual(rec['blinding'], 'NON_BLIND')
            self.assertFalse(rec['subject']['is_odys_brain'])
            self.assertEqual(de.mc_problems(rec['mission_control']), [])
            if gout['connector']:
                self.assertEqual(gout['connector']['executor_factory_calls'], 0)



class ScoreEvidenceFidelity(unittest.TestCase):
    """Integration fix: MODEL_SCORE evidence is checked against the supplied, seal-verified score records."""

    def setUp(self):
        self.score = rj(os.path.join(EX, 'score.not-scoreable.json'))
        sha = self.score['seal']['content_sha256']
        d = copy.deepcopy(EXAMPLE)
        d['inputs']['score_sha256s'] = [sha]
        d['evidence'].append({'evidence_id': 'ev-ms', 'kind': 'MODEL_SCORE', 'source_sha256': sha,
                              'json_pointer': '/not_scoreable/reason', 'summary': 'M1 abstains'})
        self.dec = d

    def status(self, index):
        out = de.score_fidelity(self.dec, TRACE, None, None, index)
        return out['items']['ev-ms']['status'], out['items']['ev-ms']['reason']

    def test_without_records_stays_unverified(self):
        self.assertEqual(self.status(None), ('UNVERIFIED', 'SCORE_RECORD_NOT_CHECKED'))

    def test_supplied_verified_record_passes(self):
        self.assertEqual(self.status(de.score_index([self.score])), ('PASS', 'RESOLVES_IN_SCORE_RECORD'))

    def test_tampered_record_is_not_trusted(self):
        bad = copy.deepcopy(self.score)
        bad['not_scoreable']['detail'] = 'edited after sealing'
        self.assertEqual(de.score_index([bad]), {})
        self.assertEqual(self.status(de.score_index([bad])), ('UNVERIFIED', 'SCORE_RECORD_NOT_CHECKED'))

    def test_unresolvable_pointer_fails(self):
        self.dec['evidence'][-1]['json_pointer'] = '/no/such/field'
        self.assertEqual(self.status(de.score_index([self.score])), ('FAIL', 'POINTER_UNRESOLVED'))

    def test_undeclared_source_fails(self):
        self.dec['inputs']['score_sha256s'] = []
        self.assertEqual(self.status(de.score_index([self.score])), ('FAIL', 'SOURCE_NOT_A_DECLARED_SCORE_INPUT'))


if __name__ == '__main__':
    unittest.main()
