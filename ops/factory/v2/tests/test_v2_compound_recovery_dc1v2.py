"""Compound recovery evaluator, DC-1 v2 extension (odys.factory.v2.compound-recovery.dc1v2.v1), offline.

Fixture provenance (tests/fixtures/compound_recovery_dc1v2/PROVENANCE.json):
- REAL: manifests (with the pre_injection_gate record) and journals written by the release candidate af2ad14's own Go harness
  (episodeharness runner with PreInjectionGate + screen probe, controller and FS journal; manifest written through the release's
  dataset.Write, which validates it, including validatePreInjectionGate). Header/decision fields are assembled as arena-gate
  assemble() does, with BrainView facts set true. The gate file is the canonical executor_config.write_gate output whose
  sha256 the harness recorded.
- DERIVED: a REAL fixture with only the provider refs rewritten to the factory-run form target/<svc> (the harness fake world
  writes kubernetes/svc-orders, workload-control/svc-cart) and the manifest provenance.source_revision rewritten from the
  generator's test-only marker 'af2ad14...-SCRATCH-HARNESS' to the exact release revision (r1: the evaluator accepts only the
  exact revision, so the marker is never accepted); every phase, instant, verdict and gate record unchanged.
- SYNTHETIC: a DERIVED fixture with one stated field edited (in memory) to produce a negative case, or a SYNTHETIC PLAN.json /
  STAGE-SUMMARY.json next to it (as factory_episode.prepare and the guarded backend write them).

Every test here fails before the change (the module, its fixtures and its wiring did not exist).
"""
import copy
import glob
import hashlib
import json
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import campaign as cm, common, executor_config as ec, factory_cli as fc, planner as pl  # noqa: E402
from v2.evaluator import compound_recovery as cr, compound_recovery_dc1 as crd, seal as sm  # noqa: E402
from v2.rules import f02_path_a as A  # noqa: E402
import test_v2_compound_recovery_eval as r2t  # noqa: E402  (r2's own fixture helpers, reused read-only)

HERE = os.path.dirname(os.path.abspath(__file__))
FX = os.path.join(HERE, 'fixtures', 'compound_recovery_dc1v2')
DOC = os.path.join(HERE, '..', '..', '..', '..', 'docs', 'factory-v2', 'COMPOUND-RECOVERY-EVAL-DC1V2.md')
SCRIPT = os.path.join(HERE, '..', 'operator', 'ADOPT-EVAL-COMPOUND-RECOVERY-DC1V2.sh')
DC1 = 'V2-DC-1:F02>F01/v2'
# AF_FIXTURE: the revision whose Go harness wrote the REAL fixtures (af2ad14). AF: the release the gate contract is bound to
# (72427b7 since the joint rebinding, F02-PATHA-DC1V2-REBIND-72427B7.md). The harness, dataset and gate source are identical
# at both revisions, so the DERIVED provenance rewrite targets AF; the REAL bytes keep AF_FIXTURE + SCRATCH.
AF_FIXTURE = 'af2ad14de90c1f50373dfe4e690ef00fc12aecec'
AF = '72427b77eb70b2c86df32ba21b2e254eab12db0c'
F38 = 'f38adc3806a9a6f25007f8bdfbb67881e1d225ad'   # r2: the installed release, gate sources object-identical to 72427b7
R1_CONTRACT_SHA = '6ab14c547fbb3573057fd8c699b995c43255df7aa467a60f88379114e6e5c89c'   # r1, adopted 2026-11-13 (kept)
SCRATCH = '-SCRATCH-HARNESS'   # the fixture generator's test-only provenance marker, never accepted by the evaluator
R0_CONTRACT_SHA = '1cfa5fd60addeb33b5e5a22a7ff37fc1e2715ca4c25f03e953609ec1388b1253'
DD = 'dd843a6a63bba2dec26fe3a87ca237f022736644'
REFS = {'F-SERVICE-LATENCY': 'target/svc-cart', 'F-POD-CRASH': 'target/svc-orders'}
R2_MODULE_SHA = '658969710867ee06448d0d2af626bd54a2b7ac4a51c64fbd30d9db6d4e4798a1'
R2_CONTRACT_SHA = 'd1301d440292d67f7107f8cc95ce0ed69904b6865d40d89f86eb3d7a26a47d07'
SEAL_SHA = 'a4cccd93423045a90ddc7b9c80c7a1df5898a0c00c481a3e9f525953ce6cb089'


def binding(sealed, svc_a='svc-cart', svc_b='svc-orders', **kw):
    """The expected DC-1 v2 binding; the planned episode and the staged gate from the PLAN.json next to the stage."""
    b = {'scenario_identity': DC1, 'executor_scenario': 'E4/v11', 'relationship': 'causal_chain',
         'members': [{'actuator': 'F-SERVICE-LATENCY', 'service': svc_a}, {'actuator': 'F-POD-CRASH', 'service': svc_b}]}
    pp = os.path.join(os.path.dirname(sealed['stage_dir']), 'PLAN.json')
    if os.path.isfile(pp):
        plan = common.read_json(pp)
        exp = plan['expected_episode']
        g = ((plan.get('experiment') or {}).get('files') or {}).get(ec.GATE_FILE) or {}
        b.update(episode_id=exp['episode_id'], episode_seed=exp['episode_seed'], planned_faults=exp['faults'],
                 plan_sha256=sm.sha256_file(pp), gate_sha256=g.get('sha256'), gate_path=g.get('path'),
                 release_revision=(plan.get('release') or {}).get('revision'))
    b.update(kw)
    return b


def fault(man, i):
    return man['phases']['faults'][i]


