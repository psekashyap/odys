"""Focused tests for apps/odys-brain (stdlib unittest).

    python3 -I -m unittest discover -s apps/odys-brain/tests -p 'test_*.py'
"""
import builtins
import contextlib
import copy
import io
import json
import os
import re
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

import synth  # noqa: E402
sys.path.append(os.path.join(REPO, 'tools', 'check'))
from lab_data import lab  # noqa: E402  (what needs unpublished data skips, and pytest deselects it, where the data is absent)
from odys_brain import decide as decide_mod, guard, investigate as inv_mod  # noqa: E402
from odys_brain.common import Refused, contracts, sha256_bytes, ts  # noqa: E402
from odys_brain.decide import decide, precheck  # noqa: E402
from odys_brain.view import View, load_scores, load_view  # noqa: E402

FIX = os.path.join(REPO, 'factory', 'tests', 'fixtures', 'brainview_episodes')
FIXTURES = [os.path.join(FIX, f, 'brainview.json') for f in ('f06', 'f09')]
EXAMPLES = os.path.join(REPO, 'contracts', 'examples')
INDEX = os.path.expanduser('~/odys-evidence/v1/brain/BRAIN-INDEX.json')
BRAIN = os.path.join(APP, 'brain.py')
FAKE_SHA = 'ab' * 32


def _json(path):
    with open(path) as fh:
        return json.load(fh)


def _bytes(path):
    with open(path, 'rb') as fh:
        return fh.read()


def _text(path):
    with open(path, encoding='utf-8', errors='ignore') as fh:
        return fh.read()


def synth_view(scenario, sha=None):
    raw = synth.dumps(synth.build(scenario))
    return View(json.loads(raw), sha or sha256_bytes(raw))


def valid(test, d, t):
    test.assertEqual(contracts.problems(t), [])
    test.assertEqual(contracts.problems(d), [])
    test.assertEqual(contracts.decision_trace_problems(d, t), [])


def resolve(view_raw, pointer):
    x = view_raw
    if pointer in ('', '/'):
        return x
    for part in pointer[1:].split('/'):
        part = part.replace('~1', '/').replace('~0', '~')
        x = x[int(part)] if isinstance(x, list) else x[part]
    return x


def bind(rec, view, subject=None, frm=420, to=435, episode_ref=None, observed=None):
    """A copy of score record rec bound to `view` (window [t0+frm, t0+to]), resealed with contracts.seal."""
    r = {k: v for k, v in copy.deepcopy(rec).items() if k != 'seal'}
    r['binding'] = {'brainview_sha256': view.sha, 'episode_ref': episode_ref or 'brainview-%s' % view.sha[:16],
                    'subject': subject or {'kind': 'VIEW', 'id': 'view'},
                    'window': {'from': synth.iso(view.t0 + frm), 'to': synth.iso(view.t0 + to)},
                    'observed_through': synth.iso(view.t0 + (to if observed is None else observed))}
    return contracts.seal(r)


def leading(d):
    return max(d['hypotheses'], key=lambda h: h['posterior'])


