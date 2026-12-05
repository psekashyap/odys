"""F04 activation (docs/factory-v2/F04-ACTIVATION-CHANGE.md): the four F04-BOUNDED-LOCK-LIFT-PACKAGE section-6 refusals consult
the verified lift and stay in force without it. Offline, stdlib unittest; writes only under temporary directories.

Every lift here is an OFFLINE TEST FIXTURE built in a scratch store (the way test_v2_f02_path_b.py builds its lifts): the
decision and review files say so, are not operator decisions or independent reviews, and never touch ~/factory-store.

  python3 -I -B ops/factory/v2/tests/test_v2_f04_activation.py
"""
import glob
import hashlib
import json
import os
import sys
import tempfile
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import admission, campaign as cm, common, f04_governance as G, family_inputs as fi, planner as pl  # noqa: E402
from v2.rules import f04_bounded_lock as F4, lift  # noqa: E402
import test_v2_admission_modes as amt  # noqa: E402
import test_v2_core as core  # noqa: E402
import test_v2_zero_friction as zf  # noqa: E402

ACT = 'F-PG-LOCK-CONTENTION'
ENV = 'ARENA_FACTORY_F04_BOUNDED_LOCK_APPROVAL'
OPERATOR = 'fixture-operator'
REFUSAL = '%s: %s' % (ACT, fi.REFUSED_ACTUATORS[ACT])   # the exact refusal text of c51d34e


def put(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        f.write(text)
    return path


# OFFLINE TEST FIXTURE governance records (f04_governance, review MAJOR-1): an installed release, its FACTORY_LAB
# authorization for kind-odys-factory and a human lab scope, all in the scratch store only; the decision is then exactly
# the script-30 text for that release and the fixture dossier.
FIXTURE_CANDIDATE = {'schema': 'odys.factory.v2.release-candidate.v1', 'release_id': 'fixture-release',
                     'note': 'OFFLINE TEST FIXTURE release candidate (scratch store only)',
                     'source': {'revision': 'a' * 40, 'tree': 'b' * 40}, 'binaries': {}}
FIXTURE_CANDIDATE_RAW = json.dumps(FIXTURE_CANDIDATE, sort_keys=True).encode()
FIXTURE_CANDIDATE_SHA = hashlib.sha256(FIXTURE_CANDIDATE_RAW).hexdigest()
FIXTURE_DOSSIER = '# OFFLINE TEST FIXTURE dossier (scratch store only; not the lift package)\n'
FIXTURE_DOSSIER_SHA = hashlib.sha256(FIXTURE_DOSSIER.encode()).hexdigest()
ISO = lambda t: time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))  # noqa: E731


def decision_text(operator=OPERATOR, rule_sha=None, utc='2026-11-12T00:00:00Z', cand_sha=None, dossier_sha=None, rel=None,
                  ctx=None, uid=None):
    """The script-30 decision text, filled in as an OFFLINE TEST FIXTURE for the fixture release (never an operator
    decision; the file lives in a scratch store under fixture-inputs/). ctx/uid: the cluster the decision names."""
    return G.TEMPLATE.format(who=operator, utc=utc, rule=rule_sha or F4.RULE_SHA256, lt=F4.LOCK_TIMEOUT_MS,
                             edge=F4.EDGE_POLICY_RULE, rel=rel or 'a' * 7, cand=cand_sha or FIXTURE_CANDIDATE_SHA,
                             cluster=G.cluster_token(ctx or G.CLUSTER_CONTEXT, uid), pkg=dossier_sha or FIXTURE_DOSSIER_SHA)


def write_ro(path, data, mode=0o444):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    if os.path.lexists(path):
        os.chmod(path, 0o644)
        os.remove(path)
    with open(path, 'wb') as f:
        f.write(data if isinstance(data, bytes) else data.encode())
    os.chmod(path, mode)
    return path


def release_operator(store):
    """The operator of the (copied) installed release's FACTORY_LAB authorization in a scratch store: f04_governance binds the
    decision operator to it (review 2 MINOR-2), so a keep_release fixture decision is signed with that name."""
    cand, _ = G.installed_release(store)
    recs = sorted(glob.glob(os.path.join(store, 'approved', 'LAB-RELEASE-%s-*.json' % cand['release_id'])))
    return common.read_json(recs[-1])['operator'] if recs else OPERATOR


