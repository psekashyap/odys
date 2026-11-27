"""Derive the World Profile resource envelopes from evidence (read-only; no cluster, no Prometheus, no disk-wide scan).

  nice python3 -I -B ops/factory/v2/tools/derive_envelopes.py [--lr-roots DIR] [--x32 PER-WORLD.jsonl] [--write-profiles DIR]

Inputs (bounded reads of named files only):
  A. V1 live episodes: <lr-roots>/<case>/evaluator-private/P00000N/dq-sidecars/factory-v4-resource/<ep>.json - the raw
     kubelet /metrics/resource evidence of arena/internal/resourceusage (Evidence: rounds of per-container
     container_cpu_usage_seconds_total / container_memory_working_set_bytes readings, plus the namespace pod snapshot with
     declared requests/limits) - joined with <case>/episodes/P00000N/config/LAUNCH.json (regime, stage command, episode id)
     and <case>/episodes/P00000N/run/dataset/<ep>.json (phase times, faults[].applied_at / cleared_at).
  B. X32 offline materializer measurement: proposals/X32-CROSS-WORLD/measure/PER-WORLD.jsonl - per generated world, the frozen
     C12 materializer's requested cpu_milli / memory_mib / pods (materialize.go requested totals; reproduces the sealed
     MEDIUM-SWEEP judgments 384/384), for small_sparse, small_dense, medium_mixed and large_dense.

Per V1 episode, ALL containers of the episode namespace are summed (world + traffic generator + trace sink + otel collector;
the endpoint never reports pause/sandbox containers) on a 5 s grid over the sampler window:
  cpu(t)  = sum of each container's counter rate over the reading interval covering t (reset intervals are skipped)
  mem(t)  = sum of each container's latest working-set reading at or before t, if not older than 40 s (2 x SourceStep)
  pods(t) = distinct pods with such a live reading
  peak = max over the window. Requests = sum over the pod snapshot.
Fault amplification (E2 episodes): peak over [applied_at, sampler end] / peak over [sampler start + 20 s, applied_at), per
dimension. E1 control: the same split at 234 s (the median E2 pre-fault offset) measures the fault-free drift; it is reported,
not subtracted (the amplification is therefore conservative).

Envelope (per world, concurrency 1):
  cpu_cores    = max(p95 requests [X32], p95 requests [V1 live], p95 peak usage [V1 live])
  memory_bytes = the same for memory
  pods         = max observed pods (X32 and V1 live)
  usage_*      = p95 of the per-episode namespace peak (only where live usage exists)
  fault_amplification_by_dimension = p95 of the per-episode ratios (only where E2 episodes exist), >= 1.0;
  fault_amplification_by_family    = the same per family when n >= MIN_FAMILY_N, else the family is absent (pooled is used)
  fault_amplification (scalar)     = max over cpu/memory of the pooled p95; ESTIMATE 1.5 is kept where nothing was measured.
Percentile: linear interpolation between order statistics (the numpy 'linear' default). Values are rounded up (ceil).
"""
import argparse
import collections
import datetime
import glob
import hashlib
import json
import math
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
PROFILES = os.path.join(os.path.dirname(HERE), 'profiles')
LR_ROOTS = os.path.expanduser('~/day9-live-roots/LOCAL-RESEARCH-V1')
X32 = os.path.expanduser('~/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/proposals/X32-CROSS-WORLD/measure/PER-WORLD.jsonl')
CPU, MEM = 'container_cpu_usage_seconds_total', 'container_memory_working_set_bytes'
STEP, MAX_AGE, WARMUP, CONTROL_SPLIT = 5.0, 40.0, 20.0, 234.0
MIN_FAMILY_N = 5
MIB = 1 << 20
ESTIMATE_AMPLIFICATION = 1.5
ACT2FAM = {'F-POD-CRASH': 'F01', 'F-SERVICE-LATENCY': 'F02', 'F-ERROR-RATE': 'F03', 'F-PG-LOCK-CONTENTION': 'F04',
           'F-REDIS-LATENCY': 'F05', 'F-BAD-DEPLOY': 'F06', 'F-KAFKA-CONSUMER-SLOWDOWN': 'F07',
           'F-RABBIT-CONSUMER-SLOWDOWN': 'F08', 'F-MINIO-LATENCY': 'F09'}