class TestFixtures(unittest.TestCase):
    def test_decide_on_both_p6_fixtures_valid_and_pointers_resolve(self):
        for f in FIXTURES:
            view, prov = load_view(f)
            d, t, side = decide(view, prov)
            valid(self, d, t)
            self.assertEqual(d['inputs']['brainview_sha256'], sha256_bytes(_bytes(f)))
            self.assertFalse(d['inputs']['truth_accessed'])
            self.assertIn(d['mode'], ('OBSERVE', 'SHADOW'))
            for e in d['evidence']:
                if e['source_sha256'] == view.sha:
                    resolve(view.raw, e['json_pointer'])   # raises if the pointer does not resolve
            self.assertTrue(d['incident']['incident_id'].startswith('inc-'))

    def test_cli_decide_writes_valid_sealed_records(self):
        with tempfile.TemporaryDirectory() as tmp:
            for f in FIXTURES:
                out = os.path.join(tmp, os.path.basename(os.path.dirname(f)))
                p = subprocess.run([sys.executable, '-I', '-B', BRAIN, 'decide', '--brainview', f, '--scores', EXAMPLES,
                                    '--out', out, '--source-sha', '1' * 40], capture_output=True, text=True, timeout=120)
                self.assertEqual(p.returncode, 0, p.stderr)
                chk = subprocess.run([sys.executable, '-I', os.path.join(REPO, 'contracts', 'odys_contracts.py'), 'check',
                                      os.path.join(out, 'decision.json'), os.path.join(out, 'trace.json')],
                                     capture_output=True, text=True, timeout=60)
                self.assertEqual(chk.stdout.strip(), 'VALID', chk.stdout)
                d = _json(os.path.join(out, 'decision.json'))
                # revision 2: the examples are unbound revision-1 records, so the score gate admits none of them and
                # every one is listed with its reason; none becomes MODEL_SCORE evidence
                self.assertEqual(d['inputs']['score_sha256s'], [])
                self.assertEqual(sorted(x['reason'] for x in d['inputs']['rejected_scores']), ['UNBOUND', 'UNBOUND'])
                self.assertFalse([e for e in d['evidence'] if e['kind'] == 'MODEL_SCORE'])
                side = _json(os.path.join(out, 'run.json'))
                self.assertEqual(side['scores']['rejected_by_reason'], {'UNBOUND': 2})
                # written once: a second run into the same directory is refused
                p2 = subprocess.run([sys.executable, '-I', '-B', BRAIN, 'decide', '--brainview', f, '--out', out],
                                    capture_output=True, text=True, timeout=120)
                self.assertEqual(p2.returncode, 3)


class TestConnectorCompatibility(unittest.TestCase):
    def test_every_candidate_action_passes_connector_params(self):
        sys.path.insert(0, REPO)
        try:
            from factory.connector import schemas as conn   # read-only import of the connector contract
        finally:
            sys.path.remove(REPO)
        seen = set()
        runs = [(synth_view(sc), '+450') for sc in ('db', 'deploy', 'crash')] + \
               [(load_view(f)[0], None) for f in FIXTURES]
        for view, at in runs:
            for kw in ({}, {'mode': 'SHADOW'}):
                d, _, _ = decide(view, {}, at=at, data_state='SYNTHETIC', **kw)
                for a in d['candidate_actions']:
                    self.assertIn(a['kind'], conn.ACTIONS)
                    self.assertEqual(conn._params({'type': a['kind'], 'params': a['params']}), [], a)
                    seen.add(a['kind'])
        self.assertLessEqual({'rollback', 'restart', 'escalate'}, seen)

    def test_scale_needs_an_observed_replica_count(self):
        from odys_brain.decide import candidate_actions
        view = synth_view('db')
        lead = {'component': ('service', 'svc-009'), 'mechanism': 'RESOURCE_SATURATION', 'hypothesis_id': 'h-x',
                'suspected_component': 'svc-009'}
        plan, assumed = candidate_actions(view, synth.T0 + 450, lead)
        self.assertTrue(assumed)
        intents = {a['kind']: i for a, i, _ in plan}
        self.assertEqual(intents['scale'], 'REJECT')
        self.assertEqual(sum(i == 'SELECT' for i in intents.values()), 1)

    def test_queue_consumer_slowdown_restarts_the_consumer(self):
        # design decision: the slowed consumer workload is restarted (catalogue restart_workload), whether or not its
        # replica count is observed; escalation is the fallback, scaling is rejected
        from odys_brain.decide import candidate_actions
        view = synth_view('db')
        lead = {'component': ('queue', 'svc-011', 'q0'), 'mechanism': 'QUEUE_CONSUMER_SLOWDOWN', 'hypothesis_id': 'h-q',
                'suspected_component': 'svc-011/queue:q0'}
        plan, _ = candidate_actions(view, synth.T0 + 450, lead)
        intents = {a['kind']: i for a, i, _ in plan}
        self.assertEqual(intents, {'restart': 'SELECT', 'scale': 'REJECT', 'escalate': 'CANDIDATE'})
        self.assertEqual(next(a for a, i, _ in plan if i == 'SELECT')['target'], 'deployment/svc-011')

    def test_lock_contention_with_its_signature_proposes_terminate_db_connections_else_escalates(self):
        """B: a DB_LOCK_CONTENTION leader whose investigation found the write-concentrated failure signature selects
        terminate_db_connections (HIGH, on the world's one PostgreSQL) with escalation as the fallback; without the
        signature (insufficient evidence) it escalates as before."""
        from odys_brain.decide import candidate_actions
        from odys_brain.queries import LOCK_SIGNATURE
        view = synth_view('db')
        lead = {'component': ('datastore', 'svc-001', 'd0', 'postgres'), 'mechanism': 'DB_LOCK_CONTENTION',
                'hypothesis_id': 'h-db', 'suspected_component': 'svc-001/datastore:d0:postgres'}
        plan, _ = candidate_actions(view, synth.T0 + 450, lead, [(1.5, LOCK_SIGNATURE, ['e-1'])])
        intents = {a['kind']: (i, a['target']) for a, i, _ in plan}
        self.assertEqual(intents['terminate_db_connections'], ('SELECT', 'dependency/postgres'))
        self.assertEqual(intents['escalate'][0], 'CANDIDATE')
        self.assertEqual(sum(i == 'SELECT' for i, _ in intents.values()), 1)
        term = next(a for a, _, _ in plan if a['kind'] == 'terminate_db_connections')
        self.assertEqual((term['reversible'], term['params'], term['blast_radius']), (False, {}, {'services': 1, 'pods': 1}))
        for why in ([], [(2.5, 'datastore ops failed after onset', ['e-1'])], [(0.5, LOCK_SIGNATURE, [])]):
            with self.subTest(why=why):
                plan, _ = candidate_actions(view, synth.T0 + 450, lead, why)
                intents = {a['kind']: i for a, i, _ in plan}
                self.assertNotIn('terminate_db_connections', intents)
                self.assertEqual(intents['escalate'], 'SELECT')


