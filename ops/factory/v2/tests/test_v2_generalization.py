"""G/H generalization acceptance tests (plan zippy-coalescing-canyon section G/H 1-10; operator correction 7). Offline only.

  flock ~/day9-ops/factory-v2/run/py-slot-N.lock nice -n 19 python3 -I -B -m unittest discover -s ops/factory/v2/tests \
      -p 'test_v2_generalization.py'

What runs where (each class names its G/H item):
  runs now (808e7a8: iface, connector E, executor B, evaluator F, fo_case / smoke)
    GH5   the independent evaluator, end to end through its CLI: Go <-> Python agreement on the committed quiescence-eval verdicts and the
          v4 cross-language handoff; a tampered driver verdict, a DRAFT contract and every sha mismatch come out INVALID; a few
          sealed V1 stages (read-only, skipped when the V1 roots are absent)
    GH7   the connector, end to end over HTTP with the mock Brain and a lifecycle run directory: grant scope, budgets, cooldowns,
          idempotency, TTL, OBSERVATION / REMEDIATION only
    GH8   class-S pins, PLANNER_MAY_NOT_WEAKEN, the V2 single-writer flock (held by another process), STOP and CLEANUP paths, the
          executor_config anchor gate, default-off bytes
    GH1p  fo_case's Q01 and queue-admission handlers never run with a V1 record as the governing input; the iface V1_RECORD_SHAS
          are refused as tolerances; v1_reference labels cannot change a disposition
    GH9 / GH10  the TestF101 records, the preserved historical FAIL log, recipe-r3 integrity and its static live-log rule
  implemented, skipped until the producer branch is integrated (skipUnless names the module and attribute)
    GH1 full, GH1b, GH2   A: acceptance.compile_from_records + tools/contract_cli.build_contract (fixture worlds: A's own synthetic
                          generators tests/test_v2_acceptance.World / tests/test_v2_contract_cli builders)
    GH3, GH4              C: families/registry adapters' requirements() + world_planner (+ A for the contract stage)
    GH6                   D: compound_spec.plan

ODYS_GH_FACTORY_ROOT=<a checkout>/ops/factory points the tests at another checkout's v2 package, READ-ONLY, so the skipped classes
can be exercised against a producer branch before it is integrated (the fixtures of this file are always read from this file's own
directory). Nothing here touches a cluster, docker, a seed ledger or a V1 root (V1 / release / approved files are only read).
"""
import contextlib
import copy
import fcntl
import hashlib
import importlib
import inspect
import io
import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.environ.get('ODYS_GH_FACTORY_ROOT') or os.path.dirname(os.path.dirname(HERE))   # the dir that holds the v2 package
V2 = os.path.join(FACTORY, 'v2')
REPO = os.path.dirname(os.path.dirname(FACTORY))
TESTS = os.path.join(V2, 'tests')
for _p in (os.path.join(V2, 'smoke'), FACTORY):
    if _p not in sys.path:
        sys.path.insert(0, _p)

from v2 import common, lifecycle, remediation, safety_policy as sp, spec as specmod, profile as profmod  # noqa: E402
from v2 import executor_config as xc  # noqa: E402
from v2.iface import contract as i4, evaluation as i6, fault as ifault, world as iw  # noqa: E402
from v2.evaluator import evaluate as E, gojson, q01, tolerances as T, v4 as EV4  # noqa: E402
from v2.iface import metrics as i10  # noqa: E402
from v2.connector import engine as eng, executor as ex, grant as gr, mock_brain, schemas, server as csrv  # noqa: E402
from v2.api import server as roapi  # noqa: E402
import f06_smoke as core  # noqa: E402
import adapters  # noqa: E402
import fo_case  # noqa: E402

GH_FX = os.path.join(HERE, 'fixtures', 'generalization')
EVAL_FX = os.path.join(V2, 'evaluator', 'tests', 'fixtures', 'synthetic')
EVAL_CLI = os.path.join(V2, 'evaluator', 'run_evaluator.py')
V2_STORE = os.path.expanduser('~/day9-ops/factory-v2')
LR_HOME = os.path.expanduser('~/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1')
LR_ROOTS = os.path.expanduser('~/day9-live-roots/LOCAL-RESEARCH-V1')
V1_RECORD_FILES = {'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b': os.path.join(LR_HOME, 'approved', 'C12', 'Q01-V2-TOLERANCES.json'),
                   '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5': os.path.join(LR_HOME, 'approved', 'C13', 'Q01-V3-TOLERANCES.json')}
C12_SHA, C13_SHA = (next(k for k, v in V1_RECORD_FILES.items() if os.path.basename(os.path.dirname(v)) == c)
                    for c in ('C12', 'C13'))
assert C12_SHA.startswith('ed5e') and C13_SHA.startswith('14e9')


# ------------------------------------------------------------------ helpers

def load(p):
    with open(p) as f:
        return json.load(f)


def dump(p, obj, mode=None):
    if os.path.exists(p):
        os.chmod(p, 0o600)
    with open(p, 'w') as f:
        f.write(json.dumps(obj, indent=1, sort_keys=True) + '\n')
    if mode is not None:
        os.chmod(p, mode)