class Base(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp(prefix='cr-dc1v2-')
        self.addCleanup(shutil.rmtree, self.root, True)
        self.n = 0

    def stage(self, name='dc1v2_pos', refs=REFS, mutate=None, seal=True, gate=True, release=AF, plan_mutate=None, gate_doc=None,
              extra=None, provenance=AF):
        """A sealed copy of fixture `name` (DERIVED refs), its run dir with the staged gate file and a SYNTHETIC PLAN.json
        (release, experiment.files[pre-injection-gate.json], expected_episode) and the sealed STAGE-SUMMARY.json plan_sha256."""
        self.n += 1
        rd = os.path.join(self.root, 'run%d' % self.n)
        d = os.path.join(rd, 'state')
        shutil.copytree(os.path.join(FX, name), d)
        mp = glob.glob(os.path.join(d, 'run', 'dataset', 'ep-*.json'))[0]
        man = common.read_json(mp)
        ep = man['episode_id']
        jdir = os.path.join(d, 'run', 'journal', ep)
        journals = {}
        for f in ((man.get('phases') or {}).get('faults') or []):
            jp = os.path.join(jdir, f['fault_id'] + '.json')
            j = common.read_json(jp)
            if refs:
                j['provider_ref'] = refs[f['fault_id']]
            journals[f['fault_id']] = j
        planned = [f['fault_id'] for f in ((man.get('phases') or {}).get('faults') or [])] or ['F-SERVICE-LATENCY', 'F-POD-CRASH']
        self.assertEqual(man['provenance']['source_revision'], AF_FIXTURE + SCRATCH, 'the REAL fixture carries the test-only marker')
        if provenance is not None:
            man['provenance']['source_revision'] = provenance   # DERIVED (see the module docstring)
        if mutate:
            mutate(man, journals)
        for fid, j in journals.items():
            with open(os.path.join(jdir, fid + '.json'), 'w') as f:
                json.dump(j, f)
        with open(mp, 'w') as f:
            json.dump(man, f, indent=1)
        files = {'targets.json': {'path': os.path.join(rd, 'inputs', 'targets.json'), 'sha256': '0' * 64}}
        if gate:
            os.makedirs(os.path.join(rd, 'inputs'))
            gp = os.path.join(rd, 'inputs', ec.GATE_FILE)
            if gate_doc is None:
                shutil.copy(os.path.join(FX, ec.GATE_FILE), gp)
                gsha = sm.sha256_file(gp)
            else:
                gsha = ec.write_gate(gp, ec.pre_injection_gate(gate_doc))
            files[ec.GATE_FILE] = {'path': gp, 'sha256': gsha}
        plan = {'release': {'revision': release}, 'experiment': {'files': files},
                'expected_episode': {'episode_id': ep, 'episode_seed': man['episode_seed'], 'faults': planned,
                                     'namespace': 'arena-' + ep}}
        if plan_mutate:
            plan_mutate(plan)
        pp = os.path.join(rd, 'PLAN.json')
        with open(pp, 'w') as f:
            json.dump(plan, f)
        with open(os.path.join(d, 'STAGE-SUMMARY.json'), 'w') as f:
            json.dump({'plan_sha256': sm.sha256_file(pp)}, f)
        for rel, obj in (extra or {}).items():
            os.makedirs(os.path.dirname(os.path.join(d, rel)), exist_ok=True)
            with open(os.path.join(d, rel), 'w') as f:
                json.dump(obj, f)
        return (r2t.seal_dir(d) if seal else {'status': 'NOT_SEALED', 'stage_dir': d}), ep

    def verdict(self, sealed_ep, **kw):
        sealed, _ = sealed_ep
        return crd.evaluate(sealed, binding(sealed, **kw))

    def assertVerdict(self, res, want, check=None, text=None):
        bad = [(c['id'], c['status'], c['detail']) for c in res['checks'] if c['status'] != 'PASS']
        self.assertEqual(res['verdict'], want, bad)
        if check:
            c = {c['id']: c for c in res['checks']}[check]
            self.assertEqual(c['status'], want, c)
            if text:
                self.assertIn(text, c['detail'])

    def checks(self, res):
        return {c['id']: c for c in res['checks']}


def adopt(store, **over):
    doc = {'schema': 'odys.factory.v2.evaluator-adoption.v1', 'decision': 'ADOPT_EVALUATOR', 'contract_id': crd.CONTRACT['contract_id'],
           'contract_revision': crd.CONTRACT['contract_revision'], 'contract_sha256': crd.CONTRACT_SHA256,
           'module_sha256': crd.module_sha256(), 'base_module_sha256': crd.base_module_sha256(),
           'seal_module_sha256': crd.seal_module_sha256(), 'gate_module_sha256': crd.gate_module_sha256(),
           'scenarios': [DC1], 'approver': 'operator-fixture', 'approver_is_human': True, 'adopted_at': '2026-11-13T00:00:00Z'}
    doc.update(over)
    for k in [k for k, v in doc.items() if v is mock.DEFAULT]:
        del doc[k]
    os.makedirs(os.path.join(store, 'approved'), exist_ok=True)
    with open(os.path.join(store, crd.ADOPTION_PATH), 'w') as f:
        json.dump(doc, f)


# ------------------------------------------------------------------ the contract
class Contract(unittest.TestCase):
    def test_contract_is_its_own_canonical_identity_and_extends_the_adopted_r2(self):
        self.assertEqual(crd.CONTRACT_SHA256, hashlib.sha256(
            json.dumps(crd.CONTRACT, sort_keys=True, separators=(',', ':')).encode()).hexdigest())
        self.assertEqual(crd.CONTRACT['contract_id'], 'odys.factory.v2.compound-recovery.dc1v2.v1')
        self.assertNotEqual(crd.CONTRACT_SHA256, cr.CONTRACT_SHA256)
        self.assertEqual(sorted(crd.CONTRACT['scenarios']), [DC1])
        sc = crd.CONTRACT['scenarios'][DC1]
        self.assertEqual((sc['token'], sc['scenario_version'], sc['relationship'], sc['actuators'], sc['recovery_anchors']),
                         ('E4/v11', 11, 'causal_chain', ['F-SERVICE-LATENCY', 'F-POD-CRASH'], ['', 'AFTER_CAUSE_REMOVAL']))
        self.assertEqual(crd.CONTRACT['post_cause_offset_ns'], 20 * cr.SECOND)
        self.assertEqual(crd.CONTRACT['phase_policy'], cr.CONTRACT['phase_policy'])
        self.assertEqual(crd.CONTRACT['checks'], cr.CONTRACT['checks'] + ['CR-GATE'])
        self.assertEqual(crd.CONTRACT['extends']['module_sha256'], R2_MODULE_SHA)
        self.assertEqual(crd.CONTRACT['extends']['contract_sha256'], R2_CONTRACT_SHA)
        # r2 (f38adc38 rebind): a new record path; the adopted r1 record (EVAL-COMPOUND-RECOVERY-DC1V2.ADOPTED.json) is kept
        self.assertEqual(crd.ADOPTION_PATH, 'approved/EVAL-COMPOUND-RECOVERY-DC1V2-R2.ADOPTED.json')
        self.assertNotEqual(crd.ADOPTION_PATH, cr.ADOPTION_RELPATH)
        self.assertEqual(crd.KEYS, {'DC-1v2': DC1})

    def test_planner_and_path_a_identities_match(self):
        c = pl.COMPOUNDS['DC-1v2']
        sc = crd.CONTRACT['scenarios'][DC1]
        self.assertEqual((c['id'], c['scenario'], c['relationship']), (DC1, sc['token'], sc['relationship']))
        self.assertEqual([pl.FAMILIES[m]['actuator'] for m in c['members']], sc['actuators'])
        self.assertEqual((A.DC1_ID, A.DC1_KEY, A.RELEASE_REVISION, A.GATE_FILE), (DC1, 'DC-1v2', crd.GATE_RELEASE, crd.GATE_FILE))
        self.assertEqual((ec.GATE_SCHEMA, ec.GATE_FILE), (crd.GATE_SCHEMA, crd.GATE_FILE))

    def test_docs_record_the_current_shas(self):
        with open(DOC) as f:
            doc = f.read()
        for sha in (crd.CONTRACT_SHA256, crd.module_sha256(), R2_MODULE_SHA, R2_CONTRACT_SHA, crd.seal_module_sha256(),
                    crd.gate_module_sha256(), common.sha256_file(SCRIPT)):
            self.assertIn(sha, doc)

    def test_the_module_never_writes_an_adoption(self):
        with open(crd.__file__) as f:
            src = f.read()
        self.assertNotIn("open(path, 'w", src)
        self.assertNotIn('write_once', src)
        self.assertNotIn("'w')", src)
        # as r2's own test: every open() is read-only binary, no file-system writes, and r2's record name never appears
        import ast
        for node in ast.walk(ast.parse(src)):
            if isinstance(node, ast.Call):
                fn = node.func
                fname = fn.attr if isinstance(fn, ast.Attribute) else getattr(fn, 'id', None)
                self.assertNotIn(fname, ('write', 'write_once', 'dump', 'makedirs', 'rename', 'replace', 'symlink', 'link',
                                         'mkdir', 'remove', 'unlink', 'chmod'), ast.dump(node)[:120])
                if fname == 'open':
                    modes = [a.value for a in node.args[1:2] if isinstance(a, ast.Constant)]
                    self.assertEqual(modes, ['rb'], 'every open() in the extension is read-only binary')
                    self.assertFalse(isinstance(fn, ast.Attribute) and getattr(fn.value, 'id', None) == 'os')
        self.assertNotIn(os.path.basename(cr.CONTRACT['adoption']['path']), src)


# ------------------------------------------------------------------ r2 is untouched
class R2Unchanged(r2t.Base):
    """r2's bytes, module state and verdicts for IC-2v2 / DC-2v2 / QW-1v2 are unchanged by this extension."""

    def snapshot(self):
        return (copy.deepcopy(cr.CONTRACT), cr.CONTRACT_SHA256, dict(cr.KEYS), cr.ADOPTION_RELPATH, cr.module_sha256,
                cr.module_sha256(), id(cr.CONTRACT))

    def r2_verdicts(self):
        out = [cr.evaluate(*(lambda s: (s[0], r2t.binding(r2t.DC2, s[0])))(self.e4()))['verdict'],
               cr.evaluate(*(lambda s: (s[0], r2t.binding(r2t.IC2, s[0])))(self.e3()))['verdict'],
               cr.evaluate(*(lambda s: (s[0], r2t.binding(r2t.QW1, s[0], svc_a='svc-009')))(
                   self.stage('e4v11_pos', {'F-ERROR-RATE': 'F-KAFKA-CONSUMER-SLOWDOWN'})))['verdict'],
               cr.evaluate(*(lambda s: (s[0], r2t.binding(r2t.DC2, s[0])))(self.stage('e4v11_neg_premature')))['verdict']]
        return out

    def test_r2_bytes_are_the_adopted_bytes(self):
        self.assertEqual(sm.sha256_file(cr.__file__), R2_MODULE_SHA)
        self.assertEqual(cr.module_sha256(), R2_MODULE_SHA)
        self.assertEqual(cr.CONTRACT_SHA256, R2_CONTRACT_SHA)
        self.assertEqual(cr.seal_module_sha256(), SEAL_SHA)

    def test_r2_state_and_verdicts_are_unchanged_by_a_dc1v2_evaluation(self):
        before, v_before = self.snapshot(), self.r2_verdicts()
        self.assertEqual(v_before, ['PASS', 'PASS', 'PASS', 'FAIL'])
        mods = set(sys.modules)
        sealed, _ = Base.stage(self)   # a DC-1 v2 stage (r2t.Base and Base share root / n)
        self.assertEqual(crd.evaluate(sealed, binding(sealed))['verdict'], 'PASS')
        store = os.path.join(self.root, 'store')
        adopt(store)
        self.assertTrue(crd.credit(sealed, binding(sealed), store)['recovery_credited'])
        self.assertTrue(crd.adoption_status(store)['adopted'])
        crd.binding_from_record('DC-1v2', {}, None)
        after = self.snapshot()
        self.assertEqual(before, after, 'r2 CONTRACT (value and object), CONTRACT_SHA256, KEYS, ADOPTION_RELPATH, module_sha256')
        self.assertEqual(self.r2_verdicts(), v_before)
        self.assertEqual(sorted(cr.KEYS), ['DC-2v2', 'IC-2v2', 'QW-1v2'], 'r2 still does not list DC-1 v2')
        self.assertEqual(sorted(cr.CONTRACT['scenarios']), sorted([r2t.IC2, r2t.DC2, r2t.QW1]))
        self.assertFalse([m for m in set(sys.modules) - mods if 'compound_recovery' in m], 'the private base is never registered')
        self.assertEqual(sm.sha256_file(cr.__file__), R2_MODULE_SHA)

    def test_r2_adoption_is_independent_of_the_dc1v2_adoption(self):
        store = os.path.join(self.root, 'store')
        r2t.adopt(store)
        self.assertTrue(cr.adoption_status(store)['adopted'])
        self.assertFalse(crd.adoption_status(store)['adopted'], 'the r2 record never adopts the DC-1 v2 extension')
        adopt(store)
        self.assertTrue(cr.adoption_status(store)['adopted'], 'the DC-1 v2 record does not disturb r2')
        os.remove(os.path.join(store, cr.ADOPTION_RELPATH))
        self.assertFalse(cr.adoption_status(store)['adopted'])
        self.assertTrue(crd.adoption_status(store)['adopted'])

    def test_r2_still_refuses_dc1v2_and_the_extension_refuses_the_r2_scenarios(self):
        sealed, _ = Base.stage(self)
        self.assertVerdict(cr.evaluate(sealed, binding(sealed)), 'FAIL', 'CR-BINDING', 'outside this contract')
        sealed, _ = self.e4()
        res = crd.evaluate(sealed, r2t.binding(r2t.DC2, sealed))
        self.assertVerdict(res, 'FAIL', 'CR-BINDING', 'outside this contract')


# ------------------------------------------------------------------ REAL fixtures
class RealFixtures(Base):
    def test_gated_positive_passes_with_every_check(self):
        res = self.verdict(self.stage())
        self.assertVerdict(res, 'PASS')
        self.assertEqual([c['id'] for c in res['checks']], crd.CONTRACT['checks'])
        self.assertEqual([m['recovery_anchor'] for m in res['members']], ['', 'AFTER_CAUSE_REMOVAL'])
        self.assertEqual(res['members'][1]['controller_recovery'], 'RECOVERY_NOT_OBSERVED')
        self.assertEqual((res['contract_id'], res['contract_sha256'], res['module_sha256'], res['base_module_sha256']),
                         (crd.CONTRACT['contract_id'], crd.CONTRACT_SHA256, crd.module_sha256(), R2_MODULE_SHA))
        self.assertEqual(res['gate']['retry_bound'], 2)
        self.assertEqual(res['gate']['projected_rps'], 160.75)
        self.assertEqual(res['scientific_qualification'], 'NOT_CLAIMED')
        self.assertIn('NOT_CLAIMED', res['recovery_claim'])

    def test_verbatim_refs_are_never_pass(self):
        self.assertVerdict(self.verdict(self.stage(refs=None)), 'INCONCLUSIVE', 'CR-MEMBERS', 'names no target service')

    def test_premature_recovery_is_fail(self):
        self.assertVerdict(self.verdict(self.stage('dc1v2_neg_premature')), 'FAIL', 'CR-RECOVERY-B')

    def test_cause_not_removed_is_fail(self):
        res = self.verdict(self.stage('dc1v2_neg_cause_not_removed'))
        self.assertEqual(res['verdict'], 'FAIL')
        self.assertIn('cause not removed', self.checks(res)['CR-MEMBERS']['detail'])
        self.assertEqual(self.checks(res)['CR-GATE']['status'], 'PASS', 'the gate admitted it; the recovery fails')

    def test_gate_refused_is_fail(self):
        res = self.verdict(self.stage('dc1v2_neg_gate_refused'))
        self.assertEqual(res['verdict'], 'FAIL')
        self.assertEqual(self.checks(res)['CR-GATE']['status'], 'FAIL')
        self.assertIn('REFUSED', self.checks(res)['CR-GATE']['detail'])

    def test_gate_absent_is_inconclusive_with_every_other_check_pass(self):
        res = self.verdict(self.stage('dc1v2_neg_gate_absent'))
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-GATE', 'no pre_injection_gate record')
        self.assertEqual([c['id'] for c in res['checks'] if c['status'] != 'PASS'], ['CR-GATE'])

    def test_wrong_token_is_fail(self):
        self.assertVerdict(self.verdict(self.stage('dc1v2_neg_wrong_token_e4v4')), 'FAIL', 'CR-IDENTITY', "('E4', 'E4', 4)")
        self.assertVerdict(self.verdict(self.stage(), executor_scenario='E4'), 'FAIL', 'CR-BINDING', 'executor token')
        self.assertVerdict(self.verdict(self.stage(), executor_scenario='E4/v10'), 'FAIL', 'CR-BINDING')


# ------------------------------------------------------------------ SYNTHETIC gate negatives
class GateNegatives(Base):
    def gate(self, **kw):
        def m(man, j):
            g = man['pre_injection_gate']
            rec = kw.pop('record', {})
            g['record'].update(rec)
            g.update(kw)
        return m

    def test_pin_mismatch_is_fail(self):
        # the plan stages another valid gate (ceiling 250): the manifest's gate sha is not the plan's pin
        res = self.verdict(self.stage(gate_doc={'amplification': 6.43, 'stress': 1.25, 'ceiling_rps': 250}))
        self.assertVerdict(res, 'FAIL', 'CR-GATE', 'is not the staged gate pin')
        res = self.verdict(self.stage(mutate=self.gate(sha256='e' * 64)))
        self.assertVerdict(res, 'FAIL', 'CR-GATE', 'is not the staged gate pin')

    def test_plan_without_a_gate_is_inconclusive(self):
        self.assertVerdict(self.verdict(self.stage(gate=False)), 'INCONCLUSIVE', 'CR-GATE', 'stages no pinned')

    def test_wrong_release_is_fail_and_missing_release_inconclusive(self):
        self.assertVerdict(self.verdict(self.stage(release=DD)), 'FAIL', 'CR-GATE', 'the plan ran release')
        self.assertVerdict(self.verdict(self.stage(plan_mutate=lambda p: p.pop('release'))), 'INCONCLUSIVE', 'CR-GATE',
                           'no release revision')

    def test_retry_bound_and_shape(self):
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(retry_bound=0, record={'retry_bound': 0}))), 'FAIL', 'CR-GATE',
                           'K >= 1')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(record={'retry_bound': 3}))), 'FAIL', 'CR-GATE',
                           'differs from the gate K')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(schema='arena.factory.pre-injection-screen.v2'))), 'FAIL',
                           'CR-GATE', 'schema')

    def test_projection_and_ceiling_bounds(self):
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(record={'projected_rps': 300.0}))), 'FAIL', 'CR-GATE',
                           'not projected < ceiling')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(record={'ceiling_rps': 301.0, 'projected_rps': 10.0}))), 'FAIL',
                           'CR-GATE')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(record={'projected_rps': None}))), 'INCONCLUSIVE', 'CR-GATE',
                           'not numeric')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(record={'unavailable_cause': 'unobserved'}))), 'FAIL',
                           'CR-GATE', 'unavailable cause')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(record={'verdict': 'MAYBE'}))), 'INCONCLUSIVE', 'CR-GATE')

    def test_the_record_must_have_screened_with_the_staged_gate(self):
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(record={'amplification': 7.0}))), 'FAIL', 'CR-GATE',
                           'the staged gate is')

    def test_missing_record_and_unverifiable_staged_gate_are_inconclusive(self):
        self.assertVerdict(self.verdict(self.stage(mutate=lambda m, j: m['pre_injection_gate'].pop('record'))), 'INCONCLUSIVE',
                           'CR-GATE', 'no screen record')
        sealed, ep = self.stage()
        os.chmod(os.path.join(os.path.dirname(sealed['stage_dir']), 'inputs', ec.GATE_FILE), 0o644)
        with open(os.path.join(os.path.dirname(sealed['stage_dir']), 'inputs', ec.GATE_FILE), 'a') as f:
            f.write(' ')
        self.assertVerdict(crd.evaluate(sealed, binding(sealed)), 'INCONCLUSIVE', 'CR-GATE', 'does not re-verify')

    def test_lane_cross_check_can_only_downgrade(self):
        sealed, _ = self.stage()
        with mock.patch('v2.rules.f02_lane.gate_evidence', return_value=(None, ['lane says no'])):
            self.assertVerdict(crd.evaluate(sealed, binding(sealed)), 'INCONCLUSIVE', 'CR-GATE', 'lane says no')
        bad, _ = self.stage(mutate=self.gate(record={'verdict': 'SCREEN_REFUSED'}))
        with mock.patch('v2.rules.f02_lane.gate_evidence', return_value=({}, [])):
            self.assertVerdict(crd.evaluate(bad, binding(bad)), 'FAIL', 'CR-GATE')


