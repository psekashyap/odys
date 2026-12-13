"""Fused confidence, the model-health, telemetry-health and rollout gates, deploy risk and the explanation bundle.

    python3 -I -B apps/odys-brain/tests/test_explain.py
"""
import copy
import json
import os
import re
import sys
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(TESTS)
REPO = os.path.dirname(os.path.dirname(APP))
for p in (APP, TESTS):
    if p not in sys.path:
        sys.path.insert(0, p)

import synth  # noqa: E402
from odys_brain import authority, explain  # noqa: E402
from odys_brain.common import contracts, sha256_bytes, ts  # noqa: E402
from odys_brain.decide import decide, precheck  # noqa: E402
from odys_brain.view import View  # noqa: E402

EXAMPLES = os.path.join(REPO, 'contracts', 'examples')
IMG_A, IMG_B = 'img-00000000000000aa', 'img-00000000000000bb'


def _json(name):
    with open(os.path.join(EXAMPLES, name)) as fh:
        return json.load(fh)


def view_of(raw):
    b = synth.dumps(raw)
    return View(json.loads(b), sha256_bytes(b))


def rollout_event_at(raw):
    return next(e['at'] for e in raw['kubernetes']['events'] if e['reason'] == 'ScalingReplicaSet')


def score(view, stream, verdict, service='svc-002', status='SCORED'):
    """A bound SYNTHETIC score record of `stream` for `service` with a fitted threshold (or NOT_SCOREABLE)."""
    r = {k: v for k, v in copy.deepcopy(_json('score.scored-synthetic.json')).items() if k not in ('seal', 'parity_evidence')}
    r['score_id'] = 'sc-test-%s-%s' % (stream.lower(), service)
    r['stream'] = dict(r['stream'], stream_id=stream, kind='RULES', frozen_candidate_id='SYNTHETIC-TEST')
    r['threshold'] = {'defined': True, 'source': 'synthetic test threshold', 'value': 0.3}
    if status == 'SCORED':
        r['score'] = 0.42 if verdict == 'ANOMALOUS' else 0.1
        r['verdict'] = verdict
    else:
        r.update(status='NOT_SCOREABLE', score=None, verdict=None,
                 contributions={'supported': False, 'method': None, 'values': []},
                 not_scoreable=_json('score.not-scoreable.json')['not_scoreable'])
    r['binding'] = {'brainview_sha256': view.sha, 'episode_ref': 'brainview-%s' % view.sha[:16],
                    'subject': {'kind': 'SERVICE', 'id': service},
                    'window': {'from': synth.iso(view.t0 + 420), 'to': synth.iso(view.t0 + 435)},
                    'observed_through': synth.iso(view.t0 + 435)}
    rec = contracts.seal(r)
    assert contracts.problems(rec) == [], contracts.problems(rec)
    return rec


def levels(**by_stream):
    """An in-memory authority: {stream: level} for the test score records' model version SYNTHETIC-TEST."""
    return authority.Authority({k: ('SYNTHETIC-TEST', v) for k, v in by_stream.items()}, 'f' * 64, '<test>')


def run(view, scores=(), at='+450', auth=None):
    d, t, _ = decide(view, {}, at=at, data_state='SYNTHETIC', scores=scores, authority=auth or levels())
    assert contracts.problems(d) == [] and contracts.decision_trace_problems(d, t) == [], contracts.problems(d)
    return d


def leading_service(d):
    h = next(h for h in d['hypotheses'] if h['status'] == 'LEADING')
    return h['suspected_component'].split('/')[0]


def gate(d, name):
    return next(g for g in d['explanation']['bundle']['gates'] if g['gate'] == name)


def leader_posterior(d):
    return next(h['posterior'] for h in d['hypotheses'] if h['status'] == 'LEADING')


def selected(d):
    return [a for a in d['candidate_actions'] if a['status'] == 'SELECTED']


