"""Earned model authority, the evaluator side: promotion and demotion from verified campaign scorecards, on worlds the model
version never trained on, one step per evaluation, every change with its evidence.

    python3 -I -B ops/factory/v2/tests/test_model_authority.py

All ids here are FAKE. The Day 9-style training groups are repeated hex digits shaped like the group key of the Day 9
world-group split (world_bundle_sha256); the real ones are not in this repository.
"""
import hashlib
import json
import math
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common, decision_eval as de, model_authority as ma, post_seal_leakage as psl  # noqa: E402

DAY9_STYLE = ['1' * 64, '2' * 64, '3' * 64]
NEW_WORLD = 'a' * 64
V = {'M1': 'FAKE-M1-V1', 'M3': 'FAKE-M3-V1', 'M4': 'FAKE-M4-V1'}
_ABSENT = object()


def inventory(d, versions=None, **training):
    """A fake SIX-STREAM-INVENTORY.json; training M1=[...] declares training_worlds for that stream."""
    versions = dict(V, **(versions or {}))
    streams = []
    for sid in ('M1', 'M2', 'M3', 'M4', 'M5-D01', 'M5-D02'):
        raw = {'stream': sid, 'frozen_candidate_id': versions.get(sid, 'FAKE-%s|v1' % sid),
               'features_ordered': ['f0'], 'n_features': 1, 'min_window_index': 3, 'all_files': {}, 'primary_artifacts': [],
               'thresholds': None}
        tw = training.get(sid, _ABSENT)
        if tw is not _ABSENT:
            raw['training_worlds'] = tw
        streams.append(raw)
    p = os.path.join(d, 'SIX-STREAM-INVENTORY.json')
    with open(p, 'w') as fh:
        json.dump({'streams': streams}, fh)
    return p


def stream(version, tp=10, fp=0, tn=20, fn=0, delay=20.0, incidents=0, span=1200.0, invalid=0, abstained=0):
    return {'records': tp + fp + tn + fn + abstained + invalid, 'invalid': invalid, 'unjoined': 0, 'abstained': abstained,
            'confusion': {'TP': tp, 'FP': fp, 'TN': tn, 'FN': fn}, 'model_versions': [version],
            'fault_detection_delay_s': delay, 'pre_fault': {'instants': 40, 'anomalous_instants': incidents,
                                                            'false_incidents': incidents, 'span_s': span}}


def episode(run, ep, world, streams, rules_delay=30.0):
    """One evaluator-written episode: a stamped intake, evaluation and leakage record, and a scorecard bound to them."""
    w = os.path.join(run, ep, de.WORK_DIR)
    os.makedirs(w)
    intake = common.stamp({'schema': de.INTAKE_SCHEMA, 'episode_id': ep})
    ev = common.stamp({'schema': de.SEQ_EVAL_SCHEMA, 'episode_id': ep,
                       'truth': {'fault_manifestation': 'OBSERVED', 'world_bundle_sha256': world},
                       'model_streams': {'schema': de.STREAM_EVAL_SCHEMA, 'episode_id': ep, 'streams': streams}})
    lk = common.stamp({'schema': 'fake-leakage', 'episode_id': ep})
    recs = {}
    for name, fn, rec in (('intake', de.INTAKE, intake), ('evaluation', de.EVALUATION, ev), ('leakage', psl.OUT_NAME, lk)):
        sha = common.write_once(os.path.join(w, fn), rec)
        recs[name] = {'path': os.path.join(de.WORK_DIR, fn), 'content_sha256': rec['content_sha256'], 'file_sha256': sha}
    card = common.stamp({'schema': de.SCORECARD_SCHEMA, 'episode_id': ep, 'intake_sha256': intake['content_sha256'],
                         'verdict': 'PASS', 'reasons': [], 'world_bundle_sha256': world,
                         'detection': {'verdict': 'DETECTED_DURING_FAULT', 'detected': True, 'delay_s': rules_delay},
                         'timings': {'mttd_s': rules_delay}, 'records': recs})
    common.write_once(os.path.join(run, ep, de.SCORECARD), card)


