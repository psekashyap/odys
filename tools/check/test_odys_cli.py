"""Tests of the `odys` entry point on SYNTHETIC stores. No lab store, cluster or Docker daemon is touched: kubectl, docker,
kind, helm, sg and sudo are replaced by shims that record the call and fail, and KUBECONFIG points nowhere.

    python3 -I -B tools/check/test_odys_cli.py

These tests hold five things. Every command reaches the tool it names, with its exit status passed through. There is no
path from `odys` to an authorized launch. Nothing reaches a tool unless it is spelled out in `odys`: no abbreviation, no
unlisted option. No output named by the caller lands in a Factory store, this repository or recorded outputs. And under
a host hold, nothing starts that computes.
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
                        ODYS_LOCAL_HOME=os.path.join(self.d, 'local-home'))
        for k in ('ODYS_FACTORY_SG', 'ODYS_FACTORY_OPS', 'ARENA_BRAIN_PLANE_5S', 'HOLD_DOCKER_ANCESTOR', 'SHELLOPTS'):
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
        """A valid, empty Factory store, made by the Factory's own `store init`: no scope, no release, no authorization."""
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(REPO, 'ops', 'factory', 'v2', 'cli.py'), 'store', 'init', self.store,
                            '--operator', 'synthetic-operator'], capture_output=True, text=True, env=self.env)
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

    # ------------------------------------------------------------------------------------------------ the local environment
    def test_local_run_starts_nothing_and_reports_the_blockers_of_all_fourteen_scenarios(self):
        rc, out = self.odys('local', 'run', '--all', '--json')
        self.assertEqual(rc, 5, out)                                           # blocked: not available in this checkout
        r = json.loads(out)
        self.assertEqual((r['status'], r['executed'], len(r['scenarios'])), ('BLOCKED', 0, 14))
        self.assertEqual(r['counts']['BLOCKED_BY_DEPENDENCY'], 14)
        self.assertEqual((r['mode'], r['automatic_remediation']), ('OBSERVE', False))
        rc, out = self.odys('local', 'run', 'F03')
        self.assertEqual(rc, 5, out)
        self.assertIn('BLOCKED_BY_DEPENDENCY', out)
        rc, out = self.odys('local', 'run', 'F03', '--seed', '588', '--json')
        self.assertEqual(rc, 5, out)
        row = json.loads(out)['scenarios'][0]
        self.assertEqual((row['seed'], row['executed']), (None, False), 'without a local cluster no seed is reserved, and none is consumed')
        self.assertIn('no local cluster exists', row['seed_status'])
        self.assertEqual(self.shim_calls(), [], 'run never calls docker, kind or kubectl')
        self.assertFalse(os.path.exists(self.env['ODYS_LOCAL_HOME']), 'and writes nothing while there is no local cluster')

    def test_local_status_and_down_are_read_only_when_nothing_was_created(self):
        rc, out = self.odys('local', 'status', '--json')
        self.assertEqual(rc, 0, out)
        s = json.loads(out)
        self.assertEqual((s['status'], s['session'], s['automatic_remediation']), ('ABSENT', None, False))
        self.assertEqual(s['kubeconfig'], os.path.join(self.env['ODYS_LOCAL_HOME'], 'kubeconfig'), 'its own kubeconfig, never ~/.kube/config')
        rc, out = self.odys('local', 'down', '--json')
        self.assertEqual((rc, json.loads(out)['status']), (0, 'ALREADY_ABSENT'), out)
        self.assertEqual(self.shim_calls(), [])
        self.assertFalse(os.path.exists(self.env['ODYS_LOCAL_HOME']))

    def test_local_status_keeps_caps_usage_estimate_and_missing_cost_inputs_apart(self):
        rc, out = self.odys('local', 'status', '--json')
        self.assertEqual(rc, 0, out)
        cost = json.loads(out)['cost']
        self.assertEqual((cost['configured_caps'], cost['estimated_cost']), (None, None))
        self.assertEqual(cost['observed_usage']['cpu'], 'NOT_OBSERVED')
        self.assertIn('operator unit rates (--cost-rates FILE, odys.cost-rates.v1)', cost['missing_inputs'])
        rates = os.path.join(self.d, 'rates.json')
        with open(rates, 'w') as f:
            json.dump({'schema': 'odys.cost-rates.v1', 'currency': 'EUR', 'per_cpu_hour': 0.05, 'per_gib_hour': 0.01, 'warn_at': None}, f)
        rc, out = self.odys('local', 'status', '--cost-rates', rates, '--json')
        self.assertEqual(rc, 0, out)
        self.assertEqual(json.loads(out)['cost']['missing_inputs'], ['the configured caps of a local session (odys local up)'])
        rc, out = self.odys('local', 'status', '--cost-rates', rates)
        self.assertIn('cost        no estimate: missing the configured caps of a local session (odys local up)', out)
        with open(rates, 'w') as f:
            json.dump({'schema': 'odys.cost-rates.v1', 'currency': 'EUR', 'billing_account': 'x'}, f)
        rc, out = self.odys('local', 'status', '--cost-rates', rates, '--json')
        self.assertEqual(rc, 2, out)
        self.assertEqual(json.loads(out)['status'], 'REFUSED')
        for args in (['local', 'status', '--cost', rates], ['local', 'down', '--cost-rates', rates]):
            rc, out = self.odys(*args)
            self.assertEqual(rc, 64, out)
        self.assertEqual(self.shim_calls(), [])

    def test_local_up_refuses_without_a_container_runtime_and_says_what_to_do(self):
        """Here docker, kind and kubectl are stand-ins that fail: `up` must stop at its checks, exit 3 and create no cluster."""
        rc, out = self.odys('local', 'up', '--json')
        self.assertEqual(rc, 3, out)
        r = json.loads(out)
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('container_runtime', r['reason'])
        self.assertIn('Do: ', r['reason'])
        self.assertEqual([c.split()[:2] for c in self.shim_calls()], [['docker', 'info']], 'nothing but the read-only runtime probe was called')
        self.assertEqual(os.listdir(os.path.join(self.env['ODYS_LOCAL_HOME'], 'sessions')), [], 'no session is issued for a refused start')

    def test_local_takes_only_its_own_options_and_its_own_cluster_name(self):
        for args in (['local'], ['local', 'launch'], ['local', 'up', '--authorize'], ['local', 'up', '--cpu', '4'], ['local', 'up', '--cpus=4'],
                     ['local', 'run', '--al'], ['local', 'run', 'F03', 'F04'], ['local', 'run', '../x'], ['local', 'run'], ['local', 'run', 'F03', '--all'],
                     ['local', 'down', '--force'], ['local', 'status', 'extra'], ['local', 'up', '--context', 'prod'], ['local', 'up', '--remediate'],
                     ['local', 'run', 'F03', '--seed'], ['local', 'run', 'F03', '--seed', '12x'], ['local', 'run', 'F03', '--seed', '-5'],
                     ['local', 'run', 'F03', '--seed=5'], ['local', 'run', '--all', '--seed', '5'], ['local', 'run', 'F03', '--reuse-seed'],
                     ['local', 'run', 'F03', '--seed', '9223372036854775808'], ['local', 'run', 'F03', '--seed', '007'], ['local', 'up', '--seed', '5']):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
        for name in ('prod', 'odys-factory', 'kind-odys-local', 'odys-local-TOO-LONG-A-SUFFIX'):
            for sub in ('up', 'status', 'down'):
                with self.subTest(name + ' ' + sub):
                    rc, out = self.odys('local', sub, env=dict(self.env, ODYS_LOCAL_CLUSTER=name))
                    self.assertEqual(rc, 64, out)
                    self.assertIn('odys-local', out)
        self.assertEqual([c for c in self.shim_calls() if not c.startswith('docker info')], [], 'no other cluster name reaches kind or kubectl')

    def test_local_prepare_lists_the_preparation_initialises_only_an_empty_store_and_decides_nothing(self):
        """`odys local prepare` on the store in use: one ordered account of what the operator still has to do (local_env.prepare),
        with the only automated step, store init, taken only with --operator; it never contacts a cluster or takes a decision."""
        rc, out = self.odys('local', 'prepare', '--json')
        doc = json.loads(out)
        self.assertEqual((rc, doc['store'], doc['next'], doc['applied']), (5, self.store, 'store', []), out)
        self.assertFalse(os.path.lexists(self.store))
        rc, out = self.odys('local', 'prepare', '--operator', 'synthetic-operator', '--json')
        doc = json.loads(out)
        self.assertEqual((rc, doc['applied'], doc['steps'][0]['state']), (5, ['store'], 'APPLIED'), out)
        before = self.listing()
        rc, out = self.odys('local', 'prepare', '--operator', 'synthetic-operator', '--json')
        self.assertEqual((rc, json.loads(out)['applied']), (5, []), out)
        self.assertEqual(self.listing(), before)
        rc, out = self.odys('local', 'prepare')
        self.assertIn('DECISION release_authorization', out)
        for args in (['local', 'prepare', '--operator', 'Not A Name'], ['local', 'prepare', '--store', '/tmp/x'],
                     ['local', 'prepare', '--authorize'], ['local', 'prepare', 'extra']):
            with self.subTest(' '.join(args)):
                self.assertEqual(self.odys(*args)[0], 64)
        self.assertIn('local prepare: --operator needs an operator name', self.odys('local', 'prepare', '--operator', 'Not A Name')[1])
        rc, out = self.odys('local', 'prepare', '--operator', 'synthetic-operator', env=dict(self.env, ODYS_FACTORY_STORE=os.path.join(self.d, 's2'),
                                                                                          HOLD_FILES=self.store + '/STORE.json'))
        self.assertEqual(rc, 9, out)
        self.assertFalse(os.path.lexists(os.path.join(self.d, 's2')))
        self.assertEqual([c for c in self.shim_calls() if not c.startswith('docker info')], [])

    def test_local_f04_decide_and_adopt_take_only_their_own_options_and_the_owner_statement(self):
        """`odys local f04-decide` / `f04-adopt`: the owner's F04 decision for the owned cluster and the adoption of its draft
        with the owner's review (local_env.f04_decide / f04_adopt) on the store in use. The wrapper passes only their own
        options; the decision needs --i-am-the-human-operator, and none of it runs under a hold or reaches a cluster."""
        dossier = os.path.join(self.d, 'PACKAGE.md')
        with open(dossier, 'w') as f:
            f.write('package\n')
        for args in (['local', 'f04-decide', '--operator', 'synthetic-operator'], ['local', 'f04-decide', '--dossier', dossier],
                     ['local', 'f04-decide', '--operator', 'Not A Name', '--dossier', dossier],
                     ['local', 'f04-decide', '--operator', 'synthetic-operator', '--dossier', dossier, '--store', '/tmp/x'],
                     ['local', 'f04-adopt', '--draft', dossier], ['local', 'f04-adopt', '--draft', dossier, '--review', dossier, '--authorize']):
            with self.subTest(' '.join(args)):
                self.assertEqual(self.odys(*args)[0], 64)
        rc, out = self.odys('local', 'f04-decide', '--operator', 'synthetic-operator', '--dossier', dossier, '--json')
        doc = json.loads(out)
        self.assertEqual((rc, doc['status']), (2, 'REFUSED'), out)
        self.assertIn('--i-am-the-human-operator', doc['reason'])
        rc, out = self.odys('local', 'f04-decide', '--operator', 'synthetic-operator', '--dossier', dossier, '--i-am-the-human-operator',
                            '--json')
        self.assertEqual((rc, json.loads(out)['status']), (2, 'REFUSED'), 'no store, no cluster: refused, nothing written')
        self.assertFalse(os.path.lexists(self.store))
        self.assertEqual([c for c in self.shim_calls() if not c.startswith('docker info')], [])

    def test_local_run_execute_takes_only_its_own_options(self):
        """`odys local run S` plans; `odys local run S --execute` (or `--all --execute`) is the explicit request for the bounded
        local execution through the Factory's own runner (local_env.execute -> cli.py factory --local-home -> run_family) on the
        store the wrapper uses. Its options go only with --execute, an opt-in only as an operator name, never a seed; a hold
        stops it; the Factory topology of `up` only with its runtime image."""
        for args in (['local', 'run', 'F01', '--provider-opt-in', 'op'], ['local', 'run', 'F01', '--kubectl', '/usr/bin/true'],
                     ['local', 'run', 'F01', '--modcache', '/tmp'], ['local', 'run', 'F01', '--execute', '--provider-opt-in', 'Not A Name'],
                     ['local', 'run', 'F01', '--execute', '--seed', '5'], ['local', 'run', 'F01', '--execute', '--reuse-seed'],
                     ['local', 'run', '--execute'], ['local', 'run', 'F01', '--all', '--execute'], ['local', 'run', 'F01', '--factory'],
                     ['local', 'run', 'F01', '--execute', '--kubectl', 'kubectl'], ['local', 'up', '--topology', 'three'],
                     ['local', 'up', '--topology', 'factory'], ['local', 'up', '--runtime-image', 'sha256:' + 'a' * 64],
                     ['local', 'up', '--topology', 'factory', '--runtime-image', 'latest']):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
        for args in (['local', 'run', 'F01', '--execute', '--json'], ['local', 'run', '--all', '--execute', '--json']):
            rc, out = self.odys(*args)
            self.assertEqual(rc, 2, out)
            self.assertIn('no local cluster session', json.loads(out)['reason'])
        rc, out = self.odys('local', 'run', 'F02', '--execute')
        self.assertEqual(rc, 2, out)
        self.assertIn('not offered on the local profile: F02 (PRE_INJECTION_GATE)', out)
        self.assertEqual(self.shim_calls(), [], 'a refused run starts nothing')
        hold = os.path.join(self.d, 'HOLD')
        open(hold, 'w').close()
        rc, out = self.odys('local', 'run', 'F01', '--execute', env=dict(self.env, HOLD_FILES=hold))
        self.assertEqual(rc, 9, out)
        self.assertFalse(os.path.exists(self.env['ODYS_LOCAL_HOME']), 'nothing is written under a hold')

    def test_local_rbac_applies_only_a_pinned_adopted_policy_and_takes_only_its_own_options(self):
        """`local rbac` binds the executor's least-privilege RBAC to the owned local cluster; a policy that does not bind is
        refused before anything is called, and nothing names another cluster or context."""
        junk = os.path.join(self.d, 'policy.json')
        with open(junk, 'w') as f:
            f.write('{}')
        rc, out = self.odys('local', 'rbac', '--policy', junk, '--policy-sha256', '0' * 64, '--json')
        self.assertEqual(rc, 2, out)
        r = json.loads(out)
        self.assertEqual(r['status'], 'REFUSED')
        self.assertIn('the policy does not bind', r['reason'])
        self.assertEqual(self.shim_calls(), [], 'nothing reaches kind or kubectl')
        self.assertFalse(os.path.exists(self.env['ODYS_LOCAL_HOME']), 'and nothing is written')
        for args in (['local', 'rbac'], ['local', 'rbac', '--policy', junk], ['local', 'rbac', '--policy-sha256', '0' * 64],
                     ['local', 'rbac', '--policy', junk, '--policy-sha256', '0' * 64, '--context', 'prod'],
                     ['local', 'rbac', '--policy', junk, '--policy-sha256', '0' * 64, '--kubeconfig', junk],
                     ['local', 'rbac', '--policy', os.path.join(self.d, 'absent.json'), '--policy-sha256', '0' * 64]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)

    def test_the_local_home_is_never_inside_a_store_or_this_repository(self):
        self.init_store()
        for place in (os.path.join(self.store, 'local'), os.path.join(REPO, 'local-home')):
            for sub in ('up', 'status', 'run', 'down'):
                with self.subTest(place + ' ' + sub):
                    rc, out = self.odys('local', sub, *(['--all'] if sub == 'run' else []), env=dict(self.env, ODYS_LOCAL_HOME=place))
                    self.assertEqual(rc, 64, out)
                    self.assertIn('the local home (ODYS_LOCAL_HOME)', out)
            self.assertFalse(os.path.exists(place))

    def test_a_hold_stops_local_up_and_leaves_the_read_only_commands(self):
        hold = os.path.join(self.d, 'HOLD')
        open(hold, 'w').close()
        env = dict(self.env, HOLD_FILES=hold)
        rc, out = self.odys('local', 'up', env=env)
        self.assertEqual(rc, 9, out)
        self.assertEqual(self.shim_calls(), [])
        self.assertEqual(self.odys('local', 'status', env=env)[0], 0)
        self.assertEqual(self.odys('local', 'down', env=env)[0], 0)
        self.assertEqual(self.odys('local', 'run', '--all', env=env)[0], 5)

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
        for word in ('odys doctor', 'odys status', 'odys scenarios', 'odys plan', 'odys replay', 'odys evaluate science', 'odys evaluate models',
                     'odys evaluate replay', 'odys report', 'odys govern', 'odys ui', 'odys check', 'odys m5', 'odys setup', 'odys demo',
                     'odys lab', 'odys package', 'odys local up', 'odys local status', 'odys local run', 'odys local down'):
            self.assertIn(word, out)
        self.assertIn('There is no `authorize` and no `launch` here', out)
        for bad in ('launch', 'authorize', 'go', 'run', 'execute', 'remediate'):
            rc, out = self.odys(bad)
            self.assertEqual(rc, 64, bad)
            self.assertIn("unknown command '%s'" % bad, out)
        for args in (['replay', '--help'], ['plan', 'F03', '--help'], ['evaluate', 'science', '-h'], ['govern', '--help']):
            rc, out = self.odys(*args)                             # the page of odys itself: a tool's own help would list options that are not passed on
            self.assertEqual(rc, 0, args)
            self.assertIn('odys: one entry point to the existing ODYS commands.', out)
        self.assertEqual(self.shim_calls(), [])

    def test_only_the_explicit_owned_local_execute_route_can_lead_to_a_factory_authorization(self):
        """Narrower than the blanket rule it replaces ("no command of odys can pass --authorize to the Factory"), and still
        behavioural: odys itself never spells --authorize, and the one route that may lead to a Factory authorization is
        `odys local run <S>|--all --execute` -> odys_local.py run --execute -> local_env.execute, which adds --authorize to its
        own fixed Factory argv only after its checks. Held here: (1) no default command can authorize, (2) that route is the only
        new one, (4) no Factory option is forwarded. (3) external, replaced and unowned clusters, (5) STOP, holds, expired
        sessions and writer conflicts, (6) missing release, policy or capacity authority and (7) the revalidation at every launch
        boundary are held by test_local_run_execute_takes_only_its_own_options here and by test_v2_local_env (LocalFactory,
        PublicExecute)."""
        with open(ODYS) as f:
            src = f.read()
        body = src.split('set -euo pipefail', 1)[1]
        # the Factory invocations of the entry point itself are unchanged: check, catalog, the plan-only campaign and report
        lines = sorted(x.strip() for x in body.splitlines() if '"${FACTORY[@]}"' in x)
        self.assertEqual(lines, sorted([
            'exec "${FACTORY[@]}" check ;;',
            'exec "${FACTORY[@]}" catalog --revision "$(pin REV)" check ${ARGS[@]+"${ARGS[@]}"} ;;',
            'exec "${FACTORY[@]}" campaign --suite full-spectrum --only "$scenario" --include-verified ${opts[@]+"${opts[@]}"} ;;',
            'exec "${FACTORY[@]}" report ${ARGS[@]+"${ARGS[@]}"}']))
        self.assertIn('    take scenarios --verify-source -- "$@"\n    exec "${FACTORY[@]}" catalog', body)
        self.assertIn('      take "report --factory" --campaign:in -- "$@"\n      no_hold\n      exec "${FACTORY[@]}" report', body)
        self.assertEqual(body.count('opts+=('), 3, 'plan passes on --accept-balloon-risk, --provider-opt-in NAME and the pinned Brain plane, nothing else')
        # (1) odys never spells --authorize, and no command takes it
        self.assertNotIn('--authorize "', body)
        self.assertNotIn('--authorize:', body)
        self.assertNotIn(' --authorize ', body.replace('(--au is\n    # --authorize)', ''))
        for args in (['plan', 'F01', '--authorize'], ['local', 'run', 'F01', '--authorize'], ['local', 'run', 'F01', '--execute', '--authorize'],
                     ['local', 'run', '--all', '--execute', '--authorize'], ['local', 'up', '--authorize'], ['report', '--factory', '--authorize'],
                     ['local', 'run', 'F01', '--au'], ['local', 'run', 'F01', '--exec'], ['local', 'run', 'F01', '--execute=yes']):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(REPO, 'apps', 'odys-demo', 'odys_local.py'), 'run', 'F01', '--authorize', '--json'],
                           capture_output=True, text=True, env=self.env)
        self.assertEqual(p.returncode, 64, 'the tool behind it takes no --authorize either: ' + p.stdout + p.stderr)
        # (2) --execute is taken by one command only, and that command reaches only odys_local.py run
        self.assertEqual([x.strip() for x in body.splitlines() if '--execute' in x and x.strip().startswith('take ')],
                         ['take "local run" --all --seed:val --reuse-seed --execute --provider-opt-in:val --kubectl:val --modcache:val --json -- "$@"'])
        with open(os.path.join(REPO, 'ops', 'factory', 'v2', 'local_env.py')) as f:
            le_src = f.read()
        self.assertEqual(le_src.count("'--authorize'"), 1, 'local_env spells --authorize once, in the fixed argv of execute')
        self.assertIn("(['--authorize'] if authorize else [])", le_src)
        with open(os.path.join(REPO, 'apps', 'odys-demo', 'odys_local.py')) as f:
            demo = f.read()
        self.assertNotIn("'--authorize'", demo)
        self.assertEqual(demo.count('authorize=True'), 1, 'odys_local asks for an authorized run in one place: --execute')
        # (4) nothing of the Factory's own is forwarded through --execute
        for extra in (['--max-attempts', '3'], ['--accept-balloon-risk'], ['--store', self.d], ['--local-home', self.d],
                      ['--invocation-dir', self.d], ['--local-name', 'odys-local-2'], ['--family', 'F03'], ['--include-verified'], ['--brain-plane-5s', 'on'],
                      ['--only', 'F03'], ['--suite', 'full-spectrum'], ['--factory'], ['--', '--authorize']):
            with self.subTest(' '.join(extra)):
                rc, out = self.odys('local', 'run', 'F01', '--execute', *extra)
                self.assertEqual(rc, 64, out)
        named = [x for x in body.splitlines() if 'live_campaign.py' in x]
        self.assertTrue(named and all('die "' in x for x in named), 'the campaign driver is named for the operator in a refusal, never run')
        self.assertNotIn('live_scenario.sh', body)
        self.assertNotIn('ops/factory/v2/operator/', body, 'no human-only script is run or wrapped')
        self.assertIn('unset HOLD_DOCKER_ANCESTOR', body, 'the hold wrapper never stops Docker containers on behalf of this entry point')
        self.assertEqual(self.shim_calls(), [])

    def test_status_and_offline_doctor_work_without_a_store(self):
        rc, out = self.odys('status', '--json')
        self.assertEqual(rc, 0, out)
        s = json.loads(out)
        self.assertEqual((s['store'], s['launch_path']), (None, 'CLOSED'))
        self.assertRegex(s['pins']['REV'], r'^[0-9a-f]{40}$')
        rc, out = self.odys('doctor', '--offline')
        self.assertEqual(rc, 0, out)
        self.assertIn('no Factory store at', out)
        self.assertIn('tools                 python', out)
        self.assertNotIn('Factory lab check', out)
        rc, out = self.odys('doctor', '--fix')
        self.assertEqual(rc, 64)
        self.assertEqual(self.shim_calls(), [])

    def test_doctor_on_a_store_without_a_lab_shows_the_sheet_and_the_factorys_refusal(self):
        self.init_store()
        rc, out = self.odys('doctor')
        self.assertEqual(rc, 3, out)
        self.assertIn('launch path           CLOSED: the pre-launch guard would refuse', out)
        self.assertIn('no human APPROVE_LAB_INFRA scope', out)
        self.assertIn('Factory lab check (store, lab scope, lab cluster', out)
        self.assertIn('REFUSED: no human-approved LAB infrastructure scope', out)
        self.assertEqual(self.shim_calls(), [], 'the Factory refuses before it asks Docker or the cluster anything')

    def test_scenarios_lists_the_catalog_of_the_pinned_release(self):
        rc, out = self.odys('scenarios')
        self.assertEqual(rc, 0, out)
        with open(os.path.join(REPO, 'apps', 'odys-demo', 'release_pins.conf')) as f:
            rev = [x.strip()[4:] for x in f if x.startswith('REV=')][0]
        self.assertIn('for release %s: VALID' % rev[:12], out)
        rows = [x.split()[0] for x in out.splitlines()[1:] if x.strip()]
        sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
        from v2 import catalog
        self.assertEqual(sorted(rows), sorted(catalog.SCENARIOS))
        self.assertEqual(len(rows), 14)
        self.assertEqual(self.shim_calls(), [])
        self.assertFalse(os.path.exists(self.store), 'listing the catalog needs no store and creates none')

    # ------------------------------------------------------------------------------------------------ plan
    def test_plan_refuses_without_a_lab_scope_says_why_and_leaves_the_store_as_it_was(self):
        rc, out = self.odys('plan')
        self.assertEqual(rc, 64)
        rc, out = self.odys('plan', 'F03')
        self.assertEqual(rc, 3, out)
        self.assertIn('REFUSED: operator store %s is not valid' % self.store, out)
        self.assertFalse(os.path.exists(self.store))
        self.init_store()
        before = self.listing()
        rc, out = self.odys('plan', 'F03')
        self.assertEqual(rc, 3, out)
        self.assertIn('REFUSED: no human-approved LAB infrastructure scope: this is not a Factory-owned lab', out)
        self.assertEqual(self.listing(), before, 'a refused plan writes nothing')
        self.assertEqual(self.shim_calls(), [])

    def test_plan_never_authorizes(self):
        self.init_store()
        before = self.listing()
        # the Factory's parser accepts any unambiguous prefix of an option, so every spelling must stop in odys itself
        with open(os.path.join(REPO, 'ops', 'factory', 'v2', 'factory_cli.py')) as f:
            self.assertIn("p.add_argument('--authorize', action='store_true'", f.read())
        spellings = [['--authorize'], ['--accept-balloon-risk', '--authorize'], ['--authorize=1'], ['--au'], ['--aut'], ['--auth'], ['--authoriz'],
                     ['--authorize', '--provider-opt-in', 'someone'], ['--provider-opt-in', 'someone', '--au'], ['--', '--authorize'],
                     ['--only', 'F04'], ['--suite', 'full-spectrum'], ['--brain-plane-5s', 'off'], ['--max-attempts', '3'], ['extra']]
        for extra in spellings:
            rc, out = self.odys('plan', 'F03', *extra)
            self.assertEqual(rc, 64, extra)
            self.assertIn('It never authorizes', out)
            self.assertNotIn('REFUSED', out, 'the Factory CLI is not even started: %r' % (extra,))
        for scenario in ('--authorize', '--au', '-x', 'F03 --authorize', ''):
            rc, out = self.odys('plan', scenario)
            self.assertEqual(rc, 64, scenario)
            self.assertNotIn('REFUSED', out)
        rc, out = self.odys('plan', 'F03', '--provider-opt-in')
        self.assertEqual(rc, 64)
        self.assertEqual(self.listing(), before)
        self.assertEqual(self.shim_calls(), [])

    def test_the_two_options_plan_does_pass_on_reach_the_factory_and_nothing_else_does(self):
        self.init_store()
        for extra in (['--accept-balloon-risk'], ['--provider-opt-in', 'synthetic-operator'], ['--accept-balloon-risk', '--provider-opt-in', 'synthetic-operator']):
            rc, out = self.odys('plan', 'F07', *extra)
            self.assertEqual(rc, 3, (extra, out))                       # the Factory's own refusal: this store is not a lab
            self.assertIn('REFUSED: no human-approved LAB infrastructure scope', out)
        rc, out = self.odys('scenarios', '--science', 'x')
        self.assertEqual(rc, 64)
        self.assertIn("scenarios does not take '--science'", out)

    def test_plan_never_starts_beside_a_campaign(self):
        """A plan takes the Factory writer lock for an instant, and a running campaign that meets a competing writer stops.
        So a plan is refused while the lock is held and while a campaign process exists, before the Factory is started."""
        self.init_store()
        lock = os.path.join(self.store, 'WRITER.lock')
        open(lock, 'a').close()                                         # as the first writer leaves it
        before = self.listing()
        fd = os.open(lock, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            rc, out = self.odys('plan', 'F03')
            self.assertEqual(rc, 2, out)
            self.assertIn('the Factory writer lock of %s is held' % self.store, out)
            self.assertNotIn('REFUSED:', out, 'the Factory CLI was not started')
        finally:
            os.close(fd)
        p = self.sleeper('fixture-not-a-campaign/live_campaign.py', '--mode', 'synthetic-name-only')
        rc, out = self.odys('plan', 'F03')
        self.assertEqual(rc, 2, out)
        self.assertIn('a campaign, launch or post-seal process is running', out)
        self.assertNotIn('REFUSED:', out)
        p.kill()
        p.wait()
        rc, out = self.odys('plan', 'F03')
        self.assertEqual(rc, 3, out)                                    # idle again: the Factory answers, with its own refusal
        self.assertEqual(self.listing(), before)
        self.assertEqual(self.shim_calls(), [])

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
        rc, out = self.odys('m5', 'adoption-check', '--export', os.path.join(self.d, 'no-export'), '--signer', 'nobody', '--adoption', os.path.join(self.d, 'none.json'))
        self.assertNotIn(rc, (0, 64), out)                              # the M5 harness answered: there is no such export
        rc, out = self.odys('evaluate')
        self.assertEqual(rc, 64)
        rc, out = self.odys('evaluate', 'brain')
        self.assertEqual(rc, 64)
        self.assertIn('evaluate needs one of: science, models, replay', out)
        rc, out = self.odys('m5', 'unlock')
        self.assertEqual(rc, 64)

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
        self.assertEqual(rc, 3, out)                          # the Factory's own refusal: this store is not a lab
        self.assertIn('REFUSED: operator store', out)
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
                 ['scenarios', '--science', 'x'], ['replay', rec, '--out-roo', x], ['replay', rec, '--store', x], ['replay', rec, '--out-root=' + x],
                 ['replay', rec, '--campaign', x], ['evaluate', 'science', '--ledger', x, '--reason', 'R', '--source-sha', 'f' * 40],
                 ['evaluate', 'science', '--led', x, '--reason', 'R'], ['evaluate', 'science', '--ledger', x, '--reason', 'R', '--store', x],
                 ['evaluate', 'models', '--scor', x], ['evaluate', 'replay', '--recorded', x, '--replay', x, '--ou', x],
                 ['report', '--ledger', x, '--out-m', x], ['report', '--factory', '--camp', x], ['report', '--factory', '--store', x],
                 ['govern', '--stat', x, '--decision', x], ['govern', '--state', x, '--decision', x, '--clock', '0'],
                 ['govern', '--state', x, '--decision', x, '--connector-config', x],  # C0 live options: never through odys
                 ['govern', '--state', x, '--decision', x, '--connector-state', x], ['govern', '--state', x, '--decision', x, '--live-dir', x],
                 ['m5', 'agreement', '--ou', x], ['m5', 'candidate', '--exp', x], ['m5', 'agreement', '--adoption', x], ['m5', 'shadow-check', '--pack', x],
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
                    'm5 agreement --out': lambda p: ['m5', 'agreement', '--out', p],
                    'm5 candidate --out': lambda p: ['m5', 'candidate', '--export', a, '--signer', 'nobody', '--out', p],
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
        for args in (['check', '--only', 'imports'], ['m5', 'agreement'], ['evaluate', 'science', '--ledger', a, '--reason', 'R'],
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
        for args in (['govern', '--state', os.path.join(self.d, 'g'), '--decision', os.path.join(EX, 'decision.json')], ['status'], ['plan', 'F03'],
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
        """The example decision asks for a rollback. Governance refuses it for lack of a human approval, names the rule,
        and constructs no executor: the approval loop as an operator sees it."""
        state = os.path.join(self.d, 'governance-state')
        argv = ['govern', '--state', state, '--decision', os.path.join(EX, 'decision.json'), '--trace', os.path.join(EX, 'investigation-trace.json')]
        rc, out = self.odys(*argv)
        self.assertEqual(rc, 4, out)                               # governance.py: 4 = REFUSED
        v = json.loads(out)
        self.assertEqual((v['result'], v['effective_mode'], v['connector']), ('REFUSED', 'SHADOW', None))
        self.assertEqual([r[0] for r in v['refusals']], ['APPROVAL_REQUIRED'])
        self.assertIn('no human approval was supplied', v['refusals'][0][1])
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
        with open(os.path.join(REPO, 'ops', 'factory', 'v2', 'governance.py')) as f:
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
    def test_a_host_hold_stops_everything_that_computes_before_it_starts(self):
        self.init_store()
        a = os.path.join(self.d, 'a')
        os.makedirs(os.path.join(a, 'run'))
        open(self.env['HOLD_FILES'], 'w').close()
        before = self.listing()
        stopped = (['replay', os.path.join(self.d, 'CAMPAIGN.json')], ['evaluate', 'science', '--ledger', 'x', '--reason', 'SYNTHETIC-CHECK'],
                   ['evaluate', 'models', '--ledger', a], ['evaluate', 'replay', '--recorded', a, '--replay', a], ['report', '--ledger', a],
                   ['report', '--factory'], ['govern', '--state', os.path.join(self.d, 'g'), '--decision', os.path.join(EX, 'decision.json')],
                   ['plan', 'F03'], ['doctor'], ['ui', 'up', a], ['ui', 'synthetic'], ['m5', 'agreement'], ['check'], ['check', '--only', 'imports'],
                   ['setup'], ['demo'], ['package', '--out', os.path.join(self.d, 'pkg')],
                   ['govern', 'operations', '--state', a, '--out', os.path.join(self.d, 'g')], ['govern', 'outcome', '--state', a],
                   ['learn', 'export', '--state', a, '--decisions', a, '--out', os.path.join(self.d, 'g')],
                   ['learn', 'recommend', '--episodes', a, '--out', os.path.join(self.d, 'g')],
                   ['policy', 'check', '--policy', os.path.join(a, 'P.json')],
                   ['doctor', 'connector', '--context', 'kind-x', '--executor-config', os.path.join(a, 'c.json')])
        for args in stopped:
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 9, out)
                self.assertRegex(out, 'HOLD_REFUSED|a host hold file exists')
                self.assertNotIn('REFUSED: ', out.replace('HOLD_REFUSED', ''), 'the Factory CLI was not started')
        for args in (['status', '--json'], ['help'], ['scenarios'], ['doctor', '--offline'], ['check', '--list'], ['ui', 'down'], ['lab'], ['setup', '--check']):
            with self.subTest('still works: ' + ' '.join(args)):
                rc, out = self.odys(*args)
                self.assertNotIn(rc, (9, 64), out)                 # what an operator reads, or stops, during a hold
        self.assertEqual(self.listing(), before)
        self.assertFalse(os.path.exists(os.path.join(self.d, 'g')))
        self.assertEqual(self.shim_calls(), [])

    def test_the_stop_latch_of_the_store_in_use_is_a_hold(self):
        """Left to itself the hold wrapper watches ~/factory-store/STOP. The latch that counts is the one of the store in use."""
        self.init_store()
        env = {k: v for k, v in self.env.items() if k != 'HOLD_FILES'}
        open(os.path.join(self.store, 'STOP'), 'w').close()
        a = os.path.join(self.d, 'a')
        os.makedirs(a)
        for args in (['evaluate', 'replay', '--recorded', a, '--replay', a], ['plan', 'F03']):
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

    def test_policy_draft_adopt_and_check_reach_the_connector_policy_lifecycle(self):
        sys.path.insert(0, os.path.join(REPO, 'ops', 'factory', 'v2', 'tests'))
        import test_v2_connector as tc
        d = os.path.join(self.d, 'pol')
        os.makedirs(os.path.join(d, 'approvals'))
        deleg, text, body, draft = (os.path.join(d, x) for x in ('DELEGATION.md', 'DECISION.txt', 'BODY.json', 'DRAFT.json'))
        tc.wt(deleg, 'operator delegation\n')
        tc.wt(text, 'I delegate policy adoption.\n')
        tc.wj(body, tc.body(os.path.join(d, 'approvals')))
        rc, out = self.odys('policy', 'draft', '--delegation', deleg, '--decision-ref', 'OP-1', '--decision-text', text,
                            '--body', body, '--out', draft)
        self.assertEqual(rc, 0, out)
        sha = json.loads(out)['content_sha256']
        review = os.path.join(d, 'REVIEW.md')
        tc.wt(review, 'VERDICT: NO BLOCKER\nreviewed draft %s\n' % sha)
        rc, out = self.odys('policy', 'adopt', '--draft', draft, '--review', review, '--out-dir', os.path.join(d, 'adopted'))
        self.assertEqual(rc, 0, out)
        path = json.loads(out)['policy']
        rc, out = self.odys('policy', 'check', '--policy', path)
        self.assertEqual((rc, json.loads(out)['adopted']), (0, True), out)
        for args in (['policy'], ['policy', 'apply', '--policy', path], ['policy', 'check', '--pol', path],
                     ['policy', 'adopt', '--draft', draft, '--review', review, '--out-dir', os.path.join(REPO, 'x')],
                     ['policy', 'draft', '--delegation', deleg, '--decision-ref', 'OP-1', '--decision-text', text, '--body', body,
                      '--out', draft]):
            with self.subTest(' '.join(args)):
                rc, out = self.odys(*args)
                self.assertEqual(rc, 64, out)
        self.assertFalse(os.path.exists(os.path.join(REPO, 'x')))
        self.assertEqual(self.shim_calls(), [])

    def governed_state(self):
        """A governance state of one SHADOW verdict, made through `odys govern`, and the directory of its sealed decision."""
        sys.path.insert(0, os.path.join(REPO, 'ops', 'factory', 'v2', 'tests'))
        import test_v2_governance as tg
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

    def test_ui_takes_its_five_commands_and_gives_a_post_seal_directory_its_own_replay_index(self):
        for args in (['ui'], ['ui', 'stage', self.d, os.path.join(self.d, 'staged')], ['ui', 'up'], ['ui', 'up', self.d, self.d],
                     ['ui', 'up', os.path.join(self.d, 'absent')], ['ui', 'synthetic', 'x'], ['ui', 'down', 'x'], ['ui', 'serve']):
            rc, out = self.odys(*args)
            self.assertEqual(rc, 64, (args, out))
        self.assertFalse(os.path.exists(os.path.join(self.d, 'staged')))
        with open(ODYS) as f:
            src = f.read()
        self.assertIn('held env ODYS_REPLAY_INDEX="${ODYS_REPLAY_INDEX:-$dir/evidence/brain/BRAIN-INDEX.json}" bash "$script" up "$dir/run"', src)
        rc, out = self.odys('ui', 'down')                      # nothing is running: the demo script says so or stays silent
        self.assertNotIn(rc, (9, 64), out)


if __name__ == '__main__':
    unittest.main(verbosity=0)
