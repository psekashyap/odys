"""Focused tests for the revision-2 Brain: score gate intake, the bounded re-investigation lifecycle and causality.

    python3 -I -m unittest discover -s apps/odys-brain/tests -p 'test_*.py'
"""
import copy
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(TESTS)
REPO = os.path.dirname(os.path.dirname(APP))
for p in (APP, TESTS):
    if p not in sys.path:
        sys.path.insert(0, p)

import brain  # noqa: E402
import synth  # noqa: E402
from odys_brain import sequence as seqmod  # noqa: E402
from odys_brain.common import Refused, contracts, sha256_bytes, ts  # noqa: E402
from odys_brain.decide import decide  # noqa: E402
from odys_brain.view import View, load_view  # noqa: E402
from test_brain import EXAMPLES, FIXTURES, TestCausality, bind, valid  # noqa: E402

EP = 'ep-syn'


def synth_view(scenario):
    raw = synth.dumps(synth.build(scenario))
    return View(json.loads(raw), sha256_bytes(raw))


def canon(x):
    return json.dumps(x, sort_keys=True)


def example(name):
    with open(os.path.join(EXAMPLES, name)) as fh:
        return json.load(fh)


def scored(verdict='ANOMALOUS', stream='M5-D01'):
    """A SYNTHETIC SCORED record with a defined threshold and the given verdict (unbound, unsealed)."""
    r = {k: v for k, v in example('score.scored-synthetic.json').items() if k != 'seal'}
    r['stream'] = dict(r['stream'], stream_id=stream)
    r['threshold'] = {'defined': True, 'source': 'SYNTHETIC test threshold', 'value': 0.3}
    r['score'] = 0.42 if verdict == 'ANOMALOUS' else 0.1
    r['verdict'] = verdict
    return r


def run_investigate(view, scores=(), data_state='SYNTHETIC'):
    out = tempfile.mkdtemp()
    try:
        seq, ds, trs = brain.investigate(view, {}, os.path.join(out, 'inv'), scores=scores, data_state=data_state,
                                         episode_ref=EP)
        s2, d2, probs = brain.check_sequence(os.path.join(out, 'inv'))
        return seq, ds, trs, probs, out
    except Exception:
        shutil.rmtree(out)
        raise


def norm(d):
    """A decision without ids, seals, rev-2 sequence fields and wall-clock values (content only)."""
    ev = {e['evidence_id']: (e['kind'], e['json_pointer'], e['summary']) for e in d['evidence']}
    return {'opened_at': d['incident']['opened_at'], 'evidence': sorted(ev.values()),
            'trigger': [ev[i] for i in d['incident']['trigger_evidence_ids']],
            'hyps': [(h['hypothesis_id'], h['prior'], h['posterior'], h['status'],
                      [ev[i] for i in h['supporting_evidence_ids']], [ev[i] for i in h['contradicting_evidence_ids']])
                     for h in d['hypotheses']],
            'actions': [(a['kind'], a['target'], a['status'], a['params'], a['rejection_reason'])
                        for a in d['candidate_actions']],
            'outcome': d['outcome']['kind'], 'confidence': d['confidence'], 'policy': d['policy']['result'],
            'investigation': (d['investigation']['rounds'], d['investigation']['queries'],
                              d['investigation']['termination'])}


class TestSchedule(unittest.TestCase):
    def test_constants_fixed_and_hashed(self):
        self.assertEqual((seqmod.DETECTION, seqmod.REASSESS_EVERY_S, seqmod.MAX_REASSESSMENTS, seqmod.HORIZON_S,
                          seqmod.EXPIRES_AFTER_S), ('EVERY_OBSERVED_SAMPLE_INSTANT', 30, 12, 360, 150))
        self.assertEqual(seqmod.RESOLUTION_RULE, 'SYMPTOMS_RESOLVED when, at two consecutive reassessment cutoffs, '
                         'none of the signals the detector monitors is outside its baseline band')
        self.assertEqual(seqmod.POLICY_SHA256, contracts.sha256_obj(seqmod.SCHEDULE))
        self.assertEqual(seqmod.schedule_record()['policy_sha256'], seqmod.POLICY_SHA256)

    def test_plan_on_regular_gappy_and_short_grids(self):
        def grid(times):
            return [(synth.T0 + x, synth.iso(synth.T0 + x)) for x in times]
        g = grid([15 * i for i in range(1, 49)])
        plan, stop = seqmod.reassessment_plan(g, 9)          # detection at 150 s
        self.assertEqual([g[j][0] - g[9][0] for _, j in plan], [30.0 * k for k in range(1, 13)])
        self.assertEqual(stop, 'REASSESSMENT_BUDGET_EXHAUSTED')
        plan, stop = seqmod.reassessment_plan(g, 37)         # detection at 570 s: the view ends at 720 s
        self.assertEqual(len(plan), 5)
        self.assertEqual(stop, 'END_OF_OBSERVATION')
        gap = grid([0, 15, 100, 400, 405])                   # a gap: k=1..3 share t=100, then nothing within 360 s
        plan, stop = seqmod.reassessment_plan(gap, 0)
        self.assertEqual([gap[j][0] - gap[0][0] for _, j in plan], [100.0])   # k=4 would be 400 s > horizon
        self.assertEqual(stop, 'HORIZON_REACHED')


