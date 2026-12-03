"""Physical-host capacity accounting and admission (odys.factory.v2.host-capacity.v1).

Why (first live F01 episode, 2026-11-11): host MemAvailable fell from 29.0 to 5.79 GiB (guard floor
4 GiB). The evidence attributes the 21 GiB drop to the hypervisor's virtio memory balloon, not to the world:
  - its shape (linear ~190 MiB/s ramp for 2 min, released within one 15 s tick, before the fault);
  - no cgroup accounted for it (system.slice lifetime peak 9.7 GiB, user.slice 4.65 GiB, every kind node <= 2.2 GiB);
  - /proc/vmstat balloon_inflate == balloon_deflate (e2-standard-8, virtio_balloon with DEFLATE_ON_OOM).
The world itself used ~2.4 GiB steady and ~3.1 GiB at peak (22 services, 31 pods), about half its 6.1 GiB of requests.
Requests are therefore not the measure, and kind node allocatable (each node reports the whole host) is not capacity.

The model keeps the terms separate:
  host      MemTotal / MemAvailable / balloon pages now (/proc), CPU count, disk: one physical host, counted once;
  world     projected peak footprint = services x calibrated per-service peak x UNCERTAINTY, from sealed-run evidence;
  balloon   the largest recorded balloon excursion on this host, kept as a reserve (it takes memory outside every cgroup);
  floors    the adopted policy's guard memory floor and host-gate values (never raised here).
Admission (fail closed; NOT_VERIFIED when evidence is missing):
  OOM budget    world + HARD_RESERVE <= MemAvailable                         else REFUSED (modelled OOM risk; never overridable)
                (a check of a MODEL, not a guarantee: residual OOM risk remains if the world exceeds the model, or memory
                 is taken faster than the guard's 2 x 15 s floor detection plus teardown, e.g. a fast balloon inflation)
  completion    world + guard floor + balloon reserve <= MemAvailable       else REFUSED as BALLOON_ABORT_RISK, unless the
                operator explicitly accepts that a balloon excursion like the recorded one may make the guard abort (safe stop)
  host gate     balloon now <= policy balloon_kb_max, MemAvailable / disk >= policy host-gate floors, settled over
                settle_min_samples samples spanning settle_s, waiting at most max_hold_s (the V1 host gate, now in V2).
Episodes stay sequential: the single-writer lock and the namespace check refuse concurrency; nothing here relaxes them.

First world on a store with no capacity history (no calibration can exist before the first valid episode, and admission
needs a calibration): the operator may write ONE explicit bootstrap record (`bootstrap` below, capacity/bootstrap/).
It replaces only the missing per-service model, by the world's own requested memory, for a store that has never held a
calibration file. It is bound to the cluster and the adopted safety profile, limited in world size and in time, admits
ONE launch (the runner GO records its use under the seed lock, write-once in capacity/bootstrap-use/; from then on it
admits no world and refuses every further GO), is dead after a run that leaves a capacity measurement, and it lowers no
budget: the OOM budget, the guard floor, the physical CPU bound and the policy's disk floor are checked against the
measured host, and nothing the operator states overrides a failed one. A store with any calibration file is never judged by it.
"""
import argparse
import calendar
import json
import os
import re
import sys
import time

from . import common, safety_policy

SCHEMA = common.schema('host-capacity')
GIB = 2 ** 30
PAGE = os.sysconf('SC_PAGE_SIZE') if hasattr(os, 'sysconf') else 4096
UNCERTAINTY = 1.5          # multiplier on the calibrated per-service peak (few calibration episodes)
HARD_RESERVE_GIB = 1.0     # kernel/runtime slack kept free even in the worst modelled case
BALLOON_STEP_GIB = 2.0     # a drop below the running steady level larger than this is an excursion, not world usage
CALIBRATION_REL = 'capacity/CALIBRATION.json'
QUARANTINE_REL = 'capacity/QUARANTINE.json'   # calibration records excluded from admission (kept, never deleted)
DIAGNOSTIC_DIR = 'capacity/diagnostic'
EXTRAPOLATION_FACTOR = 1.25   # beyond this multiple of the largest calibrated world the per-service model is extrapolated
# Measured 2026-11-11 12:59Z on this e2-standard-8 lab (docker stats, no world deployed): kind control plane 0.24 cores,
# workers 0.03 each; rounded up. Physical CPUs are counted ONCE (kind nodes all report the whole host).
HOST_IDLE_CPU_MILLI = 500        # partial measurements of ineligible runs: evidence only, never admission
VERIFIED, REFUSED, NOT_VERIFIED = 'VERIFIED', 'REFUSED', 'NOT_VERIFIED'
BOOTSTRAP_SCHEMA = common.schema('host-capacity-bootstrap')
BOOTSTRAP_DIR = 'capacity/bootstrap'
BOOTSTRAP_USE_DIR = 'capacity/bootstrap-use'   # <record content_sha256>.json: the record's one launch (write-once)
BOOTSTRAP_MAX_TTL_S = 24 * 3600   # a first-world record is a decision for one session, not a standing permission
BOOTSTRAP_BASIS = 'FIRST_WORLD_BOOTSTRAP'
BOOTSTRAP_STATEMENT = ('No valid episode has calibrated this store. I ask that the first world be admitted by its requested '
                       'memory against the measured host, with every floor in force.')