def govern_fixture(store, now=None, release_edit=None, scope_edit=None, keep_release=False):
    """OFFLINE TEST FIXTURE: installed release, its lab authorization and the lab scope in a scratch store. keep_release:
    the scratch store already holds a (copied) installed release and its authorization; only the fixture scope is written."""
    now = time.time() if now is None else now
    if keep_release:
        sc = {'decision': 'APPROVE_LAB_INFRA', 'operator': release_operator(store), 'operator_is_human': True, 'expires_at': ISO(now + 86400),
              'note': 'OFFLINE TEST FIXTURE (scratch store only)', 'cluster': {'context': 'kind-odys-factory'}}
        write_ro(os.path.join(store, 'approved', 'LAB-SCOPE-FIXTURE.json'), json.dumps(sc))
        return
    write_ro(os.path.join(store, 'releases', 'CANDIDATE.json'), FIXTURE_CANDIDATE_RAW)
    rel = {'schema': 'odys.factory.v2.release-lab-authorization.v1', 'decision': 'AUTHORIZE_LAB_RELEASE',
           'assurance_profile': 'FACTORY_LAB', 'operator': OPERATOR, 'operator_is_human': True, 'allowed_modes': ['FACTORY'],
           'note': 'OFFLINE TEST FIXTURE (scratch store only)', 'expires_at': ISO(now + 86400),
           'cluster': {'context': 'kind-odys-factory', 'kube_system_uid': 'uid-1'},
           'release': {'release_id': 'fixture-release', 'candidate_sha256': FIXTURE_CANDIDATE_SHA}}
    if release_edit:
        release_edit(rel)
    write_ro(os.path.join(store, 'approved', 'LAB-RELEASE-fixture-release-FIXTURE.json'), json.dumps(rel))
    sc = {'decision': 'APPROVE_LAB_INFRA', 'operator': OPERATOR, 'operator_is_human': True, 'expires_at': ISO(now + 86400),
          'note': 'OFFLINE TEST FIXTURE (scratch store only)', 'cluster': {'context': 'kind-odys-factory'}}
    if scope_edit:
        scope_edit(sc)
    write_ro(os.path.join(store, 'approved', 'LAB-SCOPE-FIXTURE.json'), json.dumps(sc))


def adopt_fixture(store, decision=None, rule_sha=None, govern=True, keep_release=False):
    """OFFLINE TEST FIXTURE: an operator-side lift.adopt of LIFT-F04-BOUNDED-LOCK in a scratch store (store/approved).
    keep_release: decide for the scratch store's own (copied) installed release instead of the fixture release."""
    if govern:
        govern_fixture(store, keep_release=keep_release)
    if keep_release and decision is None:
        cand, csha = G.installed_release(store)
        decision = decision_text(operator=release_operator(store), cand_sha=csha, rel=cand['source']['revision'][:7])
    d = os.path.join(store, 'fixture-inputs')
    dossier = put(d + '/DOSSIER.md', FIXTURE_DOSSIER)
    dec = put(d + '/DECISION.md', decision if decision is not None else decision_text())
    sha = rule_sha or F4.RULE_SHA256
    dr = lift.draft(F4.LIFT_ID, F4.FAMILY, F4.RULE_ID, sha, os.path.abspath(F4.__file__), dossier, dec)
    review = put(d + '/REVIEW.md', 'VERDICT: NO BLOCKER\nOFFLINE TEST FIXTURE - NOT AN INDEPENDENT REVIEW\ndraft %s\ndossier %s\n'
                 'rule %s\n' % (dr['content_sha256'], dr['dossier']['sha256'], sha))
    return lift.adopt(dr, review, os.path.join(store, 'approved'))


def tamper(path, text='tampered\n'):
    os.chmod(path, 0o644)
    put(path, text)


# every way the lift must NOT verify: (name, builder(store) -> None)
def _none(store):
    os.makedirs(os.path.join(store, 'approved'), exist_ok=True)


def _malformed(store):
    p = put(os.path.join(store, 'approved', 'LIFT-F04-BOUNDED-LOCK.json'), '{"schema": "not a lift", ')
    os.chmod(p, 0o444)


def _other_rule_sha(store):
    adopt_fixture(store, rule_sha='0' * 64)


def _tampered_decision(store):
    adopt_fixture(store)
    tamper(os.path.join(store, 'fixture-inputs', 'DECISION.md'), decision_text().replace('400', '500'))


def _tampered_review(store):
    adopt_fixture(store)
    tamper(os.path.join(store, 'fixture-inputs', 'REVIEW.md'), 'VERDICT: NO BLOCKER\n')


def _tampered_record(store):
    p = adopt_fixture(store)
    rec = common.read_json(p)
    rec['family'] = 'F04'
    rec['conditions'] = ['edited']
    os.chmod(p, 0o644)
    put(p, json.dumps(rec))
    os.chmod(p, 0o444)


def _no_operator(store):
    adopt_fixture(store, decision=decision_text().replace('F04-BOUNDED-LOCK DECISION (operator: %s, ' % OPERATOR, 'DECISION ('))


def _bad_operator(store):
    adopt_fixture(store, decision=decision_text(operator='Operator P'))


def _decision_names_other_rule(store):
    adopt_fixture(store, decision=decision_text(rule_sha='1' * 64))


def _decision_variant(old, new):
    def build(store):
        text = decision_text()
        assert old in text, old
        adopt_fixture(store, decision=text.replace(old, new))
    return build


# review 1 finding 8: the decision's rule sha, lock timeout and edge-policy id must be whole tokens, not substrings
TOKEN_LIFTS = (('LOCK_TIMEOUT_MS = 4000', _decision_variant('LOCK_TIMEOUT_MS = 400 ', 'LOCK_TIMEOUT_MS = 4000 ')),
               ('LOCK_TIMEOUT_MS = 400.5', _decision_variant('LOCK_TIMEOUT_MS = 400 ', 'LOCK_TIMEOUT_MS = 400.5 ')),
               ('LOCK_TIMEOUT_MS = 400ms', _decision_variant('LOCK_TIMEOUT_MS = 400 ', 'LOCK_TIMEOUT_MS = 400ms ')),
               ('XLOCK_TIMEOUT_MS = 400', _decision_variant('LOCK_TIMEOUT_MS = 400 ', 'XLOCK_TIMEOUT_MS = 400 ')),
               ('rule sha with a suffix', _decision_variant(F4.RULE_SHA256 + ',', F4.RULE_SHA256 + 'ab,')),
               ('rule sha with a prefix', _decision_variant(' ' + F4.RULE_SHA256, ' 0' + F4.RULE_SHA256)),
               ('edge policy v10', _decision_variant('bounded-lock.v1,', 'bounded-lock.v10,')),
               ('edge policy with a prefix', _decision_variant(' arena.worldgen.edge-policy', ' xarena.worldgen.edge-policy')))

