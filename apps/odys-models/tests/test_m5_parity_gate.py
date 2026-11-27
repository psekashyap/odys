"""M5 stays behind the abstention gate. SYNTHETIC records and THROWAWAY keys only: no reference export exists, no custody CSV
is read, no model runtime is needed. The fitted artifacts are loaded (hash-checked) but never scored here.

    python3 -I -B apps/odys-models/tests/test_m5_parity_gate.py

The one question these tests answer: can an M5 stream emit SCORED without a training-host export that the operator signed,
a comparison that passed, and an adoption record that the operator signed? The answer must be no, including for records
that merely claim those things.

Two states are tested. The SHIPPED state: no signer is pinned, so nothing verifies and nothing is honoured. And the state
AFTER a key ceremony (the classes built on Keyed): a throwaway key is the pinned signer, through temporary paths only (the
module constants are patched and restored; nothing is written in the repository). There the complete chain is honoured,
and each link is shown to be required by removing it alone.
"""
import builtins
import contextlib
import copy
import hashlib
import io
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import types
import unittest

APP = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, APP)
from odys_models import common, inventory, parity, runner, trust  # noqa: E402

SHA = 'd' * 64
STREAMS = ('M5-D01', 'M5-D02')
KEYGEN = '/usr/bin/ssh-keygen'
OPERATOR = 'synthetic-operator'
UNVERIFIED = 'GOLDEN_VECTOR_PARITY_UNVERIFIED'
DROP = object()
FAKE_CSV = '/nonexistent/SYNTHETIC-FEATURES.csv'
# the three lines of a synthetic export's SHA256SUMS: what the activation commit adds as the export seal
SEAL = ''.join('%s  %s\n' % (c * 64, n) for c, n in (('1', 'EXPORT-HEADER.json'), ('2', 'M5-D01-REFERENCE-SCORES.jsonl'),
                                                      ('3', 'M5-D02-REFERENCE-SCORES.jsonl'))).encode()
# our scorer's rows on the synthetic export of write_export(): nine windows of one series, the last two scored
OURS = [('ep-synthetic', w, 'svc-001', 'EARLY' if w < 7 else 'SCORED', None if w < 7 else '1/2') for w in range(9)]


def sha(data):
    return hashlib.sha256(data).hexdigest()


def write(path, data):
    with open(path, 'wb') as f:
        f.write(data if isinstance(data, bytes) else data.encode())


def read(path):
    with open(path, 'rb') as f:
        return f.read()


def bundle(kind='FITTED_FORMULA'):
    return types.SimpleNamespace(ok=True, reason=None, detail=None, artifact_sha256=SHA, packages={}, hashes={'M5-D01-FITTED-MODEL.json': SHA},
                                 spec=types.SimpleNamespace(kind=kind, stream_id='M5-D01', raw={'fitted_model_identity': 'f' * 64}))


def entry(**kw):
    """A complete synthetic PASS entry for M5-D01: every binding and every number the gate asks for."""
    e = {'stream': 'M5-D01', 'status': 'PASS', 'n': 10, 'n_scored': 4, 'key_mismatches': 0, 'status_mismatches': 0, 'within_tolerance': 4,
         'max_abs_diff': 0.0, 'tolerance': {'kind': 'abs', 'value': 1e-12}, 'scored_exact_digest': {'ours': 'e' * 64, 'reference': 'e' * 64},
         'negative_control': {'agrees': False, 'key_mismatches': 0, 'status_mismatches': 0, 'n_scored': 4, 'within_tolerance': 3, 'sha256': '9' * 64},
         'artifact_sha256': SHA, 'files_sha256': {'M5-D01-FITTED-MODEL.json': SHA}, 'fitted_model_identity': 'f' * 64,
         'adapter_sources_sha256': 'c' * 64, 'recorded_scores_sha256': '2' * 64,
         'reference': {'class': parity.M5_REFERENCE_CLASS, 'export_sha256sums_sha256': sha(SEAL), 'signed_by': OPERATOR},
         'runtime': {'packages': {}, 'platform': common.platform_id(), 'python': common.python_version()}}
    e.update(kw)
    return e


def forged(**kw):
    """The reviewer's reproduction of F1: a hand-written PASS with the right artifact, file, adapter and runtime bindings and a
    reference that only CLAIMS a class and an export hash. No export, no comparison."""
    e = {'stream': 'M5-D01', 'status': 'PASS', 'n': 10, 'max_abs_diff': 0.0, 'tolerance': {'kind': 'abs', 'value': 1e-12},
         'artifact_sha256': SHA, 'files_sha256': {'M5-D01-FITTED-MODEL.json': SHA}, 'fitted_model_identity': 'f' * 64,
         'adapter_sources_sha256': 'c' * 64, 'reference': {'class': parity.M5_REFERENCE_CLASS, 'export_sha256sums_sha256': 'b' * 64},
         'runtime': {'packages': {}, 'platform': common.platform_id(), 'python': common.python_version()}}
    e.update(kw)
    return e


def adoption(e, **kw):
    a = {'fixture': 'SYNTHETIC', 'schema': parity.M5_ADOPTION_SCHEMA, 'decision': 'ADOPT_M5_AUTHENTIC_PARITY', 'decided_by': OPERATOR,
         'export_sha256sums_sha256': sha(SEAL), 'streams': {'M5-D01': {'entry_sha256': common.contracts().sha256_obj(e)}}}
    a.update(kw)
    return a


def edited(e, path, value):
    """A deep copy of e with the value at path replaced (DROP removes the key)."""
    e = copy.deepcopy(e)
    x = e
    for k in path[:-1]:
        x = x[k]
    if value is DROP:
        del x[path[-1]]
    else:
        x[path[-1]] = value
    return e


@contextlib.contextmanager
def replaced_after_first_open(swaps):
    """{path: bytes}: each of these files is replaced on disk the moment it has been opened once. The first open sees the
    original bytes; any later open of that path, by this process or by a child, sees the replacement. Code that checks one
    read and uses another is caught."""
    real, pending = builtins.open, dict(swaps)

    def opener(file, mode='r', *a, **kw):
        if isinstance(file, str) and file in pending:
            with real(file, 'rb') as f:
                first = f.read()
            write(file, pending.pop(file))
            return io.BytesIO(first) if 'b' in mode else io.StringIO(first.decode())
        return real(file, mode, *a, **kw)

    builtins.open = opener
    try:
        yield
    finally:
        builtins.open = real


def write_export(d, header=None, extra=None, rows=None):
    """A synthetic export in directory d that is right in every field the repository can check, over nine rows per detector.
    Returns {file name: bytes}."""
    specs = inventory.load()
    rt, closure = parity.m5_training_facts(specs['M5-D01'])[:2]
    trees = common.read_json(specs['M5-D01'].file_path('TRAINING-MANIFEST.json'))['frozen_chain']['frozen_trees']
    rows = rows or {d_: [json.dumps(['ep-synthetic', w, 'svc-001', d_, 'INELIGIBLE_WINDOW' if w < 7 else 'OPERATIONAL_SCORE',
                                     None if w < 7 else '1/2', None if w < 7 else (0.5).hex()]) for w in range(9)] for d_ in ('D01', 'D02')}
    files = {'M5-%s-REFERENCE-SCORES.jsonl' % d_: '\n'.join(r) + '\n' for d_, r in rows.items()}
    hdr = {'fixture': 'SYNTHETIC', 'schema': parity.M5_EXPORT_SCHEMA, 'class': parity.M5_REFERENCE_CLASS, 'attempt_id': parity.M5_ATTEMPT,
           'features_csv_sha256': specs['M1'].raw['training_dataset']['features_csv']['sha256'], 'runtime': dict(rt),
           'runtime_matches_training': True, 'executor_source_closure_sha256': closure,
           'frozen_trees': {k: {'sha256sums_file_sha256': v, 'files_verified': 1} for k, v in trees.items()},
           'wrapper_sha256': common.sha256_file(parity.M5_WRAPPER), 'rows_in_csv': 9,
           'published_artifacts_sha256': {n: specs['M5-D01'].file_entry(n)['sha256'] for n in parity.M5_PUBLISHED}, 'detectors': {}}
    for d_ in ('D01', 'D02'):
        sid, name = 'M5-' + d_, 'M5-%s-REFERENCE-SCORES.jsonl' % d_
        fm = common.read_json(specs[sid].file_path('%s-FITTED-MODEL.json' % sid))
        hdr['detectors'][d_] = {'fitted_model_identity': fm['fitted_model_identity'], 'state_sha256': fm['normalization_state']['state_sha256'],
                                'rows': 9, 'outcome_counts': {'INELIGIBLE_WINDOW': 7, 'OPERATIONAL_SCORE': 2}, 'file': name,
                                'file_sha256': sha(files[name].encode())}
    if header:
        header(hdr)
    files['EXPORT-HEADER.json'] = json.dumps(hdr, indent=1, sort_keys=True) + '\n'
    files.update(extra or {})
    files['SHA256SUMS'] = ''.join('%s  %s\n' % (sha(body.encode()), n) for n, body in sorted(files.items()))
    os.makedirs(d, exist_ok=True)
    for n, body in files.items():
        write(os.path.join(d, n), body)
    return {n: body.encode() for n, body in files.items()}


def stub_csv_and_scorer(test):
    """No custody CSV and no model runtime here: FAKE_CSV hashes to the inventory's CSV hash, and OUR scorer's rows are
    test.ours[stream]. Everything else in the candidate path is the real code."""
    real_sha, real_rows = common.sha256_file, parity.m5_our_rows
    csv_sha = inventory.load()['M1'].raw['training_dataset']['features_csv']['sha256']
    test.ours, test.scored = {sid: list(OURS) for sid in STREAMS}, []

    def our_rows(b, csv_path, csv_sha256=None):
        test.scored.append((b.spec.stream_id, csv_path, csv_sha256))
        return list(test.ours[b.spec.stream_id])

    common.sha256_file = lambda p: csv_sha if p == FAKE_CSV else real_sha(p)
    parity.m5_our_rows = our_rows
    test.addCleanup(setattr, common, 'sha256_file', real_sha)
    test.addCleanup(setattr, parity, 'm5_our_rows', real_rows)


def control():
    """A negative control that is a real test: a perturbed model over the same rows, one scored row far beyond the tolerance."""
    return [r if r[1] != 8 else r[:4] + ('3/4',) for r in OURS]


