"""odys local: the LOCAL development environment, one ODYS-owned disposable kind cluster (stdlib).

    odys local up [--cpus N] [--memory-gib N] [--max-pods N] [--min-free-disk-gib N] [--ttl-hours N] [--no-observability] [--json]
    odys local status [--cost-rates FILE] [--json]
    odys local run <SCENARIO> [--seed N [--reuse-seed]] [--json]
    odys local run --all [--json]
    odys local run <SCENARIO>|--all --execute --store DIR [--provider-opt-in NAME] [--kubectl PATH] [--modcache DIR] [--json]
    odys local down [--json]
    odys local rbac --policy FILE --policy-sha256 SHA256 [--json]
    odys local prepare --store DIR [--operator NAME] [--json]
    odys local f04-decide --store DIR --operator NAME --dossier FILE --i-am-the-human-operator [--json]
    odys local f04-adopt --store DIR --draft FILE --review FILE [--json]

`up` is your request for one bounded cluster named odys-local, with its own kubeconfig under the local home
(ODYS_LOCAL_HOME, default ~/.local/state/odys/local). It asks no question and needs no approval record; it refuses
instead of asking. It never reads or changes ~/.kube/config, and it never touches a cluster it did not create.
ODYS_LOCAL_CLUSTER may name a second one: odys-local-<suffix>.

`run` plans the scenarios as far as this checkout can go. With a local cluster it gives each scenario a seed (its own
next one, or the one named with --seed), records the plan, and then stops: it lists what stands in the way, releases the
seeds and exits 5 without starting anything (ops/factory/v2/local_env.py, local_seeds.py; docs/LOCAL.md).

`run --execute` is the explicit request for a bounded execution on the Factory-topology local cluster that odys created:
each scenario the local profile offers runs as one Factory episode through the Factory's own runner, one at a time
(local_env.execute: a child `cli.py factory --local-home ... run --family S --authorize`, where --authorize is added by
local_env after its checks and is never an option of this tool). The Factory admits every episode itself (release
authorization and adopted policy in the store, capacity, guard, STOP, verified cleanup); the result of each is read from
its own RESULT.json. Exit 0 complete | 2 refused | 3 an episode failed | 130 interrupted.

`rbac` gives the remediation connector's executor exactly the permissions of an ADOPTED remediation policy on the local
cluster, and nothing more (ops/factory/v2/connector/policy.py rbac_manifest): it refuses a policy that does not load under
the sha256 you pinned, a cluster that is not the one odys created, a reserved or absent namespace, an expired session and
STOP. After applying it checks every granted verb (`kubectl auth can-i --as` the executor's service account) and a set of
verbs that must be denied; any surplus or missing permission gives NOT_VERIFIED. It never enables the executor.

`prepare` lists the operator's preparation for `run --execute` in order, each step DONE or still to do, with the existing
command that does it (local_env.prepare: store, runtime image, release, the owner's release authorization, the owner's
safety policy, the owner's first-launch record, the F04 decision naming this cluster, the faulty-image records). It does
one thing itself: with --operator it initialises an absent or empty store (store init). It takes no owner decision.
Exit 0 when every step is done, 5 otherwise.

`f04-decide` is the owner's F04-BOUNDED-LOCK decision for this owned cluster through the existing F04 governance
(local_env.f04_decide): the decision text exactly as f04_governance.decision_text for kind-<name> and the kube-system UID
the ledger recorded, the package you decide on (--dossier) copied beside it, and the lift draft (rules/lift.draft), all
write-once under proposals/f04/ in the store. Only with --i-am-the-human-operator, and only for the operator of the human
FACTORY_LAB authorization of the installed release for this cluster. `f04-adopt` adopts that draft with an independent
review you supply (rules/lift.adopt: approved/LIFT-F04-BOUNDED-LOCK.json, write-once). Neither writes a review.

`status` also keeps four things apart (ops/factory/v2/cost_estimate.py): the configured caps of the session, the usage
observed (run time only), an ESTIMATED cost (only with operator unit rates, --cost-rates FILE, odys.cost-rates.v1: an upper
bound at the caps, never a bill) and the cost inputs that are missing.

The mode is OBSERVE and automatic application remediation is off. No option changes that.

With --json exactly one JSON document goes to stdout, also for a refusal ({"status": "REFUSED", "reason": ...}).
Exit: 0 done | 2 refused | 3 a prerequisite is missing | 5 blocked: not available in this checkout | 64 usage.
"""
import argparse
import json
import os
import re
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
from v2 import cost_estimate, lab_env, local_env, local_seeds  # noqa: E402