BAD_LIFTS = (('no lift', _none), ('malformed lift', _malformed), ('lift bound to another rule sha', _other_rule_sha),
             ('tampered decision', _tampered_decision), ('tampered review', _tampered_review),
             ('edited lift record', _tampered_record), ('decision without operator header', _no_operator),
             ('operator the executor refuses', _bad_operator), ('decision naming another rule sha', _decision_names_other_rule))


class Base(zf.Base):
    def setUp(self):
        super().setUp()
        self.calibrate()
        self.approved = os.path.join(self.store, 'approved')

    def targets(self, acts=(ACT,)):
        faults = {a: {'ref': 'w/svc-006/%d' % i, 'service': 'svc-006', 'slot': 'd0',
                      'params': {'hold_ms': 240000, 'lock_rows': 1} if a == ACT else {'crash_count': 1}}
                  for i, a in enumerate(acts)}
        return put(os.path.join(self.root, 'targets-%d.json' % len(os.listdir(self.root))), json.dumps({'episode': {'faults': faults}}))

    def launch(self, approved_root, acts=(ACT,), scenario='E2', targets=None, run='r'):
        cand = {'binaries': {'arena-gate': {'sha256': 'b' * 64}}, 'source': {'revision': 'c' * 40}}
        return fi.factory_episode_launch(os.path.join(self.root, run), cand, self.policy, list(acts), scenario, 'ep-a', 1,
                                         targets or self.targets(acts), 'd' * 64, 'uid-1', 'kind-x', 'http://x',
                                         approved_root=approved_root)

    def fake_planner(self, exe, block, seeds, wd):
        """OFFLINE planner records (zero_friction f04e_world): regenerated WITH the edge policy when overrides are given."""
        return {sd: zf.FullSpectrumRules.f04e_world(sd, applied=bool(block.get('world_overrides'))) for sd in seeds}

    def admission(self, mode, approved_root, safety_verified=False, steps=None, launch=None):
        e = core.env(techs=('postgres',))
        p = core.small_profile()
        s = core.mk_spec(e, p, steps or [amt.step('F04', target={'selector': {'name': 'svc-000'}})], mode=False)
        kw = dict(mode=mode, approved_root=approved_root, store=approved_root)
        if launch is not None:
            kw['launch'] = launch
        if safety_verified:
            ok = {'schema': common.schema('execution-safety'), 'verdict': 'VERIFIED',
                  'prerequisites': [admission._prereq(x, 'VERIFIED', 'offline test') for x in admission.EXECUTION_SAFETY_PREREQUISITES]}
            with mock.patch.object(admission, 'execution_safety', lambda *a, **k: ok):
                return admission.admit(e, p, s, amt.auth(s), dict(amt.CONTRACT, families=['F04']), **kw)
        return admission.admit(e, p, s, amt.auth(s), dict(amt.CONTRACT, families=['F04']), **kw)

    # the four section-6 refusals, as observed from outside
    def assert_all_four_refuse(self, why):
        # 1. family_inputs.REFUSED_ACTUATORS: exactly the c51d34e refusal
        with self.assertRaises(fi.FamilyInputsRefused) as cx:
            self.launch(self.approved)
        self.assertEqual(str(cx.exception), REFUSAL, why)
        # 2. campaign readiness: SAFETY_BLOCKED, and the catalogue entry blocked as before
        self.assertEqual(cm.readiness(self.store)['F04'], 'SAFETY_BLOCKED', why)
        self.assertEqual(cm.safety_block_reason(self.store)['F04'], cm.SAFETY_BLOCK_REASON['F04'])
        self.assertEqual(cm._family_entry('F04', None, self.store)['blocked'], cm._family_entry('F04', None)['blocked'], why)
        self.assertEqual(len(cm._family_entry('F04', None, self.store)['blocked']), 2)
        # 3. V2 admission in FACTORY: the unqualified mechanism still blocks (even with execution safety VERIFIED)
        d = self.admission('FACTORY', self.approved, safety_verified=True)['mode_decision']
        self.assertIn('a.qualification', [b['check'] for b in d['blocking_causes']], why)
        self.assertEqual(d['execution_admission'], 'SCIENTIFICALLY_UNSUPPORTED', why)
        # 4. no approval env can be produced (the launch refused above); the planner hold stands
        hp = pl.hold_problems('F04', self.store)
        self.assertTrue(hp, why)
        self.assertIn('is held', pl.offer_problem('F04', store_root=self.store), why)
        self.assertTrue(fi.f04_activation(self.approved)[1], why)
        self.assertIsNone(fi.f04_activation(self.approved)[0], why)