# ------------------------------------------------------------------ the r2 rules, applied to DC-1 v2
class R2RulesForDC1(Base):
    def test_anchor_offset_and_deferral(self):
        self.assertVerdict(self.verdict(self.stage(mutate=lambda m, j: fault(m, 1).update(recovery_anchor='EFFECT_END'))), 'FAIL',
                           'CR-RECOVERY-B')
        self.assertVerdict(self.verdict(self.stage(mutate=lambda m, j: fault(m, 1).update(
            recovery_deferral='DEFERRED_CAUSE_NOT_REMOVED'))), 'FAIL', 'CR-RECOVERY-B', 'deferred')

        def late(m, j):   # recovery start 1 ns past cause removal + 20 s
            r = fault(m, 1)['recovery']
            r['start'] = r2t.shift(r['start'], 1e-9)
            r['duration_ns'] -= 1
            c = fault(m, 1).get('recovery_confirmation') or {}
            if c:
                c['window_start'] = r['start']
                if isinstance(c.get('attribution'), dict):
                    c['attribution']['window_end'] = r['start']
        self.assertVerdict(self.verdict(self.stage(mutate=late)), 'FAIL', 'CR-RECOVERY-B', 'exactly 20 s')

    def test_members_order_services_and_journals(self):
        self.assertVerdict(self.verdict(self.stage(), members=[{'actuator': 'F-POD-CRASH', 'service': 'svc-orders'},
                                                               {'actuator': 'F-SERVICE-LATENCY', 'service': 'svc-cart'}]),
                           'FAIL', 'CR-BINDING')
        self.assertVerdict(self.verdict(self.stage(), svc_b='svc-cart'), 'FAIL', 'CR-BINDING', 'distinct services')
        self.assertVerdict(self.verdict(self.stage(), svc_a='svc-other'), 'FAIL', 'CR-MEMBERS', 'expected svc-other')
        sealed = self.stage(extra={'run/journal/ep-cre-dc1v2-pos-0001/F-ERROR-RATE.json': {}})
        self.assertVerdict(self.verdict(sealed), 'FAIL', 'CR-MEMBERS', 'journals other than the two members')

    def test_planned_episode_policy_aggregate_and_seal(self):
        self.assertVerdict(self.verdict(self.stage(), episode_id='ep-other'), 'FAIL', 'CR-IDENTITY')
        self.assertVerdict(self.verdict(self.stage(), plan_sha256='f' * 64), 'FAIL', 'CR-IDENTITY')
        self.assertVerdict(self.verdict(self.stage(mutate=lambda m, j: m['phases']['policy'].update(recovery_consecutive=2))),
                           'FAIL', 'CR-POLICY')
        self.assertVerdict(self.verdict(self.stage(mutate=lambda m, j: m['decision'].update(recovery_class='NOT_RECOVERED'))),
                           'FAIL', 'CR-AGGREGATE')
        self.assertVerdict(self.verdict(self.stage(mutate=lambda m, j: fault(m, 0).update(applied_at='yesterday'))),
                           'INCONCLUSIVE', 'CR-TIMESTAMPS')
        res = self.verdict(self.stage(seal=False))
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-SEAL')
        self.assertEqual(self.checks(res)['CR-GATE']['status'], 'NOT_EVALUATED')

    def test_never_raises(self):
        for s, b in ((None, None), ({'status': 'OK', 'stage_dir': 7, 'sha256': 'x'}, {}), ('x', [1])):
            self.assertIn(crd.evaluate(s, b)['verdict'], ('FAIL', 'INCONCLUSIVE'))
        self.assertFalse(crd.credit(None, None, None)['recovery_credited'])
        self.assertFalse(crd.credit_record('DC-1v2', None, None)['recovery_credited'])
        self.assertFalse(crd.adoption_status(7)['adopted'])


