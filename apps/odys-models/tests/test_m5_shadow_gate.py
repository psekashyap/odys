"""M5_SHADOW_COMPUTATIONAL_PARITY: a separate evidence class that can let M5-D01/M5-D02 score in SHADOW only, never golden
parity. THROWAWAY keys and temporary paths only (the Keyed harness of test_m5_parity_gate): nothing in the repository is
written, no dataset is read, nothing is scored.

    ~/odys-venvs/models/bin/python3 -I -B apps/odys-models/tests/test_m5_shadow_gate.py

Run it with the models runtime: the evidence is bound to the runtime it was produced on (Python 3.12.3, NumPy 2.5.4), so
under any other interpreter the class must refuse, and the tests that need acceptance are skipped (with the reason).

The questions: in the shipped state, does anything change? After a key ceremony, is the complete chain honoured as this
class and only as this class? Does removing or changing any one link (adoption, signature, namespace, scope, evidence bytes,
recorded numbers, fitted identity, files, adapter, wrapper, runtime, threshold) refuse it? Is a golden FAIL ever overridden?
"""
import json
import os
import shutil
import sys
import types
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import test_m5_parity_gate as G  # noqa: E402  (the Keyed harness: throwaway signer pinned through temporary paths)
from odys_models import common, inventory, parity, runner, trust  # noqa: E402

UNVERIFIED = 'GOLDEN_VECTOR_PARITY_UNVERIFIED'
STREAMS = ('M5-D01', 'M5-D02')
SC = parity.M5_SC_CLASS


def _evidence_runtime():
    with open(os.path.join(parity.M5_SC_DIR, 'm5-computational-ubuntu.json')) as fh:
        return json.load(fh)['runtime']


EVIDENCE_RUNTIME = _evidence_runtime()
ON_EVIDENCE_RUNTIME = parity.m5_sc_runtime() == EVIDENCE_RUNTIME
PACKAGE = os.path.expanduser('~/odys-inbox/m5-computational-reference/M5-COMPUTATIONAL-REFERENCE-20261123.tar.gz')
NEEDS_RUNTIME = unittest.skipUnless(ON_EVIDENCE_RUNTIME, 'not the runtime the evidence was produced on (use ~/odys-venvs/models)')


def h(obj):
    return common.contracts().sha256_obj(obj)


def variant(b, hashes=None, **spec_kw):
    """A copy of bundle b whose spec attributes / file hashes are replaced: what a changed artifact or inventory looks like."""
    spec = types.SimpleNamespace(stream_id=b.spec.stream_id, kind=b.spec.kind, raw=dict(b.spec.raw), features=list(b.spec.features),
                                 threshold=dict(b.spec.threshold))
    for k, v in spec_kw.items():
        setattr(spec, k, v)
    return types.SimpleNamespace(ok=True, spec=spec, hashes=dict(b.hashes) if hashes is None else hashes,
                                 artifact_sha256=b.artifact_sha256, packages=dict(b.packages))


