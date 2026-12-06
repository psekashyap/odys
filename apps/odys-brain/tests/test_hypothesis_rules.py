"""BRAIN-P1 focused tests (docs/odys-integration/BRAIN-P1-RULE-NOTE.md): W1 rate in an open cutoff bucket, R1 outcome-only
logs vs latency mechanisms, R2 inherited queue-consumer slowdown, U explicit uncertainty; plus negative controls.
SYNTHETIC data only (no real episode data).

    python3 -I -B apps/odys-brain/tests/test_hypothesis_rules.py
"""
import copy
import json
import os
import re
import sys
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(TESTS)
for p in (APP, TESTS):
    if p not in sys.path:
        sys.path.insert(0, p)

import synth  # noqa: E402
from odys_brain import queries  # noqa: E402
from odys_brain.common import contracts, sha256_bytes  # noqa: E402
from odys_brain.decide import decide  # noqa: E402
from odys_brain.view import BUCKET_S, View  # noqa: E402

T0 = synth.T0


def view_of(raw):
    b = synth.dumps(raw)
    return View(json.loads(b), sha256_bytes(b))


def counter_view(step, rate_of, end_s=600.0):
    """One service's http_requests_total sampled every `step` s; rate_of(t_rel) req/s over the preceding interval."""
    samples, acc, t = [], 0.0, -step
    samples.append({'at': synth.iso(T0 - step), 'value': 0.0})          # pre-roll reference (RC-4 metrics_from)
    while t + step <= end_s + 1e-9:
        t += step
        acc += rate_of(t) * step
        samples.append({'at': synth.iso(T0 + t), 'value': round(acc, 6)})
    win = {'start': synth.iso(T0, True), 'end': synth.iso(T0 + end_s, True), 'metrics_from': synth.iso(T0 - step, True)}
    return view_of({'schema_version': 'arena.brainview.v1', 'window': win,
                    'completeness': {k: {'status': 'COMPLETE', 'covered': dict(win)} for k in
                                     ('logs', 'metrics', 'traces', 'kubernetes')},
                    'logs': [], 'traces': [], 'kubernetes': {'pods': [], 'deployments': [], 'events': []},
                    'metrics': [{'name': 'http_requests_total', 'service': 'svc-000', 'endpoint': '/work',
                                 'status': '200', 'samples': samples}]})


class TestW1OpenCutoffBucket(unittest.TestCase):
    """A 5 s view inside a 15 s bucket: the rate is the observed increase over the time it covers."""

    def rate_at(self, v, t_rel):
        t = T0 + t_rel
        s = v.signals(t)[('http_rate', 'svc-000')]
        return s, s.points.get(v.bucket(t))

    def test_steady_rate_is_not_a_collapse_at_any_5s_cutoff(self):
        v = counter_view(5.0, lambda t: 4.0)
        for t_rel in (250.0, 255.0, 260.0):        # first, second and third sample of bucket 17
            s, r = self.rate_at(v, t_rel)
            self.assertAlmostEqual(r, 4.0, places=6, msg=t_rel)
            self.assertFalse(s.is_anomalous(r), t_rel)

    def test_genuine_collapse_inside_open_bucket_still_reads_low(self):
        # negative control: a real drop in the observed part of the open bucket is not masked
        v = counter_view(5.0, lambda t: 4.0 if t < 248.0 else 0.4)
        s, r = self.rate_at(v, 250.0)
        self.assertAlmostEqual(r, 0.4, places=6)
        self.assertTrue(s.is_anomalous(r))

    def test_15s_cadence_never_opens_a_bucket(self):
        v = counter_view(15.0, lambda t: 4.0)
        for t_rel in range(15, 601, 15):
            t = T0 + t_rel
            i = 0
            self.assertFalse(v._bucket_open(i, v.bucket(t), t), t_rel)
            s = v.signals(t)[('http_rate', 'svc-000')]
            self.assertEqual(s.points[v.bucket(t)], (4.0 * 15.0) / BUCKET_S)

    def test_15s_synthetic_decisions_unchanged_shape(self):
        # the existing 15 s synthetic patterns keep their outcome (full regression lives in test_brain.py)
        d, _, _ = decide(view_of(synth.build('crash')), {}, at='+450', data_state='SYNTHETIC')
        lead = max(d['hypotheses'], key=lambda h: h['posterior'])
        self.assertEqual((lead['mechanism'], d['outcome']['kind']), ('POD_CRASH', 'RECOMMEND'))


def hyp(mech, comp):
    from odys_brain.hypotheses import comp_name, hid
    return {'hypothesis_id': hid(mech, comp), 'mechanism': mech, 'component': comp, 'suspected_component': comp_name(comp),
            'callers': [], 'prior': 0.1}


