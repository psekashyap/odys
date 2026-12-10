"""odys up / run / stop / down: the ODYS-owned kind clusters and the scenarios run on them (stdlib).

    odys up [--clusters N] [--cpus N] [--memory-gib N] [--max-pods N] [--min-free-disk-gib N] [--ttl-hours N]
            [--no-observability] [--no-preload] [--mode auto|observe] [--json]
    odys run <NAME>|--all [--profile small-sparse|small-dense|medium|large-sparse|large-dense] [--mode auto|observe]
            [--approve-high auto] [--world CAMPAIGN_ID:KEY] [--plan] [--cluster I | --clusters N] [--post-seal-root DIR] [--kubectl PATH]
            [--modcache DIR] [--json]
    odys run --resume CAMPAIGN [--cluster I | --clusters N] [--post-seal-root DIR] [--kubectl PATH] [--modcache DIR] [--json]
    odys scenarios [--json]
    odys cluster-status [--cluster I] [--json]
    odys stop [--cluster I] [--json]
    odys down [--cluster I] [--json]
    odys rbac --namespace arena-<world> [--postgres DEPLOYMENT] [--policy FILE] [--cluster I] [--json]
    odys report <EPISODE> --post-seal-root DIR [--post-seal DIR] [--template] [--json]

`up` creates (or adopts again, when this tool's ledger recorded it) N bounded, disposable kind clusters with the Factory's
pinned three-node topology, the runtime image of the build of this checkout (`odys setup`), the execution caps and the
provider images (Kafka, RabbitMQ, MinIO, PostgreSQL, Redis) loaded on every node. Cluster i is odys-local (i = 0) or
odys-local-<i+1>; it has its own home (kubeconfig, ledger, sessions, writer lock, STOP latch) under ODYS_LOCAL_HOME and
its own Prometheus port, 19092 + i. It never reads or changes ~/.kube/config and never touches a cluster it did not create.

`run` is the campaign runner (local_env.execute): each scenario is one Factory episode through the Factory's own runner, on
cluster I (default 0), or spread over the first N clusters (--clusters N: one episode per cluster at a time, each with its
own writer lock, store and Prometheus port). The Factory plans the world for --profile (default small-sparse) from the
discovered cluster capacity, admits it, runs it under the guard and verifies its cleanup. bad-deploy and errors-plus-bad-deploy
first get their bad-deploy image built, loaded and verified. --mode (auto: governance allows LOW actions and makes HIGH actions wait for
an approval; observe decides and records only) reaches the remediation side as $ODYS_REMEDIATION_MODE. The session's mode
(`odys up --mode auto|observe`, default auto) is the ceiling: without --mode the run takes it, --mode observe lowers it,
--mode auto on an observe session is refused (exit 2), also for a resumed auto campaign. `run`
governs decisions after the seal, so it executes no action. --approve-high auto, off by
default, is the only way HIGH actions are auto-approved: it is recorded in the campaign record and handed on by argument
(no policy field or environment variable turns it on). --plan stops each scenario at its verified plan (--plan-only is the
same). The campaign record is <store>/campaigns/<id>/CAMPAIGN.json; `--resume <id>` continues an interrupted campaign with
its own settings and skips the episodes that finished. After each valid episode (VALID_EPISODE, CLEAN), its post-seal
pipeline (evidence pack, models, Brain, governance, evaluator) writes into <post-seal root>/<id>: `odys ui` opens the latest.
The 14 scenarios have plain names (`odys scenarios`: pod-crash, service-errors, chained-errors-pod-crash, ...;
factory/scenario_names.py). `run` takes a name or its short code (F01, DC-1v2, ...), which stays the scenario's identity in
every record: the campaign record, the seed and the evidence carry the code, never the name. The three healthy controls
(kind control: healthy, healthy-harmless-deploy, healthy-traffic-surge; HC-1..HC-3) inject no fault and measure false
incidents and false actions; `run` takes them by name, `run --all` does not run them.

`stop` sets the STOP latch of cluster I (or of every recorded cluster): every check before an episode refuses, and a
running episode stops and cleans up; when the cluster's store exists its latch is set too (under the STOP/action lock), so no
remediation action starts after it. Remove the latch files to continue. `down` deletes the cluster(s) after verifying
that odys created them. `rbac` gives the remediation executor's service account its least-privilege permissions in one
world namespace of cluster I (local_env.world_rbac: the remediation policy file, default
factory/policy/remediation-policy.json, and the world's postgres deployment) and checks them. Rerun it after a
restart: the postgres pod name changes.

`report` regenerates the incident reports of one episode next to its post-seal output (<post-seal dir>/reports/<episode>):
the latest campaign under the post-seal root that holds the episode's Brain sequence, or --post-seal DIR. It reads only the
sealed Brain records and governance verdicts (apps/odys-reports), never evaluator output: the template report always, the
LLM text only when the provider (apps/odys-reports/reports-config.json; default auto: Claude when ANTHROPIC_API_KEY is
set, otherwise the template) answers and every sentence passes the strict grounding check (one failing sentence means the
template is shown, with the reason recorded); --template makes no LLM request. It touches no cluster and no store.

With --json exactly one JSON document goes to stdout, also for a refusal ({"status": "REFUSED", "reason": ...}).
Exit: 0 done | 2 refused | 3 a prerequisite is missing or an episode failed | 64 usage | 130 interrupted.
"""
import argparse
import json
import os
import re
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, REPO)
from factory import cost_estimate, lab_env, local_env, planner, scenario_names  # noqa: E402