class TestLifecycle(unittest.TestCase):
    def test_synthetic_sequences(self):
        for sc in ('db', 'deploy', 'crash'):
            view = synth_view(sc)
            seq, ds, trs, probs, out = run_investigate(view)
            try:
                self.assertEqual(probs, [], sc)
                self.assertEqual(seq['final_reason'], 'SYMPTOMS_RESOLVED', sc)
                self.assertEqual(ds[-1]['outcome']['kind'], 'NO_ACTION_NEEDED')
                self.assertTrue(ds[-1]['sequence']['final'])
                self.assertLessEqual(len(ds), 1 + seqmod.MAX_REASSESSMENTS)
                self.assertEqual({d['incident']['incident_id'] for d in ds}, {seq['incident_id']})
                self.assertEqual({d['incident']['opened_at'] for d in ds}, {ds[0]['incident']['opened_at']})
                self.assertEqual(ds[0]['data_cutoff'], seq['decisions'][0]['data_cutoff'])
                keys = {}
                for i, d in enumerate(ds):
                    q = d['sequence']
                    self.assertEqual(q['index'], i)
                    self.assertEqual(q['previous_decision_sha256'], ds[i - 1]['seal']['content_sha256'] if i else None)
                    self.assertEqual(q['final'], i == len(ds) - 1)
                    self.assertEqual(d['expires_at'] is not None, d['outcome']['kind'] == 'RECOMMEND')
                    if d['expires_at']:
                        self.assertAlmostEqual(ts(d['expires_at']) - ts(d['decided_at']), 150.0, places=3)
                    for a in d['candidate_actions']:
                        k = (a['kind'], a['target'])
                        self.assertEqual(keys.setdefault(k, a['idempotency_key']), a['idempotency_key'])
                    if i:
                        self.assertAlmostEqual(ts(d['data_cutoff']) - ts(ds[0]['data_cutoff']), 30.0 * i, delta=1e-3)
                # write-once 0444 files; a second run into the same directory is refused
                for n in range(len(ds)):
                    for f in ('trace.json', 'decision.json'):
                        mode = os.stat(os.path.join(out, 'inv', 'd%03d' % n, f)).st_mode
                        self.assertFalse(mode & (stat.S_IWUSR | stat.S_IWGRP | stat.S_IWOTH))
                with self.assertRaises(Refused):
                    brain.investigate(view, {}, os.path.join(out, 'inv'), data_state='SYNTHETIC', episode_ref=EP)
            finally:
                shutil.rmtree(out)

    def test_no_incident(self):
        seq, ds, trs, probs, out = run_investigate(synth_view('healthy'))
        shutil.rmtree(out)
        self.assertEqual(probs, [])
        self.assertEqual((seq['incident_id'], seq['final_reason'], seq['decisions'], ds), (None, 'NO_INCIDENT', [], []))

    def test_detection_is_the_first_opening_instant_and_decision0_is_decide_there(self):
        for sc in ('db', 'crash'):
            view = synth_view(sc)
            seq, ds, trs, probs, out = run_investigate(view)
            shutil.rmtree(out)
            cut = ds[0]['data_cutoff']
            for t, at in view.sample_instants():
                if t >= ts(cut) - 1e-6:
                    break
                d = decide(view, {}, at=at, data_state='SYNTHETIC', episode_ref=EP)[0]
                self.assertTrue(d['incident']['incident_id'].startswith('noinc-'), (sc, at))
            d = decide(view, {}, at=cut, data_state='SYNTHETIC', episode_ref=EP)[0]
            self.assertEqual(norm(d), norm(ds[0]), sc)

    def test_changes_are_explained_with_evidence(self):
        for sc in ('db', 'crash'):
            view = synth_view(sc)
            seq, ds, trs, probs, out = run_investigate(view)
            shutil.rmtree(out)
            to_none = [d for d in ds if d['sequence']['changes']['outcome_after'] == 'NO_ACTION_NEEDED'
                       and d['sequence']['changes']['outcome_before'] != 'NO_ACTION_NEEDED']
            self.assertTrue(to_none, sc)
            for d in to_none:
                evs = {e['evidence_id']: e for e in d['evidence']}
                rs = [r for r in d['sequence']['changes']['reasons'] if r['text'].startswith('outcome changed')]
                self.assertEqual(len(rs), 1)
                self.assertTrue(rs[0]['evidence_ids'] and set(rs[0]['evidence_ids']) <= set(evs))
                cited = [evs[i]['summary'] for i in rs[0]['evidence_ids']]
                if d['sequence']['final'] and seq['final_reason'] == 'SYMPTOMS_RESOLVED':
                    self.assertIn('stop rule', rs[0]['text'])
                    self.assertTrue(any('outside its baseline band at the reassessment cutoffs' in c for c in cited))
                else:   # decide's own activity check, not the stop rule: says so and cites what it found
                    self.assertIn('stop rule has not fired', rs[0]['text'])
                    self.assertTrue(any(c.startswith('symptoms not active at the cutoff') for c in cited))
            self.assertTrue(any(not d['sequence']['final'] for d in to_none) or sc == 'db')


def five_second_view(dilute):
    """A SYNTHETIC 5 s-cadence view: svc-000 serves 20 requests per 5 s; from offset 295 s its HTTP 5xx ratio is 0.5.
    dilute=False: the errors last to 500 s, so at a later cutoff the confirming 15 s bucket holds more samples and the
    detector dates the confirmation later (re-dating). dilute=True: only the 295-310 s samples are bad and the 315 s and
    320 s samples carry 1000 good requests each, so at a later cutoff the bucket is back in band (no active incident)."""
    t0 = synth.T0
    ok = bad = 0.0
    s_ok, s_bad = [], []
    for k in range(1, 145):
        off = 5 * k
        if dilute:
            e, g = (10, 10) if 295 <= off <= 310 else (0, 1000 if off in (315, 320) else 20)
        else:
            e, g = (10, 10) if 295 <= off <= 500 else (0, 20)
        ok += g
        bad += e
        s_ok.append({'at': synth.iso(t0 + off), 'value': ok})
        s_bad.append({'at': synth.iso(t0 + off), 'value': bad})
    win = {'start': synth.iso(t0, True), 'end': synth.iso(t0 + 720, True)}
    raw = {'schema_version': 'arena.brainview.v1', 'window': win,
           'completeness': {k: {'status': 'COMPLETE', 'covered': dict(win)}
                            for k in ('logs', 'metrics', 'traces', 'kubernetes')},
           'logs': [], 'traces': [], 'kubernetes': {'pods': [], 'deployments': [], 'events': []},
           'metrics': [{'name': 'http_requests_total', 'service': 'svc-000', 'endpoint': '/work', 'status': '200',
                        'samples': s_ok},
                       {'name': 'http_requests_total', 'service': 'svc-000', 'endpoint': '/work', 'status': '500',
                        'samples': s_bad}]}
    b = synth.dumps(raw)
    return View(json.loads(b), sha256_bytes(b))


class TestOnlineIncidentIdentity(unittest.TestCase):
    """On 5 s data the detector, re-run at a later cutoff, may date the incident differently or confirm nothing.
    Decision 0 fixes incident_id and opened_at; reassessments keep them and say what the detector now finds."""

    def test_redating_keeps_the_incident_and_explains_it(self):
        view = five_second_view(dilute=False)
        seq, ds, trs, probs, out = run_investigate(view)
        self.addCleanup(shutil.rmtree, out)
        self.assertEqual(probs, [])
        opened = ds[0]['incident']['opened_at']
        self.assertEqual(ts(opened) - view.t0, 310.0)                  # first sample of the second anomalous bucket
        self.assertEqual({d['incident']['opened_at'] for d in ds}, {opened})
        self.assertEqual({d['incident']['incident_id'] for d in ds}, {seq['incident_id']})
        # the detector alone, at the first reassessment cutoff, dates the opening later (the bucket gained samples)
        alone = decide(view, {}, at=ds[1]['data_cutoff'], data_state='SYNTHETIC', episode_ref=EP)[0]
        self.assertGreater(ts(alone['incident']['opened_at']), ts(opened))
        redated = [d for d in ds[1:] if any('the detector dates the onset at' in c['claim']
                                            for c in d['explanation']['claims'])]
        self.assertTrue(redated)
        for d in redated:
            c = next(c for c in d['explanation']['claims'] if 'the detector dates the onset at' in c['claim'])
            e = next(x for x in d['evidence'] if x['evidence_id'] == c['evidence_ids'][0])
            self.assertIn(c['evidence_ids'][0], d['incident']['trigger_evidence_ids'])
            self.assertRegex(e['json_pointer'], r'^/metrics/\d+/samples/\d+$')
            self.assertIn('keeps the id and opened_at %s' % opened, c['claim'])
            with open(os.path.join(out, 'inv', 'd%03d' % d['sequence']['index'], 'run.json')) as fh:
                self.assertEqual(json.load(fh)['redating']['kind'], 'REDATED')
        self.assertIsNone(ds[0]['sequence']['changes']['leading_before'])
        with open(os.path.join(out, 'inv', 'd000', 'run.json')) as fh:
            self.assertIsNone(json.load(fh)['redating'])

    def test_no_active_incident_at_a_reassessment_takes_the_not_active_path(self):
        view = five_second_view(dilute=True)
        seq, ds, trs, probs, out = run_investigate(view)
        self.addCleanup(shutil.rmtree, out)
        self.assertEqual(probs, [])
        self.assertEqual(ts(ds[0]['incident']['opened_at']) - view.t0, 310.0)
        alone = decide(view, {}, at=ds[1]['data_cutoff'], data_state='SYNTHETIC', episode_ref=EP)[0]
        self.assertTrue(alone['incident']['incident_id'].startswith('noinc-'))   # the detector alone: nothing
        d1 = ds[1]
        self.assertEqual(d1['incident']['incident_id'], seq['incident_id'])
        self.assertEqual(d1['incident']['opened_at'], ds[0]['incident']['opened_at'])
        self.assertEqual(d1['outcome']['kind'], 'NO_ACTION_NEEDED')
        self.assertTrue(any('no active incident' in c['claim'] for c in d1['explanation']['claims']))
        rs = [r['text'] for r in d1['sequence']['changes']['reasons']]
        self.assertTrue(any('stop rule has not fired' in r for r in rs) or d1['sequence']['final'])
        # the stop rule decides the end; no new final_reason. Since A8 it reads only the latest complete bucket, so the
        # partial cutoff bucket of 5 s data no longer keeps the request-rate signal "outside" and the symptoms resolve
        self.assertEqual(seq['final_reason'], 'SYMPTOMS_RESOLVED')
        self.assertEqual(ds[-1]['outcome']['kind'], 'NO_ACTION_NEEDED')