class TestSealBinding(unittest.TestCase):
    def test_decision_binds_trace_seal_and_edits_break_it(self):
        view, prov = load_view(FIXTURES[0])
        d, t, _ = decide(view, prov)
        self.assertEqual(d['investigation']['trace_sha256'], t['seal']['content_sha256'])
        self.assertEqual(t['seal']['content_sha256'], contracts.content_sha256(t))
        t2 = copy.deepcopy(t)
        t2['termination'] = 'CONFIDENT' if t['termination'] != 'CONFIDENT' else 'NO_FURTHER_QUERIES'
        self.assertTrue(contracts.problems(t2))        # edited after sealing
        t3 = contracts.seal(t2)
        self.assertTrue(contracts.decision_trace_problems(d, t3))   # resealed trace no longer matches the decision
        d2 = copy.deepcopy(d)
        d2['outcome']['kind'] = 'REFUSE'
        self.assertTrue(contracts.problems(d2))


class TestCausality(unittest.TestCase):
    def _mutate_after(self, raw, t):
        """Change everything observable after t (values, new errors, new events, broken spans)."""
        m = copy.deepcopy(raw)
        for s in m['metrics']:
            for x in s['samples']:
                if ts(x['at']) > t:
                    x['value'] = x['value'] * 7 + 1000
        for sp in m['traces']:
            if ts(sp['end']) > t:
                sp['status'] = 'ERROR'
                sp['http_status_code'] = 503
        for lg in m['logs']:
            if ts(lg['at']) > t:
                lg['status'] = 503
                lg['outcome'] = 'timeout'
        m['kubernetes']['events'].append({'at': synth.iso(t + 20).replace('.000', ''), 'type': 'Warning',
                                          'reason': 'BackOff', 'object_kind': 'Pod', 'object_name': 'svc-001-aaaa-bbbb',
                                          'count': 3})
        m['kubernetes']['events'].append({'at': synth.iso(t + 25).replace('.000', ''), 'type': 'Normal',
                                          'reason': 'ScalingReplicaSet', 'object_kind': 'Deployment',
                                          'object_name': 'svc-000', 'count': 1})
        return m

    def test_prefix_invariance_synthetic(self):
        for sc in ('db', 'deploy', 'crash', 'healthy'):
            raw = synth.build(sc)
            for off in (200, 330, 450):
                t = synth.T0 + off
                a = decide(View(raw, FAKE_SHA), {}, at='+%d' % off, data_state='SYNTHETIC')
                b = decide(View(self._mutate_after(raw, t), FAKE_SHA), {}, at='+%d' % off, data_state='SYNTHETIC')
                self.assertEqual(json.dumps(a[0], sort_keys=True), json.dumps(b[0], sort_keys=True), (sc, off))
                self.assertEqual(json.dumps(a[1], sort_keys=True), json.dumps(b[1], sort_keys=True), (sc, off))

    def test_prefix_invariance_fixture(self):
        raw = _json(FIXTURES[0])
        t0 = ts(raw['window']['start'])
        for off in (300, 420):
            a = decide(View(raw, FAKE_SHA), {}, at='+%d' % off)
            b = decide(View(self._mutate_after(raw, t0 + off), FAKE_SHA), {}, at='+%d' % off)
            self.assertEqual(json.dumps(a[0], sort_keys=True), json.dumps(b[0], sort_keys=True))

    def test_detection_at_the_confirming_sample_time(self):
        """A decision cut exactly at the confirming sample's own timestamp already sees the incident."""
        view, prov = load_view(FIXTURES[0])
        full = decide(view, prov)[0]
        at = full['incident']['opened_at']
        d = decide(view, prov, at=at)[0]
        self.assertTrue(d['incident']['incident_id'].startswith('inc-'))
        self.assertEqual(d['incident']['opened_at'], at)
        before = decide(view, prov, at='+%f' % (ts(at) - view.t0 - 0.001))[0]
        self.assertTrue(before['incident']['incident_id'].startswith('noinc-') or
                        before['incident']['opened_at'] != at)

    def test_detection_time_from_prefix_replay(self):
        raw = synth.build('db')
        view = View(raw, FAKE_SHA)
        full = decide(view, {}, data_state='SYNTHETIC')[0]
        opened = ts(full['incident']['opened_at'])
        first = None
        for off in range(0, 721, 15):
            d = decide(view, {}, at='+%d' % off, data_state='SYNTHETIC')[0]
            detected = d['incident']['incident_id'].startswith('inc-')
            if detected and first is None:
                first = synth.T0 + off
            if detected:
                self.assertEqual(d['incident']['opened_at'], full['incident']['opened_at'])
            else:
                self.assertLess(synth.T0 + off, opened)
        self.assertAlmostEqual(first, opened, delta=15.0)
        self.assertGreaterEqual(opened, synth.bucket_at(synth.FAULT_FROM - 1))