def sha_file(p):
    with open(p, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def sha_bytes(b):
    return hashlib.sha256(b).hexdigest()


def mkd(p):
    os.makedirs(p, mode=0o700, exist_ok=True)
    os.chmod(p, 0o700)
    return p


def run_py(argv, **kw):
    """A child python3 -I -B (it inherits this process's niceness); returns (rc, stdout, stderr)."""
    p = subprocess.run([sys.executable, '-I', '-B'] + list(argv), capture_output=True, text=True, timeout=600, **kw)
    return p.returncode, p.stdout, p.stderr


def importable(modname, *attrs, path=None):
    """True when modname imports (from `path` when given) and carries every attr (dotted for nested); never raises."""
    try:
        if path and path not in sys.path:
            sys.path.insert(0, path)
        m = importlib.import_module(modname)
        for a in attrs:
            o = m
            for part in a.split('.'):
                o = getattr(o, part)
        return True
    except Exception:  # noqa: BLE001 - any import / attribute failure = not available
        return False


def why_missing(modname, *attrs):
    return '%s with %s is not on this tree (pending its merge)' % (modname, ', '.join(attrs) or 'its public API')


def ledger_kw(fn):
    """The attempt-ledger keyword of A's build_contract (a TEST root under a temp dir; never the production ledger)."""
    params = inspect.signature(fn).parameters
    d = tempfile.mkdtemp(prefix='gh-attempts-')
    if 'test_ledger_root' in params:
        return {'test_ledger_root': d}
    if 'ledger_root' in params:
        return {'ledger_root': d}
    return {}


class EvalCase(object):
    """A writable copy of one committed evaluator fixture case, driven through the evaluator CLI (run_evaluator.py)."""

    def __init__(self, name, tmp):
        self.dir = os.path.join(tmp, name)
        shutil.copytree(os.path.join(EVAL_FX, name), self.dir)
        self.contract = os.path.join(self.dir, 'contract.json')
        self.tolerances = os.path.join(self.dir, 'tolerances.json')
        self.stage = os.path.join(self.dir, 'stage')
        self.subject = os.path.join(self.dir, 'subject.json')
        self.identity = os.path.join(self.dir, 'identity.json')
        self.driver = os.path.join(self.dir, 'driver-verdict.json')
        self.measurement = os.path.join(self.dir, 'measurement')
        self.n = 0

    def cli(self, *extra, driver=True, tolerances=None):
        self.n += 1
        out = os.path.join(self.dir, 'RESULT-%d.json' % self.n)
        argv = [EVAL_CLI, 'contract', '--contract', self.contract, '--stage', self.stage, '--subject', self.subject,
                '--identity', self.identity, '--tolerances', tolerances or self.tolerances, '--measurement-stage', self.measurement,
                '--out', out] + list(extra)
        if driver and os.path.exists(self.driver):
            argv += ['--driver-verdict', self.driver]
        rc, so, se = run_py(argv)
        if not os.path.exists(out):
            raise AssertionError('evaluator CLI wrote no result (rc %d): %s' % (rc, se[-2000:]))
        return rc, load(out)

    def rewrite_contract(self, fn, restamp=True):
        c = {k: v for k, v in load(self.contract).items() if k not in ('content_sha256', 'scientific_sha256')}
        fn(c)
        if restamp:
            c['scientific_sha256'] = i4.scientific_sha256(c)
            c = common.stamp(c)
            idn = {k: v for k, v in load(self.identity).items() if k != 'content_sha256'}
            idn['contract_sha256'] = c['scientific_sha256']
            dump(self.identity, common.stamp(idn))
        dump(self.contract, c)

    def pin_tolerances(self, raw):
        """Replace the record bytes and re-pin the contract (and its freeze inputs) to them."""
        with open(self.tolerances, 'wb') as f:
            f.write(raw)
        s = sha_bytes(raw)
        self.rewrite_contract(lambda c: (c['acceptance']['tolerances'].__setitem__('sha256', s),
                                         c['lifecycle']['freeze']['inputs'].__setitem__('tolerances_sha256', s)))

    def synthetic_driver(self, edit=None):
        """SYNTHETIC (not Go): the independent verdict in the Go verdict's JSON form, optionally edited (a stale / tampered driver)."""
        v = self.independent()
        out = {k: v[k] for k in ('schema', 'contract', 'outcome', 'episode_id', 'actuator_id', 'tolerances_sha256')}
        out['checks'] = [dict({'id': c['id'], 'status': c['status']}, **({'detail': c['detail']} if c['detail'] else {}),
                              **({'values': c['values']} if c['values'] else {})) for c in v['checks']]
        out['reasons'] = v['reasons']
        if edit:
            edit(out)
        dump(self.driver, out)
        return v

    def run(self):
        """The contract path in-process (needed only where an internal measurement hook is patched; everything else uses cli())."""
        return E.evaluate_contract(self.contract, self.stage, load(self.subject), identity=load(self.identity),
                                   driver_verdict_path=self.driver, tolerances_path=self.tolerances, measurement_stage=self.measurement)

    def independent(self):
        sub = load(self.subject)
        sub['stage_dir'] = self.stage
        sub['gate_a_end'] = gojson.GoTime.parse(sub['gate_a_end'])
        with open(self.tolerances, 'rb') as f:
            raw = f.read()
        return q01.Evaluation(sub, T.parse(raw), sha_bytes(raw)).verdict()


def failed_preconditions(r):
    return {x.split(':')[0] for x in r['reasons']} & {'CONTRACT', 'MEASUREMENT_SEAL', 'TOLERANCES', 'SEAL', 'IDENTITY', 'LIFECYCLE',
                                                       'DRIVER', 'SERIALISATION'}


@contextlib.contextmanager
def departure_enabled(on):
    prev = EV4.set_gate_a_departure_enabled(bool(on))
    try:
        yield
    finally:
        EV4.set_gate_a_departure_enabled(prev)


def c_pre(verdict, contract):
    """The evaluator's pre-guard-rule verdicts [(check id, PASS | FAIL | MISSING)]: the input of iface contract.guard_precedence."""
    out = []
    for c in verdict['checks']:
        s = c['status']
        if s == 'MISSING' and c['detail'].startswith('GUARD_DEPARTURE'):
            s = 'FAIL'                                    # the raw verdict before the rule (a measured departure or a downgraded FAIL)
        out.append((c['id'], s))
    return out


CONTRACT_ROW_PREFIXES = ('Q01-EFFECT:', 'Q01-FAMILY-RECOVERY:', 'Q01-STATIONARITY:', 'Q01-GUARD:')
INTEGRITY_ROW_KIND = {'Q01-TOL': 'binding', 'Q01-ID': 'identity', 'Q01-FREEZE': 'freeze', 'Q01-TELEMETRY': 'telemetry',
                      'Q01-WINDOWS': 'window', 'Q01-RECOVERY-WINDOW': 'window', 'Q01-GATE-A-GAP': 'window',
                      'Q01-CAPTURE': 'lifecycle', 'Q01-APPLY': 'lifecycle', 'Q01-REMOVE': 'lifecycle', 'Q01-DISPOSITION': 'lifecycle'}


def iface_rows(pre, contract):
    """(iface 1.10 contract_rows, {evaluator row id: iface row id}) from the evaluator's pre-rule verdicts: every evaluator row that
    judges a contract check (Q01-EFFECT / FAMILY-RECOVERY / STATIONARITY / GUARD:<contract id>) as that contract check, with the
    contract's own role; the evaluator's integrity / precondition rows with their I4 1.10 INTEGRITY_KINDS kind."""
    ids = {k['id'] for k in contract['acceptance']['checks']}
    verdicts, integrity, idmap = {}, {}, {}
    for eid, st in pre:
        if eid.startswith(CONTRACT_ROW_PREFIXES) and eid.split(':', 1)[1] in ids:
            verdicts[eid.split(':', 1)[1]] = st
            idmap[eid] = eid.split(':', 1)[1]
        elif eid in INTEGRITY_ROW_KIND:
            integrity[eid] = (INTEGRITY_ROW_KIND[eid], st)
            idmap[eid] = eid
    return i4.contract_rows(contract, verdicts, integrity), idmap


def valid_i6(t, r):
    t.assertEqual(i6.validate(r), [])
    t.assertTrue(common.verify_stamp(r))


# ================================================================== G/H 5: the independent evaluator

class GH5Evaluator(unittest.TestCase):
    """G/H 5: the evaluator consumes the frozen contract (never the driver's word), refuses DRAFT contracts and sha mismatches, and
    agrees with the Go driver on the committed fixtures (the Go verdicts are release 938618dea665 quiescence-eval output; fixtures README)."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='gh5-')

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_go_driver_agreement_through_the_cli_consumes_the_contract(self):
        for name, rc_want, disp in (('pass', 0, E.TRAINABLE), ('reject', 1, E.REJECT), ('inconclusive', 2, E.INCONCLUSIVE)):
            with self.subTest(case=name):
                c = EvalCase(name, self.tmp)
                contract = load(c.contract)
                rc, r = c.cli()
                valid_i6(self, r)
                self.assertEqual((rc, r['disposition']), (rc_want, disp), r['reasons'])
                self.assertEqual([x['id'] for x in r['checks'] if not x['agree']], [])
                self.assertFalse(failed_preconditions(r), r['reasons'])
                self.assertEqual(r['contract_sha256'], i4.scientific_sha256(contract))
                self.assertEqual(r['tolerances_sha256'], contract['acceptance']['tolerances']['sha256'])
                self.assertEqual(r['tolerances_sha256'], sha_file(c.tolerances))
                self.assertEqual(r['driver']['verdict_sha256'], sha_file(c.driver))
                self.assertEqual(contract['evaluation'], {'evaluator_id': E.EVALUATOR_ID, 'version': E.EVALUATOR_VERSION})
                # the contract's own acceptance criteria are applied to both sides (consumes the frozen contract)
                ids = {x['id'] for x in r['checks']}
                for k in contract['acceptance']['checks']:
                    self.assertIn('CONTRACT:%s' % k['id'], ids)

    def test_go_python_v4_crosslang_handoff_is_current(self):
        """The Go side (arena/cmd/quiescence-eval zz_crosslang_test.go, not rebuilt here) compares quiescence-eval -contract on every v4-* fixture
        with independent-checks.json; that file must be exactly what the independent evaluator computes now."""
        go = os.path.join(REPO, 'arena', 'cmd', 'quiescence-eval', 'zz_crosslang_test.go')
        with open(go) as f:
            src = f.read()
        self.assertIn('"../../../ops/factory/v2/evaluator/tests/fixtures/synthetic"', src)
        self.assertIn('"independent-checks.json"', src)
        self.assertIn('"-contract"', src)
        self.assertIn('q01.SetGateADepartureEnabled(true)', src)
        self.assertFalse(EV4.GATE_A_DEPARTURE_ENABLED)          # production default: the guard computation stays fail-closed
        cases = sorted(n for n in os.listdir(EVAL_FX) if n.startswith('v4-'))
        self.assertGreaterEqual(len(cases), 3)
        for name in cases:
            with self.subTest(case=name):
                c = EvalCase(name, self.tmp)
                with departure_enabled(name.startswith('v4-gate-')):   # = zz_crosslang_test.go SetGateADepartureEnabled
                    got = [{'id': x['id'], 'status': x['status'], 'values': x['values']} for x in c.independent()['checks']]
                want = load(os.path.join(c.dir, 'independent-checks.json'))
                self.assertEqual([(x['id'], x['status']) for x in want], [(x['id'], x['status']) for x in got])
                for w, g in zip(want, got):
                    self.assertEqual(sorted(w['values']), sorted(g['values']), w['id'])
                    for k in w['values']:
                        self.assertAlmostEqual(w['values'][k], g['values'][k], delta=1e-9 * max(1.0, abs(w['values'][k])))

    def test_tampered_driver_verdict_is_invalid(self):
        def claim_pass(v):
            v['outcome'], v['reasons'] = 'PASS', []
            for x in v['checks']:
                x['status'] = 'PASS'
                x.pop('detail', None)

        def nudge_value(v):
            x = next(y for y in v['checks'] if y['id'] == 'Q01-EFFECT')
            k = sorted(x['values'])[0]
            x['values'][k] = x['values'][k] * 1.01 + 1e-6

        def other_record(v):
            v['tolerances_sha256'] = 'f' * 64

        for name, fn in (('reject', claim_pass), ('pass', nudge_value), ('pass', other_record)):
            with self.subTest(case=name, tamper=fn.__name__):
                c = EvalCase(name, os.path.join(self.tmp, fn.__name__))
                v = load(c.driver)
                fn(v)
                dump(c.driver, v)
                rc, r = c.cli()
                valid_i6(self, r)
                self.assertEqual((rc, r['disposition']), (3, E.INVALID), r['reasons'])
                self.assertTrue(any(x.startswith('DRIVER_DISAGREEMENT') for x in r['reasons']), r['reasons'])

    def test_draft_contract_refused(self):
        c = EvalCase('pass', self.tmp)

        def draft(x):
            x['status'] = 'DRAFT'
            x['policy_adoption'] = {k: v for k, v in x['policy_adoption'].items() if k in ('policy_sha256', 'proposal')}
            x['policy_adoption']['status'] = 'PROPOSED'
        c.rewrite_contract(draft)
        rc, r = c.cli()
        valid_i6(self, r)
        self.assertEqual((rc, r['disposition']), (3, E.INVALID))
        self.assertIn('CONTRACT', failed_preconditions(r))
        self.assertTrue(any('CONTRACT_STATUS' in x for x in r['reasons']), r['reasons'])
        self.assertEqual(r['checks'], [])   # no verdict is issued on a DRAFT

    def test_every_sha_mismatch_refused(self):
        def edit_without_restamp(c):
            c.rewrite_contract(lambda x: x.__setitem__('adoption', 'edited after the freeze'), restamp=False)

        def wrong_pin(c):
            c.rewrite_contract(lambda x: x['acceptance']['tolerances'].__setitem__('sha256', 'e' * 64))

        def record_bytes_changed(c):
            t = load(c.tolerances)                     # the same content in other bytes: the pin is over bytes
            with open(c.tolerances, 'w') as f:
                f.write(json.dumps(t, indent=2, sort_keys=True))

        def seal_pin(c):
            idn = {k: v for k, v in load(c.identity).items() if k != 'content_sha256'}
            idn['stage_seals'] = {'episode': '1' * 64}
            dump(c.identity, common.stamp(idn))

        def identity_contract(c):
            idn = {k: v for k, v in load(c.identity).items() if k != 'content_sha256'}
            idn['contract_sha256'] = '2' * 64
            dump(c.identity, common.stamp(idn))

        def measurement_seal(c):
            p = os.path.join(c.measurement, 'SHA256SUMS')
            os.chmod(p, 0o600)
            with open(p, 'a') as f:
                f.write('\n')

        for fn, pre in ((edit_without_restamp, 'CONTRACT'), (wrong_pin, 'TOLERANCES'), (record_bytes_changed, 'TOLERANCES'),
                        (seal_pin, 'SEAL'), (identity_contract, 'IDENTITY'), (measurement_seal, 'MEASUREMENT_SEAL')):
            with self.subTest(mismatch=fn.__name__):
                c = EvalCase('pass', os.path.join(self.tmp, fn.__name__))
                fn(c)
                rc, r = c.cli()
                valid_i6(self, r)
                self.assertEqual((rc, r['disposition']), (3, E.INVALID), r['reasons'])
                self.assertIn(pre, failed_preconditions(r), r['reasons'])
                self.assertEqual(r['checks'], [])

    def guard_ids(self, contract):
        return {'Q01-GUARD:%s' % k['id'] for k in contract['acceptance']['checks'] if k.get('guard')}

    def test_iface_19_unmeasured_guard_never_masks_a_recovery_fail(self):
        """D-STAT-5: an UNMEASURED guard (gate_a_departure fail-closed MISSING) is never a departure: the recovery FAIL stands and the
        disposition is REJECT, exactly the iface 1.9 reference contract.guard_disposition."""
        c = EvalCase('v4-gate-departure-recovery', self.tmp)
        con = load(c.contract)
        self.assertFalse(EV4.GATE_A_DEPARTURE_ENABLED)
        v = c.synthetic_driver()
        rc, r = c.cli()                                  # the CLI runs the production (fail-closed) guard computation
        valid_i6(self, r)
        by = {x['id']: x for x in v['checks']}
        self.assertEqual(by['Q01-FAMILY-RECOVERY:f02_p95_ratio']['status'], 'FAIL')
        self.assertTrue(all(by[g]['status'] == 'MISSING' and not by[g]['detail'].startswith('GUARD_DEPARTURE') for g in self.guard_ids(con)))
        rows, _ = iface_rows(c_pre(v, con), con)
        self.assertIn('f02_p95_ratio', {r['id'] for r in rows if r['verdict'] == 'FAIL' and r['role'] == 'recovery'})
        self.assertEqual(i4.guard_disposition(rows), 'REJECT')                 # the iface 1.10 reference
        self.assertEqual((rc, r['disposition']), (1, E.REJECT), r['reasons'])

    def test_iface_19_measured_departure_downgrades_scientific_fails_only(self):
        """D-STAT-5 / 5a: a MEASURED pre-injection departure turns every scientific FAIL (recovery included) into MISSING
        GUARD_DEPARTURE (INCONCLUSIVE, iface guard_precedence); an integrity FAIL (Q01-FREEZE, the record frozen after the
        application) is never downgraded; a driver still applying the superseded 1.8 L-1 rule is caught (INVALID)."""
        # the departure is MEASURED by the evaluator's own (review-gated, default-off) two_sample_departure on the committed
        # gate_a_departure golden stage, switched on exactly as the Go cross-language test does; nothing is patched
        with departure_enabled(True):
            c = EvalCase('v4-gate-departure-recovery', os.path.join(self.tmp, 'dep'))
            con = load(c.contract)
            v = c.synthetic_driver()
            r = c.run()
            by = {x['id']: x for x in v['checks']}
            pre = dict(c_pre(v, con))
            self.assertEqual(pre['Q01-FAMILY-RECOVERY:f02_p95_ratio'], 'FAIL')                     # raw verdict before the rule
            row = by['Q01-FAMILY-RECOVERY:f02_p95_ratio']
            self.assertEqual(row['status'], 'MISSING')
            self.assertTrue(row['detail'].startswith(i4.GUARD_DEPARTURE), row['detail'])
            self.assertEqual(v['outcome'], 'INCONCLUSIVE')
            rows, idmap = iface_rows(list(pre.items()), con)
            self.assertTrue(any(r['guard'] and r['verdict'] == 'FAIL' for r in rows))           # a measured departure
            ref = i4.guard_precedence(rows)
            compared = 0
            for eid, rid in idmap.items():
                self.assertEqual(by[eid]['status'], ref[rid][0], eid)                             # = the iface 1.10 reference
                compared += 1
            self.assertGreaterEqual(compared, 3)
            self.assertEqual(i4.guard_disposition(rows), 'INCONCLUSIVE')
            valid_i6(self, r)
            self.assertEqual(r['disposition'], E.INCONCLUSIVE, r['reasons'])
            # a stale 1.8 (L-1) driver: the recovery FAIL kept, outcome REJECT -> disagreement, never a verdict
            c2 = EvalCase('v4-gate-departure-recovery', os.path.join(self.tmp, 'stale'))

            def l1(d):
                x = next(y for y in d['checks'] if y['id'] == 'Q01-FAMILY-RECOVERY:f02_p95_ratio')
                x['status'], x['detail'] = 'FAIL', x['detail'].split(': ', 1)[1]
                d['outcome'] = 'REJECT'
            c2.synthetic_driver(l1)
            r2 = c2.run()
            self.assertEqual(r2['disposition'], E.INVALID)
            self.assertTrue(any(x.startswith('DRIVER_DISAGREEMENT') for x in r2['reasons']), r2['reasons'])
            # D-STAT-5a: the record frozen after the application: Q01-FREEZE FAILs and is NOT downgraded by the departure
            c3 = EvalCase('v4-gate-departure-recovery', os.path.join(self.tmp, 'freeze'))
            t = {k: x for k, x in load(c3.tolerances).items() if k != 'content_sha256'}
            t['derivation']['frozen_at'] = '2027-01-15T08:20:00Z'
            with open(c3.tolerances, 'w') as f:
                f.write(json.dumps(common.stamp(t), indent=1, sort_keys=True) + '\n')
            with open(c3.tolerances, 'rb') as f:
                c3.pin_tolerances(f.read())
            v3 = c3.synthetic_driver()
            b3 = {x['id']: x for x in v3['checks']}
            self.assertEqual(b3['Q01-FREEZE']['status'], 'FAIL', b3['Q01-FREEZE'])
            self.assertFalse(b3['Q01-FREEZE']['detail'].startswith(i4.GUARD_DEPARTURE))
            self.assertEqual(b3['Q01-FAMILY-RECOVERY:f02_p95_ratio']['status'], 'MISSING')
            self.assertEqual(v3['outcome'], 'REJECT')
            rows3, _ = iface_rows(c_pre(v3, load(c3.contract)), load(c3.contract))
            self.assertEqual(i4.guard_disposition(rows3), 'INVALID')                # 1.10: departure + FREEZE FAIL is INVALID
            r3 = c3.run()
            self.assertEqual(r3['disposition'], E.INVALID, r3['reasons'])           # and the evaluator's contract path agrees

    def test_iface_18_directional_effective_counts(self):
        """I10 1.8 (D-1 / D-2): every binomial statistic the evaluator reports uses the directional, exact-at-multiples effective
        counts of the iface reference metrics.effective_counts at the contract's pinned inflation, through the CLI's I6 rows."""
        seen = 0
        for name in ('v4-binomial', 'v4-errors'):
            with self.subTest(case=name):
                c = EvalCase(name, self.tmp)
                con = load(c.contract)
                infl = {k['id']: k['n_effective_rule']['inflation'] for k in con['acceptance']['checks']}
                v = c.synthetic_driver()
                rc, r = c.cli()
                self.assertEqual((rc, r['disposition']), (0, E.TRAINABLE), r['reasons'])
                rows = {x['id']: x['independent_value'] for x in r['checks']}
                for x in v['checks']:
                    val, cid = x['values'], x['id'].split(':', 1)[-1]
                    f = infl.get(cid)
                    if 'k_eff' in val and 'k_baseline' in val:                      # binomial_upper
                        ref = i10.effective_counts('binomial_upper', f, k_w=val['k'], n_w=val['n'], k_b=val['k_baseline'], n_b=val['n_baseline'])
                        got = {'k_w': val['k_eff'], 'n_w': val['n_eff'], 'k_b': val['k_baseline_eff'], 'n_b': val['n_baseline_eff']}
                        self.assertEqual(got, ref, x['id'])
                        self.assertEqual(rows['%s#k_baseline_eff' % x['id']], ref['k_b'])
                        seen += 1
                    elif 'k_eff_floor' in val:                                         # binomial_two_sided
                        ref = i10.effective_counts('binomial_two_sided', f, k_w=val['k'], n_w=val['n'])
                        self.assertEqual(sorted({val['k_eff_floor'], val['k_eff_ceil']}), ref['k_w'], x['id'])
                        self.assertEqual(val['n_eff'], ref['n_w'], x['id'])
                        seen += 1
                    elif 'k_eff' in val and 'p0' in val:                               # binomial_band: feasibility count floored
                        self.assertEqual(val['n_eff'], i10.effective_counts('binomial_band', f, n_w=val['n'])['n_w'], x['id'])
                        seen += 1
        self.assertGreaterEqual(seen, 4)
        # directional, not floor-both: the baseline count of a binomial_upper is rounded UP (36 / 1.4 -> 26, floor would give 25)
        self.assertEqual(i10.effective_counts('binomial_upper', 1.4, k_w=84, n_w=210, k_b=36, n_b=360),
                         {'k_w': 60, 'n_w': 150, 'k_b': 26, 'n_b': 257})
        self.assertEqual(i10.eff_floor(33, 1.1), 30)                                   # exact at multiples (IEEE floor gives 29)

    @unittest.skipUnless(os.path.isdir(LR_ROOTS) and os.path.isdir(LR_HOME), 'sealed V1 roots or approved V1 records absent')
    def test_sealed_v1_stages_agree(self):
        """Three sealed V1 slots of the evaluator's default agreement subset (bounded, read-only reads), through the CLI."""
        man = load(os.path.join(V2, 'evaluator', 'tests', 'fixtures', 'v1-stages.json'))
        want = man['default_subset']
        stages = [s for s in man['stages'] if '%s/%d' % (s['case'], s['seq']) in want]
        picked = [s for s in stages if s['expected'] == 'AGREE'][:2] + [s for s in stages if s['expected'] != 'AGREE'][:1]
        self.assertGreaterEqual(len(picked), 2)
        disp = {'PASS': E.TRAINABLE, 'REJECT': E.REJECT, 'INCONCLUSIVE': E.INCONCLUSIVE}
        for s in picked:
            with self.subTest(stage='%s/%d' % (s['case'], s['seq'])):
                out = os.path.join(self.tmp, '%s-%d.json' % (s['case'], s['seq']))
                rc, _, se = run_py([EVAL_CLI, 'v1-slot', '--root', os.path.join(LR_ROOTS, s['case']), '--seq', str(s['seq']), '--out', out])
                r = load(out)
                valid_i6(self, r)
                if s['expected'] == 'AGREE':
                    self.assertEqual(r['disposition'], disp[s['recorded_outcome']], r['reasons'])
                    self.assertEqual([x['id'] for x in r['checks'] if not x['agree']], [])
                else:
                    self.assertEqual(r['disposition'], E.INVALID)   # an exception the evaluator does not re-implement: never TRAINABLE


# ================================================================== G/H 7: the connector

def free_port():
    s = socket.socket()
    s.bind(('127.0.0.1', 0))
    p = s.getsockname()[1]
    s.close()
    return p


def wl(replicas=1):
    return {'replicas': replicas, 'ready_replicas': replicas, 'rollout_in_progress': False, 'pod_requests': {'cpu': 0.1, 'memory': 128 << 20}}


class ConnectorWorld(object):
    """One experiment world wired end to end: the FROZEN evaluator fixture contract (real I4), its I9 identity, an adopted I8 grant
    bound to that contract, a lifecycle run directory (hash-chained EVENTS.jsonl read by RunDirExperimentView, as in production),
    the connector engine behind its HTTP server, the read-only API and the mock Brain. Only the executor (FakeExecutor) and the
    cluster view (FakeClusterView) are fakes."""

    XID = 'x-gh-0001'

    def __init__(self, mode='AUTO_RECOVER', budget=None, cooldown_s=300, ttl_s=3600, phase='OBSERVATION', auto_remediation=False):
        self.d = tempfile.mkdtemp(prefix='gh7-')
        os.chmod(self.d, 0o700)
        self.contract = os.path.join(self.d, 'EXPERIMENT-CONTRACT.json')
        shutil.copyfile(os.path.join(EVAL_FX, 'pass', 'contract.json'), self.contract)
        os.chmod(self.contract, 0o644)
        self.contract_sha = load(self.contract)['scientific_sha256']
        self.identity = load(os.path.join(EVAL_FX, 'pass', 'identity.json'))
        assert self.identity['contract_sha256'] == self.contract_sha
        self.episode = self.identity['episode_id']
        self.ns = 'arena-' + self.episode
        self.profile = iw.example_profile()
        self.services = [{'kind': s['kind'], 'name': s['name']} for s in self.profile['services']]
        self.targets = [s['name'] for s in self.profile['services'] if s['role'] != 'front_door']
        # the mock Brain stamps issued_at with the wall clock, so the grant is issued just before NOW, when the world is built (never
        # at module import: in a full discover the import precedes this test by over an hour and the 3600 s grant had expired)
        self.t0 = int(time.time()) - 60
        self.clock = [self.t0 + 10]
        # lifecycle run directory
        self.runs = mkd(os.path.join(self.d, 'runs'))
        rd = mkd(os.path.join(self.runs, self.XID))
        self.events = os.path.join(rd, 'EVENTS.jsonl')
        self.log = lifecycle.EventLog(self.events)
        self.log.append('RUN_START', spec_sha256='5' * 64, factory_auto_remediation=bool(auto_remediation))
        os.chmod(self.events, 0o644)
        for p in lifecycle.PHASES[:lifecycle.PHASES.index(phase) + 1]:
            self.log.append('PHASE_ENTER', phase=p)
        dump(os.path.join(rd, 'EVIDENCE-IDENTITY.json'), self.identity, 0o644)
        dump(os.path.join(rd, 'WORLD-PROFILE.json'), self.profile, 0o644)
        # the adopted grant
        self.grants = mkd(os.path.join(self.d, 'grants'))
        self.pins = []
        deleg = os.path.join(self.d, 'DELEGATION.md')
        with open(deleg, 'w') as f:
            f.write('operator delegation (G/H 7 test): adopt experiment remediation grants\n')
        os.chmod(deleg, 0o644)
        g = gr.build_grant('g-gh7', self.XID, self.episode, {'kind': 'deployment', 'name': self.targets[0]}, self.services,
                           ['rollback', 'restart'], self.contract_sha, self.t0, ttl_s,
                           budget=budget or {'max_actions': 3, 'per_workload_max': 2}, cooldown_s=cooldown_s)
        pol = {'principals': ['odys-brain'], 'catalogue': {'version': gr.CATALOGUE_VERSION, 'sha256': gr.catalogue_v2()['sha256']},
               'blast_radius': {'max_pods_affected': 4}, 'max_request_ttl_s': 600, 'executor_timeout_s': 30, 'approval_required': [],
               'workload_cover': 'episode_superset', 'min_cover_workloads': len(self.services), 'contract_path': self.contract}
        draft = gr.draft(deleg, {'ref': 'OP-GH7', 'text': 'I delegate experiment grant adoption (test).'}, g, pol)
        review = os.path.join(self.d, 'REVIEW-GRANT.md')
        with open(review, 'w') as f:
            f.write('VERDICT: NO BLOCKER\nreviewed grant draft %s\n' % draft['content_sha256'])
        os.chmod(review, 0o644)
        self.grant_path = gr.adopt(draft, review, self.grants)
        self.pins.append(g['content_sha256'])
        self.grant = g
        self.ledger = mkd(os.path.join(self.d, 'episode-ledger'))
        self.cfg = os.path.join(self.d, 'connector.json')
        self.write_cfg(mode)
        self.cluster = ex.FakeClusterView({self.ns: {'exists': True, 'labels': {'arena.aiops/owned': 'true'}, 'deleting': False},
                                           'arena-ep-00000000000000000fff': {'exists': True, 'labels': {}, 'deleting': False}},
                                          dict({'%s/deployment/%s' % (self.ns, s['name']): wl() for s in self.services},
                                               **{'arena-ep-00000000000000000fff/deployment/%s' % self.targets[0]: wl(),
                                                  '%s/deployment/not-a-granted-workload' % self.ns: wl()}))
        self.fake = ex.FakeExecutor(os.path.join(self.d, 'state', 'escalations'), clock=lambda: self.clock[0])
        self.engine = self.new_engine()
        self.tok, self.rotok = 'c' * 40, 'r' * 40
        self.port = free_port()
        self.srv = csrv.make_server(self.engine, '127.0.0.1', self.port, self.tok, readonly_token=self.rotok)
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.store = mkd(os.path.join(self.d, 'public'))
        x = os.path.join(self.store, 'experiments', self.XID)
        os.makedirs(os.path.join(x, 'telemetry'))
        ts = lambda i: time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(self.t0 + i))  # noqa: E731
        dump(os.path.join(x, 'PUBLIC.json'), {'id': self.XID, 'lifecycle_state': 'RUNNING', 'factory_auto_remediation': False,
                                              'window': {'start': ts(0), 'end': ts(1020), 'length_s': 1020}})
        dump(os.path.join(x, 'telemetry', 'OBSERVABLE.json'), {'series': [], 'symptoms': [{'signal': 'latency_p95', 'first_seen': ts(3),
                                                                                         'last_seen': ts(9)}]})
        self.roport = free_port()
        self.ro = roapi.make_server(self.store, '127.0.0.1', self.roport, self.rotok, mode=False)
        threading.Thread(target=self.ro.serve_forever, daemon=True).start()
        self.base = 'http://127.0.0.1:%d' % self.port
        self.brain = mock_brain.MockBrain('http://127.0.0.1:%d' % self.roport, self.rotok, self.base, self.tok, 'odys-brain')

    def new_engine(self):
        c = eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=os.path.join(self.d, 'v2store'),
                          lock_holders=lambda p: [])
        return eng.Engine(os.path.join(self.d, 'state'), self.cfg, cluster=self.cluster, executor_factory=lambda cfg, dd: self.fake,
                          measure=lambda req, plan, xr: None, conflicts=c, clock=lambda: self.clock[0], experiments=None)

    def write_cfg(self, mode):
        dump(self.cfg, {'schema': eng.CONFIG_SCHEMA, 'mode': mode, 'principal': 'odys-brain', 'grants_dir': self.grants,
                        'grant_sha256s': list(self.pins), 'episode_ledger_dir': self.ledger, 'experiment_runs_dir': self.runs,
                        'executor': {'enabled': True, 'kind': 'kubectl', 'context': 'kind-test'}}, 0o600)

    def close(self):
        for s in (self.srv, self.ro):
            s.shutdown()
            s.server_close()
        self.engine.close()
        shutil.rmtree(self.d, ignore_errors=True)

    def enter(self, phase):
        self.log.append('PHASE_ENTER', phase=phase)

    def request(self, n, target=None, ns=None, action='rollback', params=None, mode='AUTO_RECOVER', ttl_s=300, xid=None):
        t = '%s/deployment/%s' % (ns or self.ns, target or self.targets[0])
        r = self.brain.request(xid or self.XID, 'latency_p95', t, action, params, mode, ttl_s=ttl_s, n=n)
        r['issued_at'] = schemas.iso(self.clock[0])
        return r

    def post(self, req):
        st, resp = mock_brain.call(self.base, self.tok, '/api/v1/connector/requests', req)
        st2, back = mock_brain.call(self.base, self.tok, '/api/v1/connector/requests/%s' % req['decision_id'])
        return resp, (back if st2 == 200 else None)

    def audit(self):
        with open(os.path.join(self.d, 'state', 'AUDIT.jsonl')) as f:
            return [json.loads(x) for x in f]

    def audit_failed(self, did):
        e = [x for x in self.audit() if x['kind'] == 'CHECKS' and x['decision_id'] == did]
        return [c['check'] for c in e[-1]['checks'] if not c['ok']] if e else []