class Honoured(unittest.TestCase):
    """The committed state: the one pinned signer may sign only the SHADOW computational adoption, so no golden export or
    golden adoption can verify and golden-vector parity stays unadoptable."""

    def setUp(self):
        self._closure, parity.m5_adapter_closure = parity.m5_adapter_closure, lambda: 'c' * 64

    def tearDown(self):
        parity.m5_adapter_closure = self._closure

    def test_the_trust_root_admits_no_golden_signature(self):
        signers, why = parity.m5_trust_root()
        self.assertIsNone(why)
        for line in signers.decode('ascii').splitlines():
            self.assertIn(' namespaces="%s" ' % parity.M5_SC_NS, line, 'every pinned signer is restricted to the shadow adoption namespace alone')
        self.assertFalse(os.path.exists(parity.M5_ADOPTION_FILE), 'no golden adoption record is committed')
        for p in (parity.M5_ADOPTION_FILE + '.sig', parity.M5_EXPORT_SEAL, parity.M5_EXPORT_SEAL_SIG):
            self.assertFalse(os.path.lexists(p), 'no adoption signature and no export seal is committed: %s' % p)
        self.assertEqual(os.path.dirname(parity.M5_EXPORT_SEAL), os.path.dirname(parity.M5_ADOPTION_FILE), 'the seal sits beside the adoption record')
        self.assertFalse(parity.verify_signature(common.PARITY_FILE, 'anyone', parity.M5_EXPORT_NS))
        self.assertIsNone(parity.m5_adoption())
        self.assertEqual(parity.honoured(entry(), bundle())[:2], (False, UNVERIFIED))

    def test_a_complete_record_is_not_honoured_while_no_signer_is_pinned(self):
        """Even an adoption handed in directly unlocks nothing: the export seal has to verify, and nothing verifies."""
        e = entry()
        ok, reason, detail = parity.honoured(e, bundle(), adoption=adoption(e))
        self.assertEqual((ok, reason), (False, UNVERIFIED))
        self.assertIn('export seal is not committed', detail)
        self.assertEqual(parity.honoured(forged(), bundle(), adoption=adoption(forged(), export_sha256sums_sha256='b' * 64))[:2], (False, UNVERIFIED))

    def test_claims_inside_a_record_unlock_nothing(self):
        e = entry(reference={'class': parity.M5_REFERENCE_CLASS, 'export_sha256sums_sha256': 'b' * 64,
                             'runtime_matches_training': True, 'operator_is_human': True, 'adoption_record_sha256': 'e' * 64})
        self.assertFalse(parity.honoured(e, bundle())[0])                                    # no signed adoption on disk
        self.assertFalse(parity.honoured(e, bundle(), adoption=adoption(entry()))[0])        # an adoption of another entry

    def test_a_failed_or_missing_entry_abstains(self):
        self.assertEqual(parity.honoured(None, bundle())[1], UNVERIFIED)
        self.assertEqual(parity.honoured(entry(status='UNVERIFIED'), bundle())[1], UNVERIFIED)
        self.assertEqual(parity.honoured(entry(status='FAIL', status_mismatches=1), bundle())[1], 'GOLDEN_VECTOR_PARITY_FAILED')

    def test_an_unsigned_adoption_file_is_ignored(self):
        d = tempfile.mkdtemp(prefix='m5ad-')
        try:
            p = os.path.join(d, 'ADOPTION.json')
            with open(p, 'w') as f:
                json.dump(adoption(entry()), f)
            self.assertIsNone(parity.m5_adoption(p))
            self.assertIsNotNone(parity.m5_adoption(p, verify=lambda *a: True))               # only a verifier makes it count
            with open(p, 'w') as f:
                json.dump(adoption(entry(), decision='DRAFT'), f)
            self.assertIsNone(parity.m5_adoption(p, verify=lambda *a: True), 'a record that does not adopt is not an adoption')
        finally:
            shutil.rmtree(d)

    def test_the_other_streams_are_not_touched_by_the_m5_rule(self):
        e = forged(stream='M4')
        e.pop('reference')
        self.assertTrue(parity.honoured(e, bundle(kind='GRADIENT_BOOSTED_TREES'))[0])


class Gate(unittest.TestCase):
    """The real artifacts and the committed parity record."""

    def test_the_scorer_is_wired_and_golden_parity_stays_unverified(self):
        specs, record = inventory.load(), parity.load_record()
        for sid in STREAMS:
            with self.subTest(sid):
                b = trust.Bundle(specs[sid])
                self.assertTrue(b.ok, '%s %s' % (b.reason, b.detail))
                self.assertEqual(b.scorer.detector.model.identity_sha256(), specs[sid].raw['fitted_model_identity'], 'the rebuilt model is the published one')
                self.assertEqual(sorted(b.hashes), sorted([specs[sid].scoring_file] + ['%s-%s' % (sid, x) for x in (
                    'NORMALIZATION-STATE.json', 'FIXED-BASELINE.json', 'NORMALIZATION-PROVENANCE.json')]))
                self.assertFalse(specs[sid].threshold['defined'], 'M5 has no threshold: it could never say ANOMALOUS')
                self.assertNotEqual((record.get(sid) or {}).get('status'), 'PASS', '%s must not PASS without an adopted reference' % sid)
                self.assertEqual(parity.golden_honoured(record.get(sid), b)[:2], (False, UNVERIFIED), 'golden parity is never honoured')
                ok, reason, detail = parity.honoured(record.get(sid), b)
                if ok:      # only the separate shadow class, on the runtime its evidence was produced on, ever opens it
                    self.assertTrue(detail.startswith(parity.M5_SC_PASS_PREFIX), detail)
                    self.assertIn('NOT historical golden-vector parity', detail)
                else:
                    self.assertEqual(reason, UNVERIFIED)
                ctx = types.SimpleNamespace(bundles={sid: b}, parity={sid: (ok, reason, detail)})
                self.assertEqual([r for r, _ in runner.view_gates(ctx, sid)], [] if ok else [UNVERIFIED], 'the gate precedes any scoring')

    def test_the_scorer_itself_refuses_without_parity(self):
        """Defence in depth: even a caller that skipped runner.view_gates gets no score without an honoured gate (here: the
        shadow adoption looked for at a path where none exists)."""
        self.addCleanup(setattr, parity, 'M5_SC_ADOPTION_FILE', parity.M5_SC_ADOPTION_FILE)
        parity.M5_SC_ADOPTION_FILE = '/nonexistent/M5-SHADOW-COMPUTATIONAL-ADOPTION.json'
        specs = inventory.load()
        for sid in STREAMS:
            with self.subTest(sid), self.assertRaises(common.TrustError) as cm:
                trust.Bundle(specs[sid]).scorer.score(object())
            self.assertEqual(cm.exception.reason, UNVERIFIED)

    def test_a_hand_written_pass_in_the_parity_record_is_not_honoured(self):
        specs = inventory.load()
        b = trust.Bundle(specs['M5-D01'])
        for make in (entry, forged):
            hand = make(artifact_sha256=b.artifact_sha256, files_sha256=b.hashes, fitted_model_identity=specs['M5-D01'].raw['fitted_model_identity'],
                        adapter_sources_sha256=parity.m5_adapter_closure())
            self.assertEqual(parity.honoured(hand, b)[:2], (False, UNVERIFIED))

    def test_the_candidate_is_never_the_committed_record(self):
        with self.assertRaises(parity.M5Refused):
            parity.run_m5('/nonexistent', 'synthetic', common.PARITY_FILE, {})
        d = tempfile.mkdtemp(prefix='m5rec-')                                   # also when the committed record does not exist yet,
        self.addCleanup(shutil.rmtree, d)                                       # and when the path given is a link to it
        self.addCleanup(setattr, common, 'PARITY_FILE', common.PARITY_FILE)
        common.PARITY_FILE = os.path.join(d, 'GOLDEN-PARITY.json')
        os.symlink('GOLDEN-PARITY.json', os.path.join(d, 'candidate.json'))
        for out in (common.PARITY_FILE, os.path.join(d, 'candidate.json'), os.path.join(d, '.', 'GOLDEN-PARITY.json')):
            with self.assertRaises(parity.M5Refused) as cm:
                parity.run_m5('/nonexistent', 'synthetic', out, {}, FAKE_CSV)
            self.assertIn('must not be the committed GOLDEN-PARITY.json', str(cm.exception))
        self.assertEqual(os.listdir(d), ['candidate.json'])


class Compare(unittest.TestCase):
    def test_compare_is_exact_about_keys_status_and_tolerance(self):
        ref = [('e', w, 's', 'EARLY' if w < 7 else 'SCORED', None if w < 7 else '1/2') for w in range(9)]
        self.assertTrue(parity.m5_compare(list(ref), ref)['ok'])
        self.assertFalse(parity.m5_compare(ref[:-1] + [('e', 8, 's', 'SCORED', '500000000002/1000000000000')], ref)['ok'])   # 2e-12 away
        self.assertTrue(parity.m5_compare(ref[:-1] + [('e', 8, 's', 'SCORED', '5000000000001/10000000000000')], ref)['ok'])  # 1e-13 away
        self.assertFalse(parity.m5_compare(ref[:-1] + [('e', 8, 's', 'NO_EVIDENCE', None)], ref)['ok'])
        self.assertFalse(parity.m5_compare(ref[:-1], ref)['ok'])
        self.assertFalse(parity.m5_compare(ref[:7], ref[:7])['ok'], 'no scored row is not agreement')
        self.assertFalse(parity.m5_compare([('x',) + r[1:] for r in ref], ref)['ok'])

    def test_our_scorer_reads_the_csv_once_and_refuses_bytes_that_are_not_the_hash_checked(self):
        """F4 for the features CSV. The refusal comes before any row is scored, so it needs no model runtime."""
        d = tempfile.mkdtemp(prefix='m5csv-')
        self.addCleanup(shutil.rmtree, d)
        p = os.path.join(d, 'FEATURES.csv')
        write(p, 'not,the,custody,csv\n')
        b = types.SimpleNamespace(spec=types.SimpleNamespace(features=[]), scorer=None)
        for wrong in ('0' * 64, sha(b'the custody csv'), ''):
            with self.assertRaises(parity.M5Refused) as cm:
                parity.m5_our_rows(b, p, wrong)
            self.assertIn('not the file whose hash was checked', str(cm.exception))
        with replaced_after_first_open({p: b'episode_key,window_index,service\n'}), self.assertRaises(common.TrustError) as cm:
            parity.m5_our_rows(b, p, sha(b'not,the,custody,csv\n'))               # the hash is right: these bytes are what is parsed
        self.assertEqual(cm.exception.reason, 'FEATURE_CONTRACT_MISMATCH', 'the bytes that were hashed are the bytes read as the CSV')

    def test_the_digest_is_the_one_of_the_acceptance_tool(self):
        rows = [('e2', 7, 's', 'SCORED', '2/4'), ('e1', 8, 's', 'SCORED', '3/1'), ('e1', 7, 's', 'SCORED', '1/3'), ('e1', 6, 's', 'EARLY', None)]
        want = hashlib.sha256(b'1/3\n3/1\n1/2\n').hexdigest()        # (episode, service, window) order, fractions reduced
        self.assertEqual(parity.m5_digest(rows), (want, 3))

    def test_a_malformed_row_is_refused_not_coerced_and_not_a_crash(self):
        ref = [('e', w, 's', 'EARLY' if w < 7 else 'SCORED', None if w < 7 else '1/2') for w in range(9)]
        bad = {'a scored row without a score': ('e', 8, 's', 'SCORED', None), 'a decimal score': ('e', 8, 's', 'SCORED', '0.5'),
               'a float score': ('e', 8, 's', 'SCORED', 0.5), 'a zero denominator': ('e', 8, 's', 'SCORED', '1/0'),
               'a score with a space': ('e', 8, 's', 'SCORED', ' 1/2'), 'a score with a newline': ('e', 8, 's', 'SCORED', '1/2\n'),
               'a window index that is not an integer': ('e', 8.7, 's', 'SCORED', '1/2'), 'a boolean window index': ('e', True, 's', 'EARLY', None),
               'a window index as text': ('e', '8', 's', 'SCORED', '1/2'), 'a row that is too short': ('e', 8, 's', 'SCORED'),
               'an episode that is not text': (None, 8, 's', 'SCORED', '1/2'), 'a status that is not text': ('e', 8, 's', 1, '1/2')}
        for name, row in bad.items():
            for ours, theirs in ((ref[:-1] + [row], ref), (ref, ref[:-1] + [row])):
                with self.subTest(name), self.assertRaises(parity.M5Refused):
                    parity.m5_compare(ours, theirs)
        self.assertTrue(parity.m5_compare(ref[:-1] + [('e', 8, 's', 'SCORED', '2/4')], ref)['ok'], 'an exact rational in another form is the same score')
        self.assertTrue(parity.m5_compare([r[:4] + ('1',) if r[4] else r for r in ref], [r[:4] + ('1/1',) if r[4] else r for r in ref])['ok'])


