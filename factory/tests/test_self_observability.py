"""ODYS self-observability (factory/self_metrics.py, self_traces.py, self_observability.py): passivity, bounded labels,
one trace per incident, conformance, reports, drift, and the alert rules (stdlib + PyYAML for the rules file; synthetic
views, real pipeline run-seq, no model, no network).

    python3 -I -B factory/tests/test_self_observability.py
"""
import contextlib
import glob
import io
import hashlib
import json
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
for p in (REPO, os.path.join(REPO, 'apps', 'odys-cli'), os.path.join(REPO, 'apps', 'odys-brain', 'tests'),
          os.path.join(REPO, 'contracts')):
    if p not in sys.path:
        sys.path.insert(0, p)

from factory import self_metrics as sm, self_observability as so, self_traces as st  # noqa: E402
import pipeline  # noqa: E402
import synth  # noqa: E402

INFRA = os.path.join(REPO, 'infra', 'odys-observability')


def make_pack(root, scenarios=('db', 'deploy')):
    """A SYNTHETIC evidence pack: one Brain view per scenario (apps/odys-brain/tests/synth.py)."""
    os.makedirs(os.path.join(root, 'brain'))
    eps = []
    for i, scen in enumerate(scenarios):
        ep = 'ep-%020x' % (0xb0 + i)
        b = synth.dumps(synth.build(scen))
        b = b if isinstance(b, bytes) else b.encode()
        with open(os.path.join(root, 'brain', ep + '.brainview.json'), 'wb') as fh:
            fh.write(b)
        eps.append({'episode_id': ep, 'file': ep + '.brainview.json', 'brainview_sha256': hashlib.sha256(b).hexdigest(),
                    'bytes': len(b) + i, 'leakage_precheck': 'PASS'})
    with open(os.path.join(root, 'brain', 'BRAIN-INDEX.json'), 'w') as fh:
        json.dump({'schema': 'odys.evidence-pack.brain-index.v1', 'data_state': 'SYNTHETIC', 'episodes': eps}, fh)


def load(path):
    with open(path) as fh:
        return json.load(fh)


def run_pipeline(tmp, name):
    """pipeline.run_seq on the pack, in <tmp>/<name>/run (a post-seal layout: evidence/ beside run/). (rc, run dir).

    No model: the model root is pinned to an empty directory, so score.py exits 3 (artifacts not installed) on every host,
    including one where `odys setup --models` installed them in ~/.odys/models. With them installed the streams would run
    and abstain for another reason (MISSING_FEATURES on these synthetic views), and models/observability.json would carry
    its wall-clock generation time, which no two runs share whether telemetry is on or off."""
    base = os.path.join(tmp, name)
    os.makedirs(os.path.join(base, 'evidence'))
    shutil.copytree(os.path.join(tmp, 'pack', 'brain'), os.path.join(base, 'evidence', 'brain'))
    run = os.path.join(base, 'run')
    no_models = os.path.join(tmp, 'no-model-root')
    os.makedirs(no_models, mode=0o755, exist_ok=True)
    with mock.patch.object(pipeline, 'LOCK', os.path.join(tmp, 'heavy.lock')), contextlib.redirect_stdout(io.StringIO()), \
            mock.patch.dict(os.environ, {'ODYS_MODEL_ROOT': no_models}):
        rc = pipeline.run_seq(os.path.join(base, 'evidence'), run, set(), 'NON_BLIND')
    return rc, run


# what the decision path writes and must keep byte-identical: every file of the run except the logs and the
# non-sealed sidecars that carry wall-clock values, and ODYS's own telemetry
VOLATILE = ('.log',)


def decision_path_files(run):
    out = {}
    for d, subdirs, files in os.walk(run):
        rel = os.path.relpath(d, run)
        if rel.split(os.sep)[0] == so.TELEMETRY_DIR:
            subdirs[:] = []
            continue
        for f in files:
            p = os.path.join(d, f)
            r = os.path.relpath(p, run)
            if f.endswith(VOLATILE) or (f == 'run.json' and '/brain' in '/' + r) or f == 'SUMMARY.brain.json':
                continue
            with open(p, 'rb') as fh:
                out[r] = fh.read()
    return out


def summary_without_wall(run):
    with open(os.path.join(run, 'SUMMARY.brain.json')) as fh:
        doc = json.load(fh)
    for r in doc['episodes']:
        for k in ('models_wall_s', 'brain_wall_s'):
            r.pop(k, None)
    return doc


RUNS = {}


def setUpModule():
    """Three real run-seq runs of the same pack: telemetry off, on, and forced to raise on every call (once per module)."""
    RUNS['tmp'] = tempfile.mkdtemp(prefix='odys-self-obs-')


def tearDownModule():
    shutil.rmtree(RUNS.pop('tmp'), ignore_errors=True)