# ------------------------------------------------------------------ the pinned base
class PinnedBase(Base):
    def test_a_changed_base_is_inconclusive_and_not_adopted(self):
        sealed, _ = self.stage()
        store = os.path.join(self.root, 'store')
        adopt(store)
        self.assertTrue(crd.credit(sealed, binding(sealed), store)['recovery_credited'])
        tampered = os.path.join(self.root, 'compound_recovery.py')
        with open(cr.__file__, 'rb') as f:
            raw = f.read()
        with open(tampered, 'wb') as f:
            f.write(raw.replace(b"'post_cause_offset_ns': 20 * SECOND", b"'post_cause_offset_ns': 21 * SECOND"))
        with mock.patch.object(crd, 'BASE_MODULE', tampered):
            res = crd.evaluate(sealed, binding(sealed))
            self.assertVerdict(res, 'INCONCLUSIVE', 'CR-BASE', 'this contract extends the adopted r2')
            self.assertFalse(crd.adoption_status(store)['adopted'])
            self.assertFalse(crd.credit(sealed, binding(sealed), store)['recovery_credited'])


# ------------------------------------------------------------------ adoption
class Adoption(Base):
    def test_fail_closed_without_a_valid_record(self):
        store = os.path.join(self.root, 'store')
        self.assertFalse(crd.adoption_status(None)['adopted'])
        self.assertFalse(crd.adoption_status(store)['adopted'])
        adopt(store)
        self.assertTrue(crd.adoption_status(store)['adopted'], crd.adoption_status(store)['problems'])
        for field, bad in (('approver_is_human', 'true'), ('contract_sha256', cr.CONTRACT_SHA256), ('module_sha256', R2_MODULE_SHA),
                           ('base_module_sha256', 'b' * 64), ('base_module_sha256', mock.DEFAULT),
                           ('gate_module_sha256', 'c' * 64), ('gate_module_sha256', mock.DEFAULT),
                           ('seal_module_sha256', 'd' * 64), ('contract_revision', 'r1'), ('scenarios', [r2t.DC2]),
                           ('scenarios', [DC1, r2t.DC2]), ('contract_id', cr.CONTRACT['contract_id']), ('approver', ''),
                           ('adopted_at', 'soon'), ('decision', 'ADOPT')):
            os.remove(os.path.join(store, crd.ADOPTION_PATH))
            adopt(store, **{field: bad})
            st = crd.adoption_status(store)
            self.assertFalse(st['adopted'], (field, bad))
            self.assertTrue(any(field in p for p in st['problems']), st['problems'])
        os.remove(os.path.join(store, crd.ADOPTION_PATH))
        real = os.path.join(self.root, 'elsewhere.json')
        adopt(os.path.join(self.root, 'other'))
        shutil.copy(os.path.join(self.root, 'other', crd.ADOPTION_PATH), real)
        os.symlink(real, os.path.join(store, crd.ADOPTION_PATH))
        self.assertFalse(crd.adoption_status(store)['adopted'], 'a symlinked record is refused')

    def test_credit_needs_pass_and_adoption(self):
        store = os.path.join(self.root, 'store')
        sealed, _ = self.stage()
        self.assertFalse(crd.credit(sealed, binding(sealed), store)['recovery_credited'], 'PASS without adoption is no claim')
        adopt(store)
        c = crd.credit(sealed, binding(sealed), store)
        self.assertTrue(c['recovery_credited'], c['reason'])
        self.assertIn(crd.CONTRACT['contract_id'], c['reason'])
        nogate, _ = self.stage('dc1v2_neg_gate_absent')
        self.assertFalse(crd.credit(nogate, binding(nogate), store)['recovery_credited'], 'adoption never credits an INCONCLUSIVE')
        bad, _ = self.stage('dc1v2_neg_premature')
        self.assertFalse(crd.credit(bad, binding(bad), store)['recovery_credited'], 'adoption never credits a FAIL')

    def test_binding_from_record_reads_the_gate_from_the_hashed_plan(self):
        sealed, ep = self.stage()
        pp = os.path.join(os.path.dirname(sealed['stage_dir']), 'PLAN.json')
        rec = {'steps': [{'family': 'F02', 'target': {'selector': {'name': 'svc-cart'}}},
                         {'family': 'F01', 'target': {'selector': {'name': 'svc-orders'}}}], 'evidence': {'sealed': sealed}}
        b = crd.binding_from_record('DC-1v2', rec, pp)
        want = binding(sealed)
        self.assertEqual({k: b.get(k) for k in want}, want)
        self.assertEqual(crd.evaluate(sealed, b)['verdict'], 'PASS')
        store = os.path.join(self.root, 'store')
        adopt(store)
        self.assertTrue(crd.credit_record('DC-1v2', rec, store)['recovery_credited'])
        self.assertIsNone(crd.binding_from_record('DC-1v2', rec, None)['gate_sha256'])


