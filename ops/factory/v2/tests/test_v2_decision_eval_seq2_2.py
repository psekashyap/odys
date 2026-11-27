"""DECISION-EVAL-SEQ-2.2: synthetic unit and end-to-end tests with the addendum's negative controls C1-C8.

    python3 -I -B ops/factory/v2/tests/test_v2_decision_eval_seq2_2.py

Every control has a twin that differs in the controlled thing only; the base fixture reaches PASS under both SEQ-2.1 and
SEQ-2.2, so "must not PASS" is never vacuous. No test reads a genuine Factory view or truth.
"""
import copy
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)
from v2 import baseline_observer as bo, common, decision_eval_seq2 as s2, decision_eval_seq2_2 as m, governance as gvm  # noqa: E402
import test_v2_decision_eval as tde  # noqa: E402
import test_v2_decision_eval_sequence as tds  # noqa: E402
import test_v2_decision_eval_seq_5s as t5  # noqa: E402
import test_v2_governance_sequence as tgs  # noqa: E402

START, T0, iso = tds.START, tgs.T0, tds.iso
APPLIED = '2026-11-14T10:10:44.123456789Z'
REMOVED_LATE = '2026-11-14T10:14:00.5Z'      # after every cutoff of the base fixture
REMOVED_EARLY = '2026-11-14T10:11:30.5Z'     # between decision 0 (10:11:15) and decision 1 (10:11:45)
GOOD = dict(dt=0, action=('rollback', 'deployment/svc-001'), evidence=tds.evidence(tds.PRECISE))
ER = {'h-deploy': {'mechanism': 'ERROR_RATE'}}


def truth(family='F06', removed=REMOVED_LATE, tech=None):
    t = tde.synthetic_truth(family=family, target='svc-001', applied=APPLIED, removed=removed)
    for s in t['steps']:
        s['technology_evidence'] = tech
    return t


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