class TestInertWithoutAVerifiedLift(Base):
    def test_every_refusal_stands_for_every_bad_lift(self):
        for name, build in BAD_LIFTS:
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                build(self.store)
                self.assert_all_four_refuse(name)

    def test_decision_tokens_are_whole_tokens(self):
        for name, build in TOKEN_LIFTS:
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                build(self.store)
                self.assertEqual(F4.adoption(self.approved), [], 'the lift itself verifies; only the decision tokens are wrong')
                self.assertTrue(any('does not name the' in x for x in fi.f04_activation(self.approved)[1]), name)
                self.assert_all_four_refuse(name)

    def test_no_store_is_fail_closed(self):
        self.assertTrue(fi.f04_activation(None)[1])
        self.assertEqual(cm.readiness(None)['F04'], 'SAFETY_BLOCKED')
        self.assertEqual(cm.readiness()['F04'], 'SAFETY_BLOCKED')
        with self.assertRaises(fi.FamilyInputsRefused) as cx:
            self.launch(None)
        self.assertEqual(str(cx.exception), REFUSAL)
        adopt_fixture(self.store)
        with self.assertRaises(fi.FamilyInputsRefused) as cx:   # a valid lift elsewhere is not consulted without the root
            self.launch(None)
        self.assertEqual(str(cx.exception), REFUSAL)

    def test_an_exception_in_verification_is_fail_closed(self):
        adopt_fixture(self.store)
        with mock.patch.object(F4, 'adoption', side_effect=OSError('boom')):
            op, why = fi.f04_activation(self.approved)
        self.assertIsNone(op)
        self.assertIn('fail closed', why[0])

    def test_without_a_lift_the_constants_and_texts_are_unchanged(self):
        self.assertIn(ACT, fi.REFUSED_ACTUATORS)
        self.assertEqual((cm.READINESS['F02'], cm.READINESS['F04']), ('SAFETY_BLOCKED', 'SAFETY_BLOCKED'))
        hp = pl.hold_problems('F04', self.store)
        self.assertTrue(hp[0].startswith('HOLD_IN_FORCE F04-BOUNDED-LOCK: no adoption record'))
        self.assertIn('REFUSED_ACTUATORS', ' '.join(hp))
        self.assertEqual(admission.mode_decision([admission._cause('SCIENTIFICALLY_UNSUPPORTED', 'a.qualification', 'x')],
                                                 'SCIENTIFICALLY_UNSUPPORTED', 'FACTORY',
                                                 {'steps': [{'step_id': 'a', 'family': 'F04'}]})['scientific_findings'], [],
                         'mode_decision() has no approved root: it never lifts F04')