BOOTSTRAP_KEYS = frozenset(('schema', 'statement', 'operator', 'cluster_uid', 'policy_id', 'policy_sha256', 'services_max',
                            'created_at', 'expires_at', 'prior_diagnostics', 'content_sha256'))
_UTC = re.compile(r'^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$')


# ---------------------------------------------------------------- probe
def _meminfo(path='/proc/meminfo'):
    out = {}
    with open(path) as f:
        for ln in f:
            k, v = ln.split(':', 1)
            out[k] = int(v.split()[0]) * 1024
    return out


def _vmstat(path='/proc/vmstat'):
    out = {}
    with open(path) as f:
        for ln in f:
            k, v = ln.split()
            out[k] = int(v)
    return out


def balloon_device(root='/sys/bus/virtio/drivers/virtio_balloon'):
    """(present, deflate_on_oom) of the virtio balloon (feature bit 2 = VIRTIO_BALLOON_F_DEFLATE_ON_OOM)."""
    try:
        devs = [d for d in os.listdir(root) if d.startswith('virtio')]
    except OSError:
        return False, None
    for d in devs:
        try:
            with open(os.path.join(root, d, 'features')) as f:
                bits = f.read().strip()
            return True, len(bits) > 2 and bits[2] == '1'
        except OSError:
            return True, None
    return False, None


def probe(meminfo=_meminfo, vmstat=_vmstat, device=balloon_device, disk_path='/'):
    m, v = meminfo(), vmstat()
    st = os.statvfs(disk_path)
    present, deflate = device()
    return {'at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'mem_total_gib': m['MemTotal'] / GIB,
            'mem_available_gib': m['MemAvailable'] / GIB, 'swap_total_gib': m.get('SwapTotal', 0) / GIB,
            'balloon_present': present, 'balloon_deflate_on_oom': deflate,
            'balloon_now_gib': v.get('nr_balloon_pages', 0) * PAGE / GIB,
            'balloon_inflate_pages_total': v.get('balloon_inflate'), 'cpus': os.cpu_count(),
            'disk_free_gib': st.f_bavail * st.f_frsize / GIB}