REMOVED_FLAGS = ('--authorize', '--i-am-the-human-operator', '--i-state', '--provider-opt-in', '--execute', '--seed', '--reuse-seed',
                 '--topology', '--runtime-image')


class _Usage(Exception):
    pass


class _Parser(argparse.ArgumentParser):
    def error(self, message):
        raise _Usage(message)


def parser():
    ap = _Parser(prog='odys', description=__doc__.split('\n')[0], allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd')
    u = sub.add_parser('up', allow_abbrev=False)
    u.add_argument('--clusters', type=int, default=1)
    for k in ('cpus', 'memory-gib', 'max-pods', 'min-free-disk-gib'):
        u.add_argument('--' + k, type=int)
    u.add_argument('--ttl-hours', type=int, default=local_env.SESSION_TTL_H)
    u.add_argument('--no-observability', action='store_true')
    u.add_argument('--no-preload', action='store_true')
    u.add_argument('--mode', choices=local_env.REMEDIATION_MODES, default=local_env.REMEDIATION_MODE_AUTO)
    r = sub.add_parser('run', allow_abbrev=False)
    r.add_argument('scenario', nargs='?')
    r.add_argument('--all', action='store_true')
    r.add_argument('--profile', choices=sorted(planner.RUN_PROFILES))
    r.add_argument('--mode', choices=local_env.REMEDIATION_MODES)
    r.add_argument('--approve-high', choices=('auto',))
    r.add_argument('--world', metavar='CAMPAIGN_ID:KEY')
    r.add_argument('--plan', '--plan-only', dest='plan', action='store_true')
    r.add_argument('--resume', metavar='CAMPAIGN')
    r.add_argument('--clusters', type=int)
    r.add_argument('--post-seal-root')
    r.add_argument('--store')
    r.add_argument('--kubectl')
    r.add_argument('--modcache')
    rb = sub.add_parser('rbac', allow_abbrev=False)
    rb.add_argument('--namespace', required=True, help='the world namespace, arena-<world>')
    rb.add_argument('--postgres', help="the world's postgres deployment")
    rb.add_argument('--policy', help='the remediation policy file (default: ODYS_REMEDIATION_POLICY or the committed one)')
    st = sub.add_parser('cluster-status', allow_abbrev=False)
    st.add_argument('--cost-rates', help='operator unit rates (odys.cost-rates.v1) for an estimated cost; never a bill')
    sc = sub.add_parser('scenarios', allow_abbrev=False)
    rp = sub.add_parser('report', allow_abbrev=False)
    rp.add_argument('episode')
    rp.add_argument('--post-seal-root', required=True)
    rp.add_argument('--post-seal')
    rp.add_argument('--template', action='store_true')
    stop, down = sub.add_parser('stop', allow_abbrev=False), sub.add_parser('down', allow_abbrev=False)
    for p in (r, rb, st, stop, down):
        p.add_argument('--cluster', type=int)
    for p in (u, r, st, rb, sc, stop, down, rp):
        p.add_argument('--json', action='store_true')
    return ap


def _slots(base, index=None):
    slots = local_env.registered_slots(base)
    if index is None:
        return slots
    if not 0 <= index < len(slots):
        raise local_env.LocalRefused('--cluster %d: `odys up` recorded clusters 0 to %d' % (index, len(slots) - 1), 64)
    return [slots[index]]


def _human(cmd, out):
    lines = []
    if cmd == 'cluster-status':
        for o in out['clusters']:
            c = o['cluster']
            lines += ['Cluster %s (home %s, Prometheus port %d): %s' % (c['name'], o['home'], o['slot']['prom_port'], c['state']),
                      '  %s' % c['reason'], '  kubeconfig  %s' % o['kubeconfig']]
            s = o['session']
            lines.append('  session     %s' % ('none: `odys up` issues one' if not s else '%s until %s%s' % (
                'valid' if s['valid'] else 'NOT VALID', s['expires_at'], '' if s['valid'] else ' (%s)' % '; '.join(s['problems']))))
            if o['limits']:
                lines.append('  limits      %(cpus)s CPUs, %(memory_gib)s GiB, %(max_pods)s pods; free disk floor %(min_free_disk_gib)s GiB' % o['limits'])
            if o['stop_latch']:
                lines.append('  STOP        the latch exists: `up` and `run` refuse')
            lines += _cost_lines(o['cost'])
    elif cmd == 'up':
        for o in out['clusters']:
            lines += ['Cluster %s: %s  (Prometheus port %d)' % (o['cluster'], o['status'], o['slot']['prom_port'])]
            lines += ['  %-4s %-14s %s' % (ch['status'], ch['id'], ch['detail']) for ch in o['verify']['checks']]
            lines += ['  kubeconfig  %s  (kubectl --kubeconfig %s --context %s get nodes)' % (o['kubeconfig'], o['kubeconfig'], o['context']),
                      '  session     until %s' % o['session']['expires_at'],
                      '  limits      %(cpus)s CPUs, %(memory_gib)s GiB, %(max_pods)s pods' % o['limits'],
                      '  images      %d provider images loaded' % len(o.get('provider_images') or [])]
        lines.append('Next: `odys run <scenario>` or `odys run --all` (`odys scenarios`), `odys status`, `odys down`.')
    elif cmd == 'rbac':
        lines.append('Executor RBAC on %s, namespace %s: %s' % (out.get('cluster'), out.get('namespace'), out.get('status')))
        lines += ['  %-11s %s' % (k, out[k]) for k in ('policy', 'manifest', 'service_account', 'postgres') if out.get(k)]
        bad = [c for c in out.get('checks') or [] if c.get('result') != c.get('expect')]
        lines += ['  FAIL        can-i %s: %s, expected %s' % (' '.join(c['argv'][2:]), c['result'], c['expect']) for c in bad]
        n = len(out.get('checks') or [])
        lines.append('  checks      %d of %d as expected (granted verbs allowed, others denied)' % (n - len(bad), n))
    elif cmd == 'run':
        lines.append('%s: campaign %s%s, %s on %s through the Factory, profile %s, mode %s%s%s' % (
            out['status'], out['campaign_id'], ' (resumed)' if out['resumed'] else '',
            'plan only' if out['execution'] == 'PLAN_ONLY' else 'bounded episodes', ', '.join(out['clusters']), out['profile'],
            out['mode'], ', approve-high auto' if out['approve_high'] else '', ' (%s)' % out['reason'] if out['reason'] else ''))
        for r in out['results']:
            ps = r.get('post_seal') or {}
            lines.append('  %-27s %-11s %-22s cleanup %-10s exit %-4s %s%s' % (
                scenario_names.label(r['scenario']), r['outcome'], r['result'] or '-', r['cleanup'] or '-', r['exit'], r['record'] or r['reason'],
                '  post-seal %s%s' % (ps['status'], ': %s' % ps['reason'] if ps.get('reason') else '') if ps else ''))
        for s in out['not_launched']:
            lines.append('  %-27s NOT LAUNCHED' % scenario_names.label(s))
        lines.append('Record: %s' % out['campaign'])
        if out.get('post_seal_dir') and any(r.get('post_seal') for r in out['results']):
            lines.append('Post-seal output: %s  (odys ui)' % out['post_seal_dir'])
        sci = out.get('episode_science') or {}
        if 'episodes' in sci:
            lines.append('Episode science (Q1/Q2): %s, %d episodes, Q1 %s, Q2 %s  %s' % (
                sci['status'], sci['episodes'], *(', '.join('%s %d' % kv for kv in sci[q].items()) or '-' for q in ('q1', 'q2')),
                sci['path']))
        elif sci:
            lines.append('Episode science (Q1/Q2): %s%s' % (sci['status'], '  (%s)' % sci['reason'] if sci.get('reason') else ''))
        ma = out.get('model_agreement') or {}
        if 'streams' in ma:
            lines.append('Model agreement: %s  (%s episodes)  %s' % (_agreement(ma['streams']), ma.get('episodes'), ma.get('path')))
        elif ma:
            lines.append('Model agreement: %s%s' % (ma['status'], '  (%s)' % ma['reason'] if ma.get('reason') else ''))
        if out['not_launched'] or out['status'] in ('INTERRUPTED', 'POST_SEAL_FAILED'):
            lines.append('Continue: odys run --resume %s' % out['campaign_id'])
    elif cmd == 'scenarios':
        lines.append('%-28s %-7s %-9s %s' % ('NAME', 'ALIAS', 'KIND', 'WHAT IT INJECTS'))
        lines += ['%-28s %-7s %-9s %s' % (e['name'], e['alias'], e['kind'], e['injects']) for e in out['scenario_details']]
        lines.append('`odys run <NAME>` (the alias is accepted too), or `odys run --all` for the 14 scenarios in this order '
                     '(the 3 healthy controls, kind control, run by name only: they measure false incidents and false actions).')
        lines.append('profiles: %s (default %s)' % (', '.join(sorted(planner.RUN_PROFILES)), planner.DEFAULT_RUN_PROFILE))
    elif cmd == 'stop':
        lines += ['STOP set: %s' % p for p in out['latches']]
        lines.append('Every check before an episode now refuses; a running episode stops and cleans up. Remove the file(s) to continue.')
    else:
        for o in out['clusters']:
            lines.append('Cluster %s: %s%s' % (o.get('cluster'), o.get('status'), ' (%s)' % o['reason'] if o.get('reason') else ''))
    return '\n'.join(lines)


def _agreement(streams):
    """'M1 x/y (r%) detection a/f (d%) false alarm b/h (f%), ...': per model stream over the campaign, the windows that agreed
    with the truth over those judged, then apart the detection rate (alarms / fault windows) and the false-alarm rate (alarms /
    healthy windows); an abstaining stream names its NOT_SCOREABLE reasons (model_detection.stream_summary, from what
    local_env recorded)."""
    def one(m, s):
        if s.get('agreement_rate') is None:
            why = ', '.join('%s %d' % kv for kv in sorted((s.get('not_scoreable_reasons') or {}).items()))
            return '%s 0/0 (%s%s)' % (m, 'abstained' if s.get('abstained') else 'no windows', (': ' + why) if why else '')
        text = '%s %d/%d (%.1f%%)' % (m, s['agree'], s['judged'], 100.0 * s['agreement_rate'])
        if s.get('detection_rate') is not None:
            text += ' detection %d/%d (%.1f%%)' % (s['fault_alarms'], s['fault_windows_judged'], 100.0 * s['detection_rate'])
        if s.get('false_alarm_rate') is not None:
            text += ' false alarm %d/%d (%.1f%%)' % (s['false_alarms'], s['healthy_windows_judged'], 100.0 * s['false_alarm_rate'])
        return text
    return ', '.join(one(m, s) for m, s in sorted(streams.items())) or 'no stream scored'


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


# the exit of `run`, from what the Factory children did (local_env.execute)
EXECUTE_EXIT = {'COMPLETE': local_env.EXIT_OK, 'PLANNED': local_env.EXIT_OK, 'REFUSED': local_env.EXIT_REFUSED, 'FAILED': 3,
                'INVALID': 3, 'INCONCLUSIVE': 3, 'POST_SEAL_FAILED': 4, 'INTERRUPTED': 130}


def set_stop(slots):
    """Create the STOP latch of every given cluster home and, when that cluster's store exists, the store's latch too, which is
    the one the remediation executor reads; the store latch is set under the store's STOP/action lock (store.set_stop), so an
    action past its last STOP check finishes before the latch exists. An existing latch is left as it is; a store that does not
    exist is not created. Returns the paths."""
    from factory import store as store_mod
    out = []
    note = 'STOP set by `odys stop` at %s' % time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    for sl in slots:
        p = local_env.home_paths(sl['home'])['stop']
        os.makedirs(os.path.dirname(p), mode=0o700, exist_ok=True)
        if not os.path.lexists(p):
            with open(p, 'w') as f:
                f.write(note + '\n')
        out.append(p)
        st = sl.get('store')
        if st and os.path.isfile(store_mod.paths(st)['marker']):
            out.append(store_mod.set_stop(st, note)[0])
    return out


REPORTS = os.path.join(REPO, 'apps', 'odys-reports')
EPISODE_ID = r'[A-Za-z0-9][A-Za-z0-9._-]{0,127}'


def episode_post_seal(root, episode):
    """The latest campaign's post-seal directory under root that holds the episode's Brain sequence (ids sort by time), or None."""
    try:
        names = sorted(n for n in os.listdir(root) if n.startswith('campaign-'))
    except OSError:
        return None
    found = [os.path.join(root, n) for n in names if os.path.isfile(os.path.join(root, n, 'run', episode, 'brain', 'sequence.json'))]
    return found[-1] if found else None


def report(a, refuse):
    """odys report <EPISODE>: the incident reports of one episode (apps/odys-reports/incident_report.run_step)."""
    if not re.fullmatch(EPISODE_ID, a.episode) or a.episode in ('.', '..'):
        return refuse('report: %r is not an episode id' % a.episode, 64)
    ps = os.path.abspath(a.post_seal) if a.post_seal else episode_post_seal(os.path.abspath(a.post_seal_root), a.episode)
    if ps is None or not os.path.isfile(os.path.join(ps, 'run', a.episode, 'brain', 'sequence.json')):
        return refuse('report: no post-seal output of %s under %s (odys run writes it; or --post-seal DIR)' % (
            a.episode, a.post_seal or a.post_seal_root), local_env.EXIT_REFUSED)
    sys.path.insert(0, REPORTS)
    import incident_report
    rc, step, reason = incident_report.run_step(ps, a.episode, template_only=a.template)
    if step is None:
        return refuse('report: %s' % reason, local_env.EXIT_REFUSED if rc == 2 else 3)
    step = dict(step, post_seal=ps)
    print(json.dumps(step, indent=1, sort_keys=True) if a.json else incident_report.summary(step, ps))
    return local_env.EXIT_OK if rc == 0 else 3


def main(argv=None):
    argv = sys.argv[1:] if argv is None else list(argv)
    as_json = '--json' in argv

    def refuse(reason, code, **more):
        if as_json:
            print(json.dumps(dict({'schema': local_env.SCHEMA + '.refusal', 'status': 'REFUSED', 'reason': reason, 'exit': code}, **more),
                             indent=1, sort_keys=True))
        else:
            print('odys: %s' % reason, file=sys.stderr)
        return code

    removed = [a for a in argv if a.split('=', 1)[0] in REMOVED_FLAGS]
    if removed:
        return refuse('usage: %s was removed: a scenario runs on `odys run` alone, with no approval, operator statement, '
                      'opt-in or seed option (see `odys help`)' % removed[0].split('=', 1)[0], 64)
    try:
        a = parser().parse_args(argv)
    except _Usage as e:
        return refuse('usage: %s (see `odys help`)' % e, 64)
    if not a.cmd:
        return refuse('one of: up, run, scenarios, cluster-status, stop, down, rbac, report', 64)
    if a.cmd == 'report':
        return report(a, refuse)
    base = local_env.default_home()
    try:
        if a.cmd == 'up':
            limits = {'cpus': a.cpus, 'memory_gib': a.memory_gib, 'max_pods': a.max_pods, 'min_free_disk_gib': a.min_free_disk_gib}
            limits = dict(local_env.EXECUTION_LIMITS, **{k: v for k, v in limits.items() if v is not None})
            log = (lambda m: None) if a.json else (lambda m: print(m, file=sys.stderr))
            out = local_env.up_clusters(base, a.clusters, limits=limits, ttl_h=a.ttl_hours, observability=not a.no_observability,
                                        preload=not a.no_preload, log=log, mode=a.mode)
            code = local_env.EXIT_OK if out['status'] == 'UP' else local_env.EXIT_REFUSED
        elif a.cmd == 'scenarios':
            details = [scenario_names.entry(c) for c in local_env.runnable_ids()]
            out = {'scenarios': [e['name'] for e in details], 'scenario_details': details, 'profiles': sorted(planner.RUN_PROFILES)}
            code = local_env.EXIT_OK
        elif a.cmd == 'cluster-status':
            try:
                rates = cost_estimate.load_rates(a.cost_rates) if a.cost_rates else None
            except cost_estimate.CostRefused as e:
                return refuse(str(e), local_env.EXIT_REFUSED)
            rows = []
            for sl in _slots(base, a.cluster):
                o = local_env.status(sl['home'], sl['name'])
                o['cost'] = cost_estimate.assess(o, rates, time.time())
                rows.append(dict(o, slot=sl))
            out, code = {'clusters': rows}, local_env.EXIT_OK
        elif a.cmd == 'run':
            if a.resume:
                given = [o for o, v in (('a scenario', a.scenario), ('--all', a.all), ('--profile', a.profile), ('--mode', a.mode),
                                        ('--approve-high', a.approve_high), ('--plan', a.plan), ('--world', a.world)) if v]
                if given:
                    return refuse('run --resume continues the campaign with its own scenarios and settings: %s is not taken with it'
                                  % given[0], 64)
            elif a.world and a.all:
                return refuse('run --world pins the world of one scenario, not --all', 64)
            elif bool(a.scenario) == bool(a.all):
                return refuse('run needs one scenario or --all (scenarios: %s), or --resume CAMPAIGN' % ', '.join(scenario_names.NAMES), 64)
            scenario = None
            if a.scenario:
                # a plain name or its code; the code is what the Factory, the seed and every record carry
                scenario = scenario_names.resolve(a.scenario)
                if scenario is None or scenario not in local_env.runnable_ids():
                    return refuse('run: unknown scenario %r (one of: %s; each also by its code, see `odys scenarios`)' % (
                        a.scenario, ', '.join(scenario_names.NAMES)), 64)
            if not a.store:
                return refuse('run needs --store DIR (the odys entry point passes the store in use)', 64)
            if a.clusters is not None and a.cluster is not None:
                return refuse('run takes --cluster I (one cluster) or --clusters N (the first N), not both', 64)
            tools = None
            if a.kubectl or a.modcache:
                from factory import factory_cli
                try:
                    tools = factory_cli.tool_paths(a.kubectl, a.modcache)
                except factory_cli.FactoryRefused as e:
                    return refuse(str(e), 64)
            if a.clusters is not None:
                slots = _slots(base)
                if not 1 <= a.clusters <= len(slots):
                    raise local_env.LocalRefused('--clusters %d: `odys up` recorded %d cluster(s) (odys up --clusters N)' % (
                        a.clusters, len(slots)), 64)
                slots = slots[:a.clusters]
            else:
                slots = _slots(base, a.cluster or 0)
            sl = slots[0]
            # the session's mode is the ceiling (INTERFACES §2): no --mode follows it, observe lowers it, auto on an observe
            # session is refused; a resumed campaign keeps its own mode, under the same rule
            asked = a.mode
            if a.resume:
                try:
                    asked = local_env.load_campaign(os.path.abspath(a.store), a.resume).get('mode')
                except (local_env.LocalRefused, OSError, ValueError, AttributeError):
                    asked = None             # execute refuses an unreadable campaign on its own
            mode, why = local_env.session_run_mode(slots, asked)
            if why:
                return refuse(why, local_env.EXIT_REFUSED)
            out = local_env.execute(sl['home'], a.store, None if a.resume else local_env.scenario_ids() if a.all else [scenario],
                                    sl['name'], plan_only=a.plan, profile=a.profile or (None if a.resume else planner.DEFAULT_RUN_PROFILE),
                                    mode=mode, approve_high=a.approve_high,
                                    prom_port=sl['prom_port'], tools=tools, clusters=slots if len(slots) > 1 else None,
                                    resume=a.resume, post_seal_root=a.post_seal_root, world=a.world)
            code = EXECUTE_EXIT.get(out['status'], 3)
        elif a.cmd == 'rbac':
            if not re.fullmatch(r'arena-[a-z0-9]([a-z0-9-]{0,55}[a-z0-9])?', a.namespace):
                return refuse('rbac: --namespace %s is not a world namespace (arena-<world>)' % a.namespace, 64)
            if a.policy is not None and not os.path.isfile(a.policy):
                return refuse('rbac: --policy %s is not a file (the remediation policy)' % a.policy, 64)
            sl = _slots(base, a.cluster or 0)[0]
            out = local_env.world_rbac(sl['home'], a.namespace, sl['name'], postgres=a.postgres, policy_path=a.policy)
            code = local_env.EXIT_OK if out['status'] == 'VERIFIED' else local_env.EXIT_REFUSED
        elif a.cmd == 'stop':
            # each cluster's store is the one its connector config names (local_env.connector_init factory_store): the latch
            # the remediation Engine reads before any action
            store = local_env.factory_store_base()
            slots = [dict(sl, store=local_env.cluster_store(store, sl['name'])) for sl in _slots(base, a.cluster)]
            out, code = {'schema': local_env.SCHEMA + '.stop', 'latches': set_stop(slots)}, local_env.EXIT_OK
        else:
            rows = [dict(local_env.down(sl['home'], sl['name']), slot=sl) for sl in reversed(_slots(base, a.cluster))]
            out, code = {'clusters': rows}, local_env.EXIT_OK
    except local_env.LocalRefused as e:
        return refuse(str(e), e.code, **({'checks': e.checks} if hasattr(e, 'checks') else {}))
    except lab_env.LabRefused as e:
        return refuse(str(e), local_env.EXIT_REFUSED)
    print(json.dumps(out, indent=1, sort_keys=True, default=str) if a.json else _human(a.cmd, out))
    return code


if __name__ == '__main__':
    sys.exit(main())