class TestObservationTimeRule(unittest.TestCase):
    """A8: the stop rule's band test evaluates only the latest complete 15 s bucket at the cutoff."""

    def test_rule_is_in_the_hashed_schedule(self):
        self.assertIn('latest COMPLETE', seqmod.SCHEDULE['observation_time_rule'])
        self.assertEqual(seqmod.POLICY_SHA256, contracts.sha256_obj(seqmod.SCHEDULE))
        self.assertNotEqual(seqmod.POLICY_SHA256, '7756c6a430eb30ccc67ef1bd24c4f84ed2315e8c5cb3c9e0939b3ecea792f78d')

    def test_latest_complete_bucket(self):
        view = five_second_view(dilute=False)
        for off, b in ((310, 20), (315, 20), (320, 20), (322.5, 21), (325, 21), (300, 19), (299.999, 19)):
            self.assertEqual(seqmod.latest_complete_bucket(view, view.t0 + off), b, off)
        g = synth_view('db')                      # 15 s data: the sample at a bucket's end belongs to that bucket
        t = g.sample_instants()[30][0]
        self.assertEqual(seqmod.latest_complete_bucket(g, t), g.bucket(t) - 1)

    def test_band_test_is_prefix_invariant_and_ignores_later_data(self):
        raw = synth.build('db')
        sha = sha256_bytes(synth.dumps(raw))
        view = View(raw, sha)
        for t, _ in view.sample_instants()[10::7]:
            a = seqmod.outside_band(view, t)
            self.assertEqual(a, seqmod.outside_band(view.prefix(t), t))
            m = View(TestCausality._mutate_after(None, raw, t), sha)
            self.assertEqual(a, seqmod.outside_band(m, t))
            self.assertEqual(a, seqmod.outside_band(m.prefix(t), t))
        v5 = five_second_view(dilute=False)
        for t, _ in v5.sample_instants()[50::9]:
            self.assertEqual(seqmod.outside_band(v5, t), seqmod.outside_band(v5.prefix(t), t))

    def test_5s_symptoms_really_resolve(self):
        view = five_second_view(dilute=False)    # errors 295..500 s, then healthy
        seq, ds, trs, probs, out = run_investigate(view)
        self.addCleanup(shutil.rmtree, out)
        self.assertEqual(probs, [])
        self.assertEqual(seq['final_reason'], 'SYMPTOMS_RESOLVED')
        self.assertEqual(ds[-1]['outcome']['kind'], 'NO_ACTION_NEEDED')
        self.assertGreater(ts(ds[-1]['data_cutoff']) - view.t0, 500.0)
        for d in ds[1:]:
            if ts(d['data_cutoff']) - view.t0 < 500.0:
                self.assertFalse(d['sequence']['final'])


def candidate_view(errors, stale=None, preroll=True, extra=None):
    """A SYNTHETIC candidate-shaped (RC-1..RC-4) 5 s view. errors: {service: (from_s, to_s)} with a 0.5 HTTP 5xx ratio
    in that range. svc-000 has a scrape_timestamp_seconds series (svc-001 has none, so its instants are UNKNOWN);
    stale=(from_s, to_s) makes svc-000's scrape timestamp stop advancing there (STALE). Also carries
    downstream_attempts_total with `attempt`, an r<n> call slot, and (preroll) window.metrics_from = start - 15 s with
    three pre-roll samples per counter series."""
    t0 = synth.T0
    offs = ([-15, -10, -5] if preroll else []) + [5 * k for k in range(0, 145)]
    metrics = []

    def counter(name, labels, inc):
        acc, out = 0.0, []
        for off in offs:
            acc += inc(off)
            out.append({'at': synth.iso(t0 + off), 'value': acc})
        metrics.append(dict(labels, name=name, samples=out))
    for svc in ('svc-000', 'svc-001'):
        lo, hi = errors.get(svc, (None, None))
        bad = (lambda o, lo=lo, hi=hi: lo is not None and lo <= o <= hi)
        counter('http_requests_total', {'service': svc, 'endpoint': '/work', 'status': '200'},
                lambda o, bad=bad: 10 if bad(o) else 20)
        counter('http_requests_total', {'service': svc, 'endpoint': '/work', 'status': '500'},
                lambda o, bad=bad: 10 if bad(o) else 0)
    counter('downstream_calls_total', {'service': 'svc-000', 'call_slot': 'r0', 'outcome': 'ok'}, lambda o: 20)
    counter('downstream_attempts_total', {'service': 'svc-000', 'call_slot': 'r0', 'attempt': 'first'}, lambda o: 20)
    sc, last = [], None
    for off in offs:
        v = t0 + off - 0.4
        if stale and stale[0] <= off <= stale[1]:
            v = last
        last = v
        sc.append({'at': synth.iso(t0 + off), 'value': v})
    metrics.append({'name': 'scrape_timestamp_seconds', 'service': 'svc-000', 'samples': sc})
    for m in extra or ():
        metrics.append(m)
    win = {'start': synth.iso(t0, True), 'end': synth.iso(t0 + 720, True)}
    if preroll:
        win['metrics_from'] = synth.iso(t0 - 15, True)
    raw = {'schema_version': 'arena.brainview.v1', 'window': win,
           'completeness': {k: {'status': 'COMPLETE', 'covered': {'start': win['start'], 'end': win['end']}}
                            for k in ('logs', 'metrics', 'traces', 'kubernetes')},
           'logs': [], 'traces': [], 'kubernetes': {'pods': [], 'deployments': [], 'events': []}, 'metrics': metrics}
    return raw