# ---------------------------------------------------------------- calibration (derived evidence, never sealed evidence)
def derive_from_guard_ledger(ledger_path, services, requested_memory_mib, episode_id, attribution=None, host_samples=None):
    """A calibration record from one completed episode's guard ledger (MemAvailable each tick). With HOST-SAMPLES.jsonl
    (balloon size per sample) the balloon is subtracted exactly; otherwise excursions (a drop of more than BALLOON_STEP_GIB
    below the running steady level) are excluded from the world footprint and recorded separately with `attribution`."""
    ticks = []
    for ln in open(ledger_path):
        t = json.loads(ln)
        if t.get('stage') == 'TICK':
            o = (t.get('data') or {}).get('observed') or {}
            if isinstance(o.get('mem_available_gib'), (int, float)):
                ticks.append((t['at'], (t.get('data') or {}).get('phase'), float(o['mem_available_gib'])))
    if len(ticks) < 4:
        raise ValueError('too few guard ticks to calibrate')
    baseline = ticks[0][2]
    def _sec(at):
        return time.mktime(time.strptime(at[:19], '%Y-%m-%dT%H:%M:%S'))
    hs = sorted((_sec(s['at']), s.get('balloon_now_gib', 0.0)) for s in host_samples or [] if s.get('at'))

    def balloon_at(at):   # the nearest host sample within 15 s (the sampling period); none -> 0
        if not hs:
            return 0.0
        t = _sec(at)
        best = min(hs, key=lambda x: abs(x[0] - t))
        return best[1] if abs(best[0] - t) <= 15 else 0.0
    running = [(at, v + balloon_at(at)) for at, ph, v in ticks if ph == 'RUNNING']
    steady, world, excursions, cur = None, [], [], None
    for at, v in running:
        steady = v if steady is None else steady
        if steady - v > BALLOON_STEP_GIB:
            cur = cur or {'start': at, 'steady_before_gib': steady, 'min_gib': v}
            cur['min_gib'], cur['end'] = min(cur['min_gib'], v), at
            continue
        if cur:
            excursions.append(dict(cur, size_gib=round(cur['steady_before_gib'] - cur['min_gib'], 2),
                                   attribution=attribution or 'UNATTRIBUTED'))
            cur = None
        world.append(v)
        steady = v
    if cur:
        excursions.append(dict(cur, size_gib=round(cur['steady_before_gib'] - cur['min_gib'], 2), attribution=attribution or 'UNATTRIBUTED'))
    peak = round(baseline - min(world), 3)
    return {'episode_id': episode_id, 'services': int(services), 'requested_memory_mib': int(requested_memory_mib),
            'baseline_available_gib': baseline, 'world_peak_gib': peak,
            'world_steady_gib': round(baseline - sorted(world)[len(world) // 2], 3),
            'per_service_peak_gib': round(peak / max(1, int(services)), 4), 'excursions': excursions,
            'source': {'guard_ledger': ledger_path, 'guard_ledger_sha256': common.sha256_file(ledger_path),
                       'host_samples': bool(host_samples)}}


def load_calibration(store_root):
    p = os.path.join(store_root, CALIBRATION_REL)
    if not os.path.exists(p):
        return None
    return common.read_json(p)


def record_calibration(store_root, rec):
    """Append one calibration record (the file is rewritten whole; each version is kept as CALIBRATION.<n>.json)."""
    d = os.path.join(store_root, 'capacity')
    os.makedirs(d, mode=0o700, exist_ok=True)
    cur = load_calibration(store_root) or {'schema': SCHEMA, 'records': []}
    if any(r.get('episode_id') == rec.get('episode_id') for r in cur['records']):
        return cur
    cur['records'].append(rec)
    n = len([x for x in os.listdir(d) if x.startswith('CALIBRATION.')]) + 1
    common.write_once(os.path.join(d, 'CALIBRATION.%d.json' % n), cur, mode=0o444)
    tmp = os.path.join(d, '.CALIBRATION.json.tmp')
    with open(tmp, 'w') as f:
        json.dump(cur, f, indent=1, sort_keys=True)
    os.chmod(tmp, 0o444)
    os.replace(tmp, os.path.join(d, 'CALIBRATION.json'))
    return cur


def calibration_ineligible(rec, guard_outcome):
    """None when a finished run may calibrate the capacity model, else the reason. Only a VALID episode whose guard did
    not abort and whose cleanup is CLEAN ran its world through deploy, traffic, fault and recovery; any shorter run
    (e.g. a guard abort during deploy after 4 RUNNING ticks) under-measures the world and would make the
    model less conservative."""
    er = rec.get('episode_result') or {}
    if rec.get('outcome') != 'COMPLETE':
        return 'lifecycle outcome %s' % rec.get('outcome')
    if er.get('result') != 'VALID_EPISODE':
        return 'episode result %s' % er.get('result')
    if (rec.get('cleanup') or {}).get('status') != 'CLEAN':
        return 'cleanup %s' % (rec.get('cleanup') or {}).get('status')
    if guard_outcome in (None, 'ABORTED'):
        return 'guard outcome %s' % guard_outcome
    return None


def _versioned_write(store_root, rel, doc):
    d = os.path.dirname(os.path.join(store_root, rel))
    os.makedirs(d, mode=0o700, exist_ok=True)
    base = os.path.basename(rel).rsplit('.', 1)[0]
    n = len([x for x in os.listdir(d) if x.startswith(base + '.') and x[len(base) + 1:-5].isdigit()]) + 1
    common.write_once(os.path.join(d, '%s.%d.json' % (base, n)), doc, mode=0o444)
    tmp = os.path.join(d, '.%s.json.tmp' % base)
    with open(tmp, 'w') as f:
        json.dump(doc, f, indent=1, sort_keys=True)
    os.chmod(tmp, 0o444)
    os.replace(tmp, os.path.join(store_root, rel))


def load_quarantine(store_root):
    p = os.path.join(store_root, QUARANTINE_REL)
    return common.read_json(p) if os.path.exists(p) else {'schema': SCHEMA, 'quarantined': []}


def quarantine(store_root, episode_id, reason, at=None):
    """Exclude one calibration record from admission. The record itself stays in CALIBRATION.json and its versions."""
    q = load_quarantine(store_root)
    if any(x['episode_id'] == episode_id for x in q['quarantined']):
        return q
    q['quarantined'].append({'episode_id': episode_id, 'reason': reason,
                             'at': at or time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())})
    _versioned_write(store_root, QUARANTINE_REL, q)
    return q


def record_diagnostic(store_root, rec, reason):
    """Keep an ineligible run's measurement as diagnostic evidence only (write-once, never read by admission)."""
    p = os.path.join(store_root, DIAGNOSTIC_DIR, '%s.json' % rec['episode_id'])
    os.makedirs(os.path.dirname(p), mode=0o700, exist_ok=True)
    if not os.path.exists(p):
        common.write_once(p, dict(rec, use='DIAGNOSTIC_ONLY', ineligible_reason=reason), mode=0o444)
    return p


def effective_calibration(store_root):
    """The calibration records admission may use: recorded, not quarantined, and (when stamped) eligible."""
    cal = load_calibration(store_root)
    if not cal:
        return None
    out = {e['episode_id'] for e in load_quarantine(store_root)['quarantined']}
    recs = [r for r in cal.get('records') or [] if r.get('episode_id') not in out
            and (r.get('eligibility') or {}).get('result', 'VALID_EPISODE') == 'VALID_EPISODE']
    return dict(cal, records=recs, quarantined=sorted(out))


def model(calibration):
    """(per-service peak GiB with uncertainty, balloon reserve GiB or None, evidence) from the calibration records."""
    recs = (calibration or {}).get('records') or []
    if not recs:
        return None, None, {'reason': 'no calibration episode'}
    per = max(r['per_service_peak_gib'] for r in recs) * UNCERTAINTY
    exc = [e['size_gib'] for r in recs for e in r.get('excursions') or []]
    return per, (max(exc) if exc else 0.0), {'episodes': [r['episode_id'] for r in recs], 'uncertainty': UNCERTAINTY,
                                              'largest_excursion_gib': max(exc) if exc else 0.0}


# ---------------------------------------------------------------- first-world bootstrap (no capacity history)
def _epoch(at):
    if not (isinstance(at, str) and _UTC.match(at)):
        raise ValueError('%r is not a UTC time such as 2026-01-31T12:00:00Z' % (at,))
    return calendar.timegm(time.strptime(at, '%Y-%m-%dT%H:%M:%SZ'))


def _names(store_root, rel):
    """The records in a directory: a writer's hidden temporary file (common.write_bytes_once) is never one."""
    try:
        return sorted(n for n in os.listdir(os.path.join(store_root, rel)) if not n.startswith('.'))
    except FileNotFoundError:
        return []


def _use_path(store_root, doc):
    return os.path.join(store_root, BOOTSTRAP_USE_DIR, '%s.json' % doc['content_sha256'])


def has_history(store_root):
    """Whether this store has ever held a calibration file (current or a kept version), whatever its content."""
    return any(x.startswith('CALIBRATION.') for x in _names(store_root, 'capacity'))


def bootstrap_problems(doc, policy=None, store_root=None, now=None):
    """Reasons a bootstrap record is not in force ([] = in force). With policy / store_root / now it is also judged against
    the adopted profile, the store's diagnostic measurements and the clock; without them only its form is judged."""
    if not isinstance(doc, dict):
        return ['the record is not a JSON object']
    why = []
    if set(doc) != BOOTSTRAP_KEYS:
        why.append('keys differ from the schema (missing %s, unknown %s)' % (sorted(BOOTSTRAP_KEYS - set(doc)), sorted(set(doc) - BOOTSTRAP_KEYS)))
        return why
    if doc['schema'] != BOOTSTRAP_SCHEMA:
        why.append('schema %r' % (doc['schema'],))
    if doc['statement'] != BOOTSTRAP_STATEMENT:
        why.append('the statement is not the required one')
    for k in ('operator', 'cluster_uid', 'policy_id'):
        if not (isinstance(doc[k], str) and doc[k].strip() and doc[k] == doc[k].strip()):
            why.append('%s is empty' % k)
    if not (isinstance(doc['policy_sha256'], str) and re.match(r'^[0-9a-f]{64}$', doc['policy_sha256'])):
        why.append('policy_sha256 is not a sha256')
    if type(doc['services_max']) is not int or doc['services_max'] < 1:
        why.append('services_max is not a positive integer')
    pd = doc['prior_diagnostics']
    if not (isinstance(pd, list) and all(isinstance(x, str) for x in pd) and pd == sorted(set(pd))):
        why.append('prior_diagnostics is not a sorted list of distinct names')
    if common.sha256_obj({k: v for k, v in doc.items() if k != 'content_sha256'}) != doc['content_sha256']:
        why.append('content_sha256 does not match the record')
    try:
        t0, t1 = _epoch(doc['created_at']), _epoch(doc['expires_at'])
        if not 0 < t1 - t0 <= BOOTSTRAP_MAX_TTL_S:
            why.append('the validity is not within (0, %d] seconds' % BOOTSTRAP_MAX_TTL_S)
    except ValueError as e:
        t0 = t1 = None
        why.append(str(e))
    if why:
        return why
    if now is not None and not t0 <= now < t1:
        why.append('not in force now (valid %s to %s)' % (doc['created_at'], doc['expires_at']))
    if policy is not None:
        env = policy.get('environment') or {}
        if not env.get('cluster_uid') or doc['cluster_uid'] != env.get('cluster_uid'):
            why.append('bound to cluster %s, the adopted profile is bound to %s' % (doc['cluster_uid'], env.get('cluster_uid')))
        if doc['policy_id'] != policy.get('policy_id') or doc['policy_sha256'] != safety_policy.policy_sha256(policy):
            why.append('bound to another safety profile than the adopted one')
    if store_root is not None:
        have = _names(store_root, DIAGNOSTIC_DIR)
        if have != pd:
            why.append('a run has left a capacity measurement since this record was written (%s): a first-world record '
                       'admits no world after that' % ', '.join(sorted(set(have) ^ set(pd))))
        if os.path.lexists(_use_path(store_root, doc)):
            why.append('it has had its one launch (%s): further worlds need a calibration from a measured run'
                       % os.path.relpath(_use_path(store_root, doc), store_root))
    return why


def load_bootstrap(store_root, policy, now=None):
    """(record with path and sha256, None) for the ONE bootstrap record in force, else (None, reason). Every record in
    capacity/bootstrap must be readable and well formed, and at most one may be in force: anything else is refused."""
    now = time.time() if now is None else now
    d = os.path.join(store_root, BOOTSTRAP_DIR)
    names = _names(store_root, BOOTSTRAP_DIR)
    if not names:
        return None, 'no first-world bootstrap record'
    in_force, expired, other = [], 0, []
    for n in names:
        p = os.path.join(d, n)
        try:
            if os.path.islink(p) or not os.path.isfile(p):
                raise ValueError('not a regular file')
            doc = common.read_json(p)
        except (OSError, ValueError) as e:
            return None, 'bootstrap record %s cannot be read (%s): refused while it is there' % (n, e)
        form = bootstrap_problems(doc)
        if form:
            return None, 'bootstrap record %s is malformed (%s): refused while it is there' % (n, '; '.join(form))
        if now >= _epoch(doc['expires_at']):
            expired += 1
            continue
        why = bootstrap_problems(doc, policy, store_root, now)
        if why:
            other.append('%s: %s' % (n, '; '.join(why)))
        else:
            in_force.append(dict(doc, path=p, sha256=common.sha256_file(p)))
    if len(in_force) > 1:
        return None, 'ambiguous: %d bootstrap records are in force (%s)' % (len(in_force), ', '.join(os.path.basename(x['path']) for x in in_force))
    if other:
        return None, 'bootstrap record not in force: ' + ' | '.join(other)
    if not in_force:
        return None, 'the first-world bootstrap record has expired (%d record(s))' % expired
    return in_force[0], None


def bootstrap(store_root, policy, operator, services_max, ttl_s=4 * 3600, now=None):
    """Write the operator's first-world record (write-once) and return (path, record). Refused when the store has a
    capacity history, when another record is still unexpired, or when a value is out of range. It admits nothing by
    itself: admit() still measures the host for every world."""
    now = int(time.time() if now is None else now)
    if has_history(store_root):
        raise ValueError('this store has a capacity history (capacity/CALIBRATION.*): a first-world record does not apply')
    if type(ttl_s) is not int or not 0 < ttl_s <= BOOTSTRAP_MAX_TTL_S:
        raise ValueError('ttl must be within (0, %d] seconds' % BOOTSTRAP_MAX_TTL_S)
    d = os.path.join(store_root, BOOTSTRAP_DIR)
    for n in _names(store_root, BOOTSTRAP_DIR):
        old = common.read_json(os.path.join(d, n))
        if bootstrap_problems(old) or now < _epoch(old['expires_at']):
            raise ValueError('bootstrap record %s is malformed or not yet expired: a second record would be ambiguous' % n)
    utc = lambda t: time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(t))   # noqa: E731
    doc = {'schema': BOOTSTRAP_SCHEMA, 'statement': BOOTSTRAP_STATEMENT, 'operator': operator,
           'cluster_uid': (policy.get('environment') or {}).get('cluster_uid'), 'policy_id': policy.get('policy_id'),
           'policy_sha256': safety_policy.policy_sha256(policy), 'services_max': services_max,
           'created_at': utc(now), 'expires_at': utc(now + ttl_s), 'prior_diagnostics': _names(store_root, DIAGNOSTIC_DIR)}
    doc['content_sha256'] = common.sha256_obj(doc)
    why = bootstrap_problems(doc, policy, store_root, now)
    if why:
        raise ValueError('; '.join(why))
    os.makedirs(d, mode=0o700, exist_ok=True)
    p = os.path.join(d, 'BOOTSTRAP-%s.json' % time.strftime('%Y%m%dT%H%M%SZ', time.gmtime(now)))
    common.write_once(p, doc, mode=0o444)
    return p, doc


