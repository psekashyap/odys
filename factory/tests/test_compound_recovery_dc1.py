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
from factory import common, executor_config as ec, factory_cli as fc, planner as pl  # noqa: E402
from factory.evaluator import compound_recovery as cr, compound_recovery_dc1 as crd, seal as sm  # noqa: E402
from factory.rules import f02_path_a as A  # noqa: E402
import test_compound_recovery as r2t  # noqa: E402  (r2's own fixture helpers, reused read-only)

HERE = os.path.dirname(os.path.abspath(__file__))
FX = os.path.join(HERE, 'fixtures', 'compound_recovery_dc1')
DC1 = 'V2-DC-1:F02>F01/v2'
# AF_FIXTURE: the revision whose Go harness wrote the REAL fixtures (af2ad14). AF: the release the gate contract is bound to
# (72427b7 since the joint rebinding, F02-PATHA-DC1V2-REBIND-72427B7.md). The harness, dataset and gate source are identical
# at both revisions, so the DERIVED provenance rewrite targets AF; the REAL bytes keep AF_FIXTURE + SCRATCH.
AF_FIXTURE = 'af2ad14de90c1f50373dfe4e690ef00fc12aecec'
AF = '72427b77eb70b2c86df32ba21b2e254eab12db0c'
R1_CONTRACT_SHA = '6ab14c547fbb3573057fd8c699b995c43255df7aa467a60f88379114e6e5c89c'   # r1, adopted 2026-11-13 (kept)
SCRATCH = '-SCRATCH-HARNESS'   # the fixture generator's test-only provenance marker, never accepted by the evaluator
R0_CONTRACT_SHA = '1cfa5fd60addeb33b5e5a22a7ff37fc1e2715ca4c25f03e953609ec1388b1253'
DD = 'dd843a6a63bba2dec26fe3a87ca237f022736644'
REFS = {'F-SERVICE-LATENCY': 'target/svc-cart', 'F-POD-CRASH': 'target/svc-orders'}
R2_CONTRACT_SHA = 'd1301d440292d67f7107f8cc95ce0ed69904b6865d40d89f86eb3d7a26a47d07'   # base r2 (superseded by base r3)
R3_CONTRACT_SHA = 'd7e78ecd62b8d92797d26f3e643dcca4af249aca7eda98d631ff07683c27c015'   # this extension's r2 (crd at 4f9a190)
BASE_R3_CONTRACT_SHA = 'd1ae6c453a394b90b34e8a842f4109e22b7e25cd3786dc61bcba75e3340291da'   # base r3: + load-profile versions
DC1_R3_CONTRACT_SHA = '2622de11c681f082f5a7b8823aacf56522ce29416e2daf8b71c4ebea8bcb3726'    # this extension's r3 (superseded)
# re-pinned 2026-12-10: base r4 (cd189345, owner instruction 2026-12-09: an E4 cause removed by an attributed ODYS remediation
# keeps the effect member's own start in contract) moved without this extension, so CR-BASE refused every DC-1 v2 episode;
# the extension's r4 extends base r4 and states the same e4_remediated_cause
BASE_R4_CONTRACT_SHA = '00261aec32b6b92725e30bed9cdb2d239c714fbba9d87ada7f4be18cb5749234'   # base r4: + e4_remediated_cause
DC1_R4_CONTRACT_SHA = 'f3cb9c008dcb4270afbdc8b11a490e0dcae03acaa7d2403e17048225ee8066cf'    # this extension's r4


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


