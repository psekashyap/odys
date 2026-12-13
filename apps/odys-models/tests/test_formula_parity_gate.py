"""The parity gate of the fitted-formula streams M5-D01 / M5-D02. SYNTHETIC records only: no reference export exists, no
custody CSV is read, no model runtime is needed for the portable classes (Honoured, Links, Compare).

    python3 -I -B apps/odys-models/tests/test_formula_parity_gate.py

The question these tests answer: can an M5 stream emit SCORED without a comparison with a training-host reference export
that passed by the fixed rule, for exactly these artifact files, this adapter code and this runtime? The answer must be no,
including for records that merely claim a PASS. No approval is part of the gate: SHADOW scores never act.

Reference, Candidate and Gate read the installed model artifacts (the inventory, the fitted files, the export wrapper):
they are declared UNAVAILABLE where those are not installed.
"""
import builtins
import contextlib
import copy
import hashlib
import io
import json
import os
import shutil
import sys
import tempfile
import types
import unittest

APP = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, APP)
sys.path.insert(1, os.path.join(APP, 'tests'))      # test_formula_isolation: the runner's score record
from odys_models import common, inventory, parity, runner, trust  # noqa: E402
sys.path.append(os.path.join(common.REPO, 'tools', 'check'))
from model_release import needs_golden_parity, needs_model_release  # noqa: E402  (what reads the model release skips where it is not installed)
from lab_data import lab  # noqa: E402  (what needs unpublished data skips, and pytest deselects it, where the data is absent)

SHA = 'd' * 64
STREAMS = ('M5-D01', 'M5-D02')
UNVERIFIED = 'GOLDEN_VECTOR_PARITY_UNVERIFIED'
DROP = object()
FAKE_CSV = '/nonexistent/SYNTHETIC-FEATURES.csv'
# the three lines of a synthetic export's SHA256SUMS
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
         'reference': {'class': parity.M5_REFERENCE_CLASS, 'export_sha256sums_sha256': sha(SEAL), 'files_sha256': parity.m5_sums(SEAL)},
         'runtime': {'packages': {}, 'platform': common.platform_id(), 'python': common.python_version()}}
    e.update(kw)
    return e


def pinned(test, *entries, export_sums=SEAL, **over):
    """Point the gate at a temporary M5 record pin that names exactly these synthetic entries (for the synthetic bundle()),
    and at a temporary installed reference export whose SHA256SUMS bytes are export_sums (None: no export installed).
    `over` replaces top-level pin fields. Returns the pin path."""
    d = tempfile.mkdtemp(prefix='m5pin-')
    test.addCleanup(shutil.rmtree, d)
    exp = os.path.join(d, 'M5-REFERENCE-EXPORT')
    os.makedirs(exp)
    if export_sums is not None:
        write(os.path.join(exp, 'SHA256SUMS'), export_sums)
    pin = {'schema': parity.M5_RECORD_PIN_SCHEMA, 'reference_export_sha256sums_sha256': sha(SEAL),
           'streams': {e['stream']: {'entry_sha256': parity.m5_entry_sha256(e), 'fitted_model_identity': 'f' * 64,
                                     'files_sha256': {'M5-D01-FITTED-MODEL.json': SHA}} for e in entries}}
    pin.update(over)
    path = os.path.join(d, 'M5-PARITY-RECORD.json')
    write(path, json.dumps(pin))
    for name, value in (('M5_RECORD_PIN', path), ('M5_REFERENCE_EXPORT', exp)):
        test.addCleanup(setattr, parity, name, getattr(parity, name))
        setattr(parity, name, value)
    return path


