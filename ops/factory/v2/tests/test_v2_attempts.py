"""Tests for attempts.py (the per-subject compile-attempt ledger; review M-8, D-STAT-3). Temporary (test-only) roots only.

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_attempts.py
"""
import json
import os
import shutil
import sys
import tempfile
import threading
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import attempts as at  # noqa: E402

WP = 'ab' * 32                                     # a world-profile content_sha256


class TestLedger(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix='attempts-')
        self.root = os.path.join(self.dir, 'ledger')
        self.led = at.AttemptLedger(test_root=self.root)
        self.subj = at.subject_id(WP, 'F06')

    def tearDown(self):
        shutil.rmtree(self.dir)

    def _acc(self, digest, ents_before):
        return {'digest': digest, 'attempts': dict(at.attempts_view(self.subj, ents_before, False))}

    def test_append_chain_and_verify(self):
        e1 = self.led.append(self.subj, 'a' * 64, 'REFUSED', ['gate-a-1'], '2026-11-05T11:50:00Z', 'd1')
        e2 = self.led.append(self.subj, 'b' * 64, 'COMPILED', ['gate-a-1', 'gate-a-2'], '2026-11-05T11:55:00Z', 'd2')
        ents = self.led.entries(self.subj)
        self.assertEqual([e['seq'] for e in ents], [1, 2])
        self.assertEqual(ents[1]['prev_sha256'], e1['entry_sha256'])
        acc = self._acc('b' * 64, ents[:1])
        self.assertEqual(acc['attempts']['ledger_head_sha256'], e1['entry_sha256'])
        self.assertEqual(acc['attempts']['prior_count'], 1)
        self.assertEqual(at.verify_acceptance(acc, self.led), [])
        self.assertTrue(at.verify_acceptance(dict(acc, attempts=dict(acc['attempts'], prior=[])), self.led))
        self.assertTrue(at.verify_acceptance(dict(acc, attempts=dict(acc['attempts'], ledger_head_sha256=at.ZERO)), self.led))
        self.assertTrue(at.verify_acceptance(dict(acc, digest='c' * 64), self.led))
        self.assertTrue(at.verify_acceptance(dict(acc, attempts=dict(acc['attempts'], governing=False)), self.led))
        self.assertEqual(e2['seq'], 2)

    def test_tamper_detected(self):
        self.led.append(self.subj, 'a' * 64, 'REFUSED', ['g'], '2026-11-05T11:50:00Z')
        self.led.append(self.subj, 'b' * 64, 'COMPILED', ['g'], '2026-11-05T11:51:00Z')
        path = os.path.join(self.root, self.subj + '.jsonl')
        lines = open(path).read().splitlines()
        for mutate in (lambda L: [L[0].replace('REFUSED', 'COMPILED'), L[1]],     # rewritten entry
                       lambda L: [L[1]],                                          # deleted first entry
                       lambda L: [L[1], L[0]],                                    # reordered
                       lambda L: [L[0]]):                                         # truncated last line (re-review #3 probe)
            with open(path, 'w') as f:
                f.write('\n'.join(mutate(lines)) + '\n')
            with self.assertRaises(at.LedgerError):
                self.led.entries(self.subj)

    def test_deleted_ledger_and_anchor_tamper_refused(self):
        """D-STAT-3: deleting the subject file reads as a REFUSAL (the anchor holds its entries), not as an empty history; a rewritten
        or truncated anchor refuses too (an entry the anchor does not hold)."""
        self.led.append(self.subj, 'a' * 64, 'REFUSED', ['g'], '2026-11-05T11:50:00Z')
        path = os.path.join(self.root, self.subj + '.jsonl')
        saved = open(path).read()
        os.remove(path)
        with self.assertRaises(at.LedgerError):
            self.led.entries(self.subj)
        with open(path, 'w') as f:
            f.write(saved)
        self.assertEqual(len(self.led.entries(self.subj)), 1)
        anc = open(self.led.anchor).read()
        with open(self.led.anchor, 'w') as f:
            f.write(anc.replace('"seq":1', '"seq":2'))
        with self.assertRaises(at.LedgerError):
            self.led.entries(self.subj)
        with open(self.led.anchor, 'w') as f:
            f.write('')
        with self.assertRaises(at.LedgerError):
            self.led.entries(self.subj)

    def test_alternate_root_is_not_the_production_ledger(self):
        """A record compiled through another root is marked ledger 'test' and does not verify against a different ledger."""
        self.led.append(self.subj, 'a' * 64, 'COMPILED', ['g'], '2026-11-05T11:50:00Z')
        acc = self._acc('a' * 64, [])
        self.assertEqual(at.verify_acceptance(acc, self.led), [])
        other = at.AttemptLedger(test_root=os.path.join(self.dir, 'other'))
        self.assertTrue(at.verify_acceptance(acc, other))
        self.assertTrue(at.verify_acceptance(dict(acc, attempts=dict(acc['attempts'], ledger='production')), self.led))

    def test_concurrent_appends_stay_chained(self):
        def worker(i):
            for j in range(10):
                self.led.append(self.subj, '%064x' % (i * 100 + j), 'COMPILED', ['g'], '2026-11-05T11:50:00Z')
        ts = [threading.Thread(target=worker, args=(i,)) for i in range(4)]
        for t in ts:
            t.start()
        for t in ts:
            t.join()
        ents = self.led.entries(self.subj)
        self.assertEqual(len(ents), 40)
        self.assertEqual([e['seq'] for e in ents], list(range(1, 41)))

    def test_subject_ids_and_fixed_root(self):
        with self.assertRaises(at.LedgerError):
            at.subject_id('small-sparse-s4711', 'F01')              # a world_id is not a subject (D-STAT-3)
        self.assertEqual(at.subject_id(WP, 'F01'), WP + '.F01')
        self.assertEqual(at.DEFAULT_ROOT, os.path.join(at.DEFAULT_STORE, 'qualify', 'attempts'))   # store-relative (rule M)
        self.assertNotIn('day9-ops', at.DEFAULT_ROOT)
        self.assertNotIn('SEED-LEDGER', at.DEFAULT_ROOT)
        self.assertTrue(at.AttemptLedger().production)
        self.assertEqual(at.AttemptLedger().root, at.DEFAULT_ROOT)
        with self.assertRaises(at.LedgerError):
            at.AttemptLedger(test_root=at.DEFAULT_ROOT)
        self.assertEqual(json.loads(json.dumps(self.led.entries(self.subj))), [])


if __name__ == '__main__':
    unittest.main()