class TestActiveWithTheFixtureLift(Base):
    def setUp(self):
        super().setUp()
        adopt_fixture(self.store)   # OFFLINE TEST FIXTURE lift

    def test_activation_names_the_decision_operator(self):
        self.assertEqual(F4.adoption(self.approved), [])
        self.assertEqual(fi.f04_activation(self.approved), (OPERATOR, []))

    def test_1_refused_actuators_and_4_approval_env(self):
        out = self.launch(self.approved)
        self.assertEqual(out['experiment']['env'][ENV], OPERATOR)
        self.assertEqual(out['admission']['f04_bounded_lock_approval'], OPERATOR)
        self.assertEqual(out['experiment']['env'][fi.F04_PG_ROUTE_ENV], 'portforward', 'F04 uses the executor port-forward route')
        self.assertEqual(out['admission']['f04_pg_route'], 'portforward')
        self.assertEqual(out['experiment']['argv'][-1], ACT)
        self.assertIn(ACT, fi.REFUSED_ACTUATORS, 'the default refusal text is kept; the lift only gates it')
        # the lift adopts one F04 E2 episode: E5 and any compound stay refused exactly as before
        for acts, sc in (((ACT,), 'E5'), ((ACT, 'F-POD-CRASH'), 'E3'), (('F-POD-CRASH', ACT), 'E4')):
            with self.subTest(acts=acts, scenario=sc), self.assertRaises(fi.FamilyInputsRefused) as cx:
                self.launch(self.approved, acts=acts, scenario=sc, run='r-' + sc)
            self.assertEqual(str(cx.exception), REFUSAL)
        # other families never carry the approval env
        t = put(os.path.join(self.root, 'f01.json'), json.dumps({'episode': {'faults': {'F-POD-CRASH': {
            'ref': 'w/svc-001', 'service': 'svc-001', 'params': {'crash_count': 1}}}}}))
        o = self.launch(self.approved, acts=('F-POD-CRASH',), targets=t, run='r-f01')
        self.assertNotIn(ENV, o['experiment']['env'])
        self.assertEqual(o['experiment']['env'][fi.F04_PG_ROUTE_ENV], '', 'other families keep the empty route')

    def test_2_campaign_readiness(self):
        self.assertEqual(cm.readiness(self.store)['F04'], 'READY_FOR_LOCAL_TRIAL')
        self.assertEqual(cm.readiness(self.store)['F02'], 'SAFETY_BLOCKED', 'F02 is untouched')
        self.assertNotIn('F04', cm.safety_block_reason(self.store))
        self.assertEqual(cm._family_entry('F04', None, self.store)['blocked'], [])
        self.assertEqual(cm.READINESS['F04'], 'SAFETY_BLOCKED', 'the constant default is unchanged')
        s = cm.summary({'campaign_id': 'c', 'status': 'X', 'episodes': []}, store_root=self.store)
        self.assertEqual((s['readiness']['F04'], s['coverage']['families']['F04']['status']), ('READY_FOR_LOCAL_TRIAL', 'NOT_IN_PLAN'))
        self.assertEqual(cm.summary({'campaign_id': 'c', 'status': 'X', 'episodes': []})['readiness']['F04'], 'SAFETY_BLOCKED')

    def test_3_admission_factory_only(self):
        f = self.admission('FACTORY', self.approved, safety_verified=True)
        d = f['mode_decision']
        self.assertNotIn('a.qualification', [b['check'] for b in d['blocking_causes']])
        lifted = [x for x in d['scientific_findings'] if x['check'] == 'a.qualification']
        self.assertEqual([(x['category'], x['blocking']) for x in lifted], [('GOVERNED_LIFT', False)])
        self.assertEqual(d['execution_admission'], 'ADMISSIBLE', d['blocking_causes'])
        self.assertEqual(f['verdict'], 'SCIENTIFICALLY_UNSUPPORTED', 'the legacy verdict keeps its meaning')
        # without verified execution safety FACTORY still never admits
        self.assertNotEqual(self.admission('FACTORY', self.approved)['mode_decision']['execution_admission'], 'ADMISSIBLE')
        # QUALIFY: unchanged, the unqualified mechanism blocks
        q = self.admission('QUALIFY', self.approved)['mode_decision']
        self.assertIn('a.qualification', [b['check'] for b in q['blocking_causes']])
        self.assertEqual(q['execution_admission'], 'SCIENTIFICALLY_UNSUPPORTED')
        # another approved root (no lift there): blocks
        with tempfile.TemporaryDirectory() as other:
            d2 = self.admission('FACTORY', other, safety_verified=True)['mode_decision']
            self.assertIn('a.qualification', [b['check'] for b in d2['blocking_causes']])

    def staged(self, scenario, acts=(ACT,), argv0='/x/bin/arena-gate'):
        """An OFFLINE prepared-plan stand-in: PLAN.json naming a run dir whose config/BARRIER.json stages factory-run."""
        d = tempfile.mkdtemp(dir=self.root)
        put(os.path.join(d, 'config', 'BARRIER.json'),
            json.dumps({'experiment_argv': [argv0, 'factory-run', scenario, 'ep-a', '1'] + list(acts)}))
        return {'plan_path': put(os.path.join(d, 'PLAN.json'), json.dumps({'run_dir': d})), 'release': {}, 'stop_paths': []}

    def test_3b_admission_lifts_only_a_single_step_e2(self):
        """Review 1 finding 5: a two-step spec, or a launch staged as E5 (or anything but E2 with exactly F04), keeps the
        original qualification refusal even with the valid lift."""
        def blocked(d):
            return 'a.qualification' in [b['check'] for b in d['blocking_causes']]
        two = [amt.step('F04', target={'selector': {'name': 'svc-000'}}),
               amt.step('F01', step_id='b', start={'at_s': 120})]
        d = self.admission('FACTORY', self.approved, safety_verified=True, steps=two)['mode_decision']
        self.assertTrue(blocked(d), d['blocking_causes'])
        self.assertNotIn('GOVERNED_LIFT', [x['category'] for x in d['scientific_findings']])
        for sc, acts, argv0 in (('E5', (ACT,), '/x/bin/arena-gate'), ('E3', (ACT, 'F-POD-CRASH'), '/x/bin/arena-gate'),
                                ('E2', ('F-POD-CRASH',), '/x/bin/arena-gate'), ('E2', (ACT,), '/x/bin/other')):
            with self.subTest(scenario=sc, acts=acts, argv0=argv0):
                d = self.admission('FACTORY', self.approved, safety_verified=True, launch=self.staged(sc, acts, argv0))['mode_decision']
                self.assertTrue(blocked(d), d['blocking_causes'])
        unreadable = {'plan_path': os.path.join(self.root, 'no-such-plan.json'), 'release': {}, 'stop_paths': []}
        self.assertTrue(blocked(self.admission('FACTORY', self.approved, safety_verified=True, launch=unreadable)['mode_decision']))
        d = self.admission('FACTORY', self.approved, safety_verified=True, launch=self.staged('E2'))['mode_decision']
        self.assertFalse(blocked(d), d['blocking_causes'])
        self.assertEqual(d['execution_admission'], 'ADMISSIBLE', d['blocking_causes'])

    def test_planner_hold_lifts_and_realized_still_refuses(self):
        self.assertEqual(pl.hold_problems('F04', self.store), [])
        self.assertIsNone(pl.offer_problem('F04', store_root=self.store))
        base = zf.FullSpectrumRules.f04e_world()
        k, p = F4.derive(base['target_facts'][0], base, 1.0, 1.0)
        self.assertEqual(p, [])
        self.assertIn('does not carry the edge policy', ' '.join(F4.realized(base, k['world_overrides'])),
                      'realized() still refuses a world without the edge policy, lift or not')
        with self.assertRaisesRegex(pl.PlannerRefused, 'does not carry the edge policy'):
            pl.select('F04', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=zf.host(60.0), accept_balloon_risk=True,
                      n=2, planner_fn=lambda exe, block, seeds, wd: {sd: zf.FullSpectrumRules.f04e_world(sd) for sd in seeds})

    def test_planned_f04_world_reaches_family_inputs_with_the_env(self):
        sel = pl.select('F04', 'exe', {}, self.policy, self.store, 'uid-1', self.root, host=zf.host(60.0), accept_balloon_risk=True,
                        n=2, planner_fn=self.fake_planner)
        self.assertFalse(sel['preview_only'])
        self.assertIsNone(sel['held_by'])
        ov = sel['choice']['world_overrides']
        self.assertEqual(ov['lock_timeouts'], [{'datastore': 'pg-1', 'lock_timeout_ms': 400}])
        self.assertEqual(ov['edge_policies']['rule'], F4.EDGE_POLICY_RULE)
        block = {'regime': 'small_sparse', 'seed': 0, 'load_profile': 'HEALTHY_LOW'}
        inp = pl.write_inputs(sel, block, self.e, os.path.join(self.root, 'inputs'), store_root=self.store)
        tg = common.read_json(inp['targets'])
        self.assertEqual(tg['episode']['world']['world_overrides'], ov)
        self.assertEqual(sorted(tg['episode']['faults']), [ACT])
        spec = common.read_json(inp['spec'])
        # F04-GO-REFUSAL-2026-11-13 defect 2: the planned step carries the world's db.postgres evidence, so FACTORY
        # admission's capability check (admission.check_family) no longer refuses CAPABILITY_MISSING a.technology
        tev = spec['steps'][0]['target'].get('technology_evidence') or {}
        self.assertEqual(tev.get('technology'), 'db.postgres', spec['steps'][0]['target'])
        self.assertIn('DB_LOCK_CONTENTION', tev.get('source', ''))
        pre_world = dict(self.e, technologies=['obs.metrics'])   # what a pre-world cluster discovers (no postgres)
        causes = admission.check_family(spec['steps'][0], pre_world, {'metrics': True, 'traces': True, 'logs': True})
        self.assertFalse([c for c in causes if c['check'].endswith('.technology')], causes)
        bare = dict(spec['steps'][0], target={k: v for k, v in spec['steps'][0]['target'].items() if k != 'technology_evidence'})
        self.assertTrue([c for c in admission.check_family(bare, pre_world, {'metrics': True, 'traces': True, 'logs': True})
                         if c['check'].endswith('.technology')], 'without the evidence the capability check still refuses')
        sc, acts = __import__('v2.factory_episode', fromlist=['spec_route']).spec_route(spec, tg, inp['scenario'])
        self.assertEqual((sc, acts), ('E2', [ACT]))
        out = self.launch(self.approved, acts=acts, scenario=sc, targets=inp['targets'], run='r-planned')
        self.assertEqual(out['experiment']['env'][ENV], OPERATOR)
        self.assertEqual(out['experiment']['argv'][-3:], ['ep-a', '1', ACT])
        # campaign scope: the planned F04 episode is no longer SAFETY_BLOCKED with the lift, and is without it
        appr = {'cluster': {'context': 'ctx', 'uid': 'uid-1'}, 'families': ['F04'], 'param_ceilings': {ACT: {'hold_ms': 240000, 'lock_rows': 1}},
                'max_episode_s': 3600}
        envr = {'context': 'ctx', 'cluster': {'uid': 'uid-1'}}
        item = {'scenario': 'E2'}
        why = cm.scope_problems(item, spec, tg, appr, envr, self.policy, 0, store_root=self.store)
        self.assertFalse(any('SAFETY_BLOCKED' in w for w in why), why)
        self.assertTrue(any('SAFETY_BLOCKED' in w for w in cm.scope_problems(item, spec, tg, appr, envr, self.policy, 0)))
        # the defence in depth in write_inputs: a later tampering re-imposes the hold
        tamper(os.path.join(self.store, 'fixture-inputs', 'DECISION.md'))
        with self.assertRaisesRegex(pl.PlannerRefused, 'F04 inputs need the verified F04-BOUNDED-LOCK lift'):
            pl.write_inputs(sel, block, self.e, os.path.join(self.root, 'inputs2'), store_root=self.store)
        with self.assertRaises(fi.FamilyInputsRefused):
            self.launch(self.approved, acts=acts, scenario=sc, targets=inp['targets'], run='r-after-tamper')