def campaign(root, cid, n=30, world=NEW_WORLD, **stream_kw):
    """A campaign of n episodes on `world`; every M1/M3/M4 stream scored as stream(**stream_kw[sid] or defaults)."""
    run = os.path.join(root, cid, 'run')
    for i in range(n):
        streams = {sid: stream(V[sid], **stream_kw.get(sid, {})) for sid in ('M1', 'M3', 'M4')}
        episode(run, 'ep-%s-%03d' % (cid, i), world, streams)
    return run


def authority_file(root, log=True, **levels):
    """The state an earlier evaluation left: the levels file and (log=True) a stamped change entry naming its sha256."""
    doc = {'schema': 'odys.model-authority.v1', 'statement': 'test',
           'streams': [{'stream': s, 'model_version': v[0], 'level': v[1]} for s, v in sorted(levels.items())]}
    raw = json.dumps(doc).encode()
    with open(os.path.join(root, ma.RUNTIME_NAME), 'wb') as fh:
        fh.write(raw)
    if log:
        seed = common.stamp({'schema': ma.CHANGE_SCHEMA, 'stream': 'M1', 'model_version': V['M1'], 'changed': True,
                             'reason': 'TEST_SEED', 'evidence': {'campaigns': [], 'cited': []},
                             'authority_after_sha256': hashlib.sha256(raw).hexdigest()})
        with open(os.path.join(root, ma.CHANGES_NAME), 'a') as fh:
            fh.write(json.dumps(seed) + '\n')


def runtime(root):
    with open(os.path.join(root, ma.RUNTIME_NAME)) as fh:
        return {e['stream']: (e['model_version'], e['level']) for e in json.load(fh)['streams']}


def changes(root):
    with open(os.path.join(root, ma.CHANGES_NAME)) as fh:
        return [json.loads(x) for x in fh]


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.d = self.tmp.name
        self.root = os.path.join(self.d, 'work')
        os.makedirs(self.root)

    def tearDown(self):
        self.tmp.cleanup()

    def evaluate(self, inv, clock=None):
        return ma.evaluate(self.root, inv, now='2026-12-06T00:00:00Z')

    def last(self, sid):
        return [c for c in changes(self.root) if c['stream'] == sid][-1]


class Statistics(unittest.TestCase):
    def test_wilson_lower_bound(self):
        self.assertAlmostEqual(ma.wilson_lower(30, 30), 0.886483, places=5)     # 30/30 is not enough for 0.90
        self.assertAlmostEqual(ma.wilson_lower(40, 40), 0.912376, places=5)
        self.assertEqual(ma.wilson_lower(0, 0), 0.0)

    def test_exact_poisson_upper_bound(self):
        self.assertAlmostEqual(ma.poisson_upper(0), -math.log(0.025), places=4)  # 3.6889
        self.assertAlmostEqual(ma.poisson_upper(1), 5.5716, places=3)
        self.assertAlmostEqual(ma.poisson_upper(10), 18.390, places=2)

    def test_the_poisson_bound_does_not_underflow_for_many_incidents(self):
        """exp(-lam) underflows near 745: the bound is computed in log space (normal approximation as the cross-check)."""
        for k in (700, 1000, 2000):
            approx = k + 1.96 * math.sqrt(k) + 1.0
            self.assertGreater(ma.poisson_upper(k), k)
            self.assertAlmostEqual(ma.poisson_upper(k), approx, delta=0.01 * k, msg=k)
        self.assertGreater(ma.poisson_upper(1000) / 2100.0, 0.5, '1000 incidents in 2100 healthy hours fails 0.5 per hour')