def codes(r):
    return [x['code'] for x in r.get('reasons') or []]


def executed(r):
    return r.get('final_outcome') == 'PENDING_MEASUREMENT'


class GH7Connector(unittest.TestCase):
    """G/H 7: grant-scoped execution only; budgets, cooldowns, idempotency, TTL; lifecycle limited to OBSERVATION / REMEDIATION;
    mock-Brain end to end. One end-to-end scenario per property, over HTTP, through the connector's public API."""

    def world(self, **kw):
        w = ConnectorWorld(**kw)
        self.addCleanup(w.close)
        return w

    def assertNoLeak(self, w, *responses):
        t = json.dumps(responses, sort_keys=True)
        for leak in (str(self.identity_seed()), 'OBSERVATION', 'BASELINE', w.contract, w.d):
            self.assertNotIn(leak, t)

    @staticmethod
    def identity_seed():
        return load(os.path.join(EVAL_FX, 'pass', 'identity.json'))['seed']

    def test_grant_scoped_execution_only(self):
        w = self.world()
        a, b = w.targets[0], w.targets[1]
        refusals = []
        r, _ = w.post(w.request(2, 'not-a-granted-workload'))
        refusals.append((r, 'ACTION_ALLOWED'))
        r, _ = w.post(w.request(3, b, action='scale', params={'replicas': 2}))
        refusals.append((r, 'ACTION_ALLOWED'))
        r, _ = w.post(w.request(4, a, ns='arena-ep-00000000000000000fff'))          # another episode's world: no grant names it
        refusals.append((r, 'NOT_AN_EXPERIMENT_NAMESPACE'))
        r, _ = w.post(w.request(5, b, xid='x-gh-other'))
        refusals.append((r, 'NOT_AN_EXPERIMENT_NAMESPACE'))
        for r, code in refusals:
            self.assertIn(r['status'], ('REJECTED', 'BLOCKED'), r)
            self.assertIn(code, codes(r))
        self.assertEqual(w.fake.ops, [])
        r1, back = w.post(w.request(1, a))                    # the granted workload, verb, namespace and state: executes
        self.assertTrue(executed(r1), r1)
        self.assertEqual(back, r1)
        self.assertEqual(r1['grant']['grant_sha256'], w.grant['content_sha256'])
        self.assertEqual(w.fake.ops, [{'op': 'rollout_undo', 'name': a, 'namespace': w.ns, 'to_revision': None}])
        # the frozen contract the grant pins is edited: nothing binds (the Brain sees one masked NOT_PERMITTED)
        os.chmod(w.contract, 0o600)
        c = load(w.contract)
        c['acceptance']['checks'][0]['criterion']['value'] = 0.01
        dump(w.contract, c, 0o644)
        w.clock[0] += 301
        r6, _ = w.post(w.request(6, b))
        self.assertFalse(executed(r6))
        self.assertEqual(codes(r6)[0], 'NOT_PERMITTED')
        self.assertIn('GRANT_CONTRACT_SHA', w.audit_failed(r6['decision_id']))
        # an unpinned (or tampered) grant binds nothing either
        os.chmod(w.grant_path, 0o644)
        r7, _ = w.post(w.request(7, b))
        self.assertIn('NOT_AN_EXPERIMENT_NAMESPACE', codes(r7))
        self.assertEqual(len(w.fake.ops), 1)
        self.assertNoLeak(w, r1, r6, r7, *[x for x, _ in refusals])

    def test_in_episode_auto_remediation_makes_the_connector_shadow_only(self):
        w = self.world(auto_remediation=True)
        r, _ = w.post(w.request(1))
        self.assertFalse(executed(r), r)
        self.assertEqual(w.fake.ops, [])

    def test_budget_and_cooldown(self):
        w = self.world(budget={'max_actions': 2, 'per_workload_max': 1}, cooldown_s=300)
        a, b = w.targets[0], w.targets[1]
        r1, _ = w.post(w.request(1, a))
        self.assertTrue(executed(r1), r1)
        r2, _ = w.post(w.request(2, b))                       # inside the cooldown
        self.assertEqual((r2['status'], codes(r2)), ('BLOCKED', ['COOLDOWN']))
        w.clock[0] += 301
        r3, _ = w.post(w.request(3, a))                       # per-workload budget spent
        self.assertEqual(codes(r3), ['BUDGET_WORKLOAD'])
        r4, _ = w.post(w.request(4, b))
        self.assertTrue(executed(r4), r4)
        w.clock[0] += 301
        r5, _ = w.post(w.request(5, w.targets[0]))
        self.assertTrue(set(codes(r5)) & {'BUDGET_EPISODE', 'BUDGET_WORKLOAD'}, r5)
        self.assertEqual([o['name'] for o in w.fake.ops], [a, b])
        # budgets are per episode: a restarted engine reads them back (never reset by a restart)
        w.engine.close()
        w.engine = w.new_engine()
        w.clock[0] += 301
        self.assertFalse(executed(w.engine.handle(w.request(6, b), 'odys-brain')))
        self.assertEqual(len(w.fake.ops), 2)

    def test_idempotency(self):
        w = self.world()
        req = w.request(1)
        r1, back = w.post(req)
        self.assertTrue(executed(r1), r1)
        r1b, _ = w.post(req)                                  # the same request again: the same answer, no second execution
        self.assertEqual(r1b, r1)
        self.assertEqual(back, r1)
        r2, _ = w.post(dict(req, ttl_s=301))                  # the same idempotency key with another body
        self.assertEqual(codes(r2), ['IDEMPOTENCY_KEY_REUSED'])
        r3, _ = w.post(dict(req, idempotency_key='idem-other'))
        self.assertEqual(codes(r3), ['DECISION_ID_REUSED'])
        h1 = w.engine.handle(req, 'odys-brain')               # the engine-level replay (internal form)
        w.engine.close()                                       # a restarted engine dedupes from its durable state
        w.engine = w.new_engine()
        self.assertEqual(w.engine.handle(req, 'odys-brain'), h1)
        self.assertEqual(h1['decision_id'], r1['decision_id'])
        self.assertEqual(len(w.fake.ops), 1)

    def test_ttl(self):
        w = self.world(ttl_s=900)
        w.clock[0] = w.t0 - 100                               # before issued_at
        r1, _ = w.post(w.request(1))
        w.clock[0] = w.t0 + 900                               # at expires_at
        r2, _ = w.post(w.request(2))
        w.clock[0] = w.t0 + 800                               # the request would outlive the grant
        r3, _ = w.post(w.request(3, ttl_s=300))
        w.clock[0] = w.t0 + 100
        r4, _ = w.post(w.request(4, ttl_s=900))               # beyond the policy's max_request_ttl_s
        for r in (r1, r2, r3, r4):
            self.assertFalse(executed(r), r)
            self.assertTrue(set(codes(r)) & {'GRANT_UNEXPIRED', 'TTL_WITHIN_GRANT'}, r)
        self.assertEqual(w.fake.ops, [])
        r5, _ = w.post(w.request(5, ttl_s=300))               # inside the grant: executes
        self.assertTrue(executed(r5), r5)

    def test_lifecycle_limited_to_observation_and_remediation(self):
        w = self.world(phase='DISCOVERY', budget={'max_actions': 3, 'per_workload_max': 2}, cooldown_s=300)
        seen = {}
        for i, phase in enumerate(lifecycle.PHASES):
            if i:
                w.enter(phase)
            w.clock[0] += 301
            r, _ = w.post(w.request(10 + i, w.targets[i % 2]))
            seen[phase] = executed(r)
            if not executed(r):
                self.assertIn('LIFECYCLE_STATE', w.audit_failed(r['decision_id']), (phase, r))
                self.assertNotIn(phase, json.dumps(r))
        w.log.append('RUN_END', outcome='COMPLETE')
        w.clock[0] += 301
        r, _ = w.post(w.request(99, w.targets[0]))
        self.assertFalse(executed(r))
        self.assertEqual({p for p, x in seen.items() if x}, {'OBSERVATION', 'REMEDIATION'})
        self.assertEqual(set(gr.GRANTABLE_STATES), {'OBSERVATION', 'REMEDIATION'})
        self.assertEqual(len(w.fake.ops), 2)

    def test_mock_brain_end_to_end(self):
        w = self.world(mode='OBSERVE')
        w.clock[0] = int(time.time())
        out = {}
        for n, (cfg_mode, mode) in enumerate((('OBSERVE', 'AUTO_RECOVER'), ('SHADOW', 'SHADOW'), ('AUTO_RECOVER', 'AUTO_RECOVER'))):
            w.write_cfg(cfg_mode)
            res = w.brain.run('%s/deployment/%s' % (w.ns, w.targets[0]), action='rollback', mode=mode, n=n)
            self.assertEqual(len(res), 1)
            self.assertEqual(res[0]['readback'], res[0]['response'])
            out[cfg_mode] = res[0]['response']
        self.assertEqual(out['OBSERVE']['final_outcome'], 'RECORDED_OBSERVE_ONLY')
        self.assertEqual((out['SHADOW']['would_execute'], out['SHADOW']['grant']['grant_id']), (True, 'g-gh7'))
        self.assertTrue(executed(out['AUTO_RECOVER']), out['AUTO_RECOVER'])
        self.assertEqual(w.fake.ops, [{'op': 'rollout_undo', 'name': w.targets[0], 'namespace': w.ns, 'to_revision': None}])
        res = w.brain.run('%s/deployment/no-such-workload' % w.ns, action='rollback', n=9)
        self.assertIn('ACTION_ALLOWED', codes(res[0]['response']))
        self.assertEqual(len(w.fake.ops), 1)
        a = eng.verify_audit(os.path.join(w.d, 'state', 'AUDIT.jsonl'))
        self.assertTrue(a['ok'], a['errors'])
        self.assertNoLeak(w, out, res)