# ------------------------------------------------------------------ wiring: classify, family_status, scorecard
class Wiring(Base):
    EID = pl.experiment_id('odys-factory/5e5e0005/DC-1v2', 'dc-1v2.1')

    def record(self, sealed, ep, recovery='RECOVERED', eid=None):
        return {'experiment_id': eid or self.EID, 'seed': None,
                'steps': [{'family': 'F02', 'step_id': 'a', 'target': {'selector': {'name': 'svc-cart'}}},
                          {'family': 'F01', 'step_id': 'b', 'target': {'selector': {'name': 'svc-orders'}}}],
                'episode_result': {'result': 'VALID_EPISODE', 'fault_manifestation': 'OBSERVED', 'reasons': []},
                'cleanup': {'status': 'CLEAN'}, 'outcome': 'COMPLETED', 'evidence': {'sealed': sealed},
                'verdict': {'guard_outcome': 'EXPERIMENT_EXITED', 'recovery': recovery, 'episode_id': ep}}

    def store_run(self, store, ep, name='dc1v2_pos', recovery='RECOVERED', **kw):
        """runs/<ep>/{PLAN.json, inputs/gate, state} + runs/<ep>-lifecycle/EPISODE.json from the fixture stage, with an archive."""
        src, fx_ep = self.stage(name, **kw)
        rd = os.path.join(store, 'runs', ep)
        shutil.copytree(os.path.dirname(src['stage_dir']), rd)
        st = os.path.join(rd, 'state')
        pp = os.path.join(rd, 'PLAN.json')
        plan = common.read_json(pp)
        g = plan['experiment']['files'].get(ec.GATE_FILE)
        if g:
            g['path'] = os.path.join(rd, 'inputs', ec.GATE_FILE)
        with open(pp, 'w') as f:
            json.dump(plan, f)
        with open(os.path.join(st, 'STAGE-SUMMARY.json'), 'w') as f:
            json.dump({'plan_sha256': sm.sha256_file(pp)}, f)
        os.remove(os.path.join(st, sm.MANIFEST))
        arc = os.path.join(st, 'run', 'archive', 'episodes', fx_ep)
        os.makedirs(arc)
        with open(os.path.join(arc, 'archive.tar.zst'), 'wb') as f:
            f.write(b'archive')
        with open(os.path.join(arc, 'archive.sha256'), 'w') as f:
            f.write(common.sha256_file(os.path.join(arc, 'archive.tar.zst')) + '  archive.tar.zst\n')
        sealed = r2t.seal_dir(st)
        os.makedirs(rd + '-lifecycle')
        rec = self.record(sealed, fx_ep, recovery)
        common.write_once(os.path.join(rd + '-lifecycle', 'EPISODE.json'), rec)
        return rec, fx_ep

    def test_scenario_identity_routes_to_dc1v2(self):
        self.assertEqual(fc.scenario_identity({'experiment_id': self.EID, 'steps': [{}, {}]}), 'DC-1v2')

    def test_campaign_classify_dc1v2_needs_pass_and_adoption(self):
        store = os.path.join(self.root, 'store')
        rec, _ = self.store_run(store, 'ep-d1')
        res, why, _ = cm.classify(rec, store)
        self.assertEqual(res, 'INCONCLUSIVE')
        self.assertTrue(any('not credited' in w for w in why), why)
        self.assertIn('not adopted', ' '.join(why))
        self.assertEqual(cm.classify(rec)[0], 'INCONCLUSIVE', 'no store: adoption fails closed')
        adopt(store)
        res, why, unsafe = cm.classify(rec, store)
        self.assertEqual((res, unsafe), ('PASS', False))
        self.assertEqual(len(why), 1)
        self.assertIn('DC-1v2 recovery recovery credited under %s r2' % crd.CONTRACT['contract_id'], why[0])
        self.assertEqual(cm.classify(dict(rec, verdict=dict(rec['verdict'], recovery='NOT_RECOVERED')), store)[0], 'INCONCLUSIVE',
                         'the aggregate recovery is still required')
        nogate, _ = self.store_run(store, 'ep-d2', 'dc1v2_neg_gate_absent')
        self.assertEqual(cm.classify(nogate, store)[0], 'INCONCLUSIVE')
        r2t.adopt(store)
        os.remove(os.path.join(store, crd.ADOPTION_PATH))
        self.assertEqual(cm.classify(rec, store)[0], 'INCONCLUSIVE', 'the r2 adoption never credits DC-1 v2')

    def test_family_status_dc1v2_needs_pass_and_adoption(self):
        store = os.path.join(self.root, 'store')
        _, ep_ok = self.store_run(store, 'ep-d1')
        _, ep_bad = self.store_run(store, 'ep-d2', 'dc1v2_neg_premature')
        st = fc.family_status(store, ('DC-1v2',))['DC-1v2']
        self.assertEqual((st['LIVE_VERIFIED'], sorted(st['manifestation_only_episodes'])), ('NO', sorted([ep_ok, ep_bad])))
        self.assertEqual(st['compound_recovery']['contract_id'], crd.CONTRACT['contract_id'])
        self.assertEqual(st['compound_recovery']['episodes'][ep_ok]['verdict'], 'PASS')
        self.assertFalse(st['compound_recovery']['adopted'])
        self.assertIn('does not list', st['recovery_credit'], 'the bound Path A contract text is unchanged')
        adopt(store)
        st = fc.family_status(store, ('DC-1v2',))['DC-1v2']
        self.assertEqual((st['LIVE_VERIFIED'], st['live_episodes'], st['manifestation_only_episodes']), ('YES', [ep_ok], [ep_bad]))
        self.assertEqual(st['compound_recovery']['episodes'][ep_bad]['verdict'], 'FAIL')

    def test_scorecard_reports_the_dc1v2_claim(self):
        store = os.path.join(self.root, 'store')
        rec, ep = self.store_run(store, 'ep-d1')
        rd = os.path.join(store, 'runs', 'ep-d1')

        def card(n):
            out = os.path.join(self.root, 'card%d' % n)
            os.makedirs(out)
            prepared = {'plan_path': os.path.join(rd, 'PLAN.json'), 'episode_id': ep, 'plan_sha256': 'p' * 64,
                        'selection': {'family': 'DC-1v2', 'key': 'dc-1v2.1', 'seed': 9, 'service_count': 17, 'explanation': 'x'}}
            c = fc.scorecard(prepared, rec, out, store_root=store)
            with open(os.path.join(out, 'SCORECARD.md')) as f:
                return c, f.read()
        c, md = card(1)
        self.assertEqual((c['compound_recovery']['contract_id'], c['compound_recovery']['verdict'],
                          c['compound_recovery']['recovery_credited']), (crd.CONTRACT['contract_id'], 'PASS', False))
        self.assertIn('recovery credited NO', md)
        adopt(store)
        c, md = card(2)
        self.assertTrue(c['compound_recovery']['recovery_credited'], c['compound_recovery']['reason'])
        self.assertIn('recovery credited YES', md)