def record_bootstrap_use(store_root, policy, plan_path, episode_id, now=None):
    """The ONE launch of the first-world record in force, recorded at the runner GO before any other use, seed
    consumption and the GO file (like the F04 lift use): write-once, so of several concurrent uses exactly one succeeds
    and the others raise FileExistsError. Raises ValueError when no record is in force (used, expired or replaced since
    the preflight): the GO is refused. None when the store has a calibration history or no record: its preflight decides."""
    if has_history(store_root) or not _names(store_root, BOOTSTRAP_DIR):
        return None
    now = time.time() if now is None else now
    b, why = load_bootstrap(store_root, policy, now)
    if b is None:
        raise ValueError(why)
    p = _use_path(store_root, b)
    os.makedirs(os.path.dirname(p), mode=0o700, exist_ok=True)
    doc = {'schema': common.schema('host-capacity-bootstrap-use'), 'record': os.path.basename(b['path']), 'record_sha256': b['sha256'],
           'episode_id': episode_id, 'plan_path': os.path.abspath(plan_path),
           'used_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(now)),
           'note': 'written at the runner GO: this first-world record has had its one launch, whatever the episode outcome'}
    return {'path': p, 'sha256': common.write_once(p, doc, mode=0o444)}


def _admit_first_world(rec, services, policy, store_root, host, lim, floor, accept_balloon_risk, requested_memory_mib,
                       requested_cpu_milli, now):
    """The verdict for a store with no capacity history. The record only stands in for the missing per-service model;
    every quantity compared below is measured (host) or the world's own request, and no acceptance overrides a deficit."""
    no_cal = 'no calibration evidence for this host: capacity cannot be admitted'
    b, why = load_bootstrap(store_root, policy, now)
    if b is None:
        return dict(rec, status=NOT_VERIFIED, reason='%s (%s). Before the first valid episode an operator may write a '
                    'first-world record: python3 -m v2.host_capacity bootstrap --help' % (no_cal, why))
    rec = dict(rec, basis=BOOTSTRAP_BASIS, bootstrap={'path': b['path'], 'sha256': b['sha256'], 'operator': b['operator'],
                                                       'services_max': b['services_max'], 'expires_at': b['expires_at']})
    ok = lambda v: type(v) in (int, float) and v == v and v >= 0   # noqa: E731 - a measured, finite, non-negative number
    missing = [k for k in ('mem_available_gib', 'cpus', 'disk_free_gib') if not ok(host.get(k))]
    if missing or not isinstance(host.get('balloon_present'), bool):
        return dict(rec, status=NOT_VERIFIED, reason='first-world admission needs a measured host: no usable %s'
                    % ', '.join(missing or ['balloon_present']))
    if type(services) is not int or services < 1 or services > b['services_max']:
        return dict(rec, status=REFUSED, reason='the first-world record covers at most %d services, this world has %r'
                    % (b['services_max'], services))
    if not (ok(requested_memory_mib) and requested_memory_mib > 0 and ok(requested_cpu_milli) and requested_cpu_milli > 0):
        return dict(rec, status=NOT_VERIFIED, reason='first-world admission needs the world\'s requested memory and CPU: '
                    'without a calibration they are the only bound on its footprint')
    if host['balloon_present'] and not accept_balloon_risk:
        return dict(rec, status=NOT_VERIFIED, reason='this host has a memory balloon but no recorded excursion: its size is '
                    'unknown, so the completion budget cannot be verified (record evidence or explicitly accept the risk)')
    cpu_cap = int(host['cpus']) * 1000 - HOST_IDLE_CPU_MILLI
    rec['cpu'] = {'requested_milli': requested_cpu_milli, 'physical_cap_milli': cpu_cap}
    if requested_cpu_milli > cpu_cap:
        return dict(rec, status=REFUSED, reason='the world requests %d mCPU, more than the %d physical CPUs less the measured '
                    '%d m idle overhead (%d m)' % (requested_cpu_milli, int(host['cpus']), HOST_IDLE_CPU_MILLI, cpu_cap))
    disk_min = float(lim.get('host_gate.disk_free_min_gib', 36))
    if host['disk_free_gib'] < disk_min:
        return dict(rec, status=REFUSED, reason='disk free %.1f GiB is below the host-gate floor %.0f GiB'
                    % (host['disk_free_gib'], disk_min))
    world, avail = round(requested_memory_mib / 1024.0, 2), host['mem_available_gib']
    rec.update(world_projected_gib=world, balloon_reserve_gib=0.0, mem_available_gib=round(avail, 2),
               oom_budget_gib=round(avail - world - HARD_RESERVE_GIB, 2), completion_budget_gib=round(avail - world - floor, 2))
    if rec['oom_budget_gib'] < 0:
        return dict(rec, status=REFUSED, reason='modelled OOM risk: the requested world (%.1f GiB) plus %.0f GiB reserve exceeds '
                    'MemAvailable %.1f GiB' % (world, HARD_RESERVE_GIB, avail))
    if rec['completion_budget_gib'] < 0:   # no balloon is involved in this deficit, so there is nothing an operator could accept
        return dict(rec, status=REFUSED, reason='the requested world (%.1f GiB) would take MemAvailable %.1f GiB below the '
                    '%.0f GiB guard floor: the guard would abort it' % (world, avail, floor))
    if host['balloon_present']:
        rec['risk'] = 'BALLOON_ABORT_RISK_ACCEPTED'
    return dict(rec, status=VERIFIED, reason='first world, admitted by its requested memory %.1f GiB (no calibration yet): OOM '
                'budget %.1f GiB, completion budget %.1f GiB with the %.0f GiB guard floor kept; operator record %s'
                % (world, rec['oom_budget_gib'], rec['completion_budget_gib'], floor, os.path.basename(b['path'])))