class Shipped(unittest.TestCase):
    """The committed state: the operator's signed SHADOW_ONLY adoption (2026-11-24) and its pinned signer. Golden parity
    stays UNVERIFIED; the streams open only under this class, and only on the runtime the evidence was produced on."""

    @classmethod
    def setUpClass(cls):
        cls.specs = inventory.load()
        cls.bundles = {sid: trust.Bundle(cls.specs[sid]) for sid in STREAMS}
        cls.rec = parity.load_record()

    def test_the_committed_adoption_is_signed_and_shadow_only(self):
        self.assertEqual(G.sha(G.read(parity.M5_SC_ADOPTION_FILE)), 'f42324a453260a9230a60ab7b75f71e0522e37f8161b770ace45d1fa0f4cdd6e')
        ad, why = parity.m5_sc_adoption()
        self.assertIsNone(why)
        self.assertEqual((ad['decided_by'], ad['scope'], ad['historical_golden_parity']), ('example-owner', 'SHADOW_ONLY', False))
        self.assertIn('TRAINING_WINDOW_ALIGNMENT_UNVERIFIED (solely for experimental shadow scoring)', ad['accepted_limitations'])
        for authority in ('historical golden-vector parity', 'production operation', 'influence on Brain decisions', 'QUALIFY', 'remediation'):
            self.assertIn(authority, ad['not_authorized'])
        self.assertIsNone(parity.m5_adoption(), 'no golden adoption exists')

    def test_golden_stays_unverified_and_only_this_class_opens(self):
        for sid in STREAMS:
            with self.subTest(sid):
                b = self.bundles[sid]
                self.assertTrue(b.ok, b.detail)
                self.assertEqual(parity.golden_honoured(self.rec.get(sid), b)[:2], (False, UNVERIFIED))
                ok, reason, detail = parity.honoured(self.rec.get(sid), b)
                if ON_EVIDENCE_RUNTIME:
                    self.assertEqual((ok, reason), (True, None), detail)
                    self.assertTrue(detail.startswith(parity.M5_SC_PASS_PREFIX), detail)
                else:       # another interpreter: the evidence's runtime binding refuses
                    self.assertEqual((ok, reason), (False, UNVERIFIED))
                    self.assertIn('runtime', detail)

    def test_the_golden_record_still_says_unverified(self):
        for sid in STREAMS:
            self.assertEqual(self.rec[sid]['status'], 'UNVERIFIED')

    def test_the_committed_evidence_verifies(self):
        docs, why = parity.m5_sc_evidence()
        self.assertIsNone(why)
        self.assertEqual(docs['files_sha256']['VERIFICATION-RECORD.json'], '25f78623a6ef6968cdd995a433383965dc34f249c48667a84dfd68d96119484e')

    def test_the_evidence_is_a_pass_and_binds_what_would_score(self):
        docs, _ = parity.m5_sc_evidence()
        for sid in STREAMS:
            with self.subTest(sid):
                problems = parity.m5_sc_pass_problems(sid, docs)
                if ON_EVIDENCE_RUNTIME:
                    self.assertEqual(problems, [])
                else:           # another interpreter (CI): the evidence's runtime binding is the one and only problem
                    self.assertEqual(len(problems), 1, problems)
                    self.assertIn('runtime', problems[0])
                self.assertEqual(parity.m5_sc_binding_problems(self.bundles[sid], parity.m5_sc_entry(self.bundles[sid])), [])

    def test_another_runtime_is_refused_by_the_evidence(self):
        docs, _ = parity.m5_sc_evidence()
        real = parity.m5_sc_runtime
        self.addCleanup(setattr, parity, 'm5_sc_runtime', real)
        parity.m5_sc_runtime = lambda: dict(real(), numpy='2.5.3')
        self.assertTrue(any('runtime' in w for w in parity.m5_sc_pass_problems('M5-D01', docs)))

    def test_the_gate_takes_no_verifier_and_no_adoption_argument(self):
        import inspect
        self.assertEqual(list(inspect.signature(parity.m5_sc_adoption).parameters), [])
        self.assertEqual(list(inspect.signature(parity.m5_shadow_computational).parameters), ['entry', 'bundle', 'golden'])

    def test_only_the_gate_consults_the_class(self):
        """m5_shadow_computational is called from honoured() and nowhere else in the product: the runner and the scorer reach
        it only through the one gate they already call."""
        import ast
        calls = []
        for root, dirs, files in os.walk(os.path.dirname(G.APP)):
            dirs[:] = [d for d in dirs if d not in ('tests', 'node_modules', '__pycache__', 'web')]
            for f in files:
                if f.endswith('.py') and not f.startswith('test_'):
                    path = os.path.join(root, f)
                    with open(path) as fh:
                        try:
                            tree = ast.parse(fh.read())
                        except SyntaxError:
                            continue
                    for node in ast.walk(tree):
                        if isinstance(node, ast.Call) and getattr(node.func, 'attr', getattr(node.func, 'id', None)) in ('m5_shadow_computational', 'm5_sc_adoption'):
                            calls.append(os.path.relpath(path, G.APP))
        self.assertEqual(sorted(set(calls)), [os.path.join('odys_models', 'parity.py')])


