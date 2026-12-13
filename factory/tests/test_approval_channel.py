"""The decision channel: where a person approved or denied a HIGH action (the CLI, or Mission Control running the same CLI)."""
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(__file__), '..', '..')))
from factory.connector import approvals as ap  # noqa: E402

PROPOSAL = {'decision_id': 'dec-1', 'episode': 'ep1', 'incident': 'inc-1', 'action': {'type': 'terminate_db_connections', 'params': {}},
            'target': {'namespace': 'arena-ep1', 'dependency': 'postgres'}, 'tier': 'HIGH', 'evidence_ref': None, 'summary': 's'}


class Channel(unittest.TestCase):
    def setUp(self):
        self.box = ap.Approvals(os.path.join(tempfile.mkdtemp(), 'approvals'))

    def open(self, h, now=1000.0):
        self.box.request(h, PROPOSAL, 300, now)

    def test_the_cli_records_its_channel_and_mission_control_its_own(self):
        a, b = 'a1' * 32, 'b2' * 32
        self.open(a)
        self.open(b)
        self.assertEqual(self.box.approve(a, 1010.0)['channel'], 'cli')
        rec = self.box.deny(b, 1010.0, reason='not now', channel='mission-control')
        self.assertEqual((rec['verdict'], rec['approver_kind'], rec['channel']), ('DENIED', 'local_user', 'mission-control'))
        self.assertNotIn('source', rec)

    def test_an_unknown_channel_or_a_channel_on_the_campaign_configuration_is_refused(self):
        h = 'c3' * 32
        self.open(h)
        with self.assertRaises(ap.ApprovalRefused):
            self.box.approve(h, 1010.0, channel='slack')
        with self.assertRaises(ap.ApprovalRefused):
            self.box.decide(h, 'APPROVED', 'campaign_configuration', 1010.0, source=ap.AUTO_SOURCES[0], channel='cli')
        self.assertEqual(self.box.approve(h, 1010.0, channel='mission-control')['channel'], 'mission-control')

    def test_expired_and_unknown_requests_are_refused_whatever_the_channel(self):
        h = 'd4' * 32
        self.open(h, now=1000.0)
        with self.assertRaises(ap.ApprovalRefused):
            self.box.approve(h, 1400.0, channel='mission-control')
        with self.assertRaises(ap.ApprovalRefused):
            self.box.approve('e5' * 32, 1010.0, channel='mission-control')


if __name__ == '__main__':
    unittest.main()