# ---------------------------------------------------------------- admission
def admit(services, policy, store_root, host=None, accept_balloon_risk=False, requested_memory_mib=None, requested_cpu_milli=None,
          now=None):
    """Capacity verdict for a world of `services` services on this host now. Never raises.
    Beyond EXTRAPOLATION_FACTOR x the largest calibrated world the projection is at least the world's requested memory (the
    per-service model is not trusted outside its evidence). Requested CPU must fit the physical CPUs (counted once) less the
    measured idle overhead: there is no CPU usage evidence, so requests are the conservative bound."""
    host = host or probe()
    lim = safety_policy.effective_limits(policy)['limits']
    floor = float(lim.get('guard.floors.mem_available_min_gib', 4))
    per, reserve, ev = model(effective_calibration(store_root))
    rec = {'schema': SCHEMA, 'services': services, 'host': host, 'guard_floor_gib': floor, 'model': ev}
    if per is None and not has_history(store_root):
        try:
            return _admit_first_world(rec, services, policy, store_root, host, lim, floor, accept_balloon_risk,
                                      requested_memory_mib, requested_cpu_milli, now)
        except Exception as e:   # noqa: BLE001 - admit never raises, and a first-world check that cannot run admits nothing
            return dict(rec, status=NOT_VERIFIED, reason='first-world admission could not be evaluated: %s: %s' % (type(e).__name__, e))
    if per is None:
        return dict(rec, status=NOT_VERIFIED, reason='no calibration evidence for this host: capacity cannot be admitted '
                    '(record one with host_capacity.derive_from_guard_ledger from a completed episode)')
    if host['balloon_present'] and reserve == 0.0 and not accept_balloon_risk:
        return dict(rec, status=NOT_VERIFIED, reason='this host has a memory balloon but no recorded excursion: its size is '
                    'unknown, so the completion budget cannot be verified (record evidence or explicitly accept the risk)')
    world = round(services * per, 2)
    largest = max([int(r.get('services') or 0) for r in (effective_calibration(store_root) or {}).get('records') or []] or [0])
    if services > largest * EXTRAPOLATION_FACTOR:
        if not requested_memory_mib:
            return dict(rec, status=REFUSED, reason='%d services is beyond the calibrated range (largest valid episode %d services) '
                        'and the world\'s requested memory is unknown: the projection would be an unchecked extrapolation'
                        % (services, largest))
        world = round(max(world, requested_memory_mib / 1024.0), 2)
        rec['extrapolated'] = {'largest_calibrated_services': largest, 'requested_memory_gib': round(requested_memory_mib / 1024.0, 2)}
    if requested_cpu_milli is not None:
        cpu_cap = int(host.get('cpus') or 0) * 1000 - HOST_IDLE_CPU_MILLI
        rec['cpu'] = {'requested_milli': requested_cpu_milli, 'physical_cap_milli': cpu_cap}
        if requested_cpu_milli > cpu_cap:
            return dict(rec, status=REFUSED, reason='the world requests %d mCPU, more than the %d physical CPUs less the measured '
                        '%d m idle overhead (%d m); kind counts the host once per node, the Factory counts it once'
                        % (requested_cpu_milli, int(host.get('cpus') or 0), HOST_IDLE_CPU_MILLI, cpu_cap))
    avail = host['mem_available_gib']   # MemAvailable already excludes pages held by the balloon
    rec.update(world_projected_gib=world, balloon_reserve_gib=reserve, mem_available_gib=round(avail, 2),
               oom_budget_gib=round(avail - world - HARD_RESERVE_GIB, 2),
               completion_budget_gib=round(avail - world - floor - (reserve if host['balloon_present'] else 0.0), 2))
    if rec['oom_budget_gib'] < 0:
        return dict(rec, status=REFUSED, reason='modelled OOM risk: the projected world (%.1f GiB) plus %.0f GiB reserve exceeds '
                    'MemAvailable %.1f GiB' % (world, HARD_RESERVE_GIB, avail))
    if rec['completion_budget_gib'] < 0:
        if accept_balloon_risk:
            return dict(rec, status=VERIFIED, risk='BALLOON_ABORT_RISK_ACCEPTED',
                        reason='projected within the modelled OOM budget (an estimate, not a guarantee); a balloon excursion like the recorded %.1f GiB could take MemAvailable '
                               'below the %.0f GiB guard floor, which aborts the episode safely (operator accepted)' % (reserve, floor))
        return dict(rec, status=REFUSED, risk='BALLOON_ABORT_RISK',
                    reason='a balloon excursion like the recorded %.1f GiB would take MemAvailable below the %.0f GiB guard '
                           'floor with this world (projected %.1f GiB): the guard would abort it. Choose a smaller world, '
                           'free host memory, use a VM without memory ballooning, or explicitly accept the abort risk'
                           % (reserve, floor, world))
    return dict(rec, status=VERIFIED, reason='projected world %.1f GiB fits: OOM budget %.1f GiB, completion budget %.1f GiB '
                '(guard floor %.0f GiB and balloon reserve %.1f GiB kept)' % (world, rec['oom_budget_gib'],
                                                                        rec['completion_budget_gib'], floor, reserve))