class TestFusedConfidence(unittest.TestCase):
    def setUp(self):
        self.view = view_of(synth.build('deploy'))
        self.base = run(self.view)

    def test_without_scores_the_confidence_is_the_evidence_and_says_why(self):
        c = self.base['explanation']['bundle']['confidence']
        self.assertEqual((c['basis'], c['model_part'], c['model_weight']), ('EVIDENCE_ONLY', None, 0.0))
        self.assertEqual(c['value'], self.base['confidence']['value'])
        self.assertEqual(c['value'], leader_posterior(self.base))
        self.assertIn('no M1/M3/M4 score record', c['evidence_only_reason'])
        self.assertEqual(c['contributions'][0]['source'], 'EVIDENCE')
        self.assertEqual(c['rule'], explain.CONFIDENCE_RULE)

    def test_every_model_abstaining_leaves_evidence_only(self):
        d = run(self.view, [score(self.view, s, None, status='NOT_SCOREABLE') for s in ('M1', 'M3')])
        b = d['explanation']['bundle']
        self.assertEqual(b['confidence']['basis'], 'EVIDENCE_ONLY')
        self.assertIn('every model abstained', b['confidence']['evidence_only_reason'])
        self.assertEqual((b['model_health']['status'], b['model_health']['abstaining']), ('NO_MODEL_EVIDENCE', 2))
        self.assertEqual(gate(d, 'MODEL_HEALTH')['result'], 'NOT_APPLICABLE')
        self.assertEqual(d['confidence']['value'], self.base['confidence']['value'])

    def test_advise_models_are_fused(self):
        d = run(self.view, [score(self.view, 'M1', 'ANOMALOUS'), score(self.view, 'M3', 'ANOMALOUS')],
                auth=levels(M1='ADVISE', M3='ADVISE'))
        c = d['explanation']['bundle']['confidence']
        p = leader_posterior(d)
        self.assertEqual(p, leader_posterior(self.base))          # scores never move a posterior
        self.assertEqual(c['basis'], 'EVIDENCE_AND_MODELS')
        self.assertEqual(c['model_part'], 1.0)
        self.assertAlmostEqual(d['confidence']['value'], 0.7 * p + 0.3, places=6)
        counted = [x for x in c['contributions'] if x['source'] != 'EVIDENCE']
        self.assertEqual(sorted((x['source'], x['counted'], x['weight'], x['level']) for x in counted),
                         [('M1', True, 0.15, 'ADVISE'), ('M3', True, 0.15, 'ADVISE')])
        self.assertTrue(all(x['score_sha256'] in d['inputs']['score_sha256s'] for x in counted))
        self.assertEqual(gate(d, 'MODEL_HEALTH')['result'], 'PASS')
        self.assertEqual(d['confidence']['evidence_grade'], self.base['confidence']['evidence_grade'])
        self.assertEqual(d['outcome']['kind'], 'RECOMMEND')

    def test_one_advise_model_counts_alone(self):
        """No two-model rule: one healthy ADVISE model raises the confidence on its own."""
        d = run(self.view, [score(self.view, 'M4', 'ANOMALOUS')], auth=levels(M4='ADVISE'))
        b = d['explanation']['bundle']
        self.assertEqual((b['model_health']['status'], b['model_health']['counted'], b['confidence']['basis']),
                         ('CORROBORATES', 1, 'EVIDENCE_AND_MODELS'))
        self.assertAlmostEqual(d['confidence']['value'], 0.7 * leader_posterior(d) + 0.3, places=6)
        self.assertEqual(gate(d, 'MODEL_HEALTH')['result'], 'PASS')

    def test_a_shadow_model_is_recorded_only(self):
        """A model version the authority file does not name is SHADOW: shown, never counted."""
        d = run(self.view, [score(self.view, 'M4', 'ANOMALOUS'), score(self.view, 'M1', 'NOT_ANOMALOUS')])
        b = d['explanation']['bundle']
        self.assertEqual((b['model_health']['status'], b['model_health']['counted'], b['confidence']['basis']),
                         ('ADVISORY', 0, 'EVIDENCE_ONLY'))
        self.assertIn('shadow', b['confidence']['evidence_only_reason'])
        self.assertEqual(gate(d, 'MODEL_HEALTH')['result'], 'ADVISORY')
        self.assertEqual(d['confidence']['value'], self.base['confidence']['value'])
        rows = [x for x in b['confidence']['contributions'] if x['source'] != 'EVIDENCE']
        self.assertEqual(sorted((x['source'], x['level'], x['counted']) for x in rows),
                         [('M1', 'SHADOW', False), ('M4', 'SHADOW', False)])
        self.assertEqual(d['outcome']['kind'], self.base['outcome']['kind'])
        self.assertEqual(b['authority']['streams'], [{'stream': 'M1', 'model_version': 'SYNTHETIC-TEST', 'level': 'SHADOW'},
                                                     {'stream': 'M4', 'model_version': 'SYNTHETIC-TEST', 'level': 'SHADOW'}])

    def test_a_new_model_version_is_shadow(self):
        """The file names another version of M4: this record's version is new, hence SHADOW."""
        other = authority.Authority({'M4': ('M4-OLDER', 'ACT_LOW')}, 'e' * 64, '<test>')
        d = run(self.view, [score(self.view, 'M4', 'ANOMALOUS')], auth=other)
        b = d['explanation']['bundle']
        self.assertEqual(b['authority'], {'file_sha256': 'e' * 64, 'streams': [
            {'stream': 'M4', 'model_version': 'SYNTHETIC-TEST', 'level': 'SHADOW'}]})
        self.assertEqual(b['confidence']['basis'], 'EVIDENCE_ONLY')

    def test_only_m1_m3_m4_contribute_and_other_subjects_do_not_count(self):
        d = run(self.view, [score(self.view, 'M2', 'ANOMALOUS'), score(self.view, 'M1', 'ANOMALOUS', service='svc-001'),
                            score(self.view, 'M3', 'ANOMALOUS', service='svc-001')], auth=levels(M1='ADVISE', M3='ADVISE'))
        c = d['explanation']['bundle']['confidence']
        self.assertEqual(sorted(x['source'] for x in c['contributions']), ['EVIDENCE', 'M1', 'M3'])
        self.assertEqual(c['basis'], 'EVIDENCE_ONLY')
        self.assertTrue(all('not the leading service' in x['reason'] for x in c['contributions'][1:]))

    def test_advise_models_contradicting_the_leader_are_advisory_for_a_rule_evidenced_remediation(self):
        """Owner decision 2026-12-07 (live smoke F03): MODEL_HEALTH FAIL is recorded and lowers the confidence, but never
        vetoes a remediation on rule evidence; the frozen SHADOW streams never drive an action."""
        d = run(self.view, [score(self.view, 'M1', 'NOT_ANOMALOUS'), score(self.view, 'M4', 'NOT_ANOMALOUS')],
                auth=levels(M1='ADVISE', M4='ADVISE'))
        self.assertEqual(gate(d, 'MODEL_HEALTH')['result'], 'FAIL')
        self.assertEqual((d['outcome']['kind'], d['outcome']['refusal_reason']), (self.base['outcome']['kind'], None))
        self.assertLess(d['confidence']['value'], self.base['confidence']['value'])
        self.assertEqual([(a['kind'], a['target']) for a in selected(d)], [(a['kind'], a['target']) for a in selected(self.base)])
        self.assertTrue(selected(d))
        # stated, never silent: the gate's reason and a claim name the disagreeing models and the rule-evidence basis
        said = 'M1, M4 scored %s NOT_ANOMALOUS; acted on rule evidence' % leading_service(d)
        self.assertIn(said, gate(d, 'MODEL_HEALTH')['reason'])
        self.assertTrue(any(said in c['claim'] and c['evidence_ids'] for c in d['explanation']['claims']))
        self.assertNotIn('acted on rule evidence', json.dumps(self.base['explanation']), 'no disagreement, no sentence')

    def test_every_decision_records_the_authority_file_and_the_level_per_stream(self):
        d = run(self.view, [score(self.view, 'M3', 'ANOMALOUS')], auth=levels(M3='ADVISE'))
        self.assertEqual(d['explanation']['bundle']['authority'], {'file_sha256': 'f' * 64, 'streams': [
            {'stream': 'M3', 'model_version': 'SYNTHETIC-TEST', 'level': 'ADVISE'}]})
        healthy = run(view_of(synth.build('healthy')), at=None, auth=levels(M3='ADVISE'))
        self.assertEqual(healthy['explanation']['bundle']['authority']['file_sha256'], 'f' * 64)