class Reference(unittest.TestCase):
    """An export that is right in every field the repository can check, over nine synthetic rows."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='m5ref-')
        self.specs = inventory.load()
        self.csv_sha = self.specs['M1'].raw['training_dataset']['features_csv']['sha256']
        self.rt, self.closure = parity.m5_training_facts(self.specs['M5-D01'])[:2]
        self.rows = {d: [json.dumps(['ep-synthetic', w, 'svc-001', d, 'INELIGIBLE_WINDOW' if w < 7 else 'OPERATIONAL_SCORE',
                                     None if w < 7 else '1/2', None if w < 7 else (0.5).hex()]) for w in range(9)] for d in ('D01', 'D02')}

    def tearDown(self):
        shutil.rmtree(self.d)

    def export(self, header=None, extra=None, rows=None):
        for n in os.listdir(self.d):
            os.remove(os.path.join(self.d, n))
        return write_export(self.d, header, extra, rows or self.rows)

    def read(self, verify=lambda *a: True, csv_sha=None):
        return parity.m5_reference(self.d, csv_sha or self.csv_sha, 'synthetic', verify)

    def test_an_unsigned_export_is_refused_however_right_it_is(self):
        self.export()
        with self.assertRaises(parity.M5Refused) as cm:
            parity.m5_reference(self.d, self.csv_sha, 'synthetic')           # the real verifier, the shipped (empty) trust root
        self.assertIn('no valid signature', str(cm.exception))

    def test_a_signed_export_that_matches_everything_is_read(self):
        files = self.export()
        write(os.path.join(self.d, 'SHA256SUMS.sig'), b'the detached signature')
        seen = []
        rows, prov = self.read(verify=lambda data, sig, who, ns: seen.append((data, sig, who, ns)) or True)
        self.assertEqual(seen, [(files['SHA256SUMS'], b'the detached signature', 'synthetic', parity.M5_EXPORT_NS)],
                         'the signature is over the bytes of SHA256SUMS, in the export namespace')
        self.assertEqual([r[3] for r in rows['M5-D01']], ['EARLY'] * 7 + ['SCORED'] * 2)
        self.assertEqual((prov['class'], prov['training_runtime'], prov['executor_source_closure_sha256']), (parity.M5_REFERENCE_CLASS, self.rt, self.closure))
        self.assertEqual((prov['export_sha256sums_sha256'], prov['signed_by']), (sha(files['SHA256SUMS']), 'synthetic'))

    def test_a_signature_does_not_excuse_any_mismatch(self):
        def set_(path, value):
            def f(h):
                x = h
                for k in path[:-1]:
                    x = x[k]
                x[path[-1]] = value
            return f

        def row(det, w, **kw):
            """The rows with window w of detector det rewritten: the score, the float column, the window index or the class."""
            out = {d: list(r) for d, r in self.rows.items()}
            r = json.loads(out[det][w])
            for i, k in enumerate(('episode', 'window', 'service', 'det', 'outcome', 'score', 'hex')):
                if k in kw:
                    r[i] = kw[k]
            out[det][w] = json.dumps(r)
            return dict(rows=out)

        cases = {'one runtime key differs while the flag still says true': dict(header=set_(('runtime', 'numpy_version'), '0.0.0')),
                 'the flag says false': dict(header=set_(('runtime_matches_training',), False)),
                 'another wrapper': dict(header=set_(('wrapper_sha256',), '0' * 64)),
                 'another executor source closure': dict(header=set_(('executor_source_closure_sha256',), '0' * 64)),
                 'another frozen source tree': dict(header=set_(('frozen_trees', 'review/auditor/adapter-v1.3', 'sha256sums_file_sha256'), '0' * 64)),
                 'a frozen source tree is not recorded': dict(header=lambda h: h['frozen_trees'].pop('codex-design')),
                 'no frozen source trees': dict(header=lambda h: h.pop('frozen_trees')),
                 'another published artifact': dict(header=set_(('published_artifacts_sha256', 'M5-D01-FITTED-MODEL.json'), '0' * 64)),
                 'a dry run on another host': dict(header=set_(('class',), 'NOT_A_REFERENCE_OTHER_HOST_DRY_RUN')),
                 'another training attempt': dict(header=set_(('attempt_id',), '0' * 32)),
                 'another features CSV': dict(header=set_(('features_csv_sha256',), '0' * 64)),
                 'another fitted model': dict(header=set_(('detectors', 'D01', 'fitted_model_identity'), '0' * 64)),
                 'another normalization state': dict(header=set_(('detectors', 'D02', 'state_sha256'), '0' * 64)),
                 'a row count other than the rows': dict(header=set_(('rows_in_csv',), 10)),
                 'outcome counts other than the rows': dict(header=set_(('detectors', 'D01', 'outcome_counts'), {'OPERATIONAL_SCORE': 9})),
                 'detectors that are not a table': dict(header=set_(('detectors',), [])),
                 'a fourth file': dict(extra={'NOTES.txt': 'x'}),
                 'an unknown outcome class': dict(rows={'D01': [r.replace('OPERATIONAL_SCORE', 'CONTROL_ZERO_WEIGHT') for r in self.rows['D01']], 'D02': self.rows['D02']}),
                 'an outcome class that is not text': row('D01', 8, outcome=['OPERATIONAL_SCORE']),
                 'a duplicated row': dict(rows={'D01': self.rows['D01'][:8] + self.rows['D01'][7:8], 'D02': self.rows['D02']}),
                 'a scored row with a null score': row('D01', 8, score=None, hex=None),
                 'a scored row with a decimal score': row('D01', 8, score='0.5'),
                 'a scored row with a zero denominator': row('D02', 8, score='1/0'),
                 'a float column that is not the exact score': row('D01', 8, hex=(0.25).hex()),
                 'a scored row without its float column': row('D01', 8, hex=None),
                 'a row that is not scored and carries a score': row('D01', 3, score='1/2', hex=(0.5).hex()),
                 'a window index that is not an integer': row('D01', 8, window=9.5),
                 'a window index as text': row('D02', 8, window='8'),
                 'a blank line among the rows': dict(rows={'D01': self.rows['D01'][:4] + [''] + self.rows['D01'][4:], 'D02': self.rows['D02']}),
                 'a line that is not JSON': dict(rows={'D01': self.rows['D01'][:8] + ['{'], 'D02': self.rows['D02']})}
        for name, kw in cases.items():
            with self.subTest(name), self.assertRaises(parity.M5Refused):
                self.export(**kw)
                self.read()
        self.export()
        self.read()                                                           # the unchanged export is read
        with self.assertRaises(parity.M5Refused):
            self.read(csv_sha='0' * 64)                                       # the CSV scored here is not the one exported from
        with open(os.path.join(self.d, 'M5-D01-REFERENCE-SCORES.jsonl'), 'a') as f:
            f.write('\n')
        with self.assertRaises(parity.M5Refused):
            self.read()                                                       # a file changed after SHA256SUMS was written

    def test_every_export_file_is_read_once_so_the_bytes_checked_are_the_bytes_used(self):
        files = self.export()
        other_rows = files['M5-D01-REFERENCE-SCORES.jsonl'].replace(b'"1/2"', b'"3/4"').replace((0.5).hex().encode(), (0.75).hex().encode())
        other_sums = files['SHA256SUMS'].replace(sha(files['M5-D01-REFERENCE-SCORES.jsonl']).encode(), sha(other_rows).encode())
        seen = []
        with replaced_after_first_open({os.path.join(self.d, 'M5-D01-REFERENCE-SCORES.jsonl'): other_rows,
                                        os.path.join(self.d, 'SHA256SUMS'): other_sums}):
            rows, prov = self.read(verify=lambda data, sig, who, ns: seen.append(data) or True)
        self.assertEqual(seen, [files['SHA256SUMS']], 'the verifier is given the bytes that were read, once')
        self.assertEqual(prov['export_sha256sums_sha256'], sha(files['SHA256SUMS']))
        self.assertEqual([r[4] for r in rows['M5-D01'] if r[3] == 'SCORED'], ['1/2', '1/2'], 'the rows are those of the bytes that were hashed')
        with open(os.path.join(self.d, 'M5-D01-REFERENCE-SCORES.jsonl'), 'rb') as f:
            self.assertEqual(f.read(), other_rows, 'the file really was replaced after its first read')


class Candidate(unittest.TestCase):
    """m5_candidate / run_m5 on the synthetic export with a verifier that says yes: what the comparison and the negative
    control decide (ACCEPTANCE.md (a)4, (a)5 and (c)). The CSV hash and our scorer's rows are stubbed; nothing else is."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='m5cand-')
        self.addCleanup(shutil.rmtree, self.d)
        self.export = os.path.join(self.d, 'export')
        write_export(self.export)
        stub_csv_and_scorer(self)
        self.n = 0

    def run_m5(self, neg, shas=DROP):
        self.n += 1
        out = os.path.join(self.d, 'candidate-%d.json' % self.n)
        shas = {sid: '9' * 64 for sid in neg} if shas is DROP else shas
        rec = parity.run_m5(self.export, 'synthetic', out, neg, FAKE_CSV, lambda *a: True, control_sha256=shas)
        self.assertEqual(common.read_json(out), json.loads(json.dumps(rec)), 'the file holds the record that was returned')
        return rec['streams']

    def status(self, neg, shas=DROP):
        return {sid: e['status'] for sid, e in self.run_m5(neg, shas).items()}

    def test_pass_needs_agreement_and_a_control_that_is_a_real_test(self):
        got = self.run_m5({sid: control() for sid in STREAMS})
        for sid in STREAMS:
            e = got[sid]
            self.assertEqual((e['status'], e['reason']), ('PASS', None))
            self.assertEqual(parity.m5_pass_problems(sid, e), [])
            self.assertEqual((e['n'], e['n_scored'], e['key_mismatches'], e['status_mismatches'], e['within_tolerance'], e['max_abs_diff']), (9, 2, 0, 0, 2, 0.0))
            self.assertEqual(e['scored_exact_digest'], {'ours': sha(b'1/2\n1/2\n'), 'reference': sha(b'1/2\n1/2\n')})
            self.assertEqual(e['negative_control'], {'agrees': False, 'key_mismatches': 0, 'status_mismatches': 0, 'n_scored': 2, 'within_tolerance': 1,
                                                     'sha256': '9' * 64})
            self.assertEqual(e['recorded_scores_sha256'], e['reference']['files_sha256']['%s-REFERENCE-SCORES.jsonl' % sid])
            self.assertNotIn('ep-synthetic', json.dumps(e), 'aggregates only: no row key in the record')
            self.assertIn((sid, FAKE_CSV, e['features_csv_sha256']), self.scored, 'our scorer is given the CSV hash that was checked')
        taken = os.path.join(self.d, 'candidate-1.json')
        before = read(taken)
        with self.assertRaises(parity.M5Refused):                                # write-once, refused before anything is computed
            parity.run_m5(self.export, 'synthetic', taken, {}, FAKE_CSV, lambda *a: True)
        self.assertEqual(read(taken), before)

    def test_a_control_that_could_not_fail_is_not_a_control(self):
        """F2: 'the perturbed model failed' must mean a perturbed model over the same rows, not any list that fails to agree."""
        one_status = [r if r[1] != 8 else r[:3] + ('EARLY', None) for r in OURS]
        tiny = [r if r[1] != 8 else r[:4] + ('5000000000001/10000000000000',) for r in OURS]        # 1e-13 away: within the tolerance
        cases = {'no control at all': (None, 'UNVERIFIED'),
                 'an empty control (the reviewer: --negative-control M5-D01=/dev/null)': ([], 'UNVERIFIED'),
                 'a control with other keys': ([('other',) + r[1:] for r in control()], 'UNVERIFIED'),
                 'a control of one row': (control()[-1:], 'UNVERIFIED'),
                 'a control with one row missing': (control()[1:], 'UNVERIFIED'),
                 'a control with one status changed': (one_status, 'UNVERIFIED'),
                 'a control with one status changed and one score perturbed': ([r if r[1] != 7 else r[:3] + ('EARLY', None) for r in control()], 'UNVERIFIED'),
                 'the reference itself as its own control': (list(OURS), 'FAIL'),
                 'a control that differs only within the tolerance': (tiny, 'FAIL')}
        for name, (neg, want) in cases.items():
            with self.subTest(name):
                got = self.run_m5({'M5-D02': control()} if neg is None else {'M5-D01': neg, 'M5-D02': control()})
                self.assertEqual((got['M5-D01']['status'], got['M5-D02']['status']), (want, 'PASS'), got['M5-D01'].get('detail'))
                self.assertEqual(got['M5-D01']['reason'], {'UNVERIFIED': UNVERIFIED, 'FAIL': 'GOLDEN_VECTOR_PARITY_FAILED'}[want])
        self.assertEqual(self.status({}), {'M5-D01': 'UNVERIFIED', 'M5-D02': 'UNVERIFIED'})
        self.assertEqual(self.status({sid: control() for sid in STREAMS}, shas={}), {'M5-D01': 'UNVERIFIED', 'M5-D02': 'UNVERIFIED'},
                         'a control whose file hash is not recorded cannot be adopted, so it is no PASS')
        self.assertEqual(self.status({sid: control() for sid in STREAMS}, shas={sid: 'not a hash' for sid in STREAMS})['M5-D01'], 'UNVERIFIED')

    def test_our_rows_must_equal_the_reference_exactly(self):
        proper = {sid: control() for sid in STREAMS}
        cases = {'a scored row 1e-13 away: within the tolerance, another digest': [r if r[1] != 8 else r[:4] + ('5000000000001/10000000000000',) for r in OURS],
                 'a scored row 2e-12 away': [r if r[1] != 8 else r[:4] + ('500000000002/1000000000000',) for r in OURS],
                 'a row we do not score': [r if r[1] != 8 else r[:3] + ('NO_EVIDENCE', None) for r in OURS],
                 'a row we score and the reference does not': [r if r[1] != 6 else r[:3] + ('SCORED', '1/2') for r in OURS],
                 'one row fewer': OURS[1:], 'another series': [('other',) + r[1:] for r in OURS], 'no row at all': []}
        for name, ours in cases.items():
            with self.subTest(name):
                self.ours = {'M5-D01': ours, 'M5-D02': list(OURS)}
                got = self.run_m5(proper)
                self.assertEqual((got['M5-D01']['status'], got['M5-D01']['reason'], got['M5-D02']['status']), ('FAIL', 'GOLDEN_VECTOR_PARITY_FAILED', 'PASS'))
        self.ours = {sid: [r[:4] + ('2/4',) if r[4] else r for r in OURS] for sid in STREAMS}
        self.assertEqual(self.status(proper), {'M5-D01': 'PASS', 'M5-D02': 'PASS'}, 'the same exact rational written another way is the same score')

    def test_the_agreement_check_scores_the_csv_whose_hash_it_checked(self):
        res = parity.m5_agreement(FAKE_CSV)
        self.assertEqual(self.scored, [(sid, FAKE_CSV, res['features_csv_sha256']) for sid in STREAMS])
        self.assertEqual({r['verdict'] for r in res['streams'].values()}, {'IMPLEMENTATION_DISAGREEMENT'}, 'nine synthetic rows are not the custody rows')
        self.assertEqual(res['result_name'], 'IMPLEMENTATION_AGREEMENT_ONLY')

    def test_malformed_rows_are_refused_not_coerced(self):
        for name, bad in {'a scored control row without a score': ('ep-synthetic', 8, 'svc-001', 'SCORED', None),
                          'a control window index that is not an integer': ('ep-synthetic', 8.7, 'svc-001', 'SCORED', '3/4')}.items():
            with self.subTest(name), self.assertRaises(parity.M5Refused):
                self.status({sid: control()[:-1] + [bad] for sid in STREAMS})
        self.ours = {sid: OURS[:-1] + [('ep-synthetic', 8, 'svc-001', 'SCORED', None)] for sid in STREAMS}
        with self.assertRaises(parity.M5Refused):
            self.status({sid: control() for sid in STREAMS})

    def test_a_control_file_is_read_once_hashed_and_checked(self):
        good = ''.join(json.dumps(list(r)) + '\n' for r in control()).encode()
        p = os.path.join(self.d, 'control.jsonl')
        write(p, good)
        with replaced_after_first_open({p: b'[]\n'}):
            rows, digest = parity.m5_control(p)
        self.assertEqual((rows, digest), (control(), sha(good)), 'the hash recorded is the hash of the rows compared')
        self.assertEqual(parity.m5_control('/dev/null'), ([], sha(b'')))
        bad = {'a window index that is not an integer': good.replace(b', 8, ', b', 8.7, '), 'a window index as text': good.replace(b', 8, ', b', "8", '),
               'a scored row without a score': good.replace(b'"3/4"', b'null'), 'a decimal score': good.replace(b'"3/4"', b'"0.75"'),
               'a row of four': good.replace(b', "3/4"]', b']'), 'a line that is not a row': good + b'{}\n', 'a blank line': good + b'\n',
               'a line that is not JSON': good + b'[\n', 'bytes that are not text': good + b'\xff\n'}
        for name, body in bad.items():
            with self.subTest(name), self.assertRaises(parity.M5Refused):
                self.assertNotEqual(body, good)
                write(p, body)
                parity.m5_control(p)


