"""The planner's prediction of the deploy's post-activation queue qualification (planner.queue_progress_problem), offline.

A world the deploy refuses after it was deployed (Kafka: "cannot complete within its declared budget", F05
ep-d9055c0e7903115e5fae, F04 ep-aa8a95584de16b865ec8; Redis Streams: "produced no progress", DC-2v2 ep-c5f7f5d8db892afa41ba,
smoke ep-1075d3a9e52721b10001) is skipped at planning time instead. The cases and constants are the shared fixture
arena/internal/liveworld/testdata/queue-progress-screen.json, which the Go deploy test
(queue_progress_screen_test.go) checks against the deploy's own rule: the two cannot drift.
"""
import json
import os
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.join(HERE, '..', '..')
sys.path.insert(0, HERE)
sys.path.insert(0, REPO)
from factory import planner as pl  # noqa: E402

FIXTURE = os.path.join(REPO, 'arena', 'internal', 'liveworld', 'testdata', 'queue-progress-screen.json')


def load():
    with open(FIXTURE) as f:
        return json.load(f)


def rec_of(case):
    """A factory-plan record carrying exactly what the case names: the async provider, the entry services, the queues'
    multiplicities, and the qualification traffic of its deploy (load profile target and burst, or steady episode traffic)."""
    rec = {'composition': {'async_provider': case['provider'], 'entry_services': ['svc-%03d' % i for i in range(case['entry_services'])],
                           'queues': len(case['queues'])},
           'amplification': {'queues': {q: {'records_per_request': m, 'consumer': 'svc-x', 'service_ms': 10}
                                        for q, m in case['queues'].items()}},
           'load_profile': {'target_milli_rps': 1, 'burst_multiplier': 1},
           'episode_traffic': {'effective_milli_rps': 1000}}
    if case['deploy'] == pl.DEPLOY_STEADY:
        rec['episode_traffic'] = {'effective_milli_rps': case['effective_milli_rps']}
    else:
        rec['load_profile'] = {'target_milli_rps': case['effective_milli_rps'], 'burst_multiplier': case['burst_multiplier']}
    return rec


class SharedFixture(unittest.TestCase):
    def test_the_planner_constants_are_the_deploys(self):
        f = load()
        self.assertEqual((pl.KAFKA_PROGRESS_WINDOW_S, pl.KAFKA_MIN_EXPECTED_PROGRESS_RECORDS, pl.KAFKA_PROGRESS_MODEL_MARGIN),
                         (f['kafka']['progress_window_s'], f['kafka']['min_expected_records'], f['kafka']['model_margin']))
        self.assertEqual((pl.REDIS_QUALIFICATION_SAMPLES, pl.REDIS_QUALIFICATION_POLL_S),
                         (f['redis']['samples'], f['redis']['poll_interval_s']))

    def test_kafka_cases_get_the_deploys_exact_verdict_and_message(self):
        n = 0
        for case in load()['cases']:
            if case['provider'] != 'kafka':
                continue
            n += 1
            with self.subTest(case['name']):
                self.assertEqual(pl.queue_progress_problem(rec_of(case), case['deploy']) or '', case['refusal'])
        self.assertGreaterEqual(n, 3)

    def test_redis_streams_cases_name_the_queue_the_deploy_refused(self):
        n = 0
        for case in load()['cases']:
            if case['provider'] == 'kafka':
                continue
            n += 1
            with self.subTest(case['name']):
                why = pl.queue_progress_problem(rec_of(case), case['deploy'])
                if case['redis_refused_queue']:
                    self.assertIn('queue %s is predicted' % case['redis_refused_queue'], why or '')
                    self.assertIn('Redis Streams', why)
                else:
                    self.assertIsNone(why)
        self.assertGreaterEqual(n, 3)


class Screen(unittest.TestCase):
    def test_a_world_without_queues_or_with_rabbitmq_is_not_screened_here(self):
        self.assertIsNone(pl.queue_progress_problem({'composition': {'async_provider': ''}, 'amplification': {'queues': {}}}))
        rec = rec_of(load()['cases'][0])
        rec['composition']['async_provider'] = 'rabbitmq'
        self.assertIsNone(pl.queue_progress_problem(rec))

    def test_unknown_qualification_traffic_fails_closed(self):
        rec = rec_of(load()['cases'][0])
        rec['load_profile'] = {}
        self.assertIn('unknown', pl.queue_progress_problem(rec))

    def test_the_family_judge_skips_the_world_with_the_deploys_reason_and_its_own_category(self):
        rec = dict(rec_of(load()['cases'][0]), static_admission={}, target_facts=[])
        rec['load_profile'] = dict(rec['load_profile'], eligibility='ELIGIBLE')
        with mock.patch.object(pl.safety_policy, 'effective_limits', lambda policy: {'limits': {}}):   # the policy is not read first
            ok, why, choice = pl.judge_candidate('F05', rec, {}, '/nonexistent', {})
        self.assertFalse(ok)
        self.assertIsNone(choice)
        self.assertIn("the deploy's traffic qualification would refuse it (Kafka traffic qualification cannot complete", why)
        self.assertIn('queue queue-003 is predicted to receive 0.0233 records/s, 14.0 records', why)
        self.assertEqual(pl.reason_category(why), 'queue_progress')

    def test_a_compound_judges_its_members_at_the_traffic_it_deploys(self):
        """COMPOUND-LP: E3, E3/v10 and E4/v11 deploy their world's load profile (the executor's overlays v7 / v13 / v14);
        the bare E4 (the not-offered v1 compounds) still deploys the steady plan."""
        seen = []
        real = pl.judge_candidate

        def spy(family, rec, policy, store_root, host, f02_route=None, deploy=pl.DEPLOY_LOAD_PROFILE, scenario=None):
            seen.append((deploy, scenario))
            return False, 'stop', None
        pl.judge_candidate = spy
        try:
            for compound in ('QW-1v2', 'IC-2v2', 'IC-1', 'DC-2'):
                pl.judge_compound(compound, {}, {}, '/nonexistent', {})
        finally:
            pl.judge_candidate = real
        self.assertEqual(seen, [(pl.DEPLOY_LOAD_PROFILE, 'E4/v11'), (pl.DEPLOY_LOAD_PROFILE, 'E3/v10'), (pl.DEPLOY_LOAD_PROFILE, 'E3'),
                                (pl.DEPLOY_STEADY, 'E4')])

if __name__ == '__main__':
    unittest.main()