REGIME_PROFILE = {'small_sparse': 'small-sparse', 'small_dense': 'small-dense', 'medium_mixed': 'medium-mixed',
                  'large_dense': 'large-dense'}


def ts(s):
    s = s.rstrip('Z')
    base, _, frac = s.partition('.')
    t = datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    return t + (float('0.' + frac) if frac else 0.0)


def pct(v, p):
    v = sorted(v)
    k = (len(v) - 1) * p
    f, c = math.floor(k), math.ceil(k)
    return v[f] + (v[c] - v[f]) * (k - f)


def ceil_to(x, nd):
    m = 10 ** nd
    return math.ceil(x * m - 1e-9) / m


def stats(v, nd=4):
    r = (lambda x: int(round(x))) if nd == 0 else (lambda x: round(x, nd))
    return {'n': len(v), 'min': r(min(v)), 'median': r(pct(v, .5)), 'p95': r(pct(v, .95)), 'max': r(max(v))}


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def episode_footprint(raw):
    sr = {CPU: {}, MEM: {}}
    failed = 0
    for rd in raw['rounds']:
        for fe in rd['fetches']:
            if fe.get('error'):
                failed += 1
                continue
            for s in fe.get('samples') or []:
                if s['namespace'] == raw['namespace'] and s['metric'] in sr:
                    sr[s['metric']].setdefault((s['pod'], s['container']), {})[ts(s['at'])] = s['value']
    t0, t1 = ts(raw['started']), ts(raw['finished'])
    grid = []
    t = t0 + WARMUP
    while t <= t1:
        grid.append(t)
        t += STEP
    cpu, mem, pods, resets = [0.0] * len(grid), [0.0] * len(grid), [set() for _ in grid], 0
    for pts in sr[CPU].values():
        xs = sorted(pts.items())
        for (ta, va), (tb, vb) in zip(xs, xs[1:]):
            if vb < va:
                resets += 1
                continue
            rate = (vb - va) / (tb - ta)
            for i, g in enumerate(grid):
                if ta < g <= tb:
                    cpu[i] += rate
    for key, pts in sr[MEM].items():
        xs, j = sorted(pts.items()), 0
        for i, g in enumerate(grid):
            while j + 1 < len(xs) and xs[j + 1][0] <= g:
                j += 1
            if xs[j][0] <= g and g - xs[j][0] <= MAX_AGE:
                mem[i] += xs[j][1]
                pods[i].add(key[0])
    npods = [len(p) for p in pods]

    def peak(series, a, b):
        v = [x for g, x in zip(grid, series) if a <= g <= b]
        return max(v) if v else None

    return {'t0': t0, 't1': t1, 'failed_fetches': failed, 'counter_resets': resets, 'peak': peak,
            'series': {'cpu': cpu, 'memory': mem, 'pods': npods},
            'requests': {'cpu': sum((c['cpu_request_milli'] or 0) for p in raw['pods'] for c in p['containers']) / 1000.0,
                         'memory': sum((c['memory_request_bytes'] or 0) for p in raw['pods'] for c in p['containers']),
                         'pods': len(raw['pods'])}}