class Promotion(Base):
    def test_promotion_refuses_when_training_worlds_are_unknown(self):
        """No declaration in the bundle: the stream keeps its level and is never promoted; the reason is in the log."""
        inv = inventory(self.d)                                    # today's bundle: no training_worlds at all
        authority_file(self.root, M1=(V['M1'], 'ADVISE'), M3=(V['M3'], 'ADVISE'), M4=(V['M4'], 'ADVISE'))
        campaign(self.root, 'c1', n=45)
        campaign(self.root, 'c2', n=45)
        self.evaluate(inv)
        self.assertEqual(runtime(self.root)['M1'], (V['M1'], 'ADVISE'))
        c = self.last('M1')
        self.assertEqual((c['changed'], c['reason']), (False, 'TRAINING_WORLDS_UNDECLARED'))
        self.assertEqual(c['training_worlds']['status'], 'MISSING')
        for bad in ([], ['nope']):                                  # empty or malformed is no declaration either
            inv2 = inventory(self.d, M1=bad)
            self.evaluate(inv2)
            self.assertEqual(self.last('M1')['reason'], 'TRAINING_WORLDS_UNDECLARED')
            self.assertEqual(runtime(self.root)['M1'], (V['M1'], 'ADVISE'))

    def test_a_new_factory_world_counts_as_unseen_and_training_worlds_are_excluded(self):
        inv = inventory(self.d, M1=DAY9_STYLE, M3=DAY9_STYLE, M4=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'ADVISE'), M3=(V['M3'], 'ADVISE'), M4=(V['M4'], 'ADVISE'))
        campaign(self.root, 'c-day9', n=60, world=DAY9_STYLE[0])      # the model's own training world: excluded
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['changed'], c['reason']), (False, 'HOLD_INSUFFICIENT_EPISODES'))
        self.assertEqual(c['metrics']['promotion']['excluded'], {'TRAINING_WORLD': 60})
        campaign(self.root, 'c-new', n=40, world=NEW_WORLD)            # a new Factory world: unseen
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['changed'], c['old_level'], c['new_level'], c['reason']), (True, 'ADVISE', 'ACT_LOW', 'PROMOTED'))
        self.assertEqual(c['metrics']['promotion']['fault_episodes'], 40)
        self.assertEqual(runtime(self.root)['M1'], (V['M1'], 'ACT_LOW'))

    def test_one_step_per_evaluation_and_each_step_needs_fresh_evidence_that_meets_every_threshold(self):
        """"Earned", the integrator's reading: each promotion step meets every threshold (>= 30 fault, >= 30 healthy, Wilson,
        Poisson, delay) on episodes that no earlier promotion of the version counted. c1 (n=40) earns ADVISE; c2 (n=5) adds
        too little for ACT_LOW, because c1's 40 are spent; c3 (n=30) with c2 meets every threshold again."""
        inv = inventory(self.d, M1=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'SHADOW'))
        campaign(self.root, 'c1', n=40)
        self.evaluate(inv)
        self.assertEqual(runtime(self.root)['M1'], (V['M1'], 'ADVISE'))         # not straight to ACT_LOW
        self.assertEqual(self.last('M1')['evidence']['campaigns'], ['c1'])
        self.evaluate(inv)
        self.assertEqual(self.last('M1')['reason'], 'HOLD_NO_NEW_EVIDENCE')
        self.assertEqual(runtime(self.root)['M1'], (V['M1'], 'ADVISE'))
        campaign(self.root, 'c2', n=5)
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['reason'], c['metrics']['promotion']['fault_episodes']), ('HOLD_INSUFFICIENT_EPISODES', 5))
        self.assertEqual(c['metrics']['promotion']['excluded'].get('CITED_BEFORE'), 40)
        self.assertEqual(runtime(self.root)['M1'], (V['M1'], 'ADVISE'))
        campaign(self.root, 'c3', n=30)
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['reason'], runtime(self.root)['M1']), ('PROMOTED', (V['M1'], 'ACT_LOW')))
        self.assertEqual(c['evidence']['campaigns'], ['c2', 'c3'])
        self.evaluate(inv)
        self.assertEqual(self.last('M1')['reason'], 'HOLD_NO_NEW_EVIDENCE')

    def test_thresholds_block_promotion(self):
        inv = inventory(self.d, M1=DAY9_STYLE, M3=DAY9_STYLE, M4=DAY9_STYLE)
        # M4 at SHADOW: at ADVISE a model slower than the rules is demoted (WORSE_SCORECARD), at SHADOW it is not promoted
        authority_file(self.root, M1=(V['M1'], 'ADVISE'), M3=(V['M3'], 'ADVISE'), M4=(V['M4'], 'SHADOW'))
        campaign(self.root, 'c1', n=40, M1={'tp': 9, 'fp': 1},              # precision 0.9 -> Wilson lower bound < 0.90
                 M3={'span': 400.0},                                        # no incident, but only 4.4 healthy hours
                 M4={'delay': 45.0})                                        # slower than the rules (30 s)
        self.evaluate(inv)
        for sid, why in (('M1', 'precision'), ('M3', 'false_incidents'), ('M4', 'detection_delay')):
            c = self.last(sid)
            self.assertEqual((c['changed'], c['reason']), (False, 'HOLD_THRESHOLDS_NOT_MET'), sid)
            self.assertIn(why, c['detail'], sid)