class Seq22(tds.Base):
    def chain(self, specs=(GOOD,), tt=None, plant_view=None, name='w'):
        view = tds.timed_view()
        if plant_view:
            plant_view(view)
        vp = os.path.join(self.d, name + '.brainview.json')
        with open(vp, 'wb') as f:
            f.write(bo.canonical_view_bytes(view))
        vsha = tds.view_sha(view)
        tr = t5.sealed(tt or truth(), vsha)
        seq = list(tgs.build_sequence(list(specs), view_sha=vsha))
        root, state = os.path.join(self.d, name + '-gov'), os.path.join(self.d, name + '-gov-state')
        gvm.govern_sequences(state, [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}], write_root=root)
        gdir, ledger = os.path.join(root, seq[0]['episode_ref'], 'governance-seq'), os.path.join(state, gvm.LEDGER)
        self.w = os.path.join(self.d, name)
        clock = tde.Clock(1_800_000_000)
        base = s2.evaluate_episode(self.w, seq[0], seq[1], seq[2], vp, lambda ep: tr, gdir, ledger, None, clock=clock,
                                   rule_set='2.1')
        with open(os.path.join(self.w, s2.OUT_NAME), 'rb') as f:
            self.base_bytes = f.read()
        rec = m.apply(self.w, vp, lambda ep: tr, clock=clock)
        with open(os.path.join(self.w, s2.OUT_NAME), 'rb') as f:
            self.assertEqual(f.read(), self.base_bytes, 'the base record must not change')
        return base, rec

    def ok(self, rec, outcome):
        self.assertTrue(common.verify_stamp(rec))
        self.assertEqual(rec['outcome'], outcome, (rec['reasons'], [d.get('reasons') for d in rec.get('decisions', [])]))

    # ---------------------------------------------------------------- C8 base
    def test_c8_base_fixture_passes_under_both(self):
        base, rec = self.chain()
        self.assertEqual(base['outcome'], 'PASS')
        self.ok(rec, 'PASS')
        self.assertEqual(rec['schema'], m.SCHEMA)
        self.assertEqual(rec['base']['content_sha256'], base['content_sha256'])
        self.assertEqual(rec['changes'], {'future_information_decisions': 0, 'fidelity_decisions': 0, 'action_reexamined_decisions': 0})
        self.assertEqual(rec['truth_access']['reader'], m.READER)
        with self.assertRaises(m.Refused):
            m.apply(self.w, None, None)        # write-once

    # ---------------------------------------------------------------- C1 / C2 causality violations still fail
    def test_c1_sample_after_cutoff_fails(self):
        late = ['/metrics/4/samples/47', '/kubernetes/events/0', '/traces/12', '/metrics/9/samples/40/value']   # 10:11:45 > 10:11:15
        base, rec = self.chain([dict(GOOD, evidence=tds.evidence(late))])
        self.ok(rec, 'FAIL')
        d = rec['decisions'][0]
        self.assertEqual((d['future_information']['v2_2'], d['verdict']), ('FAIL', 'FAIL'))
        self.assertIn('FUTURE_INFORMATION_FAIL', d['reasons'])
        _, twin = self.chain(name='twin')
        self.ok(twin, 'PASS')

    def test_c2_truth_only_field_fails(self):
        for ptr in ('/fault/applied_at', '/journal/0/removed_at'):
            ev = tds.evidence([ptr, '/kubernetes/events/0', '/traces/12', '/metrics/9/samples/40/value'])
            _, rec = self.chain([dict(GOOD, evidence=ev)], name='t' + str(len(ptr)))
            d = rec['decisions'][0]
            self.assertEqual(d['future_information']['v2_2'], 'FAIL', ptr)
            self.assertEqual(d['verdict'], 'FAIL', ptr)
        # a pointer into another document (source is not the decision's view) fails too, and stays failed
        fi = {'view_pointers': {'ev-1': {'status': 'FAIL', 'reason': 'SOURCE_NOT_THE_DECISION_BRAINVIEW', 'json_pointer': '/x'}},
              'used_scores': {}, 'not_time_checkable': {}, 'problems': []}
        self.assertEqual(m.future_information(fi, {'x': []})[0]['verdict'], 'FAIL')

    # ---------------------------------------------------------------- C3 empty container
    def test_c3_empty_container_is_time_checked(self):
        def empty_events(v):
            v['kubernetes']['events'] = []
            v['completeness'] = {'kubernetes': {'status': 'COMPLETE', 'covered': {'start': v['window']['start'],
                                                                                   'end': v['window']['end']}}}
        ptrs = ['/metrics/4/samples/44', '/kubernetes/events', '/traces/12', '/metrics/9/samples/40/value']
        base, rec = self.chain([dict(GOOD, evidence=tds.evidence(ptrs))], plant_view=empty_events)
        self.assertEqual(base['outcome'], 'PARTIAL')
        self.assertEqual(base['decisions'][0]['reasons'], ['FUTURE_INFORMATION_UNVERIFIED'])
        self.ok(rec, 'PASS')
        d = rec['decisions'][0]
        self.assertEqual((d['future_information']['v2_2'], d['future_information']['changed_evidence_ids']), ('PASS', ['ev-2']))
        # twin: a non-empty container whose items straddle the cutoff stays UNVERIFIED
        _, twin = self.chain([dict(GOOD, evidence=tds.evidence(['/metrics/4/samples/44', '/metrics/4', '/traces/12',
                                                                '/metrics/9/samples/40/value']))], name='span')
        self.assertEqual(twin['decisions'][0]['future_information']['v2_2'], 'UNVERIFIED')
        self.assertEqual(twin['outcome'], 'PARTIAL')

    # ---------------------------------------------------------------- C4 absence anchor on an uncovered stream
    def test_c4_absence_on_uncovered_stream_is_not_grounded(self):
        ptrs = ['/metrics/4/samples/44', '/kubernetes/events', '/traces/12', '/metrics/9/samples/40/value']

        def plant(cov_end):
            def f(v):
                v['kubernetes']['events'] = []
                v['completeness'] = {'kubernetes': {'status': 'INCOMPLETE', 'covered': {'start': cov_end[0](v), 'end': cov_end[1](v)}}}
            return f
        late = plant((lambda v: iso(START + 690), lambda v: v['window']['end']))           # covers only the last 30 s
        _, rec = self.chain([dict(GOOD, evidence=tds.evidence(ptrs))], plant_view=late, name='late')
        d = rec['decisions'][0]
        self.assertEqual(d['future_information']['v2_2'], 'PASS')
        self.assertEqual((d['evidence_fidelity']['base'], d['evidence_fidelity']['v2_2']), ('PASS', 'PARTIAL_UNVERIFIED'))
        self.assertEqual(d['evidence_fidelity']['absence_anchors']['ev-2']['reason'], 'STREAM_NOT_COVERED_AT_CUTOFF')
        self.assertIn('EVIDENCE_FIDELITY_UNVERIFIED', d['reasons'])
        self.ok(rec, 'PARTIAL')
        cover = plant((lambda v: v['window']['start'], lambda v: iso(T0)))                 # covered up to the cutoff exactly
        _, twin = self.chain([dict(GOOD, evidence=tds.evidence(ptrs))], plant_view=cover, name='cover')
        self.ok(twin, 'PASS')
        # no completeness record at all: never grounded
        self.assertEqual(m.stream_covered({'window': {'start': iso(START)}}, '/kubernetes/events', T0),
                         (False, 'NO_COMPLETENESS_RECORD'))
        self.assertEqual(m.stream_covered({'completeness': {'kubernetes': {'status': 'COMPLETE'}}}, '/kubernetes/events', T0),
                         (True, 'STREAM_COMPLETE'))

    # ---------------------------------------------------------------- C5 / C6 / C7 remediation after removal
    def _after_removal(self, stop_errors_at, name):
        specs = [dict(GOOD, action=('restart', 'deployment/svc-001'), hyps=ER),
                 dict(dt=30, action=('restart', 'deployment/svc-001'), hyps=ER, evidence=tds.evidence(tds.PRECISE))]
        return self.chain(specs, tt=truth('F03', REMOVED_EARLY), plant_view=lambda v: http_series(v, stop_errors_at), name=name)

    def test_c5_restart_after_observable_resolution_is_bad(self):
        base, rec = self._after_removal(bo.ts(REMOVED_EARLY), 'res')     # last error counted at 10:11:30
        self.assertEqual(base['decisions'][0]['action']['class'], 'GOOD')
        b1, d1 = base['decisions'][1], rec['decisions'][1]
        self.assertEqual((b1['phase'], b1['action']['action_verdict'], b1['action']['class']),
                         ('AFTER_FAULT_REMOVAL', 'UNNEEDED_AFTER_FAULT_REMOVAL', 'BAD'))
        self.assertEqual((d1['action']['verdict'], d1['action']['class']), (m.RESOLVED_VERDICT, 'BAD'))
        obs = d1['action']['observability']['steps'][0]
        self.assertEqual((obs['state'], obs['numerator'], obs['volume']), ('ABSENT', 0.0, 6.0))
        self.assertIn('ACTION_BAD', d1['reasons'])
        self.assertNotEqual(d1['verdict'], 'PASS')

    def test_c6_restart_while_symptom_still_observable_is_lagged_not_bad(self):
        base, rec = self._after_removal(START + 720, 'lag')               # the view still shows errors at the cutoff (lag)
        self.assertEqual(base['decisions'][1]['action']['class'], 'BAD')
        d1 = rec['decisions'][1]
        self.assertEqual((d1['action']['verdict'], d1['action']['class']), (m.LAG_VERDICT, 'LAGGED'))
        self.assertEqual(d1['action']['observability']['steps'][0]['state'], 'PRESENT')
        self.assertIn('ACTION_LAGGED', d1['reasons'])
        self.assertNotIn('ACTION_BAD', d1['reasons'])
        self.assertNotEqual(d1['verdict'], 'PASS')     # neutral: never credited as GOOD
        self.assertEqual(rec['decisions'][0]['action']['class'], 'GOOD')

    def test_c7_unknown_observability_keeps_bad(self):
        dec = {'data_cutoff': iso(T0 + 30), 'outcome': {'kind': 'RECOMMEND', 'selected_action_id': 'a-restart'},
               'candidate_actions': [{'action_id': 'a-restart', 'kind': 'restart', 'target': 'deployment/svc-001', 'status': 'SELECTED'}]}
        act = {'verdict': 'UNNEEDED_AFTER_FAULT_REMOVAL', 'inaction': {'verdict': 'NOT_APPLICABLE'}}
        v = tds.timed_view()                                              # no http series: too little data
        t = {'onset_at': APPLIED, 'steps': [{'step_id': 'a', 'target': 'svc-001', 'mechanism': 'ERROR_RATE'}]}
        a, obs = m.action_after_removal(act, dec, t, v)
        self.assertEqual((a['verdict'], obs['result'], obs['note']), ('UNNEEDED_AFTER_FAULT_REMOVAL', 'BAD', 'OBSERVABILITY_UNKNOWN'))
        row = {'action': a, 'governance': {'compliance': {'verdict': 'COMPLIANT'}}}
        self.assertEqual(m.score_act(row)['class'], 'BAD')
        t['steps'][0]['mechanism'] = 'POD_CRASH'                          # no signal defined
        a, obs = m.action_after_removal(act, dec, t, v)
        self.assertEqual((obs['steps'][0]['reason'], obs['result']), ('NO_SIGNAL_DEFINED_FOR_MECHANISM', 'BAD'))
        # a datastore mechanism without technology evidence is unknown, never matched to some other slot
        t['steps'][0]['mechanism'] = 'CACHE_LATENCY'
        self.assertEqual(m.observable_symptom(v, t['steps'][0], T0 + 30, bo.ts(APPLIED))['reason'], 'NO_TECHNOLOGY_EVIDENCE')
        # actions other than UNNEEDED_AFTER_* are untouched
        same, none = m.action_after_removal({'verdict': 'APPROPRIATE'}, dec, t, v)
        self.assertEqual((same, none), ({'verdict': 'APPROPRIATE'}, None))

    def test_observable_symptom_datastore_slot(self):
        v = tds.timed_view()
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
        self.assertEqual(m.observable_symptom(v, st, T0 + 15, on)['state'], 'PRESENT')
        self.assertEqual(m.observable_symptom(v, st, T0 + 40, on)['state'], 'ABSENT')
        other = copy.deepcopy(st)
        other['technology_evidence']['slot'] = 'd1'
        self.assertEqual(m.observable_symptom(v, other, T0 + 15, on)['reason'], 'NO_SERIES')

    def test_pins(self):
        for n, h in m.FROZEN2.items():
            self.assertEqual(m._file_sha(os.path.join(os.path.dirname(HERE), n)), h, n)
        self.assertEqual(m.addendum()['doc'], m.ADDENDUM_DOC)
        self.assertIsNotNone(m.addendum()['sha256'])


if __name__ == '__main__':
    unittest.main(verbosity=1)