def as_view(raw):
    b = synth.dumps(raw)
    return View(json.loads(b), sha256_bytes(b))


class TestCandidateShape(unittest.TestCase):
    def test_loader_accepts_candidate_fields_and_enforces_the_window(self):
        from odys_brain.view import window_problems
        self.assertEqual(window_problems(as_view(candidate_view({}))), [])
        raw = candidate_view({}, preroll=False)
        self.assertEqual(window_problems(as_view(raw)), [])
        late = candidate_view({})
        late['metrics'][0]['samples'].append({'at': synth.iso(synth.T0 + 725), 'value': 1e6})
        self.assertTrue(any('after window.end' in p for p in window_problems(as_view(late))))
        early = candidate_view({})
        del early['window']['metrics_from']
        self.assertTrue(any('before window.start' in p for p in window_problems(as_view(early))))
        too_early = candidate_view({})
        too_early['metrics'][0]['samples'].insert(0, {'at': synth.iso(synth.T0 - 30), 'value': 0.0})
        self.assertTrue(any('before window.metrics_from' in p for p in window_problems(as_view(too_early))))
        with tempfile.TemporaryDirectory() as tmp:
            f = os.path.join(tmp, 'brainview.json')
            with open(f, 'wb') as fh:
                fh.write(synth.dumps(late))
            with self.assertRaises(Refused):
                load_view(f)

    def test_preroll_is_history_not_an_observation_instant(self):
        view = as_view(candidate_view({'svc-000': (295, 500)}))
        inst = view.sample_instants()
        self.assertGreaterEqual(inst[0][0], view.t0)
        seq, ds, trs, probs, out = run_investigate(view)
        self.addCleanup(shutil.rmtree, out)
        self.assertEqual(probs, [])
        self.assertGreater(ts(ds[0]['incident']['opened_at']), view.t0)
        self.assertGreaterEqual(ts(ds[0]['data_cutoff']), view.t0)
        self.assertEqual(seq['final_reason'], 'SYMPTOMS_RESOLVED')
        # the same incident without pre-roll is detected at the same instant
        seq2, ds2, _, probs2, out2 = run_investigate(as_view(candidate_view({'svc-000': (295, 500)}, preroll=False)))
        self.addCleanup(shutil.rmtree, out2)
        self.assertEqual(ds2[0]['incident']['opened_at'], ds[0]['incident']['opened_at'])

    def test_stale_points_are_never_anomalies(self):
        fresh = as_view(candidate_view({'svc-000': (295, 340)}))
        stale = as_view(candidate_view({'svc-000': (295, 340)}, stale=(290, 345)))
        self.assertEqual(stale.freshness('svc-000', stale.t0 + 300), 'STALE')
        self.assertEqual(fresh.freshness('svc-000', fresh.t0 + 300), 'FRESH')
        self.assertEqual(fresh.freshness('svc-001', fresh.t0 + 300), 'UNKNOWN')
        a = run_investigate(fresh)
        b = run_investigate(stale)
        for r in (a, b):
            self.addCleanup(shutil.rmtree, r[4])
        self.assertIsNotNone(a[0]['incident_id'])                     # fresh errors open an incident
        self.assertEqual(b[0]['final_reason'], 'NO_INCIDENT')          # the same values on stale points do not
        sig = stale.signals(stale.t_end)[('http_err', 'svc-000')]
        self.assertTrue(sig.stale)
        self.assertFalse(set(sig.anomalous) & set(sig.stale))

    def test_unknown_freshness_is_recorded_as_evidence_quality(self):
        view = as_view(candidate_view({'svc-001': (295, 500)}))
        seq, ds, trs, probs, out = run_investigate(view)
        self.addCleanup(shutil.rmtree, out)
        self.assertEqual(probs, [])
        notes = [e['summary'] for e in ds[0]['evidence'] if 'evidence quality' in e['summary']]
        self.assertTrue(notes)
        self.assertTrue(all('svc-001 scrape freshness' in n and n.endswith('is UNKNOWN]') for n in notes))
        # a view without the freshness family records nothing
        plain = synth_view('db')
        seq2, ds2, _, _, out2 = run_investigate(plain)
        self.addCleanup(shutil.rmtree, out2)
        self.assertIsNone(plain.fresh)
        self.assertFalse([e for d in ds2 for e in d['evidence'] if 'evidence quality' in e['summary']])

    def test_r_call_slots_and_attempts_are_tolerated(self):
        view = as_view(candidate_view({'svc-000': (295, 500)}))
        sig = view.signals(view.t_end)
        self.assertIn(('dn_err', 'svc-000', 'r0'), sig)
        self.assertFalse([k for k in sig if 'first' in k])            # attempts are not a Brain signal family

    def test_prefix_invariance_on_a_candidate_view(self):
        raw = candidate_view({'svc-000': (295, 500)}, stale=(400, 420))
        view = as_view(raw)
        for t, at in view.sample_instants()[40::17]:
            a = decide(view, {}, at=at, data_state='SYNTHETIC', episode_ref=EP)
            b = decide(view.prefix(t), {}, at=at, data_state='SYNTHETIC', episode_ref=EP)
            self.assertEqual(canon(a[0]), canon(b[0]), at)
            self.assertEqual(canon(a[1]), canon(b[1]), at)


def gauge_view(thin=False, preroll=False):
    """SYNTHETIC 5 s view (samples at 5 s, 10 s, ...) with two replica series per gauge (inflight_requests,
    queue_depth) plus HTTP counters; thin=True keeps only the last sample of each 15 s bucket (offsets 5, 20, 35, ...),
    which is what a 15 s scrape of the same series would see. preroll adds samples at -15, -10, -5 s and
    window.metrics_from."""
    t0 = synth.T0
    grid = ([-15, -10, -5] if preroll else []) + [5 * k for k in range(1, 145)]
    offs = [o for o in grid if not thin or o % 15 == 5]
    def g(o, r):
        return float((o * 7 + r * 13) % 23) + (40.0 if 300 <= o <= 400 else 0.0)
    metrics = []
    for r in (0, 1):
        metrics.append({'name': 'inflight_requests', 'service': 'svc-000',
                        'samples': [{'at': synth.iso(t0 + o), 'value': g(o, r)} for o in offs]})
        metrics.append({'name': 'queue_depth', 'service': 'svc-001', 'queue_slot': 'q0',
                        'samples': [{'at': synth.iso(t0 + o), 'value': g(o, r + 2) * 2} for o in offs]})
    for st, per in (('200', 20), ('500', 3)):
        acc, smp = 1000.0, []
        for o in grid:                  # the same counter, observed at fewer instants when thinned
            acc += per + (o % 7)
            if o in offs:
                smp.append({'at': synth.iso(t0 + o), 'value': acc})
        metrics.append({'name': 'http_requests_total', 'service': 'svc-000', 'endpoint': '/work', 'status': st,
                        'samples': smp})
    win = {'start': synth.iso(t0, True), 'end': synth.iso(t0 + 720, True)}
    if preroll:
        win['metrics_from'] = synth.iso(t0 - 15, True)
    raw = {'schema_version': 'arena.brainview.v1', 'window': win,
           'completeness': {k: {'status': 'COMPLETE', 'covered': {'start': win['start'], 'end': win['end']}}
                            for k in ('logs', 'metrics', 'traces', 'kubernetes')},
           'logs': [], 'traces': [], 'kubernetes': {'pods': [], 'deployments': [], 'events': []}, 'metrics': metrics}
    return as_view(raw)