# ------------------------------------------------------------------ r1 (independent review 1)
class Review1(Base):
    """Review 1 findings: each test fails on r0 (2edd481)."""

    def gate(self, **rec):
        return lambda m, j: m['pre_injection_gate']['record'].update(rec)

    def test_r1_revision_supersedes_r0(self):
        # r2 (f38adc38 rebind) supersedes r0 and the adopted r1; only the release set changed
        self.assertEqual(crd.CONTRACT['contract_revision'], 'r2')
        self.assertEqual(crd.CONTRACT['supersedes'][0], {'revision': 'r0', 'contract_sha256': R0_CONTRACT_SHA, 'adopted': False})
        self.assertEqual(crd.CONTRACT['supersedes'][1]['contract_sha256'], R1_CONTRACT_SHA)
        self.assertNotIn(crd.CONTRACT_SHA256, (R0_CONTRACT_SHA, R1_CONTRACT_SHA))
        self.assertEqual(crd.GATE_RELEASES, (AF, F38, '3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53'))

    def test_minor4_provenance_names_exactly_the_gate_release(self):
        self.assertVerdict(self.verdict(self.stage(provenance=None)), 'FAIL', 'CR-GATE', 'needs exactly one of')
        self.assertVerdict(self.verdict(self.stage(provenance=AF + SCRATCH)), 'FAIL', 'CR-GATE', SCRATCH)
        self.assertVerdict(self.verdict(self.stage(provenance=DD)), 'FAIL', 'CR-GATE', 'source revision')
        self.assertVerdict(self.verdict(self.stage(provenance=AF[:12])), 'FAIL', 'CR-GATE')
        self.assertVerdict(self.verdict(self.stage(provenance='')), 'INCONCLUSIVE', 'CR-GATE', 'no source revision')
        self.assertVerdict(self.verdict(self.stage(mutate=lambda m, j: m['provenance'].update(source_modified=True))), 'FAIL',
                           'CR-GATE', 'modified source tree')
        self.assertVerdict(self.verdict(self.stage()), 'PASS')

    def test_minor3_metric_and_baseline_median(self):
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(metric='external_http_rps'))), 'FAIL', 'CR-GATE', 'metric')
        self.assertVerdict(self.verdict(self.stage(mutate=lambda m, j: m['pre_injection_gate']['record'].pop('metric'))),
                           'INCONCLUSIVE', 'CR-GATE', 'metric')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(baseline_median_rps=0))), 'FAIL', 'CR-GATE', 'finite and > 0')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(baseline_median_rps=-1))), 'FAIL', 'CR-GATE')
        self.assertVerdict(self.verdict(self.stage(
            mutate=lambda m, j: m['pre_injection_gate']['record'].pop('baseline_median_rps'))), 'INCONCLUSIVE', 'CR-GATE',
            'no baseline median')

    def test_minor3_projection_is_recomputed(self):
        # 150 < 300 passes every r0 bound, but 10 x 6.43 x 2 x 1.25 = 160.75
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(projected_rps=150.0))), 'FAIL', 'CR-GATE', 'B x A x K x stress')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(baseline_median_rps=9.0))), 'FAIL', 'CR-GATE',
                           'B x A x K x stress')
        self.assertVerdict(self.verdict(self.stage(mutate=self.gate(projected_rps=160.75 * (1 + 1e-12)))), 'PASS')

    def test_minor3_baseline_window(self):
        def g(**kw):
            return lambda m, j: m['pre_injection_gate']['record'].update(kw)
        self.assertVerdict(self.verdict(self.stage(mutate=g(baseline_start='2026-09-01T11:59:00Z'))), 'FAIL', 'CR-GATE',
                           'outside the episode')
        self.assertVerdict(self.verdict(self.stage(mutate=g(baseline_end='2026-09-01T12:03:00Z'))), 'FAIL', 'CR-GATE',
                           'after the first member application')
        self.assertVerdict(self.verdict(self.stage(mutate=g(baseline_end='2026-09-01T12:00:01Z'))), 'FAIL', 'CR-GATE',
                           'ends before it starts')
        self.assertVerdict(self.verdict(self.stage(mutate=lambda m, j: m['pre_injection_gate']['record'].pop('baseline_end'))),
                           'INCONCLUSIVE', 'CR-GATE', 'not dated')
        self.assertVerdict(self.verdict(self.stage(mutate=g(baseline_start='soon'))), 'INCONCLUSIVE', 'CR-GATE', 'not dated')

    def test_minor3_k_is_the_d2_presigned_k(self):
        sealed, _ = self.stage()
        self.assertVerdict(crd.evaluate(sealed, binding(sealed, presign_retry_bound=3)), 'FAIL', 'CR-GATE', 'pre-signed K 3')
        self.assertVerdict(crd.evaluate(sealed, binding(sealed, presign_retry_bound=2)), 'PASS')
        self.assertVerdict(crd.evaluate(sealed, binding(sealed, presign_retry_bound=None)), 'PASS')
        pp = os.path.join(os.path.dirname(sealed['stage_dir']), 'PLAN.json')
        rec = {'steps': [{'family': 'F02', 'target': {'selector': {'name': 'svc-cart'}, 'dc1_presign': {'retry_bound': 3}}},
                         {'family': 'F01', 'target': {'selector': {'name': 'svc-orders'}}}], 'evidence': {'sealed': sealed}}
        b = crd.binding_from_record('DC-1v2', rec, pp)
        self.assertEqual(b['presign_retry_bound'], 3)
        self.assertVerdict(crd.evaluate(sealed, b), 'FAIL', 'CR-GATE', 'pre-signed K')
        rec['steps'][0]['target']['dc1_presign']['retry_bound'] = 2
        self.assertVerdict(crd.evaluate(sealed, crd.binding_from_record('DC-1v2', rec, pp)), 'PASS')

    def test_nit7_base_sha_problem_text(self):
        store = os.path.join(self.root, 'store')
        adopt(store)
        tampered = os.path.join(self.root, 'compound_recovery.py')
        with open(cr.__file__, 'rb') as f:
            raw = f.read()
        with open(tampered, 'wb') as f:
            f.write(raw + b'\n')
        with mock.patch.object(crd, 'BASE_MODULE', tampered):
            probs = crd.adoption_status(store)['problems']
        want = 'on disk hashes to %s, not the pinned adopted r2 %s' % (sm.sha256_file(tampered), R2_MODULE_SHA)
        self.assertTrue(any(want in p for p in probs), probs)

    def test_nit7_output_says_credited(self):
        w = Wiring('test_scenario_identity_routes_to_dc1v2')
        w.root, w.n = self.root, 100
        store = os.path.join(self.root, 'store')
        rec, ep = w.store_run(store, 'ep-d1')
        st = fc.family_status(store, ('DC-1v2',))['DC-1v2']
        self.assertIn('does not list', st['recovery_credit'])
        self.assertIn('NOT adopted', st['recovery_credit'])
        adopt(store)
        st = fc.family_status(store, ('DC-1v2',))['DC-1v2']
        self.assertTrue(st['recovery_credit'].startswith('CREDITED under %s r2' % crd.CONTRACT['contract_id']),
                        st['recovery_credit'])
        self.assertIn(ep, st['recovery_credit'])
        self.assertEqual(st['compound_recovery']['contract_revision'], 'r2')
        self.assertIn('credited under', ' '.join(cm.classify(rec, store)[1]))
        # adopted but not credited: the stale "a new evaluator revision ... is required" note is not printed
        bad = dict(rec, verdict=dict(rec['verdict'], recovery='NOT_RECOVERED'))
        res, why, _ = cm.classify(bad, store)
        self.assertEqual(res, 'INCONCLUSIVE')
        self.assertNotIn('a new evaluator revision', ' '.join(why))
        self.assertIn('not credited by %s r2' % crd.CONTRACT['contract_id'], ' '.join(why))
        os.remove(os.path.join(store, crd.ADOPTION_PATH))
        self.assertIn('a new evaluator revision', ' '.join(cm.classify(bad, store)[1]), 'not adopted: the Path A note stands')


