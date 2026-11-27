"""live_eval: the evaluator consumes live, time-bound Brain decisions through the unchanged decision_eval (stdlib, offline)."""
import copy
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory', 'v2', 'tests'))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
sys.path.insert(0, HERE)
import live_eval  # noqa: E402
import test_v2_decision_eval as tde  # noqa: E402

bo, oc = tde.bo, tde.oc


class LiveEvalTest(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-live-eval-')
        self.obs, self.live, self.out = (os.path.join(self.d, x) for x in ('obs', 'lane/example-episode', 'out'))
        for p in (self.obs, self.live, self.out):
            os.makedirs(p)
        self.clock = tde.Clock(1_900_000_000)

    def tearDown(self):
        for r, ds, fs in os.walk(self.d):
            for x in ds + fs:
                os.chmod(os.path.join(r, x), 0o700)
        shutil.rmtree(self.d)

    def put(self, seq, end, decided_at=None, data_state='LIVE', status='OK', tamper=None, five=False, mut5=None, models=None):
        view = tde.synthetic_view()
        view['window'] = {'start': '2026-11-14T10:00:00Z', 'end': end}
        t0, te = live_eval._instant('2026-11-14T10:00:00Z') // 1000, live_eval._instant(end) // 1000
        series = lambda lo, step: [{'name': 'downstream_calls_total', 'service': 'svc-a', 'call_slot': 'c0', 'outcome': 'ok',  # noqa: E731
                                    'samples': [{'at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t)), 'value': 3 * (t - 1763114385)}
                                                for t in range(lo, te + 1, step)]}]
        view['metrics'] = series(t0, 15)
        vb = bo.canonical_view_bytes(view)
        name = 'live-%04d.brainview.json' % seq
        with open(os.path.join(self.live, name), 'wb') as f:
            f.write(vb)
        line = {'seq': seq, 'window': view['window'], 'file': name, 'sha256': hashlib.sha256(vb).hexdigest()}
        if five:        # the window's BRAIN_5S view: what the models and the Brain read
            view = copy.deepcopy(view)
            view['window']['metrics_from'] = '2026-11-14T09:59:45Z'
            view['metrics'] = series(t0 - 15, 5)
            if mut5:
                mut5(view)
            b5 = bo.canonical_view_bytes(view)
            n5 = 'live-%04d.brainview-5s.json' % seq
            with open(os.path.join(self.live, n5), 'wb') as f:
                f.write(b5)
            line['brain_5s'] = {'file': n5, 'sha256': hashlib.sha256(b5).hexdigest()}
            line['window'] = {k: v for k, v in view['window'].items() if k != 'metrics_from'}
        with open(os.path.join(self.live, 'LIVE-INDEX.jsonl'), 'a') as f:
            f.write(json.dumps(line) + '\n')
        dec = copy.deepcopy(tde.EXAMPLE)
        dec['data_state'], dec['decided_at'] = data_state, decided_at or end
        dec = tde.bind_to_view(dec, view)
        if models is not None:          # SHADOW score + feature records of this view, cited by the decision as MODEL_SCORE
            dec = self.models(seq, view, dec, end, models)
        bd = os.path.join(self.obs, '%04d' % seq, 'brain')
        os.makedirs(bd)
        for n, doc in (('decision.json', dec), ('trace.json', tde.TRACE)):
            with open(os.path.join(bd, n), 'w') as f:
                json.dump(doc, f)
        rec = {'schema': 'odys.live-observation.v1', 'episode_ref': 'example-episode', 'seq': seq, 'status': status, 'window': line['window'],
               'view': {'file': name, 'sha256': line['sha256']},
               'brain': {'decision_sha256': live_eval._sha(os.path.join(bd, 'decision.json'))},
               'governance': {'result': 'REFUSED', 'executed': False}}
        if five:
            rec['view_used'], rec['view_5s'] = '5s', dict(line['brain_5s'], status='USED', cadence='5s', profile='BRAIN_5S')
        if tamper:
            tamper(rec)
        op = os.path.join(self.obs, '%04d' % seq, 'OBSERVATION.json')
        with open(op, 'w') as f:
            json.dump(rec, f)
        with open(os.path.join(self.obs, 'LIVE-OBSERVER.jsonl'), 'a') as f:
            f.write(json.dumps({'seq': seq, 'status': status, 'observation': os.path.relpath(op, self.obs),
                                'sha256': live_eval._sha(op)}) + '\n')

    def models(self, seq, view, dec, end, muts):
        vsha = hashlib.sha256(bo.canonical_view_bytes(view)).hexdigest()
        ex = os.path.join(REPO, 'contracts', 'examples')
        md = os.path.join(self.obs, '%04d' % seq, 'models')
        os.makedirs(os.path.join(md, 'scores'))
        os.makedirs(os.path.join(md, 'features'))
        d = copy.deepcopy(dec)
        d['inputs']['score_sha256s'], d['inputs']['feature_record_sha256s'] = [], []
        to = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(live_eval._instant(end) // 1000 - 15))
        frm = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(live_eval._instant(end) // 1000 - 30))
        for i, mut in enumerate(muts):
            with open(os.path.join(ex, 'features.json')) as f:
                fr = json.load(f)
            with open(os.path.join(ex, 'score.scored-synthetic.json')) as f:
                sc = json.load(f)
            fr = {k: v for k, v in fr.items() if k != 'seal'}
            fr.update(data_state='LIVE', feature_record_id='fr-%d-%d' % (seq, i), subject={'kind': 'SERVICE', 'id': 'svc-a'})
            fr['source'] = dict(fr['source'], episode_ref='example-episode', sha256=vsha, observed_through=to)
            fr['window'] = dict(fr['window'], **{'from': frm, 'to': to})
            fr = oc.seal(fr)
            sc = {k: v for k, v in sc.items() if k != 'seal'}
            sc.update(data_state='LIVE', score_id='sc-%d-%d' % (seq, i),
                      feature_record=dict(sc['feature_record'], content_sha256=fr['seal']['content_sha256'],
                                          feature_record_id=fr['feature_record_id']),
                      binding={'brainview_sha256': vsha, 'episode_ref': 'example-episode', 'subject': {'kind': 'SERVICE', 'id': 'svc-a'},
                               'window': {'from': frm, 'to': to}, 'observed_through': to})
            sc = oc.seal(sc)
            sc, fr = mut(sc, fr) if mut else (sc, fr)
            for sub, r, n in (('scores', sc, 'sc'), ('features', fr, 'fr')):
                with open(os.path.join(md, sub, '%s-%d.json' % (n, i)), 'w') as f:
                    json.dump(r, f)
            d['inputs']['score_sha256s'].append(sc['seal']['content_sha256'])
            d['evidence'].append({'evidence_id': 'ev-m%d' % i, 'kind': 'MODEL_SCORE', 'json_pointer': '/score',
                                  'source_sha256': sc['seal']['content_sha256'], 'summary': 'SHADOW model score'})
        return oc.seal({k: v for k, v in d.items() if k != 'seal'})

    def ledger(self, seq_decisions, tamper=None):
        """A governance ledger (and connector audit) in the live observer's layout, hash-chained as connector.engine does."""
        eng = live_eval.eng
        g = os.path.join(self.obs, '_governance')
        os.makedirs(os.path.join(g, 'connector', 'observe', 'state'), exist_ok=True)

        def chain(path, entries):
            prev = eng.GENESIS
            with open(path, 'w') as f:
                for n, e in enumerate(entries, 1):
                    e = dict(e, seq=n, prev=prev)
                    e['sha256'] = live_eval.common.sha256_obj(e)
                    prev = e['sha256']
                    f.write(json.dumps(e) + '\n')
            return prev
        head = chain(os.path.join(g, 'connector', 'observe', 'state', 'AUDIT.jsonl'), [{'kind': 'REQUEST'}])
        entries = []
        for seq, (dec, extra) in sorted(seq_decisions.items()):
            v = {'schema': 'odys.governance.verdict.v1', 'decision_id': dec['decision_id'], 'result': 'ALLOWED',
                 'disposition': 'ACTION_ALLOWED', 'effective_mode': 'OBSERVE', 'decision_sha256': dec['seal']['content_sha256'],
                 'refusals': [], 'approval_sha256': None, 'execution': 'NEVER',
                 'rules': [{'rule': 'APPROVAL_REQUIRED', 'result': 'NOT_APPLICABLE'}]}
            v.update(extra.get('verdict', {}))
            entries.append({'kind': 'VERDICT', 'decision_id': dec['decision_id'],
                            'verdict': v if extra.get('unstamped') else live_eval.common.stamp(v)})
            entries.append({'kind': 'CONNECTOR', 'decision_id': dec['decision_id'], 'verdict_ref': None,
                            'connector': dict({'mode': 'OBSERVE', 'status': 'ACCEPTED', 'final_outcome': 'RECORDED_OBSERVE_ONLY',
                                               'executed': False, 'executor_factory_calls': 0, 'reasons': ['MODE_OBSERVE'],
                                               'connector_audit_head': head}, **extra.get('connector', {}))})
        out = []
        for n, e in enumerate(entries, 1):          # the CONNECTOR entry references the VERDICT entry before it
            out.append(e)
        prev, lines = eng.GENESIS, []
        for n, e in enumerate(out, 1):
            e = dict(e, seq=n, prev=prev)
            if e['kind'] == 'CONNECTOR':
                e['verdict_ref'] = {'seq': n - 1, 'sha256': prev}
            e['sha256'] = live_eval.common.sha256_obj(e)
            prev = e['sha256']
            lines.append(e)
        if tamper:
            tamper(lines)
        with open(os.path.join(g, 'GOVERNANCE-LEDGER.jsonl'), 'w') as f:
            f.writelines(json.dumps(e) + '\n' for e in lines)

    def observed(self, seq):
        with open(os.path.join(self.obs, '%04d' % seq, 'brain', 'decision.json')) as f:
            return json.load(f)

    def run_eval(self, science=None, truth=None, audit=None, adoption=None):
        t = truth or tde.synthetic_truth()
        return live_eval.evaluate(self.obs, self.live, self.out, live_eval.live_truth(lambda ep: t), science, clock=self.clock,
                                  audit=audit, r2_adoption_path=adoption)

    def audit(self, outcome=True, episode='example-episode', bad_bind=False):
        d = os.path.join(self.d, 'audit', 'example-episode')
        os.makedirs(d)
        pre = {'schema': 'odys.pre-intervention.v1', 'episode_id': episode, 'fault_id': 'F-ERROR-RATE', 'namespace': 'arena-x',
               'target': 'svc-b', 'action': 'restart_workload', 'effect_status': 'OBSERVED', 'recorded_at': '2026-11-14T10:12:10Z',
               'authority': {'decision_id': 'dec-1', 'verdict_sha256': 'a' * 64, 'grant_sha256': 'b' * 64}}
        with open(os.path.join(d, 'PRE-INTERVENTION.json'), 'w') as f:
            json.dump(pre, f)
        if outcome:
            o = {'schema': 'odys.intervention-outcome.v1', 'episode_id': episode, 'outcome': 'SUCCEEDED', 'interrupted': False,
                 'pre_intervention_sha256': '0' * 64 if bad_bind else live_eval._sha(os.path.join(d, 'PRE-INTERVENTION.json')),
                 'started_at': '2026-11-14T10:12:15Z', 'finished_at': '2026-11-14T10:12:20Z'}
            with open(os.path.join(d, 'INTERVENTION-OUTCOME.json'), 'w') as f:
                json.dump(o, f)
        return d

    def test_live_decisions_are_scored_on_their_own_views_and_six_results_stay_apart(self):
        self.put(1, '2026-11-14T10:11:30Z', decided_at='2026-11-14T10:11:55Z')   # the example opens its incident at 10:11:15
        self.put(2, '2026-11-14T10:12:00Z')            # during the fault
        rec = self.run_eval()
        self.assertEqual(rec['live_decisions'], 2)
        self.assertEqual([x['phase'] for x in rec['decisions']], ['DURING_FAULT', 'DURING_FAULT'])
        self.assertEqual([x['leakage'] for x in rec['decisions']], ['CLEAN', 'CLEAN'])
        self.assertEqual(rec['detection']['by_seq'], 1)
        self.assertEqual(live_eval.phase('2026-11-14T10:10:30Z', [{'applied_at': '2026-11-14T10:10:44Z', 'removed_at': None}]),
                         'PRE_INJECTION')
        self.assertTrue(all(x['sealed_before_truth'] for x in rec['decisions']))
        self.assertEqual(rec['episode_validity'], 'VALID')
        self.assertEqual(rec['fault_evidence'], 'OBSERVED')
        self.assertIn('verdict', rec['detection'])
        self.assertEqual(rec['qualification'], 'NOT_QUALIFIED (no Q1/Q2 record supplied)')
        self.assertTrue(rec['training'].startswith('NOT_TRAINABLE'))
        self.assertEqual(rec['action']['handoff_requests'], 0)
        self.assertTrue(os.path.isfile(os.path.join(self.out, '0002', 'EVALUATION.json')))

    def test_a_valid_episode_is_never_qualified_or_trainable_without_q2_admit(self):
        self.put(1, '2026-11-14T10:12:00Z')
        rec = self.run_eval(science={'q2': {'verdict': 'REFUSE', 'reasons': ['NO_PROSPECTIVE_REGISTRATION']}, 'training_use': 'NONE'})
        self.assertEqual(rec['episode_validity'], 'VALID')
        self.assertEqual(rec['qualification'], 'NOT_QUALIFIED (Q2 REFUSE: NO_PROSPECTIVE_REGISTRATION)')
        self.assertEqual(rec['training'], 'NONE')

    def test_a_decision_on_the_5s_view_is_scored_on_that_view_and_bound_to_its_index_line(self):
        self.put(1, '2026-11-14T10:12:00Z', five=True)
        self.put(2, '2026-11-14T10:12:30Z', five=True, tamper=lambda r: r['view_5s'].update(sha256='0' * 64))
        self.put(3, '2026-11-14T10:13:00Z', five=True, tamper=lambda r: r.update(view_used='15s'))   # decided on 5 s, says 15 s
        rec = self.run_eval()
        self.assertEqual([(x['seq'], x['view_used']) for x in rec['decisions']], [(1, '5s')])
        why = {x['seq']: x['refusal'] for x in rec['refused_records']}
        self.assertIn('5 s view the observation used', why[2])
        self.assertIn('names another view', why[3])

    def test_an_intervened_episode_is_labelled_and_never_qualified_or_trainable(self):
        self.put(1, '2026-11-14T10:12:00Z')
        self.put(2, '2026-11-14T10:12:30Z')        # after the action started (10:12:15)
        rec = self.run_eval(science={'q2': {'verdict': 'ADMIT', 'reasons': []}, 'training_use': 'ADMISSIBLE'}, audit=self.audit())
        self.assertEqual([x['phase'] for x in rec['decisions']], ['DURING_FAULT', 'AFTER_INTERVENTION'])
        iv = rec['action']['intervention']
        self.assertEqual((iv['action'], iv['target'], iv['outcome'], iv['authority']['decision_id']),
                         ('restart_workload', 'svc-b', 'SUCCEEDED', 'dec-1'))
        self.assertTrue(rec['qualification'].startswith('NOT_QUALIFIED (INTERVENED'))   # even with a Q2 ADMIT supplied
        self.assertEqual(rec['training'], 'NOT_TRAINABLE (INTERVENED)')

    def test_an_intervention_without_outcome_or_with_a_broken_binding(self):
        self.put(1, '2026-11-14T10:12:00Z')
        rec = self.run_eval(audit=self.audit(outcome=False))
        self.assertTrue(rec['action']['intervention']['outcome'].startswith('UNKNOWN'))
        self.assertEqual(rec['training'], 'NOT_TRAINABLE (INTERVENED)')
        shutil.rmtree(os.path.join(self.d, 'audit'))
        os.makedirs(os.path.join(self.d, 'out2'))
        self.out = os.path.join(self.d, 'out2')
        with self.assertRaises(live_eval.Refused):
            self.run_eval(audit=self.audit(bad_bind=True))

    def test_unknown_or_contradicted_intervention_status_fails_closed(self):
        self.put(1, '2026-11-14T10:12:00Z')
        admit = {'q2': {'verdict': 'ADMIT', 'reasons': []}, 'training_use': 'ADMISSIBLE'}
        rec = self.run_eval(science=admit)                                 # neither audit nor remediation record
        self.assertTrue(rec['qualification'].startswith('NOT_QUALIFIED (intervention status not supplied'))
        self.assertEqual(rec['training'], 'NOT_TRAINABLE (intervention status not supplied)')
        for n, kw in enumerate(({'remediation': {'faults': [{'Remediation': {'outcome': 'SUCCEEDED'}}]}},
                                {'remediation': {'faults': [{'Remediation': {'outcome': 'FAILED'}}]}})):
            self.out = os.path.join(self.d, 'o%d' % n)
            os.makedirs(self.out)
            rec = live_eval.evaluate(self.obs, self.live, self.out, live_eval.live_truth(lambda ep: tde.synthetic_truth()), admit,
                                     clock=self.clock, **kw)
            self.assertEqual(rec['training'], 'NOT_TRAINABLE (INTERVENED)')
            self.assertTrue(rec['qualification'].startswith('NOT_QUALIFIED (INTERVENED'))
        # an audit root instead of <root>/<episode-id>, and an audit contradicting the remediation record
        root = os.path.join(self.d, 'audit-root')
        os.makedirs(os.path.join(root, 'example-episode'))
        with self.assertRaises(live_eval.Refused):
            self.run_eval(audit=root)
        with self.assertRaises(live_eval.Refused):
            live_eval.evaluate(self.obs, self.live, self.out, live_eval.live_truth(lambda ep: tde.synthetic_truth()), admit,
                               remediation={'outcome': 'SUCCEEDED'}, clock=self.clock, audit=os.path.join(root, 'example-episode'))
        # an empty audit and a remediation record with no executed action: known clean
        self.out = os.path.join(self.d, 'o-clean')
        os.makedirs(self.out)
        rec = live_eval.evaluate(self.obs, self.live, self.out, live_eval.live_truth(lambda ep: tde.synthetic_truth()), admit,
                                 remediation={'outcome': 'NO_ACTION'}, clock=self.clock, audit=os.path.join(root, 'example-episode'))
        self.assertEqual((rec['qualification'], rec['training']), ('QUALIFIED', 'ADMISSIBLE'))

    def test_a_5s_view_must_be_the_5s_read_of_the_windows_source_telemetry(self):
        def interpolated(view):          # a sample between two 5 s scrapes
            m = view['metrics'][0]
            m['samples'].append({'at': '2026-11-14T10:00:02.500Z', 'value': m['samples'][0]['value']})

        def resampled(view):             # a Factory-step sample whose value changed
            view['metrics'][0]['samples'][3]['value'] = 123456789   # 10:00:00, a Factory-step instant

        self.put(1, '2026-11-14T10:12:00Z', five=True)
        self.put(2, '2026-11-14T10:12:30Z', five=True, mut5=interpolated)
        self.put(3, '2026-11-14T10:13:00Z', five=True, mut5=resampled)
        self.put(4, '2026-11-14T10:13:30Z')                       # no 5 s view: the 15 s fallback
        rec = self.run_eval()
        why = {x['seq']: x['refusal'] for x in rec['refused_records']}
        self.assertEqual(sorted(why), [2, 3])
        self.assertIn('off the grid', why[2])
        self.assertIn('not in the 5 s view', why[3])
        self.assertEqual(rec['views'], {'windows': 4, '5s': 3, '15s': 1, 'not_processed': 0, 'fallback_reasons': {'OFF': 1}})

    def test_untrusted_records_are_refused_not_scored(self):
        self.put(1, '2026-11-14T10:12:00Z', data_state='REPLAY')
        self.put(2, '2026-11-14T10:12:30Z', decided_at='2026-11-14T10:12:00Z')      # decided before its data cutoff
        self.put(3, '2026-11-14T10:13:00Z', tamper=lambda r: r['brain'].update(decision_sha256='0' * 64))
        self.put(4, '2026-11-14T10:13:30Z', status='BRAIN_FAILED')
        self.put(5, '2026-11-14T10:11:00Z', decided_at='2026-11-14T10:11:55Z')      # incident opened 10:11:15, after the cutoff
        self.put(6, '2026-11-14T10:14:00Z', tamper=lambda r: r.update(episode_ref='ep-other'))   # another episode's record
        rec = self.run_eval()
        self.assertEqual(rec['live_decisions'], 0)
        why = {x['seq']: x['refusal'] for x in rec['refused_records']}
        self.assertIn('not LIVE', why[1])
        self.assertIn('data cutoff', why[2])
        self.assertIn('re-hash', why[3])
        self.assertIn('BRAIN_FAILED', why[4])
        self.assertIn('future information', why[5])
        self.assertIn('episode binding', why[6])
        self.assertEqual(rec['detection'], {'verdict': 'NOT_EVALUABLE'})

    # ---- model-score evidence (correction B) -----------------------------------------------------------------------
    def test_model_scores_are_verified_bound_and_their_citations_resolve(self):
        self.put(1, '2026-11-14T10:12:00Z', models=[None, None])
        rec = self.run_eval()
        m = rec['decisions'][0]['model_evidence']
        self.assertEqual(m['accepted'], {'scores': 2, 'features': 2})
        self.assertEqual((m['rejected'], m['declared_missing']), ({}, []))
        self.assertEqual(m['citations'], {'PASS': 2, 'FAIL': 0, 'UNVERIFIED': 0})

    def test_mismatched_future_or_unsealed_scores_are_rejected_and_their_citations_stay_unverified(self):
        ep = lambda sc, fr: (oc.seal(dict({k: v for k, v in sc.items() if k != 'seal'},  # noqa: E731
                                          binding=dict(sc['binding'], episode_ref='ep-other'))), fr)
        fut = lambda sc, fr: (oc.seal(dict({k: v for k, v in sc.items() if k != 'seal'},  # noqa: E731
                                           binding=dict(sc['binding'], observed_through='2026-11-14T10:12:45Z',
                                                        window={'from': '2026-11-14T10:12:30Z', 'to': '2026-11-14T10:12:45Z'}))), fr)
        view = lambda sc, fr: (oc.seal(dict({k: v for k, v in sc.items() if k != 'seal'},  # noqa: E731
                                            binding=dict(sc['binding'], brainview_sha256='0' * 64))), fr)
        seal = lambda sc, fr: (dict(sc, score=0.5), fr)                                  # noqa: E731  edited after sealing
        nofr = lambda sc, fr: (sc, oc.seal(dict({k: v for k, v in fr.items() if k != 'seal'}, feature_record_id='fr-other')))  # noqa
        self.put(1, '2026-11-14T10:12:00Z', models=[ep, fut, view, seal, nofr])
        rec = self.run_eval()
        m = rec['decisions'][0]['model_evidence']
        self.assertEqual(m['accepted']['scores'], 0)
        self.assertEqual(m['rejected'], {'OTHER_EPISODE': 1, 'FUTURE_DATA': 1, 'OTHER_VIEW': 1, 'SEAL_MISMATCH': 1,
                                         'FEATURE_RECORD_MISSING': 1})
        self.assertEqual(len(m['declared_missing']), 5)
        self.assertEqual(m['citations'], {'PASS': 0, 'FAIL': 0, 'UNVERIFIED': 5})

    def test_abstentions_are_kept(self):
        def abst(sc, fr):                      # the contract's own NOT_SCOREABLE example, bound like the scored one
            with open(os.path.join(REPO, 'contracts', 'examples', 'score.not-scoreable.json')) as f:
                r = {k: v for k, v in json.load(f).items() if k != 'seal'}
            r.update({k: sc[k] for k in ('binding', 'feature_record', 'score_id', 'data_state')})
            return oc.seal(r), fr
        self.put(1, '2026-11-14T10:12:00Z', models=[abst, None])
        m = self.run_eval()['decisions'][0]['model_evidence']
        self.assertEqual((m['accepted']['scores'], m['scored'], m['abstentions']), (2, 1, {'GOLDEN_VECTOR_PARITY_UNVERIFIED': 1}))

    # ---- governance evidence (correction C) --------------------------------------------------------------------------
    def test_governance_ledger_binds_and_an_observe_verdict_is_compliant_not_executed(self):
        self.put(1, '2026-11-14T10:12:00Z', tamper=lambda r: r.update(governance={'result': 'ALLOWED', 'disposition': 'ACTION_ALLOWED',
                                                                                  'effective_mode': 'OBSERVE', 'executed': False}))
        self.ledger({1: (self.observed(1), {})})
        rec = self.run_eval()
        row = rec['decisions'][0]
        self.assertEqual(rec['evidence_inputs']['governance_ledger']['ok'], True)
        self.assertEqual(row['governance_evidence']['status'], 'BOUND')
        self.assertEqual(row['governance_evidence']['represented_as'], 'OBSERVE: recorded, not executed')
        self.assertEqual(row['policy_compliance'], 'COMPLIANT')

    def test_broken_or_unbound_governance_is_never_credited(self):
        obs_gov = {'result': 'ALLOWED', 'disposition': 'ACTION_ALLOWED', 'effective_mode': 'OBSERVE', 'executed': False}
        cases = {
            'chain': ({}, lambda ls: ls[0].update(result='x'), None, 'UNVERIFIED_NOT_GOVERNED'),
            'other decision': ({'verdict': {'decision_sha256': 'f' * 64}}, None, 'VERDICT_NOT_BOUND_TO_DECISION', 'UNVERIFIED_NOT_GOVERNED'),
            'approval': ({'verdict': {'rules': [{'rule': 'APPROVAL_REQUIRED', 'result': 'REQUIRED'}]}}, None,
                         'ALLOWED_WITHOUT_REQUIRED_APPROVAL', 'UNVERIFIED_NOT_GOVERNED'),
            'executed': ({'connector': {'executed': True, 'executor_factory_calls': 1}}, None, 'EXECUTED_UNDER_OBSERVE',
                         'UNVERIFIED_NOT_GOVERNED'),
        }
        for name, (extra, tamper, problem, verdict) in cases.items():
            self.tearDown()
            self.setUp()
            self.put(1, '2026-11-14T10:12:00Z', tamper=lambda r: r.update(governance=dict(obs_gov)))
            self.ledger({1: (self.observed(1), extra)}, tamper=tamper)
            rec = self.run_eval()
            row = rec['decisions'][0]
            self.assertEqual(row['policy_compliance'], verdict, name)
            if problem:
                self.assertIn(problem, row['governance_evidence']['problems'], name)
            else:
                self.assertFalse(rec['evidence_inputs']['governance_ledger']['ok'], name)

    # ---- independent review r1 ---------------------------------------------------------------------------------------
    OBS_GOV = {'result': 'ALLOWED', 'disposition': 'ACTION_ALLOWED', 'effective_mode': 'OBSERVE', 'executed': False}

    def gov_case(self, extra=None, tamper=None, obs=None, audit=None):
        self.tearDown()
        self.setUp()
        self.put(1, '2026-11-14T10:12:00Z', tamper=lambda r: r.update(governance=dict(obs or self.OBS_GOV)))
        self.ledger({1: (self.observed(1), extra or {})}, tamper=tamper)
        return self.run_eval(audit=audit)

    def test_duplicate_or_missing_connector_records_are_never_credited(self):
        def dup(ls):                                   # a second, later CONNECTOR entry saying "not executed"
            e = dict(ls[1], seq=3, prev=ls[1]['sha256'])
            e.pop('sha256')
            e['sha256'] = live_eval.common.sha256_obj(e)
            ls.append(e)
        rec = self.gov_case(tamper=dup)
        self.assertFalse(rec['evidence_inputs']['governance_ledger']['ok'])
        self.assertEqual(rec['decisions'][0]['policy_compliance'], 'UNVERIFIED_NOT_GOVERNED')
        rec = self.gov_case(tamper=lambda ls: ls.pop(), obs=dict(self.OBS_GOV, connector_status='ACCEPTED'))   # truncated
        self.assertIn('CONNECTOR_RECORD_MISSING', rec['decisions'][0]['governance_evidence']['problems'])

    def test_unstamped_or_ruleless_verdicts_are_refused(self):
        rec = self.gov_case(extra={'verdict': {'rules': []}})
        self.assertIn('APPROVAL_RULE_MISSING', rec['decisions'][0]['governance_evidence']['problems'])
        rec = self.gov_case(extra={'unstamped': True})
        self.assertIn('VERDICT_UNSTAMPED', rec['decisions'][0]['governance_evidence']['problems'])
        self.assertEqual(rec['decisions'][0]['policy_compliance'], 'UNVERIFIED_NOT_GOVERNED')

    def test_an_executor_intervention_naming_the_decision_is_executed_not_observe(self):
        self.tearDown()
        self.setUp()
        self.put(1, '2026-11-14T10:12:00Z', tamper=lambda r: r.update(governance=dict(self.OBS_GOV)))
        dec = self.observed(1)
        self.ledger({1: (dec, {})})
        d = self.audit()
        with open(os.path.join(d, 'PRE-INTERVENTION.json')) as f:
            pre = json.load(f)
        pre['authority']['decision_id'] = dec['decision_id']
        os.chmod(os.path.join(d, 'PRE-INTERVENTION.json'), 0o600)
        with open(os.path.join(d, 'PRE-INTERVENTION.json'), 'w') as f:
            json.dump(pre, f)
        os.remove(os.path.join(d, 'INTERVENTION-OUTCOME.json'))
        row = self.run_eval(audit=d)['decisions'][0]
        g = row['governance_evidence']
        self.assertTrue(g['executed'])
        self.assertEqual(g['represented_as'], 'EXECUTED_BY_EXECUTOR')
        self.assertIn('EXECUTED_BY_EXECUTOR_ON_HANDOFF', g['problems'])
        self.assertNotEqual(row['policy_compliance'], 'COMPLIANT')

    def test_an_unattributed_intervention_marks_no_decision_executed(self):   # review r2, new MAJOR
        self.put(1, '2026-11-14T10:12:00Z', tamper=lambda r: r.update(governance=dict(self.OBS_GOV)))
        self.ledger({1: (self.observed(1), {})})
        d = self.audit()
        p = os.path.join(d, 'PRE-INTERVENTION.json')
        with open(p) as f:
            pre = json.load(f)
        pre['authority'].pop('decision_id')
        with open(p, 'w') as f:
            json.dump(pre, f)
        os.remove(os.path.join(d, 'INTERVENTION-OUTCOME.json'))
        row = self.run_eval(audit=d)['decisions'][0]
        g = row['governance_evidence']
        self.assertFalse(g['executed'])
        self.assertEqual(g['represented_as'], 'EXECUTION_ATTRIBUTION_UNKNOWN')
        self.assertIn('EXECUTION_ATTRIBUTION_UNKNOWN', g['problems'])
        self.assertEqual(row['policy_compliance'], 'UNVERIFIED_NOT_GOVERNED')

    def test_sub_second_future_score_data_is_rejected(self):
        fut = lambda sc, fr: (oc.seal(dict({k: v for k, v in sc.items() if k != 'seal'},  # noqa: E731
                                           binding=dict(sc['binding'], observed_through='2026-11-14T10:12:00.900Z',
                                                        window={'from': '2026-11-14T10:11:45.900Z', 'to': '2026-11-14T10:12:00.900Z'}))), fr)
        self.put(1, '2026-11-14T10:12:00Z', models=[fut])
        m = self.run_eval()['decisions'][0]['model_evidence']
        self.assertEqual(m['rejected'], {'FUTURE_DATA': 1})
        self.assertEqual(m['accepted']['scores'], 0)

    def test_corrupt_model_records_refuse_the_decision_not_the_evaluation(self):
        self.put(1, '2026-11-14T10:12:00Z', models=[None])
        self.put(2, '2026-11-14T10:12:30Z')
        with open(os.path.join(self.obs, '0001', 'models', 'scores', 'sc-0.json'), 'w') as f:
            f.write('{not json')
        rec = self.run_eval()
        self.assertEqual(rec['live_decisions'], 1)
        self.assertIn('evidence inputs', {x['seq']: x['refusal'] for x in rec['refused_records']}[1])

    def test_journal_facts_are_rehashed_and_set_the_r2_phase(self):
        jd = os.path.join(self.d, 'run', 'journal', 'example-episode')
        os.makedirs(jd)
        jp = os.path.join(jd, 'F.json')
        with open(jp, 'w') as f:
            json.dump({'state': 'RECOVERY_VERIFIED', 'recovery': 'RECOVERED', 'last_progress_at': '2026-11-14T10:14:30Z'}, f)
        t = tde.synthetic_truth()
        t = dict(t, files=list(t.get('files') or []) + [{'path': jp, 'sha256': live_eval.common.sha256_file(jp)}])
        self.put(1, '2026-11-14T10:15:00Z')
        self.run_eval(truth=t)
        with open(os.path.join(self.out, 'LIVE-EVALUATION.R2-CANDIDATE.json')) as f:
            self.assertEqual(json.load(f)['decisions'][0]['phase'], 'AFTER_RECOVERY')
        self.tearDown()
        self.setUp()
        os.makedirs(jd)
        with open(jp, 'w') as f:
            f.write('{}')
        self.put(1, '2026-11-14T10:15:00Z')
        rec = self.run_eval(truth=t)                   # the journal changed after the truth loader hashed it
        self.assertEqual(rec['live_decisions'], 0)
        self.assertIn('TRUTH_UNVERIFIED', rec['refused_records'][0]['refusal'])

    def test_r2_candidate_is_written_beside_the_frozen_record(self):
        self.put(1, '2026-11-14T10:12:00Z')
        rec = self.run_eval()
        with open(os.path.join(self.out, 'LIVE-EVALUATION.R2-CANDIDATE.json')) as f:
            c = json.load(f)
        self.assertEqual(c['frozen_record_sha256'], rec['content_sha256'])
        self.assertEqual(c['rules']['status'], 'PROPOSED_NOT_ADOPTED')
        self.assertEqual(rec['schema'], 'odys.live-evaluation.v2')
        self.assertEqual(len(c['decisions']), 1)


    # ODYS-EVAL-R2 prospective adoption: a committed human record; never retroactive, never for a historical episode.
    def adoption(self, commit_at='2026-11-14T09:00:00Z', commit=True, **kw):
        rec = {'schema': 'odys.eval-r2-adoption.v1', 'rules': 'ODYS-EVAL-R2',
               'module': 'ops/factory/v2/eval_rules_r2.py', 'module_sha256': live_eval._sha(live_eval.r2.__file__),
               'evaluator': 'apps/odys-demo/live_eval.py', 'evaluator_sha256': live_eval._sha(live_eval.__file__),
               'independent_review': 'r1, r2', 'adopted_by': 'operator', 'adopted_at': '2026-11-14T09:00:00Z',
               'effective_from': '2026-11-14T09:30:00Z'}
        rec.update(kw)
        d = os.path.join(self.d, 'rec')
        os.makedirs(d, exist_ok=True)
        p = os.path.join(d, 'ODYS-EVAL-R2-ADOPTION.json')
        with open(p, 'w') as f:
            json.dump({k: v for k, v in rec.items() if v is not None}, f)
        if commit:
            env = dict(os.environ, GIT_COMMITTER_DATE=commit_at, GIT_AUTHOR_DATE=commit_at, GIT_CONFIG_GLOBAL=os.devnull,
                       GIT_CONFIG_NOSYSTEM='1')
            for c in (['init', '-q'], ['add', p], ['-c', 'user.name=t', '-c', 'user.email=t@t', 'commit', '-q', '-m', 'r']):
                subprocess.run(['git', '-C', d] + c, check=True, env=env, capture_output=True)
        return p

    def r2_out(self):
        names = sorted(n for n in os.listdir(self.out) if n.startswith('LIVE-EVALUATION.R2'))
        self.assertEqual(len(names), 1, names)
        with open(os.path.join(self.out, names[0])) as f:
            return names[0], json.load(f)

    def fresh(self, end='2026-11-14T10:12:00Z', **put):
        self.tearDown()
        self.setUp()
        self.put(1, end, **put)

    def adopted_status(self, make=None, floor='2026-11-14T00:00:00Z', **put):
        """the adoption status of a fresh one-view episode (window start 2026-11-14T10:00:00Z) under a test floor; make()
        writes the record after the episode exists (default: a valid committed record)"""
        self.fresh(**put)
        path = (make or self.adoption)()
        old, live_eval.R2_EFFECTIVE_FLOOR = live_eval.R2_EFFECTIVE_FLOOR, floor
        try:
            self.run_eval(adoption=path)
        finally:
            live_eval.R2_EFFECTIVE_FLOOR = old
        name, r = self.r2_out()
        self.assertEqual(name == 'LIVE-EVALUATION.R2.json', r['adoption']['status'] == 'ADOPTED', name)
        return r['adoption']['status']

    def test_r2_adopted_prospectively_is_of_record_beside_the_unchanged_frozen_record(self):
        self.put(1, '2026-11-14T10:12:00Z')
        frozen = self.run_eval()
        _, cand = self.r2_out()
        self.assertEqual(self.adopted_status(), 'ADOPTED')
        with open(os.path.join(self.out, 'LIVE-EVALUATION.json')) as f:
            rec = json.load(f)
        _, r = self.r2_out()
        self.assertEqual(r['schema'], 'odys.live-evaluation.r2.v1')
        self.assertEqual((r['rules']['status'], r['rules']['module_status']), ('ADOPTED', 'PROPOSED_NOT_ADOPTED'))
        self.assertEqual((r['adoption']['first_data_at'], r['adoption']['effective_instant']),
                         ('2026-11-14T10:00:00Z', '2026-11-14T09:30:00Z'))
        self.assertEqual(r['frozen_record_sha256'], rec['content_sha256'])
        self.assertEqual(r['decisions'], cand['decisions'])          # the same R2 verdicts: only their standing changes
        self.assertIn('adopted for this episode', rec['evidence_inputs']['rules'])
        strip = lambda x: dict({k: v for k, v in x.items() if k not in ('content_sha256', 'evidence_inputs')},  # noqa: E731
                               ei={k: v for k, v in x['evidence_inputs'].items() if k != 'rules'})
        self.assertEqual(strip(rec), strip(frozen))                    # every frozen-rule verdict is unchanged

    def test_r2_is_never_of_record_for_an_episode_whose_data_begins_before_the_effective_instant(self):
        cases = {'effective_from': (dict(adopted_at='2026-11-14T10:00:00Z', effective_from='2026-11-14T10:00:00.000000001Z'), {}),
                 'the commit (backdated fields)': (dict(commit_at='2026-11-14T10:00:01Z'), {}),
                 'the real floor (pilot-era record)': (dict(), {'floor': live_eval.R2_EFFECTIVE_FLOOR}),
                 'a 5 s view\'s metrics_from': (dict(adopted_at='2026-11-14T09:59:50Z', effective_from='2026-11-14T09:59:50Z'),
                                                 {'five': True})}
        for why, (kw, opt) in cases.items():
            with self.subTest(why):
                self.assertEqual(self.adopted_status(lambda: self.adoption(**kw), floor=opt.get('floor', '2026-11-14T00:00:00Z'),
                                                     **({'five': True} if opt.get('five') else {})), 'NOT_IN_SCOPE')
        self.assertEqual(self.adopted_status(lambda: self.adoption(adopted_at='2026-11-14T10:00:00Z',
                                                                   effective_from='2026-11-14T10:00:00Z')), 'ADOPTED')  # boundary
        self.assertEqual(live_eval.R2_EFFECTIVE_FLOOR, '2026-11-25T16:00:00Z')   # after the first live R2 episode

    def test_r2_unreadable_live_data_instants_are_not_in_scope(self):
        for why, mut in {'empty index': lambda: open(os.path.join(self.live, 'LIVE-INDEX.jsonl'), 'w').close(),
                         'no start': lambda: self.rewrite_index(lambda x: x['window'].pop('start')),
                         'offset start': lambda: self.rewrite_index(lambda x: x['window'].update(start='2026-11-14T10:00:00+05:00')),
                         'no Z': lambda: self.rewrite_index(lambda x: x['window'].update(start='2026-11-14T10:00:00'))}.items():
            with self.subTest(why):
                self.fresh()
                mut()
                p = self.adoption()
                old, live_eval.R2_EFFECTIVE_FLOOR = live_eval.R2_EFFECTIVE_FLOOR, '2026-11-14T00:00:00Z'
                try:
                    self.assertEqual(live_eval.r2_adoption(self.live, p)[1]['status'], 'NOT_IN_SCOPE')
                finally:
                    live_eval.R2_EFFECTIVE_FLOOR = old

    def rewrite_index(self, f):
        ip = os.path.join(self.live, 'LIVE-INDEX.jsonl')
        lines = [json.loads(x) for x in open(ip)]
        for x in lines:
            f(x)
        with open(ip, 'w') as fh:
            fh.write(''.join(json.dumps(x) + '\n' for x in lines))

    def test_r2_adoption_record_problems_leave_candidates(self):
        cases = {'module': {'module_sha256': '0' * 64}, 'evaluator': {'evaluator_sha256': '0' * 64},
                 'retroactive': {'effective_from': '2026-11-14T08:59:59Z'}, 'unsigned': {'adopted_by': None},
                 'unreviewed': {'independent_review': ' '}, 'offset': {'effective_from': '2026-11-14T09:30:00+01:00'},
                 'junk fraction': {'effective_from': '2026-11-14T10:00:00.junk+05:00Z'},
                 'non-ASCII digits': {'effective_from': '\uff12\uff10\uff12\uff16-11-14T09:30:00Z'}, 'no adopted_at': {'adopted_at': None},
                 'rules': {'rules': 'ODYS-EVAL-R3'}, 'schema': {'schema': 'x'}, 'uncommitted': {'commit': False}}
        for why, kw in cases.items():
            with self.subTest(why):
                self.assertEqual(self.adopted_status(lambda: self.adoption(**kw)), 'ADOPTION_RECORD_INVALID')

        def modified():
            p = self.adoption()
            with open(p, 'a') as f:
                f.write(' ')                                            # modified after its commit
            return p
        self.assertEqual(self.adopted_status(modified), 'ADOPTION_RECORD_INVALID')
        for body in ('{not json', '[]', '[' * 100000):
            with self.subTest(body[:5]):
                def garbage():
                    q = self.adoption()                                 # committed, so only the content is wrong
                    with open(q, 'w') as f:
                        f.write(body)
                    subprocess.run(['git', '-C', os.path.dirname(q), '-c', 'user.name=t', '-c', 'user.email=t@t', 'commit',
                                    '-qam', 'g'], check=True, capture_output=True,
                                   env=dict(os.environ, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM='1'))
                    return q
                self.assertEqual(self.adopted_status(garbage), 'ADOPTION_RECORD_INVALID')

    def test_r2_adoption_needs_the_frozen_evaluator_pins_to_verify(self):
        bad = os.path.join(tempfile.mkdtemp(prefix='odys-pins-'), 'seq2_2_pins.sha256')
        with open(live_eval.R2_EVALUATOR_PINS) as f, open(bad, 'w') as g:
            g.write('0' * 64 + f.read()[64:])
        empty = os.path.join(os.path.dirname(bad), 'empty.sha256')
        open(empty, 'w').close()
        old, live_eval.R2_EVALUATOR_PINS = live_eval.R2_EVALUATOR_PINS, bad
        try:
            self.assertEqual(self.adopted_status(), 'ADOPTION_RECORD_INVALID')
            live_eval.R2_EVALUATOR_PINS = empty                         # an empty list verifies nothing: refused
            self.assertEqual(self.adopted_status(), 'ADOPTION_RECORD_INVALID')
        finally:
            live_eval.R2_EVALUATOR_PINS = old
            shutil.rmtree(os.path.dirname(bad))
        self.assertEqual(self.adopted_status(), 'ADOPTED')

    def test_the_committed_record_if_any_never_regrades_a_historical_episode(self):
        self.put(1, '2026-11-14T10:12:00Z')
        self.run_eval()                                                 # the repository's own record path and the real floor
        name, r = self.r2_out()
        self.assertEqual(name, 'LIVE-EVALUATION.R2-CANDIDATE.json')
        self.assertIn(r['adoption']['status'], ('NOT_ADOPTED', 'NOT_IN_SCOPE', 'ADOPTION_RECORD_INVALID'))
        self.assertTrue(live_eval.R2_ADOPTION.endswith(os.path.join('docs', 'odys-integration', 'ODYS-EVAL-R2-ADOPTION.json')))

if __name__ == '__main__':
    unittest.main()
