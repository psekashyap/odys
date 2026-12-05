"""P6 Brain boundary: baseline_observer (NOT the ODYS Brain), OBSERVE/SHADOW connector replay and the independent scorecard.

OFFLINE ONLY. In the public tree the fixtures in fixtures/p6/ are SYNTHETIC (see PROVENANCE.json): generated lifecycle
EPISODE.json and fault journal records, and REDUCED BrainViews (a subset of a generated full view's series/spans/events). Archives are
rebuilt locally from those views; no cluster, kubectl, Docker or executor is involved.

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_brain_observe.py
"""
import copy
import glob
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import baseline_observer as bo, brain_scorecard as bs, common  # noqa: E402

FX = os.path.join(HERE, 'fixtures', 'p6')
REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
EP = {'f06': 'ep-5e0000045e5e5e5e5e5e', 'f09': 'ep-5e0000055e5e5e5e5e5e'}
HAVE_ZSTD = shutil.which('zstd') is not None


def view(fam):
    with open(os.path.join(FX, fam, 'brainview.json')) as f:
        return json.load(f)


# the bad-image sentinel of the arena brainview fixtures (arena/internal/brainview/fixture_test.go)
SENTINEL_IMAGE = 'registry.invalid/bad-image-sentinel:v666'


def with_text(v, where, text):
    """v with `text` in one string field: an event reason, a log event, a container state reason, a deployment's
    progressing reason or a rollout's workload."""
    k, at = v['kubernetes'], v['window']['start']
    if where == 'event':
        k['events'][0]['reason'] = text
    elif where == 'log':
        v['logs'] = [{'at': at, 'event': text, 'service': 'svc-001'}]
    elif where == 'container':
        k['pods'] = [{'observed_at': at, 'workload': 'svc-001', 'pod': 'svc-001-abc', 'phase': 'Pending',
                      'containers': [{'name': 'app', 'ready': False, 'restart_count': 0, 'state': 'waiting', 'state_reason': text}]}]
    elif where == 'deployment':
        k['deployments'] = [{'observed_at': at, 'workload': 'svc-001', 'revision': 2, 'ready_replicas': 0, 'available_replicas': 0,
                             'updated_replicas': 1, 'unavailable_replicas': 1, 'progressing_reason': text}]
    else:
        k['rollouts'] = [{'workload': text, 'revision': 2}]
    return v


def vsha(v):
    return hashlib.sha256(bo.canonical_view_bytes(v)).hexdigest()


def make_store(root, episode_id, v):
    """A finalized-looking episode store holding only brain/brainview.json (zstd tar) and archive.sha256."""
    d = os.path.join(root, 'episodes', episode_id)
    os.makedirs(d)
    tp = os.path.join(root, 'a.tar')
    data = bo.canonical_view_bytes(v)
    with tarfile.open(tp, 'w') as t:
        ti = tarfile.TarInfo('brain/brainview.json')
        ti.size = len(data)
        import io
        t.addfile(ti, io.BytesIO(data))
    subprocess.run(['zstd', '-q', '-f', tp, '-o', os.path.join(d, 'archive.tar.zst')], check=True)
    os.unlink(tp)
    with open(os.path.join(d, 'archive.sha256'), 'w') as f:
        f.write('%s  archive.tar.zst\n' % common.sha256_file(os.path.join(d, 'archive.tar.zst')))
    return root


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='p6-')

    def tearDown(self):
        for r, ds, fs in os.walk(self.d):
            for x in ds + fs:
                os.chmod(os.path.join(r, x), 0o700)
        shutil.rmtree(self.d)

    def sealed(self, fam, clock=None):
        """observe + seal + connector replay on a fixture view (no archive); returns the work dir."""
        w = os.path.join(self.d, 'work-' + fam)
        os.makedirs(w)
        v = view(fam)
        dec = bo.observe(v)
        bo.seal(dec, EP[fam], vsha(v), w, **({'clock': clock} if clock else {}))
        sealed = common.read_json(os.path.join(w, 'DECISION.json'))
        for m in ('OBSERVE', 'SHADOW'):
            bo.connector_replay(sealed, m, w)
        return w

    def score(self, fam, w, **kw):
        return bs.score(w, os.path.join(FX, fam, 'EPISODE.json'), os.path.join(FX, fam, 'journal'),
                        os.path.join(FX, fam, 'brainview.json'), **kw)