class TestAuthorityCap(unittest.TestCase):
    """v1 caps every stream at ADVISE (contracts AUTHORITY_CAP): a file that records ACT_LOW is used as ADVISE, the bundle
    names the effective level, the contribution's reason names the recorded one, and no model is ever the action basis."""

    def setUp(self):
        self.view = view_of(synth.build('deploy'))

    def test_a_recorded_act_low_stream_is_used_at_advise(self):
        d = run(self.view, [score(self.view, 'M3', 'ANOMALOUS')], auth=levels(M3='ACT_LOW'))
        b = d['explanation']['bundle']
        self.assertEqual(b['authority']['streams'], [{'stream': 'M3', 'model_version': 'SYNTHETIC-TEST', 'level': 'ADVISE'}])
        m3 = next(x for x in b['confidence']['contributions'] if x['source'] == 'M3')
        self.assertEqual((m3['level'], m3['counted']), ('ADVISE', True))
        self.assertIn('recorded ACT_LOW, capped at ADVISE in v1', m3['reason'])
        self.assertNotEqual(b['action_basis']['basis'], 'MODEL_AUTHORITY')

    def test_a_weak_lead_never_acts_on_a_recorded_act_low_stream(self):
        """Corroborating ACT_LOW streams by the file's record: capped, they leave a WEAK low action without a basis."""
        auth = levels(M1='ACT_LOW', M3='ACT_LOW')
        scores = [score(self.view, 'M1', 'ANOMALOUS'), score(self.view, 'M3', 'ANOMALOUS')]
        ma = explain.model_assessment(scores, explain_evidence(scores), 'svc-002', auth)
        self.assertEqual(ma['status'], 'CORROBORATES')
        self.assertEqual({r['level'] for r in ma['rows']}, {'ADVISE'})
        self.assertIsNone(explain.action_basis('WEAK', {'kind': 'restart', 'target': 'deployment/svc-002'}, ma))
        self.assertEqual((auth.level('M1', 'SYNTHETIC-TEST'), auth.recorded_level('M1', 'SYNTHETIC-TEST')), ('ADVISE', 'ACT_LOW'))