class TestBudget(unittest.TestCase):
    def test_round_and_query_budgets(self):
        view = synth_view('deploy')
        for b in ({'max_rounds': 1}, {'max_queries': 2}, {'max_rounds': 2, 'max_queries': 4}):
            d, t, _ = decide(view, {}, at='+450', data_state='SYNTHETIC', budget=b)
            valid(self, d, t)
            self.assertLessEqual(len(t['rounds']), t['budget']['max_rounds'])
            self.assertLessEqual(sum(len(r['queries']) for r in t['rounds']), t['budget']['max_queries'])
            self.assertIn(t['termination'], ('BUDGET_EXHAUSTED', 'CONFIDENT'))
            for r in t['rounds']:
                for q in r['queries']:
                    self.assertTrue(q['read_only'])

    def test_wall_budget_stops_investigation(self):
        view = synth_view('db')
        ticks = iter(range(0, 10000, 50))
        d, t, side = decide(view, {}, at='+450', data_state='SYNTHETIC', budget={'max_wall_s': 60.0},
                            clock=lambda: next(ticks))
        valid(self, d, t)
        self.assertEqual(t['termination'], 'INSUFFICIENT_EVIDENCE')
        self.assertTrue(side['wall_budget_exceeded'])
        self.assertEqual(d['outcome']['kind'], 'INSUFFICIENT_EVIDENCE')