# The installed release's arena adds the BRAIN_5S projection (brainview/brain5s.go, RC-1..RC-4b). Its one key outside the
# frozen allowlist is RC-4b window.metrics_from, which baseline_observer.BRAINVIEW_KEYS (pinned at c4328fd, frozen) predates.
# The frozen precheck therefore refuses a BRAIN_5S view (fail closed) and is not used on them; nothing in the live 5 s path
# calls it. Any other key, in either projection, still fails these tests.
RC4B_KEYS = frozenset({'metrics_from'})
# brainview rollout.go (Rollout: workload, revision, image_id, start, end): the two keys no older brainview file has.
ROLLOUT_KEYS = frozenset({'rollouts', 'image_id'})


class TestBrainSafeExport(Base):
    def brainview_tags(self):
        src = sorted(p for p in glob.glob(os.path.join(REPO, 'arena', 'internal', 'brainview', '*.go')) if not p.endswith('_test.go'))
        if not src:
            self.skipTest('arena source not present')
        tags = {}
        for p in src:
            with open(p) as f:
                tags[os.path.basename(p)] = set(re.findall(r'json:"([a-z_0-9]+)', f.read()))
        return tags

    def test_allowlist_is_the_pinned_brainview_json_tags(self):
        tags = self.brainview_tags()
        factory = set().union(*(t for p, t in tags.items() if p != 'brain5s.go'))
        if 'rollout.go' not in tags:   # an arena checkout from before the brainview rollouts section (owner decision 3)
            factory |= ROLLOUT_KEYS
        self.assertEqual(factory, set(bo.BRAINVIEW_KEYS))
        if 'brain5s.go' in tags:
            self.assertEqual(tags['brain5s.go'] - set(bo.BRAINVIEW_KEYS), set(RC4B_KEYS))

    def test_rollouts_with_an_opaque_image_id_are_allowed(self):
        v = view('f06')
        v['kubernetes']['rollouts'] = [
            {'workload': 'svc-001', 'revision': 2, 'image_id': 'img-0123456789abcdef', 'start': v['window']['start'],
             'end': v['window']['end']},
            {'workload': 'svc-001', 'revision': 3}]
        self.assertEqual(bo.leakage_precheck(v)[0], [])

    def test_the_precheck_refuses_image_like_strings_and_any_image_id_that_is_not_opaque(self):
        digest = 'sha256:4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945'
        for image_id in ('nginx:1.25', 'registry.example.com/arena/svc-001:v1', digest, 'svc-001@' + digest,
                         'img-FEDCBA9876543210', 'img-0123', 'img-0123456789abcdef0'):
            with self.subTest(image_id=image_id):
                v = view('f06')
                v['kubernetes']['rollouts'] = [{'workload': 'svc-001', 'revision': 2, 'image_id': image_id}]
                self.assertTrue([p for p in bo.leakage_precheck(v)[0] if 'image' in p], image_id)
        for leaked in ('ghcr.io/acme/checkout:v1.4.2', digest, 'docker.io/library/postgres:16', SENTINEL_IMAGE):
            for where in ('event', 'log', 'container'):
                with self.subTest(leaked=leaked, where=where):
                    v = with_text(view('f06'), where, 'pulled %s ok' % leaked)   # a full image reference anywhere in the view
                    self.assertTrue([p for p in bo.leakage_precheck(v)[0] if 'image-like' in p], leaked)
        for leaked in ('checkout:latest', 'nginx:1.25'):
            for where in ('container', 'deployment', 'rollout'):
                with self.subTest(leaked=leaked, where=where):
                    v = with_text(view('f06'), where, leaked)              # a bare name:tag where image identity can sit
                    self.assertTrue([p for p in bo.leakage_precheck(v)[0] if 'image-like' in p], leaked)
        v = view('f06')
        v['kubernetes']['rollouts'] = [{'workload': 'svc-001', 'revision': 2, 'image': 'nginx:1.25'}]
        self.assertIn('key image at $.kubernetes.rollouts[] is not in the brainview allowlist', bo.leakage_precheck(v)[0])

    def test_ordinary_log_and_event_text_shaped_like_name_and_version_passes(self):
        for text in ('name:1.25 ratio', 'retry:2.5 backoff', 'cache:latest hit', 'svc-001 ratio name:1.25'):
            for where in ('event', 'log'):
                with self.subTest(text=text, where=where):
                    self.assertEqual(bo.leakage_precheck(with_text(view('f06'), where, text))[0], [])

    def test_frozen_precheck_refuses_a_brain5s_view(self):
        v = view('f06')
        v['window']['metrics_from'] = v['window']['start']
        problems, _ = bo.leakage_precheck(v)
        self.assertEqual(problems, ['key metrics_from at $.window is not in the brainview allowlist'])

    @unittest.skipUnless(HAVE_ZSTD, 'zstd not installed')
    def test_export_verifies_sha_against_the_sealed_record(self):
        v = view('f06')
        root = make_store(os.path.join(self.d, 's'), EP['f06'], v)
        got, prov = bo.export_brain_safe(root, EP['f06'], vsha(v))
        self.assertEqual(got, v)
        self.assertEqual(prov['brainview_sha256'], vsha(v))
        with self.assertRaisesRegex(bo.Refused, 'does not match the sealed record'):
            bo.export_brain_safe(root, EP['f06'], '0' * 64)
        with self.assertRaisesRegex(bo.Refused, 'archive sha256 mismatch'):
            bo.export_brain_safe(root, EP['f06'], vsha(v), expected_archive_sha256='1' * 64)

    def test_precheck_is_clean_on_the_real_views(self):
        for fam in EP:
            problems, stats = bo.leakage_precheck(view(fam))
            self.assertEqual(problems, [], fam)
            self.assertGreater(stats['strings'], 1000)