# ------------------------------------------------------------------ the contract
class Contract(unittest.TestCase):
    def test_contract_is_its_own_canonical_identity_and_extends_r2(self):
        self.assertEqual(crd.CONTRACT_SHA256, hashlib.sha256(
            json.dumps(crd.CONTRACT, sort_keys=True, separators=(',', ':')).encode()).hexdigest())
        self.assertEqual(crd.CONTRACT['contract_id'], 'odys.factory.v2.compound-recovery.dc1v2.v1')
        self.assertNotEqual(crd.CONTRACT_SHA256, cr.CONTRACT_SHA256)
        self.assertEqual(sorted(crd.CONTRACT['scenarios']), [DC1])
        sc = crd.CONTRACT['scenarios'][DC1]
        self.assertEqual((sc['token'], sc['scenario_version'], sc['load_profile_version'], sc['relationship'], sc['actuators'],
                          sc['recovery_anchors']),
                         ('E4/v11', 11, 14, 'causal_chain', ['F-SERVICE-LATENCY', 'F-POD-CRASH'], ['', 'AFTER_CAUSE_REMOVAL']))
        self.assertEqual(crd.CONTRACT['post_cause_offset_ns'], 20 * cr.SECOND)
        self.assertEqual(crd.CONTRACT['phase_policy'], cr.CONTRACT['phase_policy'])
        self.assertEqual(crd.CONTRACT['checks'], cr.CONTRACT['checks'] + ['CR-GATE'])
        self.assertEqual((crd.CONTRACT['extends']['contract_revision'], crd.CONTRACT['extends']['contract_sha256']),
                         ('r4', BASE_R4_CONTRACT_SHA))
        self.assertEqual(crd.CONTRACT['e4_remediated_cause'], cr.CONTRACT['e4_remediated_cause'])

    def test_no_source_is_pinned(self):
        # Rule 6: the contract binds data (r2's contract content), never the bytes of our own source
        for name in ('BASE_MODULE_SHA256', 'module_sha256', 'base_module_sha256', 'seal_module_sha256', 'gate_module_sha256',
                     'lane_module_sha256', 'GATE_MODULE', 'LANE_MODULE'):
            self.assertFalse(hasattr(crd, name), name)
        self.assertNotIn('module_sha256', json.dumps(crd.CONTRACT))
        self.assertNotIn('adoption', crd.CONTRACT)
        self.assertEqual(crd.KEYS, {'DC-1v2': DC1})

    def test_planner_and_path_a_identities_match(self):
        c = pl.COMPOUNDS['DC-1v2']
        sc = crd.CONTRACT['scenarios'][DC1]
        self.assertEqual((c['id'], c['scenario'], c['relationship']), (DC1, sc['token'], sc['relationship']))
        self.assertEqual([pl.FAMILIES[m]['actuator'] for m in c['members']], sc['actuators'])
        self.assertEqual((A.DC1_ID, A.DC1_KEY, A.GATE_FILE), (DC1, 'DC-1v2', crd.GATE_FILE))
        self.assertEqual((ec.GATE_SCHEMA, ec.GATE_FILE), (crd.GATE_SCHEMA, crd.GATE_FILE))

    def test_contract_shas_are_pinned(self):
        # recorded by the specification (the module docstrings)
        self.assertEqual(crd.CONTRACT_SHA256, DC1_R4_CONTRACT_SHA)
        self.assertEqual(crd.BASE_CONTRACT_SHA256, BASE_R4_CONTRACT_SHA)
        self.assertEqual(cr.CONTRACT_SHA256, BASE_R4_CONTRACT_SHA)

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
        return (copy.deepcopy(cr.CONTRACT), cr.CONTRACT_SHA256, dict(cr.KEYS), cr.module_sha256,
                cr.module_sha256(), id(cr.CONTRACT))

    def r2_verdicts(self):
        out = [cr.evaluate(*(lambda s: (s[0], r2t.binding(r2t.DC2, s[0])))(self.e4()))['verdict'],
               cr.evaluate(*(lambda s: (s[0], r2t.binding(r2t.IC2, s[0])))(self.e3()))['verdict'],
               cr.evaluate(*(lambda s: (s[0], r2t.binding(r2t.QW1, s[0], svc_a='svc-009')))(
                   self.stage('e4v11_pos', {'F-ERROR-RATE': 'F-KAFKA-CONSUMER-SLOWDOWN'})))['verdict'],
               cr.evaluate(*(lambda s: (s[0], r2t.binding(r2t.DC2, s[0])))(self.stage('e4v11_neg_premature')))['verdict']]
        return out

    def test_r2_state_and_verdicts_are_unchanged_by_a_dc1v2_evaluation(self):
        before, v_before, r2_bytes = self.snapshot(), self.r2_verdicts(), sm.sha256_file(cr.__file__)
        self.assertEqual(v_before, ['PASS', 'PASS', 'PASS', 'FAIL'])
        mods = set(sys.modules)
        sealed, _ = Base.stage(self)   # a DC-1 v2 stage (r2t.Base and Base share root / n)
        self.assertEqual(crd.evaluate(sealed, binding(sealed))['verdict'], 'PASS')
        store = os.path.join(self.root, 'store')
        self.assertTrue(crd.credit(sealed, binding(sealed), store)['recovery_credited'])
        crd.binding_from_record('DC-1v2', {}, None)
        after = self.snapshot()
        self.assertEqual(before, after, 'r2 CONTRACT (value and object), CONTRACT_SHA256, KEYS, module_sha256')
        self.assertEqual(self.r2_verdicts(), v_before)
        self.assertEqual(sorted(cr.KEYS), ['DC-2v2', 'IC-2v2', 'QW-1v2'], 'r2 still does not list DC-1 v2')
        self.assertEqual(sorted(cr.CONTRACT['scenarios']), sorted([r2t.IC2, r2t.DC2, r2t.QW1]))
        self.assertFalse([m for m in set(sys.modules) - mods if 'compound_recovery' in m], 'the private base is never registered')
        self.assertEqual(sm.sha256_file(cr.__file__), r2_bytes, 'r2 is read, never written')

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
        self.assertEqual((res['contract_id'], res['contract_sha256']), (crd.CONTRACT['contract_id'], crd.CONTRACT_SHA256))
        self.assertFalse([k for k in res if k.endswith('module_sha256')], 'a result records no source hash')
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

    def test_load_profile_version_14_is_identity_exactly_as_11(self):
        # base r3 / extension r3: E4/v11 run under the world's own load-profile plan is scenario version 14 (only the traffic
        # plan differs); it passes every check exactly as version 11, and no other version does
        v11 = self.verdict(self.stage())
        v14 = self.verdict(self.stage(mutate=lambda man, j: man.update(scenario_version=14)))
        self.assertVerdict(v14, 'PASS', 'CR-IDENTITY', 'E4/v11 v14')
        self.assertEqual([(c['id'], c['status']) for c in v14['checks']], [(c['id'], c['status']) for c in v11['checks']])
        sealed, _ = self.stage(mutate=lambda man, j: man.update(scenario_version=14))
        self.assertTrue(crd.credit(sealed, binding(sealed), os.path.join(self.root, 'store'))['recovery_credited'])
        for ver in (10, 12, 13, 15, '14', 14.0, True, None):
            self.assertVerdict(self.verdict(self.stage(mutate=lambda man, j, v=ver: man.update(scenario_version=v))), 'FAIL',
                               'CR-IDENTITY', 'catalogue_id/shape/version')
        self.assertVerdict(self.verdict(self.stage(mutate=lambda man, j: man.update(catalogue_id='E4/v14', scenario_version=14))),
                           'FAIL', 'CR-IDENTITY')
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
        # the manifest was produced by another revision than the plan's release
        self.assertVerdict(self.verdict(self.stage(release=DD)), 'FAIL', 'CR-GATE', 'not the release the plan ran')
        self.assertVerdict(self.verdict(self.stage(release=AF[:12])), 'FAIL', 'CR-GATE', 'not a full source revision')
        # any full revision is accepted when the manifest names the same one: no table of release revisions
        self.assertVerdict(self.verdict(self.stage(release=DD, provenance=DD)), 'PASS')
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
        with mock.patch('factory.rules.f02_gate_evidence.gate_evidence', return_value=(None, ['lane says no'])):
            self.assertVerdict(crd.evaluate(sealed, binding(sealed)), 'INCONCLUSIVE', 'CR-GATE', 'lane says no')
        bad, _ = self.stage(mutate=self.gate(record={'verdict': 'SCREEN_REFUSED'}))
        with mock.patch('factory.rules.f02_gate_evidence.gate_evidence', return_value=({}, [])):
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