@unittest.skipUnless(os.access(KEYGEN, os.X_OK), '%s is not installed' % KEYGEN)
class Keyed(unittest.TestCase):
    """The state AFTER a key ceremony, in a temporary directory: a throwaway ed25519 key is the pinned signer, and the adoption
    record and the export seal are looked for there. The module constants are patched for the test and restored after it."""
    PATHS = {'M5_ALLOWED_SIGNERS': 'ALLOWED-SIGNERS', 'M5_ADOPTION_FILE': 'M5-AUTHENTIC-PARITY-ADOPTION.json',
             'M5_EXPORT_SEAL': 'M5-REFERENCE-EXPORT.SHA256SUMS', 'M5_EXPORT_SEAL_SIG': 'M5-REFERENCE-EXPORT.SHA256SUMS.sig'}

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='m5key-')
        self.addCleanup(shutil.rmtree, self.d)
        for k in list(self.PATHS) + ['M5_ALLOWED_SIGNERS_SHA256', 'm5_adapter_closure']:
            self.addCleanup(setattr, parity, k, getattr(parity, k))
        for k, name in self.PATHS.items():
            setattr(parity, k, os.path.join(self.d, name))
        self.key = self.keygen('throwaway')
        self.pin('%s %s\n' % (OPERATOR, self.public(self.key)))

    def keygen(self, name):
        key = os.path.join(self.d, name)
        subprocess.run([KEYGEN, '-q', '-t', 'ed25519', '-N', '', '-C', 'synthetic', '-f', key], check=True, capture_output=True, stdin=subprocess.DEVNULL)
        return key

    @staticmethod
    def public(key):
        with open(key + '.pub') as f:
            return ' '.join(f.read().split()[:2])

    def pin(self, text):
        """Write the allowed-signers file and pin it by hash, as the reviewed ceremony commit does."""
        write(parity.M5_ALLOWED_SIGNERS, text)
        parity.M5_ALLOWED_SIGNERS_SHA256 = sha(text.encode())

    def signature(self, data, namespace, key=None):
        """The detached signature of these bytes (made once per test for the same bytes, namespace and key)."""
        made = self.__dict__.setdefault('signatures', {})
        if (data, namespace, key) not in made:
            made[data, namespace, key] = subprocess.run([KEYGEN, '-Y', 'sign', '-f', key or self.key, '-n', namespace], input=data, check=True,
                                                        capture_output=True).stdout
        return made[data, namespace, key]

    def put(self, path, data, namespace=None, key=None):
        """Write a document and, when a namespace is given, its detached signature beside it."""
        data = data if isinstance(data, bytes) else data.encode()
        write(path, data)
        if namespace:
            write(path + '.sig', self.signature(data, namespace, key))
        elif os.path.lexists(path + '.sig'):
            os.remove(path + '.sig')
        return data