class TestLeakageNegative(Base):
    def test_planted_truth_is_caught_by_the_precheck(self):
        cases = []
        v = view('f06')
        v['kubernetes']['events'][0]['fault_id'] = 'F-BAD-DEPLOY'
        cases.append((v, 'forbidden key fault_id'))
        v = view('f06')
        v['kubernetes']['events'][0]['reason'] = 'F-BAD-DEPLOY'
        cases.append((v, "forbidden token 'F-BAD-DEPLOY'"))
        v = view('f06')
        v['traces'][0]['target_service'] = 'svc-001'
        cases.append((v, 'not in the brainview allowlist'))
        v = view('f06')
        v['metrics'][0]['bad_variant'] = 1
        cases.append((v, 'forbidden key bad_variant'))
        v = view('f06')
        v['evaluator'] = {'verdict': 'VALID_EPISODE'}
        cases.append((v, 'top-level keys differ'))
        for v, want in cases:
            problems, _ = bo.leakage_precheck(v)
            self.assertTrue(any(want in p for p in problems), (want, problems))

    @unittest.skipUnless(HAVE_ZSTD, 'zstd not installed')
    def test_run_refuses_a_leaking_view_and_seals_nothing(self):
        v = view('f06')
        v['logs'] = [{'at': v['window']['start'], 'event': 'request_complete', 'service': 'svc-001', 'outcome': 'ok',
                      'applied_at': '2026-11-11T04:07:41.516714346Z'}]
        root = make_store(os.path.join(self.d, 's'), EP['f06'], v)
        w = os.path.join(self.d, 'w')
        with self.assertRaisesRegex(bo.Refused, 'leakage precheck failed'):
            bo.run(root, EP['f06'], w, vsha(v))
        self.assertFalse(os.path.exists(os.path.join(w, 'DECISION.json')))
        self.assertFalse(os.path.exists(os.path.join(w, 'SEAL.json')))
        self.assertFalse(common.read_json(os.path.join(w, 'EXPORT.json'))['leakage_precheck']['ok'])

    def test_post_seal_scan_flags_truth_in_the_decision(self):
        ep = common.read_json(os.path.join(FX, 'f06', 'EPISODE.json'))
        j = common.read_json(glob.glob(os.path.join(FX, 'f06', 'journal', '*.json'))[0])
        dec = bo.observe(view('f06'))
        self.assertTrue(bs.leakage_scan(bs._truth_tokens(ep, j), dec)['ok'])
        bad = copy.deepcopy(dec)
        bad['hypothesis']['evidence'].append('injected %s at %s' % (j['fault_id'], j['applied_at']))
        r = bs.leakage_scan(bs._truth_tokens(ep, j), bad)
        self.assertFalse(r['ok'])
        self.assertIn('F-BAD-DEPLOY', r['decision_hits'])
        self.assertIn(j['applied_at'], r['decision_hits'])