# ------------------------------------------------------------------ the pinned base
class PinnedBase(Base):
    def test_a_changed_base_is_inconclusive_and_not_credited(self):
        sealed, _ = self.stage()
        store = os.path.join(self.root, 'store')
        self.assertTrue(crd.credit(sealed, binding(sealed), store)['recovery_credited'])
        tampered = os.path.join(self.root, 'compound_recovery.py')
        with open(cr.__file__, 'rb') as f:
            raw = f.read()
        with open(tampered, 'wb') as f:
            f.write(raw.replace(b"'post_cause_offset_ns': 20 * SECOND", b"'post_cause_offset_ns': 21 * SECOND"))
        with mock.patch.object(crd, 'BASE_MODULE', tampered):
            res = crd.evaluate(sealed, binding(sealed))
            self.assertVerdict(res, 'INCONCLUSIVE', 'CR-BASE', 'not the r4 contract this extension extends')
            self.assertFalse(crd.credit(sealed, binding(sealed), store)['recovery_credited'])


# ------------------------------------------------------------------ credit
class Credit(Base):
    def test_there_is_no_adoption_gate(self):
        # the recovery claim is this evaluator's own result: no operator adoption record is read or required
        self.assertFalse(hasattr(crd, 'adoption_status'))
        self.assertFalse(hasattr(crd, 'ADOPTION_PATH'))

    def test_credit_is_the_evaluators_pass(self):
        store = os.path.join(self.root, 'store')   # empty: nothing in the store is consulted
        sealed, _ = self.stage()
        c = crd.credit(sealed, binding(sealed), store)
        self.assertTrue(c['recovery_credited'], c['reason'])
        self.assertIn(crd.CONTRACT['contract_id'], c['reason'])
        self.assertNotIn('adoption', c)
        nogate, _ = self.stage('dc1v2_neg_gate_absent')
        self.assertFalse(crd.credit(nogate, binding(nogate), store)['recovery_credited'], 'an INCONCLUSIVE is never credited')
        bad, _ = self.stage('dc1v2_neg_premature')
        self.assertFalse(crd.credit(bad, binding(bad), store)['recovery_credited'], 'a FAIL is never credited')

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

    def test_family_status_dc1v2_credits_the_evaluators_pass(self):
        store = os.path.join(self.root, 'store')
        _, ep_ok = self.store_run(store, 'ep-d1')
        _, ep_bad = self.store_run(store, 'ep-d2', 'dc1v2_neg_premature')
        st = fc.family_status(store, ('DC-1v2',))['DC-1v2']
        self.assertEqual(st['compound_recovery']['contract_id'], crd.CONTRACT['contract_id'])
        self.assertEqual(st['compound_recovery']['episodes'][ep_ok]['verdict'], 'PASS')
        self.assertNotIn('adopted', st['compound_recovery'])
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
                          c['compound_recovery']['recovery_credited']), (crd.CONTRACT['contract_id'], 'PASS', True))
        self.assertNotIn('adopted', c['compound_recovery'])
        self.assertIn('recovery credited YES', md)
        self.assertNotIn('adopted', md)