class Chain(Keyed):
    """F1. After the ceremony: the complete chain is honoured, and it stops being honoured when any one link is removed."""

    REFUSED = 'M5 PASS not honoured: '

    def setUp(self):
        super().setUp()
        parity.m5_adapter_closure = lambda: 'c' * 64

    def install(self, e, seal=SEAL, seal_ns=parity.M5_EXPORT_NS, seal_key=None, adoption_ns=parity.M5_ADOPTION_NS, adoption_key=None, **adoption_kw):
        """What an activation commit adds for entry e: the export seal and the adoption record, each with its signature."""
        self.put(parity.M5_EXPORT_SEAL, seal, seal_ns, seal_key)
        self.put(parity.M5_ADOPTION_FILE, json.dumps(adoption(e, **adoption_kw)), adoption_ns, adoption_key)
        return e

    def judge(self, e):
        """The problems honoured() names for entry e against what is installed ([] = honoured). The adoption is the signed one
        on disk; nothing is handed in."""
        ok, reason, detail = parity.honoured(e, bundle())
        if ok:
            self.assertEqual((reason, detail), (None, 'PASS n=10 max_abs_diff=0.0 tol=%s' % {'kind': 'abs', 'value': 1e-12}))
            return []
        self.assertEqual(reason, UNVERIFIED)
        self.assertTrue(detail.startswith(self.REFUSED), detail)
        return detail[len(self.REFUSED):].split('; ')

    def test_the_complete_chain_is_honoured(self):
        e = self.install(entry())
        self.assertEqual(self.judge(e), [])
        self.assertEqual(parity.honoured(e, bundle())[:2], (True, None), 'signed seal, PASS numbers, signed adoption read from the default path')
        self.assertEqual(parity.m5_adoption(), adoption(e))
        self.assertEqual(parity.m5_binding_problems(e, bundle(), parity.m5_adoption()), [])
        self.assertTrue(parity.honoured(e, bundle(), adoption=adoption(e))[0])
        worse = self.install(edited(edited(e, ('negative_control',), DROP), ('n',), DROP))
        self.assertEqual(self.judge(worse), parity.m5_binding_problems(worse, bundle(), parity.m5_adoption()), 'honoured() names every problem')
        self.assertEqual(len(self.judge(worse)), 7)
        self.install(e)
        signers = '%s namespaces="%s,%s" %s\n' % (OPERATOR, parity.M5_EXPORT_NS, parity.M5_ADOPTION_NS, self.public(self.key))
        self.pin(signers)
        self.assertTrue(parity.honoured(e, bundle())[0], 'a signer restricted to the two M5 namespaces serves both')

    def test_the_reviewers_forged_pass_is_refused(self):
        """F1 as demonstrated: a hand-written PASS plus one adoption signature used to score. No export, no comparison."""
        e = forged()
        self.put(parity.M5_ADOPTION_FILE, json.dumps(adoption(e, export_sha256sums_sha256='b' * 64)), parity.M5_ADOPTION_NS)
        self.assertIsNotNone(parity.m5_adoption(), 'the adoption signature itself is valid: it is all the forger has')
        ok, reason, detail = parity.honoured(e, bundle())
        self.assertEqual((ok, reason), (False, UNVERIFIED))
        self.assertIn('export seal is not committed', detail)
        self.install(entry())                                                   # even with a genuine signed seal committed
        self.put(parity.M5_ADOPTION_FILE, json.dumps(adoption(e, export_sha256sums_sha256='b' * 64)), parity.M5_ADOPTION_NS)
        self.assertEqual(parity.honoured(e, bundle())[:2], (False, UNVERIFIED))
        e = forged(reference={'class': parity.M5_REFERENCE_CLASS})                # both sides omit the export hash: None == None
        self.put(parity.M5_ADOPTION_FILE, json.dumps(adoption(e, export_sha256sums_sha256=None)), parity.M5_ADOPTION_NS)
        self.assertEqual(parity.honoured(e, bundle())[:2], (False, UNVERIFIED))
        e = self.install(entry(status_mismatches=977, scored_exact_digest={'ours': 'e' * 64, 'reference': '0' * 64}, tolerance={'kind': 'abs', 'value': 1000},
                               negative_control=dict(entry()['negative_control'], agrees=True)))
        problems = self.judge(e)                                               # a signed, sealed PASS that contradicts its own numbers
        self.assertEqual(len(problems), 4, problems)
        self.assertTrue(all(p.startswith('the recorded numbers are not a PASS: ') for p in problems), problems)

    def test_every_link_is_required(self):
        """One sub-test per condition. Each starts from the complete, honoured chain and removes exactly one link; where one
        fact carries two links, the named one must be among the problems."""
        def numbers(path, value):
            return lambda: self.install(edited(entry(), path, value))

        def unlink(*names):
            def f():
                e = self.install(entry())
                for n in names:
                    os.remove(getattr(parity, n))
                return e
            return f

        def other_seal(seal, drop=None):
            def f():
                e = edited(entry(), ('reference', 'export_sha256sums_sha256'), sha(seal))
                return self.install(edited(e, drop, DROP) if drop else e, seal=seal, export_sha256sums_sha256=sha(seal))
            return f

        nc, upper, named, H = 'negative_control', sha(SEAL).upper(), ('reference', 'export_sha256sums_sha256'), common.contracts().sha256_obj
        bind, export, signed, scores, nums = ('does not bind this exact parity entry', 'do not name one and the same export SHA256SUMS sha256',
                                              'carries no valid signature by the pinned signer the entry records',
                                              'the score file compared is not the one the signed export lists', 'the recorded numbers are not a PASS: ')
        cases = [
            # (a) the signed adoption binds this exact entry, for this stream
            ('the entry was edited after it was adopted', lambda: edited(self.install(entry()), ('n',), 11), bind, 1),
            ('the adoption names only another stream', lambda: self.install(entry(), streams={'M5-D02': {'entry_sha256': H(entry())}}), bind, 1),
            ('the adoption names no stream', lambda: self.install(entry(), streams={}), bind, 1),
            ('the entry is for another stream', lambda: self.install(entry(stream='M5-D02')), 'the parity entry is for stream', 1),
            # the bindings to this artifact, this fitted model, this adapter code and a training-host reference
            ('other artifact files', numbers(('files_sha256',), {'M5-D01-FITTED-MODEL.json': '0' * 64}), 'the artifact files differ', 1),
            ('another fitted identity', numbers(('fitted_model_identity',), '0' * 64), 'the fitted model identity differs', 1),
            ('other adapter sources', numbers(('adapter_sources_sha256',), '0' * 64), 'the adapter v1.3 sources differ', 1),
            ('a reference of another class', numbers(('reference', 'class'), 'NOT_A_REFERENCE_OTHER_HOST_DRY_RUN'), 'not a training-host reference export', 1),
            # (b) the entry and the adoption both name the export, by one and the same 64-hex sha256
            ('the adoption names another export', lambda: self.install(entry(), export_sha256sums_sha256='0' * 64), export, 1),
            ('the adoption names no export', lambda: self.install(entry(), export_sha256sums_sha256=None), export, 1),
            ('neither names an export (None == None)', lambda: self.install(edited(entry(), named, DROP), export_sha256sums_sha256=None), export, 2),
            ('both name it in upper case', lambda: self.install(edited(entry(), named, upper), export_sha256sums_sha256=upper), export, 2),
            # (c) the export's SHA256SUMS is committed, is the one named, and is signed by the pinned signer the entry records
            ('the export seal is not committed', unlink('M5_EXPORT_SEAL', 'M5_EXPORT_SEAL_SIG'), 'the export seal is not committed', 1),
            ('the seal is committed without its SHA256SUMS', unlink('M5_EXPORT_SEAL'), 'the export seal is not committed', 1),
            ('the seal has no signature', unlink('M5_EXPORT_SEAL_SIG'), signed, 1),
            ('the seal is signed by a key that is not pinned', lambda: self.install(entry(), seal_key=self.keygen('intruder')), signed, 1),
            ('the seal carries an adoption signature', lambda: self.install(entry(), seal_ns=parity.M5_ADOPTION_NS), signed, 1),
            ('the entry records another signer', numbers(('reference', 'signed_by'), 'someone-else'), signed, 1),
            ('the entry records no signer', numbers(('reference', 'signed_by'), DROP), signed, 1),
            ('the committed seal is another export than the one named', lambda: self.install(entry(), seal=SEAL.replace(b'1' * 64, b'4' * 64)),
             'is not the one the entry names', 1),
            # (d) the score file compared is the one those signed bytes list for this stream
            ('another score file was compared', numbers(('recorded_scores_sha256',), '0' * 64), scores, 1),
            ('the score file of the other detector was compared', numbers(('recorded_scores_sha256',), '3' * 64), scores, 1),
            ('the entry records no score file', numbers(('recorded_scores_sha256',), DROP), scores, 1),
            ('the signed seal does not list the three export files', other_seal(SEAL[:132]), scores, 1),
            ('the signed seal lists no score file for this stream', other_seal(SEAL.replace(b'M5-D01-', b'M5-D03-')), scores, 1),
            ('the seal lists none and the entry records none (None == None)',
             other_seal(SEAL.replace(b'M5-D01-', b'M5-D03-'), ('recorded_scores_sha256',)), scores, 1),
            # (e) the numbers the entry records are a PASS by the fixed rule
            ('keys that did not match', numbers(('key_mismatches',), 1), nums + 'key_mismatches is not 0', 1),
            ('no key count', numbers(('key_mismatches',), DROP), nums + 'key_mismatches is not 0', 1),
            ('a key count that is not a number', numbers(('key_mismatches',), False), nums + 'key_mismatches is not 0', 1),
            ('statuses that did not match (the reviewer: 977)', numbers(('status_mismatches',), 977), nums + 'status_mismatches is not 0', 1),
            ('a scored row beyond the tolerance', numbers(('within_tolerance',), 3), nums + 'within_tolerance is not n_scored', 1),
            ('more rows within the tolerance than were scored', numbers(('within_tolerance',), 5), nums + 'within_tolerance is not n_scored', 1),
            ('no scored row', numbers(('n_scored',), 0), nums + 'n_scored is not a positive count within n', 3),
            ('more scored rows than rows', numbers(('n',), 3), nums + 'n_scored is not a positive count within n', 1),
            ('no row count', numbers(('n',), DROP), nums + 'n_scored is not a positive count within n', 1),
            ('unequal exact digests', numbers(('scored_exact_digest', 'ours'), '0' * 64), nums + 'the exact score digests', 1),
            ('digests that are equal and are not sha256', numbers(('scored_exact_digest',), {'ours': 'same', 'reference': 'same'}), nums + 'the exact score digests', 1),
            ('no digests', numbers(('scored_exact_digest',), DROP), nums + 'the exact score digests', 1),
            ('a widened tolerance (the reviewer: 1000)', numbers(('tolerance', 'value'), 1000), nums + 'the tolerance is not the pre-fixed', 1),
            ('another kind of tolerance', numbers(('tolerance', 'kind'), 'abs_or_rel'), nums + 'the tolerance is not the pre-fixed', 1),
            ('a largest difference above the tolerance', numbers(('max_abs_diff',), 2e-12), nums + 'max_abs_diff is not a number within the tolerance', 1),
            ('no largest difference', numbers(('max_abs_diff',), None), nums + 'max_abs_diff is not a number within the tolerance', 1),
            ('a largest difference that is not a number', numbers(('max_abs_diff',), float('nan')), nums + 'max_abs_diff is not a number within the tolerance', 1),
            ('a negative control that agrees', numbers((nc, 'agrees'), True), nums + 'the negative control does not disagree', 1),
            ('a negative control that does not say whether it agrees', numbers((nc, 'agrees'), DROP), nums + 'the negative control does not disagree', 1),
            ('a negative control over other rows', numbers((nc, 'key_mismatches'), 1), nums + 'the negative control is not over the same rows', 1),
            ('a negative control with other statuses', numbers((nc, 'status_mismatches'), 1), nums + 'the negative control does not have the same row statuses', 1),
            ('a negative control over other scored rows', numbers((nc, 'n_scored'), 5), nums + 'the negative control does not cover the same scored rows', 1),
            ('a negative control with no row beyond the tolerance', numbers((nc, 'within_tolerance'), 4),
             nums + 'no scored row of the negative control is beyond the tolerance', 1),
            ('a negative control without its file hash', numbers((nc, 'sha256'), DROP), nums + 'the sha256 of the negative control file is not recorded', 1),
            ('a negative control with a file hash that is not sha256', numbers((nc, 'sha256'), 'b' * 63),
             nums + 'the sha256 of the negative control file is not recorded', 1),
            ('the old record of a control: only that it did not agree', numbers((nc,), {'agrees': False, 'n_scored': 4, 'within_tolerance': 3}),
             nums + 'the negative control is not over the same rows', 3),
            ('no negative control', numbers((nc,), DROP), nums + 'the negative control does not disagree', 6),
        ]
        self.assertEqual(len({c[0] for c in cases}), len(cases))
        for name, build, needle, n in cases:
            with self.subTest(name):
                self.assertEqual(self.judge(self.install(entry())), [], 'complete: honoured')
                problems = self.judge(build())
                self.assertEqual(len(problems), n, problems)
                self.assertEqual(len([p for p in problems if needle in p]), 1, problems)

    def test_other_runtime_or_scoring_artifact_is_not_honoured(self):
        for name, e, needle in (('another scoring artifact', entry(artifact_sha256='0' * 64), 'different artifact bytes'),
                                ('another runtime', entry(runtime={'packages': {}, 'platform': 'other', 'python': '0'}), 'parity PASS was for runtime')):
            with self.subTest(name):
                self.install(e)
                self.assertEqual(parity.m5_binding_problems(e, bundle(), parity.m5_adoption()), [], 'every M5 link holds')
                ok, reason, detail = parity.honoured(e, bundle())
                self.assertEqual((ok, reason), (False, UNVERIFIED))
                self.assertIn(needle, detail)

    def test_an_adoption_at_the_default_path_counts_only_with_a_pinned_signature(self):
        """F5: honoured() called without an adoption reads the one on disk, and must verify it with the real verifier."""
        e, none = entry(), 'no signed operator adoption record verifies'
        other = self.keygen('intruder')
        record = json.dumps(adoption(e))

        def decided_by(who):
            return lambda: self.put(parity.M5_ADOPTION_FILE, json.dumps(adoption(e, decided_by=who)), parity.M5_ADOPTION_NS)

        cases = {'no signature file': lambda: self.put(parity.M5_ADOPTION_FILE, record),
                 'an empty signature file': lambda: write(parity.M5_ADOPTION_FILE + '.sig', b''),
                 'a signature by a key that is not pinned': lambda: self.put(parity.M5_ADOPTION_FILE, record, parity.M5_ADOPTION_NS, other),
                 'an export signature': lambda: self.put(parity.M5_ADOPTION_FILE, record, parity.M5_EXPORT_NS),
                 'a record edited after it was signed': lambda: write(parity.M5_ADOPTION_FILE, record + '\n'),
                 'decided by a principal the key is not listed for': decided_by('someone-else'),
                 'decided by the principal and a newline': decided_by(OPERATOR + '\n'), 'decided by nobody': decided_by(None),
                 'a record that does not adopt': lambda: self.put(parity.M5_ADOPTION_FILE, json.dumps(adoption(e, decision='DRAFT')), parity.M5_ADOPTION_NS),
                 'a record that is not JSON': lambda: self.put(parity.M5_ADOPTION_FILE, record[:-1], parity.M5_ADOPTION_NS),
                 'no record': lambda: os.remove(parity.M5_ADOPTION_FILE)}
        for name, breakage in cases.items():
            with self.subTest(name):
                self.install(e)
                self.assertTrue(parity.honoured(e, bundle())[0], 'complete: honoured')
                breakage()
                self.assertEqual(parity.honoured(e, bundle()), (False, UNVERIFIED, 'M5 PASS not honoured: ' + none))
                self.assertTrue(parity.honoured(e, bundle(), adoption=adoption(e))[0], 'only the adoption signature was missing')

    def test_the_seal_bytes_that_verify_are_the_bytes_the_score_file_is_read_from(self):
        """F4 at the gate: the seal is read once. Swapping the file between the check and the use changes nothing."""
        e = self.install(entry(recorded_scores_sha256='7' * 64))
        self.assertEqual(self.judge(e), ['the score file compared is not the one the signed export lists for this stream'])
        with replaced_after_first_open({parity.M5_EXPORT_SEAL: SEAL.replace(b'2' * 64, b'7' * 64)}):
            self.assertEqual(parity.honoured(e, bundle())[:2], (False, UNVERIFIED), 'verified one file, read the hash from another')
        e = self.install(entry())
        with replaced_after_first_open({parity.M5_EXPORT_SEAL: b'not the seal', parity.M5_EXPORT_SEAL_SIG: b'not a signature',
                                        parity.M5_ADOPTION_FILE: b'{}', parity.M5_ADOPTION_FILE + '.sig': b''}):
            self.assertEqual(parity.honoured(e, bundle())[:2], (True, None), 'what was read once and verified is what was used')
        self.assertEqual(parity.honoured(e, bundle())[:2], (False, UNVERIFIED), 'and the replaced files are not honoured afterwards')