class TestR1OutcomeOnlyLogs(unittest.TestCase):
    def ctx(self, hyps):
        return {'t': T0 + 450.0, 'onset': T0 + 300.0, 'hyps': hyps}

    def effects(self, view, hyps):
        res = queries.log_search(view, self.ctx(hyps), 'service:svc-001')
        return {h: [f for f, _, _ in e] for h, e in res.effects.items()}

    def test_all_ops_ok_is_neutral_for_latency_mechanisms_only(self):
        comp = ('datastore', 'svc-001', 'd0', 'postgres')
        hs = [hyp('DB_LOCK_CONTENTION', comp), hyp('CACHE_LATENCY', comp), hyp('OBJECT_STORE_LATENCY', comp)]
        eff = self.effects(view_of(synth.build('healthy')), hs)
        self.assertEqual(eff.get(hs[0]['hypothesis_id']), [0.5])          # unchanged for lock contention
        self.assertNotIn(hs[1]['hypothesis_id'], eff)
        self.assertNotIn(hs[2]['hypothesis_id'], eff)

    def test_logged_failures_still_support_every_datastore_mechanism(self):
        comp = ('datastore', 'svc-001', 'd0', 'postgres')
        hs = [hyp('DB_LOCK_CONTENTION', comp), hyp('CACHE_LATENCY', comp)]
        eff = self.effects(view_of(synth.build('db')), hs)
        self.assertIn(2.5, eff[hs[0]['hypothesis_id']])
        self.assertEqual(eff[hs[1]['hypothesis_id']], [2.5])


def queue_view(post_kind, n_post=8):
    """svc-010 publishes to q0, svc-011 consumes and calls svc-012. Baseline consume 0.05 s (child 0.03 s).
    post_kind: 'inherited' (child call 1.0 s), 'own' (own processing 1.0 s), 'delay' (2 s queue wait, same durations)."""
    traces, n = [], [0]

    def span(tid, parent, svc, name, kind, start, dur, **kw):
        n[0] += 1
        s = {'trace_id': tid, 'span_id': '%016x' % n[0], 'service': svc, 'name': name, 'kind': kind,
             'start': synth.iso(start, True), 'end': synth.iso(start + dur, True), 'status': 'UNSET'}
        if parent:
            s['parent_span_id'] = parent['span_id']
        s.update(kw)
        traces.append(s)
        return s
    for k in range(10 + n_post):
        post = k >= 10
        st = T0 + (5.0 + 10.0 * k if not post else 310.0 + 10.0 * (k - 10))
        child = 1.0 if post and post_kind == 'inherited' else 0.03
        own = 1.0 if post and post_kind == 'own' else 0.02
        wait = 2.0 if post and post_kind == 'delay' else 0.01
        tid = '%032x' % (k + 1)
        pr = span(tid, None, 'svc-010', 'queue publish', 'PRODUCER', st, 0.002, queue_slot='q0')
        c = span(tid, pr, 'svc-011', 'queue consume', 'CONSUMER', st + wait, own + child, queue_slot='q0')
        cl = span(tid, c, 'svc-011', 'http client', 'CLIENT', st + wait + own, child)
        span(tid, cl, 'svc-012', 'http POST /work', 'SERVER', st + wait + own + 0.001, child - 0.002)
    win = {'start': synth.iso(T0, True), 'end': synth.iso(T0 + 600.0, True)}
    return view_of({'schema_version': 'arena.brainview.v1', 'window': win,
                    'completeness': {k: {'status': 'COMPLETE', 'covered': dict(win)} for k in
                                     ('logs', 'metrics', 'traces', 'kubernetes')},
                    'logs': [], 'metrics': [], 'traces': traces,
                    'kubernetes': {'pods': [], 'deployments': [], 'events': []}})


class TestR2InheritedConsumerSlowdown(unittest.TestCase):
    H = hyp('QUEUE_CONSUMER_SLOWDOWN', ('queue', 'svc-011', 'q0'))

    def factors(self, view):
        ctx = {'t': T0 + 500.0, 'onset': T0 + 300.0, 'hyps': [self.H], 'signals': {}}
        res = queries.trace_lookup(view, ctx, 'service:svc-011')
        return [f for f, _, _ in res.effects.get(self.H['hypothesis_id'], [])], res

    def test_time_in_slower_dependency_call_is_inherited(self):
        f, res = self.factors(queue_view('inherited'))
        self.assertEqual(f, [0.3])
        q = res.result['queue']['q0']
        self.assertGreaterEqual(q['consume_ratio'], 2.0)
        self.assertLess(q['own_time_ratio'], 1.3)

    def test_own_slowdown_still_supports(self):
        self.assertEqual(self.factors(queue_view('own'))[0], [3.0])

    def test_queue_delay_without_slower_consume_still_supports(self):
        self.assertEqual(self.factors(queue_view('delay'))[0], [3.0])

    def test_too_few_consumer_spans_is_neutral(self):
        # fewer than MIN_SPANS post-onset consumer spans: no ratio, no factor (as before)
        f, res = self.factors(queue_view('inherited', n_post=queries.MIN_SPANS - 1))
        self.assertEqual(f, [])
        self.assertIsNone(res.result['queue']['q0']['own_time_ratio'])