# ------------------------------------------------------------------ r1 (independent review 1)
class Review1(Base):
    """Review 1 findings: each test fails on r0 (2edd481)."""

    def gate(self, **rec):
        return lambda m, j: m['pre_injection_gate']['record'].update(rec)

    def test_r1_revision_supersedes_r0(self):
        # r4 supersedes r0, r1, r2 and r3; no adoption status is recorded and no release revision is listed (Rule 4)
        self.assertEqual(crd.CONTRACT['contract_revision'], 'r4')
        self.assertEqual(crd.CONTRACT['supersedes'], [{'revision': 'r0', 'contract_sha256': R0_CONTRACT_SHA},
                                                      {'revision': 'r1', 'contract_sha256': R1_CONTRACT_SHA},
                                                      {'revision': 'r2', 'contract_sha256': R3_CONTRACT_SHA},
                                                      {'revision': 'r3', 'contract_sha256': DC1_R3_CONTRACT_SHA}])
        self.assertNotIn(crd.CONTRACT_SHA256, (R0_CONTRACT_SHA, R1_CONTRACT_SHA, R3_CONTRACT_SHA, DC1_R3_CONTRACT_SHA))
        self.assertFalse(hasattr(crd, 'GATE_RELEASES'))
        self.assertNotIn('releases', crd.CONTRACT['gate'])
        self.assertNotIn('adopt', json.dumps(crd.CONTRACT))

    def test_minor4_provenance_names_exactly_the_gate_release(self):
        self.assertVerdict(self.verdict(self.stage(provenance=None)), 'FAIL', 'CR-GATE', 'not a full source revision')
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

    def test_nit7_output_says_credited(self):
        w = Wiring('test_scenario_identity_routes_to_dc1v2')
        w.root, w.n = self.root, 100
        store = os.path.join(self.root, 'store')
        rec, ep = w.store_run(store, 'ep-d1')
        st = fc.family_status(store, ('DC-1v2',))['DC-1v2']
        self.assertNotIn('adopt', st['recovery_credit'])
        self.assertTrue(st['recovery_credit'].startswith('CREDITED under %s r4' % crd.CONTRACT['contract_id']),
                        st['recovery_credit'])
        self.assertIn(ep, st['recovery_credit'])
        self.assertEqual(st['compound_recovery']['contract_revision'], 'r4')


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
        self.assertEqual(sm.sha256_file(os.path.join(FX, 'generator_test.go.txt')),
                         prov['generator']['scratch_test_sha256'])
        for name in prov['cases']:
            m = common.read_json(glob.glob(os.path.join(FX, name, 'run', 'dataset', 'ep-*.json'))[0])
            self.assertTrue(m['provenance']['source_revision'].startswith(AF_FIXTURE), name)


if __name__ == '__main__':
    unittest.main()