class Signature(Keyed):
    """The real verifier against a throwaway key: the mechanism the operator's key ceremony will use."""

    def setUp(self):
        super().setUp()
        self.signers = parity.M5_ALLOWED_SIGNERS
        self.doc = os.path.join(self.d, 'SHA256SUMS')
        self.text = self.put(self.doc, '%s  EXPORT-HEADER.json\n' % ('a' * 64), parity.M5_EXPORT_NS)

    def test_only_the_pinned_signer_in_the_right_namespace_over_the_exact_bytes_verifies(self):
        v = parity.verify_signature
        self.assertTrue(v(self.doc, OPERATOR, parity.M5_EXPORT_NS))
        self.assertFalse(v(self.doc, OPERATOR, parity.M5_ADOPTION_NS), 'an export signature is not an adoption')
        self.assertFalse(v(self.doc, OPERATOR, 'file'), 'only the two M5 namespaces exist')
        self.assertFalse(v(self.doc, 'someone-else', parity.M5_EXPORT_NS))
        self.assertFalse(v(self.doc, '../synthetic operator', parity.M5_EXPORT_NS))
        with open(self.doc, 'a') as f:
            f.write('%s  EXTRA\n' % ('b' * 64))
        self.assertFalse(v(self.doc, OPERATOR, parity.M5_EXPORT_NS), 'one byte more and the signature is void')

    def test_a_changed_signers_file_or_an_unset_pin_trusts_no_one(self):
        with open(self.signers, 'a') as f:
            f.write('intruder ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE\n')
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS), 'the signers file is pinned by hash')
        os.remove(self.signers)
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS), 'no signers file, no signer')
        self.pin('%s %s\n' % (OPERATOR, self.public(self.key)))
        self.assertTrue(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))
        parity.M5_ALLOWED_SIGNERS_SHA256 = None
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))
        self.assertFalse(parity.verify_signed_bytes(self.text, self.signature(self.text, parity.M5_EXPORT_NS), OPERATOR, parity.M5_EXPORT_NS))

    def test_a_missing_signature_file_is_not_a_signature(self):
        sig = self.signature(self.text, parity.M5_EXPORT_NS)
        self.assertTrue(parity.verify_signed_bytes(self.text, sig, OPERATOR, parity.M5_EXPORT_NS))
        for nothing in (None, b'', sig.decode(), self.text):
            self.assertFalse(parity.verify_signed_bytes(self.text, nothing, OPERATOR, parity.M5_EXPORT_NS))
        self.assertFalse(parity.verify_signed_bytes(self.text.decode(), sig, OPERATOR, parity.M5_EXPORT_NS), 'only bytes are signed')
        os.remove(self.doc + '.sig')
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))
        os.remove(self.doc)
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))

    def test_a_fake_ssh_keygen_first_on_path_is_never_used(self):
        """F3: the verifier is /usr/bin/ssh-keygen, whatever PATH says."""
        fake, marker = os.path.join(self.d, 'bin'), os.path.join(self.d, 'the-fake-ran')
        os.mkdir(fake)
        write(os.path.join(fake, 'ssh-keygen'), '#!/bin/sh\n: > %s\nexit 0\n' % marker)
        os.chmod(os.path.join(fake, 'ssh-keygen'), 0o755)
        self.addCleanup(os.environ.__setitem__, 'PATH', os.environ['PATH'])
        os.environ['PATH'] = fake + os.pathsep + os.environ['PATH']
        self.assertEqual(os.path.dirname(shutil.which('ssh-keygen')), fake, 'the fake is what PATH resolves to')
        self.assertEqual(parity.M5_SSH_KEYGEN, KEYGEN)
        self.assertTrue(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))
        self.assertFalse(parity.verify_signature(self.doc, 'someone-else', parity.M5_EXPORT_NS), 'a tool that says yes to everything was asked')
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_ADOPTION_NS))
        self.assertFalse(os.path.exists(marker), 'the fake ssh-keygen was executed')

    def test_the_verifier_process_gets_a_fixed_tool_environment_and_private_copies(self):
        calls, real = [], subprocess.run

        def spy(argv, **kw):
            copies = [argv[argv.index(flag) + 1] for flag in ('-f', '-s')]
            calls.append((argv, kw, [read(p) for p in copies], stat.S_IMODE(os.stat(os.path.dirname(copies[0])).st_mode)))
            return real(argv, **kw)

        self.addCleanup(setattr, subprocess, 'run', real)
        subprocess.run = spy
        os.environ['LD_PRELOAD_M5_TEST'] = 'must not reach the verifier'
        self.addCleanup(os.environ.pop, 'LD_PRELOAD_M5_TEST')
        self.assertTrue(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))
        subprocess.run = real
        (argv, kw, copies, mode), = calls
        self.assertEqual(argv[:3], [KEYGEN, '-Y', 'verify'])
        self.assertEqual((argv[argv.index('-I') + 1], argv[argv.index('-n') + 1]), (OPERATOR, parity.M5_EXPORT_NS))
        self.assertEqual(kw['env'], {'PATH': '/usr/bin:/bin', 'LC_ALL': 'C'}, 'the environment of the verifier is fixed, not inherited')
        self.assertEqual(kw['input'], self.text, 'the document goes to the verifier from memory')
        self.assertEqual(copies, [read(self.signers), read(self.doc + '.sig')], 'the bytes that were read and checked, nothing else')
        self.assertEqual(mode, 0o700)
        self.assertFalse(any(self.d in a for a in argv), 'the verifier is given private copies, never a path that can be swapped')
        self.assertFalse(os.path.exists(os.path.dirname(argv[argv.index('-f') + 1])), 'the private copies are removed')

    def test_a_missing_verifier_or_a_timeout_is_not_a_signature(self):
        self.addCleanup(setattr, parity, 'M5_SSH_KEYGEN', parity.M5_SSH_KEYGEN)
        parity.M5_SSH_KEYGEN = os.path.join(self.d, 'no-such-tool')
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))
        yes = os.path.join(self.d, 'yes')
        write(yes, '#!/bin/sh\nexit 0\n')
        os.chmod(yes, 0o755)
        parity.M5_SSH_KEYGEN = yes
        self.assertTrue(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS), 'the stand-in tool is what runs now')
        real = subprocess.run

        def timeout(argv, **kw):
            raise subprocess.TimeoutExpired(argv, kw.get('timeout'))

        self.addCleanup(setattr, subprocess, 'run', real)
        subprocess.run = timeout
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))

    def test_a_principal_that_is_not_a_plain_name_is_refused_before_any_tool_runs(self):
        """F6: the whole name must match (a `$` also matches before a trailing newline). The tool here says yes to everything."""
        yes = os.path.join(self.d, 'bin', 'ssh-keygen')
        os.mkdir(os.path.dirname(yes))
        write(yes, '#!/bin/sh\nexit 0\n')
        os.chmod(yes, 0o755)
        self.addCleanup(setattr, parity, 'M5_SSH_KEYGEN', parity.M5_SSH_KEYGEN)
        self.addCleanup(os.environ.__setitem__, 'PATH', os.environ['PATH'])
        parity.M5_SSH_KEYGEN, os.environ['PATH'] = yes, os.path.dirname(yes) + os.pathsep + os.environ['PATH']
        self.assertTrue(parity.verify_signature(self.doc, 'someone-else', parity.M5_EXPORT_NS), 'the stand-in tool is what decides for a plain name')
        for principal in (OPERATOR + '\n', '\n', '*', 'a*', 'a,b', 'a b', '!a', '', 'x' * 65, None, 7, OPERATOR.encode()):
            with self.subTest(principal=principal):
                self.assertFalse(parity.verify_signature(self.doc, principal, parity.M5_EXPORT_NS))
        for namespace in ('file', '', None, parity.M5_EXPORT_NS + '\n', ['x']):
            with self.subTest(namespace=namespace):
                self.assertFalse(parity.verify_signature(self.doc, OPERATOR, namespace))

    def test_a_signers_file_that_could_widen_trust_is_refused(self):
        """F6: the pinned file may hold only `<principal> [namespaces="..."] <key type> <base64 key>` lines."""
        pub, v = self.public(self.key), parity.verify_signature
        kind, blob = pub.split()
        ca, user = self.keygen('ca'), self.keygen('user')
        subprocess.run([KEYGEN, '-q', '-s', ca, '-I', 'certificate', '-n', OPERATOR, user + '.pub'], check=True, capture_output=True, stdin=subprocess.DEVNULL)
        by_certificate, as_adoption = os.path.join(self.d, 'BY-CERTIFICATE'), os.path.join(self.d, 'AS-ADOPTION')
        write(by_certificate, self.text)
        write(by_certificate + '.sig', self.signature(self.text, parity.M5_EXPORT_NS, user + '-cert.pub'))
        self.put(as_adoption, self.text, parity.M5_ADOPTION_NS)
        self.pin('%s cert-authority %s\n' % (OPERATOR, self.public(ca)))
        self.assertFalse(v(by_certificate, OPERATOR, parity.M5_EXPORT_NS), 'cert-authority: a key that is not in the pinned file signed, through a certificate')
        refused = {'cert-authority beside the plain key': '%s %s\n%s cert-authority %s\n' % (OPERATOR, pub, OPERATOR, self.public(ca)),
                   'any principal': '* %s\n' % pub, 'a principal pattern': 'synthetic-* %s\n' % pub,
                   'a list of principals': '%s,someone-else %s\n' % (OPERATOR, pub), 'a negated principal': '!nobody %s\n' % pub,
                   'a validity date': '%s valid-before="20991231" %s\n' % (OPERATOR, pub),
                   'any namespace': '%s namespaces="*" %s\n' % (OPERATOR, pub), 'another namespace': '%s namespaces="file,%s" %s\n' % (OPERATOR, parity.M5_EXPORT_NS, pub),
                   'a comment line': '# the operator\n%s %s\n' % (OPERATOR, pub), 'a key comment': '%s %s operator@host\n' % (OPERATOR, pub),
                   'a blank line': '%s %s\n\n' % (OPERATOR, pub), 'no final newline': '%s %s' % (OPERATOR, pub),
                   'a carriage return': '%s %s\r\n' % (OPERATOR, pub), 'a tab': '%s\t%s\n' % (OPERATOR, pub), 'two spaces': '%s  %s\n' % (OPERATOR, pub),
                   'a certificate as the key': '%s %s-cert-v01@openssh.com %s\n' % (OPERATOR, kind, blob), 'an unknown key type': '%s ssh-dss %s\n' % (OPERATOR, blob),
                   'a key that is not base64': '%s %s %s!\n' % (OPERATOR, kind, blob), 'text that is not ASCII': '%s %s\né %s\n' % (OPERATOR, pub, pub),
                   'an empty file': ''}
        for name, text in refused.items():
            with self.subTest(name):
                self.pin(text)
                self.assertIsNotNone(parity.m5_signers_problem(text.encode()))
                self.assertIsNone(parity.m5_trust_root()[0])
                self.assertFalse(v(self.doc, OPERATOR, parity.M5_EXPORT_NS), 'pinned by hash, validly signed by the listed key, and still refused')
                self.assertFalse(v(self.doc, 'anyone', parity.M5_EXPORT_NS))
        accepted = {'the plain line': ('%s %s\n' % (OPERATOR, pub), True, True),
                    'two signers': ('%s %s\nsecond-operator %s\n' % (OPERATOR, pub, self.public(ca)), True, True),
                    'restricted to the export namespace': ('%s namespaces="%s" %s\n' % (OPERATOR, parity.M5_EXPORT_NS, pub), True, False),
                    'restricted to the adoption namespace': ('%s namespaces="%s" %s\n' % (OPERATOR, parity.M5_ADOPTION_NS, pub), False, True),
                    'restricted to both': ('%s namespaces="%s,%s" %s\n' % (OPERATOR, parity.M5_ADOPTION_NS, parity.M5_EXPORT_NS, pub), True, True)}
        for name, (text, export_ok, adoption_ok) in accepted.items():
            with self.subTest(name):
                self.pin(text)
                self.assertIsNone(parity.m5_signers_problem(text.encode()))
                self.assertEqual((v(self.doc, OPERATOR, parity.M5_EXPORT_NS), v(as_adoption, OPERATOR, parity.M5_ADOPTION_NS)), (export_ok, adoption_ok))
                self.assertFalse(v(by_certificate, OPERATOR, parity.M5_EXPORT_NS), 'a certificate is never a listed key')
                self.assertFalse(v(self.doc, 'someone-else', parity.M5_EXPORT_NS))

    def test_the_signers_bytes_that_were_hashed_are_the_bytes_the_verifier_gets(self):
        """F4: the signers file is read once. A file swapped in after the hash check is never what verifies."""
        intruder = self.keygen('intruder')
        self.put(self.doc, self.text, parity.M5_EXPORT_NS, intruder)
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))
        swapped = ('%s %s\n' % (OPERATOR, self.public(intruder))).encode()
        with replaced_after_first_open({self.signers: swapped}):
            self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS), 'hashed the pinned file, verified against another')
        with open(self.signers, 'rb') as f:
            self.assertEqual(f.read(), swapped, 'the file really was replaced after its first read')

    def test_the_document_bytes_that_verify_are_the_bytes_parsed(self):
        """F4: an adoption record is read once. Content that was never signed is never returned as verified."""
        never_signed = json.dumps(adoption(forged(), export_sha256sums_sha256='b' * 64)).encode()
        signed = self.put(parity.M5_ADOPTION_FILE, json.dumps(adoption(entry())), parity.M5_ADOPTION_NS)
        self.assertEqual(parity.m5_adoption(), json.loads(signed))
        write(parity.M5_ADOPTION_FILE, never_signed)
        with replaced_after_first_open({parity.M5_ADOPTION_FILE: signed}):
            self.assertIsNone(parity.m5_adoption(), 'parsed one read, verified another')
        with replaced_after_first_open({parity.M5_ADOPTION_FILE: never_signed}):
            self.assertEqual(parity.m5_adoption(), json.loads(signed), 'the signed bytes that were read are the record')
        self.assertIsNone(parity.m5_adoption())
        with replaced_after_first_open({self.doc: b'other bytes'}):
            self.assertTrue(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS), 'the bytes read are the bytes verified')
        self.assertFalse(parity.verify_signature(self.doc, OPERATOR, parity.M5_EXPORT_NS))