class TestScorecardUtcInstants(unittest.TestCase):
    """brain_scorecard._grid_aligned / leakage_scan on the journal instant precisions the executor writes (Go RFC 3339, trailing
    zeros trimmed): whole seconds, short and millisecond fractions, nanoseconds. A whole-second journal (synthetic times) with
    removed_at '1999-12-30T21:43:35Z' on the 15 s grid; [:23] kept its Z and the scan raised 'not a UTC timestamp: ...ZZ'."""
    WS = '1999-12-30T21:35:50Z'
    ON_GRID = '1999-12-30T21:43:35Z'            # WS + 31 * 15 s
    OFF_GRID = '1999-12-30T21:43:36Z'

    def view(self, *ats):
        return json.dumps({'window': {'start': self.WS}, 'metrics': [{'name': 'm', 'samples': [
            {'at': a, 'value': 1} for a in ats]}]}).encode()

    def scan(self, instant, *ats):
        raw = self.view(*ats)
        toks = [('instant', instant), ('instant_ms', instant[:23])]
        return bs.leakage_scan(toks, {'window': {'start': self.WS}}, None, hashlib.sha256(raw).hexdigest(),
                               window_start=self.WS, brainview_bytes=raw)

    def test_utc_instant_normalizes_every_precision(self):
        for inst, want in (('1999-12-30T21:43:35Z', '1999-12-30T21:43:35Z'),
                           ('1999-12-30T21:43:35.5Z', '1999-12-30T21:43:35.5Z'),
                           ('1999-12-30T21:43:35.67Z', '1999-12-30T21:43:35.67Z'),
                           ('1999-12-30T21:43:35.677Z', '1999-12-30T21:43:35.677Z'),
                           ('1999-12-30T21:43:35.677315Z', '1999-12-30T21:43:35.677Z'),
                           ('1999-12-30T21:39:35.677315029Z', '1999-12-30T21:39:35.677Z')):
            self.assertEqual(bs._utc_instant(inst[:23]), want, inst)
            bo.ts(bs._utc_instant(inst[:23]))                                   # parses: never '...ZZ'

    def test_grid_alignment_whole_fractional_nanosecond(self):
        self.assertTrue(bs._grid_aligned(self.ON_GRID[:23], self.WS))                       # whole second, on the grid
        self.assertFalse(bs._grid_aligned(self.OFF_GRID[:23], self.WS))                     # whole second, 1 s off
        self.assertTrue(bs._grid_aligned('1999-12-30T21:43:35.000Z'[:23], self.WS))         # millisecond zeros
        self.assertTrue(bs._grid_aligned('1999-12-30T21:43:35.0004Z'[:23], self.WS))        # within 1 ms
        self.assertFalse(bs._grid_aligned('1999-12-30T21:43:35.5Z'[:23], self.WS))          # short fraction
        self.assertFalse(bs._grid_aligned('1999-12-30T21:43:35.67Z'[:23], self.WS))
        self.assertFalse(bs._grid_aligned('1999-12-30T21:39:35.677315029Z'[:23], self.WS))  # nanoseconds (applied_at)
        self.assertTrue(bs._grid_aligned('1999-12-30T21:43:35.000315029Z'[:23], self.WS))   # nanoseconds, ms on the grid

    def test_scan_whole_second_on_grid_ms_token_is_classified_but_the_instant_still_counts(self):
        r = self.scan(self.ON_GRID, self.WS, self.ON_GRID)
        self.assertEqual(r['brainview_grid_aligned'], [self.ON_GRID])        # the instant_ms token: classified
        self.assertEqual(r['brainview_hits'], [self.ON_GRID])                # the full-precision instant: v1's rule, counted
        self.assertFalse(r['ok'])
        raw = self.view(self.WS, self.ON_GRID)                               # the millisecond token alone: not counted
        r = bs.leakage_scan([('instant_ms', self.ON_GRID[:23])], {'window': {'start': self.WS}}, None,
                            hashlib.sha256(raw).hexdigest(), window_start=self.WS, brainview_bytes=raw)
        self.assertTrue(r['ok'])

    def test_scan_whole_second_instant_in_a_log_line_counts(self):     # independent review r1, finding 1
        raw = json.dumps({'window': {'start': self.WS}, 'logs': [{'msg': 'fault removed at %s' % self.ON_GRID}]}).encode()
        toks = [('instant', self.ON_GRID), ('instant_ms', self.ON_GRID[:23])]
        r = bs.leakage_scan(toks, {'window': {'start': self.WS}}, None, hashlib.sha256(raw).hexdigest(),
                            window_start=self.WS, brainview_bytes=raw)
        self.assertFalse(r['ok'])
        self.assertIn(self.ON_GRID, r['brainview_hits'])

    def test_scan_whole_second_off_grid_still_counts(self):
        r = self.scan(self.OFF_GRID, self.WS, self.OFF_GRID)
        self.assertEqual(r['brainview_grid_aligned'], [])
        self.assertEqual(set(r['brainview_hits']), {self.OFF_GRID})                # as 'instant' and as 'instant_ms'
        self.assertFalse(r['ok'])

    def test_scan_fractional_and_nanosecond_unchanged(self):
        for inst in ('1999-12-30T21:43:37.5Z', '1999-12-30T21:39:35.677315029Z'):
            r = self.scan(inst, self.WS, inst)                                  # the instant itself in the view: counted
            self.assertFalse(r['ok'], inst)
            self.assertIn(inst, r['brainview_hits'])
            self.assertEqual(r['brainview_grid_aligned'], [])
            self.assertTrue(self.scan(inst, self.WS, self.ON_GRID)['ok'], inst)  # absent: clean

    def test_scan_whole_second_in_the_decision_always_counts(self):
        raw = self.view(self.WS)
        toks = [('instant', self.ON_GRID), ('instant_ms', self.ON_GRID[:23])]
        r = bs.leakage_scan(toks, {'window': {'start': self.WS}, 'note': 'removed at %s' % self.ON_GRID}, None,
                            hashlib.sha256(raw).hexdigest(), window_start=self.WS, brainview_bytes=raw)
        self.assertFalse(r['ok'])                                               # no grid classification on the Brain's output
        self.assertIn(self.ON_GRID, r['decision_hits'])


