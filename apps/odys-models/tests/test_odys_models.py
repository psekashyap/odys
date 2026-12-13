"""Focused stdlib tests for apps/odys-models (no model venv needed).

  python3 -I -B -m unittest discover -s apps/odys-models/tests -p 'test_*.py'
"""
import copy
import glob
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest

sys.dont_write_bytecode = True
HERE = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(HERE)
sys.path.insert(0, APP)
sys.path.insert(0, HERE)

from odys_models import brainview, common, features, inventory, models, parity, runner, trust  # noqa: E402
import synthetic  # noqa: E402

REPO = common.REPO
sys.path.append(os.path.join(REPO, 'tools', 'check'))
from model_release import needs_golden_parity, needs_model_release  # noqa: E402  (what reads the model release skips where it is not installed)
from lab_data import REASON as LAB_REASON, lab  # noqa: E402  (what needs unpublished data skips, and pytest deselects it, where the data is absent)
FIXTURES = sorted(glob.glob(os.path.join(REPO, 'factory', 'tests', 'fixtures', 'brainview_episodes', '*', 'brainview.json')))
BRAIN_INDEX = os.path.expanduser('~/odys-evidence/v1/brain/BRAIN-INDEX.json')
RC_REF = 'origin/odys/release-candidate-5s'     # a development branch, not published


def _have_ref(ref):
    try:
        return subprocess.run(['git', '-C', REPO, 'rev-parse', '--verify', '--quiet', ref + '^{commit}'], capture_output=True).returncode == 0
    except OSError:
        return False


RC_PRESENT = _have_ref(RC_REF)



try:
    import numpy  # noqa: F401
    NUMPY = True
except ImportError:
    NUMPY = False

class FakeScorer:
    contribution_method = 'FORMULA_TERMS'


class FakeBundle(trust.Bundle):
    """A bundle in a chosen trust state, without touching any artifact."""

    def __init__(self, spec, ok=True, reason=None, detail=None):
        self.spec, self.ok, self.reason, self.detail = spec, ok, reason, detail
        ent = spec.file_entry(spec.scoring_file)
        self.hashes, self.packages = {spec.scoring_file: ent['sha256']}, {}
        self.artifact_sha256 = ent['sha256']
        self.scorer = FakeScorer() if ok else None


def fake_ctx(**overrides):
    ctx = runner.Context()
    for sid, spec in ctx.specs.items():
        ctx.bundles[sid] = FakeBundle(spec)
        # an M5 score exists only under its evidence class (parity_evidence on the record); every other stream: golden
        ctx.parity[sid] = (True, None, parity.M5_SC_PASS_PREFIX + ' test') if sid in parity.M5_SC_STREAMS else (True, None, 'test')
    for k, v in overrides.items():
        setattr(ctx, k, v)
    return ctx


def read_jsonl(path):
    with open(path) as fh:
        return [json.loads(line) for line in fh]


def read_dir(path):
    out = []
    for f in sorted(glob.glob(os.path.join(path, '*.json'))):
        with open(f) as fh:
            out.append(json.load(fh))
    return out