class Runs(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if 'off' in RUNS:
            for k, v in RUNS.items():
                setattr(cls, k, v)
            return
        cls.tmp = RUNS['tmp']
        make_pack(os.path.join(cls.tmp, 'pack'))
        noop = {'now': lambda: None, 'stage': lambda *a, **k: None, 'flush_run': lambda *a, **k: None}
        with mock.patch.multiple(pipeline.self_obs, **noop):
            cls.rc_off, cls.off = run_pipeline(cls.tmp, 'off')
        so._errors[0] = 0
        cls.rc_on, cls.on = run_pipeline(cls.tmp, 'on')

        def boom(*a, **k):
            raise RuntimeError('telemetry failure')
        before = so._errors[0]
        with mock.patch.multiple(so, _now=boom, _stage=boom, _flush_run=boom):
            cls.rc_raise, cls.raised = run_pipeline(cls.tmp, 'raise')
        cls.swallowed = so._errors[0] - before
        with open(os.path.join(cls.on, so.TELEMETRY_DIR, so.RECORD_FILE)) as fh:
            cls.record = json.load(fh)
        with open(os.path.join(cls.on, so.TELEMETRY_DIR, so.METRICS_FILE)) as fh:
            cls.text = fh.read()
        RUNS.update({k: getattr(cls, k) for k in ('rc_off', 'off', 'rc_on', 'on', 'rc_raise', 'raised', 'swallowed', 'record', 'text')})


class Passivity(Runs):
    def test_a_telemetry_module_that_cannot_load_never_stops_the_pipeline(self):
        import importlib.util
        spec = importlib.util.spec_from_file_location('pipeline_no_telemetry', pipeline.__file__)
        mod = importlib.util.module_from_spec(spec)
        factory_pkg = sys.modules['factory']
        saved = factory_pkg.__dict__.pop('self_observability')     # `from factory import ...` reads the attribute first
        self.addCleanup(setattr, factory_pkg, 'self_observability', saved)
        with mock.patch.dict(sys.modules, {'factory.self_observability': None}):   # its import now raises ImportError
            spec.loader.exec_module(mod)
        self.assertIsNot(mod.self_obs, so)
        self.assertEqual((mod.self_obs.now(), mod.self_obs.stage('governance', None, []), mod.self_obs.flush_run('/x')),
                         (None, None, None))

    def test_a_raising_telemetry_changes_no_decision_record_or_return_value(self):
        """Every hook raises on every call: the run returns the same, and every record and journal it writes is
        byte-identical to the run without telemetry and to the run with it."""
        self.assertEqual(self.rc_off, 0)
        self.assertEqual((self.rc_on, self.rc_raise), (self.rc_off, self.rc_off))
        off, on, raised = (decision_path_files(r) for r in (self.off, self.on, self.raised))
        self.assertTrue(any(k.endswith('decision.json') for k in off) and any(k.endswith('VERDICT.json') for k in off))
        self.assertEqual(sorted(off), sorted(on))
        self.assertEqual(sorted(off), sorted(raised))
        for k in off:
            self.assertEqual(off[k], on[k], k)
            self.assertEqual(off[k], raised[k], k)
        self.assertEqual(summary_without_wall(self.off), summary_without_wall(self.raised))
        self.assertEqual(summary_without_wall(self.off), summary_without_wall(self.on))

    def test_the_failures_were_swallowed_and_counted(self):
        self.assertEqual(self.swallowed, 5)    # now x2, stage x2, flush_run x1
        self.assertFalse(os.path.exists(os.path.join(self.raised, so.TELEMETRY_DIR)))
        self.assertFalse(os.path.exists(os.path.join(self.off, so.TELEMETRY_DIR)))

    def test_the_hooks_never_raise_whatever_they_are_given(self):
        for call in (lambda: so.stage('governance', 'not-a-time', object()), lambda: so.flush_run(None),
                     lambda: so.stage(None, None, None)):
            call()

    def test_flush_writes_only_below_its_own_directory(self):
        names = sorted(os.listdir(self.on))
        self.assertEqual(sorted(set(names) - set(os.listdir(self.off))), [so.TELEMETRY_DIR])


class Metrics(Runs):
    def test_every_family_is_exposed_with_help_and_type(self):
        for name, (kind, _, _, _) in sm.FAMILIES.items():
            self.assertIn('# TYPE %s %s' % (name, kind), self.text)
        self.assertEqual(len(sm.FAMILIES), 30)

    def test_every_exposed_label_value_comes_from_a_fixed_enumeration(self):
        samples = sm.parse_exposition(self.text)
        self.assertGreater(len(samples), 50)
        for name, labels, _ in samples:
            for k, v in labels.items():
                if k == 'le':
                    continue
                self.assertIn(v, sm.LABEL_VALUES[k] + (sm.OTHER,), (name, k, v))

    def test_ids_and_free_text_are_folded_never_exposed(self):
        reg = sm.Registry()
        reg.inc('odys_governance_verdicts_total', {'verdict': 'ALLOWED', 'reason': 'inc-bd224b807f0e41fee0b0727e'})
        reg.inc('odys_actions_total', {'action': 'restart svc-001\n"x"', 'outcome': 'EXECUTED'})
        reg.set('odys_model_authority_level', {'stream': 'M9-NEW'}, 1)
        text = reg.text()
        self.assertNotIn('inc-bd2', text)
        self.assertNotIn('svc-001', text)
        self.assertIn('odys_governance_verdicts_total{verdict="ALLOWED",reason="other"} 1', text)
        self.assertIn('odys_model_authority_level{stream="other"} 1', text)

    def test_the_brain_and_governance_facts_of_the_run(self):
        r = self.record
        self.assertEqual(r['schema'], so.SCHEMA)
        self.assertEqual(r['data_state'], 'SYNTHETIC')
        self.assertEqual(r['episodes'], 2)
        self.assertEqual(sum(x['count'] for x in r['brain']['incidents']), 2)
        self.assertEqual(sum(x['count'] for x in r['brain']['decisions']), 26)
        self.assertIn('odys_decisions_total{mode="OBSERVE",tier="HIGH"}', self.text)
        verdicts = {(v['verdict'], v['reason']): v['count'] for v in r['governance']['verdicts']}
        # 21 since d86b2061: the synthetic db pattern carries the lock-contention signature, so its decisions select the HIGH
        # terminate_db_connections (approval required) instead of an escalation. 22 since d8ccc029 (Brain evidence quality):
        # the signature is read from the op-labelled datastore_ops_total counters, which every view carries from its first
        # bucket, so the db episode's first decision (d000, 00:05:17) selects terminate_db_connections too, where it escalated
        # (ALLOWED) before: d000-d010 of both episodes need approval (11 terminate_db_connections, 11 rollback), and the last
        # two decisions of each episode (d011, d012) carry no action and are ALLOWED.
        self.assertEqual(verdicts.get(('REFUSED', 'APPROVAL_REQUIRED')), 22)
        self.assertEqual(verdicts.get(('ALLOWED', 'NONE')), 4)
        # with the 300 s HIGH request TTL (design decision 2026-12-07) the rollback request and the first
        # terminate_db_connections request (00:05:18, a decision earlier since d8ccc029) have expired at the run's end; the
        # db episode's next decision at its expiry (00:10:18) asks again, and that request (expires 00:15:18) is still pending
        # at the run's end (view time 00:11:17, deterministic: no wall clock is involved)
        self.assertEqual(r['governance']['approvals']['pending'], 1)
        self.assertEqual({o['outcome']: o['count'] for o in r['governance']['approvals']['outcomes']}, {'EXPIRED': 2})
        self.assertIn('odys_approvals_pending 1', self.text)
        self.assertTrue(r['governance']['token_buckets'])
        self.assertTrue({b['action'] for b in r['governance']['token_buckets']} <= set(sm.ACTIONS) | {'global'})
        stages = {s['stage']: s['count'] for s in r['stages']}
        for s in ('ingest', 'scoring', 'detection', 'investigation', 'decision', 'governance', 'evaluation'):
            self.assertGreater(stages[s], 0, s)
        self.assertEqual(r['content_sha256'], hashlib.sha256(json.dumps({k: v for k, v in r.items() if k != 'content_sha256'},
                                                                        sort_keys=True, separators=(',', ':')).encode()).hexdigest())

    def test_models_that_could_not_run_are_counted_as_abstaining(self):
        self.assertIn('odys_model_scored_total{stream="M1"} 0', self.text)
        self.assertIn('odys_model_abstained_total{stream="M1",reason="MODELS_UNAVAILABLE"} 2', self.text)
        self.assertIn('odys_model_authority_level{stream="M3"} 1', self.text)


class Traces(Runs):
    def test_one_trace_per_incident_across_the_stages(self):
        files = sorted(glob.glob(os.path.join(self.on, so.TELEMETRY_DIR, so.TRACES_DIR, '*.json')))
        incidents = [load(os.path.join(self.on, ep, 'brain', 'sequence.json'))['incident_id']
                     for ep in ('ep-000000000000000000b0', 'ep-000000000000000000b1')]
        self.assertEqual(sorted(os.path.basename(f)[:-5] for f in files), sorted(st.trace_id(i) for i in incidents))
        for f in files:
            spans = st.read(f)
            ids = {s['traceId'] for s in spans}
            self.assertEqual(len(ids), 1)
            root = [s for s in spans if not s['parentSpanId']]
            self.assertEqual(len(root), 1)
            self.assertTrue(all(s['parentSpanId'] == root[0]['spanId'] for s in spans if s is not root[0]))
            names = {s['name'] for s in spans}
            for stage in ('scoring', 'ingest', 'detection', 'investigation', 'decision', 'governance', 'evaluation'):
                self.assertIn('odys.stage.' + stage, names)
            rattrs = {a['key'] for a in root[0]['attributes']}
            self.assertTrue({'incident_id', 'policy_sha256', 'brain_policy_sha256', 'model_versions'} <= rattrs, rattrs)
            dec = [s for s in spans if s['name'] == 'odys.stage.decision']
            self.assertTrue(all('decision_id' in {a['key'] for a in s['attributes']} for s in dec))
            gov = [s for s in spans if s['name'] == 'odys.stage.governance' and
                   any(a['key'] == 'decision_id' for a in s['attributes'])]
            self.assertTrue(gov)
            for s in spans:
                self.assertLessEqual(int(s['startTimeUnixNano']), int(s['endTimeUnixNano']))
        approval = [a for f in files for s in st.read(f) for a in s['attributes'] if a['key'] == 'approval_id']
        self.assertTrue(approval)    # the rollback episode opened an approval request
        self.assertEqual(self.record['traces']['count'], 2)

    def test_the_resource_names_odys_not_a_world_service(self):
        f = glob.glob(os.path.join(self.on, so.TELEMETRY_DIR, so.TRACES_DIR, '*.json'))[0]
        res = load(f)['resourceSpans'][0]['resource']['attributes']
        self.assertIn({'key': 'service.name', 'value': {'stringValue': 'odys.self'}}, res)


class Derived(unittest.TestCase):
    """Reports, conformance and drift on synthetic fixtures (no pipeline run)."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='odys-self-obs-')
        self.ps = os.path.join(self.tmp, 'post')
        self.run = os.path.join(self.ps, 'run')
        os.makedirs(os.path.join(self.ps, 'evidence'))
        os.makedirs(self.run)
        with open(os.path.join(self.run, 'SUMMARY.brain.json'), 'w') as fh:
            json.dump({'data_state': 'REPLAY', 'episodes': []}, fh)

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def write(self, rel, obj):
        p = os.path.join(self.ps, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, 'w') as fh:
            json.dump(obj, fh)

    def conformance(self, rel, result, violations):
        self.write(rel, {'schema': 'odys.conformance.v1', 'episode_id': 'ep-x', 'result': result, 'steps_checked': 9,
                         'violations': [{'step': i, 'action': 'execute', 'invariant_or_rule': 'NoActionWithoutAllowedVerdict',
                                         'detail': 'synthetic'} for i in range(violations)],
                         'spec': 'formal/OdysSafety.tla', 'checked_at': '2026-12-06T00:00:00Z'})

    def test_no_conformance_file_yet(self):
        reg, rec, _ = so.collect([self.run])
        self.assertEqual(rec['safety']['conformance'], {'status': 'NONE', 'violations': 0, 'files': 0})
        self.assertIn('odys_conformance_violations_total 0', reg.text())
        self.assertIn('odys_conformance_status{status="NONE"} 1', reg.text())

    def test_conformance_violations_are_summed_over_the_files(self):
        self.conformance('run/ep-0/CONFORMANCE.json', 'PASS', 0)
        self.conformance('run/ep-a/CONFORMANCE.json', 'VIOLATION', 2)
        self.conformance('run/ep-b/CONFORMANCE.json', 'VIOLATION', 1)
        self.write('run/ep-c/CONFORMANCE.json', {'schema': 'something.else', 'violations': [1, 2, 3]})
        reg, rec, _ = so.collect([self.run])
        self.assertEqual(rec['safety']['conformance'], {'status': 'VIOLATION', 'violations': 3, 'files': 3})
        self.assertIn('odys_conformance_violations_total 3', reg.text())
        self.assertIn('odys_conformance_status{status="VIOLATION"} 1', reg.text())

    def test_conformance_pass_and_unavailable(self):
        self.conformance('run/ep-0/CONFORMANCE.json', 'PASS', 0)
        self.assertEqual(so.collect([self.run])[1]['safety']['conformance']['status'], 'PASS')
        self.conformance('run/ep-c/CONFORMANCE.json', 'UNAVAILABLE', 0)
        self.assertEqual(so.collect([self.run])[1]['safety']['conformance']['status'], 'UNAVAILABLE')

    def test_reports_acceptance_tokens_and_estimated_cost(self):
        for i, (status, tin, tout, cost) in enumerate([('ACCEPTED', 1000, 200, 0.006), ('REJECTED', 900, 100, 0.004),
                                                       ('NO_KEY', None, None, None)]):
            self.write('reports/ep-a/d%03d/INCIDENT-REPORT.json' % i, {'llm': {
                'status': status, 'input_tokens': tin, 'output_tokens': tout, 'latency_ms': 1500 if tin else None,
                'cost_estimate_usd': cost}})
        self.write('reports/ep-a/REPORT-STEP.json', {'status': 'DONE', 'started_at': '2026-12-06T00:00:00Z',
                                                     'finished_at': '2026-12-06T00:00:07Z'})
        reg, rec, _ = so.collect([self.run])
        r = rec['reports']
        self.assertEqual((r['acceptance_rate'], r['fallback_rate']), (0.5, 0.5))
        self.assertEqual(r['tokens'], {'input': 1900, 'output': 300})
        self.assertEqual(r['cost_estimate_usd'], 0.01)
        text = reg.text()
        self.assertIn('odys_reports_total{result="ACCEPTED"} 1', text)
        self.assertIn('odys_llm_tokens_total{direction="input"} 1900', text)
        self.assertIn('odys_llm_cost_estimate 0.01', text)
        self.assertEqual([s for s in rec['stages'] if s['stage'] == 'report'][0]['count'], 1)

    def test_drift_is_the_mean_shift_in_baseline_standard_deviations(self):
        m = {'base': [1.0, 2.0, 3.0, 2.0], 'cur': [4.0, 4.0]}
        sd = (0.5) ** 0.5
        self.assertAlmostEqual(so._drift(m), 2.0 / sd)
        self.assertIsNone(so._drift({'base': [1.0, 2.0], 'cur': [3.0]}))
        self.assertEqual(so._drift({'base': [1.0, 1.0, 1.0], 'cur': [1.0]}), 0.0)

    def test_a_budget_already_spent_marks_the_record_partial(self):
        with open(os.path.join(self.run, 'SUMMARY.brain.json'), 'w') as fh:
            json.dump({'data_state': 'REPLAY', 'episodes': [{'episode_id': 'ep-a'}]}, fh)
        os.makedirs(os.path.join(self.run, 'ep-a'))
        self.assertTrue(so.collect([self.run], deadline=0)[1]['partial'])


EP = 'ep-000000000000000000c1'
GO_LOADER = os.path.join(REPO, 'apps', 'odys-mission-control', 'internal', 'odysrec', 'selftelemetry.go')


class Collector(unittest.TestCase):
    """Governance spans, data states, approvals, the inference log, drift windows, the collect budget and the
    conformance location, on small synthetic run trees (no pipeline run)."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='odys-self-obs-')
        self.ps = os.path.join(self.tmp, 'post')
        self.run = os.path.join(self.ps, 'run')
        os.makedirs(os.path.join(self.ps, 'evidence'))
        os.makedirs(self.run)

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def put(self, rel, obj, root=None):
        p = os.path.join(root or self.run, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, 'w') as fh:
            json.dump(obj, fh)

    def episode(self, data_state='REPLAY', run=None, ep=EP):
        """One episode with an incident and one decision, so its trace has stage spans."""
        run = run or self.run
        self.put('SUMMARY.brain.json', {'data_state': data_state, 'episodes': [
            {'episode_id': ep, 'models_rc': 0, 'models_wall_s': 1.0, 'brain_wall_s': 1.0, 'incident_id': 'inc-' + ep}]}, run)
        self.put(ep + '/brain/run.json', {'wall_s': 0.5}, run)
        self.put(ep + '/brain/sequence.json', {'incident_id': 'inc-' + ep, 'data_state': data_state}, run)
        self.put(ep + '/brain/d000/decision.json', {'decision_id': 'dec-0', 'mode': 'OBSERVE', 'candidate_actions': [],
                                                     'investigation': {'rounds': 1, 'queries': 2, 'termination': 'CONFIDENT'}}, run)
        self.put(ep + '/brain/d000/run.json', {'wall_s': 0.2, 'investigation_wall_s': 0.1}, run)

    def verdict(self, i, **v):
        self.put('%s/governance-seq/d%03d/VERDICT.json' % (EP, i), dict({'result': 'REFUSED', 'refusals': [], 'rules': []}, **v))

    def spans(self, name='odys.stage.governance'):
        _, _, traces = so.collect([self.run])
        self.assertEqual(len(traces), 1)
        return traces[0], [{a['key']: list(a['value'].values())[0] for a in s['attributes']} for s in traces[0].spans
                           if s['name'] == name], [s for s in traces[0].spans if s['name'] == name]

    # 2. approval attributes only with an approval request
    def test_approval_attributes_only_when_the_verdict_carries_an_approval_request(self):
        self.episode()
        self.verdict(0, decision_id='dec-0', approval_request={'decision_hash': 'a' * 64}, approval_sha256='b' * 64)
        self.verdict(1, decision_id='dec-1', decision_hash='c' * 64, approval_sha256='d' * 64)
        _, attrs, _ = self.spans()
        by = {a['decision_id']: a for a in attrs}
        self.assertEqual((by['dec-0'].get('approval_id'), by['dec-0'].get('approval_sha256')), ('a' * 64, 'b' * 64))
        self.assertNotIn('approval_id', by['dec-1'])
        self.assertNotIn('approval_sha256', by['dec-1'])

    # 3. one governance span per verdict; the first non-empty policy hash
    def test_each_verdict_gets_its_own_governance_span_without_a_decision_id(self):
        self.episode()
        for i in range(3):
            self.verdict(i)
        _, attrs, raw = self.spans()
        self.assertEqual(len(raw), 3)
        self.assertEqual(len({s['spanId'] for s in raw}), 3)

    def test_the_trace_policy_hash_is_the_first_non_empty_one(self):
        self.episode()
        self.verdict(0, policy={})
        self.verdict(1, policy={'policy_sha256': 'e' * 64})
        self.verdict(2, policy={'policy_sha256': 'f' * 64})
        tr, _, _ = self.spans()
        self.assertEqual(tr.attrs['policy_sha256'], 'e' * 64)

    # 4. the inference log subject fits what the Mission Control loader accepts
    def score(self, w, subject, score=0.5, stream='M1', ep=EP, window=None):
        self.put('%s/models/scores/sc-%s-%s-w%03d.json' % (ep, stream, hashlib.sha256(subject.encode()).hexdigest()[:8], w), {
            'schema': 'odys.model.score.v1', 'status': 'SCORED', 'score': score, 'stream': {'stream_id': stream},
            'runtime': {'duration_ms': 1.0}, 'binding': {'subject': {'kind': 'SERVICE', 'id': subject},
                                                         'window': {'to': window or '2026-01-01T00:%02d:00Z' % w}}})

    def test_the_go_loader_cites_the_same_subject_limit(self):
        import re
        with open(GO_LOADER) as fh:
            src = fh.read()
        m = re.search(r'maxSelfInferenceSubject\s*=\s*(\d+)', src)
        self.assertTrue(m, 'selftelemetry.go names no maxSelfInferenceSubject')
        self.assertEqual(int(m.group(1)), so.INFERENCE_SUBJECT_MAX)
        self.assertIn('len(e.Subject) > maxSelfInferenceSubject', src)

    def test_a_long_subject_is_folded_to_the_loader_limit(self):
        self.episode()
        long_a, long_b = 'svc-' + 'a' * 296, 'svc-' + 'a' * 295 + 'b'
        self.score(0, long_a)
        self.score(1, long_b)
        self.score(2, 'svc-001')
        self.score(3, 'é' * 100)            # 200 UTF-8 bytes
        log = so.collect([self.run])[1]['inference_log']
        subjects = [e['subject'] for e in log]
        self.assertEqual(len(subjects), 4)
        for s in subjects:
            self.assertLessEqual(len(s.encode()), so.INFERENCE_SUBJECT_MAX, s)
        self.assertIn('svc-001', subjects)
        self.assertEqual(len(set(subjects)), 4)     # two long ids with one prefix stay apart
        folded = [s for s in subjects if s.startswith('svc-aaa')]
        self.assertTrue(all(so.SUBJECT_FOLD_MARK in s for s in folded))

    # 5. approval expiry only for LIVE, against the wall clock
    def approval(self, requested, expires, h='a' * 64):
        self.put('_governance/approvals/%s/REQUEST-0001.json' % h, {'requested_at': requested, 'expires_at': expires})

    def test_a_replay_approval_has_no_expiry_sample(self):
        for ds in ('REPLAY', 'SYNTHETIC'):
            self.episode(ds)
            self.verdict(0, evaluated_at_ts=1767225600)                  # 2026-01-01T00:00:00Z
            self.approval('2026-01-01T00:00:00Z', '2026-01-01T00:10:00Z')
            reg, rec, _ = so.collect([self.run])
            self.assertEqual(rec['governance']['approvals']['pending'], 1, ds)
            self.assertIsNone(rec['governance']['approvals']['min_expires_in_s'], ds)
            self.assertFalse([x for x in sm.parse_exposition(reg.text()) if x[0] == 'odys_approval_expires_in_seconds'], ds)

    def test_a_live_approval_expiry_is_judged_against_the_wall_clock(self):
        self.episode('LIVE')
        self.verdict(0, evaluated_at_ts=1767225600)
        self.approval('2026-01-01T00:00:00Z', '2026-01-01T00:10:00Z')
        self.approval('2026-01-01T00:00:00Z', '2026-01-01T00:02:00Z', h='b' * 64)
        with mock.patch.object(so, '_wall', lambda: 1767225600.0 + 300):     # 5 min after the verdict
            reg, rec, _ = so.collect([self.run])
        a = rec['governance']['approvals']
        self.assertEqual((a['pending'], a['min_expires_in_s']), (1, 300.0))
        self.assertEqual(a['outcomes'], [{'outcome': 'EXPIRED', 'count': 1}])
        self.assertIn('odys_approval_expires_in_seconds 300', reg.text())

    # 6. data states
    def test_no_episode_is_an_explicit_empty_record_not_replay(self):
        self.put('SUMMARY.brain.json', {'data_state': 'REPLAY', 'episodes': []})
        rec = so.collect([self.run])[1]
        self.assertEqual((rec['data_state'], rec['episodes']), ('NONE', 0))
        self.assertEqual(so.collect([os.path.join(self.tmp, 'missing')])[1]['data_state'], 'NONE')

    def test_a_mix_of_data_states_is_labelled_by_the_weakest(self):
        self.assertEqual(so.DATA_STATE_ORDER, ('SYNTHETIC', 'REPLAY', 'LIVE'))
        runs = {}
        for ds in ('LIVE', 'REPLAY', 'SYNTHETIC'):
            runs[ds] = os.path.join(self.tmp, ds.lower(), 'run')
            os.makedirs(runs[ds])
            self.episode(ds, run=runs[ds])
        for mix, want in ((('LIVE',), 'LIVE'), (('LIVE', 'REPLAY'), 'REPLAY'), (('REPLAY', 'SYNTHETIC'), 'SYNTHETIC'),
                          (('LIVE', 'REPLAY', 'SYNTHETIC'), 'SYNTHETIC'), (('LIVE', 'SYNTHETIC'), 'SYNTHETIC')):
            self.assertEqual(so.collect([runs[d] for d in mix])[1]['data_state'], want, mix)
        self.put('SUMMARY.brain.json', {'data_state': 'SOMETHING', 'episodes': [{'episode_id': EP}]})
        os.makedirs(os.path.join(self.run, EP), exist_ok=True)
        self.assertEqual(so.collect([self.run])[1]['data_state'], 'SYNTHETIC')    # unknown or unstated: the weakest

    # 7. drift baseline: the first eight distinct windows
    def test_the_drift_baseline_is_the_first_eight_windows_whatever_the_subjects(self):
        self.episode()
        for w in range(10):
            for subj in ('svc-001', 'svc-002', 'svc-003'):
                self.score(w, subj, score=0.9 if w >= 8 else 0.1 + 0.01 * (w % 2))
        m = [x for x in so.collect([self.run])[1]['models'] if x['stream'] == 'M1'][0]
        self.assertEqual((m['drift']['baseline_windows'], m['drift']['current_windows']), (8, 2))
        self.assertGreater(m['drift']['value'], 10)

    # 8. the collect budget covers every reader
    def test_the_budget_bounds_approvals_reports_conformance_and_scores(self):
        self.episode()
        for w in range(40):
            self.score(w, 'svc-001')
        for i in range(5):
            self.approval('2026-01-01T00:00:00Z', '2026-01-01T00:10:00Z', h='%064x' % i)
            self.put('reports/%s/d%03d/INCIDENT-REPORT.json' % (EP, i), {'llm': {'status': 'ACCEPTED'}}, self.ps)
            self.put('run/ep-%d/CONFORMANCE.json' % i, {'schema': so.CONFORMANCE_SCHEMA, 'result': 'PASS', 'violations': []}, self.ps)
        ticks = iter(range(10 ** 6))
        with mock.patch.object(so, '_clock', lambda: next(ticks)):
            _, rec, _ = so.collect([self.run], deadline=10)
        self.assertTrue(rec['partial'])
        self.assertLess(len(rec['inference_log']), 40)
        self.assertEqual(rec['safety']['conformance']['files'], 0)
        self.assertEqual(rec['reports']['results'], [])
        self.assertEqual(rec['governance']['approvals']['pending'], 0)
        ticks = iter(range(10 ** 6))
        with mock.patch.object(so, '_clock', lambda: next(ticks)):
            _, rec, _ = so.collect([self.run], deadline=10 ** 5)
        self.assertFalse(rec['partial'])
        self.assertEqual((rec['safety']['conformance']['files'], len(rec['reports']['results'])), (5, 1))

    # 9. where the conformance checker writes
    def test_conformance_is_read_where_the_checker_writes_it(self):
        doc = {'schema': so.CONFORMANCE_SCHEMA, 'episode_id': EP, 'result': 'VIOLATION', 'steps_checked': 4,
               'violations': [{'step': 2, 'action': 'execute', 'invariant_or_rule': 'NoActionWithoutAllowedVerdict',
                               'detail': 'synthetic'}], 'spec': 'formal/OdysSafety.tla', 'checked_at': '2026-12-06T00:00:00Z'}
        self.put('run/%s/CONFORMANCE.json' % EP, doc, self.ps)
        for elsewhere in ('CONFORMANCE.json', 'conformance/%s/CONFORMANCE.json' % EP, 'run/%s/x/CONFORMANCE.json' % EP,
                          'run/%s/%s/CONFORMANCE.json' % (so.TELEMETRY_DIR, EP), 'run/self-telemetry/CONFORMANCE.json'):
            self.put(elsewhere, doc, self.ps)
        rec = so.collect([self.run])[1]
        self.assertEqual(rec['safety']['conformance'], {'status': 'VIOLATION', 'violations': 1, 'files': 1})

    def live_record(self, ep=EP, **over):
        rec = {'schema': so.LIVE_SCHEMA, 'episode_id': ep, 'namespace': 'arena-' + ep, 'mode': 'auto',
               'decisions': [{'seq': 1, 'decision_id': 'dec-l1', 'tier': 'LOW', 'executed': True},
                             {'seq': 2, 'decision_id': 'dec-l2', 'tier': 'HIGH', 'executed': False}],
               'executions': [{'decision_id': 'dec-l1', 'action': 'restart', 'outcome': 'SUCCEEDED',
                               'started_at': '2026-12-06T10:12:00Z', 'finished_at': '2026-12-06T10:12:04Z'}],
               'approvals': [{'decision_hash': 'a' * 64, 'requested_at': '2026-12-06T10:13:00Z', 'answer': 'DENIED',
                              'answered_at': '2026-12-06T10:15:00Z'},
                             {'decision_hash': 'b' * 64, 'requested_at': '2026-12-06T10:13:00Z', 'answer': 'EXPIRED',
                              'answered_at': '2026-12-06T10:23:00Z'}]}
        rec.update(over)
        self.put('live/%s/LIVE-LOOP.json' % ep, rec, self.ps)

    def test_the_live_loop_s_executions_approvals_and_recovery_appear(self):
        self.episode(data_state='LIVE')
        self.live_record()
        self.put('%s/eval-seq/LIVE-EVALUATION.json' % EP, {'schema': so.LIVE_EVAL_SCHEMA, 'episode_id': EP, 'executions': [
            {'decision_id': 'dec-l1', 'recovery': {'outcome': 'RECOVERED', 'recovery_s': 45.0}}]})
        reg, rec, traces = so.collect([self.run])
        text = reg.text()
        self.assertIn('odys_actions_total{action="restart",outcome="EXECUTED"} 1', text)
        self.assertIn('odys_approvals_total{outcome="DENIED"} 1', text)
        self.assertIn('odys_approvals_total{outcome="EXPIRED"} 1', text)
        self.assertIn('odys_approval_wait_seconds_count 1', text)
        self.assertIn('odys_recovery_seconds_sum 45', text)
        self.assertIn('odys_stage_duration_seconds_sum{stage="execution"} 4', text)
        self.assertIn('odys.stage.execution', [s['name'] for s in traces[0].spans])

    def test_a_live_record_of_another_episode_or_schema_is_not_read(self):
        self.episode(data_state='LIVE')
        self.live_record(episode_id='ep-other')
        self.assertNotIn('odys_actions_total{action="restart"', so.collect([self.run])[0].text())
        self.live_record(schema='odys.something-else.v1')
        self.assertNotIn('odys_approvals_total{outcome="DENIED"}', so.collect([self.run])[0].text())

    def test_the_fixture_generator_writes_conformance_where_the_checker_does(self):
        gen = os.path.join(REPO, 'apps', 'odys-mission-control', 'internal', 'odysrec', 'testdata', 'gen_self_telemetry.py')
        with open(gen) as fh:
            self.assertIn("put(run, EP + '/CONFORMANCE.json'", fh.read())


class Enumerations(unittest.TestCase):
    def test_streams_are_the_contract_streams(self):
        import odys_contracts as oc
        self.assertEqual(sm.STREAMS, oc.STREAM_IDS)

    def test_actions_and_tiers_are_the_remediation_policy(self):
        with open(so.POLICY) as fh:
            pol = json.load(fh)
        self.assertEqual(set(sm.ACTIONS), set(pol['actions']))
        self.assertTrue({a['tier'] for a in pol['actions'].values()} <= set(sm.LABEL_VALUES['tier']))

    def test_exposed_names_keep_the_existing_model_metrics_apart(self):
        for keep in ('odys_anomaly_score', 'odys_model_abstain', 'odys_model_window_end_seconds'):
            self.assertNotIn(keep, sm.FAMILIES)
        self.assertTrue(all(n.startswith('odys_') for n in sm.FAMILIES))


class AlertRules(unittest.TestCase):
    """promtool is not installed: parse the rules file and check each alert names only metrics this module exposes."""

    def test_every_alert_is_complete_and_names_only_odys_self_metrics(self):
        import re
        import yaml
        with open(os.path.join(INFRA, 'odys-alerts.rules.yaml')) as fh:
            doc = yaml.safe_load(fh)
        rules = [r for g in doc['groups'] for r in g['rules']]
        names = {r['alert'] for r in rules}
        self.assertEqual(names, {'OdysBrainDecisionSlow', 'OdysEveryModelAbstaining', 'OdysApprovalCloseToExpiry',
                                 'OdysTokenBucketExhausted', 'OdysIncidentReportFallbackHigh', 'OdysGuardEvents',
                                 'OdysConformanceViolation'})
        exposed = set()
        for n, (kind, _, _, _) in sm.FAMILIES.items():
            exposed |= {n, n + '_bucket', n + '_sum', n + '_count'} if kind in ('histogram', 'summary') else {n}
        for r in rules:
            self.assertIn('for', r, r['alert'])
            self.assertIn(r['labels']['severity'], ('info', 'warning', 'critical'))
            self.assertTrue(r['annotations']['summary'])
            used = set(re.findall(r'\b(odys_[a-z_]+)\b', r['expr']))
            self.assertTrue(used, r['alert'])
            self.assertTrue(used <= exposed, (r['alert'], used - exposed))
            for lab, val in re.findall(r'(\w+)="([^"|]+)"', r['expr']):
                self.assertIn(val, sm.LABEL_VALUES.get(lab, ()), (r['alert'], lab, val))

    def test_the_dashboard_queries_only_odys_self_metrics(self):
        import re
        with open(os.path.join(INFRA, 'odys-brain-dashboard.json')) as fh:
            dash = json.load(fh)
        exposed = {m for n in sm.FAMILIES for m in (n, n + '_bucket', n + '_sum', n + '_count')}
        self.assertGreaterEqual(len(dash['panels']), 15)
        for p in dash['panels']:
            for t in p['targets']:
                used = set(re.findall(r'\b(odys_[a-z_]+)\b', t['expr']))
                self.assertTrue(used and used <= exposed, (p['title'], used))


if __name__ == '__main__':
    unittest.main()