class Review1Script(unittest.TestCase):
    """Review 1 MINOR-8: the adoption script, run non-interactively on scratch stores only (never the real store)."""

    def setUp(self):
        self.root = tempfile.mkdtemp(prefix='cr-dc1v2-script-')
        self.addCleanup(shutil.rmtree, self.root, True)
        self.repo = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..'))

    def run_script(self, store, answers):
        import subprocess
        env = dict(os.environ, ODYS_FACTORY_STORE=store, ODYS_REPO=self.repo)
        p = subprocess.run(['bash', SCRIPT], input=answers, env=env, capture_output=True, text=True, timeout=120)
        return p.returncode, p.stdout + p.stderr

    def store(self, name):
        s = os.path.join(self.root, name)
        os.makedirs(os.path.join(s, 'approved'))
        return s

    def test_decision_must_be_adopt_or_contain_the_contract_sha(self):
        s = self.store('a')
        rc, out = self.run_script(s, 'tester\nyes\n')
        self.assertNotEqual(rc, 0)
        self.assertIn('exactly ADOPT', out)
        self.assertFalse(os.path.exists(os.path.join(s, crd.ADOPTION_PATH)))
        rc, out = self.run_script(s, 'tester\nadopt\n')
        self.assertNotEqual(rc, 0, 'only the exact keyword')
        rc, out = self.run_script(s, 'tester\nI adopt contract %s for DC-1v2 diagnostic recovery only\n' % crd.CONTRACT_SHA256)
        self.assertEqual(rc, 0, out)
        self.assertTrue(crd.adoption_status(s)['adopted'])
        self.assertEqual(oct(os.stat(os.path.join(s, crd.ADOPTION_PATH)).st_mode & 0o777), '0o444')
        rc, out = self.run_script(s, 'tester\nADOPT\n')
        self.assertNotEqual(rc, 0)
        self.assertIn('already exists', out)

    def test_adopt_keyword_and_symlinked_approved_is_refused(self):
        s = self.store('b')
        rc, out = self.run_script(s, 'tester\nADOPT\n')
        self.assertEqual(rc, 0, out)
        self.assertIn('adoption_status: adopted True', out)
        real = self.store('elsewhere')
        link = os.path.join(self.root, 'c')
        os.makedirs(link)
        os.symlink(os.path.join(real, 'approved'), os.path.join(link, 'approved'))
        rc, out = self.run_script(link, 'tester\nADOPT\n')
        self.assertNotEqual(rc, 0)
        self.assertIn('symlinked approved/ is refused', out)
        self.assertEqual(os.listdir(os.path.join(real, 'approved')), [], 'nothing written through the symlink')

    def test_a_record_that_does_not_adopt_exits_non_zero(self):
        with open(SCRIPT) as f:
            src = f.read()
        self.assertIn("if st['adopted'] is not True:\n    sys.exit('NOT ADOPTED", src)
        self.assertIn('O_NOFOLLOW', src)