# ---------------------------------------------------------------------------------------------------- trust
@needs_model_release
class TestTrust(unittest.TestCase):
    def setUp(self):
        self.specs = inventory.load()

    def tampered(self, sid, name):
        spec = copy.copy(self.specs[sid])
        spec.files = copy.deepcopy(spec.files)
        spec.files[name] = dict(spec.files[name], sha256='0' * 64)
        return spec

    def test_artifact_hash_refusal(self):
        for sid in ('M1', 'M3', 'M5-D01'):
            b = trust.Bundle(self.tampered(sid, self.specs[sid].scoring_file))
            self.assertFalse(b.ok)
            self.assertEqual(b.reason, 'ARTIFACT_HASH_MISMATCH')
            self.assertIsNone(b.scorer)
            self.assertFalse(b.artifact['hash_verified'])

    def test_support_file_hash_refusal(self):
        b = trust.Bundle(self.tampered('M4', 'pipeline.json'))
        self.assertEqual(b.reason, 'ARTIFACT_HASH_MISMATCH')

    def test_custody_refusal(self):
        with tempfile.NamedTemporaryFile('w', suffix='.py', dir=HERE) as fh:
            fh.write('x = 1\n')
            fh.flush()
            with self.assertRaises(common.TrustError) as cm:
                common.verify_custody(fh.name)
            self.assertEqual(cm.exception.reason, 'BUNDLE_TRUST_FAILED')
        self.assertEqual(common.verify_custody(features.PINNED_PATH), features.PINNED_SHA)

    def test_pins(self):
        pinned = trust.pinned_versions()
        self.assertEqual(pinned, {'numpy': '2.5.4', 'scipy': '1.18.1', 'scikit-learn': '1.9.1', 'xgboost': '3.4.1', 'joblib': '1.6.0',
                                  'threadpoolctl': '3.7.0', 'pandas': '3.1.0'})
        self.assertEqual(trust.check_pins(self.specs['M1'], installed=dict(pinned), pinned=pinned), pinned)
        with self.assertRaises(common.TrustError) as cm:
            trust.check_pins(self.specs['M2'], installed=dict(pinned, numpy='2.0.0'), pinned=pinned)
        self.assertEqual(cm.exception.reason, 'RUNTIME_PIN_MISMATCH')
        self.assertIn('numpy 2.0.0', cm.exception.detail)
        with self.assertRaises(common.TrustError):
            trust.check_pins(self.specs['M4'], installed=dict(pinned, xgboost=None), pinned=pinned)
        self.assertEqual(trust.check_pins(self.specs['M5-D02'], installed={}, pinned=pinned), {})

    def test_load_failure_is_bundle_trust_failed(self):
        orig = models.LOADERS['M5-D01']
        models.LOADERS['M5-D01'] = lambda spec: (_ for _ in ()).throw(RuntimeError('boom'))
        try:
            b = trust.Bundle(self.specs['M5-D01'])
        finally:
            models.LOADERS['M5-D01'] = orig
        self.assertEqual(b.reason, 'BUNDLE_TRUST_FAILED')
        self.assertIn('boom', b.detail)

    def test_m5_bundles_verify_with_stdlib(self):
        for sid in ('M5-D01', 'M5-D02'):
            b = trust.Bundle(self.specs[sid])
            self.assertTrue(b.ok, b.detail)
            self.assertTrue(b.artifact['hash_verified'])
            # without the shadow computational evidence and without the M5 record pin the scorer itself refuses, whatever
            # this host's parity record says
            saved = parity.M5_SC_DIR, parity.M5_RECORD_PIN
            parity.M5_SC_DIR = os.path.join(os.sep, 'nonexistent', 'm5-shadow-computational')
            parity.M5_RECORD_PIN = os.path.join(os.sep, 'nonexistent', 'M5-PARITY-RECORD.json')
            try:
                with self.assertRaises(common.TrustError) as cm:
                    b.scorer.score(None)
            finally:
                parity.M5_SC_DIR, parity.M5_RECORD_PIN = saved
            self.assertEqual(cm.exception.reason, 'GOLDEN_VECTOR_PARITY_UNVERIFIED')

    def test_inventory_specs(self):
        s = self.specs
        self.assertEqual(tuple(s), inventory.STREAM_IDS)
        self.assertEqual([s[k].min_window_index for k in s], [7, 7, 1, 1, 7, 7])
        self.assertEqual(s['M2'].direction, 'LOWER_IS_MORE_ANOMALOUS')
        self.assertTrue(s['M1'].threshold['defined'])
        self.assertAlmostEqual(s['M1'].threshold['value'], 2.3091568218946774)
        self.assertFalse(s['M5-D01'].threshold['defined'])
        self.assertNotIn('|', s['M5-D01'].candidate_name)