def v1_episodes(lr_roots):
    out, inputs = [], []
    for f in sorted(glob.glob(os.path.join(lr_roots, '*', 'evaluator-private', 'P*', 'dq-sidecars', 'factory-v4-resource', '*.json'))):
        parts = f.split(os.sep)
        case, stage, ep = parts[-6], parts[-4], os.path.basename(f)[:-5]
        epdir = os.path.join(lr_roots, case, 'episodes', stage)
        launch = json.load(open(os.path.join(epdir, 'config', 'LAUNCH.json')))
        if launch.get('episode_id') != ep:
            raise SystemExit('%s: LAUNCH episode_id %s != %s' % (f, launch.get('episode_id'), ep))
        ds = os.path.join(epdir, 'run', 'dataset', ep + '.json')
        phases = json.load(open(ds))['phases'] if os.path.exists(ds) else {}
        raw = json.load(open(f))
        if raw.get('nodes_error') or raw.get('pods_error') or raw.get('truncated') or not raw.get('rounds'):
            continue
        fp = episode_footprint(raw)
        rec = {'case': case, 'stage': stage, 'episode_id': ep, 'regime': (launch.get('expected_world') or {}).get('regime'),
               'stage_kind': launch['command'][1], 'failed_fetches': fp['failed_fetches'], 'counter_resets': fp['counter_resets'],
               'requests': fp['requests'],
               'peak': {k: fp['peak'](s, fp['t0'], fp['t1']) for k, s in fp['series'].items()}}
        faults = phases.get('faults') or []
        split = ts(faults[0]['applied_at']) if faults else fp['t0'] + CONTROL_SPLIT
        pre = {k: fp['peak'](s, fp['t0'] + WARMUP, split) for k, s in fp['series'].items()}
        post = {k: fp['peak'](s, split, fp['t1']) for k, s in fp['series'].items()}
        if all(pre.values()) and all(v is not None for v in post.values()):
            rec['fault_id' if faults else 'control'] = faults[0]['fault_id'] if faults else 'E1'
            rec['ratio'] = {k: post[k] / pre[k] for k in pre}
        out.append(rec)
        inputs.append((os.path.relpath(f, lr_roots), sha256_file(f)))
    digest = hashlib.sha256(''.join('%s %s\n' % x for x in inputs).encode()).hexdigest()
    return out, digest


def x32_requests(path):
    worlds = collections.defaultdict(dict)
    for line in open(path):
        r = json.loads(line)
        if r.get('requested_cpu_milli') is not None:  # FAIL_CLOSED worlds have no materialized requests
            worlds[r['regime']][(r['release'], r['seed'])] = (r['requested_cpu_milli'] / 1000.0,
                                                               r['requested_memory_mib'] * MIB, r['requested_pods'])
    return {reg: {'cpu': [x[0] for x in w.values()], 'memory': [x[1] for x in w.values()], 'pods': [x[2] for x in w.values()]}
            for reg, w in worlds.items()}


