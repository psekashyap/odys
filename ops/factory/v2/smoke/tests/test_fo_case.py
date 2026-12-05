"""Offline tests for the family adapters (adapters.py) and the one fault-only driver (fo_case.py) (stdlib unittest; no cluster, no
docker, no network, no real process).

  python3 -I -B -m unittest discover -s ops/factory/v2/smoke/tests -t ops/factory/v2/smoke

fixtures/templates/Fxx/ hold byte copies of the five configuration files of each sealed V1 template slot (F05 lr-case-p25, F07
lr-d4-p24, F08 lr-d4-p04, F09 lr-d4-p10; P000002) with a SHA256SUMS of exactly those files; fixtures/authority and fixtures/q01 are
byte copies of the pilot authorities and the C12 v2 / C13 v3 Q01 records (same sha256 as the V1 files). The fake release,
seed domain and ledger come from test_f06_smoke.Env.
"""
import copy
import io
import json
import os
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, HERE)
import test_f06_smoke as T  # noqa: E402
import f06_smoke as f  # noqa: E402
import adapters as A  # noqa: E402
import fo_case as FC  # noqa: E402
from v2 import remediation_check  # noqa: E402
from v2 import remediation_check_v2 as rcv2  # noqa: E402

FIX = os.path.join(HERE, 'fixtures')
TPL = {c: os.path.join(FIX, 'templates', c) for c in ('F05', 'F07', 'F08', 'F09')}
SLOT = {'redis': 'd0', 'minio': 'd0', 'kafka': 'q0', 'rabbitmq': 'q0'}
RUNNABLE = ('F05', 'F07', 'F08', 'F09')



# C2 (merge of factory-v2-adapters 27b09e8 onto the C0 split): the family-module part of that reviewed delta is a REQUEST to the
# family owners (families/f07.py C-F07, families/f08.py C-F08), not applied by the Family Lead. Until each owner lands it, these
# tests run the adapters with exactly the requested class data (27b09e8 F07Adapter / F08Adapter). Outside the tests an un-updated
# f07/f08 module is REFUSED (base catalogue_problems fails closed on an executed restart_workload under catalogue v1). Delete an
# entry when its module carries it (test_c2_requests_still_pending lists what is outstanding).
C2_REQUESTS = {
    'F07': {'remediation': {'action': 'restart_workload', 'execute': False, 'reason': A.OBSERVE_ONLY_REASON}, 'catalogue': 'v2', 'restart_workload': True},
    'F08': {'remediation': {'action': 'restart_workload', 'execute': False, 'reason': A.OBSERVE_ONLY_REASON}, 'catalogue': 'v2', 'restart_workload': True},
}
_C2_PATCHES = []


def setUpModule():
    for code, attrs in C2_REQUESTS.items():
        cls = type(A.ADAPTERS[code])
        for k, v in attrs.items():
            if getattr(cls, k, None) != v:
                p = mock.patch.object(cls, k, v)
                p.start()
                _C2_PATCHES.append((code, k, p))


def tearDownModule():
    while _C2_PATCHES:
        _C2_PATCHES.pop()[2].stop()


class TestC2Requests(unittest.TestCase):
    def test_c2_requests_still_pending(self):
        """Not a failure: the outstanding family-owner requests of the C2 merge (empty once f07.py / f08.py carry them)."""
        pending = sorted('%s.%s' % (c, k) for c, k, _ in _C2_PATCHES)
        self.assertTrue(set(pending) <= {'%s.%s' % (c, k) for c, a in C2_REQUESTS.items() for k in a}, pending)


class patch_a:
    """mock.patch.object on the defining module families.base AND on the adapters shim (C0 split): the moved code reads its module
    globals from families.base; the tests read them through the shim."""

    def __init__(self, name, value):
        self.ps = [mock.patch.object(A.base, name, value), mock.patch.object(A, name, value)]

    def start(self):
        for p in self.ps:
            p.start()
        return self

    def stop(self):
        for p in reversed(self.ps):
            p.stop()

    def __enter__(self):
        return self.start()

    def __exit__(self, *exc):
        self.stop()


def fake_target(code, seed, eligible=2, milli=900, verdict='ELIGIBLE', service_count=None, rung=None):
    ad = A.ADAPTERS[code]
    t = T.fake_target(seed, eligible=eligible, milli=milli, verdict=verdict)
    for x in t['eligible_targets']:
        x['slot'] = SLOT[ad.target_kind]
    t['first_eligible_target'] = t['eligible_targets'][0] if eligible else None
    params = f.load(os.path.join(TPL[code], 'plan', 'targets.json'))['episode']['faults'][ad.actuator]['params']
    t.update(actuator_id=ad.actuator, fault_family=ad.family, rung=rung or params, target_rule='RULE',
             service_count=19 if service_count is None else service_count)
    return t


class FamEnv(T.Env):
    """test_f06_smoke.Env plus world-judge in the fake release, fixture authorities / Q01 records and a reports dir."""

    def setUp(self):
        super().setUp()
        bin_dir = os.path.join(self.rel, 'out-a', 'bin')
        p = os.path.join(bin_dir, 'world-judge')
        with open(p, 'wb') as fh:
            fh.write(T.go_blob() + b'world-judge')
        man_path = os.path.join(self.rel, 'RELEASE-MANIFEST.json')
        man = f.load(man_path)
        man['binaries_sha256']['world-judge'] = f.sha_file(p)
        with open(os.path.join(self.rel, 'out-a', 'SHA256-bin.txt'), 'w') as fh:
            for b, h in man['binaries_sha256'].items():
                fh.write('%s  %s\n' % (h, b))
        raw = json.dumps(man).encode()
        with open(man_path, 'wb') as fh:
            fh.write(raw)
        with open(man_path + '.sha256', 'w') as fh:
            fh.write('%s  RELEASE-MANIFEST.json\n' % f.sha_bytes(raw))
        b = copy.deepcopy(A.BINDINGS)
        b['C12']['q01']['path'] = os.path.join(FIX, 'q01', 'C12.json')
        b['C13']['q01']['path'] = os.path.join(FIX, 'q01', 'C13.json')
        self.more = [patch_a('BINDINGS', b)]
        for c in RUNNABLE:
            self.more.append(mock.patch.object(A.ADAPTERS[c], 'authority', os.path.join(FIX, 'authority', c + '.json')))
        for x in self.more:
            x.start()
        os.makedirs(os.path.join(self.v2, 'reports'))
        self.diag_calls = []
        # the fake release is an r2-like one (its arena-gate carries catalogue v2); rel_v1 is a 2244f-like copy without it
        import shutil
        self.rel_v1 = os.path.join(self.v2, 'release', 'fake-v1')
        shutil.copytree(self.rel, self.rel_v1)
        self.set_bin(self.rel, 'arena-gate', T.go_blob() + b'arena-gate ' + b' '.join(A.CATALOGUE_V2_MARKERS))
        self.set_bin(self.rel, 'quiescence-eval', T.go_blob() + b'quiescence-eval -contract ' + A.Q01_CONTRACT_MARKER)   # an r3-like quiescence-eval (-contract)
        # the mode-true basis (B-1 delta review MAJOR-1): (a) a NO BLOCKER delta review pinned by sha, (b) the r4 A3 adoption GO
        self.real_basis = (A.MODE_TRUE_REVIEW, A.ADOPTION_GO, A.ADOPTION_RECORD)
        os.makedirs(os.path.join(self.v2, 'approved'))
        rp = os.path.join(self.v2, 'reports', 'REVIEW-FO-CASE-B1-CATALOGUE-V2-c7e5c0e.md')
        with open(rp, 'w') as fh:
            fh.write('VERDICT: NO BLOCKER\n\n# delta review\n')
        rv = (rp, f.sha_file(rp), 'delta review')
        go, rec = os.path.join(self.v2, 'approved', 'GO-ADOPT-V2-SC-1-r4.json'), os.path.join(self.v2, 'approved', 'V2-SC-1-r4.md')
        for x in (patch_a('MODE_TRUE_REVIEW', rv), patch_a('ADOPTION_GO', go), patch_a('ADOPTION_RECORD', rec)):
            x.start()
            self.more.append(x)
        self.adopt()

    def adopt(self, **over):
        """Write the r4 record and its A3 GO (0444), as the operator-approved adoption would; over replaces GO fields."""
        rec, go = A.ADOPTION_RECORD, A.ADOPTION_GO
        for path in (rec, go):
            if os.path.exists(path):
                os.chmod(path, 0o644)
                os.remove(path)
        with open(rec, 'w') as fh:
            fh.write('# V2-SC-1 r4 (adopted)\nA3: catalogue v2 observe-only\n')
        os.chmod(rec, 0o444)
        g = {'schema': A.ADOPTION_SCHEMA, 'go': A.ADOPTION_GO_ID, 'approved_by': 'P Operator', 'nature': 'OPERATOR',
             'decisions': {'A3': {'adopt': 'remediation catalogue v2', 'record': {'path': rec, 'sha256': f.sha_file(rec)},
                                  'remediation_catalogue': {'version': A.CATALOGUES['v2']['version'], 'digest': A.CATALOGUES['v2']['digest']}}},
             'reviews': [{'path': A.MODE_TRUE_REVIEW[0], 'sha256': A.MODE_TRUE_REVIEW[1]}]}
        g.update(over)
        with open(go, 'w') as fh:
            json.dump(g, fh)
        os.chmod(go, 0o444)

    def ledger_for(self, rev):
        from v2 import seeds
        return seeds.Ledger(self.v2, seeds.candidate_domain(generator_sha256=rev), {'ranges': [], 'seeds': {}})

    def set_bin(self, rel, name, data):
        p = os.path.join(rel, 'out-a', 'bin', name)
        with open(p, 'wb') as fh:
            fh.write(data)
        man_path = os.path.join(rel, 'RELEASE-MANIFEST.json')
        man = f.load(man_path)
        man['binaries_sha256'][name] = f.sha_file(p)
        with open(os.path.join(rel, 'out-a', 'SHA256-bin.txt'), 'w') as fh:
            for b, h in man['binaries_sha256'].items():
                fh.write('%s  %s\n' % (h, b))
        raw = json.dumps(man).encode()
        with open(man_path, 'wb') as fh:
            fh.write(raw)
        with open(man_path + '.sha256', 'w') as fh:
            fh.write('%s  RELEASE-MANIFEST.json\n' % f.sha_bytes(raw))

    def tearDown(self):
        for x in self.more:
            x.stop()
        super().tearDown()

    def review(self, *a):
        pass  # the restart-review file gate is gone (release review 938618dea665 r1 B-1): mode true for F07/F08 = catalogue v2 only

    def frunner(self, code, fn=None):
        def run(argv, stdin, env):
            seed = int(argv[argv.index('-seed') + 1])
            self.calls.append((argv, json.loads(stdin), env))
            return 0, json.dumps(fn(seed) if fn else fake_target(code, seed)), ''
        return run

    def diag(self, argv, env):
        self.diag_calls.append(argv)
        return 0, json.dumps({'judgment': {'world_bundle_sha256': 'c' * 64}, 'slots': {'svc-007': {'queues': {'q0': 'queue-009'}}}}), ''

    def contract_file(self):
        """A SYNTHETIC frozen I4 contract (iface contract example re-pointed at a SYNTHETIC compiled tolerances record, re-stamped):
        the plan binds it by sha256 and scientific_sha256; Q01 and queue admission are mocked processes."""
        path = os.path.join(self.v2, 'SYNTHETIC-CONTRACT.json')
        if not os.path.exists(path):
            from v2 import common
            from v2.iface import contract as ic
            tol = os.path.join(self.v2, 'SYNTHETIC-Q01-TOLERANCES.json')
            with open(tol, 'w') as fh:
                json.dump({'schema': 'arena.d9.q01-tolerances.v4', 'synthetic': 'test-only compiled record'}, fh)
            c = {k: v for k, v in ic.example().items() if k not in ('content_sha256',)}
            c['acceptance'] = dict(c['acceptance'], tolerances=dict(c['acceptance']['tolerances'], path=tol, sha256=f.sha_file(tol)))
            c['scientific_sha256'] = ic.scientific_sha256(c)
            with open(path, 'w') as fh:
                json.dump(common.stamp(c), fh)
        return path

    def fbuild(self, code, fn=None, template=None, sums=None, release=None, catalogue=None, contract='auto'):
        tpl = template or TPL[code]
        if contract == 'auto':
            contract = self.contract_file()   # every fo-case family: the governing Q01 record is the contract's
        return A.ADAPTERS[code].build(release_root=release or self.rel, domain_path=self.domain_path, now='2026-11-03T00:00:00Z', template=tpl,
                                      target_runner=self.frunner(code, fn), diag_runner=self.diag, ledger=self.ledger, catalogue=catalogue,
                                      sums_sha256=sums or f.sha_file(os.path.join(tpl, 'SHA256SUMS')), contract=contract)


