"""The one tiered remediation policy (connector/policy.py), its approvals (connector/approvals.py) and the RBAC of one world."""
import copy
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))

from v2 import local_env  # noqa: E402
from v2.connector import approvals as ap, policy as pol  # noqa: E402

T0 = 1_800_000_000


def req(action='rollback', params=None, ns='arena-ep1', target=None, incident='inc-1'):
    return {'correlation': {'experiment_id': 'ep1', 'incident_id': incident}, 'action': {'type': action, 'params': params or {}},
            'target': target or {'namespace': ns, 'workload': {'kind': 'deployment', 'name': 'checkout'}},
            'issued_at': '2027-01-15T08:00:00Z', 'ttl_s': 300}


class PolicyFile(unittest.TestCase):
    def test_the_committed_policy_loads_and_is_tiered(self):
        doc = pol.load(pol.DEFAULT_PATH)
        self.assertEqual(doc['mode'], 'auto')
        self.assertEqual(doc['approve_high'], 'manual')
        self.assertEqual(pol.tier(doc, 'restart'), 'LOW')
        self.assertEqual(pol.tier(doc, 'scale'), 'LOW')
        for a in ('rollback', 'terminate_db_connections', 'load_shed'):
            self.assertEqual(pol.tier(doc, a), 'HIGH', a)
        self.assertEqual(doc['global']['max_actions_per_episode'], 1)
        for a in doc['actions'].values():
            for k in ('ttl_s', 'cooldown_s', 'token_bucket', 'blast_radius', 'required_evidence'):
                self.assertIn(k, a)

    def test_a_destructive_action_cannot_be_made_low(self):
        doc = pol.load(pol.DEFAULT_PATH)
        for a in pol.APPROVAL_FLOOR:
            d = copy.deepcopy(doc)
            d['actions'][a]['tier'] = 'LOW'
            self.assertTrue(any('must stay HIGH' in x for x in pol.validate(d)), a)

    def test_every_cluster_action_waits_for_the_effect(self):
        # arena remediation: remediation is weighed only after the fault's effect is observed; a policy cannot drop that
        doc = pol.load(pol.DEFAULT_PATH)
        for name, a in doc['actions'].items():
            if name == 'escalate':
                continue
            d = copy.deepcopy(doc)
            d['actions'][name]['required_evidence'] = [x for x in a['required_evidence'] if x != 'effect_observed']
            self.assertTrue([x for x in pol.validate(d) if x.endswith('every cluster action requires effect_observed and '
                                                                   'namespace_owned evidence')], name)

    def test_limits_are_bounded_and_unknown_keys_refused(self):
        doc = pol.load(pol.DEFAULT_PATH)
        for mutate in (lambda d: d['global'].update(max_actions_per_episode=0),
                       lambda d: d['actions']['restart'].update(ttl_s=10 ** 6),
                       lambda d: d['actions']['restart']['token_bucket'].update(capacity=0),
                       lambda d: d['actions']['restart'].update(required_evidence=[]),
                       lambda d: d['actions']['scale']['bounds'].update(min_replicas=9),
                       lambda d: d.update(mode='SHADOW'), lambda d: d.update(approvers=['x']),
                       lambda d: d['actions'].update(delete_namespace={'tier': 'HIGH'})):
            d = copy.deepcopy(doc)
            mutate(d)
            self.assertTrue(pol.validate(d))

    def test_a_policy_may_tighten_every_limit_never_loosen_one(self):
        committed = pol.load(pol.DEFAULT_PATH)

        def walk(doc, limits, path=()):
            for k, lim in limits.items():
                if isinstance(lim, dict):
                    if isinstance(doc.get(k), dict):
                        yield from walk(doc[k], lim, path + (k,))
                elif k in doc:
                    yield path + (k,), lim

        def at(d, path):
            for k in path[:-1]:
                d = d[k]
            return d
        cases = list(walk(committed['global'], pol.GLOBAL_LIMITS, ('global',)))
        for name, a in committed['actions'].items():
            cases += list(walk(a, pol.ACTION_LIMITS[name], ('actions', name)))
        self.assertEqual(len(cases), 54, 'every limit the loader bounds')
        for path, (lo, hi) in cases:
            with self.subTest('.'.join(path)):
                v = at(committed, path)[path[-1]]
                self.assertIn(v, (lo, hi), 'the shipped value is the safety value: the loosening side of its range')
                loosen = hi + 1 if v == hi else lo - 1           # one step past the safety value
                d = copy.deepcopy(committed)
                at(d, path)[path[-1]] = loosen
                self.assertTrue([x for x in pol.validate(d) if 'never loosen' in x], 'loosening %s to %s accepted' % (path, loosen))
                tighter = v - 1 if v == hi else v + 1
                if lo <= tighter <= hi and lo != hi:
                    d = copy.deepcopy(committed)
                    at(d, path)[path[-1]] = tighter
                    self.assertEqual(pol.validate(d), [], 'tightening %s to %s refused' % (path, tighter))
        d = copy.deepcopy(committed)
        d['global']['max_actions_per_episode'] = 100
        self.assertIn('global.max_actions_per_episode must be an integer in 1..1', ' '.join(pol.validate(d)), 'the one-action cap')
        self.assertIn('never loosen', committed['description'])

    def test_an_edit_applies_at_once_and_a_broken_file_is_refused(self):
        doc = pol.load(pol.DEFAULT_PATH)
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, 'p.json')
            doc['actions']['restart']['cooldown_s'] = 4200          # a longer cooldown: a tightening
            with open(p, 'w') as f:
                json.dump(doc, f)
            self.assertEqual(pol.load(p)['actions']['restart']['cooldown_s'], 4200)
            self.assertEqual(pol.load(env={pol.POLICY_ENV: p})['actions']['restart']['cooldown_s'], 4200)
            with open(p, 'w') as f:
                f.write('{')
            with self.assertRaises(pol.PolicyRefused):
                pol.load(p)

    def test_one_mode_switch_and_approve_high(self):
        doc = pol.load(pol.DEFAULT_PATH)
        self.assertEqual(pol.mode(doc, env={}), 'auto')
        self.assertEqual(pol.mode(doc, env={local_env.REMEDIATION_MODE_ENV: 'observe'}), 'observe')
        with self.assertRaises(pol.PolicyRefused):
            pol.mode(doc, env={local_env.REMEDIATION_MODE_ENV: 'AUTO_RECOVER'})
        self.assertEqual(pol.ENGINE_MODE[pol.mode(dict(doc, mode='observe'), env={})], 'OBSERVE')
        self.assertEqual(pol.approve_high(doc, env={}), 'manual')
        self.assertEqual(pol.approve_high(doc, env={local_env.APPROVE_HIGH_ENV: 'auto'}), 'auto')
        self.assertEqual(pol.approve_high(doc, option='auto', env={}), 'auto')
        with self.assertRaises(pol.PolicyRefused):
            pol.approve_high(doc, option='yes', env={})

    def test_namespace_ownership(self):
        owned = {'exists': True, 'deleting': False, 'labels': dict(pol.OWNER_LABELS)}
        self.assertEqual(pol.ownership_problems('arena-ep1', owned), [])
        self.assertTrue(pol.ownership_problems('default', owned))
        self.assertTrue(pol.ownership_problems('arena-ep1', dict(owned, deleting=True)))
        self.assertTrue(pol.ownership_problems('arena-ep1', dict(owned, labels={'arena.aiops/owned': 'true'})))
        self.assertTrue(pol.ownership_problems('arena-ep1', {'exists': False}))