class ChainBase(G.Keyed):
    """After a key ceremony (throwaway key pinned through temporary paths), with the evidence copied to a temporary directory.
    Helpers only, no tests (test_m5_shadow_scoring builds on it)."""

    def setUp(self):
        super().setUp()
        for k in ('M5_SC_ADOPTION_FILE', 'M5_SC_DIR', 'M5_SC_EVIDENCE_SHA256SUMS', 'M5_SC_STREAMS', 'M5_SC_SCORER_SHA256',
                  'm5_sc_runtime', 'm5_sc_evidence'):
            self.addCleanup(setattr, parity, k, getattr(parity, k))
        if not ON_EVIDENCE_RUNTIME:
            # another interpreter (CI): the chain logic is tested against the runtime the evidence names; the runtime binding
            # itself is tested on the real runtime (Shipped.test_another_runtime_is_refused_by_the_evidence and above)
            parity.m5_sc_runtime = lambda: dict(EVIDENCE_RUNTIME)
        parity.M5_SC_ADOPTION_FILE = os.path.join(self.d, 'M5-SHADOW-COMPUTATIONAL-ADOPTION.json')
        ev = os.path.join(self.d, 'evidence')
        shutil.copytree(parity.M5_SC_DIR, ev)
        parity.M5_SC_DIR = ev
        self.specs = inventory.load()
        self.b = {sid: trust.Bundle(self.specs[sid]) for sid in STREAMS}
        self.rec = parity.load_record()

    def record(self, streams=STREAMS, **kw):
        a = {'fixture': 'SYNTHETIC', 'schema': parity.M5_SC_ADOPTION_SCHEMA, 'decision': parity.M5_SC_DECISION, 'scope': parity.M5_SC_SCOPE,
             'historical_golden_parity': False, 'decided_by': G.OPERATOR, 'evidence_sha256sums_sha256': parity.M5_SC_EVIDENCE_SHA256SUMS,
             'reference_package_sha256': parity.M5_SC_PACKAGE_SHA256,
             'streams': streams if isinstance(streams, dict) else {sid: {'entry_sha256': h(parity.m5_sc_entry(self.b[sid]))} for sid in streams}}
        for k, v in kw.items():
            if v is G.DROP:
                a.pop(k, None)
            else:
                a[k] = v
        return json.dumps(a, sort_keys=True)

    def adopt(self, ns=parity.M5_SC_NS, key=None, **kw):
        self.put(parity.M5_SC_ADOPTION_FILE, self.record(**kw), ns, key)

    def gate(self, sid, b=None, entry=G.DROP):
        return parity.honoured(self.rec.get(sid) if entry is G.DROP else entry, b or self.b[sid])

    def refused(self, sid='M5-D01', b=None, needle=None):
        ok, reason, detail = self.gate(sid, b)
        self.assertEqual((ok, reason), (False, UNVERIFIED), detail)
        self.assertIn(SC + ' not honoured', detail)
        if needle:
            self.assertIn(needle, detail)

    def repin_evidence(self, name, edit):
        """Change an evidence file consistently: rewrite it, rewrite SHA256SUMS (and the record's own binding) and re-pin, so
        that only the fixed PASS rule stands between the edit and a pass."""
        p = os.path.join(parity.M5_SC_DIR, name)
        with open(p) as fh:
            doc = json.load(fh)
        edit(doc)
        G.write(p, json.dumps(doc))
        sums = {}
        for line in G.read(os.path.join(parity.M5_SC_DIR, 'SHA256SUMS')).decode().splitlines():
            hh, _, n = line.partition('  ')
            sums[n] = hh
        sums[name] = G.sha(G.read(p))
        if name != 'VERIFICATION-RECORD.json':
            rp = os.path.join(parity.M5_SC_DIR, 'VERIFICATION-RECORD.json')
            r = json.loads(G.read(rp))
            r['files_sha256'][name] = sums[name]
            G.write(rp, json.dumps(r))
            sums['VERIFICATION-RECORD.json'] = G.sha(G.read(rp))
        text = ''.join('%s  %s\n' % (sums[n], n) for n in parity.M5_SC_EVIDENCE_FILES).encode()
        G.write(os.path.join(parity.M5_SC_DIR, 'SHA256SUMS'), text)
        parity.M5_SC_EVIDENCE_SHA256SUMS = G.sha(text)