def M(code):
    return A.ADAPTERS[code].module()


class TestRegistry(unittest.TestCase):
    def test_every_family_has_an_adapter_and_f01_f04_holds_are_at_authorization(self):
        """F01-F04: no blanket NO_Q01 planning refusal; each family's hold / standard is declared and enforced at AUTHORIZATION
        (AUTHORIZATION_REQUIRED). A family without a fo-case live path yet refuses the fo-case plan with that executor reason."""
        self.assertEqual(sorted(A.ADAPTERS), ['F0%d' % i for i in range(1, 10)])
        legacy = {'F01': 'PV-F01V-1', 'F02': 'af6da589', 'F03': 'U123', 'F04': 'never qualified'}
        for c in ('F01', 'F02', 'F03', 'F04'):
            ad = A.ADAPTERS[c]
            if ad.refusal:
                with self.assertRaises(f.Refused):
                    ad.build()
            if ad.holds:  # a delivered family module: the hold, never a planning refusal
                why = ad.hold_problems({})
                self.assertGreaterEqual(len(why), len(ad.holds), c)
                for h in ad.holds:
                    self.assertTrue(any(h['id'] in x for x in why), (c, h['id']))
                self.assertTrue(all(x.startswith('AUTHORIZATION_REQUIRED') for x in why), c)
                sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), 'tests', 'families'))
                import worlds as W
                rec = ad.requirements(W.world_profile('small'), W.world_measurement('small'), W.world_overrides('small'))
                self.assertIn(rec['status'], ('REQUIREMENTS', 'REFUSED'), c)  # planning yields I2; the hold is never the refusal
                self.assertEqual([h['id'] for h in rec['holds']], [h['id'] for h in ad.holds], c)
            else:  # not yet delivered: today's legacy refusal text
                self.assertIn(legacy[c], ad.refusal, c)
        for c in ('F05', 'F06', 'F07', 'F08', 'F09'):
            self.assertIsNone(A.ADAPTERS[c].refusal)

    def test_bindings_follow_v2_sc_1(self):
        # the V1 records are V1_REFERENCE labels only; the governing Q01 record of a fo-case plan is the contract's compiled record
        for c in ('F05', 'F06', 'F09'):
            self.assertEqual(A.ADAPTERS[c].binding, 'C12')
            self.assertEqual(A.ADAPTERS[c].v1_q01_reference()['sha256'], 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b')
            self.assertFalse(A.ADAPTERS[c].v1_q01_reference()['governing'])
        for c in ('F07', 'F08'):
            self.assertEqual(A.ADAPTERS[c].binding, 'C13')
            self.assertEqual(A.ADAPTERS[c].v1_q01_reference()['sha256'], '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5')
        for c in ('F05', 'F07', 'F08', 'F09'):
            self.assertIsNone(A.ADAPTERS[c].q01()['sha256'])
        for c in ('C12', 'C13'):
            self.assertEqual(f.sha_file(os.path.join(FIX, 'q01', c + '.json')), A.BINDINGS[c]['q01']['sha256'])

    def test_remediation_expectations_follow_the_catalogue(self):
        for c in ('F05', 'F06', 'F07', 'F08', 'F09'):
            ad = A.ADAPTERS[c]
            self.assertEqual(ad.remediation['action'], remediation_check.CATALOGUE[ad.actuator], c)
            self.assertEqual(ad.restart_workload, ad.remediation['action'] == 'restart_workload')
            self.assertEqual(ad.catalogue, 'v2' if ad.restart_workload else 'v1', c)
            if ad.catalogue == 'v2':  # observe-only under v2 (remediation_check_v2.OBSERVE_ONLY)
                self.assertIn(ad.actuator, rcv2.OBSERVE_ONLY[rcv2.CATALOGUE_VERSION_V2])
                self.assertEqual(ad.remediation, {'action': 'restart_workload', 'execute': False, 'reason': rcv2.OBSERVE_ONLY_REASON})
            else:
                self.assertEqual(ad.remediation['execute'], ad.remediation['action'] == 'rollout_undo')
        self.assertEqual(f.sha_file(os.path.join(os.path.dirname(os.path.dirname(f.__file__)), 'remediation_check_v2.py')), A.CATALOGUES['v2']['checker'][2])
        self.assertEqual(A.CATALOGUES['v1']['digest'], f.REMEDIATION_CATALOGUE_DIGEST)
        b = json.dumps({'version': rcv2.CATALOGUE_VERSION_V2, 'entries': [dict({'actuator_id': k, 'action': v}, **({'observe_only': True} if k in rcv2.OBSERVE_ONLY[rcv2.CATALOGUE_VERSION_V2] else {}))
                                                                           for k, v in sorted(rcv2.CATALOGUE.items())]}, separators=(',', ':')).encode()
        self.assertEqual(f.sha_bytes(b), A.CATALOGUES['v2']['digest'])

    def test_provider_queue_and_driver_data(self):
        self.assertIsNone(A.ADAPTERS['F05'].provider_opt_in)
        for c in ('F07', 'F08', 'F09'):
            self.assertEqual(A.ADAPTERS[c].provider_opt_in, {'actuator': A.ADAPTERS[c].actuator, 'qualify_operator': 'p-operator'})
        self.assertEqual({c: (A.ADAPTERS[c].queue_admission or {}).get('rules') for c in RUNNABLE},
                         {'F05': None, 'F07': 'K0-K7', 'F08': 'R0-R5', 'F09': None})
        for key, (rel, pin) in A.GATE_A_DRIVERS.items():
            self.assertEqual(f.sha_file(os.path.join(f.REPO, rel)), pin, key)
        self.assertEqual(f.sha_file(os.path.join(f.REPO, A.QUEUE_EFFECT_TOOL)), A.QUEUE_EFFECT_SHA)
        for c in RUNNABLE:
            self.assertEqual(f.sha_file(os.path.join(FIX, 'authority', c + '.json')), A.ADAPTERS[c].authority_sha256)

    @unittest.skipUnless(all(os.path.isdir(A.ADAPTERS[c].template) for c in RUNNABLE), 'sealed V1 templates not on this host')
    def test_host_templates_are_the_pinned_sealed_slots(self):
        for c in RUNNABLE:
            ad = A.ADAPTERS[c]
            tpl, sums = ad.load_template(ad.template)
            self.assertEqual(sums, ad.template_sums_sha256)
            for rel in A.TEMPLATE_FILES:
                self.assertEqual(f.sha_file(os.path.join(ad.template, rel)), f.sha_file(os.path.join(TPL[c], rel)), (c, rel))


    @unittest.skipUnless(os.path.isdir(os.path.join(A.ROOTS, 'lr-d4-p14')), 'sealed V1 roots not on this host')
    def test_guard_floor_rule_reproduces_the_five_v1_template_values(self):
        import base64
        import glob
        for c, root in (('F06', 'lr-d4-p14'), ('F05', 'lr-case-p25'), ('F07', 'lr-d4-p24'), ('F08', 'lr-d4-p04'), ('F09', 'lr-d4-p10')):
            counts = []
            for slot in ('P000001', 'P000002'):
                st = os.path.join(A.ROOTS, root, 'episodes', slot)
                (art,) = glob.glob(os.path.join(st, 'run', 'world-artifacts', 'worlds', 'materialized-*.json'))
                files = {k: base64.b64decode(v).decode() for k, v in f.load(art)['WorldFiles'].items()}
                n = A.runtime_containers(files)
                self.assertEqual(n, len(json.loads(files['world.json'])['services']) + 2, (root, slot))
                counts.append(n)
            st = os.path.join(A.ROOTS, root, 'episodes', 'P000002')
            for rel in ('config/RUNNER.json', 'gate-a/config/RUNNER.json'):
                self.assertEqual(f.load(os.path.join(st, rel))['min_running_containers'], min(counts), (c, rel))


class TestPlans(FamEnv):
    def test_f05_plan(self):
        p = self.fbuild('F05')['plan']
        self.assertEqual(p['blockers'], [])
        self.assertEqual((p['actuator'], p['family_code'], p['seed_record']['grant_id']), ('F-REDIS-LATENCY', 'F05', 'v2-fo-f05-1'))
        self.assertEqual(p['q01_tolerances']['sha256'], f.sha_file(p['q01_tolerances']['path']))   # the contract's compiled record
        self.assertNotEqual(p['q01_tolerances']['sha256'], A.BINDINGS['C12']['q01']['sha256'])
        self.assertEqual(p['v1_reference']['q01']['sha256'], A.BINDINGS['C12']['q01']['sha256'])
        files = {k[len(p['episode']['smoke_dir']) + 1:]: json.loads(v) for k, v in self.fbuild('F05')['files'].items()}
        self.assertNotIn('episodes/S000001/gate-a/config/BAD-DEPLOY-ALLOWANCE.json', files)
        tg = files['episodes/S000001/plan/targets.json']
        self.assertEqual(tg['episode']['faults']['F-REDIS-LATENCY'], {'params': {'latency_ms': 400}, 'ref': 'target/s000001', 'service': 'svc-007', 'slot': 'd0'})
        self.assertEqual(tg['targets']['target/s000001']['kind'], 'redis')
        q = files['episodes/S000001/gate-a/config/QUAL-DRIVER.json']
        self.assertEqual((q['target_slot'], q['candidate_revision'], q['provider_opt_in']), ('d0', T.REV, False))
        rc = files['episodes/S000001/gate-a/config/RUNNER.json']
        self.assertTrue(rc['experiment_argv'][2].endswith('/qual_driver_v5.py'))
        self.assertNotIn('bad_deploy_allow', rc)
        self.assertEqual(rc['experiment_env'][f.REMEDIATION_ENV], '')
        self.assertIn('-target-slot d0', ' '.join(M('F05').q01_argv(p)))
        checks = {r['check']: r for r in p['conformance']}
        self.assertIn('Q01 (contract-compiled record, F05 binding)', checks)
        self.assertEqual(checks['F07/F08 queue admission']['status'], 'NOT_APPLICABLE (F05)')
        self.assertIn('NOT_SUPPORTED', checks['remediation NOT_SUPPORTED (catalogue none)']['status'])
        self.assertNotIn('provider opt-in (IMPLEMENTED_UNVERIFIED actuator)', checks)
        self.assertEqual(M('F05').gate_a_go(p, 'a', 'o', 'r')['step'], 'V2-FO-F05-S000001-GATE-A')
        self.assertNotIn('provider_actuator', M('F05').gate_a_go(p, 'a', 'o', 'r'))
        self.assertNotIn('queue-admission', [s[0] for s in M('F05').steps(p)])
        argv = self.calls[0][0]
        self.assertEqual(argv[argv.index('-family') + 1], 'REDIS_SLOW')
        self.assertEqual(argv[argv.index('-authority') + 1], A.ADAPTERS['F05'].authority)
        self.assertEqual(self.diag_calls, [])

    def test_f09_plan_provider_opt_in(self):
        p = self.fbuild('F09')['plan']
        self.assertEqual(p['blockers'], [])
        go = M('F09').gate_a_go(p, 'a', 'o', 'r')
        self.assertEqual((go['provider_actuator'], go['provider_qualify_operator']), ('F-MINIO-LATENCY', 'p-operator'))
        rc = M('F09').episode_runner_config(p, 'l', 'r')
        self.assertEqual(rc['min_running_containers'], 21)
        self.assertNotIn('bad_deploy_allow', rc)
        self.assertEqual(rc['experiment_env']['ARENA_D9_ALLOW_PROVIDER_UNVERIFIED'], '')  # no production context in the V2 stage form
        self.assertEqual(rc['experiment_env'][f.REMEDIATION_ENV], 'true')
        self.assertEqual(M('F09').launch_config(p)['roots'][0], {'actuator': 'F-MINIO-LATENCY', 'kind': 'minio', 'service': 'svc-007', 'slot': 'd0',
                                                         'params': {'latency_ms': 300}})
        checks = {r['check'] for r in p['conformance']}
        self.assertIn('provider opt-in (IMPLEMENTED_UNVERIFIED actuator)', checks)
        changed = {(c['file'], c['field']) for c in p['changed_fields']}
        self.assertIn(('config/RUNNER.json (episode; written at E2 start)', 'experiment_env.ARENA_D9_ALLOW_PROVIDER_UNVERIFIED'), changed)
        self.assertIn(('gate-a/config/OPERATOR-GO.json (written at Gate-A start)', 'step'), changed)

    def test_queue_family_without_a_contract_is_blocked(self):
        b = self.fbuild('F07', contract=None)
        self.assertTrue(any(x.startswith('QUEUE_ADMISSION_CONTRACT') for x in b['plan']['blockers']), b['plan']['blockers'])
        self.assertTrue(A.ADAPTERS['F07'].queue_admission_problems(b['plan']))
        p = self.fbuild('F07')['plan']
        self.assertEqual(A.ADAPTERS['F07'].queue_admission_problems(p), [])
        self.assertTrue(A.ADAPTERS['F07'].queue_admission_problems(dict(p, contract=dict(p['contract'], sha256='0' * 64))))
        self.assertEqual(A.ADAPTERS['F05'].queue_admission_problems(self.fbuild('F05')['plan']), [])

    def test_f07_plan_catalogue_v2_topic_and_queue_admission(self):
        b = self.fbuild('F07')
        p = b['plan']
        self.assertEqual(p['blockers'], [])
        self.assertEqual((p['remediation_catalogue']['version'], p['remediation_catalogue_digest']), ('arena.remediation-catalogue.v2', A.CATALOGUES['v2']['digest']))
        self.assertEqual(p['remediation_expectation'], {'action': 'restart_workload', 'execute': False, 'reason': 'OBSERVE_ONLY_EVIDENCE_PRESERVING'})
        self.assertEqual(p['target']['topic'], 'queue-009')
        self.assertEqual(len(self.diag_calls), 1)
        self.assertNotEqual(p['q01_tolerances']['sha256'], A.BINDINGS['C13']['q01']['sha256'])
        mod = M('F07')
        steps = [x[0] for x in mod.steps(p)]
        self.assertEqual(steps[steps.index('q01') + 1], 'queue-admission')
        self.assertEqual(steps[steps.index('episode.seal') + 1], 'target-identity')
        qa = [x for x in mod.steps(p) if x[0] == 'queue-admission'][0]
        self.assertNotIn('lr_queue_effect_evidence.py', ' '.join(qa[3]['argv']))   # the V1 tool never runs for V2
        self.assertEqual(qa[3]['argv'][3:5], [os.path.join(f.REPO, A.QUEUE_ADMISSION_ENTRY), 'queue-admission'])
        self.assertEqual(qa[3]['argv'][qa[3]['argv'].index('--contract') + 1], p['contract']['path'])
        self.assertNotIn(A.BINDINGS['C13']['q01']['path'], qa[3]['argv'])                # no V1 record either
        self.assertNotIn('queue_effect', p['checks_toolchain'])
        self.assertEqual(p['queue_admission']['entry']['evaluator_sha256'], A.evaluator_digest())
        self.assertEqual(p['contract']['sha256'], f.sha_file(p['contract']['path']))
        rr = [x for x in mod.steps(p) if x[0] == 'remediation-check'][0][3]['argv']
        self.assertTrue(rr[3].endswith('/remediation_check_v2.py'))
        self.assertEqual(rr[rr.index('--catalogue-version') + 1], 'arena.remediation-catalogue.v2')
        self.assertEqual(rr[rr.index('--catalogue-digest') + 1], A.CATALOGUES['v2']['digest'])
        self.assertEqual(p['checks_toolchain']['remediation_check_v2']['sha256'], A.CATALOGUES['v2']['checker'][2])
        self.assertEqual(p['checks_toolchain']['remediation_check']['sha256'], A.CATALOGUES['v1']['checker'][2])  # the reviewed v1 copy stays pinned
        checks = {r['check']: r for r in p['conformance']}
        for c in ('F07/F08 queue admission', 'R-REM-1 v2 (1a/1b/1f + observe-only + mode)', 'remediation observe-only (catalogue v2)',
                  'target identity across the effect window (no TARGET_REPLACED)'):
            self.assertEqual(checks[c]['status'], 'RUN', c)
        files = {k[len(p['episode']['smoke_dir']) + 1:]: json.loads(v) for k, v in b['files'].items()}
        self.assertEqual(files['episodes/S000001/plan/targets.json']['targets']['target/s000001']['topic'], 'queue-009')
        self.assertEqual(files['episodes/S000001/gate-a/config/QUAL-DRIVER.json']['target_topic'], 'queue-009')

    def test_catalogue_env_is_e2_only_and_gate_a_clears_it(self):
        for c, want in (('F07', 'arena.remediation-catalogue.v2'), ('F08', 'arena.remediation-catalogue.v2'), ('F05', None), ('F09', None)):
            b = self.fbuild(c)
            p = b['plan']
            g = json.loads(b['files'][os.path.join(p['episode']['gate_a_dir'], 'config', 'RUNNER.json')])
            self.assertEqual((g['experiment_env'][A.ENV_CATALOGUE], g['experiment_env'][f.REMEDIATION_ENV]), ('', ''), c)
            e = M(c).episode_runner_config(p, 'l', 'r')['experiment_env']
            self.assertEqual((e.get(A.ENV_CATALOGUE), e[f.REMEDIATION_ENV]), (want, 'true'), c)
            self.assertEqual(A.ADAPTERS[c].live_problems(p, b), [], c)
        mod = M('F07')
        p = self.fbuild('F07')['plan']
        orig = mod.episode_runner_config
        with mock.patch.object(mod, 'episode_runner_config', lambda pl, a, r: dict(orig(pl, a, r), experiment_env={f.REMEDIATION_ENV: 'true'})):
            with mock.patch.object(A.ADAPTERS['F07'], 'module', lambda: mod):
                self.assertTrue(any('catalogue env' in x for x in A.ADAPTERS['F07'].live_problems(p, self.fbuild('F07'))))

    def test_mode_true_refused_under_v1_and_on_a_release_without_v2(self):
        for c in ('F07', 'F08'):
            with self.assertRaises(f.Refused) as cm:
                self.fbuild(c, catalogue='v1')
            self.assertIn('refused: a restart_workload family runs mode true only under the observe-only catalogue v2', str(cm.exception))
            with self.assertRaises(f.Refused) as cm:
                self.fbuild(c, release=self.rel_v1)
            self.assertIn('catalogue v2 is refused on this release', str(cm.exception))
        self.assertEqual(self.fbuild('F05', release=self.rel_v1)['plan']['remediation_catalogue']['version'], 'arena.remediation-catalogue.v1')
        with self.assertRaises(f.Refused) as cm:  # MINOR-4: --catalogue may only name the adapter's own
            self.fbuild('F05', catalogue='v2')
        self.assertIn("is not the F05 adapter's own catalogue v1", str(cm.exception))
        self.assertFalse(A.release_supports_catalogue_v2(os.path.join(self.rel_v1, 'out-a', 'bin', 'arena-gate')))
        self.assertTrue(A.release_supports_catalogue_v2(os.path.join(self.rel, 'out-a', 'bin', 'arena-gate')))

    def test_mode_true_basis_needs_the_no_blocker_review_and_the_r4_adoption_go(self):
        self.assertEqual(self.fbuild('F07')['plan']['blockers'], [])
        rec = self.fbuild('F08')['plan']['remediation_catalogue']['mode_true_basis']
        self.assertEqual((rec['problems'], rec['adoption_go']['present'], [c['pinned_sha256'][:8] for c in rec['context']]), ([], True, ['f6d3953e', '86342c35']))
        cases = {
            'GO missing': lambda: (os.chmod(A.ADOPTION_GO, 0o644), os.remove(A.ADOPTION_GO)),
            'GO writable': lambda: os.chmod(A.ADOPTION_GO, 0o644),
            'wrong go id': lambda: self.adopt(go='ADOPT-V2-SC-1-r3'),
            'no operator': lambda: self.adopt(approved_by=' '),
            'review not named': lambda: self.adopt(reviews=[]),
            'v1 catalogue': lambda: self.adopt(decisions={'A3': {'record': {'path': A.ADOPTION_RECORD, 'sha256': f.sha_file(A.ADOPTION_RECORD)},
                                                                 'remediation_catalogue': {'version': A.CATALOGUES['v1']['version'], 'digest': A.CATALOGUES['v1']['digest']}}}),
            'record sha': lambda: self.adopt(decisions={'A3': {'record': {'path': A.ADOPTION_RECORD, 'sha256': '0' * 64},
                                                               'remediation_catalogue': {'version': A.CATALOGUES['v2']['version'], 'digest': A.CATALOGUES['v2']['digest']}}}),
        }
        for name, mutate in cases.items():
            self.adopt()
            mutate()
            b = self.fbuild('F07')['plan']['blockers']
            self.assertTrue(any('mode-true basis (b)' in x for x in b), (name, b))
            with self.assertRaises(f.Refused, msg=name):
                M('F07').write_plan(self.fbuild('F07'), self.ledger)
        self.adopt()
        with open(A.MODE_TRUE_REVIEW[0], 'w') as fh:  # (a) a BLOCKER review (or any other bytes) is not the basis
            fh.write('VERDICT: BLOCKER\n')
        self.assertTrue(any('mode-true basis (a)' in x for x in self.fbuild('F07')['plan']['blockers']))
        with patch_a('MODE_TRUE_REVIEW', (A.MODE_TRUE_REVIEW[0], f.sha_file(A.MODE_TRUE_REVIEW[0]), 'x')):
            self.assertTrue(any('first line' in x for x in self.fbuild('F07')['plan']['blockers']))
        self.assertEqual(self.fbuild('F05')['plan']['blockers'], [])  # v1 families do not depend on it

    @unittest.skipUnless(os.path.isdir(os.path.join(f.RELEASE_ROOT, '938618dea665')) and os.path.isdir(A.ADAPTERS['F07'].template), 'r2 release / V1 templates absent')
    def test_plan_against_the_r2_release_dir(self):
        """The real r2 release (938618dea665): its factory-target / world-judge, read-only; the real 2244f release refuses catalogue v2."""
        with patch_a('BINDINGS', A.BINDINGS), mock.patch.object(A.ADAPTERS['F07'], 'authority', A.F07Adapter.authority):
            with patch_a('MODE_TRUE_REVIEW', self.real_basis[0]), patch_a('ADOPTION_GO', self.real_basis[1]), \
                    patch_a('ADOPTION_RECORD', self.real_basis[2]):
                b = A.ADAPTERS['F07'].build(release_root=os.path.join(f.RELEASE_ROOT, '938618dea665'), now='2026-11-04T00:00:00Z', ledger=self.ledger_for('938618dea665860309261555e15a1c6b92525725'))
                p = b['plan']
                self.assertEqual((p['revision'], p['remediation_catalogue']['version']), ('938618dea665860309261555e15a1c6b92525725', 'arena.remediation-catalogue.v2'))
                self.assertEqual(p['guard_floor']['value'], p['v2_target']['service_count'] + 2)
                self.assertTrue(p['target']['topic'])
                if not os.path.isfile(self.real_basis[1]):  # today: catalogue v2 not adopted -> a blocker (plan not writable)
                    self.assertTrue(any('catalogue v2 is not adopted' in x for x in p['blockers']))
                with self.assertRaises(f.Refused):
                    A.ADAPTERS['F07'].build(release_root=os.path.join(f.RELEASE_ROOT, '2244f550623d'), ledger=self.ledger_for('2244f550623df01d5323721e8373bb21c92ad8f6'))

    def test_f07_topic_bundle_mismatch_refuses(self):
        self.diag = lambda argv, env: (0, json.dumps({'judgment': {'world_bundle_sha256': 'e' * 64}, 'slots': {}}), '')
        with self.assertRaises(f.Refused):
            self.fbuild('F07')

    def test_f08_plan(self):
        self.review()
        p = self.fbuild('F08')['plan']
        self.assertEqual(p['blockers'], [])
        self.assertEqual(p['queue_admission']['rules'], 'R0-R5')
        self.assertIsNone(p['target']['topic'])
        self.assertEqual(self.diag_calls, [])
        self.assertEqual(p['remediation_expectation'], {'action': 'restart_workload', 'execute': False, 'reason': 'OBSERVE_ONLY_EVIDENCE_PRESERVING'})
        self.assertEqual(p['remediation_catalogue']['version'], 'arena.remediation-catalogue.v2')

    def test_guard_floor_is_derived_applied_and_refused_when_different(self):
        b = self.fbuild('F09', fn=lambda seed: fake_target('F09', seed, service_count=31))
        p = b['plan']
        self.assertEqual((p['guard_floor']['value'], p['guard_floor']['provenance'], p['guard_floor']['v1_template_value']), (33, 'DERIVED', 18))
        self.assertEqual(p['guard_floor']['inputs']['service_count'], {'value': 31, 'provenance': 'MEASURED', 'source': 'release factory-target service_count of the plan world'})
        g = os.path.join(p['episode']['gate_a_dir'], 'config', 'RUNNER.json')
        self.assertEqual(json.loads(b['files'][g])['min_running_containers'], 33)
        self.assertEqual(M('F09').episode_runner_config(p, 'l', 'r')['min_running_containers'], 33)
        changed = {(c['file'], c['field']): c for c in p['changed_fields']}
        self.assertEqual((changed[('gate-a/config/RUNNER.json', 'min_running_containers')]['v1'], changed[('gate-a/config/RUNNER.json', 'min_running_containers')]['v2']), (18, 33))
        self.assertIn('guard running-container floor (derived)', {r['check'] for r in p['conformance']})
        real = A.guard_floor
        with patch_a('guard_floor', lambda sc, tv: dict(real(sc, tv), value=sc + 1)):  # any other value is refused
            with self.assertRaises(f.Refused) as cm:
                self.fbuild('F09')
        self.assertIn('GUARD_FLOOR', str(cm.exception))
        self.assertTrue(A.ADAPTERS['F09'].live_problems(dict(p, v2_target=dict(p['v2_target'], service_count=30)), b))

    def test_wall_clock_is_clamped_to_the_sc1_bounds(self):
        b = self.fbuild('F05')  # lr-case-p25 Gate-A template: wall_clock_s 4197 > the (S) Gate-A bound 4196
        p = b['plan']
        g = json.loads(b['files'][os.path.join(p['episode']['gate_a_dir'], 'config', 'RUNNER.json')])
        self.assertEqual(g['thresholds']['wall_clock_s'], 4196)
        self.assertEqual(M('F05').episode_runner_config(p, 'l', 'r')['thresholds']['wall_clock_s'], 3599)
        self.assertEqual((p['wall_clock']['gate-a']['v1_template_value'], p['wall_clock']['gate-a']['value'], p['wall_clock']['episode']['value']), (4197, 4196, 3599))
        changed = {(c['file'], c['field']): (c['v1'], c['v2']) for c in p['changed_fields']}
        self.assertEqual(changed[('gate-a/config/RUNNER.json', 'thresholds.wall_clock_s')], (4197, 4196))
        self.assertTrue(A.wall_clock_problems((('gate-a', 'x', {'thresholds': {'wall_clock_s': 4197}}), ('episode', 'y', {'thresholds': {'wall_clock_s': 3599}}))))
        self.assertEqual(A.wall_clock_problems((('episode', 'y', {'thresholds': {'wall_clock_s': 3599}}),)), [])
        with mock.patch.dict(A.WALL_CLOCK_BOUNDS, {'gate-a': 5000}):  # a value above the bound is refused, never kept
            self.assertTrue(A.ADAPTERS['F05'].live_problems(p, b) == [])
        self.assertTrue(any('WALL_CLOCK' in x for x in A.ADAPTERS['F05'].live_problems(p, dict(b, files=dict(b['files'], **{
            os.path.join(p['episode']['gate_a_dir'], 'config', 'RUNNER.json'): f.enc(dict(g, thresholds=dict(g['thresholds'], wall_clock_s=4197)))})))))

    def test_gate_uses_the_adapter_requirements_not_the_plan(self):
        self.review()
        p7 = self.fbuild('F07')['plan']
        ad7 = A.ADAPTERS['F07']
        self.assertEqual(ad7.requirement_problems(p7), [])
        for k in ('remediation_catalogue', 'provider_opt_in', 'queue_admission'):
            self.assertTrue(ad7.requirement_problems(dict(p7, **{k: None})), k)
        p9 = self.fbuild('F09')['plan']
        self.assertTrue(A.ADAPTERS['F09'].requirement_problems(dict(p9, queue_admission=p7['queue_admission'])))
        self.assertTrue(A.ADAPTERS['F09'].requirement_problems(dict(p9, remediation_expectation={'action': 'restart_workload', 'execute': True})))
        self.assertTrue(A.ADAPTERS['F09'].requirement_problems(dict(p9, remediation_catalogue=p7['remediation_catalogue'])))
        self.assertTrue(ad7.requirement_problems(dict(p7, remediation_expectation={'action': 'restart_workload', 'execute': True})))
        with self.assertRaises(f.Refused):
            ad7.verify_authorization_extra({'family': 'F07', 'actuator': p7['actuator']}, dict(p7, remediation_catalogue=None))

    def test_two_plans_claim_p00_then_p01_and_a_stale_plan_is_refused(self):
        b5 = self.fbuild('F05')
        stale9 = self.fbuild('F09')  # built before the first write: also partition 0
        self.assertEqual((b5['plan']['seed_record']['case_id'], stale9['plan']['seed_record']['case_id']), ('lr-d4-fo-p00', 'lr-d4-fo-p00'))
        M('F05').write_plan(b5, self.ledger)
        with self.assertRaises(f.Refused):
            M('F09').write_plan(stale9, self.ledger)
        b9 = self.fbuild('F09')
        self.assertEqual(b9['plan']['seed_record']['partition'], 1)
        M('F09').write_plan(b9, self.ledger)
        st = self.ledger.states()
        self.assertEqual(sorted((v['case_id'], v['grant_id'], v['state']) for v in st.values()),
                         [('lr-d4-fo-p00', 'v2-fo-f05-1', 'CLAIMED'), ('lr-d4-fo-p01', 'v2-fo-f09-1', 'CLAIMED')])
        self.assertNotEqual(b5['plan']['seed'], b9['plan']['seed'])

    def test_runtime_containers_port_of_lr_plan(self):
        dep = ('apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: %s\nspec:\n  replicas: %d\n  template:\n    spec:\n      containers:\n'
               '      - name: %s\n        image: x\n      - name: side\n        image: y\n')
        files = {'manifests/a.yaml': dep % ('svc-000', 1, 'arena-node'), 'manifests/b.yaml': dep % ('svc-001', 2, 'arena-node'),
                 'manifests/t.yaml': dep % ('arena-traffic', 1, 'arena-traffic'), 'manifests/r.yaml': dep % ('ds-001', 1, 'redis'),
                 'manifests/s.yaml': 'kind: Service\nmetadata:\n  name: x\n', 'world.json': '{}'}
        self.assertEqual(A.runtime_containers(files), 4)

    def test_ineligible_world_advances_c(self):
        from v2 import seeds
        s0 = seeds.derive_seed(self.domain, 0, 0)
        p = self.fbuild('F07', fn=lambda seed: fake_target('F07', seed, eligible=0 if seed == s0 else 1))['plan']
        self.assertEqual(p['seed_record']['c'], 1)
        self.assertIn('0 eligible F07 targets', p['seed_record']['skipped_candidates'][0]['reason'])

    def test_template_tamper_and_rung_mismatch_refuse(self):
        with self.assertRaises(f.Refused):
            self.fbuild('F05', sums='0' * 64)
        with self.assertRaises(f.Refused):
            self.fbuild('F05', fn=lambda seed: fake_target('F05', seed, rung={'latency_ms': 900}))
        with self.assertRaises(f.Refused):  # the F05 template is not a C13 slot
            A.ADAPTERS['F07'].build(release_root=self.rel, domain_path=self.domain_path, template=TPL['F05'], target_runner=self.frunner('F07'),
                                    ledger=self.ledger, sums_sha256=f.sha_file(os.path.join(TPL['F05'], 'SHA256SUMS')))

    def test_steps_and_handlers_agree_for_every_family(self):
        self.review()
        for c in RUNNABLE:
            p = self.fbuild(c)['plan']
            mod = M(c)
            ids = [s[0] for s in mod.steps(p)]
            self.assertEqual(len(ids), len(set(ids)))
            H = FC.live_class(mod, A.ADAPTERS[c]).HANDLERS
            self.assertTrue(set(ids) <= set(H), c)
            self.assertEqual(set(H) - set(ids), ({x for x, on in (('queue-admission', p['queue_admission']), ('target-identity', p['remediation_catalogue']['version'].endswith('v2'))) if not on}), c)

    def test_f06_adapter_is_the_reviewed_build_plan_and_checks_the_floor(self):
        fn = lambda seed: dict(T.fake_target(seed), service_count=19)  # noqa: E731  (19 services + 2 = the template's 21)
        a = A.ADAPTERS['F06'].build(release_root=self.rel, domain_path=self.domain_path, now='2026-11-03T00:00:00Z', template=T.TEMPLATE,
                                    target_runner=self.runner(fn), ledger=self.ledger)
        b = f.build_plan(release_root=self.rel, domain_path=self.domain_path, now='2026-11-03T00:00:00Z', template=T.TEMPLATE,
                         target_runner=self.runner(fn), ledger=self.ledger)
        self.assertEqual(f.plan_bytes(a['plan']), f.plan_bytes(b['plan']))
        self.assertEqual(a['files'], b['files'])
        self.assertIs(A.ADAPTERS['F06'].module(), f)
        self.assertIs(FC.live_class(f, A.ADAPTERS['F06']), f.LiveRun)
        self.assertIs(A.for_plan(a['plan']), A.ADAPTERS['F06'])
        self.assertEqual(A.ADAPTERS['F06'].guard_floor_of(a['plan'])['value'], 21)
        with self.assertRaises(f.Refused) as cm:  # 21 services: the derived 23 is not the 21 the reviewed builder copies
            A.ADAPTERS['F06'].build(release_root=self.rel, domain_path=self.domain_path, template=T.TEMPLATE, target_runner=self.runner(), ledger=self.ledger)
        self.assertIn('needs an f06_smoke edit', str(cm.exception))

    def test_reviewed_core_is_pinned(self):
        self.assertEqual(f.sha_file(f.__file__), A.REVIEWED_CORE_SHA)
        mod = M('F07')
        self.assertIsNot(mod, f)
        self.assertEqual((mod.ACTUATOR, mod.Q01_TOLERANCES_SHA, mod.SEED_GRANT), ('F-KAFKA-CONSUMER-SLOWDOWN', None, 'v2-fo-f07-1'))   # bound per plan
        self.assertEqual((f.ACTUATOR, f.Q01_TOLERANCES_SHA, f.SEED_GRANT), ('F-BAD-DEPLOY', 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b', 'v2-smoke-f06-1'))
        self.assertIs(mod.Refused, f.Refused)
        with patch_a('REVIEWED_CORE_SHA', '0' * 64):
            with self.assertRaises(f.Refused):
                M('F05')
            with self.assertRaises(f.Refused):
                A.ADAPTERS['F06'].module()

    def test_dry_run_prints_the_family_and_writes_nothing(self):
        self.review()
        p = self.fbuild('F07')['plan']
        before = sorted(os.walk(self.v2))
        out = io.StringIO()
        M('F07').print_steps(p, 'deadbeef', out)
        FC.print_family(p, out)
        self.assertEqual(before, sorted(os.walk(self.v2)))
        t = out.getvalue()
        for want in ('F07 FAULT-ONLY CASE DRY RUN', 'guard floor: min_running_containers 21 (DERIVED', 'qual_driver_v6_kafka.py', '-target-slot q0', 'queue-admission RUN', 'provider_qualify_operator=p-operator',
                     'OBSERVE_ONLY_EVIDENCE_PRESERVING', 'remediation_check_v2.py', 'arena.remediation-catalogue.v2', 'target-identity CHECK',
                     'contract-compiled', '-contract-sha256', 'topic queue-009', 'credentials/F-KAFKA-CONSUMER-SLOWDOWN.json'):
            self.assertIn(want, t)
        self.assertNotIn('BAD-DEPLOY-ALLOWANCE', t)


class TestLive(FamEnv):
    """FoLiveRun against fake processes (the test_f06_smoke executor fakes, generalised to the plan's actuator)."""

    def setUp(self):
        self._lh = f.StopWatch.lock_holders
        f.StopWatch.lock_holders = staticmethod(lambda path: [])
        self.addCleanup(setattr, f.StopWatch, 'lock_holders', self._lh)
        super().setUp()
        self.t = 1_800_000_000.0
        self.procs, self.signals, self.overrides = [], [], {}

    def plan_for(self, code):
        b = self.fbuild(code)
        self.code, self.mod = code, M(code)
        self.mod.write_plan(b, self.ledger)
        self.plan, self.plan_sha = f.load_plan(b['plan']['episode']['smoke_dir'])
        return self.plan

    now = T.TestLiveExecutor.now
    sleep = T.TestLiveExecutor.sleep
    killpg = T.TestLiveExecutor.killpg
    popen = T.TestLiveExecutor.popen
    wjson = T.TestLiveExecutor.wjson
    run_cmd = T.TestLiveExecutor.run_cmd

    def stage_files(self, stage, episode=False):
        p, e, act = self.plan, self.plan['episode'], self.plan['actuator']
        self.wjson(os.path.join(stage, 'state', 'RESULT.json'), {'result': 'COMPLETE', 'guard': {'outcome': 'EXPERIMENT_EXITED', 'cleanup_verified': True},
                                                                 'namespace_present_after': False, 'aborted': False})
        self.wjson(os.path.join(stage, 'state', 'PIDS.json'), {'runner': 1, 'guard': 0})
        self.wjson(os.path.join(stage, 'state', 'GUARD-RESULT.json'), {'outcome': 'EXPERIMENT_EXITED', 'cleanup_verified': True})
        with open(os.path.join(stage, 'state', 'GUARD-LEDGER.jsonl'), 'w') as fh:
            fh.write(json.dumps({'stage': 'GUARD_FINISHED'}) + '\n')
        if not episode:
            self.wjson(os.path.join(stage, 'receipts', act + '.json'), {
                'result': 'QUALIFIED', 'actuator_id': act, 'target_ref': 'target/' + e['gate_a_episode_id'], 'provider_kind': A.ADAPTERS[self.code].target_kind,
                'qualification_episode_id': 'gatea-x', 'params': [{'name': k, 'value': v} for k, v in p['params'].items()],
                'binding': {'build': {'executable_sha256': p['binaries']['arena-gate']['sha256'], 'vcs_revision': T.REV, 'vcs_modified': False},
                            'environment': {'kube_context': f.KUBE_CONTEXT, 'cluster_uid': p['cluster']['cluster_uid']}}})
            return
        rem = p['remediation_expectation']
        if rem['execute']:
            fr = {'fault_id': act, 'decision': {'action': rem['action'], 'execute': True}, 'outcome': 'SUCCEEDED',
                  'record': {'rc': 0, 'namespace': e['namespace'], 'target': p['target']['service']},
                  'events': [{'name': 'REMEDIATION_STARTED'}, {'name': 'REMEDIATION_FINISHED'}, {'name': 'RECOVERY_REQUESTED'}]}
        else:
            fr = {'fault_id': act, 'decision': {'action': rem['action'], 'execute': False, 'reason': rem['reason']}, 'outcome': 'NO_ACTION'}
        fr = self.overrides.get('remediation', fr)
        ph = {'fault_id': act, 'applied_at': '2027-01-15T08:10:00Z', 'cleared_at': '2027-01-15T08:20:00Z', 'recovery': {'criterion': 'RECOVERED',
              'stop_reason': 'RECOVERY_ESTABLISHED'}, 'effect': {'stop_reason': self.overrides.get('effect_stop', 'EFFECT_ESTABLISHED')}}
        self.wjson(f.manifest_path(p), {'remediation': {'factory_auto_remediation': True, 'catalogue_digest': p['remediation_catalogue_digest'], 'faults': [fr]},
                                        'decision': {'recovery_class': 'RECOVERED'}, 'phases': {'faults': [ph]}})
        self.wjson(os.path.join(stage, 'run', 'journal', e['episode_id'], act + '.json'), {'state': 'RECOVERY_VERIFIED', 'recovery': 'RECOVERED',
                   'target_identity': '96d6e54b-193c-43dc-a2da-40061857995f', 'target_identity_known': True})
        svc, t0 = p['target']['service'], 1800000000 + 600
        pods = self.overrides.get('pods', [svc + '-8bb97fff5-rfmzz'])
        self.wjson(os.path.join(stage, 'prometheus-export', 'up.json'), {'data': {'result': [
            {'metric': {'pod': name, 'job': 'arena-node'}, 'values': [[t0 + 60 * i, '1'] for i in range(5)]} for name in pods] + [
            {'metric': {'pod': svc + '0-7b7ff7684c-s9gd2'}, 'values': [[t0, '1']]}]}})
        import base64
        world = base64.b64encode(json.dumps({'queues': [{'name': 'q'}]}).encode()).decode()
        self.wjson(os.path.join(stage, 'run', 'world-artifacts', 'worlds', 'materialized-x.json'), {'WorldFiles': {'world.json': world}})

    def behave(self, proc):
        a, e = proc.argv, self.plan['episode']
        if len(a) > 2 and a[-2].endswith('/gate-a/config/RUNNER.json'):
            self.stage_files(e['gate_a_dir'])
        elif len(a) > 2 and a[-2].endswith('/S000001/config/RUNNER.json'):
            self.stage_files(e['stage_dir'], episode=True)
        elif a[0].endswith('/stage-seal'):
            self.seal(a[1])
        elif a[0].endswith('/quiescence-eval'):
            v1 = {b_['q01']['path'] for b_ in A.BINDINGS.values()} | {os.path.join(FIX, 'q01', x) for x in ('C12.json', 'C13.json')}
            v1 |= {os.path.join(A.APPROVED, 'C12', 'Q01-V2-TOLERANCES.json'), os.path.join(A.APPROVED, 'C13', 'Q01-V3-TOLERANCES.json')}
            if v1 & set(a):
                raise AssertionError('a V1 Q01 record in the V2 Q01 argv: %r' % sorted(v1 & set(a)))
            if '-contract' not in a or '-contract-sha256' not in a:
                raise AssertionError('the V2 Q01 must run -contract / -contract-sha256: %r' % a)
            proc.stdout.write(json.dumps({'outcome': 'PASS'}).encode())
            self.q01_argv = a
        elif any(x.endswith('lr_queue_effect_evidence.py') for x in a):
            raise AssertionError('the V1 queue tool must never run in V2: %r' % a)
        elif any(x.endswith('run_evaluator.py') for x in a) and 'queue-admission' in a:
            self.queue_argv = a
            if self.overrides.get('queue_hang'):
                proc.life = None  # never exits: the step timeout (900 s) fires
                if self.overrides['queue_hang'] == 'stop':
                    proc.on_poll = lambda pr: open(f.V2_STOP, 'w').close() if pr.polls == 2 else None
                return
            verdict, rules = self.overrides.get('queue', ('PASS', [{'id': 'K0', 'status': 'PASS'}]))
            with open(a[a.index('--out') + 1], 'w') as fh:
                json.dump({'schema': 'odys.factory.v2.queue-admission.v1', 'verdict': verdict, 'rules': rules,
                           'reason': 'QA_TEST' if verdict == 'REFUSED' else None}, fh)
            proc.rc = {'PASS': 0, 'FAIL': 1, 'MISSING': 2, 'REFUSED': 3}.get(verdict, 4)
        elif hasattr(proc.stdout, 'write') and proc.stdout.mode.startswith('x'):
            proc.stdout.write(b'{}')

    def seal(self, d):
        rows = []
        for dp, _, fs in os.walk(d):
            for fn in fs:
                q = os.path.join(dp, fn)
                if q != os.path.join(d, 'SHA256SUMS'):
                    rows.append('%s  %s\n' % (f.sha_file(q), os.path.relpath(q, d)))
        with open(os.path.join(d, 'SHA256SUMS'), 'w') as fh:
            fh.write(''.join(sorted(rows, key=lambda r: r.split('  ', 1)[1])))
        with open(d + '.SEAL.sha256', 'w') as fh:
            fh.write(f.sha_file(os.path.join(d, 'SHA256SUMS')) + '\n')

    def live(self):
        return FC.live_class(self.mod, A.ADAPTERS[self.code])(self.plan, self.plan_sha, {'operator': 'P Operator'}, 'ab' * 32, popen=self.popen, run_cmd=self.run_cmd, now=self.now,
                            sleep=self.sleep, killpg=self.killpg, alive=lambda pid: False, preflight=lambda plan, **kw: [('X', True, '')],
                            procs=lambda: [], ledger=self.ledger)

    def events(self):
        path = os.path.join(self.plan['episode']['smoke_dir'], 'SMOKE-LEDGER.jsonl')
        self.assertTrue(f.verify_smoke_ledger(path)[0])
        return T.read_jsonl(path)

    def test_f05_complete_with_not_supported_remediation(self):
        self.plan_for('F05')
        with mock.patch.object(self.mod, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'COMPLETE', rec['reasons'])
        imp.assert_called_once()
        self.assertIn('-target-slot', self.q01_argv)
        self.assertNotIn(A.BINDINGS['C12']['q01']['path'], self.q01_argv)
        st = self.plan['episode']['stage_dir']
        self.assertFalse(os.path.exists(os.path.join(st, 'config', 'BAD-DEPLOY-ALLOWANCE.json')))
        self.assertEqual(f.load(os.path.join(st, 'config', 'OPERATOR-GO.json'))['step'], 'V2-FO-F05-S000001-EPISODE')
        launch = f.load(os.path.join(st, 'config', 'LAUNCH.json'))
        self.assertEqual((launch['command'], launch['roots'][0]['kind'], launch['receipts'][0]['gate_slot']),
                         (['run', 'E2', 'F-REDIS-LATENCY'], 'redis', 'd0'))
        self.assertEqual(self.mod.experiment_id(self.plan), 'v2-fo-f05-lr-d4-fo-p00')
        rc = f.load(os.path.join(st, 'config', 'RUNNER.json'))
        self.assertEqual((rc['min_running_containers'], rc['step']), (21, 'V2-FO-F05-S000001-EPISODE'))
        self.assertNotIn('bad_deploy_allow', rc)
        self.assertEqual(f.load(os.path.join(self.plan['episode']['smoke_dir'], 'SMOKE-RESULT.json'))['disposition'], 'PASS')
        self.assertNotIn('queue-admission', {x['step'] for x in self.events()})

    def test_f05_executed_action_fails(self):
        self.plan_for('F05')
        self.overrides['remediation'] = {'fault_id': 'F-REDIS-LATENCY', 'decision': {'action': 'restart_workload', 'execute': True}, 'outcome': 'SUCCEEDED',
                                         'record': {'rc': 0}, 'events': [{'name': 'REMEDIATION_STARTED'}]}
        with mock.patch.object(self.mod, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('NOT_SUPPORTED' in r for r in rec['reasons']))
        imp.assert_not_called()

    def test_f07_queue_pass_complete_with_provider_go(self):
        self.plan_for('F07')
        with mock.patch.object(self.mod, 'import_smoke', return_value='x'):
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'COMPLETE', rec['reasons'])
        ev = self.events()
        qa = [x for x in ev if x['event'] == 'QUEUE_ADMISSION'][0]
        self.assertEqual(qa['data']['verdict'], 'PASS')
        self.assertNotIn(A.BINDINGS['C13']['q01']['path'], self.queue_argv)   # thresholds from the frozen contract, never the V1 record
        self.assertEqual(self.queue_argv[self.queue_argv.index('--contract') + 1], self.plan['contract']['path'])
        pin = self.queue_argv[self.queue_argv.index('--seal-pin') + 1]
        self.assertEqual(len(pin), 64)
        self.assertNotIn(A.BINDINGS['C13']['q01']['path'], self.q01_argv)
        go = f.load(os.path.join(self.plan['episode']['gate_a_dir'], 'config', 'OPERATOR-GO.json'))
        self.assertEqual((go['provider_actuator'], go['provider_qualify_operator']), ('F-KAFKA-CONSUMER-SLOWDOWN', 'p-operator'))
        steps = [x['step'] for x in ev if x['event'] == 'STEP']
        self.assertEqual(steps[steps.index('q01') + 1], 'queue-admission')
        self.assertFalse(os.path.exists(f.V2_STOP))

    def test_f07_queue_missing_halts(self):
        self.plan_for('F07')
        self.overrides['queue'] = ('MISSING', [{'id': 'K0', 'status': 'PASS'}, {'id': 'K1', 'status': 'MISSING'}])
        with mock.patch.object(self.mod, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('HALT' in r for r in rec['reasons']))
        self.assertTrue(os.path.exists(f.V2_STOP))
        imp.assert_not_called()

    def test_f08_queue_fail_is_recorded_not_halted(self):
        self.plan_for('F08')
        self.overrides['queue'] = ('FAIL', [{'id': 'R0', 'status': 'PASS'}, {'id': 'R3', 'status': 'FAIL'}])
        with mock.patch.object(self.mod, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('R0-R5 FAIL' in r for r in rec['reasons']))
        self.assertFalse(os.path.exists(f.V2_STOP))
        imp.assert_not_called()

    def test_f08_refused_contract_halts(self):
        self.plan_for('F08')
        self.overrides['queue'] = ('REFUSED', [])   # e.g. QA_NO_EFFECT_CRITERION / QA_SEAL: no rule judged -> HALT
        rec = self.live().execute()
        self.assertTrue(any('HALT' in r for r in rec['reasons']))
        self.assertTrue(os.path.exists(f.V2_STOP))

    def test_f07_v2_observe_only_decision_complete(self):
        self.plan_for('F07')
        with mock.patch.object(self.mod, 'import_smoke', return_value='x'):
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'COMPLETE', rec['reasons'])
        ev = self.events()
        ti = [x for x in ev if x['event'] == 'TARGET_IDENTITY'][0]['data']
        self.assertEqual((ti['problems'], ti['target_pods'], ti['target_identity']), ([], [self.plan['target']['service'] + '-8bb97fff5-rfmzz'],
                                                                                   '96d6e54b-193c-43dc-a2da-40061857995f'))
        rr = [x for x in ev if x['event'] == 'START' and x['step'] == 'remediation-check'][0]['data']['argv']
        self.assertTrue(rr[3].endswith('toolchain/remediation_check_v2.py'))
        self.assertEqual(rr[rr.index('--catalogue-version') + 1], 'arena.remediation-catalogue.v2')
        st = self.plan['episode']['stage_dir']
        self.assertEqual(f.load(os.path.join(st, 'config', 'RUNNER.json'))['experiment_env'][A.ENV_CATALOGUE], 'arena.remediation-catalogue.v2')
        self.assertEqual(f.load(os.path.join(st, 'gate-a', 'config', 'RUNNER.json'))['experiment_env'][A.ENV_CATALOGUE], '')
        steps = [x['step'] for x in ev if x['event'] == 'STEP']
        self.assertEqual(steps[steps.index('episode.seal') + 1], 'target-identity')

    def test_f08_v2_executed_restart_fails(self):
        self.plan_for('F08')
        self.overrides['remediation'] = {'fault_id': 'F-RABBIT-CONSUMER-SLOWDOWN', 'decision': {'action': 'restart_workload', 'execute': True},
                                         'outcome': 'SUCCEEDED', 'record': {'rc': 0}, 'events': [{'name': 'REMEDIATION_STARTED'}, {'name': 'REMEDIATION_FINISHED'}]}
        with mock.patch.object(self.mod, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('OBSERVE_ONLY_EVIDENCE_PRESERVING' in r for r in rec['reasons']), rec['reasons'])
        imp.assert_not_called()

    def test_target_replaced_or_second_pod_fails_the_case(self):
        self.plan_for('F07')
        self.overrides['pods'] = [self.plan['target']['service'] + '-8bb97fff5-rfmzz', self.plan['target']['service'] + '-6d4c9b7f8-x2k9q']
        with mock.patch.object(self.mod, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual((rec['outcome'], rec['disposition']), ('FAILED', 'INVALID'))
        self.assertTrue(any('target-identity: INVALID' in r and '2 pod series' in r for r in rec['reasons']), rec['reasons'])
        self.assertTrue(os.path.exists(f.V2_STOP))
        ti = [x for x in self.events() if x['event'] == 'TARGET_IDENTITY'][0]['data']
        self.assertTrue(ti['replaced'] and ti['seal_sha256'] and all(ti['inputs'].values()))
        imp.assert_not_called()

    def test_target_identity_problems_unit(self):
        self.plan_for('F08')
        st, ep, act = self.plan['episode']['stage_dir'], self.plan['episode']['episode_id'], 'F-RABBIT-CONSUMER-SLOWDOWN'
        view = os.path.join(self.plan['episode']['evaluator_private'], 'EVALUATOR-VIEW.json')

        def run(view_obj={'faults': []}):
            self.stage_files(st, episode=True)
            if view_obj is not None:
                self.wjson(view, view_obj)
            elif os.path.exists(view):
                os.remove(view)
            self.seal(st)
            return A.target_identity_problems(self.plan, act)
        why, rec, replaced = run()
        self.assertEqual((why, replaced), ([], False))
        self.assertEqual(sorted(rec['inputs']), ['evaluator-private/EVALUATOR-VIEW.json', 'prometheus-export/up.json',
                                                 'run/dataset/%s.json' % ep, 'run/journal/%s/%s.json' % (ep, act)])
        self.assertTrue(all(rec['inputs'].values()))
        # an input changed after the seal (MINOR-1) -> refused, not judged
        self.wjson(os.path.join(st, 'run', 'journal', ep, act + '.json'), {'state': 'RECOVERY_VERIFIED', 'target_identity': 'x', 'target_identity_known': True})
        why, rec, replaced = A.target_identity_problems(self.plan, act)
        self.assertTrue(any('is not its sealed SHA256SUMS entry' in x for x in why) and not replaced)
        # missing evaluator view (MINOR-2) -> a problem, not a replacement
        why, rec, replaced = run(None)
        self.assertTrue(any('evaluator view' in x and 'missing' in x for x in why) and not replaced)
        # replacement evidence -> replaced
        self.overrides['effect_stop'] = 'TARGET_REPLACED'
        why, rec, replaced = run()
        self.assertTrue(replaced and any('effect phase stopped TARGET_REPLACED' in x for x in why))
        self.overrides.pop('effect_stop')
        why, rec, replaced = run({'faults': [{'target_identity': 'other-uid'}]})
        self.assertTrue(replaced and any('other target identities' in x for x in why))
        os.remove(st + '.SEAL.sha256')
        why, rec, replaced = A.target_identity_problems(self.plan, act)
        self.assertTrue(any('seal is unreadable' in x for x in why))

    def test_queue_admission_timeout_is_error_and_halts(self):
        self.plan_for('F07')
        self.overrides['queue_hang'] = 'timeout'
        with mock.patch.object(self.mod, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('ERROR' in r and 'HALT' in r and 'TIMEOUT' in r for r in rec['reasons']), rec['reasons'])
        self.assertTrue(os.path.exists(f.V2_STOP))
        ev = self.events()
        self.assertEqual([x['data']['verdict'] for x in ev if x['event'] == 'QUEUE_ADMISSION'], ['ERROR'])
        self.assertEqual(len([x for x in ev if x['event'] == 'SIGINT' and x['step'] == 'queue-admission']), 1)
        self.assertIn('import', {x['step'] for x in ev if x['event'] == 'SKIPPED'})
        self.assertTrue(any(x['event'] == 'CLEANUP_VERIFICATION' for x in ev))
        imp.assert_not_called()

    def test_queue_admission_stop_stays_a_stop(self):
        self.plan_for('F08')
        self.overrides['queue_hang'] = 'stop'
        rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertFalse(any('HALT' in r for r in rec['reasons']), rec['reasons'])
        self.assertTrue(any('STOP' in r for r in rec['reasons']))
        self.assertTrue(FC.is_stop('queue-admission: STOP: V2 STOP /x') and FC.is_stop('STOP: V1 STOP x'))
        self.assertFalse(FC.is_stop('queue-admission: TIMEOUT after 905 s (bound 900 s)'))

    def test_q01_record_must_be_the_contract_record(self):
        self.plan_for('F09')
        self.plan['q01_tolerances'] = dict(self.plan['q01_tolerances'], path=os.path.join(FIX, 'q01', 'C13.json'),
                                           sha256=A.BINDINGS['C13']['q01']['sha256'])   # a V1 record is never governing
        rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('Q01_RECORD' in r and 'Q01_V1_RECORD_GOVERNING' in r for r in rec['reasons']), rec['reasons'])
        self.assertTrue(os.path.exists(f.V2_STOP))
        self.assertFalse(hasattr(self, 'q01_argv'))

    def test_q01_runs_the_contract_and_never_a_v1_record(self):
        self.plan_for('F05')
        with mock.patch.object(self.mod, 'import_smoke', return_value='x'):
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'COMPLETE', rec['reasons'])
        a = self.q01_argv
        self.assertEqual(a[a.index('-contract') + 1], self.plan['contract']['path'])
        self.assertEqual(a[a.index('-contract-sha256') + 1], self.plan['contract']['scientific_sha256'])
        self.assertEqual(a[a.index('-tolerances') + 1], self.plan['q01_tolerances']['path'])
        self.assertNotIn(A.BINDINGS['C12']['q01']['sha256'], json.dumps(self.plan['q01_tolerances']))

    def test_an_old_release_v2q01_halts_without_a_v1_fallback(self):
        self.plan_for('F05')
        with mock.patch.object(A.base, 'release_supports_q01_contract', lambda p: False), \
                mock.patch.object(self.mod, 'import_smoke', return_value='x') as imp:
            rec = self.live().execute()
        self.assertEqual(rec['outcome'], 'FAILED')
        self.assertTrue(any('Q01_CONTRACT_UNSUPPORTED_BY_RELEASE' in r for r in rec['reasons']), rec['reasons'])
        self.assertTrue(os.path.exists(f.V2_STOP))
        self.assertFalse(hasattr(self, 'q01_argv'))   # quiescence-eval never ran
        imp.assert_not_called()
        b = self.fbuild('F05', release=self.rel_v1)   # a 2244f-like release: no -contract -> plan blocker
        self.assertTrue(any(x.startswith('Q01_CONTRACT_UNSUPPORTED_BY_RELEASE') for x in b['plan']['blockers']))