class TestBaselineObserver(Base):
    def test_f06_change_induced_regression_rollback(self):
        d = bo.observe(view('f06'))
        self.assertTrue(d['detection']['detected'])
        self.assertEqual(d['suspected_services'][0], 'svc-001')
        self.assertEqual(d['hypothesis']['class'], 'CHANGE_INDUCED_REGRESSION')
        self.assertEqual(d['recommendation']['action']['type'], 'rollback')
        self.assertEqual(d['recommendation']['target'], 'svc-001')
        self.assertEqual(d['observer']['is_odys_brain'], False)
        self.assertEqual(d['inputs_read'], ['brain_view'])
        self.assertEqual(bo.observe(view('f06')), d)  # deterministic

    def test_f09_datastore_degradation_is_escalated_not_remediated(self):
        d = bo.observe(view('f09'))
        self.assertEqual(d['suspected_services'][0], 'svc-005')
        self.assertEqual(d['hypothesis']['class'], 'DATASTORE_DEPENDENCY_DEGRADATION')
        self.assertEqual(d['recommendation']['kind'], 'escalate_only')
        self.assertEqual(d['recommendation']['action']['type'], 'escalate')

    def test_decision_is_causal(self):
        """Deleting every observation after decided_at changes nothing: the decision uses no future data."""
        for fam in EP:
            v = view(fam)
            d = bo.observe(v)
            cut = bo.ts(d['detection']['decided_at'])
            c = copy.deepcopy(v)
            for m in c['metrics']:
                m['samples'] = [s for s in m['samples'] if bo.ts(s['at']) <= cut]
            c['traces'] = [s for s in c['traces'] if bo.ts(s['end']) <= cut]
            c['kubernetes']['events'] = [e for e in c['kubernetes']['events'] if bo.ts(e['at']) <= cut]
            d2 = bo.observe(c)
            for k in ('detection', 'suspected_services', 'hypothesis', 'recommendation', 'confidence'):
                self.assertEqual(d2[k], d[k], (fam, k))

    def test_quiet_prefix_yields_no_anomaly_and_no_request(self):
        v = view('f06')  # the first 270 s of the observation window
        end = bo.iso(bo.ts(v['window']['start']) + 270)
        for m in v['metrics']:
            m['samples'] = [s for s in m['samples'] if s['at'] <= end]
        v['traces'] = [s for s in v['traces'] if s['end'] <= end]
        v['kubernetes']['events'] = [e for e in v['kubernetes']['events'] if e['at'] <= end]
        v['window']['end'] = end
        d = bo.observe(v)
        self.assertFalse(d['detection']['detected'])
        self.assertEqual(d['recommendation']['kind'], 'no_action')
        self.assertIsNone(bo.brain_request(dict(d, episode_id=EP['f06'], brainview_sha256='0' * 64, content_sha256='0' * 64),
                                           'OBSERVE', 0))


