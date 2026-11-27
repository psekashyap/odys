"""Hermetic tests of apps/odys-demo/seq2_2_step.sh (the DECISION-EVAL-SEQ-2.2 post-seal step) and its post_episode.sh wiring.

    python3 -I -B apps/odys-demo/test_seq2_2_step.py

No genuine view, truth or store is read: the brain run, pack and SEQ-2.1 dirs are temporary fixtures.
"""
import hashlib
import os
import shutil
import subprocess
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
STEP = os.path.join(HERE, 'seq2_2_step.sh')
PINS = os.path.join(HERE, 'seq2_2_pins.sha256')


def tree_digest(root):
    h = hashlib.sha256()
    for d, _, fs in sorted(os.walk(root)):
        for f in sorted(fs):
            p = os.path.join(d, f)
            h.update(os.path.relpath(p, root).encode() + b'\0')
            with open(p, 'rb') as fh:
                h.update(fh.read())
    return h.hexdigest()


class Step(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='seq22step-')
        self.run_, self.pack, self.seq2 = (os.path.join(self.d, n) for n in ('run', 'evidence', 'eval-seq2'))
        for p in (self.run_, os.path.join(self.pack, 'brain'), os.path.join(self.pack, 'evaluator'),
                  os.path.join(self.seq2, 'ep-x', 'eval-seq'), os.path.join(self.seq2, 'evaluator')):
            os.makedirs(p)
        for rel in ('ep-x/eval-seq/DECISION-EVAL-SEQ-2.json', 'evaluator/SEQUENCE-SUMMARY.seq2.json'):
            with open(os.path.join(self.seq2, rel), 'w') as f:
                f.write('{"frozen": "SEQ-2.1 record fixture"}\n')
        self.before = tree_digest(self.seq2)

    def tearDown(self):
        self.assertEqual(tree_digest(self.seq2), self.before, 'SEQ-2.1 outputs must never change')
        shutil.rmtree(self.d)

    def step(self, out, script=STEP):
        return subprocess.run(['bash', script, self.run_, self.pack, self.seq2, out], capture_output=True, text=True,
                              env={'PATH': os.environ['PATH'], 'HOME': self.d})

    def test_pins_file_matches_the_repository(self):
        with open(PINS) as f:
            rows = [x.split() for x in f if x.strip()]
        self.assertIn('ops/factory/v2/decision_eval_seq2_2.py', [r[1] for r in rows])
        self.assertIn('ops/factory/v2/decision_eval_seq2.py', [r[1] for r in rows])
        for h, rel in rows:
            with open(os.path.join(REPO, rel), 'rb') as fh:
                self.assertEqual(hashlib.sha256(fh.read()).hexdigest(), h, rel)

    def test_positive_twin_runs_into_its_own_dir(self):
        out = os.path.join(self.d, 'eval-seq2-2')
        p = self.step(out)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        self.assertTrue(os.path.isdir(out))

    def test_pin_mismatch_refuses_before_anything_runs(self):
        fake = os.path.join(self.d, 'repo')
        os.makedirs(os.path.join(fake, 'apps', 'odys-demo'))
        shutil.copy(STEP, os.path.join(fake, 'apps', 'odys-demo'))
        shutil.copy(PINS, os.path.join(fake, 'apps', 'odys-demo'))
        with open(PINS) as f:
            rels = [x.split()[1] for x in f if x.strip()]
        for rel in rels:
            os.makedirs(os.path.dirname(os.path.join(fake, rel)), exist_ok=True)
            shutil.copy(os.path.join(REPO, rel), os.path.join(fake, rel))
        fscript = os.path.join(fake, 'apps', 'odys-demo', 'seq2_2_step.sh')
        for rel in ('ops/factory/v2/decision_eval_seq2_2.py', 'ops/factory/v2/decision_eval_seq2.py'):
            with open(os.path.join(fake, rel), 'a') as fh:
                fh.write('\n# tampered\n')
            out = os.path.join(self.d, 'out-' + os.path.basename(rel))
            p = self.step(out, fscript)
            self.assertEqual(p.returncode, 2, p.stdout + p.stderr)
            self.assertIn('pin mismatch', p.stdout)
            self.assertFalse(os.path.exists(out))
            shutil.copy(os.path.join(REPO, rel), os.path.join(fake, rel))
        p = self.step(os.path.join(self.d, 'out-ok'), fscript)          # restored copy: pins match again
        self.assertNotIn('pin mismatch', p.stdout)

    def test_never_writes_into_seq21_or_inputs_and_is_write_once(self):
        for out in (self.seq2, os.path.join(self.seq2, 'sub'), os.path.join(self.run_, 'x'), self.pack):
            p = self.step(out)
            self.assertEqual(p.returncode, 2, out)
            self.assertIn('lies inside', p.stdout)
        out = os.path.join(self.d, 'eval-seq2-2')
        os.makedirs(out)
        p = self.step(out)
        self.assertEqual(p.returncode, 2)
        self.assertIn('write-once', p.stdout)

    def test_post_episode_runs_seq22_after_seq21_into_its_own_dir(self):
        with open(os.path.join(HERE, 'post_episode.sh')) as f:
            s = f.read()
        i21 = s.index('ops/factory/v2/decision_eval_seq2.py run')
        i22 = s.index('apps/odys-demo/seq2_2_step.sh "$OUT/run" "$OUT/evidence" "$OUT/eval-seq2" "$OUT/eval-seq2-2"')
        self.assertLess(i21, i22)
        self.assertNotIn('decision_eval_seq2_2.py', s)          # only through the pinned step


if __name__ == '__main__':
    unittest.main(verbosity=1)