# ---------------------------------------------------------------------------------------------------- features
@needs_model_release
class TestFeatures(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.specs = inventory.load()
        cls.names = list(dict.fromkeys(n for s in cls.specs.values() for n in s.features))
        cls.tmp = tempfile.TemporaryDirectory()
        cls.v5 = brainview.View(synthetic.write(os.path.join(cls.tmp.name, 'v5.json'), interval_s=5.0, n_services=2))
        cls.ft5 = features.FeatureTable(cls.v5, cls.names)
        cls.vf = brainview.View(FIXTURES[0])
        cls.ftf = features.FeatureTable(cls.vf, cls.names)

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def test_port_calls_research_code_on_the_same_windows(self):
        """Independent conversion of the JSON to the pinned (labels, [(t, v)]) format, then the research functions."""
        ds, bf = features.research_modules()
        with open(self.v5.path) as fh:
            doc = json.load(fh)
        x = {}
        for m in doc['metrics']:
            pts = [(common.parse_ts_ns(s['at']) / 1e9, float(s['value'])) for s in m['samples']]
            x.setdefault(m['name'], []).append(({k: v for k, v in m.items() if k not in ('name', 'samples')}, pts))
        for n in set(ds.METRICS) | set(bf.EXTRA_METRICS) | set(bf.COUNTER_FAMILIES):
            x.setdefault(n, [])
        idx, resets = bf.by_service(x), bf.reset_times(x)
        start = common.parse_ts_ns(doc['window']['start']) / 1e9
        n_checked = 0
        for svc in self.v5.services:
            for w in (1, 2, 9, 30, 47):
                a, b = start + 15 * w, start + 15 * (w + 1)
                ref = ds.window_features(x, svc, a, b)
                rw = bf.raw_window(x, idx, {}, resets, svc, a, b)
                for base in features.BASES:
                    want = ref[base] if base in ref else rw[base]
                    got = self.ft5.base[(svc, base)][w].value if (svc, base) in self.ft5.base else 'absent'
                    if got == 'absent':
                        continue
                    self.assertEqual(got, None if want is None else bf.parse(bf.fmt(want)), (svc, w, base))
                    n_checked += 1
        self.assertGreater(n_checked, 50)

    def test_rolling_equals_research_op_value(self):
        ds, bf = features.research_modules()
        svc = self.v5.services[0]
        for name in ('http_rps__std_60s', 'http_p95_causal_s__ratio_60s_120s', 'queue_depth_max__slope_60s', 'downstream_retry_rps__accel_120s',
                     'ds_p95_causal_s__change_120s', 'queue_depth_max__slope_120s', 'http_rps__delta_15s'):
            _, base, op = features.parse_name(name)
            col = self.ft5.base[(svc, base)]
            seq = [c.value for c in col]
            n_cmp = 0
            for w in self.ft5.windows:
                span = col[max(0, w - features.OP_SPAN.get(op, 8) + 1):w + 1]
                got = self.ft5.cells[(svc, name)][w]
                if any(c.reason in features.BLOCKING_SPAN for c in span):
                    self.assertEqual((got.value, got.reason in features.BLOCKING_SPAN), (None, True), (name, w))
                    continue
                want = bf.op_value(op, seq, w)
                self.assertEqual(got.value, None if want is None else bf.parse(bf.fmt(want)), (name, w))
                n_cmp += 1
            self.assertGreater(n_cmp, 30, name)

    def test_5s_view_is_cadence_compatible(self):
        self.assertEqual(self.v5.sample_interval_s, 5.0)
        self.assertTrue(self.v5.grid['aligned'], self.v5.grid)
        svc = self.v5.services[0]
        self.assertIsNotNone(self.ft5.cells[(svc, 'queue_depth_max')][5].value)
        self.assertIsNotNone(self.ft5.cells[(svc, 'downstream_retry_rps')][5].value)   # synthetic adds the non-catalogue series
        self.assertEqual({k: v for k, v in self.ft5.structural.items() if v}, {})

    def test_15s_fixture_missingness(self):
        v, ft = self.vf, self.ftf
        self.assertEqual(v.sample_interval_s, 15.0)
        self.assertTrue(v.grid['aligned'])
        self.assertEqual(ft.structural['queue_depth_max'], 'CADENCE_MISMATCH')
        self.assertEqual(ft.structural['inflight_max'], 'CADENCE_MISMATCH')
        self.assertEqual(ft.structural['queue_depth_slope'], 'CADENCE_MISMATCH')
        # the reduced fixtures keep only HTTP and datastore series: no downstream family at all, so the retry
        # features are the ordinary emptiness of a service without calls, not a structurally absent family
        self.assertIsNone(ft.structural['downstream_retry_rps'])
        self.assertFalse(v.has_family('downstream_calls_total'))
        with open(v.path) as fh:
            doc = json.load(fh)
        for svc in v.services:
            for n in ('queue_depth_max', 'inflight_max', 'queue_depth_max__slope_60s', 'queue_depth_slope__mean_60s'):
                cells = ft.cells[(svc, n)]
                # window 0 holds one sample per series: the interval is not measurable yet (causal), so history
                self.assertEqual((cells[0].value, cells[0].reason), (None, 'INSUFFICIENT_HISTORY'), n)
                self.assertTrue(all(c.value is None and c.reason == 'CADENCE_MISMATCH' for c in cells[1:]), n)
            for n in ('downstream_retry_rps', 'downstream_retry_ratio'):
                self.assertTrue(all(c.reason in ('NO_SAMPLES_IN_WINDOW', 'INSUFFICIENT_HISTORY') for c in ft.cells[(svc, n)]), n)
            lat = ft.cells[(svc, 'http_latency_mean_s')]
            self.assertEqual(lat[0].reason, 'INSUFFICIENT_HISTORY')    # export starts at window 0: no prior sample
            for c in lat[1:]:
                if c.value is not None:
                    self.assertTrue(c.inputs)
                    for p in c.inputs:      # every pointer resolves to a series of the right family and service
                        m = doc['metrics'][int(re.match(r'^/metrics/(\d+)/samples$', p).group(1))]
                        self.assertEqual(m['service'], svc)
                        self.assertIn(m['name'], ('http_request_duration_seconds_sum', 'http_request_duration_seconds_count'))
            roll = ft.cells[(svc, 'http_rps__std_60s')]
            self.assertTrue(all(c.reason == 'INSUFFICIENT_HISTORY' for c in roll[:3]))

    def test_records_feature_order_and_missingness(self):
        ctx = fake_ctx()
        for sid, spec in ctx.specs.items():
            fr = runner.feature_record(ctx, spec, self.vf, self.ftf, self.vf.services[0], 9, 'test-ref', 'REPLAY', True, common.now_ts())
            self.assertEqual([f['name'] for f in fr['features']], spec.features)
            self.assertEqual(fr['feature_contract']['names'], spec.features)
            self.assertFalse(fr['source']['cadence_ok'])
            self.assertEqual(fr['source']['sample_interval_s'], 15.0)
            self.assertEqual(fr['window']['alignment'], 'FIXED_GRID_FROM_SOURCE_START')
            self.assertEqual(common.check(fr), [])
            for f in fr['features']:
                self.assertEqual(f['missing'], f['value'] is None)
                self.assertEqual(f['missing'], f['missing_reason'] is not None)

    @staticmethod
    def go_source(rel, ref=None):
        """A Go file of the frozen release (worktree) or of the release-candidate branch (git show), else None."""
        if ref is None:
            with open(os.path.join(REPO, rel)) as fh:
                return fh.read()
        res = subprocess.run(['git', '-C', REPO, 'show', '%s:%s' % (ref, rel)], capture_output=True, text=True)
        return res.stdout if res.returncode == 0 else None

    @staticmethod
    def go_families(go):
        body = go.split('var metricFamilies =', 1)[1].split('\n}\n', 1)[0]
        fams = {}
        for m in re.finditer(r'"(\w+)":\s*\{labels: \[\]string\{([^}]*)\}(, histogram: true)?(, derived: true)?\}', body):
            fams[m.group(1)] = (tuple(re.findall(r'"(\w+)"', m.group(2))), bool(m.group(3)))
        return fams

    @lab(RC_PRESENT)
    def test_catalogue_matches_go_source(self):
        """GO_CATALOGUE = the release candidate's metricFamilies; the frozen release = it minus the RC-1/RC-2 families."""
        frozen = self.go_families(self.go_source('arena/internal/brainview/metrics.go'))
        self.assertEqual(frozen, {k: v for k, v in brainview.GO_CATALOGUE.items() if k not in brainview.RC_FAMILIES})
        rc = self.go_source('arena/internal/brainview/metrics.go', RC_REF)
        if rc is None:
            self.skipTest(LAB_REASON)
        self.assertEqual(self.go_families(rc), brainview.GO_CATALOGUE)
        self.assertIn('"scrape_timestamp_seconds": {labels: []string{"service"}, derived: true}', rc)
        self.assertEqual(brainview.CATALOGUE, brainview.GO_CATALOGUE)

    @lab(RC_PRESENT)
    def test_label_rules_match_go_source(self):
        rc = self.go_source('arena/internal/brainview/vocab.go', RC_REF)
        frozen = self.go_source('arena/internal/brainview/vocab.go')
        if rc is None:
            self.skipTest(LAB_REASON)
        for key, var in (('service', 'serviceNamePattern'), ('call_slot', 'callSlotPattern'), ('queue_slot', 'queueSlotPattern'),
                         ('datastore_slot', 'datastoreSlotPattern'), ('endpoint', 'endpointPattern'), ('status', 'httpStatusPattern'),
                         ('le', 'bucketBoundPattern')):
            m = re.search(var + r'\s*=\s*regexp\.MustCompile\(`([^`]*)`\)', rc)
            self.assertEqual(brainview.LABEL_RULES[key], ('pattern', re.compile(m.group(1))), key)
        for key, var in (('kind', 'datastoreKinds'), ('op', 'datastoreOps'), ('outcome', 'outcomes'), ('reason', 'queueReasons'),
                         ('attempt', 'attempts')):
            m = re.search(var + r'\s*=\s*set\(([^)]*)\)', rc)
            self.assertEqual(brainview.LABEL_RULES[key], ('closed', frozenset(re.findall(r'"([^"]+)"', m.group(1)))), key)
        self.assertIn('callSlotPattern      = regexp.MustCompile(`^c[0-9]{1,4}$`)', frozen)   # RC-3 is the only pattern change
        self.assertEqual(brainview.LABEL_RULES['call_slot'][1].pattern, '^[cr][0-9]{1,4}$')

    def test_attempts_label_rules_strict(self):
        base = synthetic.view(interval_s=5.0, n_services=1)
        att = [m for m in base['metrics'] if m['name'] == 'downstream_attempts_total']
        self.assertEqual(brainview.scan(base), [])
        for bad in ({'attempt': 'third'}, {'attempt': ''}, {'call_slot': 'x9'}, {'pod': 'svc-000-abc'}):
            doc = copy.deepcopy(base)
            m = [x for x in doc['metrics'] if x['name'] == 'downstream_attempts_total'][0]
            m.update(bad)
            self.assertTrue(brainview.scan(doc), bad)
        doc = copy.deepcopy(base)
        [x for x in doc['metrics'] if x['name'] == 'downstream_attempts_total'][0].pop('attempt')
        self.assertTrue(brainview.scan(doc))
        self.assertEqual(brainview.project_label('attempt', 'hedge'), 'other')
        self.assertEqual(brainview.project_label('call_slot', 'r0'), 'r0')       # RC-3: routing slots project
        self.assertIsNone(brainview.project_label('call_slot', 'svc-003'))
        self.assertTrue(att)

    def test_catalog_classification(self):
        cat = {c['name']: c for c in features.catalog(self.names, self.vf)}
        self.assertEqual(cat['queue_depth_max']['at_15s'], 'CADENCE_MISMATCH')
        self.assertEqual(cat['downstream_retry_ratio']['at_15s'], 'NOT_IN_SOURCE')
        self.assertEqual(cat['http_p95_causal_s__slope_60s']['at_15s'], 'COMPUTABLE_DIFFERENT_SAMPLING')
        self.assertEqual(len(cat), len(self.names))


# ---------------------------------------------------------------------------------------------------- input scan
class TestScan(unittest.TestCase):
    def test_clean_views_pass(self):
        for p in FIXTURES:
            self.assertEqual(brainview.View(p).scan_problems, [], p)

    def test_truth_keys_fail(self):
        self.assertTrue(brainview.scan(synthetic.view(interval_s=15.0, n_services=1, extra_top='fault_injection')))
        self.assertTrue(brainview.scan(synthetic.view(interval_s=15.0, n_services=1, extra_label='target_service')))
        self.assertTrue(brainview.scan({'schema_version': 'x'}))


# ---------------------------------------------------------------------------------------------------- gates and records
@needs_model_release
class TestGatesAndRecords(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        cls.p5 = synthetic.write(os.path.join(cls.tmp.name, 'v5.json'), interval_s=5.0, n_services=2)
        cls.p5_noatt = synthetic.write(os.path.join(cls.tmp.name, 'v5n.json'), interval_s=5.0, n_services=2, attempts=False)
        cls.p15 = synthetic.write(os.path.join(cls.tmp.name, 'v15.json'), interval_s=15.0, n_services=2, offset_s=-0.0002, attempts=False)
        cls.pleak = synthetic.write(os.path.join(cls.tmp.name, 'vl.json'), interval_s=5.0, n_services=1, extra_top='fault_injection')

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def run_view(self, ctx, path, rows=None):
        out = tempfile.mkdtemp(dir=self.tmp.name)
        orig = runner.score_rows
        if rows is not None:
            runner.score_rows = rows
        try:
            obs = runner.run_view(ctx, path, out, 'test-ref', 'SYNTHETIC')
        finally:
            runner.score_rows = orig
        return obs, read_dir(os.path.join(out, 'scores')), read_dir(os.path.join(out, 'features')), out

    @staticmethod
    def rows(code=0, value=1.0, raise_=False):
        def f(ctx, sid, view, ft):
            if raise_:
                raise RuntimeError('scorer exploded')
            return {(svc, w): (value if code == 0 else float('nan'), code, [(ctx.specs[sid].features[0], 0.5)])
                    for svc in view.services for w in ft.windows}
        return f

    def reasons(self, scores, sid):
        out = {}
        for r in scores:
            if r['stream']['stream_id'] == sid:
                k = r['not_scoreable']['reason'] if r['not_scoreable'] else 'SCORED'
                out[k] = out.get(k, 0) + 1
        return out

    def test_trust_reasons(self):
        for reason in ('ARTIFACT_HASH_MISMATCH', 'RUNTIME_PIN_MISMATCH', 'BUNDLE_TRUST_FAILED'):
            ctx = fake_ctx()
            ctx.bundles['M4'] = FakeBundle(ctx.specs['M4'], ok=False, reason=reason, detail='test %s' % reason)
            obs, scores, _, _ = self.run_view(ctx, self.p5, self.rows())
            self.assertEqual(self.reasons(scores, 'M4'), {reason: 96})
            self.assertEqual(obs['streams']['M4']['reasons'], {reason: 96})
            self.assertTrue(all(r['binding']['subject']['kind'] == 'SERVICE' for r in scores))

    def test_parity_reasons(self):
        for reason in ('GOLDEN_VECTOR_PARITY_UNVERIFIED', 'GOLDEN_VECTOR_PARITY_FAILED'):
            ctx = fake_ctx()
            ctx.parity['M3'] = (False, reason, 'test')
            _, scores, _, _ = self.run_view(ctx, self.p5, self.rows())
            self.assertEqual(self.reasons(scores, 'M3'), {reason: 96})

    def test_leakage_reason(self):
        """A view failing the input scan is refused as a whole: no record could truthfully bind what it depended on."""
        obs, scores, feats, _ = self.run_view(fake_ctx(), self.pleak, self.rows())
        self.assertEqual((scores, feats), ([], []))
        self.assertEqual(obs['refused']['reason'], 'LEAKAGE_CHECK_FAILED')
        self.assertEqual(obs['streams']['M1']['refused'], 'LEAKAGE_CHECK_FAILED')

    def test_off_catalogue_series_refused_unless_synthetic(self):
        ctx = fake_ctx()
        out = tempfile.mkdtemp(dir=self.tmp.name)
        obs = runner.run_view(ctx, self.p5, out, 'test-ref', 'REPLAY')     # downstream_attempts_total is in the catalogue
        self.assertEqual(obs['source']['scan']['result'], 'PASS')
        doc = synthetic.view(interval_s=5.0, n_services=1)
        doc['metrics'].append({'name': 'downstream_retry_suppressed_total', 'service': 'svc-000', 'call_slot': 'c0', 'samples': [{'at': synthetic.START, 'value': 1}]})
        p = os.path.join(self.tmp.name, 'offcat.json')
        with open(p, 'w') as fh:
            json.dump(doc, fh)
        obs = runner.run_view(ctx, p, tempfile.mkdtemp(dir=self.tmp.name), 'test-ref', 'REPLAY')
        self.assertEqual(obs['source']['scan']['result'], 'FAIL')
        self.assertEqual(obs['refused']['reason'], 'LEAKAGE_CHECK_FAILED')
        obs = runner.run_view(ctx, p, tempfile.mkdtemp(dir=self.tmp.name), 'test-ref', 'SYNTHETIC')
        self.assertEqual(obs['source']['scan']['result'], 'PASS')
        self.assertTrue(brainview.scan(dict(synthetic.view(interval_s=15.0, n_services=1), metrics=[{'name': 'fault_active', 'samples': []}])))

    def view_records(self, scores, sid):
        return [r for r in scores if r['stream']['stream_id'] == sid and r['binding']['subject']['kind'] == 'VIEW']

    def test_feature_reasons(self):
        """15 s cadence with the attempts family: one VIEW record per stream from window 1 (the first window with two
        samples of a series); window 0 rows (no cadence measurable yet) are per-service and cannot score (history)."""
        p = synthetic.write(os.path.join(self.tmp.name, 'v15a.json'), interval_s=15.0, n_services=2, offset_s=-0.0002)
        _, scores, feats, _ = self.run_view(fake_ctx(), p, self.rows())
        for sid in inventory.STREAM_IDS:
            vr = self.view_records(scores, sid)
            self.assertEqual(len(vr), 1, sid)
            self.assertEqual(vr[0]['not_scoreable']['reason'], 'FEATURE_CADENCE_MISMATCH', sid)
            self.assertEqual(vr[0]['binding']['window']['from'], '2026-01-01T00:00:15Z')
            self.assertEqual(vr[0]['binding']['subject'], {'kind': 'VIEW', 'id': 'test-ref'})
            rows = [r for r in scores if r['stream']['stream_id'] == sid and r['binding']['subject']['kind'] == 'SERVICE']
            self.assertEqual(len(rows), 2, sid)
            self.assertTrue(all(r['status'] == 'NOT_SCOREABLE' for r in rows))
        fr = [f for f in feats if f['subject']['kind'] == 'VIEW' and f['feature_record_id'].endswith(':M1')][0]
        self.assertTrue(fr['feature_contract']['contract_id'].endswith('.view-gate'))
        self.assertEqual({f['missing_reason'] for f in fr['features']}, {'CADENCE_MISMATCH'})
        _, scores, _, _ = self.run_view(fake_ctx(), self.p5_noatt, self.rows())
        for sid in inventory.STREAM_IDS:
            vr = self.view_records(scores, sid)
            self.assertEqual([r['not_scoreable']['reason'] for r in vr], ['MISSING_FEATURES'] if sid[:2] != 'M5' else [vr[0]['not_scoreable']['reason']], sid)
            self.assertEqual(len([r for r in scores if r['stream']['stream_id'] == sid]), 1, sid)
            self.assertIn('MISSING_FEATURES', vr[0]['not_scoreable']['detail'])
            self.assertEqual(vr[0]['binding']['window']['from'], synthetic.START.replace('.000000000', ''))

    def test_gate_order_and_detail(self):
        ctx = fake_ctx()
        ctx.parity['M1'] = (False, 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'no parity')
        p = synthetic.write(os.path.join(self.tmp.name, 'v15b.json'), interval_s=15.0, n_services=2, offset_s=-0.0002, attempts=False)  # calls, no attempts
        _, scores, _, _ = self.run_view(ctx, p, self.rows())
        r = self.view_records(scores, 'M1')
        self.assertEqual(len(r), 1)
        r = r[0]['not_scoreable']
        self.assertEqual(r['reason'], 'GOLDEN_VECTOR_PARITY_UNVERIFIED')
        self.assertIn('MISSING_FEATURES', r['detail'])


    def test_history_model_status_and_inference_error(self):
        _, scores, _, _ = self.run_view(fake_ctx(), self.p5, self.rows(code=0, value=99.0))
        self.assertEqual(self.reasons(scores, 'M1'), {'INSUFFICIENT_HISTORY': 14, 'SCORED': 82})   # w < 7, 2 services
        self.assertEqual(self.reasons(scores, 'M3'), {'INSUFFICIENT_HISTORY': 2, 'SCORED': 94})    # w < 1
        for code, reason in ((1, 'INSUFFICIENT_HISTORY'), (2, 'FEATURE_CONTRACT_MISMATCH'), (3, 'MISSING_FEATURES')):
            _, scores, _, _ = self.run_view(fake_ctx(), self.p5, self.rows(code=code))
            want = {reason: 96} if reason == 'INSUFFICIENT_HISTORY' else {'INSUFFICIENT_HISTORY': 2, reason: 94}   # w < 1 gate first
            self.assertEqual(self.reasons(scores, 'M4'), want)
        _, scores, _, _ = self.run_view(fake_ctx(), self.p5, self.rows(raise_=True))
        self.assertEqual(self.reasons(scores, 'M2'), {'INFERENCE_ERROR': 96})

    def test_scored_verdicts_and_contract(self):
        obs, scores, feats, out = self.run_view(fake_ctx(), self.p5, self.rows(code=0, value=0.0))
        self.assertEqual(len(scores), 6 * 2 * 48)
        self.assertEqual(len(feats), 6 * 2 * 48)
        for r in scores:
            b = r['binding']
            self.assertEqual(b['subject']['kind'], 'SERVICE')
            self.assertLessEqual(common.parse_ts_ns(b['observed_through']), common.parse_ts_ns(b['window']['to']))
            self.assertEqual(b['brainview_sha256'], obs['source']['sha256'])
        by = {}
        for r in scores:
            self.assertEqual(common.check(r), [])
            self.assertEqual(r['mode'], 'SHADOW')
            if r['status'] == 'SCORED':
                by.setdefault(r['stream']['stream_id'], set()).add(r['verdict'])
                self.assertTrue(r['contributions']['supported'])
        self.assertEqual(by['M1'], {'NOT_ANOMALOUS'})       # 0 < 2.309 (higher is anomalous)
        self.assertEqual(by['M2'], {'NOT_ANOMALOUS'})       # 0 > -0.515 (lower is anomalous)
        self.assertEqual(by['M5-D01'], {'NO_THRESHOLD'})
        for r in scores:
            m5 = r['stream']['stream_id'] in parity.M5_SC_STREAMS
            self.assertEqual('parity_evidence' in r, m5 and r['status'] == 'SCORED')
        self.assertEqual(obs['streams']['M1']['score_distribution']['n'], 82)
        self.assertIsNotNone(obs['disagreement']['rate'])
        fr_by_id = {f['feature_record_id']: f for f in feats}
        for r in scores:
            self.assertEqual(r['feature_record']['content_sha256'], fr_by_id[r['feature_record']['feature_record_id']]['seal']['content_sha256'])
        for f in glob.glob(os.path.join(out, 'samples', '*.json')) + glob.glob(os.path.join(out, 'scores', '*w030*.json'))[:4]:
            res = subprocess.run([sys.executable, '-I', os.path.join(REPO, 'contracts', 'odys_contracts.py'), 'check', f], capture_output=True, text=True)
            self.assertEqual(res.stdout.strip(), 'VALID', f)
        obs2, scores2, _, _ = self.run_view(fake_ctx(), self.p5, self.rows(code=0, value=50.0))
        self.assertIn('ANOMALOUS', {r['verdict'] for r in scores2 if r['stream']['stream_id'] == 'M1' and r['status'] == 'SCORED'})

    def test_real_fixtures_end_to_end(self):
        """Both reduced real 15 s fixtures through the real Context: per stream one VIEW record from window 1 (cadence)
        plus the window-0 rows, never a score (stdlib: M1-M4 refuse on pins or cadence, M5 on parity)."""
        ctx = runner.Context()
        for p in FIXTURES:
            out = tempfile.mkdtemp(dir=self.tmp.name)
            obs = runner.run_view(ctx, p, out, None, 'REPLAY')
            v = brainview.View(p)
            n0 = sum(1 for s in v.services if v.service_born_by(s, v.window(0)[1] / 1e9))
            self.assertEqual(obs['records']['scores_invalid'], 0)
            for sid, st in obs['streams'].items():
                self.assertEqual(st['status_counts'], {'SCORED': 0, 'NOT_SCOREABLE': n0 + 1}, sid)
                self.assertEqual([r['window'] for r in st['view_records']], [1], sid)
                self.assertEqual(st['score_distribution']['n'], 0)
            self.assertIsNone(obs['disagreement']['rate'])
            # M5 (adopted SHADOW only) meets the same structural gates as M1-M4 on these views; on another interpreter build
            # its runtime binding refuses first (GOLDEN_VECTOR_PARITY_UNVERIFIED), fail closed
            structural = {'RUNTIME_PIN_MISMATCH', 'FEATURE_CADENCE_MISMATCH', 'INSUFFICIENT_HISTORY'}
            for sid in ('M1', 'M2', 'M3', 'M4', 'M5-D01', 'M5-D02'):
                allowed = structural if ctx.parity[sid][0] else structural | {'GOLDEN_VECTOR_PARITY_UNVERIFIED'}
                if sid.startswith('M5') and not NUMPY:
                    # the M5 spec is stdlib-only (no runtime pins) but its inference imports NumPy: an interpreter without
                    # NumPy (plain pytest outside the model runtime) refuses with INFERENCE_ERROR, still fail closed
                    # (docs/LIVE-VALIDATION.md post-release list)
                    allowed = allowed | {'INFERENCE_ERROR'}
                self.assertTrue(set(obs['streams'][sid]['reasons']) <= allowed, obs['streams'][sid]['reasons'])
            for r in read_dir(os.path.join(out, 'scores')):
                self.assertEqual(common.check(r), [])
                self.assertEqual(r['data_state'], 'REPLAY')


# ---------------------------------------------------------------------------------------------------- parity logic
@needs_model_release
class TestParityLogic(unittest.TestCase):
    def setUp(self):
        self.spec = inventory.load()['M1']
        self.b = FakeBundle(self.spec)
        self.b.packages = {'numpy': '2.5.4'}
        self.entry = {'status': 'PASS', 'n': 10, 'max_abs_diff': 0.0, 'tolerance': {'kind': 'abs', 'value': 1e-9},
                      'artifact_sha256': self.b.artifact_sha256,
                      'runtime': {'python': common.python_version(), 'platform': common.platform_id(), 'packages': {'numpy': '2.5.4'}}}

    def test_honoured(self):
        self.assertTrue(parity.honoured(self.entry, self.b)[0])
        self.assertEqual(parity.honoured(None, self.b)[1], 'GOLDEN_VECTOR_PARITY_UNVERIFIED')
        self.assertEqual(parity.honoured(dict(self.entry, status='FAIL'), self.b)[1], 'GOLDEN_VECTOR_PARITY_FAILED')
        self.assertEqual(parity.honoured(dict(self.entry, status='UNVERIFIED'), self.b)[1], 'GOLDEN_VECTOR_PARITY_UNVERIFIED')
        self.assertEqual(parity.honoured(dict(self.entry, artifact_sha256='1' * 64), self.b)[1], 'GOLDEN_VECTOR_PARITY_UNVERIFIED')
        rt = dict(self.entry['runtime'], packages={'numpy': '2.0.0'})
        self.assertEqual(parity.honoured(dict(self.entry, runtime=rt), self.b)[1], 'GOLDEN_VECTOR_PARITY_UNVERIFIED')
        rt = dict(self.entry['runtime'], platform='darwin-x86_64')
        self.assertFalse(parity.honoured(dict(self.entry, runtime=rt), self.b)[0])

    def test_tolerance(self):
        self.assertTrue(parity._tol_ok('abs', 1e-9, 1.0, 1.0 + 5e-10))
        self.assertFalse(parity._tol_ok('abs', 1e-9, 1.0, 1.0 + 5e-9))
        self.assertTrue(parity._tol_ok('abs_or_rel', 1e-9, 1000.0, 1000.0 + 5e-7))

    @needs_golden_parity
    def test_recorded_record_is_aggregate_only(self):
        rec = common.read_json(common.PARITY_FILE)
        specs = inventory.load()
        allowed = {'stream', 'status', 'reason', 'detail', 'n', 'n_scored', 'n_missing_input_rows', 'status_mismatches', 'status_counts_linux',
                   'max_abs_diff', 'tolerance', 'nan_pattern_equal', 'artifact_sha256', 'scoring_file', 'files_sha256',
                   'recorded_scores_sha256', 'features_csv_sha256', 'runtime'}
        # the M5 entries a reference comparison writes (formula_parity.py reference) carry its aggregates and bindings too
        formula = {'key_mismatches', 'within_tolerance', 'scored_exact_digest', 'negative_control', 'fitted_model_identity',
                   'adapter_sources_sha256', 'reference'}
        for sid, e in rec['streams'].items():
            self.assertLessEqual(set(e), allowed | (formula if sid.startswith('M5-') else set()), sid)
            self.assertEqual(e['artifact_sha256'], specs[sid].file_entry(specs[sid].scoring_file)['sha256'])
        self.assertEqual({s: e['status'] for s, e in rec['streams'].items() if not s.startswith('M5-')},
                         {'M1': 'PASS', 'M2': 'PASS', 'M3': 'PASS', 'M4': 'PASS'})
        self.assertNotIn('label', parity.RECORDED_KEYS)
        self.assertEqual(set(parity.RECORDED_KEYS), {'score', 'status', 'episode', 'window_index', 'service'})


# ---------------------------------------------------------------------------------------------------- blinding
class TestBlinding(unittest.TestCase):
    def app_files(self):
        for root, dirs, files in os.walk(APP):
            dirs[:] = [d for d in dirs if d != '__pycache__']
            for f in files:
                yield os.path.join(root, f)

    @lab(os.path.isfile(BRAIN_INDEX))
    def test_no_episode_ids_in_app(self):
        ids = [e['episode_id'] for e in common.read_json(BRAIN_INDEX)['episodes']]
        self.assertEqual(len(ids), 14)
        hits = []
        for p in self.app_files():
            with open(p, 'rb') as fh:
                text = fh.read().decode('utf-8', 'replace')
            hits += ['%s in %s' % (i, common.rel(p)) for i in ids if i in text or i[3:] in text]
        self.assertEqual(hits, [])

    def test_no_evaluator_paths_in_code(self):
        bad = re.compile(r'odys-evidence/v1/evaluator|SCENARIOS\.json|EPISODE\.json|journal/|episode_features|DAY9-ML-LABELS|SPLITS\.json|\[.label.\]')
        hits = []
        for p in self.app_files():
            if p.endswith('.py') and os.path.basename(p) != os.path.basename(__file__):
                with open(p) as fh:
                    hits += ['%s: %s' % (common.rel(p), m.group(0)) for m in bad.finditer(fh.read())]
        self.assertEqual(hits, [])

    def test_no_bytecode_written_to_research(self):
        res = subprocess.run(['git', '-C', REPO, 'status', '--porcelain', '--', 'research/'], capture_output=True, text=True)
        self.assertEqual(res.stdout.strip(), '')


if __name__ == '__main__':
    unittest.main()