NOT_CERTAIN = re.compile(r'\b(exact|exactly|certainly|certain)\b', re.I)


def overstated(text):
    """Occurrences of exact/certain wording that are not the negation 'not certain'."""
    return [m.group(0) for m in NOT_CERTAIN.finditer(text) if text[max(0, m.start() - 4):m.start()].lower() != 'not ']


class TestUncertainty(unittest.TestCase):
    def test_every_incident_decision_states_its_uncertainty(self):
        for sc in ('db', 'deploy', 'crash'):
            d, t, _ = decide(view_of(synth.build(sc)), {}, at='+450', data_state='SYNTHETIC')
            self.assertEqual(contracts.problems(d) + contracts.problems(t), [])
            u = [c for c in d['explanation']['claims'] if c['claim'].startswith('uncertainty: ')]
            self.assertEqual(len(u), 1, sc)
            self.assertTrue(u[0]['evidence_ids'])
            ids = {e['evidence_id'] for e in d['evidence']}
            self.assertTrue(set(u[0]['evidence_ids']) <= ids)
            self.assertIn('alternatives by posterior: h-', u[0]['claim'])
            if d['confidence']['evidence_grade'] != 'STRONG':
                self.assertIn('does not establish this diagnosis', u[0]['claim'])
            texts = [d['explanation']['summary']] + [c['claim'] for c in d['explanation']['claims']] + \
                [a['params'].get('summary', '') for a in d['candidate_actions']]
            for x in texts:
                self.assertEqual(overstated(x), [], x)

    def test_dependency_lead_is_dependency_level_and_suspected(self):
        d, _, _ = decide(view_of(synth.build('db')), {}, at='+450', data_state='SYNTHETIC')
        lead = max(d['hypotheses'], key=lambda h: h['posterior'])
        self.assertTrue(lead['suspected_component'].endswith('/datastore:d0:postgres'))
        u = next(c for c in d['explanation']['claims'] if c['claim'].startswith('uncertainty: '))
        self.assertIn('dependency-level', u['claim'])
        esc = [a for a in d['candidate_actions'] if a['kind'] == 'escalate']
        self.assertTrue(esc and all(a['params']['summary'].startswith('suspected ') for a in esc))


class TestNegativeControls(unittest.TestCase):
    def test_healthy_window_no_incident_no_upgrade(self):
        d, _, _ = decide(view_of(synth.build('healthy')), {}, data_state='SYNTHETIC')
        self.assertEqual(d['outcome']['kind'], 'NO_ACTION_NEEDED')
        self.assertEqual([(h['mechanism'], h['status']) for h in d['hypotheses']], [('UNKNOWN', 'REFUTED')])
        self.assertFalse(any(c['claim'].startswith('uncertainty: ') for c in d['explanation']['claims']))

    def test_no_dependency_evidence_no_dependency_hypothesis(self):
        # the db pattern with every datastore signal, span and log removed: nothing may name the datastore
        raw = synth.build('db')
        raw['metrics'] = [m for m in raw['metrics'] if not m['name'].startswith('datastore_')]
        raw['traces'] = [s for s in raw['traces'] if not s.get('datastore_slot')]
        raw['logs'] = [x for x in raw['logs'] if x.get('event') != 'datastore_op']
        d, _, _ = decide(view_of(raw), {}, at='+450', data_state='SYNTHETIC')
        self.assertFalse([h for h in d['hypotheses'] if '/datastore:' in h['suspected_component']])
        lead = max(d['hypotheses'], key=lambda h: h['posterior'])
        self.assertNotIn(lead['mechanism'], ('DB_LOCK_CONTENTION', 'CACHE_LATENCY', 'OBJECT_STORE_LATENCY',
                                             'QUEUE_CONSUMER_SLOWDOWN'))

    def test_inherited_rule_does_not_fire_without_child_slowdown(self):
        # consumer slowed in its own processing (no child slowdown): the R2 contradiction never applies
        f, res = TestR2InheritedConsumerSlowdown('test_own_slowdown_still_supports').factors(queue_view('own'))
        self.assertNotIn(0.3, f)


if __name__ == '__main__':
    unittest.main(verbosity=1)