class TestCadenceIndependentBuckets(unittest.TestCase):
    def test_5s_view_equals_its_15s_thinning(self):
        full, thin = gauge_view(), gauge_view(thin=True)
        t = full.t_end
        a, b = full.signals(t), thin.signals(t)
        self.assertEqual(sorted(a), sorted(b))
        for k in a:
            if k[0] in ('inflight', 'q_depth', 'http_rate', 'http_err'):
                # the 5 s view also has a last, incomplete bucket (715 s, 720 s) that a 15 s scrape never reaches
                self.assertLessEqual(set(a[k].points) - set(b[k].points), {48}, k)
                self.assertLessEqual(set(b[k].points), set(a[k].points), k)
                for bk in b[k].points:
                    self.assertAlmostEqual(a[k].points[bk], b[k].points[bk], places=9, msg=(k, bk))
        # a gauge point is the sum over replicas of each replica's last value in the bucket, not the sum of samples
        g = a[('inflight', 'svc-000')]
        self.assertAlmostEqual(g.points[21], sum(float((320 * 7 + r * 13) % 23) + 40.0 for r in (0, 1)))

    def test_preroll_only_feeds_the_first_in_window_increase(self):
        v = gauge_view(preroll=True)
        sig = v.signals(v.t_end)
        self.assertFalse([b for s in sig.values() for b in s.points if b < 0])
        rate = sig[('http_rate', 'svc-000')].points
        # bucket 0 holds the in-window samples at 5 s only: increase from the last pre-roll sample (-5 s)
        inc = sum(per + (o % 7) for per in (20, 3) for o in (5,))
        self.assertAlmostEqual(rate[0], inc / 15.0)
        self.assertEqual(v.sample_instants()[0][0], v.t0 + 5)
        # the pre-roll does not change any later bucket
        plain = gauge_view().signals(v.t_end)
        for k in sig:
            for bk in sig[k].points:
                if bk > 0:
                    self.assertAlmostEqual(sig[k].points[bk], plain[k].points[bk], places=9)


class TestCausalCutoffs(unittest.TestCase):
    def _cutoffs(self, view):
        inst = view.sample_instants()
        return [inst[i][1] for i in (5, 12, 20, 25, 33, 41)]

    def test_full_view_equals_prefix_view_byte_for_byte(self):
        views = [synth_view(s) for s in ('db', 'deploy', 'crash', 'healthy')] + [load_view(FIXTURES[0])[0]]
        for view in views:
            for at in self._cutoffs(view):
                t = ts(at)
                a = decide(view, {}, at=at, data_state='SYNTHETIC', episode_ref=EP)
                b = decide(view.prefix(t), {}, at=at, data_state='SYNTHETIC', episode_ref=EP)
                # a physically truncated view (written out and re-read), under the sealed view's hash
                c = decide(View(json.loads(json.dumps(view.prefix(t).raw)), view.sha), {}, at=at,
                           data_state='SYNTHETIC', episode_ref=EP)
                for x in (b, c):
                    self.assertEqual(canon(a[0]), canon(x[0]), at)
                    self.assertEqual(canon(a[1]), canon(x[1]), at)

    def test_prefix_withholds_later_data_and_keeps_pointers(self):
        view = load_view(FIXTURES[0])[0]
        t = view.t0 + 300
        pv = view.prefix(t)
        self.assertEqual(len(pv.raw['metrics']), len(view.raw['metrics']))
        for m, full in zip(pv.raw['metrics'], view.raw['metrics']):
            self.assertEqual(len(m['samples']), len(full['samples']))
            for x, y in zip(m['samples'], full['samples']):
                self.assertTrue(x is None if ts(y['at']) > t else x is y)
        self.assertEqual(len(pv.raw['traces']), len(view.raw['traces']))
        for s, full in zip(pv.raw['traces'], view.raw['traces']):
            self.assertTrue(s is None if ts(full['end']) > t else s is full)
        self.assertTrue(all(x is None or ts(x['at']) <= t for x in pv.raw['logs']))
        self.assertEqual(pv.sha, view.sha)

    def test_sequence_unchanged_by_data_after_a_cutoff(self):
        raw = synth.build('db')
        sha = sha256_bytes(synth.dumps(raw))
        a = run_investigate(View(raw, sha))
        cut = ts(a[1][4]['data_cutoff'])
        b = run_investigate(View(TestCausality._mutate_after(None, raw, cut), sha))
        for r in (a, b):
            shutil.rmtree(r[4])
        for x, y in zip(a[1], b[1]):
            if ts(x['data_cutoff']) > cut:
                break
            self.assertEqual(canon(x), canon(y), x['data_cutoff'])