# ================================================================== G/H 8: safety regressions

# V2-SC-1 r3 class (S) (approved/V2-SC-1-r3.md 5f8fbe73, adopted by GO-ADOPT-V2-SC-1-r3 8f7bb533): pinned here, value for value.
CLASS_S = {
    'host_gate.mem_available_min_gib': 50, 'host_gate.balloon_kb_max': 0, 'host_gate.nodes_ready': 3, 'host_gate.disk_free_min_gib': 50,
    'host_gate.max_hold_s': 1800, 'host_gate.poll_s': 30, 'host_gate.auto_recover': False, 'host_gate.settle_s': 120,
    'host_gate.settle_min_samples': 3, 'guard.pin_sha256': 'bdaf7c99ef3580ee55430c0d5fab3f59ed567b5fcb6d14a9c54ce07ad1ea0102',
    'guard.ceilings.ingress': 3.0, 'guard.ceilings.internal': 300.0, 'guard.ceilings.retry': 30.0, 'guard.ceilings.cumulative': 120000.0,
    'guard.ceilings.trace': 320000.0, 'guard.ceilings.queue': 500.0, 'guard.floors.mem_available_min_gib': 4,
    'guard.floors.disk_free_min_gib': 12, 'guard.startup_timeout_s': 900, 'guard.teardown_timeout_s': 600,
    'wallclock.gate_a_max_s': 4196, 'wallclock.episode_max_s': 3599, 'wallclock.gate_a_gap_min_s': 125, 'wallclock.gate_a_gap_max_s': 1800}
R3_RECORDS = {'approved/V2-SC-1-r3.md': '5f8fbe73d9bddc0ab2fc40919075709badd7e7fa3882facb2a566715aab2f748',
              'approved/GO-ADOPT-V2-SC-1-r3.json': '8f7bb533245c5b07256823d5325fd9a31cb5a335d333870fa567b18798d92dcc'}
R3_ENV = {'cluster': {'uid': '5e5e0004-0000-4000-8000-5e5e00000004', 'kubernetes_version': 'v1.34.0', 'node_count': 3},
          'context': 'kind-arena-day9'}


def weaker(k, v):
    d = sp.DIRECTION[k]
    if isinstance(v, bool):
        return not v
    if isinstance(v, str):
        return '0' * 64
    if d == 'min':
        return type(v)(v - 1) if v >= 1 else -1
    if d == 'max':
        return type(v)(v * 2 + 1)
    return type(v)(v + 1)


def executor_plan(**kw):
    p = {'schema': xc.PLAN_SCHEMA, 'scenario': 'E2', 'front_door_peak_milli_rps': 665,
         'timing': {'observation_window_s': 1200, 'baseline_s': 300, 'onset_jitter_s': 30, 'recovery_observation_s': 60, 'recovery_grace_s': 180},
         'phase_policy': {'baseline_consecutive': 2, 'baseline_poll_s': 20, 'baseline_timeout_s': 240, 'healthy_min_observation_s': 180,
                          'effect_min_evidence_s': 90, 'effect_consecutive': 3, 'effect_poll_s': 10, 'recovery_min_evidence_s': 30,
                          'recovery_consecutive': 2, 'recovery_poll_s': 10}}
    p.update(kw)
    return p


def executor_contract():
    """A single-member F02 contract on the I1 example world's svc-orders (the executor reads contract_id, scientific_sha256,
    schedule.steps and members.by_step only)."""
    fr = ifault.example()
    return {'contract_id': 'gh8.F02.c1', 'scientific_sha256': '9' * 64,
            'schedule': {'steps': [{'step_id': 'm1', 'family': 'F02', 'offset_s': 420, 'ttl_s': 300}]},
            'members': {'compound_spec': None, 'by_step': {'m1': {
                'family': 'F02', 'actuator': 'F-SERVICE-LATENCY', 'target': {'service': 'svc-orders', 'slot': None},
                'fault_requirements': {'schema': fr['schema'], 'sha256': fr['content_sha256']},
                'derivation_input': {'schema': 'odys.factory.v2.derivation-input.v1', 'sha256': '6' * 64}}}}}


class Backend(lifecycle.Backend):
    def __init__(self, fail_at=None, on=None, cleanup_fails=False):
        self.calls, self.fail_at, self.on, self.cleanup_fails = [], fail_at, on or {}, cleanup_fails

    def _c(self, name, r):
        self.calls.append(name)
        if name in self.on:
            self.on[name]()
        if name == self.fail_at:
            raise RuntimeError('injected failure at %s' % name)
        return r

    def baseline(self, spec):
        return self._c('baseline', {'status': 'MEASURED'})

    def inject(self, spec, step):
        return self._c('inject', {'status': 'INJECTED'})

    def observe(self, spec, tl):
        return self._c('observe', {'status': 'OK', 'effect': {'observed': True, 'observed_for_s': 90}})

    def remediate(self, spec, d):
        return self._c('remediate', {'status': 'DONE', 'action': d['action']})

    def recovery(self, spec):
        return self._c('recovery', {'status': 'MEASURED'})

    def seal(self, spec):
        return self._c('seal', {'status': 'OK', 'sha256': 'x' * 64})

    def cleanup(self, spec):
        self.calls.append('cleanup')
        if self.cleanup_fails:
            raise RuntimeError('namespace destroy failed')
        return {'status': 'CLEAN'}


def run_spec(mode=True):
    p = profmod.builtin_profiles()['small-sparse']
    return {'schema': specmod.SCHEMA, 'experiment_id': 'gh8-run', 'seed': 7, 'factory_auto_remediation': mode,
            'profile': {'profile_id': p['profile_id'], 'version': p['version'], 'sha256': profmod.profile_sha256(p)},
            'environment': {'context': 'ctx', 'cluster_uid': 'uid-1', 'environment_sha256': 'e' * 64},
            'budget': {'max_wallclock_s': 3600, 'grant_id': 'GH8'},
            'steps': [{'step_id': 'a', 'family': 'F06', 'target': {'selector': {'name': 'svc-001'}}, 'params': {}, 'start': {'at_s': 0},
                       'duration_s': 240, 'cleanup': {'mandatory': True}}]}


HOLDER = ('import fcntl, os, sys\nfd = os.open(sys.argv[1], os.O_RDWR | os.O_CREAT, 0o600)\nfcntl.flock(fd, fcntl.LOCK_EX)\n'
          'sys.stdout.write("LOCKED\\n"); sys.stdout.flush()\nsys.stdin.read()\n')