class TestRefusals(unittest.TestCase):
    def test_hash_mismatch_refused(self):
        with self.assertRaises(Refused):
            load_view(FIXTURES[0], expected_sha256='0' * 64)

    def test_index_mismatch_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            bv = os.path.join(tmp, 'x.brainview.json')
            with open(bv, 'wb') as fh:
                fh.write(_bytes(FIXTURES[1]))
            with open(os.path.join(tmp, 'BRAIN-INDEX.json'), 'w') as fh:
                json.dump({'episodes': [{'file': 'x.brainview.json', 'episode_id': 'ep-x', 'brainview_sha256': '1' * 64}]}, fh)
            with self.assertRaises(Refused):
                load_view(bv)

    def test_forbidden_mode_and_paths(self):
        view = synth_view('db')
        with self.assertRaises(Refused):
            decide(view, {}, mode='AUTO_RECOVER')
        for bad in (os.path.join(FIX, 'f06', 'EPISODE.json'), os.path.join(FIX, 'f06', 'journal', 'brainview.json'),
                    os.path.expanduser('~/odys-evidence/v1/evaluator/SCENARIOS.json'),
                    os.path.expanduser('~/odys-evidence/v1/evaluator/brainview.json'),
                    os.path.join(REPO, 'research', 'datasets', 'brainview.json'), '/tmp/truth.json'):
            for kind in ('brainview', 'score', 'index'):
                with self.assertRaises(Refused, msg=bad):
                    guard.check(bad, kind)

    def test_leaked_key_refused(self):
        raw = synth.build('db')
        raw['kubernetes']['events'].append({'at': '2026-01-01T00:05:00Z', 'fault_id': 'x'})
        with tempfile.TemporaryDirectory() as tmp:
            p = os.path.join(tmp, 'brainview.json')
            with open(p, 'wb') as fh:
                fh.write(synth.dumps(raw))
            with self.assertRaises(Refused):
                load_view(p)

    def test_insufficient_history(self):
        d, t, _ = decide(synth_view('db'), {}, at='+60', data_state='SYNTHETIC')
        valid(self, d, t)
        self.assertEqual(d['outcome']['kind'], 'INSUFFICIENT_EVIDENCE')
        self.assertEqual(t['rounds'], [])

    def test_policy_refusal_path(self):
        old = dict(decide_mod.POLICY)
        try:
            decide_mod.POLICY['max_pods'] = 0
            d, t, _ = decide(synth_view('deploy'), {}, at='+450', data_state='SYNTHETIC')
        finally:
            decide_mod.POLICY.clear()
            decide_mod.POLICY.update(old)
        valid(self, d, t)
        self.assertEqual(d['outcome']['kind'], 'REFUSE')
        self.assertEqual(d['policy']['result'], 'REFUSED')
        self.assertFalse([a for a in d['candidate_actions'] if a['status'] == 'SELECTED'])

    def test_precheck_rules(self):
        a = {'kind': 'restart', 'target': 'deployment/svc-001', 'blast_radius': {'services': 1, 'pods': 1},
             'reversible': True}
        self.assertEqual(precheck(a, 'OBSERVE', 'STRONG', True)[0], 'ALLOWED')
        self.assertEqual(precheck(a, 'OBSERVE', 'WEAK', True)[0], 'REFUSED')
        self.assertEqual(precheck(dict(a, reversible=False), 'SHADOW', 'STRONG', True)[0], 'REFUSED')
        self.assertEqual(precheck(dict(a, target='deployment/arena-traffic'), 'SHADOW', 'STRONG', True)[0], 'REFUSED')
        self.assertEqual(precheck(a, 'AUTO_RECOVER', 'STRONG', True)[0], 'REFUSED')
        self.assertEqual(precheck(a, 'OBSERVE', 'STRONG', False)[0], 'REFUSED')

    def test_recovered_world_needs_no_action(self):
        d, t, _ = decide(synth_view('db'), {}, data_state='SYNTHETIC')   # end of view: the synthetic fault recovered
        valid(self, d, t)
        self.assertEqual(d['outcome']['kind'], 'NO_ACTION_NEEDED')
        self.assertTrue(all(a['status'] == 'REJECTED' for a in d['candidate_actions']))