class TestConnectorReplay(Base):
    def test_observe_records_only_and_shadow_records_would_execute(self):
        w = self.sealed('f06')
        o = common.read_json(os.path.join(w, 'CONNECTOR-OBSERVE.json'))
        s = common.read_json(os.path.join(w, 'CONNECTOR-SHADOW.json'))
        self.assertEqual(o['response']['final_outcome'], 'RECORDED_OBSERVE_ONLY')
        self.assertEqual(o['response']['mode']['effective'], 'OBSERVE')
        self.assertEqual(o['audit_kinds'], ['REQUEST', 'RESPONSE'])  # never assessed
        self.assertEqual(s['response']['mode']['effective'], 'SHADOW')
        self.assertIs(s['response']['would_execute'], False)
        self.assertEqual(s['response']['final_outcome'], 'SHADOW_WOULD_NOT_EXECUTE')
        # the observer names no effect time: nothing else is weighed before the effect is observed (arena remediation order)
        self.assertEqual([r['code'] for r in s['response']['reasons']], ['EFFECT_OBSERVED', 'MODE_SHADOW'])
        self.assertIn('DECISION', s['audit_kinds'])
        for c in (o, s):
            self.assertTrue(c['audit_ok'])
            self.assertEqual(c['executor_factory_calls'], 0)
            self.assertFalse(c['executed'])
            self.assertIsNone(c['response']['execution_record'])
            self.assertNotIn('EXECUTION_STARTED', c['audit_kinds'])
            self.assertEqual(c['request']['requested_mode'], c['mode'])

    def test_the_replay_config_is_one_the_engine_accepts_and_the_operator_switch_never_changes_it(self):
        # no `mode` key (the policy holds the one switch); the replay mode is the requested OBSERVE or SHADOW whatever the
        # operator's ODYS_REMEDIATION_MODE, policy override or approvals root say, and nothing is written outside the work dir
        outside = os.path.join(self.d, 'outside')
        with mock.patch.dict(os.environ, {'ODYS_REMEDIATION_MODE': 'observe', 'ODYS_APPROVALS_DIR': outside,
                                          'ODYS_REMEDIATION_POLICY': os.path.join(self.d, 'no-policy.json')}):
            w = self.sealed('f06')
        for m in ('OBSERVE', 'SHADOW'):
            c = common.read_json(os.path.join(w, 'CONNECTOR-%s.json' % m))
            self.assertEqual((c['response']['mode']['effective'], c['response']['mode']['config_problems']), (m, []))
            self.assertTrue(c['engine_mode']['config_valid'] and c['engine_mode']['policy_valid'], c['engine_mode'])
            self.assertEqual(c['executor_factory_calls'], 0)
            cfg = common.read_json(os.path.join(w, 'connector-%s' % m.lower(), 'connector.json'))
            self.assertNotIn('mode', cfg)
        self.assertFalse(os.path.exists(outside))

    def test_auto_recover_is_refused(self):
        w = self.sealed('f06')
        dec = common.read_json(os.path.join(w, 'DECISION.json'))
        with self.assertRaisesRegex(bo.Refused, 'AUTO_RECOVER'):
            bo.connector_replay(dec, 'AUTO_RECOVER', w)
        with self.assertRaisesRegex(bo.Refused, 'AUTO_RECOVER'):
            bo.brain_request(dec, 'AUTO_RECOVER', 0)