class Demotion(Base):
    def test_model_health_failure_demotes_to_shadow(self):
        inv = inventory(self.d, M1=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'ACT_LOW'))
        campaign(self.root, 'c1', n=3, M1={'invalid': 1})
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['old_level'], c['new_level'], c['reason']), ('ACT_LOW', 'SHADOW', 'MODEL_HEALTH'))

    def test_drift_demotes_one_step(self):
        inv = inventory(self.d)                                         # demotion needs no declaration
        authority_file(self.root, M1=(V['M1'], 'ACT_LOW'))
        campaign(self.root, 'c1', n=3, M1={'fp': 5, 'tn': 15})              # 25 % of healthy windows anomalous
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['old_level'], c['new_level'], c['reason']), ('ACT_LOW', 'ADVISE', 'DRIFT'))

    def test_a_worse_scorecard_demotes_one_step(self):
        inv = inventory(self.d)
        authority_file(self.root, M1=(V['M1'], 'ADVISE'))
        campaign(self.root, 'c1', n=40, M1={'tp': 5, 'fp': 1, 'tn': 200})   # precision too low, healthy rate small
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['old_level'], c['new_level'], c['reason']), ('ADVISE', 'SHADOW', 'WORSE_SCORECARD'))

    def test_model_health_is_judged_on_fresh_evidence_so_a_version_can_recover(self):
        inv = inventory(self.d, M1=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'ADVISE'))
        campaign(self.root, 'c1', n=1, M1={'invalid': 1})
        self.evaluate(inv)
        self.assertEqual((self.last('M1')['reason'], runtime(self.root)['M1']), ('MODEL_HEALTH', (V['M1'], 'SHADOW')))
        self.assertEqual(self.last('M1')['evidence']['campaigns'], ['c1'])
        campaign(self.root, 'c2', n=40)
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['reason'], c['new_level']), ('PROMOTED', 'ADVISE'), 'c1 is spent: c2 alone is judged')
        self.assertEqual(c['evidence']['campaigns'], ['c2'])

    def test_a_health_failure_at_shadow_spends_its_evidence_too(self):
        inv = inventory(self.d, M1=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'SHADOW'))
        campaign(self.root, 'c1', n=1, M1={'invalid': 1})
        self.evaluate(inv)
        self.assertEqual((self.last('M1')['reason'], self.last('M1')['changed']), ('MODEL_HEALTH', False))
        campaign(self.root, 'c2', n=40)
        self.evaluate(inv)
        self.assertEqual(self.last('M1')['reason'], 'PROMOTED')

    def test_a_demotion_never_repeats_on_the_same_evidence(self):
        inv = inventory(self.d)
        authority_file(self.root, M1=(V['M1'], 'ACT_LOW'))
        campaign(self.root, 'c1', n=3, M1={'fp': 5, 'tn': 5})                # one drifted campaign
        self.evaluate(inv)
        self.assertEqual(runtime(self.root)['M1'], (V['M1'], 'ADVISE'))
        self.evaluate(inv)                                                  # nothing new: no second step down
        self.assertEqual((self.last('M1')['reason'], runtime(self.root)['M1']), ('HOLD_NO_NEW_EVIDENCE', (V['M1'], 'ADVISE')))
        campaign(self.root, 'c2', n=3, M1={'fp': 5, 'tn': 5})                # a second drifted campaign: one more step
        self.evaluate(inv)
        self.assertEqual((self.last('M1')['reason'], runtime(self.root)['M1']), ('DRIFT', (V['M1'], 'SHADOW')))
        self.assertEqual(self.last('M1')['evidence']['campaigns'], ['c2'])

    def test_a_demotion_on_undeclared_world_episodes_cites_its_campaigns(self):
        inv = inventory(self.d)                                             # no training_worlds: nothing is counted
        authority_file(self.root, M1=(V['M1'], 'ADVISE'))
        campaign(self.root, 'c1', n=3, M1={'fp': 5, 'tn': 15})
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['reason'], c['evidence']['campaigns']), ('DRIFT', ['c1']))
        self.assertEqual(len(c['evidence']['cited']), 3)

    def test_a_model_slower_than_the_rules_is_demoted(self):
        inv = inventory(self.d)
        authority_file(self.root, M1=(V['M1'], 'ACT_LOW'))
        campaign(self.root, 'c1', n=40, M1={'delay': 300.0})                 # the rules detect in 30 s
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual((c['old_level'], c['new_level'], c['reason']), ('ACT_LOW', 'ADVISE', 'WORSE_SCORECARD'))
        self.assertIn('detection_delay', c['detail'])

    def test_a_new_model_version_starts_at_shadow(self):
        inv = inventory(self.d, versions={'M1': 'FAKE-M1-V2'}, M1=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'ACT_LOW'))
        campaign(self.root, 'c1', n=40)                                     # evidence of the OLD version only
        self.evaluate(inv)
        self.assertEqual(runtime(self.root)['M1'], ('FAKE-M1-V2', 'SHADOW'))
        c = self.last('M1')
        self.assertEqual((c['model_version'], c['old_level'], c['new_level'], c['reason']),
                         ('FAKE-M1-V2', 'SHADOW', 'SHADOW', 'NEW_VERSION'))
        self.assertEqual(c['previous'], {'model_version': V['M1'], 'level': 'ACT_LOW'})
        self.evaluate(inv)                                                  # the old version's scorecards never count
        self.assertEqual(self.last('M1')['reason'], 'HOLD_INSUFFICIENT_EPISODES')