class TestBehaviourSynthetic(unittest.TestCase):
    """Abstract synthetic patterns (not real episodes): the Brain localizes the component the pattern implicates."""

    def test_patterns(self):
        # db: its failures concentrate on writes (the lock-contention signature): terminate_db_connections (HIGH)
        cases = {'db': ('DB_LOCK_CONTENTION', 'svc-001/datastore:d0:postgres', 'terminate_db_connections'),
                 'deploy': ('BAD_DEPLOY', 'svc-002', 'rollback'),
                 'crash': ('POD_CRASH', 'svc-002', 'escalate')}
        for sc, (mech, comp, act) in cases.items():
            d, t, _ = decide(synth_view(sc), {}, at='+450', data_state='SYNTHETIC')
            valid(self, d, t)
            h = leading(d)
            self.assertEqual((h['mechanism'], h['suspected_component'], h['status']), (mech, comp, 'LEADING'), sc)
            self.assertEqual(d['outcome']['kind'], 'RECOMMEND', sc)
            sel = [a for a in d['candidate_actions'] if a['status'] == 'SELECTED']
            self.assertEqual([a['kind'] for a in sel], [act], sc)
            self.assertEqual(d['policy']['result'], 'ALLOWED')
            self.assertTrue(any(x['status'] == 'REFUTED' and x['contradicting_evidence_ids'] for x in d['hypotheses']))
            for c in d['explanation']['claims']:
                self.assertTrue(c['evidence_ids'])

    def test_claims_do_not_overstate(self):
        for f in FIXTURES:
            view, prov = load_view(f)
            d = decide(view, prov)[0]
            post = {h['hypothesis_id']: (h['prior'], h['posterior']) for h in d['hypotheses']}
            for c in d['explanation']['claims']:
                m = re.match(r'(h-\S+) is weakened', c['claim'])
                if m:
                    self.assertLess(post[m.group(1)][1], post[m.group(1)][0], c['claim'])

    def test_healthy_world(self):
        d, t, _ = decide(synth_view('healthy'), {}, data_state='SYNTHETIC')
        valid(self, d, t)
        self.assertEqual(d['outcome']['kind'], 'NO_ACTION_NEEDED')
        self.assertTrue(d['incident']['incident_id'].startswith('noinc-'))

    def test_shadow_mode(self):
        d, t, _ = decide(synth_view('db'), {}, at='+450', mode='SHADOW', data_state='SYNTHETIC')
        valid(self, d, t)
        self.assertEqual(d['mode'], 'SHADOW')


class TestScores(unittest.TestCase):
    def test_not_scoreable_is_abstention(self):
        scores, notes = load_scores(EXAMPLES)
        self.assertEqual(sorted(s['stream']['stream_id'] for s in scores), ['M1', 'M5-D01'])
        view = synth_view('deploy')
        # revision 2: only bound records pass the score gate; bind the examples to this view (VIEW subject)
        scores = [bind(s, view, subject={'kind': 'VIEW', 'id': 'view'}) for s in scores]
        a = decide(view, {}, at='+450', data_state='SYNTHETIC')[0]
        b, tb, _ = decide(view, {}, at='+450', data_state='SYNTHETIC', scores=scores)
        valid(self, b, tb)
        pa = {h['hypothesis_id']: h['posterior'] for h in a['hypotheses']}
        pb = {h['hypothesis_id']: h['posterior'] for h in b['hypotheses']}
        self.assertEqual(pa, pb)
        mev = {e['evidence_id'] for e in b['evidence'] if e['kind'] == 'MODEL_SCORE'}
        self.assertEqual(len(mev), 2)
        for h in b['hypotheses']:
            self.assertFalse(mev & set(h['supporting_evidence_ids'] + h['contradicting_evidence_ids']))
        for r in tb['rounds']:
            for u in r['hypothesis_updates']:
                self.assertNotIn('MODEL_SCORE_LOOKUP', u['reason'])


class TestDeterminism(unittest.TestCase):
    def test_same_inputs_same_records(self):
        for f in FIXTURES:
            view, prov = load_view(f)
            a = decide(view, prov, source_git_sha='2' * 40)
            view2, prov2 = load_view(f)
            b = decide(view2, prov2, source_git_sha='2' * 40)
            self.assertEqual(json.dumps(a[0], sort_keys=True), json.dumps(b[0], sort_keys=True))
            self.assertEqual(json.dumps(a[1], sort_keys=True), json.dumps(b[1], sort_keys=True))

    def test_timestamps_derive_from_view(self):
        view, prov = load_view(FIXTURES[1])
        d, t, _ = decide(view, prov)
        self.assertEqual(t['started_at'][:19], view.raw['window']['end'][:19])
        self.assertGreaterEqual(ts(d['decided_at']), ts(t['ended_at']))