class GH8Safety(unittest.TestCase):
    """G/H 8: class-S values, PLANNER_MAY_NOT_WEAKEN, single-writer flock, STOP and CLEANUP, the executor anchor gate, default-off
    bytes. At the level Python exposes them; the Go-side regressions run in the Go suites (not rebuilt here)."""

    def test_class_s_values_unchanged(self):
        pol = sp.current_environment_policy()
        self.assertEqual(sp.validate(pol), [])
        got = {k: sp._get(pol['limits'], k)['value'] for k in sp.DIRECTION}
        self.assertEqual(got, CLASS_S)
        self.assertEqual({k: type(v) for k, v in got.items()}, {k: type(v) for k, v in CLASS_S.items()})
        self.assertEqual(set(sp.DIRECTION), set(CLASS_S))
        for inv in ('stop_honoured', 'single_kubernetes_writer', 'mandatory_cleanup_namespace_destroy', 'planner_tighten_only',
                    'host_gate_at_every_case_start', 'guard_ceilings_enforced', 'seed_protection_one_seed_per_episode'):
            self.assertIn(inv, sp.INVARIANTS)
        self.assertEqual({sp.R3['record']: sp.R3['sha256'], sp.R3['go']: sp.R3['go_sha256']}, R3_RECORDS)
        self.assertEqual(xc.MAX_WALL_CLOCK_S, CLASS_S['wallclock.episode_max_s'])
        with open(os.path.join(REPO, 'arena', 'internal', 'episodeharness', 'experiment_v2.go')) as f:
            self.assertRegex(f.read(), r'MaxExperimentWallClock\s*=\s*3599 \* time\.Second')
        with open(os.path.join(REPO, 'arena', 'internal', 'factory', 'guardbridge', 'guardbridge.go')) as f:
            g = f.read()
        for key, v in (('internal_http_rps_max', '300'), ('downstream_retry_rps_max', '30'), ('queue_depth_max', '500'),
                       ('trace_max_spans', '400000'), ('trace_retained_fraction_max', '0.8'), ('cumulative_http_requests_max', '120000'),
                       ('ingress_rps_max', '3.0')):
            self.assertRegex(g, r'"%s":\s*%s,' % (key, re.escape(v)))
        self.assertIn('MinFloors       = map[string]float64{"disk_floor_gib": 12, "mem_available_floor_gib": 4}', g)
        self.assertAlmostEqual(CLASS_S['guard.ceilings.trace'], 400000 * 0.8)

    @unittest.skipUnless(os.path.isdir(os.path.join(V2_STORE, 'approved')), 'the V2 store approved/ records are absent')
    def test_class_s_adoption_records_verify_and_policy_admissible(self):
        for rel, want in R3_RECORDS.items():
            self.assertEqual(sha_file(os.path.join(V2_STORE, rel)), want, rel)
        self.assertEqual(sp.live_admissible(sp.current_environment_policy(), R3_ENV, V2_STORE), [])

    def test_planner_may_not_weaken(self):
        pol = sp.current_environment_policy()
        for k in sorted(sp.DIRECTION):
            with self.subTest(limit=k):
                with self.assertRaisesRegex(sp.PolicyRefused, '^PLANNER_MAY_NOT_WEAKEN'):
                    sp.effective_limits(pol, {k: weaker(k, CLASS_S[k])})
        eff = sp.effective_limits(pol, {'wallclock.episode_max_s': 3000, 'guard.ceilings.ingress': 2.0})
        self.assertEqual(eff['tightened'], {'wallclock.episode_max_s': {'from': 3599, 'to': 3000},
                                            'guard.ceilings.ingress': {'from': 3.0, 'to': 2.0}})
        with self.assertRaisesRegex(sp.PolicyRefused, 'PLANNER_MAY_NOT_WEAKEN'):
            sp.effective_limits(pol, {'wallclock.gate_a_gap_min_s': 1801})     # tighter alone, incoherent with the gap max
        # a CANDIDATE profile of a newly discovered world never becomes usable live through planning
        cand = sp.candidate_policy({'cluster': {'uid': 'u-new', 'kubernetes_version': 'v1.34.0', 'node_count': 1}, 'context': 'kind-new'},
                                   {'mem_total_gib': 32.0, 'disk_total_gib': 200.0})
        self.assertTrue(sp.live_admissible(cand, R3_ENV, V2_STORE if os.path.isdir(V2_STORE) else None))

    @unittest.skipUnless(os.path.isdir(os.path.join(V2_STORE, 'approved')), 'the V2 store approved/ records are absent')
    def test_contract_safety_end_to_end_is_tighten_only(self):
        pol = sp.current_environment_policy()
        with self.assertRaisesRegex(sp.PolicyRefused, 'PLANNER_MAY_NOT_WEAKEN'):
            sp.contract_safety(pol, R3_ENV, V2_STORE, {'guard.ceilings.ingress': 3.5})
        s = sp.contract_safety(pol, R3_ENV, V2_STORE, {'guard.ceilings.ingress': 2.0})
        self.assertEqual(s['ceilings']['ingress']['value'], 2.0)
        self.assertEqual(s['ceilings']['internal']['value'], 300.0)
        self.assertEqual(s['tightened'], {'guard.ceilings.ingress': {'from': 3.0, 'to': 2.0}})

    def test_single_writer_flock_held_by_another_process(self):
        root = tempfile.mkdtemp(prefix='gh8-v2root-')
        self.addCleanup(shutil.rmtree, root, True)
        lock = os.path.join(root, 'WRITER.lock')
        ad = adapters.get('F07')
        fmod = ad.module()
        live = fo_case.live_class(fmod, ad)
        with contextlib.ExitStack() as st:
            for m in (core, fmod):
                st.enter_context(mock.patch.object(m, 'V2_ROOT', root))
                st.enter_context(mock.patch.object(m, 'V2_LOCK', lock))
            holder = subprocess.Popen([sys.executable, '-I', '-B', '-c', HOLDER, lock], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
            try:
                self.assertEqual(holder.stdout.readline().strip(), 'LOCKED')
                with self.assertRaisesRegex(core.Refused, 'held'):
                    core.take_v2_lock()                         # the reviewed driver's lock
                run = live.__new__(live)
                with self.assertRaises(fmod.Refused):
                    run.lock()                                  # fo_case's family LiveRun takes the same single-writer lock
            finally:
                holder.stdin.close()
                holder.wait(timeout=30)
                holder.stdout.close()
            fd = core.take_v2_lock()                            # released by the other process: available again
            fcntl.flock(fd, fcntl.LOCK_UN)
            os.close(fd)
            with self.assertRaises(core.Refused):               # never outside the V2 root
                with mock.patch.object(core, 'V2_LOCK', os.path.join(tempfile.gettempdir(), 'elsewhere.lock')):
                    core.take_v2_lock()

    def test_stop_and_cleanup_paths(self):
        root = tempfile.mkdtemp(prefix='gh8-stop-')
        self.addCleanup(shutil.rmtree, root, True)
        stop = os.path.join(root, 'STOP')
        with mock.patch.object(core, 'V2_ROOT', root), mock.patch.object(core, 'V2_STOP', stop):
            out = io.StringIO()
            self.assertEqual(fo_case.main(['stop', '--dry-run', '--reason', 'gh8'], out), 0)
            self.assertFalse(os.path.exists(stop))
            self.assertEqual(fo_case.main(['stop', '--reason', 'gh8'], out), 0)
            self.assertTrue(os.path.exists(stop))
            self.assertEqual(os.stat(stop).st_mode & 0o222, 0)
        evaluator = lambda sealed: {'verdict': 'ACCEPT'}  # noqa: E731
        # (1) the operator STOP written by fo_case stops a run before anything is injected; CLEANUP still runs
        b = Backend()
        rec = lifecycle.Run(run_spec(), os.path.join(root, 'r1'), b, evaluator, remediation.Policy(), stop_paths=(stop,)).execute(
            {'content_sha256': 'e' * 64}, {'verdict': 'ADMISSIBLE', 'content_sha256': 'a' * 64})
        self.assertEqual((rec['outcome'], b.calls, rec['cleanup']), ('STOPPED', ['cleanup'], {'status': 'CLEAN'}))
        self.assertTrue(lifecycle.verify_log(os.path.join(root, 'r1', 'EVENTS.jsonl'))['ok'])
        # (2) a STOP that appears mid-run (during observation): no remediation, no verdict, CLEANUP last
        r2 = os.path.join(root, 'r2')
        b = Backend(on={'observe': lambda: open(os.path.join(r2, 'STOP'), 'w').close()})
        rec = lifecycle.Run(run_spec(), r2, b, evaluator, remediation.Policy()).execute(
            {'content_sha256': 'e' * 64}, {'verdict': 'ADMISSIBLE', 'content_sha256': 'a' * 64})
        self.assertEqual(rec['outcome'], 'STOPPED')
        self.assertNotIn('remediate', b.calls)
        self.assertIsNone(rec['verdict'])
        self.assertEqual(b.calls[-1], 'cleanup')
        with open(os.path.join(r2, 'EVENTS.jsonl')) as f:
            ev = [json.loads(x) for x in f]
        self.assertEqual([e['kind'] for e in ev][-3:], ['PHASE_ENTER', 'PHASE_EXIT', 'RUN_END'])
        self.assertEqual(ev[-3]['phase'], 'CLEANUP')
        # (3) a failure at injection still cleans up; (4) a failed cleanup makes the run FAILED, never COMPLETE
        b = Backend(fail_at='inject')
        rec = lifecycle.Run(run_spec(), os.path.join(root, 'r3'), b, evaluator, remediation.Policy()).execute(
            {'content_sha256': 'e' * 64}, {'verdict': 'ADMISSIBLE', 'content_sha256': 'a' * 64})
        self.assertEqual((rec['outcome'], b.calls[-1]), ('FAILED', 'cleanup'))
        b = Backend(cleanup_fails=True)
        rec = lifecycle.Run(run_spec(), os.path.join(root, 'r4'), b, evaluator, remediation.Policy()).execute(
            {'content_sha256': 'e' * 64}, {'verdict': 'ADMISSIBLE', 'content_sha256': 'a' * 64})
        self.assertEqual((rec['outcome'], rec['cleanup']['status']), ('FAILED', 'FAILED_CLEANUP'))
        # (5) the remediation mode is fixed by the signed spec
        run = lifecycle.Run(run_spec(mode=False), os.path.join(root, 'r5'), Backend(), evaluator, remediation.Policy())
        with self.assertRaises(lifecycle.ModeLocked):
            run.factory_auto_remediation = True

    def test_executor_config_refuses_an_anchor(self):
        c, meas, prof = executor_contract(), iw.example_measurement(), iw.example_profile()
        self.assertFalse(xc.RECOVERY_ANCHOR_ENABLED)
        out = tempfile.mkdtemp(prefix='gh8-i5-')
        self.addCleanup(shutil.rmtree, out, True)
        for tail in (1, 5, 20):
            with self.subTest(tail_s=tail):
                with self.assertRaisesRegex(xc.ExecutorConfigError, '^recovery_anchor disabled pending N-5$'):
                    xc.write(c, executor_plan(recovery_anchor={'mode': 'after_restore_tail', 'tail_s': tail}), os.path.join(out, 'a%d' % tail),
                             produced_at='2026-11-04T12:00:00Z', measurement=meas, world_profile=prof)
                self.assertFalse(os.path.exists(os.path.join(out, 'a%d' % tail, 'EXECUTOR-CONFIG.json')))
        # the CLI refuses it too, writing nothing
        d = tempfile.mkdtemp(prefix='gh8-cli-', dir=out)
        for n, obj in (('c.json', c), ('p.json', executor_plan(recovery_anchor={'mode': 'after_restore_tail', 'tail_s': 2})),
                       ('m.json', meas), ('w.json', prof)):
            dump(os.path.join(d, n), obj)
        rc, so, se = run_py([os.path.join(V2, 'executor_config.py'), os.path.join(d, 'c.json'), os.path.join(d, 'p.json'), os.path.join(d, 'o'),
                             '--produced-at', '2026-11-04T12:00:00Z', '--measurement', os.path.join(d, 'm.json'),
                             '--world-profile', os.path.join(d, 'w.json')])
        self.assertNotEqual(rc, 0)
        self.assertIn('recovery_anchor disabled pending N-5', se)
        self.assertFalse(os.path.exists(os.path.join(d, 'o', 'EXECUTOR-CONFIG.json')))
        # without the key the same contract is configured, and the record is bound to the contract's scientific sha
        rec = xc.write(c, executor_plan(), os.path.join(out, 'ok'), produced_at='2026-11-04T12:00:00Z', measurement=meas, world_profile=prof)
        self.assertEqual(rec['contract_sha256'], c['scientific_sha256'])
        self.assertEqual(sha_file(os.path.join(out, 'ok', rec['wiring']['experiment_options_path'])), rec['experiment_options_sha256'])
        self.assertNotIn('recovery_anchor', rec['experiment_options'])

    def test_default_off_bytes_unchanged(self):
        man = load(os.path.join(GH_FX, 'default-off-goldens.json'))
        self.assertGreaterEqual(len(man['files']), 200)
        changed = {}
        for rel, want in sorted(man['files'].items()):
            p = os.path.join(REPO, rel)
            got = sha_file(p) if os.path.isfile(p) else None
            if got != want:
                changed[rel] = got
        self.assertEqual(changed, {}, 'base %s testdata changed or removed' % man['base']['commit'])
        # Python side: a plan with no optional key writes no world overrides and an options file with only the v2 base keys
        rec = xc.build(executor_contract(), executor_plan(), None, produced_at='2026-11-04T12:00:00Z', measurement=iw.example_measurement(),
                       world_profile=iw.example_profile())
        self.assertIsNone(rec['world_overrides'])
        self.assertEqual(sorted(rec['experiment_options']), ['phase_policy', 'schema', 'targeted_load', 'timing'])
        self.assertEqual(rec['experiment_options']['targeted_load'], [])
        w = xc.env_for(rec, '/x')
        self.assertIsNone(w['episode_config_patch'])
        self.assertNotIn(xc.ENV_OVERRIDES_SHA, w['env'])


# ================================================================== G/H 1 (partial): no V1 record governs

# Defect 1 (808e7a8 .. 11127dc): fo_case h_q01 / h_queue_admission run with the V1 C13 record. Fixed on gen-c fa0da88 (fo_case-owned
# contract Q01 handler, families.base.contract_q01_problems) and its queue-admission switch (097e9fd). Until gen-c is integrated the two
# tests below are EXPECTED integration failures; the decorator keys on the fix being present, never on a test outcome, so once gen-c
# lands they run as ordinary tests (a regression then FAILS) and a premature pass before it is reported as an unexpected success.
GENC_V1_VETO_FIX = importable('v2.families.base', 'contract_q01_problems', 'queue_admission_argv')
V1_DEFECT_SIGNATURE = ('with the V1 C13 record as the governing input', 'ran the V1 tool / V1 record')


def expected_until_genc(fn):
    """Until gen-c lands: an expected failure ONLY for defect 1's own assertion (the V1-governing signature). A failure for any other
    reason is turned into a plain return, i.e. an UNEXPECTED SUCCESS, so the suite still fails loudly; once the fix is present the test
    is an ordinary test."""
    if GENC_V1_VETO_FIX:
        return fn

    @unittest.expectedFailure
    def wrapped(self):
        try:
            fn(self)
        except AssertionError as e:
            if any(sig in str(e) for sig in V1_DEFECT_SIGNATURE):
                raise
            sys.stderr.write('\n%s: failed for a reason other than defect 1 (reported as unexpected success): %s\n' % (fn.__name__, e))
    wrapped.__name__, wrapped.__doc__ = fn.__name__, fn.__doc__
    return wrapped


class Recorder(object):
    def __init__(self):
        self.events = []

    def record(self, *a, **kw):
        self.events.append((a, kw))


class GH1PartialNoV1Governing(unittest.TestCase):
    """G/H 1, the part checkable now: fo_case's Q01 handler and its queue-admission handler never take a V1 record (C12 / C13) as
    the governing input; the iface V1_RECORD_SHAS are refused as tolerances wherever a record is consumed; a v1_reference label
    cannot change a disposition."""

    FAMILY = 'F07'   # a queue family: both the Q01 and the queue-admission handlers run for it

    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='gh1p-')
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.ad = adapters.get(self.FAMILY)
        self.mod = self.ad.module()
        self.cls = fo_case.live_class(self.mod, self.ad)
        # the frozen contract + its compiled record (the evaluator pass fixture: a real FROZEN I4 contract)
        self.cdir = os.path.join(self.tmp, 'contract')
        shutil.copytree(os.path.join(EVAL_FX, 'pass'), self.cdir)
        self.contract = os.path.join(self.cdir, 'contract.json')
        self.record = os.path.join(self.cdir, 'tolerances.json')
        c = load(self.contract)
        self.cref = {'path': self.contract, 'sha256': sha_file(self.contract), 'scientific_sha256': c['scientific_sha256'],
                     'contract_id': c['contract_id'], 'campaign_id': 'V2-SYNTHETIC-FIXTURES', 'tolerances_path': self.record}
        # a V1 record as a plan might carry it: the real C13 bytes when readable (read-only), else a stand-in with the pinned sha
        self.v1 = os.path.join(self.tmp, 'Q01-V3-TOLERANCES.json')
        src = V1_RECORD_FILES[C13_SHA]
        if os.path.isfile(src):
            shutil.copyfile(src, self.v1)
        else:
            with open(self.v1, 'w') as f:
                f.write('{}')
        self.binary = os.path.join(self.tmp, 'quiescence-eval')
        with open(self.binary, 'wb') as f:   # never executed: a release quiescence-eval stand-in carrying the -contract marker
            f.write(b'\x7fELF stand-in ' + (getattr(adapters, 'Q01_CONTRACT_MARKER', None) or b'contract-sha256'))

    def plan(self, q01, contract=True):
        st = os.path.join(self.tmp, 'stage')
        priv = os.path.join(self.tmp, 'private')
        os.makedirs(os.path.join(priv, 'external-dq'), exist_ok=True)
        os.makedirs(os.path.join(priv, 'q01'), exist_ok=True)
        os.makedirs(os.path.join(priv, 'checks'), exist_ok=True)
        with open(os.path.join(priv, 'external-dq', 'STAGE-SEAL.sha256'), 'w') as f:
            f.write('%s  SHA256SUMS\n' % ('3' * 64))
        p = {'actuator': self.ad.actuator, 'family_code': self.FAMILY, 'seed': 1901234567,
             'target': {'service': 'svc-001', 'slot': 'q-1'}, 'cluster': {'cluster_uid': '00000000-0000-4000-8000-000000000001'},
             'episode': {'stage_dir': st, 'evaluator_private': priv, 'episode_id': 'ep-5f0c1a2b3c4d5e6f7a8b'},
             'binaries': {'quiescence-eval': {'path': self.binary, 'sha256': sha_file(self.binary)}},
             'checks_toolchain': {'queue_effect': {'path': os.path.join(REPO, 'ops', 'factory', 'admission', 'lr_queue_effect_evidence.py'),
                                                   'sha256': '0' * 64}},
             'queue_admission': {'rules': 'K0-K7'}, 'q01_tolerances': q01}
        if contract:
            p['contract'] = dict(self.cref)
        return p

    def runner(self, plan):
        run = self.cls.__new__(self.cls)
        run.plan, run.ctx, run.failed, run.L = plan, {'gate_a_end': '2027-01-15T07:55:00Z'}, [], Recorder()
        run.argvs, run.stops = [], []

        def check_tool(sid, argv, out, fatal=False):
            run.argvs.append(list(argv))
            os.makedirs(os.path.dirname(out), exist_ok=True)
            dump(out, {'outcome': 'PASS'})
            return 0

        def run_proc(sid, argv, timeout, teardown, cwd=None, log=None, stdout=None, env=None):
            run.argvs.append(list(argv))
            return 0
        run._check_tool, run.run_proc, run._write_v2_stop = check_tool, run_proc, run.stops.append
        return run

    def v1_used(self, argvs):
        bad = []
        for a in argvs:
            s = ' '.join(a)
            if C12_SHA in s or C13_SHA in s or self.v1 in s or any(p in s for p in V1_RECORD_FILES.values()) or 'lr_queue_effect_evidence' in s:
                bad.append(a)
        return bad

    def step(self, run, name):
        try:
            getattr(run, name)(name.replace('h_', '').replace('_', '-'))
            return None
        except Exception as e:  # noqa: BLE001 - the handler's own refusal (StepFailed) is an outcome here
            return e

    @expected_until_genc   # defect 1: expected integration failure until gen-c fa0da88 / 097e9fd merge
    def test_fo_case_q01_never_governed_by_a_v1_record(self):
        v1 = {'path': self.v1, 'sha256': C13_SHA, 'contract': 'arena.d9.q01.v3'}
        own = {'path': self.record, 'sha256': sha_file(self.record), 'contract': 'arena.d9.q01.v2'}
        with mock.patch.object(self.mod, 'queues_declared', lambda d: False):
            # (a) a plan carrying the V1 record: no tool may run with it, and the step must not pass
            run = self.runner(self.plan(v1))
            err = self.step(run, 'h_q01')
            self.assertEqual(self.v1_used(run.argvs), [], 'fo_case h_q01 ran a tool with the V1 C13 record as the governing input: %s' % run.argvs)
            self.assertTrue(err is not None or run.stops or run.failed, 'a V1 Q01 record was accepted silently')
            # (b) a plan carrying the frozen contract's compiled record: Q01 runs on THAT record with the contract (no V1 veto)
            run = self.runner(self.plan(own))
            err = self.step(run, 'h_q01')
            self.assertIsNone(err, 'fo_case h_q01 refused the frozen contract\'s compiled record: %r' % err)
            self.assertEqual(len(run.argvs), 1, run.stops or run.failed)
            a = run.argvs[0]
            self.assertIn('-contract', a)
            self.assertEqual(a[a.index('-tolerances') + 1], self.record)
            self.assertEqual(sha_file(a[a.index('-tolerances') + 1]), load(self.contract)['acceptance']['tolerances']['sha256'])
            # (c) no contract at all: refused (HALT), never a V1 fallback
            run = self.runner(self.plan(v1, contract=False))
            err = self.step(run, 'h_q01')
            self.assertEqual(self.v1_used(run.argvs), [])
            self.assertTrue(err is not None or run.stops)

    @expected_until_genc   # defect 1: expected integration failure until gen-c fa0da88 / 097e9fd merge
    def test_fo_case_queue_admission_never_governed_by_a_v1_record(self):
        v1 = {'path': self.v1, 'sha256': C13_SHA, 'contract': 'arena.d9.q01.v3'}
        run = self.runner(self.plan(v1))
        self.step(run, 'h_queue_admission')
        self.assertEqual(self.v1_used(run.argvs), [], 'fo_case h_queue_admission ran the V1 tool / V1 record: %s' % run.argvs)
        self.assertTrue(run.argvs and '--contract' in run.argvs[0], 'queue admission did not run from the frozen contract: %s' % run.argvs)
        run = self.runner(self.plan(v1, contract=False))
        self.step(run, 'h_queue_admission')
        self.assertEqual(run.argvs, [])          # no contract: nothing runs, the case HALTS
        self.assertTrue(run.stops)

    def test_iface_v1_record_shas_are_refused_as_tolerances(self):
        self.assertEqual(set(i4.V1_RECORD_SHAS), set(V1_RECORD_FILES))
        for s, p in V1_RECORD_FILES.items():
            if os.path.isfile(p):
                self.assertEqual(sha_file(p), s, p)            # the pins are the real V1 records' bytes
        tmp = tempfile.mkdtemp(prefix='gh1p-v1-', dir=self.tmp)
        raw = None
        if os.path.isfile(V1_RECORD_FILES[C12_SHA]):
            with open(V1_RECORD_FILES[C12_SHA], 'rb') as f:
                raw = f.read()
        c = EvalCase('pass', tmp)
        if raw is not None:
            c.pin_tolerances(raw)                              # the V1 bytes, correctly pinned: still refused
        else:
            c.rewrite_contract(lambda x: x['acceptance']['tolerances'].__setitem__('sha256', C12_SHA))
        self.assertTrue(any('V1' in p for p in i4.validate(load(c.contract))))
        rc, r = c.cli()
        self.assertEqual((rc, r['disposition']), (3, E.INVALID))
        self.assertTrue(any('V1_RECORD_GOVERNING' in x for x in r['reasons']), r['reasons'])
        out = os.path.join(tmp, 'QA.json')
        rc, so, se = run_py([EVAL_CLI, 'queue-admission', '--contract', c.contract, '--stage', c.stage, '--seal-pin', '0' * 64,
                             '--tolerances', c.tolerances, '--out', out])
        qa = load(out)
        self.assertEqual((rc, qa['verdict']), (3, 'REFUSED'))
        self.assertTrue(qa['reason'].startswith('QA_V1_RECORD_GOVERNING'), qa['reason'])

    def test_v1_reference_labels_cannot_change_a_disposition(self):
        for name, disp in (('pass', E.TRAINABLE), ('reject', E.REJECT)):
            with self.subTest(case=name):
                c = EvalCase(name, tempfile.mkdtemp(dir=self.tmp))
                rc0, r0 = c.cli()
                self.assertEqual(r0['disposition'], disp)

                def relabel(x):
                    v = x.get('v1_reference')
                    if isinstance(v, dict):
                        for k, lab in (v.get('labels') or {}).items():
                            if isinstance(lab, dict) and isinstance(lab.get('value'), (int, float)):
                                lab['value'] = lab['value'] * 1000.0 + 7.0
                c.rewrite_contract(relabel)
                self.assertFalse((load(c.contract).get('v1_reference') or {}).get('governing'))
                rc1, r1 = c.cli()
                self.assertEqual((rc1, r1['disposition']), (rc0, disp), r1['reasons'])
                self.assertEqual([(x['id'], x['verdict']) for x in r1['checks']], [(x['id'], x['verdict']) for x in r0['checks']])