class WorldRBAC(unittest.TestCase):
    def setUp(self):
        self.doc = pol.load(pol.DEFAULT_PATH)

    def test_postgres_rule_is_exactly_the_pod_exec_of_the_world_postgres_pod(self):
        rules = pol.world_permissions(self.doc, 'arena-ep1', 'postgres-001-7d9c-abcde')
        pods = [r for r in rules if r[0] == '' and r[1].startswith('pods')]
        self.assertEqual(pods, [('', 'pods', 'postgres-001-7d9c-abcde', ('get',)),
                                ('', 'pods/exec', 'postgres-001-7d9c-abcde', ('create',))])
        self.assertFalse([r for r in rules if r[0] == '' and r not in pods], 'no other core resource is granted')
        y = pol.rbac_manifest(self.doc, 'arena-ep1', 'postgres-001-7d9c-abcde')
        self.assertIn('- apiGroups: [""]\n  resources: ["pods/exec"]\n  resourceNames: ["postgres-001-7d9c-abcde"]\n  verbs: ["create"]', y)
        self.assertEqual(y.count('pods/exec'), 1)
        self.assertNotIn('"*"', y)
        self.assertNotIn('secrets', y)
        self.assertIn('namespace: arena-ep1', y)

    def test_without_the_action_there_is_no_pod_permission(self):
        d = copy.deepcopy(self.doc)
        del d['actions']['terminate_db_connections']
        self.assertFalse([r for r in pol.world_permissions(d, 'arena-ep1') if r[1].startswith('pods')])
        with self.assertRaises(pol.PolicyRefused):
            pol.world_permissions(self.doc, 'arena-ep1', None)  # the action needs the pod's exact name

    def test_rbac_is_for_world_namespaces_only(self):
        for ns in ('default', 'kube-system', 'odys-connector'):
            with self.assertRaises(pol.PolicyRefused):
                pol.world_permissions(self.doc, ns, 'pg-0')

    def test_can_i_names_every_generated_permission(self):
        argv = pol.can_i(self.doc, 'arena-ep1', 'pg-0')
        self.assertIn(('auth', 'can-i', 'create', 'pods/pg-0', '--subresource=exec', '-n', 'arena-ep1'), argv)
        self.assertIn(('auth', 'can-i', 'get', 'namespaces/arena-ep1'), argv)

    def test_a_world_without_postgres_drops_only_terminate(self):
        self.assertIs(pol.world_policy(self.doc, 'pg-0'), self.doc)
        w = pol.world_policy(self.doc, None)
        self.assertEqual(sorted(w['actions']), sorted(k for k in self.doc['actions'] if k != 'terminate_db_connections'))
        self.assertIn('terminate_db_connections', self.doc['actions'], 'the policy itself is not changed')
        self.assertFalse([r for r in pol.world_permissions(w, 'arena-ep1') if r[1].startswith('pods')])

    def test_world_records_reads_only_named_world_records(self):
        d = tempfile.mkdtemp()
        for name, rec in (('arena-a.json', {'namespace': 'arena-a'}), ('arena-b.json', {'namespace': 'arena-c'}),
                          ('kube-system.json', {'namespace': 'kube-system'}), ('notes.txt', {'namespace': 'arena-d'})):
            with open(os.path.join(d, name), 'w') as f:
                json.dump(rec, f)
        with open(os.path.join(d, 'arena-e.json'), 'w') as f:
            f.write('{')
        self.assertEqual([r['namespace'] for r in pol.world_records(d)], ['arena-a'])
        self.assertEqual(pol.world_records(os.path.join(d, 'absent')), [])