# ------------------------------------------------------------------ the operator adoption script
class OperatorScript(unittest.TestCase):
    def test_script_pins_the_current_shas_and_is_human_only(self):
        with open(SCRIPT) as f:
            src = f.read()
        self.assertIn('HUMAN-ONLY', src)
        for sha in (crd.CONTRACT_SHA256, crd.module_sha256(), crd.base_module_sha256(), crd.seal_module_sha256(),
                    crd.gate_module_sha256()):
            self.assertIn(sha, src)
        self.assertIn('O_EXCL', src)
        self.assertIn('0o444', src)
        self.assertIn('adoption_status', src)


class FixtureProvenance(unittest.TestCase):
    def test_fixture_bytes_are_the_recorded_harness_output(self):
        prov = common.read_json(os.path.join(FX, 'PROVENANCE.json'))
        self.assertEqual(prov['generator']['source_revision'], AF_FIXTURE)
        for rel, sha in prov['files'].items():
            self.assertEqual(sm.sha256_file(os.path.join(FX, rel)), sha, rel)
        listed = set(prov['files'])
        on_disk = {os.path.relpath(p, FX) for p in glob.glob(os.path.join(FX, '*', 'run', '**', '*.json'), recursive=True)}
        self.assertEqual(listed, on_disk)
        self.assertEqual(sm.sha256_file(os.path.join(FX, ec.GATE_FILE)), prov['gate_file']['sha256'])
        self.assertEqual(prov['gate_file']['sha256'], '23f14579b4862dd444f9cea6bd125bef0abbdb1993485d43507af948ade29275')
        self.assertEqual(sm.sha256_file(os.path.join(FX, 'zz_scratch_dc1v2_fixture_test.go.txt')),
                         prov['generator']['scratch_test_sha256'])
        for name in prov['cases']:
            m = common.read_json(glob.glob(os.path.join(FX, name, 'run', 'dataset', 'ep-*.json'))[0])
            self.assertTrue(m['provenance']['source_revision'].startswith(AF_FIXTURE), name)


if __name__ == '__main__':
    unittest.main()