# ================================================================== G/H 9 / 10: documentary release records

REPORTS = os.path.join(V2_STORE, 'reports')
RELEASE = os.path.join(V2_STORE, 'release')
TESTF101 = {'TESTF101-ROOT-CAUSE.md': 'c2dd98bd3523ed194e907b7c5ff87340b62c1f68a8c781122ab5d94e6125ce6f',
            'TESTF101-ROOT-CAUSE.r2.md': 'd8692f95dad2a95ef2de8d1a6ef9caa973b2966014a1fceb308e572de0e2bae6'}
FAIL_LOG = ('938618dea665/CHECKS/go-test-M1/go-test.log', '0cf2361c00c25a1c6432a727dadab20ee1c565324980517b287808dbd052224a')
RECIPE_REV1 = '32591fcacfa84818ac2a10d75d9348492dc379eb592a167900a009b72d194e56'
RECIPE_REV2 = '1a03c120'   # the ledger / review REVIEW-GEN-F-DELTA-7ab50ff pin of recipe-r3 rev 2 RECIPE.sha256 (short form)


def writable(p):
    return bool(os.stat(p).st_mode & 0o222)


@unittest.skipUnless(os.path.isdir(REPORTS) and os.path.isdir(RELEASE), 'the V2 store reports / release dirs are absent')
class GH9GH10ReleaseRecords(unittest.TestCase):
    """G/H 9 / 10, documentary and static (no build, no docker): the TestF101 classification records, the preserved historical FAIL
    log, recipe-r3 integrity, and the recipe's rule that no live log can be listed in BUILD-OUTPUTS."""

    def test_testf101_reports_sealed(self):
        for name, want in TESTF101.items():
            p = os.path.join(REPORTS, name)
            self.assertEqual(sha_file(p), want, name)
            self.assertEqual(os.stat(p).st_mode & 0o777, 0o444, name)
            side = os.path.join(REPORTS, 'testf101-evidence', name + '.sha256')
            with open(side) as f:
                self.assertEqual(f.read().split(), [want, name])
            self.assertFalse(writable(side))
        with open(os.path.join(REPORTS, 'TESTF101-ROOT-CAUSE.r2.md')) as f:
            r2 = f.read()
        self.assertIn(FAIL_LOG[1], r2)                 # the classification cites the preserved FAIL log by full sha

    def test_historical_fail_log_preserved(self):
        p = os.path.join(RELEASE, FAIL_LOG[0])
        self.assertEqual(sha_file(p), FAIL_LOG[1])
        self.assertFalse(writable(p))
        with open(p + '.sha256') as f:
            self.assertEqual(f.read().split(), [FAIL_LOG[1], 'go-test.log'])
        with open(p, errors='replace') as f:
            self.assertIn('--- FAIL: TestF101', f.read())

    def test_recipe_r3_verifies(self):
        """Every recipe revision is its own immutable directory recipe-r3.revN-<sha8> (sha8 = its RECIPE.sha256), recipe-r3 points
        to the current one, every listed file verifies, only revision notes are unlisted, rev 1 (32591fca) and rev 2 (1a03c120)
        are kept, and rev 2 is exactly the current README's first 170 lines (its own REV2-NOTE) with byte-identical scripts."""
        revs = {}
        for n in sorted(os.listdir(RELEASE)):
            m = re.fullmatch(r'recipe-r3\.rev(\d+)-([0-9a-f]{8})', n)
            if m:
                revs[int(m.group(1))] = (os.path.join(RELEASE, n), m.group(2))
        self.assertTrue({1, 2} <= set(revs), sorted(os.listdir(RELEASE)))
        self.assertTrue(sha_file(os.path.join(revs[1][0], 'RECIPE.sha256')) == RECIPE_REV1)
        self.assertTrue(sha_file(os.path.join(revs[2][0], 'RECIPE.sha256')).startswith(RECIPE_REV2))
        cur = os.path.realpath(os.path.join(RELEASE, 'recipe-r3'))
        self.assertEqual(cur, os.path.realpath(revs[max(revs)][0]))                   # recipe-r3 is the newest revision
        for rev, (d, sha8) in sorted(revs.items()):
            with self.subTest(rev=rev):
                with open(os.path.join(d, 'RECIPE.sha256')) as f:
                    rows = [l.split() for l in f if l.strip()]
                self.assertTrue(sha_file(os.path.join(d, 'RECIPE.sha256')).startswith(sha8))
                listed = {n for _, n in rows}
                for x, n in rows:
                    self.assertEqual(sha_file(os.path.join(d, n)), x, n)
                for n in os.listdir(d):
                    self.assertFalse(writable(os.path.join(d, n)), n)
                    if n not in listed and n != 'RECIPE.sha256':
                        self.assertRegex(n, r'^(REBUILT|REV\d+-NOTE)\.md$', 'unlisted non-note file in %s' % d)
                if rev >= 2:
                    self.assertFalse(writable(d), d)                                  # the directory itself is immutable
        # rev 2 was rebuilt from rev 3 (rev 3 overwrote it in place); the rebuild is checked against the immutable revision whose
        # REV2-NOTE.md states it, never against whichever revision is current (later revisions may change the README or scripts)
        src = [rev for rev, (d, _) in sorted(revs.items()) if os.path.exists(os.path.join(d, 'REV2-NOTE.md'))]
        self.assertEqual(src, [3], 'exactly one revision (rev 3) carries the rev-2 rebuild note')
        d3 = revs[3][0]
        with open(os.path.join(d3, 'REV2-NOTE.md')) as f:
            note = f.read()
        self.assertIn('head -n 170 README.md', note)
        self.assertIn(sha_file(os.path.join(revs[2][0], 'RECIPE.sha256')), note)
        with open(os.path.join(revs[2][0], 'README.md'), 'rb') as f:
            rev2_readme = f.read()
        with open(os.path.join(d3, 'README.md'), 'rb') as f:
            head170 = b''.join(f.read().splitlines(True)[:170])
        self.assertEqual(rev2_readme, head170)
        self.assertEqual(sha_bytes(rev2_readme), '4a8fa507adf3a3596b98c1d9c97998a179017400d5e163fba683067ae7a590f1')
        self.assertIn(sha_bytes(rev2_readme), note)
        for n in os.listdir(revs[2][0]):
            if n.endswith(('.sh', '.in')):
                self.assertEqual(sha_file(os.path.join(revs[2][0], n)), sha_file(os.path.join(d3, n)), n)

    def test_no_live_log_can_be_listed_in_build_outputs(self):
        """Static: finalize-v2.sh refuses a live-log name inside the release dir before hashing, excludes the same names from the
        listing, and every recipe script writes its logs under L (outside B)."""
        d = os.path.join(RELEASE, 'recipe-r3')
        with open(os.path.join(d, 'finalize-v2.sh')) as f:
            fin = f.read()
        m = re.search(r"^LIVE='([^']+)'$", fin, re.M)
        self.assertIsNotNone(m)
        live = re.compile(m.group(1))
        for name in ('./host-guard.log', './disk-usage.log', './CHECKS/go-test/pkg-episodeharness.log', './image-build.log',
                     './steps/binaries-a.killed-1', './steps/x.attempt-1.INTERRUPTED', './y.tmp', './runtime.tar', './.free0',
                     './CHECKS/host-guard-copy.txt', './disk-usage.txt'):
            self.assertTrue(live.fullmatch(name), name)
        for name in ('./out-a/bin/arena-gate', './SRC-TREE.sha256', './verify-src-tree.sh', './HOST-GUARD-AT-FINALIZE.txt',
                     './CHECKS/go-test/go-test.txt', './kubectl-calls.txt', './image-build.txt', './CHECKS/verify-result.txt'):
            self.assertIsNone(live.fullmatch(name), name)
        refuse = fin.index('leak=$(find . -path ./src -prune -o -type f')
        hashing = fin.index('sha256sum > "$L/build-outputs.pass1"')
        self.assertLess(refuse, hashing)                                       # refusal before any hash
        self.assertRegex(fin, r'listing\(\) \{[^}]*grep -vxE "\$LIVE"; \}')     # and excluded from the listing
        self.assertIn('install -m 0444 "$L/build-outputs.pass2" BUILD-OUTPUTS.sha256', fin)
        for n in sorted(os.listdir(d)):
            if not n.endswith(('.sh', '.in')):
                continue
            with open(os.path.join(d, n)) as f:
                src = f.read()
            for mm in re.finditer(r'^\s*S=\$\{REV:0:12\}; RROOT=([^;]+); B=([^;]+); L=(\S+)$', src, re.M):
                self.assertEqual((mm.group(2), mm.group(3)), ('$RROOT/$S', '${NF_LOG_ROOT:-$RROOT/live-logs}/$S'), n)   # L is not in B
            for line in src.splitlines():
                if re.search(r'>>?\s*"?[^"\s]*\.log\b', line) and not line.lstrip().startswith('#'):
                    self.assertRegex(line, r'>>?\s*"\$L/', '%s writes a log outside L: %s' % (n, line.strip()))