class TestScoreGate(unittest.TestCase):
    def _decide(self, view, scores, at='+450'):
        return decide(view, {}, at=at, data_state='SYNTHETIC', episode_ref=EP, scores=scores)

    def test_experimental_shadow_scores_are_observation_only(self):
        """An M5 score under M5_SHADOW_COMPUTATIONAL_PARITY (parity_evidence) is refused as decision evidence with
        EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE: listed, never admitted, never cited, and the decision is otherwise the
        decision made without it. An M1 record beside it is admitted as before."""
        view = synth_view('deploy')
        pe = {'class': 'M5_SHADOW_COMPUTATIONAL_PARITY', 'historical_golden_parity': False, 'scope': 'SHADOW_ONLY',
              'evidence_sha256sums_sha256': 'c' * 64, 'reference_package_sha256': 'f' * 64, 'limitations': ['SYNTHETIC test limitation']}
        m5 = bind(dict(example('score.scored-synthetic.json'), parity_evidence=pe), view, episode_ref=EP)
        m1 = bind(example('score.not-scoreable.json'), view, episode_ref=EP)
        self.assertEqual(contracts.problems(m5), [])
        d, t, side = self._decide(view, [m1, m5])
        valid(self, d, t)
        self.assertEqual(d['inputs']['rejected_scores'], [{
            'score_sha256': m5['seal']['content_sha256'], 'reason': 'EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE',
            'detail': 'score under an experimental evidence class (M5_SHADOW_COMPUTATIONAL_PARITY): recorded for observation only, '
                      'never evidence for a decision'}])
        self.assertEqual(d['inputs']['score_sha256s'], [m1['seal']['content_sha256']])
        self.assertNotIn(m5['seal']['content_sha256'], json.dumps(d['evidence']))
        # without the experimental record the decision's reasoning is the same
        base = self._decide(view, [m1])[0]
        # (the decision identity binds every offered and refused score hash, as for any refusal: incident_id and the
        # idempotency keys derived from it differ by construction; the reasoning does not)
        def reasoning(x):
            x = copy.deepcopy(x)
            x['incident'].pop('incident_id')
            for c in x['candidate_actions']:
                c.pop('idempotency_key')
            return {k: x[k] for k in ('hypotheses', 'evidence', 'candidate_actions', 'confidence', 'outcome', 'policy', 'incident')}
        self.assertEqual(reasoning(d), reasoning(base))
        # the explanation differs only in that it records the one listed refusal
        self.assertEqual(json.dumps(d['explanation']).replace('(1 refusals listed', '(0 refusals listed'), json.dumps(base['explanation']))
        # the same record WITHOUT parity_evidence (an older producer) is admitted, as before the adoption
        plain = bind(example('score.scored-synthetic.json'), view, episode_ref=EP)
        self.assertIn(plain['seal']['content_sha256'], self._decide(view, [plain])[0]['inputs']['score_sha256s'])

    def test_future_window_is_rejected_then_admitted_later(self):
        view = synth_view('deploy')
        rec = bind(example('score.not-scoreable.json'), view, frm=465, to=480, episode_ref=EP)
        d, _, side = self._decide(view, [rec])
        # not yet due: refused FUTURE_DATA, counted in the sidecar, not listed (select_scores list_future=False)
        self.assertEqual(d['inputs']['rejected_scores'], [])
        self.assertEqual(side['scores']['refusal_counts'], {'FUTURE_DATA': 1})
        self.assertEqual(d['inputs']['score_sha256s'], [])
        self.assertFalse([e for e in d['evidence'] if e['kind'] == 'MODEL_SCORE'])
        d2 = self._decide(view, [rec], at='+480')[0]
        self.assertEqual(d2['inputs']['score_sha256s'], [rec['seal']['content_sha256']])
        self.assertEqual(d2['inputs']['rejected_scores'], [])
        # observed after the cutoff (rolling inputs) is future data too
        late = bind(example('score.not-scoreable.json'), view, frm=420, to=435, observed=460, episode_ref=EP)
        self.assertEqual(contracts.problems(late)[:1], ['binding.observed_through is after binding.window.to'])

    def test_in_sequence_future_scores_rejected_until_their_window_ends(self):
        view = synth_view('db')
        recs = [bind(example('score.not-scoreable.json'), view, frm=x, to=x + 15, episode_ref=EP)
                for x in range(315, 600, 60)]
        seq, ds, trs, probs, out = run_investigate(view, scores=recs)
        self.addCleanup(shutil.rmtree, out)
        self.assertEqual(probs, [])
        for d in ds:
            c = ts(d['data_cutoff'])
            ends = {r['seal']['content_sha256']: ts(r['binding']['window']['to']) for r in recs}
            self.assertEqual(d['inputs']['rejected_scores'], [])        # not-yet-due records are counted only
            with open(os.path.join(out, 'inv', 'd%03d' % d['sequence']['index'], 'run.json')) as fh:
                n_future = json.load(fh)['scores']['refusal_counts'].get('FUTURE_DATA', 0)
            self.assertEqual(n_future, sum(1 for e in ends.values() if e > c + 1e-6))
            for sha in d['inputs']['score_sha256s']:
                self.assertLessEqual(ends[sha], c + 1e-6)
            self.assertLessEqual(len(d['inputs']['score_sha256s']), 1)   # latest per (stream, subject) only

    def test_per_window_future_records_counted_not_listed(self):
        """100 correctly bound records not yet due plus one tampered record: only the tampered one is listed; the
        counts of every refusal (listed or not) are in the run.json sidecar; the gate lookup still takes its slot."""
        view = synth_view('deploy')
        base = example('score.not-scoreable.json')
        future = [bind(dict(base, score_id='sc-w%03d' % i), view, frm=465 + i, to=480 + i, episode_ref=EP)
                  for i in range(100)]
        due = bind(base, view, episode_ref=EP)
        tampered = dict(due, score_id='sc-tampered')
        d, t, side = self._decide(view, future + [due, tampered])
        valid(self, d, t)
        self.assertEqual(d['inputs']['rejected_scores'],
                         [{'score_sha256': contracts.content_sha256(tampered), 'reason': 'SEAL_INVALID',
                           'detail': 'seal does not match the record content'}])
        self.assertEqual(d['inputs']['score_sha256s'], [due['seal']['content_sha256']])
        self.assertEqual(side['scores']['refusal_counts'], {'FUTURE_DATA': 100, 'SEAL_INVALID': 1})
        self.assertEqual(side['scores']['offered'], 102)
        lookups = [q for r in t['rounds'] for q in r['queries'] if q['kind'] == 'MODEL_SCORE_LOOKUP']
        self.assertEqual(len(lookups), 1)
        self.assertIn('FUTURE_DATA x100', lookups[0]['result_summary'])
        # only future records offered: none listed, none admitted, the lookup slot is still consumed
        d2, t2, side2 = self._decide(view, future)
        self.assertEqual((d2['inputs']['rejected_scores'], d2['inputs']['score_sha256s']), ([], []))
        self.assertEqual(side2['scores']['refusal_counts'], {'FUTURE_DATA': 100})
        self.assertEqual(sum(q['kind'] == 'MODEL_SCORE_LOOKUP' for r in t2['rounds'] for q in r['queries']), 1)
        # and the counts reach the written per-decision run.json of a sequence
        seq, ds, trs, probs, out = run_investigate(view, scores=future + [tampered])
        try:
            self.assertEqual(probs, [])
            with open(os.path.join(out, 'inv', 'd000', 'run.json')) as fh:
                rj = json.load(fh)
            self.assertEqual(rj['scores']['refusal_counts'].get('SEAL_INVALID'), 1)
            self.assertEqual(sum(rj['scores']['refusal_counts'].values()), 101)
            self.assertEqual([x['reason'] for x in ds[0]['inputs']['rejected_scores']], ['SEAL_INVALID'])
        finally:
            shutil.rmtree(out)

    def test_rejected_records_and_reasons(self):
        view = synth_view('deploy')
        ok = bind(example('score.not-scoreable.json'), view, episode_ref=EP)
        tampered = dict(ok, score_id='sc-tampered')
        other_view = dict(bind(example('score.not-scoreable.json'), view, episode_ref=EP))
        other_view['binding'] = dict(other_view['binding'], brainview_sha256='cd' * 32)
        other_view = contracts.seal(other_view)
        other_ep = bind(example('score.not-scoreable.json'), view, episode_ref='ep-other')
        unbound = example('score.not-scoreable.json')
        d = self._decide(view, [ok, tampered, other_view, other_ep, unbound])[0]
        self.assertEqual(d['inputs']['score_sha256s'], [ok['seal']['content_sha256']])
        self.assertEqual(sorted(x['reason'] for x in d['inputs']['rejected_scores']),
                         ['EPISODE_MISMATCH', 'SEAL_INVALID', 'UNBOUND', 'VIEW_MISMATCH'])
        bad = next(x for x in d['inputs']['rejected_scores'] if x['reason'] == 'SEAL_INVALID')
        self.assertEqual(bad['score_sha256'], contracts.content_sha256(tampered))   # not the seal it claims
        srcs = {e['source_sha256'] for e in d['evidence'] if e['kind'] == 'MODEL_SCORE'}
        self.assertEqual(srcs, {ok['seal']['content_sha256']})
        # a SYNTHETIC record never enters a REPLAY decision
        r = decide(view, {}, at='+450', data_state='REPLAY', episode_ref=EP, scores=[ok])[0]
        self.assertEqual([x['reason'] for x in r['inputs']['rejected_scores']], ['DATA_STATE_INCOMPATIBLE'])

    def test_scores_cited_only_for_their_own_service_and_never_move_posteriors(self):
        view = synth_view('deploy')
        base = self._decide(view, [])[0]
        svc000 = bind(scored('ANOMALOUS'), view, subject={'kind': 'SERVICE', 'id': 'svc-000'}, episode_ref=EP)
        svc002 = bind(scored('NOT_ANOMALOUS', 'M5-D02'), view, subject={'kind': 'SERVICE', 'id': 'svc-002'},
                      episode_ref=EP)
        whole = bind(scored('ANOMALOUS', 'M1'), view, subject={'kind': 'VIEW', 'id': 'view'}, episode_ref=EP)
        d, t, _ = self._decide(view, [svc000, svc002, whole])
        valid(self, d, t)
        self.assertEqual(len(d['inputs']['score_sha256s']), 3)
        self.assertEqual({h['hypothesis_id']: h['posterior'] for h in d['hypotheses']},
                         {h['hypothesis_id']: h['posterior'] for h in base['hypotheses']})
        self.assertEqual(d['confidence'], base['confidence'])
        self.assertEqual([h['status'] for h in d['hypotheses']], [h['status'] for h in base['hypotheses']])
        self.assertEqual(d['outcome'], base['outcome'])
        src = {e['evidence_id']: e['source_sha256'] for e in d['evidence'] if e['kind'] == 'MODEL_SCORE'}
        by_sha = {v: k for k, v in src.items()}
        for h in d['hypotheses']:
            cited = set(h['supporting_evidence_ids'] + h['contradicting_evidence_ids']) & set(src)
            self.assertNotIn(by_sha[whole['seal']['content_sha256']], cited)        # VIEW subject: cited for nothing
            want = set()
            if h['suspected_component'] == 'svc-000':
                want = {by_sha[svc000['seal']['content_sha256']]}
                self.assertIn(want.pop(), h['supporting_evidence_ids'])
            elif h['suspected_component'] == 'svc-002':
                self.assertIn(by_sha[svc002['seal']['content_sha256']], h['contradicting_evidence_ids'])
            else:
                self.assertEqual(cited, set(), h['hypothesis_id'])                # never another component
            if h['suspected_component'] != 'svc-002':
                self.assertNotIn(by_sha[svc002['seal']['content_sha256']], cited)
            if h['suspected_component'] != 'svc-000':
                self.assertNotIn(by_sha[svc000['seal']['content_sha256']], cited)
        self.assertTrue(any(h['suspected_component'] == 'svc-000' for h in d['hypotheses']))
        self.assertTrue(any(h['suspected_component'] == 'svc-002' for h in d['hypotheses']))

    def test_telemetry_plan_independent_of_admission(self):
        """The score gate is consulted once whenever records are offered: admitting or refusing them does not change
        which telemetry queries run, so telemetry evidence, posteriors and outcome are identical."""
        view = synth_view('db')
        ok = bind(example('score.not-scoreable.json'), view, episode_ref=EP)
        a = self._decide(view, [ok])
        b = self._decide(view, [example('score.not-scoreable.json')])
        strip = lambda d: [x for x in norm(d)['evidence'] if x[0] != 'MODEL_SCORE']
        self.assertEqual(strip(a[0]), strip(b[0]))
        self.assertEqual([(q['kind'], q['query_id']) for r in a[1]['rounds'] for q in r['queries']],
                         [(q['kind'], q['query_id']) for r in b[1]['rounds'] for q in r['queries']])
        na, nb = norm(a[0]), norm(b[0])
        self.assertEqual((na['outcome'], na['confidence'], [h[:4] for h in na['hyps']]),
                         (nb['outcome'], nb['confidence'], [h[:4] for h in nb['hyps']]))