def max_services(policy, store_root, host=None, accept_balloon_risk=False):
    """The largest service count admit() would accept now (0 when none), for the planner's explanations."""
    host = host or probe()
    best = 0
    for n in range(1, 200):
        if admit(n, policy, store_root, host=host, accept_balloon_risk=accept_balloon_risk)['status'] != VERIFIED:
            break
        best = n
    return best


def host_gate(policy, probe_fn=probe, sleep=time.sleep, clock=time.monotonic, on_wait=None):
    """The V1 host gate on the physical host, using the adopted policy's host_gate values: balloon <= balloon_kb_max,
    MemAvailable and disk above their floors, settled for settle_min_samples samples spanning settle_s, polled every
    poll_s, waiting at most max_hold_s. Returns VERIFIED with the samples, or REFUSED with the last reason."""
    lim = safety_policy.effective_limits(policy)['limits']
    g = lambda k, d: lim.get('host_gate.' + k, d)   # noqa: E731
    bmax, mem_min, disk_min = g('balloon_kb_max', 0), g('mem_available_min_gib', 25), g('disk_free_min_gib', 36)
    settle_s, need, poll, hold = g('settle_s', 120), int(g('settle_min_samples', 3)), g('poll_s', 30), g('max_hold_s', 1800)
    t0, clean, samples = clock(), [], []
    while True:
        h = probe_fn()
        why = []
        if h['balloon_now_gib'] * GIB / 1024 > bmax:
            why.append('memory balloon inflated (%.2f GiB > %s KiB allowed)' % (h['balloon_now_gib'], bmax))
        if h['mem_available_gib'] < mem_min:
            why.append('MemAvailable %.1f GiB < host-gate floor %s GiB' % (h['mem_available_gib'], mem_min))
        if h['disk_free_gib'] < disk_min:
            why.append('disk free %.1f GiB < host-gate floor %s GiB' % (h['disk_free_gib'], disk_min))
        samples.append(dict(h, clean=not why, reasons=why))
        clean = clean + [clock()] if not why else []
        if len(clean) >= need and clean[-1] - clean[0] >= settle_s:
            return {'status': VERIFIED, 'samples': samples, 'waited_s': round(clock() - t0, 1),
                    'reason': 'host settled: %d clean samples over %.0f s' % (len(clean), clean[-1] - clean[0])}
        if clock() - t0 >= hold:
            return {'status': REFUSED, 'samples': samples, 'waited_s': round(clock() - t0, 1),
                    'reason': 'host gate did not settle within %ss: %s' % (hold, '; '.join(why) or 'not enough clean samples')}
        if on_wait:
            on_wait(why or ['settling: %d clean samples over %.0f of %s s' % (len(clean), (clean[-1] - clean[0]) if clean else 0, settle_s)])
        sleep(poll)