def derive(lr_roots, x32_path):
    eps, v1_digest = v1_episodes(lr_roots)
    req = x32_requests(x32_path)
    x32_sha = sha256_file(x32_path)
    result = {}
    for regime, pid in REGIME_PROFILE.items():
        live = [e for e in eps if e['regime'] == regime]
        x = req.get(regime)
        if not x:
            result[pid] = None  # NO_EVIDENCE: keep the profile's ESTIMATE
            continue
        ev = {'status': 'MEASURED' if live else 'PARTIAL (requests MEASURED_OFFLINE; usage and fault amplification NO_EVIDENCE)',
              'percentile': 'p95',
              'percentile_method': 'linear interpolation between order statistics (numpy linear); pods use the max; rounded up',
              'derived_by': 'ops/factory/v2/tools/derive_envelopes.py',
              'requests': {'status': 'MEASURED_OFFLINE', 'unit': 'distinct generated worlds (release x seed)',
                           'n': len(x['cpu']), 'source': x32_path, 'sha256': x32_sha,
                           'method': 'frozen C12 materializer requested totals per world (materialize.go requested cpu_milli/'
                                     'memory_mib/pods, in-namespace traffic/trace-sink/otel included); X32 measure, '
                                     'REPORT.r2.md Q4 (reproduces MEDIUM-SWEEP-V1 judgments 384/384)',
                           'cpu_cores': stats(x['cpu']), 'memory_bytes': stats(x['memory'], 0), 'pods': stats(x['pods'], 0)}}
        cpu = [pct(x['cpu'], .95)]
        mem = [pct(x['memory'], .95)]
        pods = [max(x['pods'])]
        env = {}
        if live:
            u = {k: [e['peak'][k] for e in live] for k in ('cpu', 'memory', 'pods')}
            r = {k: [e['requests'][k] for e in live] for k in ('cpu', 'memory', 'pods')}
            ev['usage'] = {'status': 'MEASURED_LIVE', 'unit': 'V1 live episodes (E1 + E2), whole episode namespace',
                           'n': len(live), 'cases': len({e['case'] for e in live}),
                           'stages': dict(collections.Counter(e['stage_kind'] for e in live)),
                           'failed_fetches': sum(e['failed_fetches'] for e in live),
                           'counter_resets': sum(e['counter_resets'] for e in live),
                           'source': os.path.join(lr_roots, '*/evaluator-private/P00000*/dq-sidecars/factory-v4-resource/*.json'),
                           'inputs_sha256': v1_digest,
                           'method': 'kubelet /metrics/resource (arena/internal/resourceusage Evidence); per episode the 5 s-grid '
                                     'namespace peak of summed counter rate (cpu), summed working set (memory) and live pods',
                           'peak_cpu_cores': stats(u['cpu']), 'peak_memory_bytes': stats(u['memory'], 0),
                           'live_pods': stats(u['pods'], 0)}
            ev['requests_live'] = {'status': 'MEASURED_LIVE', 'n': len(live), 'unit': 'V1 live episode pod snapshots',
                                   'cpu_cores': stats(r['cpu']), 'memory_bytes': stats(r['memory'], 0), 'pods': stats(r['pods'], 0)}
            cpu += [pct(r['cpu'], .95), pct(u['cpu'], .95)]
            mem += [pct(r['memory'], .95), pct(u['memory'], .95)]
            pods += [max(r['pods']), max(u['pods'])]
            env['usage_cpu_cores'] = ceil_to(pct(u['cpu'], .95), 4)
            env['usage_memory_bytes'] = int(math.ceil(pct(u['memory'], .95) / MIB) * MIB)
        else:
            ev['usage'] = {'status': 'NO_EVIDENCE', 'reason': 'no live %s world has been run: no kubelet resource evidence exists '
                           '(X32 MEDIUM-REQUIREMENTS R3: the small-world working-set/request ratio is unvalidated here)' % regime}
        env['cpu_cores'] = ceil_to(max(cpu), 4)
        env['memory_bytes'] = int(math.ceil(max(mem) / MIB) * MIB)
        env['pods'] = int(max(pods))
        fault = [e for e in live if e.get('fault_id')]
        if fault:
            by_dim = {k: [e['ratio'][k] for e in fault] for k in ('cpu', 'memory', 'pods')}
            ctl = [e for e in live if e.get('control')]
            fam = collections.defaultdict(list)
            for e in fault:
                fam[ACT2FAM[e['fault_id']]].append(e)
            ev['fault_amplification'] = {
                'status': 'MEASURED_LIVE', 'n': len(fault), 'min_family_n': MIN_FAMILY_N,
                'method': 'per E2 episode: namespace peak over [applied_at, sampler end] / peak over [start+20 s, applied_at); '
                          'p95 across episodes; E1 control (same split at %d s, no fault) is reported, not subtracted' % CONTROL_SPLIT,
                'pooled': {k: stats(v) for k, v in by_dim.items()},
                'e1_control_drift': {k: stats([e['ratio'][k] for e in ctl]) for k in ('cpu', 'memory', 'pods')},
                'by_family': {f: {'n': len(v), 'actuators': sorted({e['fault_id'] for e in v}),
                                  **{k: stats([e['ratio'][k] for e in v]) for k in ('cpu', 'memory', 'pods')}}
                              for f, v in sorted(fam.items())}}
            env['fault_amplification_by_dimension'] = {k: max(1.0, ceil_to(pct(v, .95), 4)) for k, v in by_dim.items()}
            env['fault_amplification_by_family'] = {
                f: {k: max(1.0, ceil_to(pct([e['ratio'][k] for e in v], .95), 4)) for k in ('cpu', 'memory', 'pods')}
                for f, v in sorted(fam.items()) if len(v) >= MIN_FAMILY_N}
            env['fault_amplification'] = max(env['fault_amplification_by_dimension']['cpu'],
                                             env['fault_amplification_by_dimension']['memory'])
            amp_src = 'fault_amplification MEASURED_LIVE (p95 of %d E2 fault/pre-fault peak ratios)' % len(fault)
        else:
            ev['fault_amplification'] = {'status': 'NO_EVIDENCE', 'value': ESTIMATE_AMPLIFICATION,
                                         'reason': 'no live %s fault episode; the scalar %.1f is an ESTIMATE kept from profile v1 '
                                                   '(it exceeds the small_sparse measured pooled p95)' % (regime, ESTIMATE_AMPLIFICATION)}
            env['fault_amplification'] = ESTIMATE_AMPLIFICATION
            amp_src = 'fault_amplification %.1f ESTIMATE (NO_EVIDENCE for %s)' % (ESTIMATE_AMPLIFICATION, regime)
        env['safety_margin'] = 0.25
        if live:
            env['envelope_source'] = ('MEASURED: cpu/memory = max(p95 requests of %d X32 materialized worlds, p95 requests and p95 '
                                      'namespace peak usage of %d V1 live episodes / %d cases); pods = max observed; %s. See '
                                      'envelope_evidence.' % (len(x['cpu']), len(live), ev['usage']['cases'], amp_src))
        else:
            env['envelope_source'] = ('MEASURED_OFFLINE requests only: cpu/memory = p95 of %d X32 materialized worlds, pods = max; '
                                      'usage NO_EVIDENCE (no live %s world); %s. See envelope_evidence.'
                                      % (len(x['cpu']), regime, amp_src))
        ev['sources'] = sorted({x32_path, os.path.join(os.path.dirname(x32_path), 'REPORT.r2.md')}
                               | ({ev['usage']['source'],
                                   os.path.join(lr_roots, '*/episodes/P00000*/{config/LAUNCH.json,run/dataset/<ep>.json}')}
                                  if live else set()))
        ev['sample_count'] = {'requests_worlds_x32': len(x['cpu']), 'usage_episodes_v1': len(live),
                              'usage_cases_v1': len({e['case'] for e in live}), 'fault_episodes_v1': len(fault)}
        result[pid] = {'resource_envelope': env, 'envelope_evidence': ev}
    return result