class Approvals(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.a = ap.Approvals(self.tmp.name)
        self.h = ap.decision_hash(req())
        self.prop = {'decision_id': 'd1', 'episode': 'ep1', 'incident': 'inc-1', 'action': 'rollback', 'tier': 'HIGH'}

    def tearDown(self):
        self.tmp.cleanup()

    def test_the_hash_names_the_proposal_not_its_timing(self):
        r = req()
        self.assertEqual(ap.decision_hash(r), ap.decision_hash(dict(r, issued_at='2027-01-16T00:00:00Z', ttl_s=60)))
        self.assertNotEqual(ap.decision_hash(r), ap.decision_hash(req(action='restart')))
        self.assertNotEqual(ap.decision_hash(r), ap.decision_hash(req(incident='inc-2')))
        self.assertNotEqual(ap.decision_hash(r), ap.decision_hash(req(ns='arena-ep2')))

    def test_approval_is_bound_to_the_hash_and_used_once(self):
        self.a.request(self.h, self.prop, 300, T0)
        self.assertEqual([p['decision_hash'] for p in self.a.pending(T0 + 1)], [self.h])
        other = ap.decision_hash(req(action='restart'))
        with self.assertRaises(ap.ApprovalRefused):
            self.a.approve(other, T0 + 1, approver='alice')  # nothing pending for that hash
        self.assertEqual(self.a.check(other, T0 + 2)[0][0][:2], 'no')
        rec = self.a.approve(self.h, T0 + 10, approver='alice', reason='looks right')
        self.assertEqual((rec['verdict'], rec['approver'], rec['approver_kind']), ('APPROVED', 'alice', 'local_user'))
        self.assertEqual(self.a.pending(T0 + 11), [])
        p, ev = self.a.check(self.h, T0 + 11)
        self.assertEqual(p, [])
        self.assertEqual(ev['decision_hash'], self.h)
        self.assertTrue(self.a.check(self.h, T0 + 12, used={ev['sha256']})[0])
        with self.assertRaises(ap.ApprovalRefused):
            self.a.deny(self.h, T0 + 13, approver='bob')  # written once

    def test_an_expired_approval_cannot_be_used(self):
        self.a.request(self.h, self.prop, 300, T0)
        rec = self.a.approve(self.h, T0 + 100, approver='alice')
        self.assertEqual(rec['expires_at'], ap._iso(T0 + 300), 'capped to the request expiry, not decided_at + ttl_s')
        self.assertEqual(self.a.check(self.h, T0 + 299)[0], [])
        self.assertIn('expired', self.a.check(self.h, T0 + 300)[0][0])

    def test_an_approval_never_outlives_its_request_and_is_decided_inside_its_window(self):
        self.a.request(self.h, self.prop, 300, T0)
        with self.assertRaises(ap.ApprovalRefused) as cm:
            self.a.approve(self.h, T0 - 1, approver='alice')                 # before the request
        self.assertIn('precedes the request', str(cm.exception))
        rec = self.a.approve(self.h, T0, approver='alice')                   # at the very start: decided_at + ttl_s = expiry
        self.assertEqual(rec['expires_at'], ap._iso(T0 + 300))
        self.assertIn('decided in the future', ' '.join(self.a.check(self.h, T0 - 1)[0]))

    def test_a_forged_decision_outside_the_window_or_past_its_cap_is_refused(self):
        self.a.request(self.h, self.prop, 300, T0)
        rec = self.a.approve(self.h, T0 + 10, approver='alice')
        path = os.path.join(self.tmp.name, self.h, 'DECISION-0001.json')
        for name, change, why in (('outlives the request', {'expires_at': ap._iso(T0 + 310)}, 'after its cap'),
                                  ('decided before the request', {'decided_at': ap._iso(T0 - 5)}, 'outside its request window'),
                                  ('decided after the request expired', {'decided_at': ap._iso(T0 + 300)}, 'outside its request window')):
            with self.subTest(name):
                os.chmod(path, 0o600)
                with open(path, 'w') as f:
                    json.dump(dict(rec, **change), f)
                self.assertIn(why, ' '.join(self.a.check(self.h, T0 + 20)[0]))

    def test_an_expired_request_cannot_be_approved_and_reopens(self):
        self.a.request(self.h, self.prop, 300, T0)
        with self.assertRaises(ap.ApprovalRefused):
            self.a.approve(self.h, T0 + 300, approver='alice')
        self.assertEqual(self.a.pending(T0 + 300), [])
        again = self.a.request(self.h, self.prop, 300, T0 + 301)
        self.assertEqual((again['round'], again['new']), (2, True))
        self.a.approve(self.h, T0 + 302, approver='alice')
        self.assertEqual(self.a.check(self.h, T0 + 303)[0], [])

    def test_deny_stands(self):
        self.a.request(self.h, self.prop, 300, T0)
        self.a.deny(self.h, T0 + 1, approver='bob', reason='not now')
        self.assertIn('DENIED', self.a.check(self.h, T0 + 2)[0][0])
        self.assertTrue(self.a.request(self.h, self.prop, 300, T0 + 3).get('denied'))

    def test_campaign_auto_approval_is_recorded_as_such_with_its_source(self):
        self.a.request(self.h, self.prop, 300, T0)
        rec = self.a.auto_approve(self.h, T0 + 1, '--approve-high flag')
        self.assertEqual((rec['approver'], rec['approver_kind'], rec['reason'], rec['source']),
                         ('campaign configuration', 'campaign_configuration',
                          'auto-approved by campaign configuration (source: --approve-high flag)', '--approve-high flag'))
        self.assertEqual(rec['decision_hash'], self.h)
        self.assertEqual(self.a.check(self.h, T0 + 2)[1]['source'], '--approve-high flag')
        self.assertEqual(ap.AUTO_SOURCES, ('--approve-high flag', 'ODYS_APPROVE_HIGH env', 'policy file'))
        other = ap.Approvals(self.tmp.name)
        h2 = ap.decision_hash(req(incident='x'))
        other.request(h2, self.prop, 300, T0)
        for approver, kind, source in (('alice', 'campaign_configuration', 'policy file'),   # no other principal claims the campaign
                                       (ap.CAMPAIGN, 'campaign_configuration', None),        # an auto-approval without provenance
                                       (ap.CAMPAIGN, 'campaign_configuration', 'somewhere'),
                                       ('alice', 'local_user', 'policy file')):              # a person's approval has none
            with self.subTest(approver=approver, source=source), self.assertRaises(ap.ApprovalRefused):
                other.decide(h2, 'APPROVED', approver, kind, T0, source=source)

    def test_an_auto_approval_without_its_source_is_not_usable(self):
        self.a.request(self.h, self.prop, 300, T0)
        rec = self.a.auto_approve(self.h, T0 + 1, 'policy file')
        path = os.path.join(self.tmp.name, self.h, 'DECISION-0001.json')
        os.chmod(path, 0o600)
        with open(path, 'w') as f:
            json.dump({k: v for k, v in rec.items() if k != 'source'}, f)
        self.assertIn('does not record its source', ' '.join(self.a.check(self.h, T0 + 2)[0]))

    def test_approve_high_names_its_source(self):
        doc = pol.load(pol.DEFAULT_PATH)
        self.assertEqual(pol.approve_high_source(doc, env={}), ('manual', 'policy file'))
        self.assertEqual(pol.approve_high_source(doc, env={local_env.APPROVE_HIGH_ENV: 'auto'}), ('auto', 'ODYS_APPROVE_HIGH env'))
        self.assertEqual(pol.approve_high_source(doc, 'auto', {local_env.APPROVE_HIGH_ENV: 'manual'}), ('auto', '--approve-high flag'))
        self.assertEqual(pol.approve_high_source(dict(doc, approve_high='auto'), env={}), ('auto', 'policy file'))

    def test_the_cli_approver_is_the_local_user(self):
        self.a.request(self.h, self.prop, 300, T0)
        self.assertEqual(self.a.approve(self.h, T0 + 1)['approver'], ap.local_user())

    def test_a_tampered_decision_does_not_bind(self):
        self.a.request(self.h, self.prop, 300, T0)
        self.a.approve(self.h, T0 + 1, approver='alice')
        p = os.path.join(self.tmp.name, self.h, 'DECISION-0001.json')
        with open(p) as f:
            rec = json.load(f)
        rec['request_sha256'] = '0' * 64
        os.chmod(p, 0o600)
        with open(p, 'w') as f:
            json.dump(rec, f)
        self.assertTrue(self.a.check(self.h, T0 + 2)[0])

    def test_default_root_is_under_the_local_home(self):
        self.assertEqual(ap.default_root({'ODYS_LOCAL_HOME': '/x/home'}), '/x/home/connector/approvals')
        self.assertEqual(ap.default_root({ap.ROOT_ENV: '/y'}), '/y')


if __name__ == '__main__':
    unittest.main()