class Records(Base):
    def test_every_change_records_its_evidence_references(self):
        inv = inventory(self.d, M1=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'ADVISE'))
        campaign(self.root, 'c1', n=35)
        before = common.sha256_file(os.path.join(self.root, ma.RUNTIME_NAME))
        self.evaluate(inv)
        c = self.last('M1')
        self.assertTrue(c['changed'])
        self.assertTrue(common.verify_stamp(c))
        self.assertEqual((c['stream'], c['model_version'], c['old_level'], c['new_level']), ('M1', V['M1'], 'ADVISE', 'ACT_LOW'))
        self.assertEqual(c['authority_before_sha256'], before)
        self.assertEqual(c['authority_after_sha256'], common.sha256_file(os.path.join(self.root, ma.RUNTIME_NAME)))
        self.assertEqual(c['inventory_sha256'], common.sha256_file(inv))
        th = c['thresholds']
        self.assertEqual((th['min_fault_episodes'], th['min_healthy_episodes'], th['precision_wilson_lower_min'],
                          th['false_incidents_per_healthy_hour_upper_max']), (30, 30, 0.9, 0.5))
        self.assertTrue(th['policy_sha256'])
        m = c['metrics']['promotion']
        for k in ('fault_episodes', 'healthy_episodes', 'precision_wilson_lower', 'false_incidents_per_healthy_hour_upper',
                  'median_detection_delay_s', 'rules_median_detection_delay_s'):
            self.assertIn(k, m)
        ev = c['evidence']
        self.assertEqual(ev['campaigns'], ['c1'])
        self.assertEqual(len(ev['scorecards']), 35)
        for s in ev['scorecards']:
            card = os.path.join(self.root, s['path'])
            self.assertEqual(common.sha256_file(card), s['sha256'])
            self.assertEqual(common.sha256_file(os.path.join(os.path.dirname(card), s['evaluation_path'])), s['evaluation_sha256'])
            self.assertEqual((s['campaign'], s['world_bundle_sha256'], s['counted']), ('c1', NEW_WORLD, True))

    def test_a_scorecard_that_does_not_verify_is_never_counted(self):
        inv = inventory(self.d, M1=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'ADVISE'))
        run = campaign(self.root, 'c1', n=30)
        p = os.path.join(run, 'ep-c1-000', de.SCORECARD)
        os.chmod(p, 0o644)
        card = common.read_json(p)
        card['verdict'] = 'FAIL'                                            # edited after stamping
        with open(p, 'w') as fh:
            json.dump(card, fh)
        self.evaluate(inv)
        c = self.last('M1')
        self.assertEqual(c['reason'], 'HOLD_INSUFFICIENT_EPISODES')         # 29 < 30
        self.assertEqual([r['path'] for r in c['evidence']['refused_scorecards']], ['c1/run/ep-c1-000/SCORECARD.json'])

    def test_the_runtime_file_carries_levels_only_and_validates_for_the_brain(self):
        sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE)))), 'contracts'))
        import odys_contracts as oc
        inv = inventory(self.d, M1=DAY9_STYLE)
        campaign(self.root, 'c1', n=3)
        self.evaluate(inv)                                  # no runtime file yet: starts from the committed default
        doc = common.read_json(os.path.join(self.root, ma.RUNTIME_NAME))
        self.assertEqual(oc.authority_problems(doc), [])
        self.assertEqual(set(doc), {'schema', 'statement', 'streams'})

    def test_the_change_entry_is_written_before_the_levels_file(self):
        """A crash between the two leaves an entry whose authority_after_sha256 the levels file does not match: refused."""
        inv = inventory(self.d, M1=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'SHADOW'))
        campaign(self.root, 'c1', n=40)
        real = ma._replace
        ma._replace = lambda path, raw: (_ for _ in ()).throw(OSError('crash before the levels file is replaced'))
        try:
            with self.assertRaises(OSError):
                self.evaluate(inv)
        finally:
            ma._replace = real
        self.assertEqual(self.last('M1')['reason'], 'PROMOTED', 'the entry is durable first')
        self.assertEqual(runtime(self.root)['M1'], (V['M1'], 'SHADOW'))
        with self.assertRaises(de.Refused) as x:
            self.evaluate(inv)
        self.assertEqual(x.exception.code, 'AUTHORITY_PROVENANCE')
        with self.assertRaises(de.Refused):
            ma.verified_state(self.root)

    def test_a_torn_or_invalid_change_log_is_refused_never_guessed(self):
        inv = inventory(self.d, M1=DAY9_STYLE)
        authority_file(self.root, M1=(V['M1'], 'ADVISE'))
        log = os.path.join(self.root, ma.CHANGES_NAME)
        with open(log, 'a') as fh:
            fh.write('{"schema": "odys.model-authority-change.v1", "stre')         # an interrupted append
        with self.assertRaises(de.Refused) as x:
            self.evaluate(inv)
        self.assertEqual(x.exception.code, 'CHANGE_LOG_TORN')
        self.assertEqual(ma.main(['evaluate', '--work-root', self.root, '--inventory', inv]), 3)
        with open(log, 'w') as fh:
            fh.write('{"schema": "odys.model-authority-change.v1"}\n')            # complete but not stamped
        with self.assertRaises(de.Refused) as x:
            self.evaluate(inv)
        self.assertEqual(x.exception.code, 'CHANGE_LOG_INVALID')

    def test_a_levels_file_without_its_change_entry_is_refused(self):
        inv = inventory(self.d, M1=DAY9_STYLE)
        authority_file(self.root, log=False, M1=(V['M1'], 'ACT_LOW'))       # hand-written: no evaluator entry names it
        with self.assertRaises(de.Refused) as x:
            self.evaluate(inv)
        self.assertEqual(x.exception.code, 'AUTHORITY_PROVENANCE')
        os.remove(os.path.join(self.root, ma.RUNTIME_NAME))
        authority_file(self.root, M1=(V['M1'], 'ADVISE'))
        with open(os.path.join(self.root, ma.RUNTIME_NAME), 'a') as fh:
            fh.write(' ')                                                   # edited after the evaluator wrote it
        with self.assertRaises(de.Refused) as x:
            self.evaluate(inv)
        self.assertEqual(x.exception.code, 'AUTHORITY_PROVENANCE')

    def test_the_evaluator_refuses_to_write_where_the_brain_cannot_read(self):
        for part in ('datasets', 'truth', 'manifests'):
            root = os.path.join(self.d, part, 'ps')
            os.makedirs(root)
            with self.assertRaises(de.Refused) as x:
                ma.evaluate(root, inventory(self.d), now='2026-12-06T00:00:00Z')
            self.assertEqual(x.exception.code, 'AUTHORITY_PATH_NOT_BRAIN_READABLE', part)
            self.assertEqual(os.listdir(root), [], part)

    def test_the_evaluator_never_writes_into_the_brain(self):
        brain = os.path.join(de.gv.REPO, 'apps', 'odys-brain')
        with self.assertRaises(de.Refused):
            ma.evaluate(brain, inventory(self.d), now='2026-12-06T00:00:00Z')

    def test_evaluate_reads_the_installed_bundle_inventory_by_default(self):
        """The run path (local_env.campaign_authority_evaluate) names no inventory: the model root's is read, as score.py does."""
        root = os.path.join(self.d, 'models')
        os.makedirs(os.path.join(root, 'research', 'manifests'))
        os.rename(inventory(self.d), os.path.join(root, 'research', 'manifests', 'SIX-STREAM-INVENTORY.json'))
        old = os.environ.get('ODYS_MODEL_ROOT')
        os.environ['ODYS_MODEL_ROOT'] = root
        try:
            self.assertEqual(ma.installed_inventory(), os.path.join(root, 'research', 'manifests', 'SIX-STREAM-INVENTORY.json'))
            work = os.path.join(self.d, 'empty-root')
            os.makedirs(work)
            self.assertEqual(ma.main(['evaluate', '--work-root', work]), 0)
            os.environ['ODYS_MODEL_ROOT'] = os.path.join(self.d, 'nowhere')
            self.assertEqual(ma.main(['evaluate', '--work-root', work]), 3, 'no installed bundle: refused, never guessed')
        finally:
            if old is None:
                os.environ.pop('ODYS_MODEL_ROOT')
            else:
                os.environ['ODYS_MODEL_ROOT'] = old

    def test_the_policy_refuses_a_looser_threshold(self):
        p = os.path.join(self.d, 'policy.json')
        doc = common.read_json(ma.POLICY_PATH)
        self.assertEqual(ma.policy_problems(doc), [])
        for k, v in (('min_fault_episodes', 29), ('precision_wilson_lower_min', 0.85),
                     ('false_incidents_per_healthy_hour_upper_max', 0.6), ('surprise', 1)):
            bad = dict(doc, **{k: v})
            self.assertTrue(ma.policy_problems(bad), k)
            with open(p, 'w') as fh:
                json.dump(bad, fh)
            with self.assertRaises(de.Refused):
                ma.load_policy(p)

    def test_the_committed_default_names_every_brain_consumed_stream_at_advise(self):
        """apps/odys-models/MODEL-AUTHORITY.json: one version per stream the Brain consumes (M1, M3, M4), all ADVISE, and each
        version is a model of the pinned bundle. With the bundle's inventory at hand (ODYS_TEST_INVENTORY, or the model root),
        bound by its sha256 to model-artifacts.json, the versions are exactly its candidate names."""
        doc = common.read_json(ma.DEFAULT_PATH)
        self.assertEqual(sorted(e['stream'] for e in doc['streams']), sorted(de.oc.FUSED_STREAMS))
        self.assertEqual({e['level'] for e in doc['streams']}, {'ADVISE'})
        pins = common.read_json(os.path.join(de.gv.REPO, 'apps', 'odys-models', 'model-artifacts.json'))['files']
        for e in doc['streams']:
            self.assertTrue(e['model_version'].startswith(e['stream'] + '-'), e)
            self.assertTrue(any('/%s/' % e['model_version'] in p or '/%s.' % e['model_version'] in p or
                                e['model_version'] in os.path.basename(os.path.dirname(p)) for p in pins), e)
        inv = os.environ.get('ODYS_TEST_INVENTORY') or os.path.join(os.path.expanduser('~/.odys/models'), 'research',
                                                                     'manifests', 'SIX-STREAM-INVENTORY.json')
        if not os.path.isfile(inv):
            self.skipTest('the bundle inventory is not installed here: versions checked against model-artifacts.json only')
        self.assertEqual(common.sha256_file(inv), pins['research/manifests/SIX-STREAM-INVENTORY.json'])
        specs = ma.load_inventory(inv)
        self.assertEqual({e['stream']: e['model_version'] for e in doc['streams']},
                         {s: specs[s].candidate_name for s in de.oc.FUSED_STREAMS})

    def test_default_writes_every_current_stream_at_advise(self):
        out = os.path.join(self.d, 'MODEL-AUTHORITY.json')
        ma.write_default(inventory(self.d), out)
        doc = common.read_json(out)
        self.assertEqual([(e['stream'], e['model_version'], e['level']) for e in doc['streams']],
                         [('M1', V['M1'], 'ADVISE'), ('M3', V['M3'], 'ADVISE'), ('M4', V['M4'], 'ADVISE')])


if __name__ == '__main__':
    unittest.main()