def explain_evidence(scores):
    """The MODEL_SCORE evidence items model_assessment maps score records to (one per record)."""
    class _Ev:
        items = [{'kind': 'MODEL_SCORE', 'source_sha256': s['seal']['content_sha256'], 'evidence_id': 'ev-%d' % i}
                 for i, s in enumerate(scores)]
    return _Ev()


class TestActionBasis(unittest.TestCase):
    """An automatic LOW action needs rule evidence or a healthy ACT_LOW stream; a model never triggers HIGH."""

    def setUp(self):
        self.view = view_of(synth.build('deploy'))

    def test_rule_evidence_is_the_basis_of_a_moderate_or_strong_decision(self):
        d = run(self.view)
        self.assertIn(d['confidence']['evidence_grade'], ('STRONG', 'MODERATE'))
        self.assertEqual(d['explanation']['bundle']['action_basis']['basis'], 'RULE_EVIDENCE')

    def test_basis_for_weak_evidence(self):
        ma = {'status': 'CORROBORATES', 'healthy': [({'source': 'M1', 'level': 'ACT_LOW', 'verdict': 'ANOMALOUS',
                                                       'counted': True}, None, None)]}
        restart = {'kind': 'restart', 'target': 'deployment/svc-002'}
        rollback = {'kind': 'rollback', 'target': 'deployment/svc-002'}
        self.assertEqual(explain.action_basis('WEAK', restart, ma)['basis'], 'MODEL_AUTHORITY')
        self.assertEqual(explain.action_basis('WEAK', restart, ma)['stream_ids'], ['M1'])
        # models never trigger or justify a HIGH action
        self.assertIsNone(explain.action_basis('WEAK', rollback, ma))
        self.assertEqual(explain.action_basis('MODERATE', rollback, ma)['basis'], 'RULE_EVIDENCE')
        # ADVISE never acts alone; a contradiction or no ACT_LOW stream leaves no basis
        advise = {'status': 'CORROBORATES', 'healthy': [({'source': 'M1', 'level': 'ADVISE', 'verdict': 'ANOMALOUS',
                                                           'counted': True}, None, None)]}
        self.assertIsNone(explain.action_basis('WEAK', restart, advise))
        self.assertIsNone(explain.action_basis('WEAK', restart, dict(ma, status='ADVISORY')))
        self.assertIsNone(explain.action_basis('INSUFFICIENT', restart, ma))
        self.assertEqual(explain.action_basis('WEAK', None, ma), explain.NO_BASIS)
        self.assertEqual(explain.action_basis('WEAK', {'kind': 'escalate', 'target': 'oncall'}, ma), explain.NO_BASIS)

    def test_precheck_admits_a_weak_low_action_only_on_model_authority(self):
        a = {'kind': 'restart', 'target': 'deployment/svc-002', 'blast_radius': {'services': 1, 'pods': 1},
             'reversible': True}
        self.assertEqual(precheck(a, 'SHADOW', 'WEAK', True)[0], 'REFUSED')
        self.assertEqual(precheck(a, 'SHADOW', 'WEAK', True, basis='MODEL_AUTHORITY')[0], 'ALLOWED')
        rb = dict(a, kind='rollback')
        self.assertEqual(precheck(rb, 'SHADOW', 'WEAK', True, basis='MODEL_AUTHORITY')[0], 'REFUSED')