class TestExecutorFacts(unittest.TestCase):
    """The executor's env name and operator pattern (read-only source text; arena/ is the installed release dd843a6)."""

    def test_env_name_and_operator_pattern(self):
        arena = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(HERE))), '..', 'arena')
        fr = os.path.join(arena, 'cmd', 'arena-gate', 'factoryrun.go')
        if not os.path.isfile(fr):
            self.skipTest('arena source not present')
        self.assertIn('const EnvFactoryF04BoundedLockApproval = "%s"' % ENV, common.read_text(fr))
        self.assertIn('fault.NewOperatorOptIn(d.getenv(EnvFactoryF04BoundedLockApproval), faultID)', common.read_text(fr))
        reg = common.read_text(os.path.join(arena, 'internal', 'fault', 'registry.go'))
        self.assertIn('var operatorPattern = regexp.MustCompile(`%s`)' % fi.OPERATOR_RE.pattern, reg)
        self.assertEqual(fi.F04_APPROVAL_ENV, ENV)


LOCAL, LOCAL_UID = 'kind-odys-local', '0f1e2d3c-4b5a-4968-8776-655443322110'


def local_fixture(store, ctx=LOCAL, uid=LOCAL_UID, auth_ctx=LOCAL, auth_uid=LOCAL_UID):
    """OFFLINE TEST FIXTURE: the installed release, the human FACTORY_LAB authorization of it for the ODYS-owned local cluster
    (auth_ctx, auth_uid: what `release lab-authorize` binds), no human lab scope, and a lift whose decision names ctx/uid."""
    govern_fixture(store, release_edit=lambda r: r['cluster'].update(context=auth_ctx, kube_system_uid=auth_uid))
    p = os.path.join(store, 'approved', 'LAB-SCOPE-FIXTURE.json')
    os.chmod(p, 0o644)
    os.remove(p)
    return adopt_fixture(store, decision=decision_text(ctx=ctx, uid=uid), govern=False)