def write_profiles(result, directory):
    for pid, d in result.items():
        path = os.path.join(directory, pid + '.json')
        p = json.load(open(path))
        if d is None:
            if not p['resource_envelope']['envelope_source'].startswith('ESTIMATE (NO_EVIDENCE)'):
                p['resource_envelope']['envelope_source'] = 'ESTIMATE (NO_EVIDENCE): ' + p['resource_envelope']['envelope_source']
            p['envelope_evidence'] = {'status': 'NO_EVIDENCE'}
        else:
            p['resource_envelope'] = d['resource_envelope']
            p['envelope_evidence'] = d['envelope_evidence']
        p['version'] = 2
        with open(path, 'w') as f:
            f.write(json.dumps(p, indent=1, sort_keys=True) + '\n')


def main(argv=None):
    a = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    a.add_argument('--lr-roots', default=LR_ROOTS)
    a.add_argument('--x32', default=X32)
    a.add_argument('--write-profiles', metavar='DIR')
    x = a.parse_args(argv)
    result = derive(x.lr_roots, x.x32)
    if x.write_profiles:
        write_profiles(result, x.write_profiles)
    json.dump(result, sys.stdout, indent=1, sort_keys=True)
    print()
    return 0


if __name__ == '__main__':
    sys.exit(main())