class TestTelemetryGate(unittest.TestCase):
    def freshness_view(self, stale_last):
        raw = synth.build('deploy')
        cut = ts(raw['window']['start']) + 450
        inst = sorted({s['at'] for m in raw['metrics'] if m.get('service') == 'svc-002' for s in m['samples']})
        for svc in ('svc-000', 'svc-001', 'svc-002'):
            smp, prev = [], None
            for a in inst:
                v = ts(a)
                if svc == 'svc-002' and stale_last and v <= cut and v > cut - 15:
                    v = prev         # the scrape time stops advancing: STALE
                smp.append({'at': a, 'value': v})
                prev = v
            raw['metrics'].append({'name': 'scrape_timestamp_seconds', 'service': svc, 'samples': smp})
        return view_of(raw)

    def test_fresh_telemetry_passes(self):
        d = run(self.freshness_view(False))
        self.assertEqual(gate(d, 'TELEMETRY_HEALTH')['result'], 'PASS')
        self.assertEqual(d['outcome']['kind'], 'RECOMMEND')

    def test_degraded_telemetry_is_not_actionable_and_says_why(self):
        d = run(self.freshness_view(True))
        g = gate(d, 'TELEMETRY_HEALTH')
        self.assertEqual(g['result'], 'FAIL')
        self.assertTrue(g['reason'].startswith('DEGRADED'), g['reason'])
        self.assertTrue(g['evidence_ids'])
        self.assertEqual(d['outcome']['kind'], 'REFUSE')
        self.assertIn('telemetry-health gate failed', d['outcome']['refusal_reason'])
        self.assertEqual(d['policy']['result'], 'REFUSED')

    def test_a_freshness_record_that_ends_before_the_cutoff_fails(self):
        view = self.freshness_view(False)
        cut = view.t0 + 450
        for m in view.raw['metrics']:
            if m['name'] == 'scrape_timestamp_seconds' and m['service'] == 'svc-002':
                m['samples'] = [s for s in m['samples'] if ts(s['at']) <= cut - 200]
        view = view_of(view.raw)
        self.assertEqual(view.freshness('svc-002', cut), 'UNKNOWN')
        d = run(view)
        g = gate(d, 'TELEMETRY_HEALTH')
        self.assertEqual(g['result'], 'FAIL', g['reason'])
        self.assertTrue(g['reason'].startswith('DEGRADED'), g['reason'])
        self.assertEqual(d['outcome']['kind'], 'REFUSE')

    def test_stale_and_missing_telemetry(self):
        view = view_of(synth.build('deploy'))
        g = explain.telemetry_gate(view, view.t_end + 120, 'svc-002', (), _Ev(view.sha))
        self.assertEqual(g['result'], 'FAIL')
        self.assertTrue(g['reason'].startswith('STALE'))
        g = explain.telemetry_gate(view, view.t_end, 'svc-404', (), _Ev(view.sha))
        self.assertTrue(g['reason'].startswith('MISSING'))
        self.assertEqual(explain.telemetry_gate(view, view.t_end, None, (), _Ev(view.sha))['result'], 'NOT_APPLICABLE')

    def test_escalation_is_never_blocked_by_a_gate(self):
        fail = [{'gate': 'TELEMETRY_HEALTH', 'result': 'FAIL', 'reason': 'STALE: x', 'evidence_ids': []}]
        esc = {'kind': 'escalate', 'target': 'workload/x', 'blast_radius': {'services': 0, 'pods': 0}, 'reversible': True}
        self.assertEqual(precheck(esc, 'OBSERVE', 'MODERATE', True, fail)[0], 'ALLOWED')
        rst = {'kind': 'restart', 'target': 'deployment/svc-001', 'blast_radius': {'services': 1, 'pods': 1}, 'reversible': True}
        res, why = precheck(rst, 'OBSERVE', 'STRONG', True, fail)
        self.assertEqual(res, 'REFUSED')
        self.assertIn('the telemetry-health gate failed: STALE: x', why)