# ---------------------------------------------------------------- operator command
def main(argv=None):
    ap = argparse.ArgumentParser(prog='python3 -m v2.host_capacity', allow_abbrev=False,
                                 description='First-world capacity record for a store with no capacity history.')
    sub = ap.add_subparsers(dest='cmd', required=True)
    b = sub.add_parser('bootstrap', help='write the first-world record (write-once); it admits nothing by itself')
    b.add_argument('--store', required=True, help='the Factory store of this lab')
    b.add_argument('--policy', required=True, help='the ADOPTED safety profile of this cluster (JSON)')
    b.add_argument('--operator', required=True, help='who takes this decision')
    b.add_argument('--services-max', required=True, type=int, help='the largest world, in services, this record covers')
    b.add_argument('--ttl-hours', type=int, default=4, help='validity, 1 to 24 hours (default 4)')
    b.add_argument('--i-state', required=True, metavar='STATEMENT', help='exactly: %s' % BOOTSTRAP_STATEMENT.replace('%', '%%'))
    a = ap.parse_args(argv)
    if a.i_state != BOOTSTRAP_STATEMENT:
        print('refused: --i-state must be exactly: %s' % BOOTSTRAP_STATEMENT, file=sys.stderr)
        return 2
    try:
        policy = common.read_json(a.policy)
        if policy.get('status') != 'ADOPTED':
            raise ValueError('the safety profile is %s, not ADOPTED' % policy.get('status'))
        path, doc = bootstrap(a.store, policy, a.operator.strip(), a.services_max, ttl_s=a.ttl_hours * 3600)
    except (OSError, ValueError, KeyError, AttributeError) as e:
        print('refused: %s' % e, file=sys.stderr)
        return 2
    print(json.dumps({'record': path, 'sha256': common.sha256_file(path), 'expires_at': doc['expires_at'],
                      'cluster_uid': doc['cluster_uid'], 'services_max': doc['services_max']}, sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main())