class TestBlinding(unittest.TestCase):
    @lab(os.path.isfile(INDEX))
    def test_no_episode_ids_in_source(self):
        ids = [e['episode_id'] for e in _json(INDEX)['episodes']]
        shas = [e['brainview_sha256'] for e in _json(INDEX)['episodes']]
        self.assertTrue(ids)
        hits = []
        for root, dirs, files in os.walk(APP):
            dirs[:] = [d for d in dirs if d != '__pycache__']
            for n in files:
                p = os.path.join(root, n)
                try:
                    text = _text(p)
                except OSError:
                    continue
                for x in ids + shas:
                    if x in text or x[3:] in text:
                        hits.append((p, x))
        self.assertEqual(hits, [])

    def test_no_scenario_or_family_tables_in_source(self):
        pat = re.compile(r'\bF0[1-9]\b|\b(?:QW|DC|FO)-1v?\d?\b')
        for root, dirs, files in os.walk(os.path.join(APP, 'odys_brain')):
            for n in files:
                if n.endswith('.py'):
                    self.assertIsNone(pat.search(_text(os.path.join(root, n))), n)

    def test_input_allowlist_guard(self):
        """Run the CLI in-process with open() instrumented: every file read is an allowed Brain input or a schema."""
        opened = []
        real_open, real_io_open = builtins.open, io.open

        def spy(file, mode='r', *a, **k):
            if isinstance(file, (str, bytes, os.PathLike)) and not any(c in mode for c in 'wax+'):
                opened.append(os.path.realpath(file))
            return real_open(file, mode, *a, **k)
        import brain as cli
        first = len(guard.OPENED)       # guard.OPENED is process-wide: judge only what this decide run opened
        with tempfile.TemporaryDirectory() as tmp:
            builtins.open = io.open = spy
            try:
                with contextlib.redirect_stdout(io.StringIO()):
                        rc = cli.main(['decide', '--brainview', FIXTURES[0], '--scores', EXAMPLES, '--out',
                                   os.path.join(tmp, 'o'), '--source-sha', '3' * 40])
            finally:
                builtins.open, io.open = real_open, real_io_open
        self.assertEqual(rc, 0)
        schemas = os.path.realpath(os.path.join(REPO, 'contracts', 'schemas'))
        out_dir = os.path.realpath(tmp)
        reads = [p for p in opened if not p.startswith(out_dir)]
        self.assertIn(os.path.realpath(FIXTURES[0]), reads)
        allowed = {os.path.realpath(FIXTURES[0])} | {os.path.realpath(os.path.join(EXAMPLES, n))
                                                    for n in os.listdir(EXAMPLES) if n.endswith('.json')}
        allowed |= {os.path.join(schemas, n) for n in os.listdir(schemas)}
        self.assertLessEqual(set(reads), allowed, sorted(set(reads) - allowed))
        for p in reads:
            if p.startswith(schemas + os.sep):
                continue
            ok = False
            for kind in ('brainview', 'index', 'score'):
                try:
                    guard.check(p, kind)
                    ok = True
                except Refused:
                    pass
            self.assertTrue(ok, 'the Brain opened a non-allowlisted path: %s' % p)
            self.assertNotIn('EPISODE.json', p)
            self.assertNotIn(os.sep + 'journal' + os.sep, p)
            self.assertNotIn(os.sep + 'evaluator' + os.sep, p)
        self.assertLessEqual({k for _, k in guard.OPENED[first:]}, {'brainview', 'index', 'score', 'authority'})
        # the one authority read is the projected levels file (committed default here), never evaluator output
        from odys_brain import authority
        self.assertLessEqual({p for p, k in guard.OPENED[first:] if k == 'authority'}, {os.path.realpath(authority.DEFAULT_PATH)})


if __name__ == '__main__':
    unittest.main()