class _Ev:
    def __init__(self, sha):
        self.view_sha, self.items = sha, []

    def add(self, kind, ptr, summary, source=None):
        self.items.append({'evidence_id': 'ev-%03d' % (len(self.items) + 1), 'kind': kind, 'json_pointer': ptr,
                           'summary': summary, 'source_sha256': source or self.view_sha})
        return self.items[-1]['evidence_id']


class TestDeployRisk(unittest.TestCase):
    def with_rollouts(self, rollouts):
        raw = synth.build('deploy')
        raw['kubernetes']['rollouts'] = rollouts
        return raw

    def test_a_new_image_right_before_onset_is_high_risk_and_passes_the_rollout_gate(self):
        raw = synth.build('deploy')
        at = rollout_event_at(raw)
        raw['kubernetes']['rollouts'] = [{'workload': 'svc-002', 'revision': 2, 'image_id': IMG_A, 'start': at,
                                          'end': synth.iso(ts(at) + 10)}]
        d = run(view_of(raw))
        r = d['explanation']['bundle']['deploy_risk']
        self.assertEqual((r['level'], r['basis'], r['image_change'], r['image_id'], r['revision']),
                         ('HIGH', 'ROLLOUTS', 'NEW_IMAGE', IMG_A, 2))
        self.assertGreaterEqual(r['seconds_before_onset'], -explain.BUCKET_S)   # within one bucket of the detected onset
        ev = {e['evidence_id']: e for e in d['evidence']}
        self.assertEqual(ev[r['evidence_ids'][0]]['json_pointer'], '/kubernetes/rollouts/0')
        self.assertEqual(gate(d, 'ROLLOUT')['result'], 'PASS')
        self.assertEqual([a['kind'] for a in selected(d)], ['rollback'])

    def test_events_without_a_rollout_list_are_medium_risk(self):
        d = run(view_of(synth.build('deploy')))
        r = d['explanation']['bundle']['deploy_risk']
        self.assertEqual((r['level'], r['basis'], r['image_change'], r['image_id']), ('MEDIUM', 'EVENTS', 'UNIDENTIFIED', None))

    def test_a_rollback_without_rollout_evidence_is_downgraded_to_an_escalation(self):
        d = run(view_of(self.with_rollouts([])))       # the view lists rollouts and holds none for svc-002
        r = d['explanation']['bundle']['deploy_risk']
        self.assertEqual((r['level'], r['basis']), ('NONE', 'ROLLOUTS'))
        g = gate(d, 'ROLLOUT')
        self.assertEqual(g['result'], 'FAIL')
        self.assertIn('needs rollout evidence', g['reason'])
        self.assertEqual([a['kind'] for a in selected(d)], ['escalate'])
        rb = next(a for a in d['candidate_actions'] if a['kind'] == 'rollback')
        self.assertEqual(rb['status'], 'REJECTED')
        self.assertTrue(rb['rejection_reason'].startswith('rollout gate:'))
        self.assertEqual(d['explanation']['bundle']['expected_effect']['kind'], 'escalate')

    def test_restoring_an_earlier_image_is_low_risk(self):
        raw = synth.build('deploy')
        at = ts(rollout_event_at(raw))
        raw['kubernetes']['rollouts'] = [
            {'workload': 'svc-002', 'revision': 2, 'image_id': IMG_A, 'start': synth.iso(ts(raw['window']['start']) + 1)},
            {'workload': 'svc-002', 'revision': 3, 'image_id': IMG_B, 'start': synth.iso(ts(raw['window']['start']) + 2)},
            {'workload': 'svc-002', 'revision': 4, 'image_id': IMG_A, 'start': synth.iso(at)}]
        d = run(view_of(raw))
        r = d['explanation']['bundle']['deploy_risk']
        self.assertEqual((r['image_change'], r['revision']), ('EARLIER_IMAGE', 4))
        self.assertEqual(r['level'], 'LOW')
        self.assertEqual(gate(d, 'ROLLOUT')['result'], 'FAIL')

    def test_a_rollout_after_the_cutoff_is_invisible(self):
        raw = synth.build('deploy')
        start = ts(raw['window']['start'])
        raw['kubernetes']['rollouts'] = [{'workload': 'svc-002', 'revision': 2, 'image_id': IMG_A,
                                          'start': synth.iso(start + 100), 'end': synth.iso(start + 500)},
                                         {'workload': 'svc-002', 'revision': 3, 'image_id': IMG_B,
                                          'start': synth.iso(start + 460)}]
        view = view_of(raw)
        cut = view.prefix(start + 450).raw['kubernetes']['rollouts']
        self.assertNotIn('end', cut[0])                  # still rolling out at the cutoff
        self.assertIsNone(cut[1])
        self.assertEqual([r['revision'] for _, _, r in view.prefix(start + 450).rollouts_until(start + 450)], [2])

    def test_only_opaque_image_ids_reach_the_decision(self):
        raw = synth.build('deploy')
        raw['kubernetes']['rollouts'] = [{'workload': 'svc-002', 'revision': 2, 'image_id': IMG_A,
                                          'start': rollout_event_at(raw)}]
        text = json.dumps(run(view_of(raw)))
        self.assertEqual(set(re.findall(r'img-[0-9a-f]+', text)), {IMG_A})
        self.assertNotRegex(text, r'sha256:|@sha|"image"')