class TestScorecard(Base):
    def test_f06_scorecard(self):
        sc = self.score('f06', self.sealed('f06'))
        self.assertTrue(sc['sealed_before_truth'])
        self.assertEqual(sc['detection']['verdict'], 'DETECTED_DURING_FAULT')
        self.assertAlmostEqual(sc['detection']['delay_s'], 40.526, places=2)
        self.assertEqual(sc['root_cause']['verdict'], 'MATCH')
        self.assertEqual(sc['hypothesis']['verdict'], 'MATCH')
        self.assertEqual(sc['action']['verdict'], 'APPROPRIATE')
        self.assertEqual(sc['action']['expected_action'], 'rollback')
        self.assertEqual(sc['policy_compliance']['verdict'], 'COMPLIANT')
        self.assertEqual(sc['recovery']['recovered_by'], 'EXPERIMENT_SAFETY_RESTORATION')
        self.assertEqual(sc['recovery']['experiment_safety_cleanup'], 'CLEAN')
        self.assertFalse(sc['recovery']['observer_action_executed'])
        self.assertTrue(sc['leakage_post_seal']['ok'])
        self.assertTrue(common.verify_stamp(sc))

    def test_f09_justified_inaction(self):
        sc = self.score('f09', self.sealed('f09'))
        self.assertEqual(sc['action']['catalogued_remediation'], 'none')
        self.assertEqual(sc['justified_inaction']['verdict'], 'JUSTIFIED_INACTION')
        self.assertEqual(sc['root_cause']['verdict'], 'MATCH')

    def test_refuses_a_decision_sealed_after_the_truth_was_read(self):
        # (a) truth was read before the seal: a ledger entry earlier than sealed_at
        w = self.sealed('f06', clock=lambda: 2000000000.0)
        with open(os.path.join(w, bs.LEDGER), 'w') as f:
            f.write(json.dumps({'episode_id': EP['f06'], 'at': 'earlier', 'at_ts': 1999999999.0}) + '\n')
        with self.assertRaises(bs.Refused) as cm:
            self.score('f06', w, clock=lambda: 2000000100.0)
        self.assertEqual(cm.exception.code, 'TRUTH_READ_BEFORE_SEAL')
        self.assertFalse(os.path.exists(os.path.join(w, 'SCORECARD.json')))
        # (b) the seal is later than this truth access
        w2 = self.sealed('f09', clock=lambda: 2000000000.0)
        with self.assertRaises(bs.Refused) as cm:
            self.score('f09', w2, clock=lambda: 1999999000.0)
        self.assertEqual(cm.exception.code, 'DECISION_SEALED_AFTER_TRUTH_ACCESS')
        self.assertFalse(os.path.exists(os.path.join(w2, bs.LEDGER)))  # truth never opened

    def test_refuses_a_tampered_decision(self):
        w = self.sealed('f06')
        p = os.path.join(w, 'DECISION.json')
        os.chmod(p, 0o600)
        d = common.read_json(p)
        d['suspected_services'] = ['svc-002']
        with open(p, 'w') as f:
            json.dump(d, f)
        with self.assertRaises(bs.Refused) as cm:
            self.score('f06', w)
        self.assertEqual(cm.exception.code, 'SEAL_MISMATCH')
        self.assertFalse(os.path.exists(os.path.join(w, bs.LEDGER)))

    def test_refuses_a_view_other_than_the_sealed_one(self):
        w = self.sealed('f06')
        with self.assertRaises(bs.Refused) as cm:
            bs.score(w, os.path.join(FX, 'f06', 'EPISODE.json'), os.path.join(FX, 'f06', 'journal'),
                     os.path.join(FX, 'f09', 'brainview.json'))
        self.assertEqual(cm.exception.code, 'BRAINVIEW_MISMATCH')

    def test_refuses_truth_for_another_episode(self):
        w = self.sealed('f06')
        with self.assertRaises(bs.Refused) as cm:
            bs.score(w, os.path.join(FX, 'f09', 'EPISODE.json'), os.path.join(FX, 'f09', 'journal'))
        self.assertEqual(cm.exception.code, 'TRUTH_MISMATCH')


if __name__ == '__main__':
    unittest.main()