class EndToEnd(Keyed):
    """The whole procedure on the synthetic export with the throwaway key and the REAL verifier, artifacts and bundles: signed
    export, candidate, adoption-check, signed adoption and committed seal, honoured. Only the CSV hash and our scorer's rows
    are stubbed (no custody CSV and no model runtime here)."""

    def setUp(self):
        super().setUp()
        self.export = os.path.join(self.d, 'export')
        self.files = write_export(self.export)
        self.sums = os.path.join(self.export, 'SHA256SUMS')
        self.put(self.sums, self.files['SHA256SUMS'], parity.M5_EXPORT_NS)
        stub_csv_and_scorer(self)
        self.controls = {}
        for sid in STREAMS:
            self.controls[sid] = os.path.join(self.d, 'control-%s.jsonl' % sid)
            write(self.controls[sid], ''.join(json.dumps(list(r)) + '\n' for r in control()))
        self.specs = inventory.load()

    def candidate(self):
        neg = {sid: parity.m5_control(p) for sid, p in self.controls.items()}
        return parity.m5_candidate(self.export, OPERATOR, {sid: v[0] for sid, v in neg.items()}, FAKE_CSV, control_sha256={sid: v[1] for sid, v in neg.items()})

    def adopt(self, rec, sign=True, **kw):
        """The operator's adoption record for the PASS entries of a candidate, at the default path."""
        ad = {'fixture': 'SYNTHETIC', 'schema': parity.M5_ADOPTION_SCHEMA, 'decision': 'ADOPT_M5_AUTHENTIC_PARITY', 'decided_by': OPERATOR,
              'export_sha256sums_sha256': rec['export_sha256sums_sha256'],
              'streams': {sid: {'entry_sha256': common.contracts().sha256_obj(e)} for sid, e in rec['streams'].items()}}
        ad.update(kw)
        self.put(parity.M5_ADOPTION_FILE, json.dumps(ad, indent=1), parity.M5_ADOPTION_NS if sign else None)

    def commit_seal(self):
        for src, dst in ((self.sums, parity.M5_EXPORT_SEAL), (self.sums + '.sig', parity.M5_EXPORT_SEAL_SIG)):
            shutil.copyfile(src, dst)

    def cli(self, *argv):
        import m5_parity
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = m5_parity.main(list(argv))
        return code, out.getvalue()

    def test_export_candidate_adoption_and_seal_together_are_honoured_and_nothing_less(self):
        rec = self.candidate()
        self.assertEqual({sid: e['status'] for sid, e in rec['streams'].items()}, {'M5-D01': 'PASS', 'M5-D02': 'PASS'})
        self.assertEqual(rec['export_sha256sums_sha256'], sha(self.files['SHA256SUMS']))
        bundles = {sid: trust.Bundle(self.specs[sid]) for sid in STREAMS}
        steps = [('the candidate alone', lambda: None, False), ('and the signed adoption', lambda: self.adopt(rec), False),
                 ('and the committed export seal', self.commit_seal, True),
                 ('with the adoption unsigned', lambda: self.adopt(rec, sign=False), False), ('signed again', lambda: self.adopt(rec), True),
                 ('with the seal signature removed', lambda: os.remove(parity.M5_EXPORT_SEAL_SIG), False), ('committed again', self.commit_seal, True),
                 ('with the signer no longer pinned', lambda: setattr(parity, 'M5_ALLOWED_SIGNERS_SHA256', None), False)]
        for name, step, want in steps:
            step()
            for sid in STREAMS:
                with self.subTest(name, stream=sid):
                    ok, reason, detail = parity.honoured(rec['streams'][sid], bundles[sid])
                    self.assertEqual((ok, reason), (want, None if want else UNVERIFIED), detail)

    def test_the_scorer_entry_point_follows_the_same_chain(self):
        """FormulaArtifact.require_parity is the second gate in front of score(): it must open and close with honoured()."""
        rec = self.candidate()
        record = os.path.join(self.d, 'GOLDEN-PARITY.json')
        write(record, json.dumps({'streams': rec['streams']}))
        self.addCleanup(setattr, common, 'PARITY_FILE', common.PARITY_FILE)
        common.PARITY_FILE = record
        scorer = trust.Bundle(self.specs['M5-D02']).scorer
        with self.assertRaises(common.TrustError):
            scorer.require_parity()                                             # a PASS in the record, nothing adopted
        self.adopt(rec)
        self.commit_seal()
        scorer.require_parity()                                                 # the complete chain: no refusal
        write(parity.M5_EXPORT_SEAL, self.files['SHA256SUMS'] + b'\n')
        with self.assertRaises(common.TrustError) as cm:
            scorer.require_parity()
        self.assertEqual(cm.exception.reason, UNVERIFIED)

    def test_a_forged_entry_is_refused_beside_a_genuine_chain(self):
        rec = self.candidate()
        self.commit_seal()
        b = trust.Bundle(self.specs['M5-D01'])
        genuine, other = rec['streams']['M5-D01'], rec['streams']['M5-D02']
        hand = forged(artifact_sha256=b.artifact_sha256, files_sha256=b.hashes, adapter_sources_sha256=parity.m5_adapter_closure(),
                      fitted_model_identity=self.specs['M5-D01'].raw['fitted_model_identity'])
        for name, e in {'the reviewer\'s hand-written PASS': hand,
                        'the genuine entry with one more row within the tolerance': edited(genuine, ('within_tolerance',), 3),
                        'the genuine entry with the score file of the other detector': edited(genuine, ('recorded_scores_sha256',), other['recorded_scores_sha256']),
                        'the genuine entry of the other detector': other}.items():
            with self.subTest(name):
                self.adopt({'export_sha256sums_sha256': e['reference']['export_sha256sums_sha256'], 'streams': {'M5-D01': e}})
                self.assertIsNotNone(parity.m5_adoption(), 'the forger holds a valid adoption signature for exactly this entry')
                self.assertEqual(parity.honoured(e, b)[:2], (False, UNVERIFIED))
        self.adopt(rec)
        self.assertTrue(parity.honoured(genuine, b)[0])

    def test_the_candidate_needs_the_pinned_signature_on_the_export(self):
        cases = {'signed by a key that is not pinned': lambda: self.put(self.sums, self.files['SHA256SUMS'], parity.M5_EXPORT_NS, self.keygen('intruder')),
                 'signed as an adoption': lambda: self.put(self.sums, self.files['SHA256SUMS'], parity.M5_ADOPTION_NS),
                 'not signed': lambda: os.remove(self.sums + '.sig'),
                 'a score file changed after signing': lambda: write(os.path.join(self.export, 'M5-D01-REFERENCE-SCORES.jsonl'), b''),
                 'no signer pinned': lambda: setattr(parity, 'M5_ALLOWED_SIGNERS_SHA256', None)}
        for name, breakage in cases.items():
            with self.subTest(name):
                write_export(self.export)
                self.put(self.sums, self.files['SHA256SUMS'], parity.M5_EXPORT_NS)
                self.pin('%s %s\n' % (OPERATOR, self.public(self.key)))
                self.assertEqual(self.candidate()['streams']['M5-D01']['status'], 'PASS', 'complete: compared')
                breakage()
                with self.assertRaises(parity.M5Refused):
                    self.candidate()
        self.pin('%s %s\n' % (OPERATOR, self.public(self.key)))
        self.put(self.sums, self.files['SHA256SUMS'], parity.M5_EXPORT_NS)
        with self.assertRaises(parity.M5Refused):
            parity.m5_candidate(self.export, 'someone-else', {}, FAKE_CSV)       # signed, by another principal than the one named

    def test_the_operator_commands_print_what_to_adopt_and_check_it_before_signing(self):
        args = ['--export', self.export, '--signer', OPERATOR, '--csv', FAKE_CSV] + ['--negative-control=%s=%s' % kv for kv in sorted(self.controls.items())]
        out = os.path.join(self.d, 'candidate.json')
        code, text = self.cli('candidate', '--out', out, *args)
        self.assertEqual(code, 0, text)
        rec = common.read_json(out)
        hashes = {sid: common.contracts().sha256_obj(e) for sid, e in rec['streams'].items()}
        for sid in STREAMS:
            self.assertIn('%s: entry_sha256 %s\n' % (sid, hashes[sid]), text)
        self.assertIn('export SHA256SUMS sha256 %s\n' % sha(self.files['SHA256SUMS']), text)
        self.assertEqual(self.cli('candidate', '--out', out, *args)[0], 2, 'write-once')

        check = ['adoption-check', '--adoption', parity.M5_ADOPTION_FILE] + args
        self.adopt(rec, sign=False)                                              # the record the operator is about to sign
        before = sorted(os.listdir(self.d))
        code, text = self.cli(*check)
        self.assertEqual(code, 0, text)
        self.assertIn('binds exactly the recomputed candidate entries', text)
        self.assertEqual(sorted(os.listdir(self.d)), before, 'the check writes nothing')
        self.assertFalse(parity.honoured(rec['streams']['M5-D01'], trust.Bundle(self.specs['M5-D01']))[0], 'a check unlocks nothing')
        self.adopt(rec, sign=False, streams={'M5-D01': {'entry_sha256': hashes['M5-D01']}})
        self.assertEqual(self.cli(*check)[0], 0, 'a record may adopt one stream; the other keeps abstaining')
        differs = {'another entry hash': dict(streams={'M5-D01': {'entry_sha256': hashes['M5-D02']}, 'M5-D02': {'entry_sha256': hashes['M5-D02']}}),
                   'no entry hash': dict(streams={'M5-D01': {}}), 'no stream': dict(streams={}),
                   'a stream that is not M5': dict(streams={'M4': {'entry_sha256': hashes['M5-D01']}}),
                   'another export': dict(export_sha256sums_sha256='0' * 64), 'no export': dict(export_sha256sums_sha256=None)}
        for name, kw in differs.items():
            with self.subTest(name):
                self.adopt(rec, sign=False, **kw)
                code, text = self.cli(*check)
                self.assertEqual(code, 3, text)
                self.assertIn('differs: ', text)
        refused = {'not an adoption': dict(decision='DRAFT'), 'another schema': dict(schema='x'), 'decided by nobody': dict(decided_by=None),
                   'decided by a name with a newline': dict(decided_by=OPERATOR + '\n')}
        for name, kw in refused.items():
            with self.subTest(name):
                self.adopt(rec, sign=False, **kw)
                self.assertEqual(self.cli(*check)[0], 2)
        self.adopt(rec, sign=False)
        write(self.controls['M5-D02'], ''.join(json.dumps(list(r)) + '\n' for r in OURS))      # a control that agrees: D02 is FAIL now
        code, text = self.cli(*check)
        self.assertEqual(code, 3, text)
        self.assertIn('differs: M5-D02: the recomputed entry is FAIL', text)
        self.assertEqual(text.count('differs: '), 1, text)
        os.remove(self.sums + '.sig')
        code, text = self.cli(*check)
        self.assertEqual((code, text.startswith('refused: M5Refused: SHA256SUMS carries no valid signature')), (2, True), text)

    def test_the_reviewers_empty_control_through_the_command_is_no_pass(self):
        """F2 as demonstrated: --negative-control M5-D01=/dev/null used to give PASS."""
        out = os.path.join(self.d, 'candidate.json')
        code, text = self.cli('candidate', '--out', out, '--export', self.export, '--signer', OPERATOR, '--csv', FAKE_CSV,
                              '--negative-control', 'M5-D01=/dev/null', '--negative-control', 'M5-D02=' + self.controls['M5-D02'])
        self.assertEqual(code, 3, text)
        self.assertEqual({sid: e['status'] for sid, e in common.read_json(out)['streams'].items()}, {'M5-D01': 'UNVERIFIED', 'M5-D02': 'PASS'})
        self.assertIn('M5-D01: UNVERIFIED %s\n' % UNVERIFIED, text)
        for bad in (['M4=/dev/null'], ['M5-D01'], ['M5-D01=/dev/null', 'M5-D01=/dev/null'], ['M5-D01=' + os.path.join(self.d, 'no-such-file')]):
            code, text = self.cli('candidate', '--out', os.path.join(self.d, 'never.json'), '--export', self.export, '--signer', OPERATOR, '--csv', FAKE_CSV,
                                  *['--negative-control=' + x for x in bad])
            self.assertEqual((code, os.path.exists(os.path.join(self.d, 'never.json'))), (2, False), text)