def forged(**kw):
    """A reproduction of a forged parity record: a hand-written PASS with the right artifact, file, adapter and runtime bindings and a
    reference that only CLAIMS a class and an export hash. No export, no comparison."""
    e = {'stream': 'M5-D01', 'status': 'PASS', 'n': 10, 'max_abs_diff': 0.0, 'tolerance': {'kind': 'abs', 'value': 1e-12},
         'artifact_sha256': SHA, 'files_sha256': {'M5-D01-FITTED-MODEL.json': SHA}, 'fitted_model_identity': 'f' * 64,
         'adapter_sources_sha256': 'c' * 64, 'reference': {'class': parity.M5_REFERENCE_CLASS, 'export_sha256sums_sha256': 'b' * 64},
         'runtime': {'packages': {}, 'platform': common.platform_id(), 'python': common.python_version()}}
    e.update(kw)
    return e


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
    """The gate on synthetic entries: a complete PASS is honoured with nothing else, a failed or missing entry abstains."""

    def setUp(self):
        self._closure, parity.m5_adapter_closure = parity.m5_adapter_closure, lambda: 'c' * 64
        pinned(self, entry())

    def tearDown(self):
        parity.m5_adapter_closure = self._closure

    def test_a_complete_pass_is_honoured_without_any_approval(self):
        import inspect
        self.assertEqual(parity.m5_binding_problems(entry(), bundle()), [])
        ok, reason, detail = parity.honoured(entry(), bundle())
        self.assertEqual((ok, reason), (True, None), detail)
        self.assertTrue(parity.m5_golden_pass((ok, reason, detail)), detail)
        self.assertEqual(list(inspect.signature(parity.honoured).parameters), ['entry', 'bundle'], 'the gate takes no adoption')
        for gone in ('m5_adoption', 'verify_signed_bytes', 'm5_trust_root', 'M5_ALLOWED_SIGNERS_SHA256', 'm5_sc_adoption'):
            self.assertFalse(hasattr(parity, gone), gone)

    def test_the_reviewers_forged_pass_is_refused(self):
        """A hand-written PASS with the right artifact, file, adapter and runtime bindings and a reference that only CLAIMS a
        class and an export hash: no comparison, no numbers, no score file."""
        ok, reason, detail = parity.honoured(forged(), bundle())
        self.assertEqual((ok, reason), (False, UNVERIFIED))
        self.assertIn('the score file compared is not the one the export lists', detail)
        self.assertIn('the recorded numbers are not a PASS', detail)

    def test_a_failed_or_missing_entry_abstains(self):
        self.assertEqual(parity.honoured(None, bundle())[1], UNVERIFIED)
        self.assertEqual(parity.honoured(entry(status='UNVERIFIED'), bundle())[1], UNVERIFIED)
        self.assertEqual(parity.honoured(entry(status='FAIL', status_mismatches=1), bundle())[1], 'GOLDEN_VECTOR_PARITY_FAILED')

    def test_other_runtime_or_scoring_artifact_is_not_honoured(self):
        for name, e, needle in (('another scoring artifact', entry(artifact_sha256='0' * 64), 'different artifact bytes'),
                                ('another runtime', entry(runtime={'packages': {}, 'platform': 'other', 'python': '0'}), 'parity PASS was for runtime')):
            with self.subTest(name):
                self.assertEqual(parity.m5_binding_problems(e, bundle()), [], 'every M5 link holds')
                ok, reason, detail = parity.honoured(e, bundle())
                self.assertEqual((ok, reason), (False, UNVERIFIED))
                self.assertIn(needle, detail)

    def test_the_other_streams_are_not_touched_by_the_m5_rule(self):
        e = forged(stream='M4')
        e.pop('reference')
        self.assertTrue(parity.honoured(e, bundle(kind='GRADIENT_BOOSTED_TREES'))[0])

    def test_without_installed_evidence_the_shadow_class_changes_nothing(self):
        self.addCleanup(setattr, parity, 'M5_SC_DIR', parity.M5_SC_DIR)
        parity.M5_SC_DIR = os.path.join(os.sep, 'nonexistent', 'm5-shadow-computational')
        for e in (None, entry(status='UNVERIFIED')):
            self.assertEqual(parity.honoured(e, bundle()), parity.golden_honoured(e, bundle()))