class TestBundle(unittest.TestCase):
    def test_every_decision_carries_a_complete_bundle(self):
        for sc, at in (('deploy', '+450'), ('db', '+450'), ('crash', '+450'), ('healthy', None)):
            d = run(view_of(synth.build(sc)), at=at)
            b = d['explanation']['bundle']
            self.assertEqual([g['gate'] for g in b['gates']], ['MODEL_HEALTH', 'TELEMETRY_HEALTH', 'ROLLOUT'], sc)
            self.assertEqual(b['evidence_window']['to'], d['data_cutoff'], sc)
            self.assertEqual(b['evaluation_window']['from'], d['data_cutoff'], sc)
            sel = selected(d)
            self.assertEqual(b['expected_effect']['action_id'], sel[0]['action_id'] if sel else None, sc)
            acting = [a for a in sel if a['kind'] != 'escalate']
            self.assertEqual(b['action_basis']['basis'], 'RULE_EVIDENCE' if acting else 'NONE', sc)
        d = run(view_of(synth.build('deploy')))
        top = d['explanation']['bundle']['top_signals']
        self.assertTrue(top and all(s['source'] == 'TELEMETRY' and s['weight'] > 1 for s in top))
        self.assertIn('HTTP 5xx ratio svc-002', d['explanation']['bundle']['expected_effect']['signals'])

    def test_counted_models_appear_in_the_top_signals_with_their_features(self):
        view = view_of(synth.build('deploy'))
        d = run(view, [score(view, 'M1', 'ANOMALOUS'), score(view, 'M3', 'ANOMALOUS')], auth=levels(M1='ADVISE', M3='ADVISE'))
        models = [s for s in d['explanation']['bundle']['top_signals'] if s['source'] == 'MODEL']
        self.assertEqual(sorted(s['stream_id'] for s in models), ['M1', 'M3'])
        self.assertEqual(models[0]['features'], [{'feature': 'http_latency_mean_s', 'contribution': 0.42}])


if __name__ == '__main__':
    unittest.main()