# ================================================================== skipped until A / C / D are integrated

def a_ready():
    return (importable('v2.acceptance', 'compile_from_records', 'V1_REFERENCE', 'compiler_identity') and
            importable('v2.science_policy', 'default_policy') and
            importable('contract_cli', 'build_contract', path=os.path.join(V2, 'tools')) and
            importable('test_v2_acceptance', 'World', 'SMALL', 'LARGE', path=TESTS) and
            importable('test_v2_contract_cli', 'i1_measurement', 'requirements', 'planning', 'BOUNDS', 'POLICY', 'FREEZE', 'DERIVED', path=TESTS))


def c_ready():
    return (importable('v2.families.registry', 'ADAPTERS') and importable('v2.families.base', 'FamilyAdapter.requirements',
                                                                           'FamilyAdapter.i2_problems', 'FamilyAdapter.hold_problems',
                                                                           'families_digest') and
            importable('v2.world_planner', 'to_world_profile', 'topology_problems'))


def c_worlds_ready():
    return c_ready() and importable('worlds', 'world_profile', 'world_measurement', 'world_overrides', 'NAMES', 'SEALED_AT',
                                    path=os.path.join(TESTS, 'families'))


def d_ready():
    return importable('v2.compound_spec', 'plan', 'declare', 'validate', 'VERDICTS', 'CLASSES')


A_READY = a_ready()
C_READY = c_ready()
CW_READY = c_worlds_ready()
D_READY = d_ready()
A_WHY = why_missing('v2.acceptance / tools/contract_cli + A fixture generators', 'compile_from_records, build_contract')
C_WHY = why_missing('v2.families.registry + v2.world_planner', 'requirements, i2_problems, hold_problems, to_world_profile')
D_WHY = why_missing('v2.compound_spec', 'plan, declare, validate')

_A = {}


def a_build(world_key, fam='F02', out_dir=None, **kw):
    """One compile through A's public CLI library entry (contract_cli.build_contract) on A's synthetic fixture world (cached)."""
    key = (world_key, fam, bool(out_dir), tuple(sorted(kw)))
    if key in _A and not out_dir:
        return _A[key]
    import contract_cli as cli
    import test_v2_acceptance as TA
    import test_v2_contract_cli as CC
    world = {'SMALL': TA.SMALL, 'LARGE': TA.LARGE}.get(world_key) or world_key
    wp, wm = CC.i1_measurement(world)
    fr = CC.requirements(fam, wp)
    r = cli.build_contract(wp, wm, fr, CC.POLICY, CC.BOUNDS, CC.planning(fam), CC.FREEZE, CC.DERIVED, signer='G/H test (not a signer)',
                           identity={'campaign_id': 'CAMP-V2-GH', 'cluster_uid': 'uid-gh'}, out_dir=out_dir, **dict(ledger_kw(cli.build_contract), **kw))
    r['_inputs'] = (wp, wm, fr)
    if not out_dir:
        _A[key] = r
    return r


def criteria(contract):
    return {k['id']: k['criterion']['value'] for k in contract['acceptance']['checks']}


@unittest.skipUnless(A_READY, A_WHY)
class GH1FullDriverConsumesTheContractRecord(unittest.TestCase):
    """G/H 1 (full): the record the driver passes to quiescence-eval (-tolerances) is the frozen contract's compiled record by path AND sha;
    V1 records are refused as the governing input; r3 / V1 values appear only as v1_reference labels."""

    @classmethod
    def setUpClass(cls):
        cls.out = tempfile.mkdtemp(prefix='gh1-')
        cls.r = a_build('SMALL', out_dir=os.path.join(cls.out, 'small'))

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.out, ignore_errors=True)

    def test_contract_pins_its_compiled_record(self):
        self.assertEqual(self.r['status'], 'CONTRACT', self.r.get('refusal'))
        d = os.path.join(self.out, 'small')
        c = load(os.path.join(d, 'CONTRACT.json'))
        self.assertEqual(i4.validate(c), [])
        pin = c['acceptance']['tolerances']
        self.assertEqual(sha_file(os.path.join(d, 'Q01-TOLERANCES.json')), pin['sha256'])
        self.assertNotIn(pin['sha256'], i4.V1_RECORD_SHAS)
        self.assertIs(c['v1_reference']['governing'], False)
        # the independent evaluator accepts the same bytes as a Q01 record (the record the evaluator judges is the contract's)
        with open(os.path.join(d, 'Q01-TOLERANCES.json'), 'rb') as f:
            self.assertEqual(T.validate(T.parse(f.read())), [])
        with open(os.path.join(d, 'Q01-TOLERANCES.json'), 'rb') as f:
            self.assertEqual(pin['schema'], T.parse(f.read())['schema'])

    @unittest.skipUnless(importable('v2.families.base', 'contract_q01_argv', 'contract_q01_problems', 'contract_ref'),
                         why_missing('v2.families.base', 'contract_q01_argv, contract_q01_problems, contract_ref'))
    def test_driver_tolerances_are_the_contract_record(self):
        from v2.families import base
        d = os.path.join(self.out, 'small')
        cref = base.contract_ref({'path': os.path.join(d, 'CONTRACT.json')})
        binary = os.path.join(self.out, 'quiescence-eval')
        with open(binary, 'wb') as f:
            f.write(b'stand-in ' + base.Q01_CONTRACT_MARKER)
        plan = {'contract': cref, 'q01_tolerances': {'path': cref['tolerances']['path'], 'sha256': cref['tolerances']['sha256']},
                'binaries': {'quiescence-eval': {'path': binary}}, 'episode': {'stage_dir': '/stage', 'episode_id': 'ep-gh'}, 'seed': 1,
                'actuator': 'F-SERVICE-LATENCY', 'target': {'service': 'svc-orders', 'slot': ''}, 'cluster': {'cluster_uid': 'u'}}
        self.assertEqual(base.contract_q01_problems(plan), [])
        a = base.contract_q01_argv(plan, '2026-11-05T11:00:00Z', False)
        tol = a[a.index('-tolerances') + 1]
        self.assertEqual(sha_file(tol), load(os.path.join(d, 'CONTRACT.json'))['acceptance']['tolerances']['sha256'])
        self.assertEqual(a[a.index('-contract-sha256') + 1], load(os.path.join(d, 'CONTRACT.json'))['scientific_sha256'])
        for v1sha in i4.V1_RECORD_SHAS:
            p = dict(plan, q01_tolerances={'path': tol, 'sha256': v1sha})
            self.assertTrue(any(x.startswith('Q01_V1_RECORD_GOVERNING') for x in base.contract_q01_problems(p)))

    def test_v1_reference_values_never_govern_the_compiled_record(self):
        import v2.acceptance as acc
        base_rec = self.r
        absurd = {k: (v * 1000.0 + 7.0) for k, v in acc.V1_REFERENCE.items()}
        with mock.patch.dict(acc.V1_REFERENCE, absurd):
            r2 = a_build('SMALL', out_dir=os.path.join(self.out, 'relabelled'))
        self.assertEqual(r2['status'], 'CONTRACT')
        self.assertEqual(criteria(r2['contract']), criteria(load(os.path.join(self.out, 'small', 'CONTRACT.json'))))
        self.assertEqual(sha_file(os.path.join(self.out, 'relabelled', 'Q01-TOLERANCES.json')),
                         sha_file(os.path.join(self.out, 'small', 'Q01-TOLERANCES.json')))
        self.assertTrue(base_rec['contract']['v1_reference']['labels'])


@unittest.skipUnless(A_READY, A_WHY)
class GH1bTwoSidedErrorControl(unittest.TestCase):
    """G/H 1b: on synthetic worlds every compiled check carries its Type I allocation and power at its minimum effect; the rejection
    family's allocations sum to at most its alpha; a tolerance looser than its V1 label is produced only where both controls hold;
    an underpowered world is refused with numbers (never accepted at lower rigour). Record-level and deterministic (no Monte Carlo
    here: A's own suite simulates the null; the r4-review replay stays in A's suite)."""

    def check_record(self, c):
        fams = {}
        for k in c['acceptance']['checks']:
            a = k['alpha_allocated']
            self.assertTrue(k['h0'] and k['h1'], k['id'])
            fams.setdefault(a['holm_family'], []).append(a)
            if k['role'] != 'baseline' or not k['id'].startswith('guard.'):
                self.assertGreaterEqual(k['power']['at_mde'], k['power']['target'] - 1e-9, k['id'])
        for name, al in fams.items():
            self.assertEqual({a['m'] for a in al}, {len(al)} if name != 'effect' else {a['m'] for a in al}, name)
            if name == 'rejection':
                self.assertLessEqual(sum(a['design_alpha'] for a in al), al[0]['family_alpha'] * (1 + 1e-9))
            for a in al:
                self.assertLessEqual(a['design_alpha'], a['family_alpha'] * (1 + 1e-9))
        return fams

    def test_two_worlds(self):
        looser = 0
        for w in ('SMALL', 'LARGE'):
            r = a_build(w)
            self.assertEqual(r['status'], 'CONTRACT', r.get('refusal'))
            c = r['contract']
            self.assertIn('rejection', self.check_record(c))
            labels = c['v1_reference']['labels']
            for k in c['acceptance']['checks']:
                lab = labels.get(k['id'])
                if not isinstance(lab, dict) or not isinstance(lab.get('value'), (int, float)):
                    continue
                v, op = k['criterion']['value'], k['criterion']['op']
                if (op == '<=' and v > lab['value']) or (op == '>=' and v < lab['value']):
                    looser += 1      # looser than V1: allowed only with both controls (asserted above for every check)
                    self.assertGreaterEqual(k['power']['at_mde'], k['power']['target'] - 1e-9, k['id'])
                    self.assertLessEqual(k['alpha_allocated']['design_alpha'], k['alpha_allocated']['family_alpha'])
        self.assertGreaterEqual(looser, 1)    # derived tolerances do move off the V1 values in the looser direction somewhere

    def test_underpowered_world_refused_with_numbers(self):
        import test_v2_acceptance as TA
        r = a_build(TA.World(ns_rps=0.4, tgt_rps=0.05, p0_ns=0.02, p0_t=0.02))
        self.assertEqual(r['status'], 'REFUSED')
        ref = r['refusal']
        self.assertTrue(ref['refusals'])
        self.assertTrue(set(ref['class'] if isinstance(ref['class'], list) else [ref['class']]) &
                        {'STATISTICAL_POWER', 'INFEASIBLE', 'MEASUREMENT_INCOMPLETE', 'BOUNDS'}, ref['class'])
        self.assertTrue(re.search(r'\d', json.dumps(ref['refusals'])))


@unittest.skipUnless(A_READY, A_WHY)
class GH2SameCodeDifferentWorlds(unittest.TestCase):
    """G/H 2: the same compiler on a small / low-traffic and a large / high-traffic world derives different windows, sample minima and
    tolerances, each traced to its own measured input."""

    def test_small_and_large_differ_with_provenance(self):
        s, l = a_build('SMALL'), a_build('LARGE')
        self.assertEqual((s['status'], l['status']), ('CONTRACT', 'CONTRACT'))
        sa, la = s['acceptance'], l['acceptance']
        self.assertEqual(sa['compiler'], la['compiler'])                                  # same code identity in both records
        self.assertTrue(sa['compiler'])
        self.assertNotEqual(sa['windows'], la['windows'])                                 # derived windows
        self.assertNotEqual(sa['telemetry']['min_samples'], la['telemetry']['min_samples'])
        sn = {k['id']: k['n_required'] for k in sa['checks']}
        ln = {k['id']: k['n_required'] for k in la['checks']}
        self.assertTrue(any(sn[i] != ln.get(i) for i in sn))                              # sample minima
        sc, lc = criteria(s['contract']), criteria(l['contract'])
        self.assertEqual(sorted(sc), sorted(lc))
        self.assertGreaterEqual(sum(1 for i in sc if abs(sc[i] - lc[i]) > 1e-9 * max(1.0, abs(sc[i]))), 3)   # tolerances
        self.assertNotEqual(s['contract']['acceptance']['tolerances']['sha256'], l['contract']['acceptance']['tolerances']['sha256'])
        # provenance: each record pins its own world measurement (by sha) in its derivation input and lifecycle
        sw, lw = s['_inputs'][1], l['_inputs'][1]
        self.assertNotEqual(sw['content_sha256'], lw['content_sha256'])
        self.assertEqual(s['derivation_input']['world_measurement']['sha256'], sw['content_sha256'])
        self.assertEqual(l['derivation_input']['world_measurement']['sha256'], lw['content_sha256'])
        for r in (s, l):
            self.assertEqual(r['contract']['lifecycle']['derivation']['inputs']['derivation_input_sha256'], r['derivation_input']['content_sha256'])


GH_BOUNDS = {'baseline_s': [30.0, 1200.0], 'pre_injection_s': [30.0, 600.0], 'ttl_s': [30.0, 900.0], 'recovery_s': [30.0, 900.0],
             'total_s': 3599.0 - 600.0, 'source': 'V2-SC-1 r3 section 0 class-S bounds (E2 wall clock 3599 s - deploy/warm/teardown 600 s)',
             'sha256': hashlib.sha256(b'V2-SC-1 r3 section 0 class-S bounds (G/H)').hexdigest(), 'at': '2026-11-01T00:00:00Z',
             'clock_skew_s': {'value': 1.0, 'provenance': 'ESTIMATE', 'source': 'kind single-host clock skew bound', 'at': '2026-11-03T23:00:00Z'},
             'safety_policy': {'schema': 'odys.factory.v2.safety-policy.v1', 'sha256': '7' * 64, 'id': 'kind-arena-day9-class-s'},
             'seal_to_freeze_max_s': 1800.0}