class Chain(ChainBase):
    """The chain itself: honoured as this class only, and refused when any link is removed or changed."""

    def test_the_complete_chain_is_honoured_as_this_class_only(self):
        with open(common.PARITY_FILE, 'rb') as fh:
            golden_bytes = fh.read()
        self.adopt()
        for sid in STREAMS:
            with self.subTest(sid):
                ok, reason, detail = self.gate(sid)
                self.assertEqual((ok, reason), (True, None), detail)
                self.assertTrue(detail.startswith(SC + ' (SHADOW scoring only;'), detail)
                self.assertIn('NOT historical golden-vector parity', detail)
                self.assertNotIn('PASS n=', detail)
                self.assertIn(parity.golden_honoured(self.rec.get(sid), self.b[sid])[2], detail, 'the golden refusal stays visible')
                self.assertEqual(parity.golden_honoured(self.rec.get(sid), self.b[sid])[:2], (False, UNVERIFIED))
                self.b[sid].scorer.require_parity()                     # the scorer's own gate opens with the same chain
        ctx = runner.Context()                                          # the runner's gate too, and its summary names the class
        for sid in STREAMS:
            self.assertTrue(ctx.parity[sid][0], ctx.parity[sid][2])
            self.assertTrue(ctx.parity[sid][2].startswith(SC))
        for sid in ('M1', 'M2', 'M3', 'M4'):                         # the other streams keep exactly the golden gate
            if ctx.bundles[sid].ok:
                self.assertEqual(ctx.parity[sid], parity.golden_honoured(self.rec.get(sid), ctx.bundles[sid]))
        with open(common.PARITY_FILE, 'rb') as fh:
            self.assertEqual(fh.read(), golden_bytes, 'the golden parity record is never written')

    def test_each_adoption_link_is_required(self):
        other = self.keygen('other')
        cases = {
            'an unsigned record': lambda: self.put(parity.M5_SC_ADOPTION_FILE, self.record()),
            'a signature by a key that is not pinned': lambda: self.adopt(key=other),
            'a golden adoption signature': lambda: self.adopt(ns=parity.M5_ADOPTION_NS),
            'an export signature': lambda: self.adopt(ns=parity.M5_EXPORT_NS),
            'the golden decision': lambda: self.adopt(decision='ADOPT_M5_AUTHENTIC_PARITY'),
            'the golden schema': lambda: self.adopt(schema=parity.M5_ADOPTION_SCHEMA),
            'a production scope': lambda: self.adopt(scope='PRODUCTION'),
            'no scope': lambda: self.adopt(scope=G.DROP),
            'a claim of golden parity': lambda: self.adopt(historical_golden_parity=True),
            'no golden-parity statement': lambda: self.adopt(historical_golden_parity=G.DROP),
            'other evidence': lambda: self.adopt(evidence_sha256sums_sha256='e' * 64),
            'another reference package': lambda: self.adopt(reference_package_sha256='e' * 64),
            'another signer name': lambda: self.adopt(decided_by='someone-else'),
            'the entry of the other detector': lambda: self.adopt(streams={'M5-D01': {'entry_sha256': h(parity.m5_sc_entry(self.b['M5-D02']))}}),
            'M5-D01 not adopted': lambda: self.adopt(streams=('M5-D02',)),
            'no stream adopted': lambda: self.adopt(streams=()),
            'a record that is not JSON': lambda: self.put(parity.M5_SC_ADOPTION_FILE, self.record()[:-1], parity.M5_SC_NS),
            'the signer no longer pinned': lambda: (self.adopt(), setattr(parity, 'M5_ALLOWED_SIGNERS_SHA256', None)),
        }
        for name, step in cases.items():
            with self.subTest(name):
                self.pin('%s %s\n' % (G.OPERATOR, self.public(self.key)))
                step()
                self.refused()
        self.pin('%s %s\n' % (G.OPERATOR, self.public(self.key)))
        self.adopt(streams=('M5-D02',))
        self.assertTrue(self.gate('M5-D02')[0], 'adopting one detector adopts that one only')

    def test_evidence_tampering_is_refused(self):
        self.adopt()
        self.assertTrue(self.gate('M5-D01')[0])
        ev = parity.M5_SC_DIR
        clean = os.path.join(self.d, 'clean')
        shutil.copytree(ev, clean)

        def restore():
            shutil.rmtree(ev, ignore_errors=True)
            shutil.copytree(clean, ev)
            parity.M5_SC_EVIDENCE_SHA256SUMS = G.sha(G.read(os.path.join(ev, 'SHA256SUMS')))

        def flip_byte():
            p = os.path.join(ev, 'wrapper-result.json')
            data = bytearray(G.read(p))
            data[data.index(b'"PASS"') + 1] = ord('F')
            G.write(p, bytes(data))

        def set_path(name, path, value):
            def edit(doc):
                x = doc
                for k in path[:-1]:
                    x = x[k]
                x[path[-1]] = value
            return lambda: self.repin_evidence(name, edit)

        cases = {
            'one byte of an evidence file': (flip_byte, 'differs from its SHA256SUMS'),
            'an evidence file removed': (lambda: os.remove(os.path.join(ev, 'wrapper_check.py')), 'missing'),
            'the evidence not committed': (lambda: shutil.rmtree(ev), 'not committed'),
            'a re-hashed SHA256SUMS that is not the pinned one': (lambda: G.write(os.path.join(ev, 'SHA256SUMS'), G.read(os.path.join(ev, 'SHA256SUMS')) + b'\n'), 'not the pinned'),
            'an exact-score mismatch (re-pinned)': (set_path('wrapper-result.json', ('detectors', 'M5-D01', 'exact_score_mismatches'), 1), 'not exact'),
            'a numerical error beyond 1e-12 (re-pinned)': (set_path('m5-computational-ubuntu.json', ('detectors', 'D01', 'max_absolute_score_error'), 1e-9), 'not exact'),
            'a status mismatch (re-pinned)': (set_path('wrapper-result.json', ('detectors', 'M5-D01', 'm5_compare', 'status_mismatches'), 1), 'not exact'),
            'a normalization mismatch (re-pinned)': (set_path('wrapper-result.json', ('detectors', 'M5-D01', 'normalization_mismatches'), 2), 'normalization'),
            'a negative control that agreed (re-pinned)': (set_path('wrapper-result.json', ('detectors', 'M5-D01', 'negative_controls', 'misordered_values', 'ok'), True), 'negative control'),
            'a tampered model the wrapper accepted (re-pinned)': (set_path('wrapper-result.json', ('detectors', 'M5-D01', 'negative_controls', 'tampered_coefficient_constructor'), 'ACCEPTED'), 'negative control'),
            'an open score gate (re-pinned)': (set_path('wrapper-result.json', ('detectors', 'M5-D01', 'negative_controls', 'score_gate'), 'OPEN'), 'negative control'),
            'a verifier control that did not fail (re-pinned)': (set_path('m5-computational-ubuntu.json', ('detectors', 'D01', 'negative_controls', 'changed_parameter_identity_rejected'), False), 'negative control'),
            'a positive control that did not hold (re-pinned)': (set_path('wrapper-result.json', ('detectors', 'M5-D01', 'positive_controls', 'row_order_reversed_same_result'), False), 'positive control'),
            'a claim of golden parity (re-pinned)': (set_path('VERIFICATION-RECORD.json', ('historical_golden_parity',), True), 'historical_golden_parity'),
            'another reference package (re-pinned)': (set_path('VERIFICATION-RECORD.json', ('reference_package', 'sha256'), 'e' * 64), 'reference package'),
            'another fitted identity (re-pinned)': (set_path('m5-computational-ubuntu.json', ('detectors', 'D01', 'model_identity'), 'e' * 64), 'fitted model identity'),
            'another normalization state (re-pinned)': (set_path('wrapper-result.json', ('detectors', 'M5-D01', 'identities', 'normalization_state'), 'e' * 64), 'normalization state'),
            'another source commit (re-pinned)': (set_path('VERIFICATION-RECORD.json', ('source_commit',), 'e' * 40), 'not for source'),
            'another runtime (re-pinned)': (set_path('m5-computational-ubuntu.json', ('runtime', 'numpy'), '2.5.3'), 'runtime'),
        }
        for name, (step, needle) in cases.items():
            with self.subTest(name):
                restore()
                step()
                self.adopt(evidence_sha256sums_sha256=parity.M5_SC_EVIDENCE_SHA256SUMS)     # the operator signs the changed evidence
                self.refused(needle=needle)
        restore()
        self.adopt()
        self.assertTrue(self.gate('M5-D01')[0], 'the untouched evidence passes again')

    def test_identity_and_binding_mismatches_are_refused(self):
        self.adopt()
        b = self.b['M5-D01']
        real_closure, real_runtime = parity.m5_adapter_closure, parity.m5_sc_runtime
        files = dict(b.hashes, **{'M5-D01-NORMALIZATION-STATE.json': 'e' * 64})
        cases = {
            'another fitted identity in the inventory': (variant(b, raw=dict(b.spec.raw, fitted_model_identity='e' * 64)), None, 'fitted model identity'),
            'reordered features': (variant(b, features=list(reversed(b.spec.features))), None, 'feature schema or order'),
            'a changed normalization state file': (variant(b, hashes=files), None, 'artifact or normalization files'),
            'a stream with a threshold': (variant(b, threshold={'defined': True, 'value': 1.0}), None, 'threshold'),
            'changed adapter sources': (b, lambda: setattr(parity, 'm5_adapter_closure', lambda: 'e' * 64), 'adapter v1.3'),
            'a changed FormulaArtifact wrapper': (b, lambda: setattr(parity, 'M5_SC_SCORER_SHA256', 'e' * 64), 'wrapper source'),
            'another runtime': (b, lambda: setattr(parity, 'm5_sc_runtime', lambda: dict(real_runtime(), python='3.12.4')), 'runtime'),
        }
        for name, (bb, step, needle) in cases.items():
            with self.subTest(name):
                parity.m5_adapter_closure, parity.m5_sc_runtime = real_closure, real_runtime
                parity.M5_SC_SCORER_SHA256 = '14fe68407880c05879a7f2ee4c9b309607e5bffa1ee07aea2b84681cd145ef7a'
                if step:
                    step()
                self.refused(b=bb, needle=needle)
        parity.m5_adapter_closure, parity.m5_sc_runtime = real_closure, real_runtime

    def test_the_replay_variable_can_only_close_the_class(self):
        """ODYS_REPLAY_M5_SHADOW_GATE=CLOSED_AS_RECORDED (replay of evidence recorded before the adoption) returns exactly the
        golden result; any other value, or none, changes nothing."""
        self.adopt()
        self.addCleanup(os.environ.pop, parity.M5_SC_REPLAY_ENV, None)
        golden = parity.golden_honoured(self.rec.get('M5-D01'), self.b['M5-D01'])
        os.environ[parity.M5_SC_REPLAY_ENV] = parity.M5_SC_REPLAY_CLOSED
        self.assertEqual(self.gate('M5-D01'), golden)
        self.assertIsNone(parity.m5_sc_provenance(self.gate('M5-D01')))
        for other in ('OPEN', 'closed_as_recorded', ''):
            os.environ[parity.M5_SC_REPLAY_ENV] = other
            self.assertTrue(self.gate('M5-D01')[0], other)
        os.environ.pop(parity.M5_SC_REPLAY_ENV)
        self.assertTrue(self.gate('M5-D01')[0])

    def test_a_golden_fail_is_never_overridden(self):
        self.adopt()
        fail = dict(self.rec['M5-D01'], status='FAIL', max_abs_diff=1.0, status_mismatches=3)
        ok, reason, detail = self.gate('M5-D01', entry=fail)
        self.assertEqual((ok, reason), (False, 'GOLDEN_VECTOR_PARITY_FAILED'))
        self.assertNotIn(SC, detail)

    def test_only_an_absent_or_unverified_golden_entry_is_stood_in_for(self):
        """Review finding 1: the golden gate also says UNVERIFIED for a refused golden PASS (an integrity alarm) and for a status
        it does not know. The class must not hide either; it stands in only for no entry or status exactly UNVERIFIED."""
        self.adopt()
        base = self.rec['M5-D01']
        self.assertTrue(self.gate('M5-D01', entry=None)[0], 'no golden entry at all')
        self.assertTrue(self.gate('M5-D01', entry=dict(base, status='UNVERIFIED'))[0])
        cases = {'a misspelled fail': dict(base, status='fail'), 'an unknown status': dict(base, status='INCONCLUSIVE'),
                 'a golden PASS whose numbers contradict it': dict(base, status='PASS', max_abs_diff=0.5, status_mismatches=7)}
        for name, e in cases.items():
            with self.subTest(name):
                got = self.gate('M5-D01', entry=e)
                self.assertEqual(got, parity.golden_honoured(e, self.b['M5-D01']))
                self.assertFalse(got[0])
                self.assertNotIn(SC, got[2])

    def test_a_shadow_signed_record_is_no_golden_adoption(self):
        """The reverse replay: the shadow adoption, presented as the golden adoption record, must not verify as one."""
        self.adopt()
        self.put(parity.M5_ADOPTION_FILE, G.read(parity.M5_SC_ADOPTION_FILE), parity.M5_SC_NS)
        self.assertIsNone(parity.m5_adoption())
        self.put(parity.M5_ADOPTION_FILE, self.record(schema=parity.M5_ADOPTION_SCHEMA, decision='ADOPT_M5_AUTHENTIC_PARITY'), parity.M5_SC_NS)
        self.assertIsNone(parity.m5_adoption(), 'a golden-shaped record signed in the shadow namespace')

    def test_other_streams_never_consult_the_class(self):
        self.adopt()
        b = trust.Bundle(self.specs['M1'])
        for entry in (None, dict(self.rec['M1'], status='UNVERIFIED')):
            self.assertEqual(parity.honoured(entry, b), parity.golden_honoured(entry, b))

    def test_the_scorer_entry_point_follows_the_same_chain(self):
        scorer = self.b['M5-D02'].scorer
        with self.assertRaises(common.TrustError):
            scorer.require_parity()
        self.adopt()
        scorer.require_parity()
        p = os.path.join(parity.M5_SC_DIR, 'm5-computational-ubuntu.json')
        G.write(p, G.read(p) + b' ')
        with self.assertRaises(common.TrustError) as cm:
            scorer.require_parity()
        self.assertEqual(cm.exception.reason, UNVERIFIED)

    def test_a_check_that_cannot_run_is_a_refusal(self):
        self.adopt()

        def boom():
            raise RuntimeError('synthetic failure')
        parity.m5_sc_evidence = boom
        ok, reason, detail = self.gate('M5-D01')
        self.assertEqual((ok, reason), (False, UNVERIFIED))
        self.assertIn('check failed: RuntimeError', detail)


if __name__ == '__main__':
    unittest.main(verbosity=1)