class ProductCallers(unittest.TestCase):
    def test_no_product_code_hands_the_gate_an_adoption_of_its_own(self):
        """honoured() takes an explicit adoption only so that tests can build a chain. A product caller that passed one
        would skip the signature check of the adoption record, so there must be none: every call outside the tests gives
        the entry and the bundle and nothing else."""
        import ast
        calls = []
        for root, dirs, files in os.walk(os.path.dirname(APP)):                 # apps/
            dirs[:] = [d for d in dirs if d not in ('tests', 'node_modules', '__pycache__', 'web')]
            for f in files:
                if not f.endswith('.py') or f.startswith('test_'):
                    continue
                path = os.path.join(root, f)
                with open(path) as fh:
                    try:
                        tree = ast.parse(fh.read())
                    except SyntaxError:
                        continue
                for node in ast.walk(tree):
                    if isinstance(node, ast.Call) and getattr(node.func, 'attr', getattr(node.func, 'id', None)) == 'honoured':
                        calls.append((os.path.relpath(path, os.path.dirname(APP)), node.lineno, len(node.args), [k.arg for k in node.keywords]))
        self.assertGreaterEqual(len(calls), 2, 'the runner and the scorer both call the gate')
        for path, line, nargs, kws in calls:
            self.assertEqual((nargs, kws), (2, []), '%s:%d passes more than the entry and the bundle to honoured()' % (path, line))


if __name__ == '__main__':
    unittest.main(verbosity=1)