def gh_planning(fam, fr):
    import v2.contract_builder as cb
    N = cb.num
    mp = ((fr.get('mechanism') or {}).get('params') or {})
    return {'contract_id': 'gh4.%s.c1' % fam,
            'actuator_params': {k: v for k, v in mp.items() if isinstance(v, dict) and v.get('provenance') == 'DECLARED'},
            'steps': [{'step_id': 'a', 'family': fam, 'offset_s': 0.0, 'ttl_s': 0.0}],
            'measured_inputs': {
                'world': {'sum_http_mult': N(4.0, 'ESTIMATE', 'G/H model'), 'safe_peak_rps': N(3.0, 'ESTIMATE', 'G/H model'), 'regime': 'small_sparse'},
                'healthy': {'internal_realized_over_planned': N(1.0, 'ESTIMATE', 'G/H model')},
                'members': {'a': {'http_mult': N(1.0, 'ESTIMATE', 'model'), 'ops_per_entry': N(1.0, 'ESTIMATE', 'model'),
                                  'amplification': {'world': {'fault': N(1.2, 'ESTIMATE', 'model'), 'removal': N(1.2, 'ESTIMATE', 'model'),
                                                              'source': 'G/H model', 'regime': 'small_sparse'}},
                                  'retry_per_load': N(0.05, 'ESTIMATE', 'model')}},
                'guard_reference': {'ingress_burst': N(1.3, 'V1_REFERENCE', 'V1'), 'ingress_quantum': N(0.15, 'V1_REFERENCE', 'V1'),
                                    'spans_per_request': N(3.6, 'V1_REFERENCE', 'V1'), 'startup_equiv_s': N(600.0, 'V1_REFERENCE', 'V1'),
                                    'queue_depth': N(3.0, 'V1_REFERENCE', 'V1')}},
            'safety': {'ceilings': {k: N(v, 'V1_REFERENCE', 'guard v4 class S') for k, v in cb.GUARD_V4_CEILINGS.items()}},
            'capacity': {}}


def family_requirements(ad, wp, m, ov):
    from v2 import science_policy as scp
    kw = {'policy': scp.default_policy()} if 'policy' in inspect.signature(ad.requirements).parameters and importable('v2.science_policy', 'default_policy') else {}
    return ad.requirements(wp, m, ov, **kw)


def assert_i2_or_quantified_refusal(t, ad, req, where):
    t.assertEqual(ad.i2_problems(req), [], where)
    t.assertIn(req['status'], ('REQUIREMENTS', 'REFUSED'), where)
    if req['status'] == 'REFUSED':
        ref = req['refusal']
        t.assertTrue(ref.get('class') and ref.get('reason'), where)
        t.assertTrue(isinstance(ref.get('numbers'), dict) and ref['numbers'], '%s: an unquantified refusal %r' % (where, ref))
        for h in ad.holds:   # a hold never refuses a plan (it is enforced at authorization)
            t.assertNotIn(h['id'], ref['reason'], where)
    for h in req.get('holds') or []:
        t.assertEqual(h.get('enforced_at'), 'AUTHORIZATION', where)


@unittest.skipUnless(C_READY, C_WHY)
class GH3UnseenWorld(unittest.TestCase):
    """G/H 3: a non-preset topology none of the family code has seen goes profile -> I2 -> (contract | refusal) with no source change
    (data only; no family module special-cases its names)."""

    def test_unseen_topology_profile_to_requirements(self):
        from v2 import world_planner as wpl
        from v2.families import base, registry
        fx = load(os.path.join(GH_FX, 'unseen-topology.json'))
        topo = fx['topology']
        digest = base.families_digest()
        self.assertEqual(wpl.topology_problems(topo), [])
        wp = wpl.to_world_profile(topo, profmod.builtin_profiles()['medium-mixed'], 'gh-unseen', 'arena-gh-unseen', '2026-11-04T09:00:00Z',
                                  producer='ops/factory/v2/tests/test_v2_generalization.py (SYNTHETIC)')
        self.assertEqual(iw.validate_profile(wp), [])
        self.assertEqual(wp['world']['source'], 'discovery')
        self.assertIsNone(wp['world']['generator'])
        names = {s['name'] for s in topo['services']} | {q['name'] for q in topo['queues']}
        src = ''
        for n in sorted(os.listdir(os.path.join(V2, 'families'))):
            if n.endswith('.py'):
                with open(os.path.join(V2, 'families', n)) as f:
                    src += f.read()
        self.assertEqual(sorted(n for n in names if re.search(r'\b%s\b' % re.escape(n), src)), [])   # no per-world code
        statuses = {}
        for fam, ad in sorted(registry.ADAPTERS.items()):
            with self.subTest(family=fam):
                req = family_requirements(ad, wp, None, None)
                statuses[fam] = req['status'] if req['status'] == 'REQUIREMENTS' else req['refusal']['class']
                assert_i2_or_quantified_refusal(self, ad, req, '%s unseen' % fam)
        self.assertEqual(len(statuses), 9)
        self.assertEqual(base.families_digest(), digest)                                         # no source changed
        sys.stderr.write('\nG/H 3 unseen topology I2: %s\n' % statuses)


@unittest.skipUnless(CW_READY, C_WHY + ' (and tests/families/worlds.py)')
class GH4NineFamilies(unittest.TestCase):
    """G/H 4: all nine adapters produce I2 or a quantified refusal on the small / large / unseen fixture worlds; holds apply only at
    authorization; with A integrated, every REQUIREMENTS cell compiles to a validated contract or a quantified refusal."""

    def test_nine_families(self):
        sys.path.insert(0, os.path.join(TESTS, 'families'))
        import worlds as W
        from v2.families import registry
        self.assertEqual(sorted(registry.ADAPTERS), ['F0%d' % i for i in range(1, 10)])
        cells = {}
        for name in W.NAMES:
            wp, m, ov = W.world_profile(name), W.world_measurement(name), W.world_overrides(name)
            for fam, ad in sorted(registry.ADAPTERS.items()):
                with self.subTest(family=fam, world=name):
                    req = family_requirements(ad, wp, m, ov)
                    assert_i2_or_quantified_refusal(self, ad, req, '%s %s' % (fam, name))
                    cells[(fam, name)] = (req, wp, m)
        for fam, ad in sorted(registry.ADAPTERS.items()):
            if ad.holds:
                why = ad.hold_problems({})
                self.assertTrue(why and all('AUTHORIZATION_REQUIRED' in w for w in why), fam)
        if not A_READY:
            return
        import contract_cli as cli
        from v2 import science_policy as scp
        out = {}
        for (fam, name), (req, wp, m) in sorted(cells.items()):
            if req['status'] != 'REQUIREMENTS':
                continue
            with self.subTest(family=fam, world=name, stage='contract'):
                r = cli.build_contract(wp, m, req, scp.default_policy(), GH_BOUNDS, gh_planning(fam, req), '2026-11-04T00:00:00Z',
                                       '2026-11-03T23:59:00Z', signer='G/H test (not a signer)',
                                       identity={'campaign_id': 'CAMP-V2-GH', 'cluster_uid': 'uid-gh'}, **ledger_kw(cli.build_contract))
                out[(fam, name)] = r['status']
                if r['status'] == 'CONTRACT':
                    self.assertEqual(i4.validate(r['contract']), [])
                    self.assertNotIn(r['contract']['acceptance']['tolerances']['sha256'], i4.V1_RECORD_SHAS)
                else:
                    self.assertTrue(r['refusal']['refusals'] and r['refusal']['class'])
        sys.stderr.write('\nG/H 4 contract stage: %s\n' % {'%s/%s' % k: v for k, v in sorted(out.items())})


def c_mem(sid, fam, svc, slot, onset, ttl, signal=None):
    import v2.compound as compound
    return {'step_id': sid, 'family': fam, 'target': {'service': svc, 'slot': slot}, '_onset': onset,
            'schedule': {'duration_s': int(ttl), 'clear': 'by_end'}, 'signal': signal or compound.DEFAULT_SIGNAL[fam],
            'fault_requirements': {'schema': common.schema('fault-requirements'), 'sha256': 'a' * 64}}


@unittest.skipUnless(D_READY, D_WHY)
class GH6Compounds(unittest.TestCase):
    """G/H 6: the generic N-member compound engine on a world no compound test uses: at least three pairs (including non-reference
    ones) and N = 3 compose or are refused, and every refusal names its binding constraint quantitatively."""

    @classmethod
    def setUpClass(cls):
        import v2.compound_spec as cs
        import v2.contract_builder as cb
        cls.cs, cls.N = cs, staticmethod(cb.num)
        cls.world = load(os.path.join(GH_FX, 'compound-world.json'))['world']
        cls.safety = {'ceilings': {k: cb.num(v, 'V1_REFERENCE', 'guard v4') for k, v in cb.GUARD_V4_CEILINGS.items()}}
        cls.profile = profmod.builtin_profiles()['small-dense']
        cls.timing = {}

    def spec(self, members, rel='independent', window=720.0, edges=None):
        t0 = min(m['_onset'] for m in members)
        ms = []
        for m in copy.deepcopy(members):
            m['schedule']['at_s'] = int(m.pop('_onset') - t0)
            ms.append(m)
        timing = {'observation_window_s': window, 'first_onset_s': t0}
        d = {'schema': self.cs.SCHEMA, 'spec_id': 'gh6', 'relationship': rel,
             'world_profile': {'schema': common.schema('world-profile', 2), 'sha256': 'b' * 64}, 'members': ms,
             'propagation_edges': edges or [], 'timing': {'tolerance_s': 2}, 'remediation': {'mode': False},
             'declared_at': '2026-11-04T10:00:00Z', 'declared_by': 'G/H test'}
        s = self.cs.declare(d, self.world, timing)
        return s, timing

    def inputs(self, sids, A=20.0, peak=1.6):
        N = self.N

        def member():
            return {'http_mult': N(5.0, 'ESTIMATE', 'model'), 'ops_per_entry': N(20.0, 'ESTIMATE', 'model'),
                    'amplification': {'family': {'n': 20, 'regime': 'small_dense', 'fault': N(1.5, 'MEASURED', 'gh'), 'removal': N(1.5, 'MEASURED', 'gh')}},
                    'baseline': {'op_sd_s': N(0.005, 'MEASURED', 'gh'), 'effect_s': N(0.48, 'MEASURED', 'gh'),
                                 'criterion_s': N(0.24, 'V1_REFERENCE', 'gh'), 'fault_sd_bound_s': N(0.0722, 'ESTIMATE', 'gh')},
                    'retry_per_load': N(0.2323, 'V1_REFERENCE', 'gh')}
        return {'world': {'sum_http_mult': N(A, 'ESTIMATE', 'model'), 'safe_peak_rps': N(peak, 'ESTIMATE', 'model')},
                'healthy': {'internal_realized_over_planned': N(1.005, 'MEASURED', 'gh')}, 'members': {s: member() for s in sids},
                'guard_reference': {'ingress_burst': N(1.478, 'V1_REFERENCE', 'gh'), 'ingress_quantum': N(0.15, 'V1_REFERENCE', 'gh'),
                                    'spans_per_request': N(3.6011, 'MEASURED', 'gh'), 'startup_equiv_s': N(687.82, 'V1_REFERENCE', 'gh'),
                                    'queue_depth': N(188.4, 'V1_REFERENCE', 'gh')}}

    def plan(self, members, **kw):
        s, timing = self.spec(members, **kw)
        self.assertEqual(self.cs.validate(s, timing), [], [m['family'] for m in members])
        r = self.cs.plan(s, timing, self.world, self.inputs([m['step_id'] for m in members]), self.safety, profile=self.profile)
        self.assertIn(r['verdict'], self.cs.VERDICTS)
        self.assertTrue(common.verify_stamp(r))
        b = r['binding']
        self.assertIn(b['class'], self.cs.CLASSES)
        self.assertTrue(b['constraint'] and b['detail'], b)
        if r['verdict'] == 'REFUSED':   # quantitative: a value against a limit, or the conflicting bounds
            self.assertTrue(any(isinstance(b.get(k), (int, float)) for k in ('value', 'limit', 'lam_lo', 'lam_hi')) or
                            re.search(r'\d', str(b['detail'])), b)
        return r

    def test_pairs_including_non_reference(self):
        pairs = {'F05+F09': [c_mem('a', 'F05', 'pay-api', 'd0', 120, 240), c_mem('b', 'F09', 'catalog', 'd0', 240, 240)],
                 'F08+F06': [c_mem('a', 'F08', 'jobworker', 'q0', 120, 240), c_mem('b', 'F06', 'report', None, 240, 240)],
                 'F03+F04': [c_mem('a', 'F03', 'notify', None, 120, 240), c_mem('b', 'F04', 'search', 'd0', 240, 240, 'latency')],
                 'F02+F09': [c_mem('a', 'F02', 'report', None, 120, 240), c_mem('b', 'F09', 'catalog', 'd0', 240, 240)]}
        out = {}
        for name, ms in pairs.items():
            with self.subTest(pair=name):
                r = self.plan(ms)
                out[name] = (r['verdict'], r['binding']['class'])
                self.assertEqual(r['n_members'], 2)
                self.assertEqual(r['composition']['rule'], 'additive')   # disjoint closures in this world
        self.assertGreaterEqual(len(out), 3)
        sys.stderr.write('\nG/H 6 pairs: %s\n' % out)

    def test_overlapping_independent_pair_refused_on_topology(self):
        r = self.plan([c_mem('a', 'F05', 'pay-api', 'd0', 120, 240), c_mem('b', 'F02', 'billing', None, 240, 240)])
        self.assertEqual((r['verdict'], r['binding']['class']), ('REFUSED', 'TOPOLOGY'), r['binding'])
        self.assertIn('redis-pay', json.dumps(r['topology']))

    def test_n3(self):
        r = self.plan([c_mem('a', 'F05', 'pay-api', 'd0', 120, 180), c_mem('b', 'F09', 'catalog', 'd0', 240, 240),
                       c_mem('c', 'F08', 'jobworker', 'q0', 420, 240)])
        self.assertEqual(r['n_members'], 3)
        self.assertEqual(len(r['topology']['pairwise']), 3)
        self.assertEqual(set(r['measurement_sufficiency']), {'a', 'b', 'c'})
        # past the joint-recovery window the same three are refused, quantitatively, on RECOVERY
        r = self.plan([c_mem('a', 'F05', 'pay-api', 'd0', 120, 180), c_mem('b', 'F09', 'catalog', 'd0', 240, 240),
                       c_mem('c', 'F08', 'jobworker', 'q0', 420, 290)])
        self.assertEqual((r['verdict'], r['binding']['class']), ('REFUSED', 'RECOVERY'))
        self.assertGreater(r['binding']['value'], r['binding']['limit'])


if __name__ == '__main__':
    unittest.main()