class TestEvidencePointers(unittest.TestCase):
    """Every cited view item is one specific item observed at or before the decision's data_cutoff (an evaluator requirement)."""
    TIME = {'metrics': 'at', 'traces': 'end', 'logs': 'at', 'events': 'at', 'pods': 'observed_at',
            'deployments': 'observed_at'}

    def _check(self, view, d):
        cut = ts(d['data_cutoff'])
        for e in d['evidence']:
            if e['kind'] == 'MODEL_SCORE':
                continue
            self.assertEqual(e['source_sha256'], view.sha)
            parts = e['json_pointer'].strip('/').split('/')
            item = view.raw
            for x in parts:
                item = item[int(x)] if isinstance(item, list) else item[x]
            if parts[0] == 'metrics':
                self.assertEqual(len(parts), 4, e)                         # /metrics/N/samples/K
                self.assertEqual(parts[2], 'samples')
                self.assertLessEqual(ts(item['at']), cut + 1e-6, e)
                later = [x for x in view.raw['metrics'][int(parts[1])]['samples'] if ts(x['at']) <= cut + 1e-6]
                self.assertTrue(e['summary'] and later)
            elif parts[0] in ('traces', 'logs') or (parts[0] == 'kubernetes' and len(parts) == 3):
                key = self.TIME[parts[-2]]
                self.assertLessEqual(ts(item[key]), cut + 1e-6, e)
            else:     # a whole list is allowed only when nothing in it was observed by the cutoff
                self.assertEqual(e['json_pointer'], '/kubernetes/events', e)
                self.assertFalse([x for x in item if ts(x['at']) <= cut + 1e-6])

    def test_pointers_are_specific_and_not_after_the_cutoff(self):
        for view in [synth_view(s) for s in ('db', 'deploy', 'crash')] + [load_view(FIXTURES[0])[0]]:
            seq, ds, trs, probs, out = run_investigate(view)
            shutil.rmtree(out)
            self.assertEqual(probs, [])
            for d in ds:
                self._check(view, d)

    def test_action_targets_canonical_and_stable(self):
        for sc in ('db', 'deploy', 'crash'):
            seq, ds, trs, probs, out = run_investigate(synth_view(sc))
            shutil.rmtree(out)
            for d in ds:
                for a in d['candidate_actions']:
                    self.assertRegex(a['target'], r'^(deployment/svc-\d+|workload/[A-Za-z0-9._-]+|dependency/postgres)$')
                    self.assertEqual(a['idempotency_key'],
                                     contracts.action_key(seq['incident_id'], a['kind'], a['target']))


