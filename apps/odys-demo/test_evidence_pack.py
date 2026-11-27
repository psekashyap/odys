"""Focused tests: campaign-manifest selection of the evidence pack (outcome-blind, refusing).

    python3 -I -B -m unittest discover -s apps/odys-demo -p 'test_*.py'
"""
import hashlib
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import evidence_pack as ep  # noqa: E402


def attempt(eid, result='PASS', er='VALID_EPISODE', cleanup='CLEAN', n=1):
    return {'attempt': n, 'episode_id': eid, 'result': result, 'families': ['F01'], 'compound': None, 'seed': 1,
            'run_dir': '/x', 'evidence': {'episode_result': {'result': er}, 'cleanup': cleanup}}


class CampaignSelection(unittest.TestCase):
    def setUp(self):
        self.store = tempfile.mkdtemp()
        os.makedirs(os.path.join(self.store, 'approved'))
        self.appr = os.path.join(self.store, 'approved', 'CAMPAIGN-x.json')
        with open(self.appr, 'w') as fh:
            fh.write('{}')

    def write(self, episodes, status='COMPLETE', appr_sha=None):
        sha = appr_sha or hashlib.sha256(b'{}').hexdigest()
        c = {'schema': ep.SCHEMA_CAMPAIGN, 'status': status, 'campaign_id': 'c1', 'approval': {'path': self.appr, 'sha256': sha},
             'episodes': [{'key': 'k%d' % i, 'attempts': a} for i, a in enumerate(episodes)]}
        p = os.path.join(self.store, 'CAMPAIGN.json')
        with open(p, 'w') as fh:
            json.dump(c, fh)
        return p

    def test_selection_is_outcome_blind_and_lists_exclusions(self):
        p = self.write([[attempt('ep-a', result='FAIL')], [attempt('ep-b', er='INVALID_EPISODE')],
                        [attempt('ep-c', cleanup='CLEANUP_UNKNOWN')], [attempt('ep-d')], [attempt('ep-d', n=2)]])
        entries, sel = ep.campaign_entries(self.store, [p])
        self.assertEqual([e[1] for e in entries], ['ep-a', 'ep-d'])      # evaluator FAIL is still exported
        self.assertEqual(sorted(x['reason'] for x in sel['excluded']),
                         ['cleanup CLEANUP_UNKNOWN', 'duplicate episode_id', 'episode_result INVALID_EPISODE'])

    def test_incomplete_or_unapproved_campaign_is_refused(self):
        with self.assertRaises(SystemExit):
            ep.campaign_entries(self.store, [self.write([], status='RUNNING')])
        with self.assertRaises(SystemExit):
            ep.campaign_entries(self.store, [self.write([], appr_sha='0' * 64)])

    def test_campaign_outside_store_is_refused(self):
        other = tempfile.mkdtemp()
        p = os.path.join(other, 'CAMPAIGN.json')
        with open(p, 'w') as fh:
            json.dump({}, fh)
        with self.assertRaises(SystemExit):
            ep.campaign_entries(self.store, [p])


class CreditedTable(unittest.TestCase):
    """The scenario -> episode table is evaluator-private: read from --credited, never from the repository."""
    A, B = 'ep-0000000000000000c0a1', 'ep-0000000000000000c0b2'

    def write(self, doc):
        p = os.path.join(tempfile.mkdtemp(), 'CREDITED.json')
        with open(p, 'w') as fh:
            json.dump(doc, fh)
        return p

    def test_credited_entries_come_from_the_private_file(self):
        store = tempfile.mkdtemp()
        p = self.write({'scenarios': [{'scenario': 'F01', 'episode_id': self.A}, {'scenario': 'F02', 'episode_id': self.B}]})
        entries, sel = ep.credited_entries(store, p)
        self.assertEqual([(e[0], e[1], e[2]) for e in entries], [('F01', self.A, None), ('F02', self.B, None)])
        self.assertEqual(sel['kind'], 'CREDITED_14')
        self.assertFalse(hasattr(ep, 'SCENARIOS'))

    def test_missing_or_malformed_table_is_refused(self):
        bad = ({}, {'scenarios': []}, {'scenarios': [{'scenario': 'F01', 'episode_id': 'ep-x'}]},
               {'scenarios': [{'scenario': 'F01', 'episode_id': self.A}, {'scenario': 'F01', 'episode_id': self.B}]},
               {'scenarios': [{'scenario': 'F01', 'episode_id': self.A}, {'scenario': 'F02', 'episode_id': self.A}]})
        for doc in bad:
            with self.assertRaises(SystemExit, msg=doc):
                ep.load_credited(self.write(doc))
        with self.assertRaises(SystemExit):
            ep.credited_entries(tempfile.mkdtemp())


if __name__ == '__main__':
    unittest.main()