class Links(unittest.TestCase):
    """Each link of the M5 PASS, removed alone from the complete entry."""

    REFUSED = 'M5 PASS not honoured: '

    def setUp(self):
        self._closure, parity.m5_adapter_closure = parity.m5_adapter_closure, lambda: 'c' * 64
        pinned(self, entry())

    def tearDown(self):
        parity.m5_adapter_closure = self._closure

    def judge(self, e):
        ok, reason, detail = parity.honoured(e, bundle())
        if ok:
            self.assertEqual((reason, detail), (None, parity.M5_GOLDEN_PASS_PREFIX + 'PASS n=10 max_abs_diff=0.0 tol=%s' % {'kind': 'abs', 'value': 1e-12}))
            return []
        self.assertEqual(reason, UNVERIFIED)
        self.assertTrue(detail.startswith(self.REFUSED), detail)
        return detail[len(self.REFUSED):].split('; ')

    def test_every_link_is_required(self):
        """One sub-test per condition. Each starts from the complete, honoured chain and removes exactly one link; where one
        fact carries two links, the named one must be among the problems."""
        def numbers(path, value):
            return lambda: edited(entry(), path, value)

        nc, named = 'negative_control', ('reference', 'export_sha256sums_sha256')
        export, scores, nums = ('does not name the export SHA256SUMS', 'the score file compared is not the one the export lists',
                                'the recorded numbers are not a PASS: ')
        files = ('reference', 'files_sha256')
        cases = [
            ('the entry is for another stream', lambda: entry(stream='M5-D02'), 'the parity entry is for stream', 1),
            # the bindings to this artifact, this fitted model, this adapter code and a training-host reference
            ('other artifact files', numbers(('files_sha256',), {'M5-D01-FITTED-MODEL.json': '0' * 64}), 'the artifact files differ', 1),
            ('another fitted identity', numbers(('fitted_model_identity',), '0' * 64), 'the fitted model identity differs', 1),
            ('other adapter sources', numbers(('adapter_sources_sha256',), '0' * 64), 'the adapter v1.3 sources differ', 1),
            ('a reference of another class', numbers(('reference', 'class'), 'NOT_A_REFERENCE_OTHER_HOST_DRY_RUN'), 'not a training-host reference export', 1),
            # the entry names the export it compared, and the score file that export lists for this stream
            ('no export named', numbers(named, DROP), export, 1),
            ('an export named in upper case', numbers(named, sha(SEAL).upper()), export, 1),
            ('another score file was compared', numbers(('recorded_scores_sha256',), '0' * 64), scores, 1),
            ('the score file of the other detector was compared', numbers(('recorded_scores_sha256',), '3' * 64), scores, 1),
            ('the entry records no score file', numbers(('recorded_scores_sha256',), DROP), scores, 1),
            ('the export lists no score file for this stream', numbers(files, {'M5-D02-REFERENCE-SCORES.jsonl': '2' * 64}), scores, 1),
            ('the export file list is missing', numbers(files, DROP), scores, 1),
            ('neither lists a score file (None == None)', lambda: edited(edited(entry(), files, DROP), ('recorded_scores_sha256',), DROP), scores, 1),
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
                self.assertEqual(self.judge(entry()), [], 'complete: honoured')
                problems = self.judge(build())
                self.assertEqual(len(problems), n, problems)
                self.assertEqual(len([p for p in problems if needle in p]), 1, problems)


class RecordPin(unittest.TestCase):
    """The M5 golden PASS scores only as the record pinned in the committed M5-PARITY-RECORD.json: absent, altered or
    mismatched records keep GOLDEN_VECTOR_PARITY_UNVERIFIED; the pinned one scores, in SHADOW, with verdict NO_THRESHOLD."""

    NOT_PINNED = 'M5 golden PASS is not the pinned parity record: '

    def setUp(self):
        self._closure, parity.m5_adapter_closure = parity.m5_adapter_closure, lambda: 'c' * 64
        self.addCleanup(setattr, parity, 'm5_adapter_closure', self._closure)
        self.addCleanup(os.environ.pop, parity.M5_SC_REPLAY_ENV, None)
        os.environ.pop(parity.M5_SC_REPLAY_ENV, None)

    def refused(self, e=None, b=None):
        ok, reason, detail = parity.honoured(entry() if e is None else e, b or bundle())
        self.assertEqual((ok, reason), (False, UNVERIFIED), detail)
        self.assertFalse(parity.m5_golden_pass((ok, reason, detail)))
        return detail

    def score(self, gate, thr=None):
        """What the runner records for one SCORED row of M5-D01 under this gate result."""
        import test_formula_isolation as I
        ctx = I.context('M5-D01')
        ctx.parity['M5-D01'] = gate
        thr = thr or {'defined': False, 'value': None, 'source': 'none fitted (M5 streams have no threshold)'}
        return runner.score_record(ctx, I.spec('M5-D01', 'FITTED_FORMULA', thr), I.feature_record(), 7, 'REPLAY', 'SCORED', 0.5, None,
                                   None, I.TO, 1.0, I.TO)

    def test_the_pinned_record_lets_m5_score_in_shadow(self):
        pinned(self, entry())
        gate = parity.honoured(entry(), bundle())
        self.assertEqual(gate, (True, None, parity.M5_GOLDEN_PASS_PREFIX + 'PASS n=10 max_abs_diff=0.0 tol=%s' % {'kind': 'abs', 'value': 1e-12}))
        rec = self.score(gate)
        self.assertEqual((rec['status'], rec['score'], rec['verdict'], rec['mode']), ('SCORED', 0.5, 'NO_THRESHOLD', 'SHADOW'))
        self.assertNotIn('parity_evidence', rec, 'a golden score claims no experimental class')
        self.assertEqual(common.check(rec), [])

    def test_no_record_or_no_pin_keeps_m5_abstaining(self):
        pinned(self, entry())
        ok, reason, detail = parity.honoured(None, bundle())
        self.assertEqual((ok, reason), (False, UNVERIFIED))
        self.assertTrue(detail.startswith('no parity record for this stream'), detail)
        self.assertEqual(self.score((ok, reason, detail))['status'], 'NOT_SCOREABLE')
        os.remove(parity.M5_RECORD_PIN)
        self.assertIn('cannot be read', self.refused())
        rec = self.score(parity.honoured(entry(), bundle()))
        self.assertEqual((rec['status'], rec['not_scoreable']['reason']), ('NOT_SCOREABLE', UNVERIFIED))

    def test_an_altered_record_keeps_m5_abstaining(self):
        pinned(self, entry())
        for name, e in (('another detail text', entry(detail='edited')),
                        ('another negative control file', edited(entry(), ('negative_control', 'sha256'), '8' * 64)),
                        ('another exact digest, still equal on both sides', entry(scored_exact_digest={'ours': '7' * 64, 'reference': '7' * 64})),
                        ('more scored rows', entry(n_scored=5, within_tolerance=5, negative_control=dict(entry()['negative_control'], n_scored=5)))):
            with self.subTest(name):
                self.assertEqual(parity.m5_binding_problems(e, bundle()), [], 'the alteration is a PASS by the rule')
                self.assertIn('the parity entry is not the pinned one', self.refused(e))
                self.assertEqual(self.score(parity.honoured(e, bundle()))['status'], 'NOT_SCOREABLE')

    def test_a_record_for_other_artifacts_or_another_export_keeps_m5_abstaining(self):
        other = types.SimpleNamespace(**dict(vars(bundle()), hashes={'M5-D01-FITTED-MODEL.json': '0' * 64}))
        e_other = entry(files_sha256=other.hashes)
        cases = (
            ('the pin names other artifact files', lambda: pinned(self, e_other), e_other, other, 'the pin is for other artifact files'),
            ('the pin names another fitted identity', lambda: (pinned(self, entry()), self._edit_pin(fitted_model_identity='0' * 64)),
             entry(), None, 'the pin is for another fitted model identity'),
            ('the pin names no entry for this stream', lambda: pinned(self, entry(stream='M5-D02')), entry(), None, 'names no parity entry for M5-D01'),
            ('a pin of another schema', lambda: pinned(self, entry(), schema='odys.other.v1'), entry(), None, 'is not an'),
            ('no reference export installed', lambda: pinned(self, entry(), export_sums=None), entry(), None, 'not installed beside the artifacts'),
            ('another reference export installed', lambda: pinned(self, entry(), export_sums=SEAL + b'\n'), entry(), None, 'do not name one export SHA256SUMS'),
            ('the pin names another export', lambda: pinned(self, entry(), reference_export_sha256sums_sha256='0' * 64), entry(), None,
             'do not name one export SHA256SUMS'),
        )
        for name, setup, e, b, needle in cases:
            with self.subTest(name):
                setup()
                self.assertIn(needle, self.refused(e, b))
        self.assertEqual(parity.honoured(entry(), bundle())[1], UNVERIFIED)

    def _edit_pin(self, **stream_fields):
        with open(parity.M5_RECORD_PIN) as f:
            pin = json.load(f)
        pin['streams']['M5-D01'].update(stream_fields)
        write(parity.M5_RECORD_PIN, json.dumps(pin))

    def test_only_the_pinned_golden_pass_scores(self):
        """A golden-style PASS detail without the pin, or any other passing gate, never makes an M5 score; nor does the pinned
        record for a stream that has a threshold."""
        for gate in ((True, None, 'PASS n=10 max_abs_diff=0.0 tol=abs'), (True, None, 'anything'),
                     (False, UNVERIFIED, parity.M5_GOLDEN_PASS_PREFIX + 'PASS')):
            with self.subTest(gate=gate):
                rec = self.score(gate)
                self.assertEqual((rec['status'], rec['not_scoreable']['reason']), ('NOT_SCOREABLE', UNVERIFIED))
        rec = self.score((True, None, parity.M5_GOLDEN_PASS_PREFIX + 'PASS'), thr={'defined': True, 'value': 0.4, 'source': 'test'})
        self.assertEqual(rec['status'], 'NOT_SCOREABLE')

    def test_a_replay_closed_to_its_recorded_gate_abstains_as_recorded(self):
        pinned(self, entry())
        os.environ[parity.M5_SC_REPLAY_ENV] = parity.M5_SC_REPLAY_CLOSED
        gate = parity.honoured(entry(), bundle())
        self.assertEqual(gate, parity.golden_honoured(entry(), bundle()), 'the golden result as it was recorded')
        self.assertEqual(self.score(gate)['status'], 'NOT_SCOREABLE')

    def test_a_pin_check_that_cannot_run_is_a_refusal(self):
        pinned(self, entry())
        real = parity.m5_entry_sha256

        def boom(e):
            raise RuntimeError('synthetic failure')
        parity.m5_entry_sha256 = boom
        self.addCleanup(setattr, parity, 'm5_entry_sha256', real)
        self.assertIn('check failed: RuntimeError', self.refused())


@needs_model_release
class Gate(unittest.TestCase):
    """The installed artifacts and this host's parity record."""

    @needs_golden_parity
    def test_the_installed_record_is_the_pinned_one_and_an_altered_copy_is_not(self):
        specs, record = inventory.load(), parity.load_record()
        for sid in STREAMS:
            with self.subTest(sid):
                b = trust.Bundle(specs[sid])
                ok, reason, detail = parity.honoured(record.get(sid), b)
                self.assertTrue(parity.m5_golden_pass((ok, reason, detail)), detail)
                altered = edited(record[sid], ('negative_control', 'within_tolerance'), record[sid]['negative_control']['within_tolerance'] - 1)
                ok, reason, detail = parity.honoured(altered, b)
                self.assertEqual((ok, reason), (False, UNVERIFIED))
                self.assertIn('the parity entry is not the pinned one', detail)

    def test_the_scorer_is_wired_and_refuses_without_parity(self):
        specs, record = inventory.load(), parity.load_record()
        for sid in STREAMS:
            with self.subTest(sid):
                b = trust.Bundle(specs[sid])
                self.assertTrue(b.ok, '%s %s' % (b.reason, b.detail))
                self.assertEqual(b.scorer.detector.model.identity_sha256(), specs[sid].raw['fitted_model_identity'], 'the rebuilt model is the published one')
                self.assertFalse(specs[sid].threshold['defined'], 'M5 has no threshold: it could never say ANOMALOUS')
                ok, reason, detail = parity.honoured(record.get(sid), b)
                ctx = types.SimpleNamespace(bundles={sid: b}, parity={sid: (ok, reason, detail)})
                self.assertEqual([r for r, _ in runner.view_gates(ctx, sid)], [] if ok else [reason], 'the gate precedes any scoring')
                if not ok:
                    with self.assertRaises(common.TrustError) as cm:
                        b.scorer.score(object())
                    self.assertEqual(cm.exception.reason, reason)

    def test_a_hand_written_pass_in_the_parity_record_is_not_honoured(self):
        specs = inventory.load()
        b = trust.Bundle(specs['M5-D01'])
        hand = forged(artifact_sha256=b.artifact_sha256, files_sha256=b.hashes, fitted_model_identity=specs['M5-D01'].raw['fitted_model_identity'],
                      adapter_sources_sha256=parity.m5_adapter_closure())
        self.assertEqual(parity.golden_honoured(hand, b)[:2], (False, UNVERIFIED))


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

    @needs_model_release
    def test_our_scorer_reads_the_csv_once_and_refuses_bytes_that_are_not_the_hash_checked(self):
        """F4 for the features CSV. The refusal comes before any row is scored, so it needs no model runtime; it does need the
        model release, since the research source the scorer imports is custody-checked (trust.research_import_path) first."""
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


@needs_model_release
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

    def read(self, csv_sha=None):
        return parity.m5_reference(self.d, csv_sha or self.csv_sha)

    def test_an_export_that_matches_everything_is_read(self):
        files = self.export()
        rows, prov = self.read()
        self.assertEqual([r[3] for r in rows['M5-D01']], ['EARLY'] * 7 + ['SCORED'] * 2)
        self.assertEqual((prov['class'], prov['training_runtime'], prov['executor_source_closure_sha256']), (parity.M5_REFERENCE_CLASS, self.rt, self.closure))
        self.assertEqual(prov['export_sha256sums_sha256'], sha(files['SHA256SUMS']))

    def test_no_mismatch_is_excused(self):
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
        with replaced_after_first_open({os.path.join(self.d, 'M5-D01-REFERENCE-SCORES.jsonl'): other_rows,
                                        os.path.join(self.d, 'SHA256SUMS'): other_sums}):
            rows, prov = self.read()
        self.assertEqual(prov['export_sha256sums_sha256'], sha(files['SHA256SUMS']))
        self.assertEqual([r[4] for r in rows['M5-D01'] if r[3] == 'SCORED'], ['1/2', '1/2'], 'the rows are those of the bytes that were hashed')
        with open(os.path.join(self.d, 'M5-D01-REFERENCE-SCORES.jsonl'), 'rb') as f:
            self.assertEqual(f.read(), other_rows, 'the file really was replaced after its first read')


@needs_model_release
class Candidate(unittest.TestCase):
    """m5_candidate / run_m5 on the synthetic export: what the comparison and the negative control decide (ACCEPTANCE.md
    (a)4, (a)5 and (c)). The CSV hash and our scorer's rows are stubbed; nothing else is."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='m5cand-')
        self.addCleanup(shutil.rmtree, self.d)
        self.export = os.path.join(self.d, 'export')
        write_export(self.export)
        stub_csv_and_scorer(self)
        self.n = 0

    def run_m5(self, neg, shas=DROP):
        self.n += 1
        out = os.path.join(self.d, 'parity-%d.json' % self.n)
        with open(out, 'w') as f:
            json.dump({'schema': 'odys.models.golden-parity.v1', 'streams': {'M1': {'stream': 'M1', 'status': 'PASS'}}}, f)
        shas = {sid: '9' * 64 for sid in neg} if shas is DROP else shas
        rec = parity.run_m5(self.export, neg, FAKE_CSV, control_sha256=shas, out_path=out)
        written = common.read_json(out)
        self.assertEqual(written['streams'], dict({'M1': {'stream': 'M1', 'status': 'PASS'}}, **json.loads(json.dumps(rec['streams']))),
                         'the M5 entries are merged into the parity record beside the other streams')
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
                         'a control whose file hash is not recorded is no PASS')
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

    @lab(os.path.isfile(parity.M5_INVESTIGATION))     # the recorded M5 parity investigation (not in the model release)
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


if __name__ == '__main__':
    unittest.main(verbosity=1)