class TestOwnedLocalBinding(unittest.TestCase):
    """C4: the existing F04 governance binds a lift to the verified ODYS-owned local cluster. The signed decision names the
    cluster's context and kube-system UID; the human FACTORY_LAB release authorization of that same context and UID stands
    where a human lab scope stands for kind-odys-factory; the plan binds the lab that local_lab_context verified, and the GO
    the live cluster. Everything else (decision, review, lift, expiry, one use) is unchanged."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.store = os.path.join(self.tmp.name, 'store')
        self.approved = os.path.join(self.store, 'approved')
        os.makedirs(self.approved)

    def tearDown(self):
        for d, _, fs in os.walk(self.tmp.name):
            os.chmod(d, 0o755)
            for f in fs:
                os.chmod(os.path.join(d, f), 0o644)
        self.tmp.cleanup()

    def act(self):
        return fi.f04_activation(self.approved)

    def refused(self, rx):
        op, why = self.act()
        self.assertIsNone(op)
        self.assertRegex(' '.join(why), rx)

    def local_lab(self, **over):
        return dict({'store': self.store, 'context': LOCAL, 'profile': 'LOCAL', 'lab_verify': {'status': 'VERIFIED', 'uid': LOCAL_UID}},
                    **over)

    def test_a_local_decision_activates_with_the_local_release_authorization_and_no_human_scope(self):
        local_fixture(self.store)
        self.assertEqual(self.act(), (OPERATOR, []))
        self.assertEqual(G.bound_context(self.store), (LOCAL, LOCAL_UID))
        self.assertEqual(G.lab_problems(self.store, self.local_lab()), [])

    def test_a_lift_that_no_longer_verifies_never_decides_the_cluster_of_the_catalog_route(self):
        """Review finding 1: when the local lift does not verify (used, tampered, expired) and the catalog F04 route activates
        F04, the cluster is the catalog's own (kind-odys-factory under its human lab scope), never the stale lift's."""
        from v2 import catalog
        local_fixture(self.store)
        tamper(os.path.join(self.store, 'fixture-inputs', 'REVIEW.md'))
        self.assertTrue(fi.f04_lift_activation(self.approved)[1])
        with mock.patch.object(catalog, 'f04_route', lambda *a, **k: ('owner', [])):
            self.assertEqual(self.act(), ('owner', []))
            self.assertEqual(G.bound_context(self.store), (G.CLUSTER_CONTEXT, None))
            self.assertTrue(G.lab_problems(self.store, self.local_lab()))
            self.assertEqual(G.lab_problems(self.store, {'context': G.CLUSTER_CONTEXT, 'profile': 'FACTORY'}), [])

    def test_the_factory_decision_text_is_byte_identical_and_names_no_uid(self):
        self.assertIn('for ONE F04 E2 episode on kind-odys-factory: lock_rows 1,\n', decision_text())
        self.assertEqual(G.decision_cluster(decision_text()), (G.CLUSTER_CONTEXT, None))
        self.assertIn('on kind-odys-local (kube-system uid %s): lock_rows 1,' % LOCAL_UID, decision_text(ctx=LOCAL, uid=LOCAL_UID))

    def test_a_local_decision_must_name_the_uid_of_its_release_authorization(self):
        local_fixture(self.store, uid='99999999-4b5a-4968-8776-655443322110')
        self.refused('FACTORY_LAB authorization .* for kind-odys-local')
        self.tearDown(); self.setUp()   # noqa: E702
        local_fixture(self.store, uid=None)
        self.refused('names no kube-system uid')
        self.tearDown(); self.setUp()   # noqa: E702
        local_fixture(self.store, auth_ctx='kind-odys-factory')
        self.refused('FACTORY_LAB authorization .* for kind-odys-local')

    def test_a_decision_naming_another_cluster_is_refused(self):
        for ctx in ('kind-other', 'kind-odys-local-' + 'x' * 70, 'odys-local', 'kind-odys-localx'):
            with self.subTest(ctx):
                self.tearDown(); self.setUp()   # noqa: E702
                local_fixture(self.store, ctx=ctx, auth_ctx=ctx)
                self.refused('binds only kind-odys-factory or an ODYS-owned local cluster|not exactly')

    def test_the_factory_binding_still_needs_its_human_scope_and_a_local_scope_never_retargets_it(self):
        adopt_fixture(self.store)
        self.assertEqual(self.act(), (OPERATOR, []))
        time.sleep(0.02)
        write_ro(os.path.join(self.approved, 'LAB-SCOPE-ZZ.json'), json.dumps(
            {'decision': 'APPROVE_LAB_INFRA', 'operator': OPERATOR, 'operator_is_human': True, 'expires_at': ISO(time.time() + 86400),
             'note': 'OFFLINE TEST FIXTURE', 'cluster': {'context': LOCAL}}))
        self.refused('lab scope')
        self.assertEqual(G.bound_context(self.store), (G.CLUSTER_CONTEXT, None), 'the decision alone names the cluster')

    def test_the_plan_binds_only_the_local_cluster_that_local_lab_context_verified(self):
        local_fixture(self.store)
        self.assertEqual(G.lab_problems(self.store, self.local_lab()), [])
        cases = {'a human-scoped lab of that name': self.local_lab(profile=None),
                 'a replaced cluster of the same name': self.local_lab(lab_verify={'status': 'VERIFIED', 'uid': 'another-uid'}),
                 'an unverified cluster': self.local_lab(lab_verify={'status': 'NOT_VERIFIED', 'uid': LOCAL_UID}),
                 'the factory lab': {'store': self.store, 'context': G.CLUSTER_CONTEXT}}
        for why, lab in cases.items():
            with self.subTest(why):
                self.assertTrue(G.lab_problems(self.store, lab))
        os.chmod(self.approved, 0o755)
        for p in glob.glob(os.path.join(self.approved, 'LIFT-*')):
            os.chmod(p, 0o644)
            os.remove(p)
        self.assertTrue(G.lab_problems(self.store, self.local_lab()), 'no lift: nothing binds a local lab')

    def test_plan_episode_refuses_an_f04_episode_on_a_lab_the_lift_does_not_bind_before_the_host_gate(self):
        """C4: factory_cli.plan_episode judges the verified lift's cluster against the lab it admitted (lab_problems) before
        the host gate, so a lift for the owned-local cluster never plans on the Factory lab, a replaced local cluster, or a
        lab admitted another way; the lab it does bind passes this check and goes on to the host gate."""
        from v2 import factory_cli
        local_fixture(self.store)
        base = {'policy': {}, 'candidate': {'source': {'revision': 'a' * 40}}}
        cases = {'the factory lab': dict(base, store=self.store, context=G.CLUSTER_CONTEXT, profile='FACTORY'),
                 'a replaced local cluster': dict(base, **self.local_lab(lab_verify={'status': 'VERIFIED', 'uid': 'another-uid'})),
                 'a human-scoped lab of that name': dict(base, **self.local_lab(profile=None))}

        class Reached(Exception):
            pass

        def gate(*a, **kw):
            raise Reached()
        with mock.patch.object(factory_cli, 'lab_identity', lambda lab_: {}), \
                mock.patch.object(factory_cli.planner, 'offer_problem', lambda *a, **kw: None), \
                mock.patch.object(factory_cli.hc, 'host_gate', gate):
            for why, lab in cases.items():
                with self.subTest(why):
                    with self.assertRaisesRegex(factory_cli.FactoryRefused, 'F04 is not bound to this lab'):
                        factory_cli.plan_episode(lab, 'F04', os.path.join(self.tmp.name, 'work'), 1, False, log=lambda s: None)
            with self.assertRaises(Reached, msg='the bound local lab reaches the host gate'):
                factory_cli.plan_episode(dict(base, **self.local_lab()), 'F04', os.path.join(self.tmp.name, 'work'), 1, False,
                                         log=lambda s: None)

    def test_the_go_binds_the_live_local_cluster_by_context_and_uid(self):
        local_fixture(self.store)
        cand, csha = G.installed_release(self.store)
        ctx, uid = G.bound_context(self.store)
        with mock.patch('v2.release_proof.lab_authorization_problems', lambda *a: []):
            ok = G.authority_problems(self.store, cand, csha, time.time(), environment={'context': LOCAL, 'cluster': {'uid': LOCAL_UID}},
                                      operator=OPERATOR, context=ctx, uid=uid)
            self.assertEqual(ok, [])
            for env in ({'context': LOCAL, 'cluster': {'uid': 'another-uid'}}, {'context': G.CLUSTER_CONTEXT, 'cluster': {'uid': LOCAL_UID}}):
                with self.subTest(env=env):
                    self.assertTrue(G.authority_problems(self.store, cand, csha, time.time(), environment=env, operator=OPERATOR,
                                                         context=ctx, uid=uid))

    def test_a_lift_that_no_longer_verifies_binds_no_local_lab(self):
        local_fixture(self.store)
        tamper(os.path.join(self.store, 'fixture-inputs', 'REVIEW.md'))
        self.assertEqual(G.bound_context(self.store), (G.CLUSTER_CONTEXT, None), 'an unverified lift names no cluster')
        self.assertTrue(G.lab_problems(self.store, self.local_lab()), 'and binds nothing')

    def test_the_runner_go_of_a_local_f04_episode_binds_the_live_cluster(self):
        local_fixture(self.store)
        with mock.patch('v2.release_proof.lab_authorization_problems', lambda *a: []), \
                mock.patch.object(G, 'launch_problems', lambda *a: []):
            self.assertEqual(G.go_problems(self.store, 'PLAN.json', {}, {'context': LOCAL, 'cluster': {'uid': LOCAL_UID}}), [])
            for env in ({'context': LOCAL, 'cluster': {'uid': '99999999-4b5a-4968-8776-655443322110'}},
                        {'context': G.CLUSTER_CONTEXT, 'cluster': {'uid': LOCAL_UID}}):
                with self.subTest(env=env):
                    self.assertTrue(G.go_problems(self.store, 'PLAN.json', {}, env))

    def test_expiry_and_a_consumed_lift_still_refuse_a_local_decision(self):
        local_fixture(self.store)
        cand, csha = G.installed_release(self.store)
        self.assertTrue(G.authority_problems(self.store, cand, csha, time.time() + 2 * 86400, operator=OPERATOR, context=LOCAL,
                                             uid=LOCAL_UID), 'an expired release authorization binds nothing')


if __name__ == '__main__':
    unittest.main()