class TestCli(unittest.TestCase):
    def test_cli_investigate_on_fixture(self):
        f = FIXTURES[0]
        with open(f, 'rb') as fh:
            sha = sha256_bytes(fh.read())
        with tempfile.TemporaryDirectory() as tmp:
            out = os.path.join(tmp, 'inv')
            args = [sys.executable, '-I', '-B', os.path.join(APP, 'brain.py'), 'investigate', '--brainview', f,
                    '--sha256', sha, '--episode-ref', 'ep-fixture', '--scores', EXAMPLES, '--out', out,
                    '--source-sha', '1' * 40]
            p = subprocess.run(args, capture_output=True, text=True, timeout=300)
            self.assertEqual(p.returncode, 0, p.stderr + p.stdout)
            res = json.loads(p.stdout)
            self.assertTrue(res['valid'], res)
            with open(os.path.join(out, 'sequence.json')) as fh:
                seq = json.load(fh)
            for x in seq['decisions']:
                d = os.path.join(out, 'd%03d' % x['index'])
                chk = subprocess.run([sys.executable, '-I', os.path.join(REPO, 'contracts', 'odys_contracts.py'),
                                      'check', os.path.join(d, 'decision.json'), os.path.join(d, 'trace.json')],
                                     capture_output=True, text=True, timeout=60)
                self.assertEqual(chk.stdout.strip(), 'VALID', chk.stdout)
                with open(os.path.join(d, 'decision.json')) as fh:
                    dec = json.load(fh)
                self.assertEqual(sorted(r['reason'] for r in dec['inputs']['rejected_scores']), ['UNBOUND', 'UNBOUND'])
            p2 = subprocess.run(args, capture_output=True, text=True, timeout=300)
            self.assertEqual(p2.returncode, 3)
            bad = subprocess.run(args[:7] + ['--index', 'x', '--sha256', sha] + args[9:], capture_output=True,
                                 text=True, timeout=60)
            self.assertNotEqual(bad.returncode, 0)


def live_series(scenario, buckets, drop_events=False):
    """[(View, raw bytes)] of the growing live-lane views [t0, t0 + 15 s x k] of a SYNTHETIC scenario."""
    raw = synth.build(scenario)
    if drop_events:
        raw['kubernetes']['events'] = []
    out = []
    for k in buckets:
        b = synth.dumps(synth.live_view(raw, synth.bucket_at(k)))
        out.append((View(json.loads(b), sha256_bytes(b)), b))
    return out


def run_live(views, episode=EP, mode='SHADOW'):
    """Every live view through seqmod.live_step in order, as the live loop's Brain step does: [(decision, trace)]."""
    state, prev, got = seqmod.new_live_state(episode, mode, 'LIVE'), None, []
    for v, _ in views:
        d, t, side, state = seqmod.live_step(v, {}, state, prev, decide)
        got.append((d, t, side, dict(state), v))
        prev = d if d['incident']['incident_id'] == state['incident_id'] else prev
    return got


class TestLiveSequence(unittest.TestCase):
    """The live loop runs the Brain on growing live views [t0, now], one sealed view per cadence. The incident is keyed on
    the episode, not on a view: every decision of the episode names ONE incident_id, so the action identity (idempotency
    key) and the approval's decision hash stay the same across views; each decision is new (its own view and cutoff)."""

    def test_one_incident_per_episode_across_growing_views(self):
        got = run_live(live_series('deploy', range(19, 27), drop_events=True))
        inc = seqmod.live_incident_id(EP, 'SHADOW', 'LIVE')
        before = [d for d, _, _, st, _ in got if st['incident_id'] is None]
        during = [(d, t) for d, t, _, st, _ in got if st['incident_id'] is not None]
        self.assertTrue(before and len(during) >= 4, [d['outcome']['kind'] for d, _, _, _, _ in got])
        for d in before:
            self.assertTrue(d['incident']['incident_id'].startswith('noinc-'))
            self.assertNotIn('sequence', d)
        self.assertEqual({d['incident']['incident_id'] for d, _ in during}, {inc})
        self.assertEqual(len({d['decision_id'] for d, _ in during}), len(during))
        self.assertEqual(len({d['incident']['opened_at'] for d, _ in during}), 1)
        self.assertEqual([d['sequence']['index'] for d, _ in during], list(range(len(during))))
        self.assertEqual(during[0][0]['sequence']['trigger'], 'DETECTION')
        for (p, _), (d, _) in zip(during, during[1:]):
            self.assertEqual(d['sequence']['previous_decision_sha256'], p['seal']['content_sha256'])
            self.assertEqual(d['sequence']['trigger'], 'SCHEDULED_REASSESSMENT')
            self.assertGreater(ts(d['data_cutoff']), ts(p['data_cutoff']))
        for d, t in during:
            self.assertEqual(contracts.problems(d) + contracts.problems(t) + contracts.decision_trace_problems(d, t), [])
            self.assertFalse(d['sequence']['final'])
        keys = {a['idempotency_key'] for d, _ in during for a in d['candidate_actions'] if a['status'] == 'SELECTED'}
        kinds = {a['kind'] for d, _ in during for a in d['candidate_actions'] if a['status'] == 'SELECTED'}
        self.assertEqual((len(keys), kinds), (1, {'restart'}))
        # every decision names its own live view; a reassessment decides at the view's end
        for d, _, _, st, v in got:
            self.assertEqual(d['inputs']['brainview_sha256'], v.sha)
            if st['incident_id'] is not None and d['sequence']['index'] > 0:
                self.assertEqual(ts(d['data_cutoff']), v.t_end)

    def test_the_incident_is_keyed_on_the_episode(self):
        a, b = seqmod.live_incident_id('ep-a', 'SHADOW', 'LIVE'), seqmod.live_incident_id('ep-b', 'SHADOW', 'LIVE')
        self.assertNotEqual(a, b)
        self.assertRegex(a, r'^inc-[0-9a-f]{24}$')
        self.assertEqual(a, seqmod.live_incident_id('ep-a', 'SHADOW', 'LIVE'))

    def test_no_incident_on_a_healthy_world_and_detection_never_reevaluated(self):
        got = run_live(live_series('healthy', range(18, 22)))
        self.assertTrue(all(st['incident_id'] is None for _, _, _, st, _ in got))
        self.assertTrue(all(d['outcome']['kind'] in ('NO_ACTION_NEEDED', 'INSUFFICIENT_EVIDENCE') for d, _, _, _, _ in got))
        until = [st['evaluated_until'] for _, _, _, st, _ in got]
        self.assertEqual(until, sorted(until))
        self.assertEqual(until[-1], synth.bucket_at(21))

    def test_a_view_that_does_not_advance_the_cutoff_gives_no_decision(self):
        views = live_series('deploy', (24, 24), drop_events=True)
        state = seqmod.new_live_state(EP, 'SHADOW', 'LIVE')
        d, t, side, state = seqmod.live_step(views[0][0], {}, state, None, decide)     # decision 0 at the detection instant
        self.assertIsNotNone(state['incident_id'])
        d, t, side, state = seqmod.live_step(views[0][0], {}, state, d, decide)        # reassessed at the view's end
        self.assertEqual(ts(d['data_cutoff']), views[0][0].t_end)
        self.assertIsNone(seqmod.live_step(views[1][0], {}, state, d, decide))

    def test_the_previous_decision_must_be_the_one_the_state_names(self):
        views = live_series('deploy', (23, 24), drop_events=True)
        state = seqmod.new_live_state(EP, 'SHADOW', 'LIVE')
        d, t, side, state = seqmod.live_step(views[0][0], {}, state, None, decide)
        with self.assertRaises(Refused):
            seqmod.live_step(views[1][0], {}, state, None, decide)
        forged = dict(d, decision_id='dec-forged')
        with self.assertRaises(Refused):
            seqmod.live_step(views[1][0], {}, state, forged, decide)


if __name__ == '__main__':
    unittest.main()
