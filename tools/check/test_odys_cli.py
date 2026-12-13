"""Tests of the `odys` entry point on SYNTHETIC stores. No lab store, cluster or Docker daemon is touched: kubectl, docker,
kind, helm, sg and sudo are replaced by shims that record the call and fail, and KUBECONFIG points nowhere.

    python3 -I -B tools/check/test_odys_cli.py

These tests hold five things. Every command reaches the tool it names, with its exit status passed through. There is no
approval step and no option that asks for one: `odys run` is the request, and the removed options and commands are usage
errors. Nothing reaches a tool unless it is spelled out in `odys`: no abbreviation, no unlisted option. No output named by
the caller lands in a Factory store, this repository or recorded outputs. And under a host hold, nothing starts that
changes a cluster or computes.
"""
import fcntl
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
sys.path.insert(0, os.path.join(REPO, 'tools', 'check'))   # the shared `slow` marker
from slow import slow  # noqa: E402
ODYS = os.path.join(REPO, 'odys')
SHIMMED = ('kubectl', 'docker', 'kind', 'helm', 'sg', 'sudo', 'crictl', 'ctr')
EX = os.path.join(REPO, 'contracts', 'examples')


class Cli(unittest.TestCase):
    def setUp(self):
        self.d = os.path.realpath(tempfile.mkdtemp(prefix='odys-cli-'))
        self.shims = os.path.join(self.d, 'shims')
        os.makedirs(self.shims)
        self.calls = os.path.join(self.d, 'shim-calls.log')
        for name in SHIMMED:
            p = os.path.join(self.shims, name)
            with open(p, 'w') as f:
                f.write('#!/bin/sh\necho "%s $*" >> "%s"\nexit 97\n' % (name, self.calls))
            os.chmod(p, 0o755)
        self.store = os.path.join(self.d, 'store')
        self.env = dict(os.environ, PATH=self.shims + os.pathsep + os.environ.get('PATH', ''), KUBECONFIG=os.path.join(self.d, 'no-kubeconfig'),
                        ODYS_FACTORY_STORE=self.store, HOLD_FILES=os.path.join(self.d, 'no-hold'), ODYS_HEAVY_LOCK=os.path.join(self.d, 'no-heavy-lock'),
                        ODYS_REPLAY_ROOT=os.path.join(self.d, 'replay'), ODYS_REQUALIFY_ROOT=os.path.join(self.d, 'requalify'),
                        ODYS_DEMO_HOME=os.path.join(self.d, 'demo'), ODYS_STATE=os.path.join(self.d, 'mc-state'),
                        ODYS_LOCAL_HOME=os.path.join(self.d, 'local-home'), ODYS_BUILD_HOME=os.path.join(self.d, 'build-home'),
                        ODYS_POST_SEAL_ROOT=os.path.join(self.d, 'post-seal'))
        for k in ('ODYS_FACTORY_SG', 'ODYS_FACTORY_OPS', 'ARENA_BRAIN_PLANE_5S', 'HOLD_DOCKER_ANCESTOR', 'SHELLOPTS', 'ODYS_PYTHON', 'ODYS_MODELS_PYTHON',
                  'ODYS_SAFETY_POLICY'):
            self.env.pop(k, None)

    def tearDown(self):
        for r, ds, fs in os.walk(self.d):
            for x in ds:
                os.chmod(os.path.join(r, x), 0o700)
        shutil.rmtree(self.d)

    def odys(self, *args, timeout=120, env=None, cwd=None):
        p = subprocess.run(['bash', ODYS] + list(args), capture_output=True, text=True, env=env or self.env, timeout=timeout, cwd=cwd or self.d)
        return p.returncode, p.stdout + p.stderr

    def shim_calls(self):
        if not os.path.exists(self.calls):
            return []
        with open(self.calls) as f:
            return f.read().splitlines()

    def init_store(self):
        """A valid, empty Factory store, made by the Factory's own `store init`."""
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(REPO, 'factory', 'cli.py'), 'store', 'init', self.store],
                           capture_output=True, text=True, env=self.env)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)

    def listing(self, root=None):
        root = root or self.store
        return sorted((os.path.relpath(os.path.join(r, x), root), os.lstat(os.path.join(r, x)).st_size if x in fs else None)
                      for r, ds, fs in os.walk(root) for x in ds + fs)

    def sleeper(self, *names):
        """A harmless process whose command line carries the given words (what the tools look for in the process table)."""
        p = subprocess.Popen([sys.executable, '-I', '-c', 'import time; time.sleep(120)'] + list(names))
        self.addCleanup(lambda: (p.kill(), p.wait()))
        time.sleep(0.3)
        return p

    def recorder(self):
        """An ODYS_PYTHON (and ODYS_MODELS_PYTHON) that records the call of a routed tool and starts nothing: every other
        script (protected_paths.py, the hold and lock helpers) runs on the real interpreter. Returns (env, the calls)."""
        rec, log = os.path.join(self.d, 'recorder.py'), os.path.join(self.d, 'routed.jsonl')
        with open(rec, 'w') as f:
            f.write('#!%s -I\nimport json, os, sys\n'
                    'ROUTED = ("/odys_local.py", "/governance.py", "/formula_parity.py", "/odys_setup.py")\n'
                    'if any(a.endswith(ROUTED) for a in sys.argv[1:4]):\n'
                    '    with open(%r, "a") as f:\n'
                    '        f.write(json.dumps({"argv": sys.argv[1:], "store": os.environ.get("ODYS_FACTORY_STORE"),\n'
                    '                            "approvals": os.environ.get("ODYS_APPROVALS_DIR")}) + "\\n")\n'
                    '    sys.exit(0)\n'
                    'os.execv(sys.executable, [sys.executable] + sys.argv[1:])\n' % (sys.executable, log))
        os.chmod(rec, 0o755)

        def calls():
            if not os.path.exists(log):
                return []
            with open(log) as f:
                return [json.loads(x) for x in f.read().splitlines()]
        return dict(self.env, ODYS_PYTHON=rec, ODYS_MODELS_PYTHON=rec), calls

    # ------------------------------------------------------------------------------------------------ the spine: up, run, stop, down
    def test_scenarios_offers_the_fourteen_scenarios_and_the_five_profiles(self):
        rc, out = self.odys('scenarios', '--json')
        self.assertEqual(rc, 0, out)
        s = json.loads(out)
        self.assertEqual(s['scenarios'], ['pod-crash', 'service-latency', 'service-errors', 'postgres-lock-contention', 'redis-latency',
                                          'bad-deploy', 'kafka-consumer-lag', 'rabbitmq-consumer-lag', 'object-store-latency',
                                          'chained-latency-pod-crash', 'chained-errors-pod-crash', 'errors-plus-bad-deploy',
                                          'errors-plus-pod-crash', 'chained-kafka-lag-pod-crash',
                                          'healthy', 'healthy-harmless-deploy', 'healthy-traffic-surge'])   # + the 3 controls
        self.assertEqual([e['alias'] for e in s['scenario_details']],
                         ['F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09', 'DC-1v2', 'DC-2v2', 'IC-1', 'IC-2v2', 'QW-1v2',
                          'HC-1', 'HC-2', 'HC-3'])
        self.assertEqual(sorted(s['profiles']), ['large-dense', 'large-sparse', 'medium', 'small-dense', 'small-sparse'])
        rc, out = self.odys('scenarios')
        self.assertEqual(rc, 0, out)
        for e in s['scenario_details']:
            self.assertIn('%-28s %-7s' % (e['name'], e['alias']), out)
            self.assertIn(e['injects'], out)
        rc, out = self.odys('help')
        self.assertIn('chained-kafka-lag-pod-crash', out)
        self.assertNotRegex(out, r'\b(?:DC-1v2|DC-2v2|IC-2v2|QW-1v2)\b', 'the help names the scenarios, not their versioned codes')
        self.assertEqual(self.odys('scenarios', '--verify-source')[0], 64)
        self.assertEqual(self.shim_calls(), [])
        self.assertFalse(os.path.exists(self.store), 'listing the scenarios needs no store and creates none')
        self.assertFalse(os.path.exists(self.env['ODYS_LOCAL_HOME']))

    def test_cluster_status_and_down_are_read_only_and_stop_only_sets_the_latch_when_nothing_was_created(self):
        home = self.env['ODYS_LOCAL_HOME']
        for args in (['stop', '--cluster', '2'], ['status', '--clusters', '--cluster', '1'], ['run', 'F03', '--cluster', '3'], ['down', '--cluster', '1']):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
                self.assertIn('`odys up` recorded clusters 0 to 0', out)
        rc, out = self.odys('status', '--clusters', '--json')
        self.assertEqual(rc, 0, out)
        c = json.loads(out)['clusters']
        self.assertEqual(len(c), 1)
        self.assertEqual((c[0]['cluster']['name'], c[0]['cluster']['state'], c[0]['automatic_remediation']), ('odys-local', 'ABSENT', False))
        self.assertEqual(c[0]['kubeconfig'], os.path.join(home, 'kubeconfig'), 'its own kubeconfig, never ~/.kube/config')
        rc, out = self.odys('down', '--json')
        self.assertEqual(rc, 0, out)
        d = json.loads(out)['clusters'][0]
        self.assertEqual((d['status'], d['slot']['prom_port']), ('ALREADY_ABSENT', 19092))
        self.assertFalse(os.path.exists(home), 'status and down write nothing while there is no cluster')
        rc, out = self.odys('stop', '--json')
        self.assertEqual(rc, 0, out)
        self.assertEqual(json.loads(out)['latches'], [os.path.join(home, 'STOP')])
        self.assertTrue(os.path.isfile(os.path.join(home, 'STOP')), 'stop sets the latch of the cluster home and nothing else')
        self.assertEqual(sorted(os.listdir(home)), ['STOP'])
        self.assertEqual(self.shim_calls(), [])

    def test_cluster_status_keeps_caps_usage_estimate_and_missing_cost_inputs_apart(self):
        rc, out = self.odys('status', '--clusters', '--json')
        self.assertEqual(rc, 0, out)
        cost = json.loads(out)['clusters'][0]['cost']
        self.assertEqual((cost['configured_caps'], cost['estimated_cost']), (None, None))
        self.assertEqual(cost['observed_usage']['cpu'], 'NOT_OBSERVED')
        self.assertIn('operator unit rates (--cost-rates FILE, odys.cost-rates.v1)', cost['missing_inputs'])
        rates = os.path.join(self.d, 'rates.json')
        with open(rates, 'w') as f:
            json.dump({'schema': 'odys.cost-rates.v1', 'currency': 'EUR', 'per_cpu_hour': 0.05, 'per_gib_hour': 0.01, 'warn_at': None}, f)
        rc, out = self.odys('status', '--clusters', '--cost-rates', rates, '--json')
        self.assertEqual(rc, 0, out)
        self.assertEqual(json.loads(out)['clusters'][0]['cost']['missing_inputs'], ['the configured caps of a local session (odys up)'])
        rc, out = self.odys('status', '--clusters', '--cost-rates', rates)
        self.assertIn('cost        no estimate: missing the configured caps of a local session (odys up)', out)
        with open(rates, 'w') as f:
            json.dump({'schema': 'odys.cost-rates.v1', 'currency': 'EUR', 'billing_account': 'x'}, f)
        rc, out = self.odys('status', '--clusters', '--cost-rates', rates, '--json')
        self.assertEqual(rc, 2, out)
        self.assertEqual(json.loads(out)['status'], 'REFUSED')
        for args in (['status', '--clusters', '--cost', rates], ['down', '--cost-rates', rates], ['status', '--cost-rates', rates]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
        self.assertEqual(self.shim_calls(), [])

    def test_up_refuses_without_a_build_of_this_checkout_and_takes_only_its_own_options(self):
        """Here no build manifest exists: `up` stops at its checks with exit 3, calls nothing and creates no cluster."""
        rc, out = self.odys('up', '--json')
        self.assertEqual(rc, 3, out)
        r = json.loads(out)
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('no build manifest at %s' % os.path.join(self.env['ODYS_BUILD_HOME'], 'BUILD-MANIFEST.json'), r['reason'])
        self.assertIn('./odys setup', r['reason'])
        self.assertEqual(self.shim_calls(), [])
        for args in (['up', '--clusters', '0'], ['up', '--clusters', '9'], ['up', '--clusters', 'x'], ['up', '--clusters'], ['up', '--cpus=4'],
                     ['up', '--cpu', '4'], ['up', '--cluster', '1'], ['up', '--topology', 'factory'], ['up', '--runtime-image', 'sha256:' + 'a' * 64],
                     ['up', '--context', 'prod'], ['up', '--remediate'], ['up', '--seed', '5'], ['up', 'extra'], ['up', '--kubeconfig', self.d],
                     ['up', '--mode', 'remediate'], ['up', '--mode'], ['up', '--mode=observe']):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
        self.assertEqual(self.shim_calls(), [])

    def test_run_refuses_without_a_cluster_session_and_takes_only_its_own_options(self):
        """`odys run S|--all` is the request: no approval, no opt-in, no seed. Without `odys up` it refuses before anything is
        called; a scenario outside the 14, a profile outside the four and a Factory option of its own are usage errors."""
        for args in (['run', 'F03', '--json'], ['run', '--all', '--json'], ['run', '--all', '--plan-only', '--json'],
                     ['run', 'F06', '--profile', 'large-dense', '--mode', 'auto', '--approve-high', 'auto', '--json']):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 2, out)
                self.assertIn('no cluster session (`odys up`)', json.loads(out)['reason'])
        x = os.path.join(self.d, 'x')
        for args in (['run'], ['run', 'F03', 'F04'], ['run', '../x'], ['run', 'F03', '--all'], ['run', '--al'], ['run', 'NOPE'],
                     ['run', 'F03', '--profile', 'huge'], ['run', 'F03', '--profile'], ['run', 'F03', '--prof', 'medium'],
                     ['run', 'F03', '--mode', 'remediate'], ['run', 'F03', '--approve-high', 'yes'], ['run', 'F03', '--cluster', '9'],
                     ['run', 'F03', '--seed', '5'], ['run', 'F03', '--reuse-seed'], ['run', 'F03', '--execute'], ['run', 'F03', '--topology', 'factory'],
                     ['run', 'F03', '--store', x], ['run', 'F03', '--local-home', x], ['run', 'F03', '--invocation-dir', x], ['run', 'F03', '--family', 'F04'],
                     ['run', 'F03', '--max-attempts', '3'], ['run', 'F03', '--accept-balloon-risk'], ['run', 'F03', '--', '--plan-only'],
                     ['run', 'F03', '--profile=medium'], ['run', 'F03', '--kubectl', '-x'], ['run', 'pod-crashes'], ['run', 'f01'],
                     ['run', 'DC-1'], ['run', 'x' * 49]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
                self.assertNotIn('Traceback', out)
        self.assertEqual(self.shim_calls(), [], 'a refused run starts nothing')
        self.assertFalse(os.path.exists(x))
        hold = os.path.join(self.d, 'HOLD')
        open(hold, 'w').close()
        rc, out = self.odys('run', 'F01', env=dict(self.env, HOLD_FILES=hold))
        self.assertEqual(rc, 9, out)
        self.assertFalse(os.path.exists(self.env['ODYS_LOCAL_HOME']), 'nothing is written under a hold')

    def test_run_reaches_the_local_runner_with_the_store_in_use_and_nothing_else(self):
        env, calls = self.recorder()
        demo = os.path.join(REPO, 'apps', 'odys-cli', 'odys_local.py')
        cases = ((['run', 'F03'], ['run', 'F03']),
                 (['run', 'service-errors'], ['run', 'service-errors']),
                 (['run', 'chained-kafka-lag-pod-crash', '--plan'], ['run', 'chained-kafka-lag-pod-crash', '--plan']),
                 (['run', '--all', '--profile', 'large-dense', '--mode', 'auto', '--approve-high', 'auto', '--cluster', '2', '--json'],
                  ['run', '--all', '--profile', 'large-dense', '--mode', 'auto', '--approve-high', 'auto', '--cluster', '2', '--json']),
                 (['run', 'IC-1', '--plan-only', '--kubectl', '/usr/bin/kubectl', '--modcache', self.d],
                  ['run', 'IC-1', '--plan-only', '--kubectl', '/usr/bin/kubectl', '--modcache', self.d]),
                 (['run', '--all', '--profile', 'small-sparse', '--plan'], ['run', '--all', '--profile', 'small-sparse', '--plan']),
                 (['run', '--all', '--clusters', '3'], ['run', '--all', '--clusters', '3']),
                 (['run', '--resume', 'campaign-20270115T080005Z', '--clusters', '2'], ['run', '--resume', 'campaign-20270115T080005Z', '--clusters', '2']))
        for given, expected in cases:
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 0, out)
                self.assertEqual(calls()[-1]['argv'], ['-I', '-B', demo] + expected +
                                 ['--store', self.store, '--post-seal-root', os.path.join(self.d, 'post-seal')])
        for given in (['run', '--resume', 'campaign-20270115T080005Z', '--all'], ['run', 'F03', '--resume', 'campaign-20270115T080005Z']):
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 64, out)
                self.assertIn('--resume continues a campaign', out)
        for given, expected in ((['up', '--clusters', '3', '--cpus', '4', '--no-preload'], ['up', '--clusters', '3', '--cpus', '4', '--no-preload']),
                                (['up', '--mode', 'observe'], ['up', '--mode', 'observe']),
                                (['stop', '--cluster', '1'], ['stop', '--cluster', '1']), (['down', '--json'], ['down', '--json']),
                                (['status', '--clusters', '--cluster', '2'], ['cluster-status', '--cluster', '2'])):
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 0, out)
                self.assertEqual(calls()[-1]['argv'], ['-I', '-B', demo] + expected)
        self.assertEqual(self.shim_calls(), [])

    def test_approve_deny_and_pending_reach_governance_with_one_decision_hash(self):
        env, calls = self.recorder()
        gov = os.path.join(REPO, 'factory', 'governance.py')
        box = os.path.join(self.d, 'approvals')
        for given, argv, approvals in ((['approve', 'a' * 64], ['approve', 'a' * 64], None),
                                       (['deny', 'inc-1:dec.2', '--reason', 'not now'], ['deny', 'inc-1:dec.2', '--reason', 'not now'], None),
                                       (['approve', 'dec-1', '--approvals', box, '--reason', 'ok'], ['approve', 'dec-1', '--reason', 'ok'], box),
                                       (['pending'], ['pending'], None), (['pending', '--approvals', box], ['pending'], box),
                                       # governance.py approvals-root: the one root a launcher hands odys-brain-server --approvals
                                       (['approvals-root'], ['approvals-root'], None),
                                       (['approvals-root', '--approvals', box], ['approvals-root'], box)):
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 0, out)
                self.assertEqual(calls()[-1], {'argv': ['-I', '-B', gov] + argv, 'store': self.store, 'approvals': approvals},
                                 '--approvals reaches governance.py as ODYS_APPROVALS_DIR')
        n = len(calls())
        for given in (['approve'], ['deny'], ['approve', 'a', 'b'], ['pending', 'a'], ['approve', '../x'], ['approve', '-x'],
                      ['deny', '--all'], ['approve', 'dec 1'], ['approve', 'x' * 129], ['approve', 'dec-1', '--principal', 'someone'],
                      ['approve', 'dec-1', '--approvals', os.path.join(REPO, 'approvals')], ['pending', '--approvals'],
                      ['approve', 'dec-1', '--reason'], ['approvals-root', 'x'], ['approvals-root', '--reason', 'r']):
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 64, out)
        self.assertEqual(len(calls()), n, 'a refused decision hash reaches nothing')
        self.assertFalse(os.path.exists(os.path.join(REPO, 'approvals')))

    def test_govern_passes_approve_high_and_the_approvals_directory(self):
        env, calls = self.recorder()
        gov = os.path.join(REPO, 'factory', 'governance.py')
        box, dec = os.path.join(self.d, 'approvals'), os.path.join(EX, 'decision.json')
        rc, out = self.odys('govern', '--state', os.path.join(self.d, 'g1'), '--decision', dec, '--approve-high', 'auto',
                            '--approvals', box, env=env)
        self.assertEqual(rc, 0, out)
        self.assertEqual(calls()[-1], {'argv': ['-I', '-B', gov, 'govern', '--state', os.path.join(self.d, 'g1'), '--decision', dec,
                                                '--approve-high', 'auto'], 'store': self.store, 'approvals': box})
        n = len(calls())
        for args in (['--approval', 'REF'], ['--approve-high', 'yes'], ['--approvals', os.path.join(REPO, 'approvals')]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys('govern', '--state', os.path.join(self.d, 'g2'), '--decision', dec, *args, env=env)
                self.assertEqual(rc, 64, out)
        self.assertEqual(len(calls()), n)

    def test_removed_options_and_commands_are_usage_errors(self):
        """Rule 4: no release candidate, GO record, lab scope, opt-in or operator statement. Their options are a usage error
        wherever they appear, and the commands that took them are gone."""
        for flag in (['--authorize'], ['--authorize=1'], ['--i-am-the-human-operator'], ['--i-state', 'I approve'], ['--provider-opt-in', 'op']):
            for cmd in (['run', 'F03'], ['run', '--all'], ['up'], ['status'], ['check', '--list'], ['approve', 'dec-1'], ['report', '--factory']):
                with self.subTest(' '.join(cmd + flag)):
                    rc, out = self.odys(*(cmd + flag))
                    self.assertEqual(rc, 64, out)
                    self.assertIn('was removed', out)
        for cmd in (['local', 'up'], ['local', 'run', '--all'], ['lab'], ['lab', 'scope'], ['plan', 'F03'], ['m5', 'agreement'], ['m5', 'adoption-check']):
            with self.subTest(' '.join(cmd)):
                rc, out = self.odys(*cmd)
                self.assertEqual(rc, 64, out)
                self.assertRegex(out, 'was removed|was renamed')
        for flag in ('--authorize', '--i-am-the-human-operator', '--provider-opt-in', '--execute'):
            p = subprocess.run([sys.executable, '-I', '-B', os.path.join(REPO, 'apps', 'odys-cli', 'odys_local.py'), 'run', 'F01', flag, '--json'],
                               capture_output=True, text=True, env=self.env)
            self.assertEqual(p.returncode, 64, 'the tool behind it takes none of them either: ' + p.stdout + p.stderr)
        self.assertEqual(self.shim_calls(), [])
        self.assertFalse(os.path.exists(self.store))

    def test_odys_spells_no_approval_and_reaches_the_factory_only_through_its_own_runner(self):
        with open(ODYS) as f:
            body = f.read().split('set -euo pipefail', 1)[1]
        self.assertEqual(sorted(x.strip() for x in body.splitlines() if '"${FACTORY[@]}"' in x),
                         ['exec "${FACTORY[@]}" check ;;', 'exec "${FACTORY[@]}" report ${rest[@]+"${rest[@]}"}'])
        for word in ('--authorize', '--i-am-the-human-operator', '--i-state', '--provider-opt-in'):
            self.assertEqual(body.count(word), 1, '%s appears once: in the refusal of removed options' % word)
        for word in ('ARENA_FACTORY_PROVIDER_OPT_IN', 'ARENA_FACTORY_F04_BOUNDED_LOCK_APPROVAL', 'LAB-SCOPE', 'release_pins', 'live_campaign',
                     'live_scenario', 'factory/operator/', 'GO-'):
            self.assertNotIn(word, body)
        for rel in (('factory', 'local_env.py'), ('factory', 'factory_cli.py'), ('factory', 'factory_episode.py'),
                    ('factory', 'admission.py'), ('factory', 'preflight.py'), ('factory', 'planner.py')):
            with open(os.path.join(REPO, *rel)) as f:
                src = f.read()
            for word in ("'--authorize'", 'ARENA_FACTORY_PROVIDER_OPT_IN', 'ARENA_FACTORY_F04_BOUNDED_LOCK_APPROVAL', 'i-am-the-human-operator',
                         'LAB-SCOPE', 'release_proof', 'provider_opt_in'):
                self.assertNotIn(word, src, '%s in %s' % (word, '/'.join(rel)))
        self.assertIn('unset HOLD_DOCKER_ANCESTOR', body, 'the hold wrapper never stops Docker containers on behalf of this entry point')

    def test_rbac_reaches_the_world_rbac_of_one_namespace_and_takes_only_its_own_options(self):
        """`rbac` gives the executor's least-privilege RBAC for one world namespace (local_env.world_rbac): no adopted policy,
        no pinned sha256; nothing names another cluster, context or kubeconfig."""
        env, calls = self.recorder()
        demo = os.path.join(REPO, 'apps', 'odys-cli', 'odys_local.py')
        pol = os.path.join(self.d, 'remediation-policy.json')
        with open(pol, 'w') as f:
            f.write('{}')
        for given in (['rbac', '--namespace', 'arena-ep-1'], ['rbac', '--namespace', 'arena-ep-1', '--postgres', 'pg-1', '--policy', pol,
                                                              '--cluster', '1', '--json']):
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 0, out)
                self.assertEqual(calls()[-1]['argv'], ['-I', '-B', demo] + given)
        n = len(calls())
        for args in (['rbac'], ['rbac', '--policy', pol], ['rbac', '--namespace', 'arena-ep-1', '--policy-sha256', '0' * 64],
                     ['rbac', '--namespace', 'arena-ep-1', '--context', 'prod'], ['rbac', '--namespace', 'arena-ep-1', '--kubeconfig', pol]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args, env=env)
                self.assertEqual(rc, 64, out)
        self.assertEqual(len(calls()), n)
        rc, out = self.odys('rbac', '--namespace', 'kube-system', '--json')
        self.assertEqual(rc, 64, out)
        self.assertIn('is not a world namespace', json.loads(out)['reason'])
        rc, out = self.odys('rbac', '--namespace', 'arena-ep-1', '--cluster', '5', '--json')
        self.assertEqual(rc, 64, out)
        self.assertEqual(self.shim_calls(), [], 'nothing reaches kind or kubectl')

    def test_the_cluster_home_is_never_inside_a_store_or_this_repository(self):
        self.init_store()
        for place in (os.path.join(self.store, 'local'), os.path.join(REPO, 'local-home')):
            for args in (['up'], ['status'], ['status', '--clusters'], ['run', '--all'], ['stop'], ['down'], ['doctor', '--offline']):
                with self.subTest(place + ' ' + ' '.join(args)):
                    rc, out = self.odys(*args, env=dict(self.env, ODYS_LOCAL_HOME=place))
                    self.assertEqual(rc, 64, out)
                    self.assertIn('the cluster home (ODYS_LOCAL_HOME)', out)
            self.assertFalse(os.path.exists(place))

    def test_a_hold_stops_up_run_and_rbac_and_leaves_status_stop_and_down(self):
        hold = os.path.join(self.d, 'HOLD')
        open(hold, 'w').close()
        env = dict(self.env, HOLD_FILES=hold)
        for args in (['up'], ['run', '--all'], ['run', 'F03'], ['rbac', '--namespace', 'arena-ep-1']):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args, env=env)
                self.assertEqual(rc, 9, out)
        self.assertEqual(self.shim_calls(), [])
        self.assertFalse(os.path.exists(self.env['ODYS_LOCAL_HOME']))
        for args in (['status'], ['status', '--clusters'], ['down'], ['stop'], ['scenarios']):
            with self.subTest('still works: ' + ' '.join(args)):
                self.assertEqual(self.odys(*args, env=env)[0], 0)
    # ------------------------------------------------------------------------------------------------ holds and the heavy lock
    @slow('runs the check twice and waits on the real heavy lock')
    def test_the_heavy_lock_is_created_and_taken_on_a_fresh_host(self):
        """The defect: with no lock file yet, a heavy command ran without the lock. Now the file is created, and the command
        waits for whoever holds it."""
        lock = self.env['ODYS_HEAVY_LOCK']
        self.assertFalse(os.path.exists(lock))
        rc, out = self.odys('check', '--only', 'imports', '--profile', 'export')
        self.assertEqual(rc, 0, out)
        self.assertTrue(os.path.isfile(lock), 'the first heavy command creates the lock file')
        fd = os.open(lock, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            p = subprocess.Popen(['bash', ODYS, 'check', '--only', 'imports', '--profile', 'export'], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                 text=True, env=self.env, cwd=self.d)
            self.addCleanup(lambda: (p.poll() is None and p.kill(), p.wait()))
            time.sleep(3)
            self.assertIsNone(p.poll(), 'the second heavy command waits while the lock is held')
        finally:
            os.close(fd)                                                       # releases the lock
        self.assertEqual(p.wait(timeout=120), 0, p.stdout.read())

    # ------------------------------------------------------------------------------------------------ what there is
    def test_help_names_every_command_and_an_unknown_command_is_a_usage_error(self):
        rc, out = self.odys('help')
        self.assertEqual(rc, 0)
        for word in ('odys setup', 'odys up', 'odys run', 'odys scenarios', 'odys status', 'odys stop', 'odys down', 'odys rbac', 'odys approve',
                     'odys ui', 'odys demo', 'odys package', 'odys security check', 'odys doctor', 'odys report', 'odys replay', 'odys evaluate science',
                     'odys evaluate models', 'odys evaluate replay', 'odys govern', 'odys learn', 'odys pending', 'odys deny', 'odys check', 'odys approvals-root',
                     'odys models parity agreement', 'odys models parity reference', 'odys models parity shadow-check', 'odys help',
                     '--profile small-sparse|small-dense|medium|large-sparse|large-dense', '--clusters N', '--models [PATH]'):
            self.assertIn(word, out)
        self.assertIn('There is no approval step: `odys run` is the request', out)
        for word in ('odys local', 'odys lab', 'odys plan', 'odys m5', 'release candidate', 'LAB-SCOPE'):
            self.assertNotIn(word, out)
        for bad in ('launch', 'authorize', 'go', 'execute', 'remediate', 'release'):
            rc, out = self.odys(bad)
            self.assertEqual(rc, 64, bad)
            self.assertIn("unknown command '%s'" % bad, out)
        for args in (['replay', '--help'], ['run', 'F03', '--help'], ['evaluate', 'science', '-h'], ['govern', '--help']):
            rc, out = self.odys(*args)                             # the page of odys itself: a tool's own help would list options that are not passed on
            self.assertEqual(rc, 0, args)
            self.assertIn('odys: one entry point to the ODYS commands.', out)
        self.assertEqual(self.shim_calls(), [])

    def test_status_and_offline_doctor_work_without_a_store(self):
        rc, out = self.odys('status', '--json')
        self.assertEqual(rc, 0, out)
        s = json.loads(out)
        self.assertEqual((s['schema'], s['store'], s['ready']), ('odys.operator.status.v2', self.store, False))
        self.assertEqual((s['policy']['policy_id'], s['policy']['problems']), ('ODYS-DEFAULT', []))
        self.assertEqual((s['build']['verdict'], s['build']['manifest']), ('NOT_VERIFIED', os.path.join(self.env['ODYS_BUILD_HOME'], 'BUILD-MANIFEST.json')))
        self.assertEqual([(c['name'], c['prom_port'], c['session_valid']) for c in s['clusters']], [('odys-local', 19092, False)])
        self.assertIn('no cluster with a session in force (`odys up`)', s['would_refuse'])
        self.assertNotIn('pins', s)
        rc, out = self.odys('doctor', '--offline')
        self.assertEqual(rc, 0, out)
        self.assertIn('safety policy  ODYS-DEFAULT', out)
        self.assertIn('tools                 python', out)
        self.assertNotIn('Factory check of the cluster', out)
        rc, out = self.odys('doctor', '--fix')
        self.assertEqual(rc, 64)
        self.assertEqual(self.shim_calls(), [])
        self.assertFalse(os.path.exists(self.store), 'the sheet creates no store')

    def test_doctor_shows_the_sheet_then_the_factorys_own_check_of_the_cluster(self):
        self.init_store()
        rc, out = self.odys('doctor')
        self.assertEqual(rc, 3, out)
        self.assertIn('ready          NO', out)
        self.assertIn('Factory check of the cluster (cluster, build, policy, host capacity', out)
        self.assertIn('REFUSED: ', out)
        for args in (['doctor', '--cluster', '8'], ['doctor', '--cluster', 'x'], ['doctor', '--clusters', '1']):
            with self.subTest(' '.join(args)):
                self.assertEqual(self.odys(*args)[0], 64)

    # ------------------------------------------------------------------------------------------------ sealed evidence
    def test_replay_and_requalification_refuse_on_a_store_that_is_not_one(self):
        os.makedirs(self.store)
        with open(os.path.join(self.d, 'CAMPAIGN.json'), 'w') as f:
            json.dump({'fixture': 'SYNTHETIC', 'campaign_id': 'c-synthetic', 'status': 'COMPLETE'}, f)
        rc, out = self.odys('replay', os.path.join(self.d, 'CAMPAIGN.json'))
        self.assertEqual(rc, 2, out)
        self.assertIn('NOT STARTED: nothing written', out)
        self.assertFalse(os.path.exists(os.path.join(self.d, 'replay')))
        rc, out = self.odys('replay')
        self.assertEqual(rc, 64)
        rc, out = self.odys('replay', '--recorded', self.d)
        self.assertEqual(rc, 64)
        with open(os.path.join(self.d, 'L.jsonl'), 'w') as f:
            f.write(json.dumps({'event': 'CAMPAIGN_START', 'scenarios': []}) + '\n')
        rc, out = self.odys('evaluate', 'science', '--ledger', os.path.join(self.d, 'L.jsonl'), '--reason', 'SYNTHETIC-CHECK')
        self.assertEqual(rc, 2, out)
        self.assertIn('NOT STARTED: nothing written', out)
        self.assertFalse(os.path.exists(os.path.join(self.d, 'requalify')))

    def test_each_evidence_command_reaches_its_tool(self):
        scores = os.path.join(self.d, 'scores')
        os.makedirs(scores)
        rc, out = self.odys('evaluate', 'models', '--scores', scores, '--target', 'svc-a', '--applied-at', '2026-01-02T03:04:05Z', '--removed-at', '2026-01-02T03:05:05Z')
        self.assertEqual((rc, json.loads(out)), (0, {}), out)           # model_detection.describe on a directory without score records
        rc, out = self.odys('check', '--list')
        self.assertEqual(rc, 0, out)
        self.assertIn('operator-commands', out)
        rc, out = self.odys('check', '--list', '--manifest', 'acceptance.json')
        self.assertEqual(rc, 0, out)
        self.assertIn('mission-control-go-all', out)
        rc, out = self.odys('evaluate')
        self.assertEqual(rc, 64)
        rc, out = self.odys('evaluate', 'brain')
        self.assertEqual(rc, 64)
        self.assertIn('evaluate needs one of: science, models, replay', out)

    def test_report_of_an_episode_reaches_the_local_tool_with_the_post_seal_root(self):
        env, calls = self.recorder()
        demo = os.path.join(REPO, 'apps', 'odys-cli', 'odys_local.py')
        root, ps = os.path.join(self.d, 'post-seal'), os.path.join(self.d, 'ps', 'campaign-x')
        for given, expected in ((['report', 'ep-0123456789abcdef0123'], ['report', 'ep-0123456789abcdef0123']),
                                (['report', 'ep-1', '--template', '--json', '--post-seal', ps],
                                 ['report', 'ep-1', '--template', '--json', '--post-seal', ps])):
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 0, out)
                self.assertEqual(calls()[-1]['argv'], ['-I', '-B', demo] + expected + ['--post-seal-root', root])
        n = len(calls())
        for bad in (['report', '../ep-1'], ['report', 'ep-1', '--post-seal-root', root], ['report', 'ep-1', '--post-seal', self.store],
                    ['report', 'ep-1', '--templat'], ['report', 'ep-1', 'ep-2']):
            with self.subTest(' '.join(bad)):
                rc, out = self.odys(*bad, env=env)
                self.assertEqual(rc, 64, out)
        self.assertEqual(len(calls()), n, 'nothing reached the tool')

    def test_models_parity_reaches_the_formula_parity_harness_with_exact_options(self):
        """`odys models parity` is the formula parity harness of the models (apps/odys-models/formula_parity.py). It has no
        signer, no adoption and no candidate: those were approval steps."""
        env, calls = self.recorder()
        tool = os.path.join(REPO, 'apps', 'odys-models', 'formula_parity.py')
        exp, csv, out_dir, out_file = (os.path.join(self.d, x) for x in ('export', 'scores.csv', 'ref-out', 'agreement.json'))
        os.makedirs(exp)
        cases = ((['agreement'], ['agreement']), (['agreement', '--csv', csv, '--out', out_file], ['agreement', '--csv', csv, '--out', out_file]),
                 (['reference', '--export', exp, '--negative-control', '0.5', '--negative-control', '7', '--csv', csv, '--out', out_dir],
                  ['reference', '--export', exp, '--negative-control', '0.5', '--negative-control', '7', '--csv', csv, '--out', out_dir]),
                 (['reference', '--export', exp, '--out', out_dir], ['reference', '--export', exp, '--out', out_dir]),
                 (['shadow-check', '--package', exp], ['shadow-check', '--package', exp]))
        for given, expected in cases:
            with self.subTest(' '.join(given)):
                rc, out = self.odys('models', 'parity', *given, env=env)
                self.assertEqual(rc, 0, out)
                self.assertEqual(calls()[-1]['argv'], ['-I', '-B', tool] + expected)
        n = len(calls())
        for given in (['models'], ['models', 'formula'], ['models', 'parity'], ['models', 'parity', 'candidate', '--export', exp],
                      ['models', 'parity', 'adoption-check', '--export', exp], ['models', 'parity', 'reference', '--export', exp],
                      ['models', 'parity', 'reference', '--out', out_dir], ['models', 'parity', 'shadow-check'],
                      ['models', 'parity', 'shadow-check', '--package', exp, '--adoption', exp],
                      ['models', 'parity', 'reference', '--export', exp, '--out', out_dir, '--signer', 'someone'],
                      ['models', 'parity', 'agreement', '--out', os.path.join(REPO, 'parity-out')], ['m5', 'agreement']):
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 64, out)
        self.assertEqual(len(calls()), n, 'a refused call reaches nothing')
        self.assertFalse(os.path.exists(os.path.join(REPO, 'parity-out')))

    def test_setup_takes_models_with_or_without_a_path(self):
        env, calls = self.recorder()
        tool = os.path.join(REPO, 'apps', 'odys-cli', 'odys_setup.py')
        models = os.path.join(self.d, 'models-venv')
        for given, expected in ((['setup'], ['--build']), (['setup', '--models'], ['--models', '--build']),
                                (['setup', '--models', models], ['--models', models, '--build']),
                                (['setup', '--models', '--json'], ['--models', '--json', '--build']),
                                (['setup', '--offline', '--models', models, '--json'], ['--offline', '--models', models, '--json', '--build']),
                                (['setup', '--check'], ['--check']), (['setup', '--check', '--json'], ['--check', '--json'])):
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 0, out)
                self.assertEqual(calls()[-1]['argv'], ['-I', '-B', tool] + expected)
        n = len(calls())
        for given in (['setup', '--models', os.path.join(REPO, 'models-here')], ['setup', '--models', self.store], ['setup', '--model'],
                      ['setup', '--models=' + models], ['setup', '--build'], ['setup', '--models', models, models]):
            with self.subTest(' '.join(given)):
                rc, out = self.odys(*given, env=env)
                self.assertEqual(rc, 64, out)
        self.assertEqual(len(calls()), n)
        self.assertFalse(os.path.exists(os.path.join(REPO, 'models-here')))

    def test_the_exit_status_of_the_tool_is_passed_through(self):
        a, b = os.path.join(self.d, 'a'), os.path.join(self.d, 'b')
        os.makedirs(a)
        os.makedirs(b)
        rc, out = self.odys('evaluate', 'replay', '--recorded', a, '--replay', b)
        self.assertEqual(rc, 3, out)                          # replay_compare: INCOMPLETE
        self.assertIn('INCOMPLETE', out)
        rc, out = self.odys('report', '--ledger', os.path.join(self.d, 'absent.jsonl'))
        self.assertNotEqual(rc, 0)
        rc, out = self.odys('report', '--factory')
        self.assertEqual(rc, 3, out)                          # the Factory's own refusal: no Docker and no cluster here
        self.assertIn('REFUSED: ', out)
        # an inherited shell option must not cost the tool its exit status (the hold wrapper waits for the tool as a job)
        rc, out = self.odys('evaluate', 'replay', '--recorded', a, '--replay', b, env=dict(self.env, SHELLOPTS='monitor'))
        self.assertEqual(rc, 3, out)
        rc, out = self.odys('check', '--only', 'no-such-item', env=dict(self.env, SHELLOPTS='monitor'))
        self.assertEqual(rc, 2, out)                          # the runner's own refusal, not 0

    # ------------------------------------------------------------------------------------------------ rule 1: spelled out
    def test_nothing_reaches_a_tool_unless_it_is_spelled_out(self):
        """The tools accept any unambiguous prefix of an option. Here an abbreviation, an option that is not listed, the
        --option=value form and a value that looks like an option all stop in odys: no tool is started."""
        self.init_store()
        x, rec = os.path.join(self.d, 'x'), os.path.join(self.d, 'CAMPAIGN.json')
        before = self.listing()
        cases = (['status', '--jso'], ['status', '--store', x], ['status', '--require-idle'], ['doctor', '--off'], ['scenarios', '--verify'],
                 ['replay', rec, '--out-roo', x], ['replay', rec, '--store', x], ['replay', rec, '--out-root=' + x],
                 ['replay', rec, '--campaign', x], ['evaluate', 'science', '--ledger', x, '--reason', 'R', '--source-sha', 'f' * 40],
                 ['evaluate', 'science', '--led', x, '--reason', 'R'], ['evaluate', 'science', '--ledger', x, '--reason', 'R', '--store', x],
                 ['evaluate', 'models', '--scor', x], ['evaluate', 'replay', '--recorded', x, '--replay', x, '--ou', x],
                 ['report', '--ledger', x, '--out-m', x], ['report', '--factory', '--camp', x], ['report', '--factory', '--store', x],
                 ['govern', '--stat', x, '--decision', x], ['govern', '--state', x, '--decision', x, '--clock', '0'],
                 ['govern', '--state', x, '--decision', x, '--connector-config', x],  # live connector options: never through odys
                 ['govern', '--state', x, '--decision', x, '--connector-state', x], ['govern', '--state', x, '--decision', x, '--live-dir', x],
                 ['models', 'parity', 'agreement', '--ou', x], ['models', 'parity', 'reference', '--exp', x], ['models', 'parity', 'agreement', '--adoption', x],
                 ['models', 'parity', 'shadow-check', '--pack', x], ['run', 'F03', '--prof', 'medium'], ['up', '--cluster', '2'], ['stop', '--clusters', '2'],
                 ['setup', '--model'], ['scenarios', '--science', 'x'],
                 ['check', '--manifes', 'manifest.json'], ['check', '--repo', x], ['check', '--lis'],
                 ['report', '--ledger', '--out-md'], ['replay', rec, '--recorded', '-x'], ['check', '--only'], ['check', '--only', ''])
        for args in cases:
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
                self.assertRegex(out, r"does not take '|needs a value|may not begin with '-'")
                self.assertNotIn('Traceback', out)
        self.assertFalse(os.path.exists(x))
        self.assertEqual(self.listing(), before)
        self.assertEqual(self.shim_calls(), [])

    def test_check_runs_only_a_reviewed_manifest_of_this_checkout(self):
        """A manifest names the commands that run and their environment. It is chosen by name from tools/check/."""
        man = os.path.join(self.d, 'evil.json')
        with open(man, 'w') as f:
            json.dump({'schema': 'odys.check.manifest.v1', 'budget_s': 300, 'jobs': 1, 'profiles': {'vm': {}}, 'items': [
                {'id': 'w', 'timeout_s': 30, 'commands': [{'run': ['sh', '-c', 'echo reached > "%s"' % os.path.join(self.d, 'REACHED')]}]}]}, f)
        for name in (man, 'evil.json', '../../' + os.path.relpath(man, os.path.join(REPO, 'tools', 'check')), 'manifest', 'MANIFEST.json', 'manifest.json/..'):
            with self.subTest(name):
                rc, out = self.odys('check', '--manifest', name, '--out', os.path.join(self.d, 'out'))
                self.assertEqual(rc, 64, out)
                self.assertIn('names a manifest in tools/check/', out)
        self.assertFalse(os.path.exists(os.path.join(self.d, 'REACHED')))
        self.assertFalse(os.path.exists(os.path.join(self.d, 'out')))

    # ------------------------------------------------------------------------------------------------ rule 2: outputs
    @slow('starts every output-taking command through the real launcher')
    def test_no_output_lands_in_a_store_this_repository_or_recorded_outputs(self):
        self.init_store()
        store2, recorded, gov = os.path.join(self.d, 'elsewhere', 'store2'), os.path.join(self.d, 'recorded'), os.path.join(self.d, 'gov-state')
        for p in (store2, os.path.join(recorded, 'c-1', 'run', '_governance'), gov):
            os.makedirs(p)
        for p in (os.path.join(store2, 'WRITER.lock'), os.path.join(recorded, 'DRIVER-LEDGER.jsonl'), os.path.join(gov, 'GOVERNANCE-LEDGER.jsonl'),
                  os.path.join(recorded, 'c-1', 'run', '_governance', 'GOVERNANCE-LEDGER.jsonl')):
            open(p, 'w').close()
        os.symlink(self.store, os.path.join(self.d, 'link-to-store'))
        home = os.path.join(self.d, 'home')
        os.makedirs(os.path.join(home, 'factory-store'))
        os.makedirs(os.path.join(home, 'odys-work', 'live-shadow'))
        places = {'the store in use': os.path.join(self.store, 'factory', 'new'), 'the store, through a link': os.path.join(self.d, 'link-to-store', 'new'),
                  'another store': os.path.join(store2, 'new'), 'this repository': os.path.join(REPO, 'odys-cli-test-never-created'),
                  'recorded outputs': os.path.join(recorded, 'c-1', 'new'), 'the recorded root': os.path.join(recorded, 'NEW'),
                  'a recorded governance state': os.path.join(recorded, 'c-1', 'run', '_governance'), 'a governance state': os.path.join(gov, 'again'),
                  'the default store': os.path.join(home, 'factory-store', 'new'), 'the default recorded root': os.path.join(home, 'odys-work', 'live-shadow', 'new')}
        a, rec, dec = os.path.join(self.d, 'a'), os.path.join(self.d, 'CAMPAIGN.json'), os.path.join(EX, 'decision.json')
        os.makedirs(a)
        commands = {'replay --out-root': lambda p: ['replay', rec, '--out-root', p],
                    'evaluate science --out-root': lambda p: ['evaluate', 'science', '--ledger', a, '--reason', 'R', '--out-root', p],
                    'evaluate models --out': lambda p: ['evaluate', 'models', '--ledger', a, '--out', p],
                    'evaluate replay --out': lambda p: ['evaluate', 'replay', '--recorded', a, '--replay', a, '--out', p],
                    'report --out-md': lambda p: ['report', '--ledger', a, '--out-md', p],
                    'report --out-json': lambda p: ['report', '--ledger', a, '--out-json', p],
                    'govern --state': lambda p: ['govern', '--state', p, '--decision', dec],
                    'models parity agreement --out': lambda p: ['models', 'parity', 'agreement', '--out', p],
                    'models parity reference --out': lambda p: ['models', 'parity', 'reference', '--export', a, '--out', p],
                    'setup --models': lambda p: ['setup', '--models', p],
                    'check --out': lambda p: ['check', '--only', 'imports', '--out', p],
                    'package --out': lambda p: ['package', '--out', p]}
        env = dict(self.env, HOME=home)                         # the default store and the default recorded root of this test only
        before = [self.listing(r) for r in (self.store, store2, recorded, gov, home)]
        for cname, argv in commands.items():
            for pname, place in places.items():
                with self.subTest('%s -> %s' % (cname, pname)):
                    rc, out = self.odys(*argv(place), env=env)
                    self.assertEqual(rc, 64, out)
                    self.assertIn('Give a place outside every Factory store, Git checkout, recorded output and post-seal directory', out)
        for var, argv in (('ODYS_REPLAY_ROOT', ['replay', rec]), ('ODYS_REQUALIFY_ROOT', ['evaluate', 'science', '--ledger', a, '--reason', 'R']),
                          ('ODYS_DEMO_HOME', ['ui', 'synthetic']), ('ODYS_STATE', ['ui', 'clean']), ('ODYS_STATE', ['ui', 'up', a])):
            for pname in ('the store in use', 'another store', 'recorded outputs'):
                with self.subTest('%s -> %s' % (var, pname)):
                    rc, out = self.odys(*argv, env=dict(env, **{var: places[pname]}))
                    self.assertEqual(rc, 64, out)
        self.assertEqual([self.listing(r) for r in (self.store, store2, recorded, gov, home)], before, 'nothing was created in any protected tree')
        self.assertFalse(os.path.exists(os.path.join(REPO, 'odys-cli-test-never-created')))
        self.assertEqual(self.shim_calls(), [])

    def test_the_tool_gets_the_path_that_was_judged(self):
        """A tool opens a path as it is given: with '~/gov' it would make a directory named '~' where it stands. So odys makes
        every output path absolute, judges that path and hands the tool that same path; a tilde the shell did not expand
        is refused."""
        self.init_store()
        a, dec = os.path.join(self.d, 'a'), os.path.join(EX, 'decision.json')
        os.makedirs(os.path.join(a, 'run'))
        before = self.listing()
        for args, env in ((['govern', '--state', '~/gov', '--decision', dec], None), (['check', '--only', 'imports', '--out', '~/chk'], None),
                          (['evaluate', 'replay', '--recorded', a, '--replay', a, '--out', '~/cmp.json'], None),
                          (['report', '--ledger', a, '--out-md', '~'], None),
                          (['ui', 'up', a], dict(self.env, ODYS_DEMO_HOME='~/demo-home')), (['ui', 'synthetic'], dict(self.env, ODYS_STATE='~/state')),
                          (['replay', os.path.join(self.d, 'CAMPAIGN.json')], dict(self.env, ODYS_REPLAY_ROOT='~/replay')),
                          (['govern', '--state', 'gov', '--decision', dec], None), (['check', '--only', 'imports', '--out', 'runs/chk'], None),
                          (['govern', '--state', self.store + '\n', '--decision', dec], None), (['check', '--only', 'imports', '--out', self.store + '\n'], None)):
            with self.subTest(' '.join(args[:3])):
                rc, out = self.odys(*args, env=env, cwd=self.store)            # the working directory is the store itself
                self.assertEqual(rc, 64, out)
        self.assertEqual(self.listing(), before, "nothing landed in the store, under '~' or under a relative name")
        work = os.path.join(self.d, 'work')
        os.makedirs(work)
        rc, out = self.odys('govern', '--state', 'rel-state', '--decision', dec, cwd=work)
        self.assertEqual(rc, 4, out)                                           # the verdict of the example decision: REFUSED
        self.assertTrue(os.path.isfile(os.path.join(work, 'rel-state', 'GOVERNANCE-LEDGER.jsonl')), 'a relative path elsewhere works, from where it was given')

    def test_the_heavy_lock_is_never_a_file_of_a_protected_tree(self):
        """`flock` holds whatever file ODYS_HEAVY_LOCK names. Named as a store's writer lock, a check would hold that lock for
        its whole run, and a campaign that meets a competing writer stops."""
        self.init_store()
        lock = os.path.join(self.store, 'WRITER.lock')
        open(lock, 'a').close()
        a = os.path.join(self.d, 'a')
        os.makedirs(a)
        env = dict(self.env, ODYS_HEAVY_LOCK=lock)
        for args in (['check', '--only', 'imports'], ['models', 'parity', 'agreement'], ['evaluate', 'science', '--ledger', a, '--reason', 'R'],
                     ['evaluate', 'replay', '--recorded', a, '--replay', a], ['ui', 'synthetic'], ['replay', os.path.join(self.d, 'CAMPAIGN.json')]):
            with self.subTest(' '.join(args[:2])):
                rc, out = self.odys(*args, env=env)
                self.assertEqual(rc, 64, out)
                self.assertIn('the heavy lock (ODYS_HEAVY_LOCK)', out)
        link = os.path.join(self.d, 'h.lock')
        os.link(lock, link)                                                    # the same file under a name outside the store
        rc, out = self.odys('check', '--only', 'imports', env=dict(self.env, ODYS_HEAVY_LOCK=link))
        self.assertEqual(rc, 64, out)
        self.assertIn('under another name', out)
        fd = os.open(lock, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)                     # nobody holds it: no process was left behind with it
        finally:
            os.close(fd)
        rc, out = self.odys('status', '--json', env=env)
        self.assertEqual(rc, 0, 'the sheet takes no lock and still works')

    def test_the_store_has_one_spelling_for_every_tool(self):
        """The Python tools expand a leading '~' in the store path; the Factory and the hold wrapper do not. With a tilde the
        shell did not expand, the STOP latch of the store in use would not be a hold."""
        home = os.path.join(self.d, 'home')
        os.makedirs(os.path.join(home, 'fs'))
        open(os.path.join(home, 'fs', 'STOP'), 'w').close()
        env = dict({k: v for k, v in self.env.items() if k != 'HOLD_FILES'}, HOME=home, ODYS_FACTORY_STORE='~/fs')
        for args in (['govern', '--state', os.path.join(self.d, 'g'), '--decision', os.path.join(EX, 'decision.json')], ['status'], ['run', 'F03'],
                     ['scenarios'], ['check', '--list']):
            rc, out = self.odys(*args, env=env)
            self.assertEqual(rc, 64, (args, out))
            self.assertIn("ODYS_FACTORY_STORE begins with '~'", out)
        self.assertEqual(self.odys('help', env=env)[0], 0)
        rc, out = self.odys('govern', '--state', os.path.join(self.d, 'g'), '--decision', os.path.join(EX, 'decision.json'),
                            env=dict(env, ODYS_FACTORY_STORE=os.path.join(home, 'fs')))
        self.assertEqual(rc, 9, 'written out, the STOP latch of that store is a hold: %s' % out)
        self.assertFalse(os.path.exists(os.path.join(self.d, 'g')))

    def test_the_demo_servers_listen_on_loopback_only(self):
        for var, addr in (('ODYS_BRAIN_ADDR', '0.0.0.0:8740'), ('ODYS_EVAL_ADDR', '10.0.0.5:8741'), ('ODYS_BRAIN_ADDR', 'example.org:80'), ('ODYS_EVAL_ADDR', ':8741')):
            rc, out = self.odys('ui', 'synthetic', env=dict(self.env, **{var: addr}))
            self.assertEqual(rc, 64, (var, addr, out))
            self.assertIn('loopback only', out)
        rc, out = self.odys('ui', 'down', env=dict(self.env, ODYS_BRAIN_ADDR='127.0.0.1:8740', ODYS_EVAL_ADDR='[::1]:8741'))
        self.assertNotIn(rc, (9, 64), out)

    def test_govern_shows_the_human_approval_rule_on_the_shipped_example_decision(self):
        """The example decision asks for a rollback. Governance refuses it until the local user answers the approval,
        names the rule and the command that answers it, and constructs no executor."""
        state = os.path.join(self.d, 'governance-state')
        argv = ['govern', '--state', state, '--decision', os.path.join(EX, 'decision.json'), '--trace', os.path.join(EX, 'investigation-trace.json')]
        rc, out = self.odys(*argv)
        self.assertEqual(rc, 4, out)                               # governance.py: 4 = REFUSED
        v = json.loads(out)
        self.assertEqual((v['result'], v['effective_mode'], v['connector']), ('REFUSED', 'SHADOW', None))
        self.assertEqual([r[0] for r in v['refusals']], ['APPROVAL_REQUIRED'])
        self.assertIn('is pending (answer it: ./odys approve ', v['refusals'][0][1])
        ledger = os.path.join(state, 'GOVERNANCE-LEDGER.jsonl')
        with open(ledger) as f:
            first = f.read()
        self.assertEqual(first.count('\n'), 1, 'the verdict is in the hash-chained ledger')
        self.assertEqual(self.shim_calls(), [])
        # governance.py appends to the ledger of an existing state. Through odys every verdict starts a new one.
        rc, out = self.odys(*argv)
        self.assertEqual(rc, 64, out)
        self.assertIn('existing governance state', out)
        with open(ledger) as f:
            self.assertEqual(f.read(), first)
        empty = os.path.join(self.d, 'empty-dir')
        os.makedirs(empty)
        rc, out = self.odys('govern', '--state', empty, '--decision', os.path.join(EX, 'decision.json'))
        self.assertEqual(rc, 64, out)
        self.assertIn('exists: a new path is required', out)
        self.assertEqual(os.listdir(empty), [])

    def test_every_spelling_of_the_govern_state_option_is_judged(self):
        """governance.py parses with argparse: --s, --st, --sta and --stat are --state there. None of them gets through."""
        os.makedirs(self.store)
        with open(os.path.join(REPO, 'factory', 'governance.py')) as f:
            self.assertIn("g.add_argument('--state', required=True)", f.read())
        dec = os.path.join(EX, 'decision.json')
        for opt in ('--s', '--st', '--sta', '--stat', '--state='):
            for where in (os.path.join(self.store, 'gov'), self.store):
                argv = [opt + where] if opt.endswith('=') else [opt, where]
                with self.subTest(' '.join(argv)):
                    rc, out = self.odys('govern', *argv, '--decision', dec)
                    self.assertEqual(rc, 64, out)
                    rc, out = self.odys('govern', '--decision', dec, *argv)
                    self.assertEqual(rc, 64, out)
        self.assertEqual(os.listdir(self.store), [], 'no ledger and no lock in the store')

    # ------------------------------------------------------------------------------------------------ rule 3: holds
    @slow('starts every command through the real launcher under a hold')
    def test_a_host_hold_stops_everything_that_computes_before_it_starts(self):
        self.init_store()
        a = os.path.join(self.d, 'a')
        os.makedirs(os.path.join(a, 'run'))
        open(self.env['HOLD_FILES'], 'w').close()
        before = self.listing()
        stopped = (['replay', os.path.join(self.d, 'CAMPAIGN.json')], ['evaluate', 'science', '--ledger', 'x', '--reason', 'SYNTHETIC-CHECK'],
                   ['evaluate', 'models', '--ledger', a], ['evaluate', 'replay', '--recorded', a, '--replay', a], ['report', '--ledger', a],
                   ['report', '--factory'], ['govern', '--state', os.path.join(self.d, 'g'), '--decision', os.path.join(EX, 'decision.json')],
                   ['run', 'F03'], ['run', '--all'], ['up'], ['doctor'], ['ui', 'up', a], ['ui', 'synthetic'], ['ui'], ['models', 'parity', 'agreement'],
                   ['check'], ['check', '--only', 'imports'],
                   ['setup'], ['demo'], ['package', '--out', os.path.join(self.d, 'pkg')],
                   ['govern', 'operations', '--state', a, '--out', os.path.join(self.d, 'g')], ['govern', 'outcome', '--state', a],
                   ['learn', 'export', '--state', a, '--decisions', a, '--out', os.path.join(self.d, 'g')],
                   ['learn', 'recommend', '--episodes', a, '--out', os.path.join(self.d, 'g')],
                   ['doctor', 'connector', '--context', 'kind-x', '--executor-config', os.path.join(a, 'c.json')])
        for args in stopped:
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 9, out)
                self.assertRegex(out, 'HOLD_REFUSED|a host hold file exists')
                self.assertNotIn('REFUSED: ', out.replace('HOLD_REFUSED', ''), 'the Factory CLI was not started')
        for args in (['status', '--json'], ['status', '--clusters'], ['help'], ['scenarios'], ['doctor', '--offline'], ['check', '--list'], ['ui', 'down'],
                     ['setup', '--check'], ['stop'], ['down']):
            with self.subTest('still works: ' + ' '.join(args)):
                rc, out = self.odys(*args)
                self.assertNotIn(rc, (9, 64), out)                 # what an operator reads, or stops, during a hold
        # `stop` sets the latch of the store in use (the one the remediation Engine reads), under its STOP/action lock; nothing else
        self.assertEqual([x for x in self.listing() if x[0] not in ('STOP', 'ACTION.lock')], before)
        self.assertTrue(os.path.isfile(os.path.join(self.store, 'STOP')))
        self.assertFalse(os.path.exists(os.path.join(self.d, 'g')))
        self.assertEqual(self.shim_calls(), [])

    def test_the_stop_latch_of_the_store_in_use_is_a_hold(self):
        """Left to itself the hold wrapper watches ~/factory-store/STOP. The latch that counts is the one of the store in use."""
        self.init_store()
        env = {k: v for k, v in self.env.items() if k != 'HOLD_FILES'}
        open(os.path.join(self.store, 'STOP'), 'w').close()
        a = os.path.join(self.d, 'a')
        os.makedirs(a)
        for args in (['evaluate', 'replay', '--recorded', a, '--replay', a], ['run', 'F03'], ['up']):
            rc, out = self.odys(*args, env=env)
            self.assertEqual(rc, 9, out)
            self.assertIn(os.path.join(self.store, 'STOP'), out)
        rc, out = self.odys('evaluate', 'replay', '--recorded', a, '--replay', a, env=dict(env, HOLD_FILES=''))
        self.assertEqual(rc, 9, 'an empty HOLD_FILES is unset: it never disables the hold')

    # ------------------------------------------------------------------------------------------------ ui
    def refusal_counts(self, server, counts):
        os.makedirs(self.env['ODYS_STATE'], mode=0o700, exist_ok=True)
        with open(os.path.join(self.env['ODYS_STATE'], '%s-REFUSALS.json' % server), 'w') as f:
            json.dump({'schema': 'odys.refusal-counts.v1', 'server': server, 'window_s': 60, 'keep': 60,
                       'codes': ['unauthorized', 'forbidden', 'forbidden_origin', 'rate_limited'],
                       'windows': [{'start': '2026-12-04T10:00:00Z', 'counts': counts}]}, f)

    def test_security_check_judges_the_mission_control_refusal_counts_and_escalates_only_when_asked(self):
        rc, out = self.odys('security', 'check')
        self.assertEqual(rc, 2, out)
        self.assertIn('no refusal counts', out)
        self.refusal_counts('brain', {'unauthorized': 30})
        self.refusal_counts('eval', {'forbidden': 1})
        esc = os.path.join(self.env['ODYS_STATE'], 'escalations')
        rc, out = self.odys('security', 'check', '--json')
        self.assertEqual(rc, 0, out)
        doc = json.loads(out)
        self.assertEqual([(w['server'], w['code']) for w in doc['warnings']], [('brain', 'unauthorized')])
        self.assertFalse(os.path.exists(esc), 'without --escalate nothing is written')
        for _ in range(2):
            rc, out = self.odys('security', 'check', '--escalate')
            self.assertEqual(rc, 0, out)
        self.assertIn('already escalated', out)
        with open(os.path.join(esc, 'NOTIFY.jsonl')) as f:
            self.assertEqual(len(f.read().splitlines()), 1, 'one escalation per server, code and dedup window')
        conf = os.path.join(self.d, 'thresholds.json')
        with open(conf, 'w') as f:
            json.dump({'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 600, 'thresholds': {'forbidden': 1}}, f)
        rc, out = self.odys('security', 'check', '--config', conf, '--json')
        self.assertEqual((rc, [w['code'] for w in json.loads(out)['warnings']]), (0, ['forbidden']))
        for args in (['security'], ['security', 'block'], ['security', 'check', '--esc'], ['security', 'check', '--counts', conf],
                     ['security', 'check', '--escalation-dir', esc], ['security', 'check', '--config=' + conf]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
        rc, out = self.odys('status', '--json')
        self.assertEqual(rc, 0, out)
        self.assertEqual([w['code'] for w in json.loads(out)['security_refusals']['warnings']], ['unauthorized'])
        rc, out = self.odys('help')
        self.assertIn('odys security check', out)
        self.assertEqual(self.shim_calls(), [])

    def test_policy_is_a_plain_file_and_has_no_lifecycle_command(self):
        for args in (['policy'], ['policy', 'draft'], ['policy', 'adopt'], ['policy', 'check', '--policy', 'x']):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
                self.assertIn('remediation-policy.json', out)
        self.assertEqual(self.shim_calls(), [])

    def governed_state(self):
        """A governance state of one SHADOW verdict, made through `odys govern`, and the directory of its sealed decision."""
        sys.path.insert(0, os.path.join(REPO, 'factory', 'tests'))
        import test_governance as tg
        decisions, state = os.path.join(self.d, 'decisions'), os.path.join(self.d, 'gov-state')
        os.makedirs(decisions)
        with open(os.path.join(decisions, 'd0.json'), 'w') as f:
            json.dump(tg.mk(did='dec-0001', incident='inc-1'), f)
        rc, out = self.odys('govern', '--state', state, '--decision', os.path.join(decisions, 'd0.json'))
        self.assertEqual(rc, 0, out)
        return state, decisions

    def test_govern_operations_and_outcome_reach_governance_with_exact_options(self):
        state, decisions = self.governed_state()
        ops = os.path.join(self.d, 'ops')
        rc, out = self.odys('govern', 'operations', '--state', state, '--out', ops)
        self.assertEqual(rc, 0, out)
        self.assertTrue(os.path.isdir(ops))
        rc, out = self.odys('govern', 'outcome', '--state', state)      # reaches governance.py, which names what is missing
        self.assertEqual(rc, 2, out)
        self.assertIn('the following arguments are required', out)
        for args in (['govern', 'operations', '--stat', state, '--out', ops + '2'], ['govern', 'operations', '--state', state, '--out', ops],
                     ['govern', 'operations', '--state', state, '--out', os.path.join(REPO, 'ops-out')],
                     ['govern', 'outcome', '--state', state, '--clock', '1'], ['govern', 'outcome', '--live-dir', self.d],
                     ['govern', 'outcome', '--state', state, '--eval-dir', os.path.join(REPO, 'eval-out')]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
        self.assertFalse(os.path.exists(os.path.join(REPO, 'ops-out')) or os.path.exists(os.path.join(REPO, 'eval-out')))
        self.assertEqual(self.shim_calls(), [])

    def test_learn_exports_episodes_and_a_shadow_recommendation_through_exact_options(self):
        state, decisions = self.governed_state()
        eps, rec = os.path.join(self.d, 'episodes'), os.path.join(self.d, 'RECOMMENDATION.json')
        rc, out = self.odys('learn', 'export', '--state', state, '--decisions', decisions, '--out', eps)
        self.assertEqual(rc, 0, out)
        self.assertEqual(json.loads(out)['episodes'], 1)
        rc, out = self.odys('learn', 'recommend', '--episodes', eps, '--out', rec, '--min-samples', '5')
        self.assertEqual(rc, 0, out)
        with open(rec) as f:
            r = json.load(f)
        self.assertEqual((r['mode'], r['live_authority']), ('SHADOW', None))
        for args in (['learn'], ['learn', 'adopt', '--episodes', eps], ['learn', 'export', '--sta', state, '--decisions', decisions, '--out', eps + '2'],
                     ['learn', 'export', '--state', state, '--decisions', decisions, '--out', eps],
                     ['learn', 'recommend', '--episodes', eps, '--out', os.path.join(REPO, 'REC.json')]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
        self.assertFalse(os.path.exists(os.path.join(REPO, 'REC.json')))
        self.assertEqual(self.shim_calls(), [])

    def test_doctor_connector_checks_the_executor_permissions_read_only(self):
        cfg = os.path.join(self.d, 'connector.json')
        with open(cfg, 'w') as f:
            f.write('{}')
        rc, out = self.odys('doctor', 'connector', '--context', 'kind-x', '--executor-config', cfg, '--json')
        self.assertNotIn(rc, (9, 64), out)
        self.assertIn('executor permissions', out)
        for args in (['doctor', 'connector', '--context', 'kind-x'], ['doctor', 'connector', '--executor-config', cfg],
                     ['doctor', 'connector', '--context', 'kind-x', '--executor-config', cfg, '--kubectl', '/bin/sh'],
                     ['doctor', '--executor-config', cfg]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)

    def test_ui_serves_governed_live_operations_only_through_the_brain_server_flag(self):
        with open(os.path.join(REPO, 'apps', 'odys-mission-control', 'scripts', 'dev.sh')) as f:
            src = f.read()
        self.assertTrue('[[ -z "${ODYS_LIVE_OPERATIONS:-}" ]] || live+=(--live-operations "$ODYS_LIVE_OPERATIONS")' in src,
                        'dev.sh passes ODYS_LIVE_OPERATIONS to the Brain server only')
        self.assertNotIn('evalrec+=(--live-operations', src)
        with open(ODYS) as f:
            self.assertTrue('ODYS_LIVE_OPERATIONS' in f.read(), 'odys help names ODYS_LIVE_OPERATIONS')

    def test_ui_gives_the_brain_server_alone_the_incident_reports(self):
        """dev.sh passes ODYS_INCIDENT_REPORTS to the Brain server only (--incident-reports, when the directory exists; a
        directory not written yet is read by the server from the environment as no reports); `odys ui up` names the reports
        of the post-seal directory it serves."""
        with open(os.path.join(REPO, 'apps', 'odys-mission-control', 'scripts', 'dev.sh')) as f:
            src = f.read()
        self.assertIn('[[ -z "${ODYS_INCIDENT_REPORTS:-}" || ! -d "$ODYS_INCIDENT_REPORTS" ]] || reports+=(--incident-reports "$ODYS_INCIDENT_REPORTS")', src)
        brain = src.split('"$state/bin/odys-brain-server" --bundle')[1].split('>"$state/brain.log"')[0]
        evals = src.split('"$state/bin/odys-eval-server" serve')[1].split('>"$state/eval.log"')[0]
        self.assertIn('"${reports[@]}"', brain)
        self.assertNotIn('reports', evals, 'the evaluator server never gets the reports')
        self.assertIn('ODYS_INCIDENT_REPORTS=<dir>', src, 'dev.sh documents it')
        with open(ODYS) as f:
            self.assertIn('ODYS_INCIDENT_REPORTS="${ODYS_INCIDENT_REPORTS:-$dir/reports}" bash "$script" up "$dir/run"', f.read())

    def demo_replay(self, *args, env=None):
        """scripts/demo-replay.sh copied beside a dev.sh stub that records the environment it is started with (no build, no
        server): what `up` and `synthetic` give dev.sh."""
        mc = os.path.join(self.d, 'mc')
        os.makedirs(os.path.join(mc, 'scripts'), exist_ok=True)
        shutil.copy(os.path.join(REPO, 'apps', 'odys-mission-control', 'scripts', 'demo-replay.sh'), os.path.join(mc, 'scripts'))
        seen = os.path.join(self.d, 'dev-env.json')
        with open(os.path.join(mc, 'scripts', 'dev.sh'), 'w') as f:
            f.write('#!/bin/sh\nexec %s -I -c "import json, os, sys; json.dump(dict(os.environ, ARGS=sys.argv[1:]), open(%r, \'w\'))" "$@"\n'
                    % (sys.executable, seen))
        os.chmod(os.path.join(mc, 'scripts', 'dev.sh'), 0o700)
        e = {k: v for k, v in self.env.items() if k != 'ODYS_INCIDENT_REPORTS'}
        e.update(HOME=os.path.join(self.d, 'home'), ODYS_APPROVALS_DIR=os.path.join(self.d, 'approvals'), **(env or {}))
        os.makedirs(e['HOME'], exist_ok=True)
        p = subprocess.run(['bash', os.path.join(mc, 'scripts', 'demo-replay.sh')] + list(args), capture_output=True, text=True, env=e, timeout=120)
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        with open(seen) as f:
            return mc, json.load(f)

    def test_demo_replay_serves_the_incident_reports_of_the_run_it_stages(self):
        ps = os.path.join(self.d, 'post-seal', 'campaign-20270115T090000Z')
        os.makedirs(os.path.join(ps, 'run', 'ep-1'))
        os.makedirs(os.path.join(ps, 'reports', 'ep-1'))
        for run in (os.path.join(ps, 'run'), ps):
            with self.subTest(run):
                _, got = self.demo_replay('up', run)
                self.assertEqual((got['ARGS'], got['ODYS_INCIDENT_REPORTS']), (['up'], os.path.join(ps, 'reports')))
        mc, got = self.demo_replay('synthetic')
        self.assertEqual(got['ODYS_INCIDENT_REPORTS'], os.path.join(mc, 'internal', 'odysrec', 'testdata', 'incident-reports-test-fixture'))
        other = os.path.join(self.d, 'other-reports')
        _, got = self.demo_replay('up', ps, env={'ODYS_INCIDENT_REPORTS': other})
        self.assertEqual(got['ODYS_INCIDENT_REPORTS'], other, 'the environment names another directory')

    def test_ui_takes_its_five_commands_and_gives_a_post_seal_directory_its_own_replay_index(self):
        for args in (['ui', 'stage', self.d, os.path.join(self.d, 'staged')], ['ui', 'up'], ['ui', 'up', self.d, self.d],
                     ['ui', 'up', os.path.join(self.d, 'absent')], ['ui', 'synthetic', 'x'], ['ui', 'down', 'x'], ['ui', 'serve']):
            rc, out = self.odys(*args)
            self.assertEqual(rc, 64, (args, out))
        self.assertFalse(os.path.exists(os.path.join(self.d, 'staged')))
        with open(ODYS) as f:
            src = f.read()
        self.assertIn('held env ODYS_REPLAY_INDEX="${ODYS_REPLAY_INDEX:-$dir/evidence/brain/BRAIN-INDEX.json}" \\\n', src)
        rc, out = self.odys('ui', 'down')                      # nothing is running: the demo script says so or stays silent
        self.assertNotIn(rc, (9, 64), out)

    def test_ui_without_a_directory_opens_the_latest_local_campaign(self):
        """Bare `odys ui` and `odys ui up` choose the latest campaign directory under ODYS_POST_SEAL_ROOT that `ui up` can
        serve (run/ and evidence/brain/BRAIN-INDEX.json); bare `odys ui` with none shows the synthetic records. A hold file
        stops the server start, after the choice is printed."""
        root = self.env['ODYS_POST_SEAL_ROOT']
        open(self.env['HOLD_FILES'], 'w').close()
        rc, out = self.odys('ui')
        self.assertEqual(rc, 9, out)
        self.assertIn('no local campaign output under %s yet' % root, out)
        rc, out = self.odys('ui', 'up')
        self.assertEqual(rc, 64, out)
        for cid, complete in (('campaign-20270115T080005Z', True), ('campaign-20270115T090000Z', True),
                              ('campaign-20270115T100000Z', False)):        # the latest has no evidence yet: not servable
            os.makedirs(os.path.join(root, cid, 'run'))
            if complete:
                os.makedirs(os.path.join(root, cid, 'evidence', 'brain'))
                open(os.path.join(root, cid, 'evidence', 'brain', 'BRAIN-INDEX.json'), 'w').close()
        for args in (['ui'], ['ui', 'up']):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 9, out)
                self.assertIn('odys: ui: the latest local campaign: %s' % os.path.join(root, 'campaign-20270115T090000Z'), out)


if __name__ == '__main__':
    unittest.main(verbosity=0)
