"""odys local: the LOCAL development environment, one ODYS-owned disposable kind cluster (stdlib).

    odys local up [--cpus N] [--memory-gib N] [--max-pods N] [--min-free-disk-gib N] [--ttl-hours N] [--no-observability] [--json]
    odys local status [--json]
    odys local run <SCENARIO> [--seed N [--reuse-seed]] [--json]
    odys local run --all [--json]
    odys local down [--json]

`up` is your request for one bounded cluster named odys-local, with its own kubeconfig under the local home
(ODYS_LOCAL_HOME, default ~/.local/state/odys/local). It asks no question and needs no approval record; it refuses
instead of asking. It never reads or changes ~/.kube/config, and it never touches a cluster it did not create.
ODYS_LOCAL_CLUSTER may name a second one: odys-local-<suffix>.

`run` plans the scenarios as far as this checkout can go. With a local cluster it gives each scenario a seed (its own
next one, or the one named with --seed), records the plan, and then stops: no scenario can be executed from this
checkout yet, so it lists the blockers, releases the seeds and exits 5 without starting anything
(ops/factory/v2/local_env.py, local_seeds.py; docs/LOCAL.md).

The mode is OBSERVE and automatic application remediation is off. No option changes that.

With --json exactly one JSON document goes to stdout, also for a refusal ({"status": "REFUSED", "reason": ...}).
Exit: 0 done | 2 refused | 3 a prerequisite is missing | 5 blocked: not available in this checkout | 64 usage.
"""
import argparse
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
from v2 import lab_env, local_env, local_seeds  # noqa: E402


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
    r = sub.add_parser('run', allow_abbrev=False)
    r.add_argument('scenario', nargs='?')
    r.add_argument('--all', action='store_true')
    r.add_argument('--seed')
    r.add_argument('--reuse-seed', action='store_true')
    for p in (u, r, sub.add_parser('status', allow_abbrev=False), sub.add_parser('down', allow_abbrev=False)):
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
        if out['stop_latch']:
            lines.append('  STOP        the latch exists: `up` and `run` refuse')
        for t in out['tools']:
            lines.append('  %-11s %s' % (t['tool'], t['found'] or 'MISSING: ' + t['remedy']))
        for s in out.get('seeds') or []:
            lines.append('  seeds       %-8s %s: %s consumed, %s reserved by a running command' % (
                s.get('family') or '?', s.get('regime') or s.get('status'), s.get('consumed'), len(s.get('reserved_live') or [])))
        for ch in (out.get('verify') or {}).get('checks') or []:
            lines.append('  %-4s %-14s %s' % (ch['status'], ch['id'], ch['detail']))
    elif cmd == 'up':
        lines += ['Local cluster %s: %s' % (out['cluster'], out['status'])]
        lines += ['  %-4s %-14s %s' % (ch['status'], ch['id'], ch['detail']) for ch in out['verify']['checks']]
        lines += ['  kubeconfig  %s  (kubectl --kubeconfig %s --context %s get nodes)' % (out['kubeconfig'], out['kubeconfig'], out['context']),
                  '  session     until %s' % out['session']['expires_at'],
                  '  limits      %(cpus)s CPUs, %(memory_gib)s GiB, %(max_pods)s pods' % out['limits'],
                  'Next: `odys local status`, `odys local run --all` (what can run here), `odys local down`.']
    elif cmd == 'run':
        lines.append('PLAN ONLY, NO EPISODE EXECUTED. BLOCKED: %s.' % out['reason'])
        for r in out['scenarios']:
            lines.append('  %-7s %-22s seed %-20s %s' % (r['scenario'], r['status'], r['seed_text'] or '-', ', '.join(r['blockers'])))
        first = out['scenarios'][0]
        lines.append('  seeds: %s' % (first['seed_status'] if not out['plan'] else
                                     'allocated and recorded in %s, then released (campaign %s)' % (out['plan']['path'], out['plan']['campaign_identity'][:16])))
        lines.append('')
        for b, d in sorted(out['blockers'].items()):
            lines += ['%s: %s' % (b, d['summary']), '    where: %s' % d['where'], '    needs: %s' % d['needs']]
    else:
        lines.append('Local cluster %s: %s%s' % (out.get('cluster'), out.get('status'), ' (%s)' % out['reason'] if out.get('reason') else ''))
    return '\n'.join(lines)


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
        return refuse('local needs one of: up, status, run, down', 64)
    home = local_env.default_home()
    name = os.environ.get('ODYS_LOCAL_CLUSTER') or local_env.DEFAULT_NAME
    try:
        if a.cmd == 'up':
            out = local_env.up(home, name, {'cpus': a.cpus, 'memory_gib': a.memory_gib, 'max_pods': a.max_pods,
                                            'min_free_disk_gib': a.min_free_disk_gib}, a.ttl_hours, not a.no_observability)
            code = local_env.EXIT_OK if out['status'] == 'UP' else local_env.EXIT_REFUSED
        elif a.cmd == 'status':
            out, code = local_env.status(home, name), local_env.EXIT_OK
        elif a.cmd == 'run':
            if bool(a.scenario) == bool(a.all):
                return refuse('run needs one scenario or --all (scenarios: %s)' % ', '.join(local_env.scenario_ids()), 64)
            try:
                seed = None if a.seed is None else local_seeds.parse_seed(a.seed)
            except local_seeds.SeedRefused as e:
                return refuse(str(e), 64)
            out = local_env.run(home, local_env.scenario_ids() if a.all else [a.scenario], name, seed=seed, reuse_seed=a.reuse_seed)
            code = local_env.EXIT_BLOCKED          # run plans and stops: it never reports an execution (local_env.run)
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