class _Usage(Exception):
    pass


class _Parser(argparse.ArgumentParser):
    def error(self, message):
        raise _Usage(message)


def parser():
    ap = _Parser(prog='odys local', description=__doc__.split('\n')[0], allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd')
    u = sub.add_parser('up', allow_abbrev=False)
    for k in ('cpus', 'memory-gib', 'max-pods', 'min-free-disk-gib'):
        u.add_argument('--' + k, type=int)
    u.add_argument('--ttl-hours', type=int, default=local_env.SESSION_TTL_H)
    u.add_argument('--no-observability', action='store_true')
    u.add_argument('--topology', choices=('local', 'factory'), default='local')
    u.add_argument('--runtime-image')
    r = sub.add_parser('run', allow_abbrev=False)
    r.add_argument('scenario', nargs='?')
    r.add_argument('--all', action='store_true')
    r.add_argument('--seed')
    r.add_argument('--reuse-seed', action='store_true')
    r.add_argument('--execute', action='store_true')
    r.add_argument('--store')
    r.add_argument('--provider-opt-in')
    r.add_argument('--kubectl')
    r.add_argument('--modcache')
    rb = sub.add_parser('rbac', allow_abbrev=False)
    rb.add_argument('--policy', required=True)
    rb.add_argument('--policy-sha256', required=True)
    st = sub.add_parser('status', allow_abbrev=False)
    st.add_argument('--cost-rates', help='operator unit rates (odys.cost-rates.v1) for an estimated cost; never a bill')
    pr = sub.add_parser('prepare', allow_abbrev=False)
    pr.add_argument('--store')
    pr.add_argument('--operator')
    fd = sub.add_parser('f04-decide', allow_abbrev=False)
    fd.add_argument('--store')
    fd.add_argument('--operator')
    fd.add_argument('--dossier')
    fd.add_argument('--i-am-the-human-operator', dest='human', action='store_true')
    fa = sub.add_parser('f04-adopt', allow_abbrev=False)
    fa.add_argument('--store')
    fa.add_argument('--draft')
    fa.add_argument('--review')
    for p in (u, r, st, rb, pr, fd, fa, sub.add_parser('down', allow_abbrev=False)):
        p.add_argument('--json', action='store_true')
    return ap


def _human(cmd, out):
    lines = []
    if cmd == 'status':
        c = out['cluster']
        lines += ['Local environment  %s' % out['home'], '  cluster     %s (context %s): %s' % (c['name'], c['context'], c['state']),
                  '              %s' % c['reason'], '  kubeconfig  %s' % out['kubeconfig'],
                  '  mode        %s; automatic application remediation off' % out['mode']]
        s = out['session']
        lines.append('  session     %s' % ('none: `odys local up` issues one' if not s else '%s until %s%s' % (
            'valid' if s['valid'] else 'NOT VALID', s['expires_at'], '' if s['valid'] else ' (%s)' % '; '.join(s['problems']))))
        if out['limits']:
            lines.append('  limits      %(cpus)s CPUs, %(memory_gib)s GiB, %(max_pods)s pods; free disk floor %(min_free_disk_gib)s GiB' % out['limits'])
        lines.append(_fit_line(out['world_fit']))
        if out['stop_latch']:
            lines.append('  STOP        the latch exists: `up` and `run` refuse')
        for t in out['tools']:
            lines.append('  %-11s %s' % (t['tool'], t['found'] or 'MISSING: ' + t['remedy']))
        for s in out.get('seeds') or []:
            lines.append('  seeds       %-8s %s: %s consumed, %s reserved by a running command' % (
                s.get('family') or '?', s.get('regime') or s.get('status'), s.get('consumed'), len(s.get('reserved_live') or [])))
        for ch in (out.get('verify') or {}).get('checks') or []:
            lines.append('  %-4s %-14s %s' % (ch['status'], ch['id'], ch['detail']))
        lines += _cost_lines(out['cost'])
    elif cmd == 'up':
        lines += ['Local cluster %s: %s' % (out['cluster'], out['status'])]
        lines += ['  %-4s %-14s %s' % (ch['status'], ch['id'], ch['detail']) for ch in out['verify']['checks']]
        lines += ['  kubeconfig  %s  (kubectl --kubeconfig %s --context %s get nodes)' % (out['kubeconfig'], out['kubeconfig'], out['context']),
                  '  session     until %s' % out['session']['expires_at'],
                  '  limits      %(cpus)s CPUs, %(memory_gib)s GiB, %(max_pods)s pods' % out['limits'],
                  '  connector   %s (%s, executor off; check: odys doctor connector --context %s --executor-config %s)' % (
                      out['connector']['config'], out['connector']['mode'], out['context'], out['connector']['config']),
                  'Next: `odys local status`, `odys local run --all` (what can run here), `odys local down`.']
    elif cmd == 'rbac':
        lines.append('Executor RBAC on the local cluster: %s (executor %s, mode %s)' % (
            out['status'], 'enabled' if out['executor_enabled'] else 'off', out['mode']))
        lines += ['  policy      sha256 %s' % out['policy_sha256'], '  manifest    %s' % out['manifest'],
                  '  identity    %s' % out['service_account'], '  namespaces  %s' % ', '.join(out['namespaces'])]
        bad = [c for c in out['checks'] if c['result'] != c['expect']]
        lines += ['  FAIL        can-i %s: %s, expected %s' % (' '.join(c['argv'][2:]), c['result'], c['expect']) for c in bad]
        lines.append('  checks      %d of %d as expected (granted verbs allowed, others denied)' % (len(out['checks']) - len(bad), len(out['checks'])))
    elif cmd == 'prepare':
        lines.append('Preparation for `odys local run --execute`, store %s (%s)' % (
            out['store'], 'complete' if out['next'] is None else 'next: %s' % out['next']))
        for s in out['steps']:
            lines.append('  %-7s %-8s %-22s %s' % (s['state'], s['kind'], s['id'], s['detail']))
            if s['command']:
                lines.append('                                   do: %s' % s['command'])
        lines.append('  %s' % out['note'])
    elif cmd == 'f04-decide':
        lines += ['F04 decision of %s for %s (nothing adopted)' % (out['operator'], out['cluster']),
                  '  decision    %s' % out['decision'], '  dossier     %s (sha256 %s)' % (out['dossier'], out['dossier_sha256']),
                  '  draft       %s (content sha256 %s)' % (out['draft'], out['draft_content_sha256']),
                  '  review      %s' % out['review_needs'], 'Next: %s' % out['next']]
    elif cmd == 'f04-adopt':
        lines += ['F04 lift adopted for %s: %s' % (out['cluster'], out['lift']),
                  '  binds this cluster now' if not out['binds'] else '  does not bind now: %s' % '; '.join(out['binds'])]
    elif cmd == 'run' and out.get('runner'):
        lines.append('%s: %s through the Factory (%s), store %s%s' % (
            out['status'], 'bounded local execution' if out['authorize'] else 'plan only', out['runner'], out['store'],
            ' (%s)' % out['reason'] if out['reason'] else ''))
        for r in out['results']:
            lines.append('  %-7s %-11s %-22s cleanup %-10s exit %s  %s' % (r['scenario'], r['outcome'], r['result'] or '-', r['cleanup'] or '-',
                                                                         r['exit'], r['record'] or r['reason']))
        for s in out['not_launched']:
            lines.append('  %-7s NOT LAUNCHED' % s)
        for x in out['not_offered']:
            lines.append('  %-7s NOT OFFERED on the local profile: %s' % (x['scenario'], ', '.join(x['gates'])))
        lines += ['  %s' % out['note'], '  remediation: %s' % out['remediation']]
    elif cmd == 'run':
        lines.append('PLAN ONLY, NO EPISODE EXECUTED. BLOCKED: %s.' % out['reason'])
        for r in out['scenarios']:
            lines.append('  %-7s %-22s seed %-20s %s' % (r['scenario'], r['status'], r['seed_text'] or '-', ', '.join(r['blockers'])))
        lines.append(_fit_line(out['world_fit']))
        first = out['scenarios'][0]
        lines.append('  seeds: %s' % (first['seed_status'] if not out['plan'] else
                                     'allocated and recorded in %s, then released (campaign %s)' % (out['plan']['path'], out['plan']['campaign_identity'][:16])))
        lines.append('')
        for b, d in sorted(out['blockers'].items()):
            lines += ['%s: %s' % (b, d['summary']), '    where: %s' % d['where'], '    needs: %s' % d['needs']]
    else:
        lines.append('Local cluster %s: %s%s' % (out.get('cluster'), out.get('status'), ' (%s)' % out['reason'] if out.get('reason') else ''))
    return '\n'.join(lines)


def _fit_line(f):
    if f['fits']:
        return '  world fit   the smallest world (%s) fits in these caps after the cluster overhead' % f['world']
    return ('  world fit   the smallest world (%s) does not fit: short %s\n'
            '              a profile that fits: odys local up --cpus %d --memory-gib %d --max-pods %d --min-free-disk-gib %d') % (
        f['world'], ', '.join('%s %s' % (r['resource'], r['short']) for r in f['resources'] if r['short']),
        *(local_env.EXECUTION_LIMITS[k] for k in ('cpus', 'memory_gib', 'max_pods', 'min_free_disk_gib')))


def _cost_lines(c):
    u, e = c['observed_usage'], c['estimated_cost']
    lines = ['  observed    run time %s; CPU and memory use not observed' % (
        '%.2f h' % u['run_hours'] if u['run_hours'] is not None else 'none (cluster %s)' % u['cluster_state'])]
    if e is None:
        lines.append('  cost        no estimate: missing %s' % '; '.join(c['missing_inputs']))
    else:
        lines.append('  cost        ESTIMATE %.2f %s per hour at the caps, %s so far, %.2f %s for the session (%s)' % (
            e['per_hour_at_caps'], e['currency'], 'nothing' if e['so_far'] is None else '%.2f %s' % (e['so_far'], e['currency']),
            e['session_at_caps'], e['currency'], e['basis']))
    lines += ['  WARNING     %s' % w for w in c['warnings']]
    return lines


# the exit of `run --execute`, from what the Factory children did (local_env.execute)
EXECUTE_EXIT = {'COMPLETE': local_env.EXIT_OK, 'PLANNED': local_env.EXIT_OK, 'REFUSED': local_env.EXIT_REFUSED, 'FAILED': 3,
                'INCOMPLETE': 4,          # every offered episode succeeded; requested scenarios stay blocked (named, with gates)
                'INTERRUPTED': 130}


def main(argv=None):
    as_json = '--json' in (sys.argv[1:] if argv is None else argv)

    def refuse(reason, code, **more):
        if as_json:
            print(json.dumps(dict({'schema': local_env.SCHEMA + '.refusal', 'status': 'REFUSED', 'reason': reason, 'exit': code}, **more),
                             indent=1, sort_keys=True))
        else:
            print('odys local: %s' % reason, file=sys.stderr)
        return code

    try:
        a = parser().parse_args(argv)
    except _Usage as e:
        return refuse('usage: %s (see `odys help`)' % e, 64)
    if not a.cmd:
        return refuse('local needs one of: up, status, run, down, rbac, prepare, f04-decide, f04-adopt', 64)
    home = local_env.default_home()
    name = os.environ.get('ODYS_LOCAL_CLUSTER') or local_env.DEFAULT_NAME
    try:
        if a.cmd == 'up':
            if (a.topology == 'factory') != bool(a.runtime_image):
                return refuse('up: --topology factory goes with --runtime-image sha256:<ID> (the runtime image it will run), and only with it', 64)
            if a.runtime_image and not local_env.DIGEST_RE.match(a.runtime_image):
                return refuse('up: --runtime-image is an image ID, sha256:<64 hex> (got %r)' % a.runtime_image, 64)
            out = local_env.up(home, name, {'cpus': a.cpus, 'memory_gib': a.memory_gib, 'max_pods': a.max_pods,
                                            'min_free_disk_gib': a.min_free_disk_gib}, a.ttl_hours, not a.no_observability,
                               topology=local_env.TOPOLOGY_FACTORY if a.topology == 'factory' else local_env.TOPOLOGY_LOCAL,
                               runtime_image_digest=a.runtime_image)
            code = local_env.EXIT_OK if out['status'] == 'UP' else local_env.EXIT_REFUSED
        elif a.cmd == 'status':
            try:
                rates = cost_estimate.load_rates(a.cost_rates) if a.cost_rates else None
            except cost_estimate.CostRefused as e:
                return refuse(str(e), local_env.EXIT_REFUSED)
            out, code = local_env.status(home, name), local_env.EXIT_OK
            out['cost'] = cost_estimate.assess(out, rates, time.time())
        elif a.cmd == 'run' and a.execute:
            if bool(a.scenario) == bool(a.all) or a.seed is not None or a.reuse_seed or not a.store:
                return refuse('run --execute needs one scenario or --all, and --store DIR; it takes no seed (the Factory\'s planner reserves one)', 64)
            tools = None
            if a.kubectl or a.modcache:
                from v2 import factory_cli
                try:
                    tools = factory_cli.tool_paths(a.kubectl, a.modcache)
                except factory_cli.FactoryRefused as e:
                    return refuse(str(e), 64)
            out = local_env.execute(home, a.store, local_env.scenario_ids() if a.all else [a.scenario], name, authorize=True,
                                    provider_opt_in=a.provider_opt_in, tools=tools, suite=a.all)
            code = EXECUTE_EXIT[out['status']]
        elif a.cmd == 'run':
            if a.store or a.provider_opt_in or a.kubectl or a.modcache:
                return refuse('run: --store, --provider-opt-in, --kubectl and --modcache go with --execute', 64)
            if bool(a.scenario) == bool(a.all):
                return refuse('run needs one scenario or --all (scenarios: %s)' % ', '.join(local_env.scenario_ids()), 64)
            try:
                seed = None if a.seed is None else local_seeds.parse_seed(a.seed)
            except local_seeds.SeedRefused as e:
                return refuse(str(e), 64)
            out = local_env.run(home, local_env.scenario_ids() if a.all else [a.scenario], name, seed=seed, reuse_seed=a.reuse_seed)
            code = local_env.EXIT_BLOCKED          # run plans and stops: it never reports an execution (local_env.run)
        elif a.cmd == 'prepare':
            if not a.store:
                return refuse('prepare needs --store DIR (the operator store to prepare)', 64)
            if a.operator is not None and not local_env.OPT_IN_NAME.match(a.operator):
                return refuse('prepare: --operator needs an operator name', 64)
            out = local_env.prepare(home, a.store, name, operator=a.operator)
            code = local_env.EXIT_OK if out['next'] is None else local_env.EXIT_BLOCKED
        elif a.cmd == 'f04-decide':
            if not (a.store and a.operator and a.dossier):
                return refuse('f04-decide needs --store DIR, --operator NAME and --dossier FILE', 64)
            out = local_env.f04_decide(home, a.store, name, operator=a.operator, dossier=a.dossier, human=a.human)
            code = local_env.EXIT_OK
        elif a.cmd == 'f04-adopt':
            if not (a.store and a.draft and a.review):
                return refuse('f04-adopt needs --store DIR, --draft FILE and --review FILE', 64)
            out = local_env.f04_adopt(home, a.store, a.draft, a.review, name)
            code = local_env.EXIT_OK if not out['binds'] else local_env.EXIT_BLOCKED
        elif a.cmd == 'rbac':
            if not os.path.isfile(a.policy):
                return refuse('rbac: --policy %s is not a file (the ADOPTED remediation policy)' % a.policy, 64)
            if not re.fullmatch(r'[0-9a-f]{64}', a.policy_sha256):
                return refuse('rbac: --policy-sha256 must be the 64 lowercase hex digits of the policy\'s content_sha256', 64)
            out = local_env.rbac(home, a.policy, a.policy_sha256, name)
            code = local_env.EXIT_OK if out['status'] == 'VERIFIED' else local_env.EXIT_REFUSED
        else:
            out, code = local_env.down(home, name), local_env.EXIT_OK
    except local_env.LocalRefused as e:
        return refuse(str(e), e.code, **({'checks': e.checks} if hasattr(e, 'checks') else {}))
    except lab_env.LabRefused as e:
        return refuse(str(e), local_env.EXIT_REFUSED)
    print(json.dumps(out, indent=1, sort_keys=True, default=str) if a.json else _human(a.cmd, out))
    return code


if __name__ == '__main__':
    sys.exit(main())