class TestGateAndCli(FamEnv):
    def auth(self, p, **over):
        a = {'schema': A.AUTH_SCHEMA, 'plan_sha256': 'ab' * 32, 'seed': p['seed'], 'cluster_uid': p['cluster']['cluster_uid'], 'operator': 'P Operator',
             'factory_auto_remediation': 'true', 'family': p['family_code'], 'actuator': p['actuator']}
        for key, path in (('driver_sha256', f.__file__), ('remediation_check_sha256', os.path.join(os.path.dirname(os.path.dirname(f.__file__)), 'remediation_check.py')),
                          ('fo_case_sha256', FC.__file__), ('adapters_sha256', A.__file__)):
            a[key] = f.sha_file(path)
        a['families_sha256'] = A.families_digest()
        ad = A.ADAPTERS.get(p.get('family_code'))
        lifts = {h['id']: {'path': h['record'], 'sha256': f.sha_file(h['record'])} for h in (ad.holds if ad else ())
                 if h.get('record') and h['record'].startswith(self.v2) and os.path.isfile(h['record'])}  # synthetic lifts only
        if lifts:
            a['holds_lifted'] = lifts
        if p.get('provider_opt_in'):
            a['provider_qualify_operator'] = p['provider_opt_in']['qualify_operator']
        if p['remediation_catalogue']['version'].endswith('v2'):
            a['remediation_catalogue'] = 'arena.remediation-catalogue.v2'
            a['remediation_check_v2_sha256'] = A.CATALOGUES['v2']['checker'][2]
        a.update(over)
        path = os.path.join(self.v2, 'AUTH.json')
        with open(path, 'w') as fh:
            json.dump(a, fh)
        return path

    def synthetic_hold_lift(self, code):
        """Point the family's declared holds at a SYNTHETIC lifting record under the temporary V2 root (never a real approved/
        record), restored at tearDown."""
        cls = type(A.ADAPTERS[code])
        rec = os.path.join(self.v2, 'SYNTHETIC-HOLD-LIFT-%s.json' % code)
        with open(rec, 'w') as fh:
            fh.write('{"synthetic": "test-only hold lift"}\n')
        p = mock.patch.object(cls, 'holds', tuple(dict(h, record=rec) for h in cls.holds))
        p.start()
        self.more.append(p)
        return rec

    def test_authorization_without_the_hold_lift_is_authorization_required(self):
        self.review()
        p = self.fbuild('F07')['plan']
        self.assertTrue(A.ADAPTERS['F07'].holds)  # F07-C1-CATALOGUE-V2-ADOPTION (C-1)
        with self.assertRaises(f.Refused) as cm:
            M('F07').verify_authorization(self.auth(p, holds_lifted={}), p, 'ab' * 32)
        self.assertIn('AUTHORIZATION_REQUIRED', str(cm.exception))
        self.synthetic_hold_lift('F07')
        rec = A.ADAPTERS['F07'].holds[0]['record']
        with self.assertRaises(f.Refused):  # a lift naming other bytes is refused
            M('F07').verify_authorization(self.auth(p, holds_lifted={A.ADAPTERS['F07'].holds[0]['id']: {'path': rec, 'sha256': '0' * 64}}), p, 'ab' * 32)

    def test_authorization(self):
        self.review()
        self.synthetic_hold_lift('F07')
        p = self.fbuild('F07')['plan']
        mod = M('F07')
        self.assertEqual(mod.verify_authorization(self.auth(p), p, 'ab' * 32)[0]['family'], 'F07')
        for k, v in (('family', 'F08'), ('provider_qualify_operator', 'someone'), ('remediation_catalogue', 'arena.remediation-catalogue.v1'),
                     ('remediation_check_v2_sha256', '0' * 64), ('adapters_sha256', '0' * 64), ('families_sha256', '0' * 64),
                     ('driver_sha256', None), ('fo_case_sha256', None), ('schema', f.AUTH_SCHEMA), ('factory_auto_remediation', 'false')):
            with self.assertRaises(f.Refused, msg=k):
                mod.verify_authorization(self.auth(p, **{k: v}), p, 'ab' * 32)
        b = self.fbuild('F07')
        mod.write_plan(b, self.ledger)
        p, sha = f.load_plan(b['plan']['episode']['smoke_dir'])
        args = mock.Mock(authorization=self.auth(p, plan_sha256=sha), mem_floor_gib=50)
        self.assertEqual(FC.live_gate(args, p, sha, preflight=lambda plan: [('X', True, '')])[2][0]['actuator'], 'F-KAFKA-CONSUMER-SLOWDOWN')
        with self.assertRaises(f.Refused):  # a plan whose world count differs from its RUNNER.json floor is refused at the gate
            FC.live_gate(args, dict(p, v2_target=dict(p['v2_target'], service_count=7)), sha, preflight=lambda plan: [('X', True, '')])
        with open(A.MODE_TRUE_REVIEW[0], 'a') as fh:  # the pinned delta review changed after the plan
            fh.write('amended\n')
        with self.assertRaises(f.Refused) as cm:
            FC.live_gate(args, p, sha, preflight=lambda plan: [('X', True, '')])
        self.assertIn('mode-true basis', str(cm.exception))

    def test_preflight_uses_the_family_q01_pin(self):
        self.review()
        p = self.fbuild('F08')['plan']
        res = {n: ok for n, ok, _ in FC.preflight_for(A.bind_plan_q01(M('F08'), p))(p, run_cmd=lambda argv, timeout=60: (1, '', 'offline'), proc_locks=lambda path: [],
                                                        procs=lambda: [], meminfo='MemAvailable: %d kB\nBalloon: 0 kB\n' % (51 * 2 ** 20))}
        self.assertTrue(res['Q01 RECORD PIN (contract-compiled)'])
        self.assertTrue(res['PLAN TOOL factory-target (plan == release == file)'])
        self.assertEqual(FC.dry_run_cmd(['docker', 'exec', 'x'])[0], 1)

    def test_cli_refusals(self):
        out = io.StringIO()
        self.assertEqual(FC.main(['plan', '--family', 'F03'], out), 3)
        self.assertIn('U123', out.getvalue())
        self.assertEqual(FC.main(['plan'], out), 3)
        self.assertEqual(FC.main(['run', '--family', 'F05'], out), 3)
        self.assertEqual(FC.main(['run', '--live', '--dry-run', '--plan', '/x'], out), 3)
        self.assertEqual(FC.main(['run', '--live', '--family', 'F05', '--authorization', '/x'], out), 3)
        self.assertIn('written plan', out.getvalue())
        self.assertEqual(FC.main(['run', '--live', '--family', 'F06', '--plan', '/x', '--authorization', '/x'], out), 3)
        self.assertIn('only through the reviewed driver f06_smoke.py', out.getvalue())
        fn = lambda seed: dict(T.fake_target(seed), service_count=19)  # noqa: E731
        p6 = A.ADAPTERS['F06'].build(release_root=self.rel, domain_path=self.domain_path, template=T.TEMPLATE, target_runner=self.runner(fn), ledger=self.ledger)['plan']
        with self.assertRaises(f.Refused) as cm:
            FC.live_gate(mock.Mock(authorization='/x'), p6, 'ab' * 32)
        self.assertIn('f06_smoke.py run --live', str(cm.exception))
        self.assertEqual(FC.main(['preflight', '--plan', '/nonexistent', '--mem-floor-gib', '10'], out), 3)
        self.assertIn('upward only', out.getvalue())


if __name__ == '__main__':
    unittest.main()
