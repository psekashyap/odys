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
  balloon       measured at admission (balloon_state): a balloon device whose current size (/proc/vmstat nr_balloon_pages)
                is above the policy's host_gate.balloon_kb_max is inflated -> REFUSED; not inflated -> it takes nothing now and
                the normal budget applies; a device that does not report its size -> the policy's host_gate.balloon_unreported
                decides (default refuse). The state is recorded in every admission record, admitted or refused.
  completion    world + guard floor + balloon reserve <= MemAvailable       else REFUSED as BALLOON_ABORT_RISK (a balloon
                excursion like the recorded one would make the guard abort the episode)
  host gate     balloon now <= policy balloon_kb_max, MemAvailable / disk >= policy host-gate floors, settled over
                settle_min_samples samples spanning settle_s, waiting at most max_hold_s (the V1 host gate, now in V2).
Episodes stay sequential: the single-writer lock and the namespace check refuse concurrency; nothing here relaxes them.

First world on a store with no capacity history (no calibration can exist before the first valid episode): the world is
admitted by its own requested memory multiplied by UNCERTAINTY (the per-service model is missing, so the request is
inflated, never trusted as is), and by its requested CPU against the physical CPUs. Nothing is asked of anyone; nothing
is lowered: the OOM budget, the guard floor, the balloon rule, the physical CPU bound and the policy's disk floor are
checked against the measured host exactly as for a calibrated store. The first valid episode writes the calibration
that every later admission uses.
"""
import json
import os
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
FIRST_WORLD_BASIS = 'FIRST_WORLD_REQUESTED_MEMORY'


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
            # None when the kernel does not report the balloon size (balloon_state: the policy decides)
            'balloon_now_gib': v['nr_balloon_pages'] * PAGE / GIB if 'nr_balloon_pages' in v else None,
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
    hs = sorted((_sec(s['at']), s.get('balloon_now_gib') or 0.0) for s in host_samples or [] if s.get('at'))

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


# ---------------------------------------------------------------- first world (no capacity history)
def _names(store_root, rel):
    """The records in a directory: a writer's hidden temporary file (common.write_bytes_once) is never one."""
    try:
        return sorted(n for n in os.listdir(os.path.join(store_root, rel)) if not n.startswith('.'))
    except FileNotFoundError:
        return []


def has_history(store_root):
    """Whether this store has ever held a calibration file (current or a kept version), whatever its content."""
    return any(x.startswith('CALIBRATION.') for x in _names(store_root, 'capacity'))


def _admit_first_world(rec, services, policy, store_root, host, lim, floor, requested_memory_mib, requested_cpu_milli, now):
    """The verdict for a store with no capacity history: the world's requested memory x UNCERTAINTY stands in for the
    missing per-service model; every other quantity is measured (host), and no acceptance overrides a deficit."""
    rec = dict(rec, basis=FIRST_WORLD_BASIS, uncertainty=UNCERTAINTY)
    ok = lambda v: type(v) in (int, float) and v == v and v >= 0   # noqa: E731 - a measured, finite, non-negative number
    missing = [k for k in ('mem_available_gib', 'cpus', 'disk_free_gib') if not ok(host.get(k))]
    if missing or not isinstance(host.get('balloon_present'), bool):
        return dict(rec, status=NOT_VERIFIED, reason='first-world admission needs a measured host: no usable %s'
                    % ', '.join(missing or ['balloon_present']))
    if type(services) is not int or services < 1:
        return dict(rec, status=REFUSED, reason='the world has no services (%r)' % (services,))
    if not (ok(requested_memory_mib) and requested_memory_mib > 0 and ok(requested_cpu_milli) and requested_cpu_milli > 0):
        return dict(rec, status=NOT_VERIFIED, reason='first-world admission needs the world\'s requested memory and CPU: '
                    'without a calibration they are the only bound on its footprint')
    cpu_cap = int(host['cpus']) * 1000 - HOST_IDLE_CPU_MILLI
    rec['cpu'] = {'requested_milli': requested_cpu_milli, 'physical_cap_milli': cpu_cap}
    if requested_cpu_milli > cpu_cap:
        return dict(rec, status=REFUSED, reason='the world requests %d mCPU, more than the %d physical CPUs less the measured '
                    '%d m idle overhead (%d m)' % (requested_cpu_milli, int(host['cpus']), HOST_IDLE_CPU_MILLI, cpu_cap))
    disk_min = float(lim.get('host_gate.disk_free_min_gib', 36))
    if host['disk_free_gib'] < disk_min:
        return dict(rec, status=REFUSED, reason='disk free %.1f GiB is below the host-gate floor %.0f GiB'
                    % (host['disk_free_gib'], disk_min))
    world, avail = round(UNCERTAINTY * requested_memory_mib / 1024.0, 2), host['mem_available_gib']
    rec.update(world_projected_gib=world, balloon_reserve_gib=0.0, mem_available_gib=round(avail, 2),
               oom_budget_gib=round(avail - world - HARD_RESERVE_GIB, 2), completion_budget_gib=round(avail - world - floor, 2))
    if rec['oom_budget_gib'] < 0:
        return dict(rec, status=REFUSED, reason='modelled OOM risk: the requested world x %.1f (%.1f GiB) plus %.0f GiB reserve '
                    'exceeds MemAvailable %.1f GiB' % (UNCERTAINTY, world, HARD_RESERVE_GIB, avail))
    if rec['completion_budget_gib'] < 0:
        return dict(rec, status=REFUSED, reason='the requested world (%.1f GiB) would take MemAvailable %.1f GiB below the '
                    '%.0f GiB guard floor: the guard would abort it' % (world, avail, floor))
    return dict(rec, status=VERIFIED, reason='first world, admitted by its requested memory x %.1f = %.1f GiB (no calibration '
                'yet): OOM budget %.1f GiB, completion budget %.1f GiB with the %.0f GiB guard floor kept'
                % (UNCERTAINTY, world, rec['oom_budget_gib'], rec['completion_budget_gib'], floor))


# ---------------------------------------------------------------- admission
def balloon_state(host, lim):
    """The memory balloon as admission measures it, recorded in every admission record: present (a virtio balloon device),
    reported (the host reports its current size), size_gib, inflated (size above host_gate.balloon_kb_max), the
    host_gate.balloon_unreported setting when it decided, and the decision: ADMIT, REFUSE or NOT_VERIFIED (no measurement).
    A reported inflated size is refused whether or not a device was detected."""
    present, size = host.get('balloon_present'), host.get('balloon_now_gib')
    reported = type(size) in (int, float) and size == size and size >= 0
    kb_max = lim.get('host_gate.balloon_kb_max', 0)
    st = {'present': present, 'reported': reported, 'size_gib': round(size, 3) if reported else None, 'threshold_kb': kb_max,
          'inflated': (size * GIB / 1024 > kb_max) if reported else None, 'unreported_setting': None}
    if st['inflated']:   # a reported size decides first: a non-virtio or unbound balloon driver has no detected device
        return dict(st, decision='REFUSE', reason='the memory balloon is inflated: %.2f GiB now, above the policy\'s '
                    'host_gate.balloon_kb_max %s KiB%s' % (size, kb_max, '' if present else ' (no balloon device detected)'))
    if not isinstance(present, bool):
        return dict(st, decision=NOT_VERIFIED, reason='the host did not report whether it has a memory balloon device')
    if not present:
        return dict(st, decision='ADMIT', reason='no memory balloon device' + (' and none inflated (%.2f GiB now)' % size
                                                                              if reported else ''))
    if reported:
        return dict(st, decision='ADMIT', reason='the memory balloon is not inflated (%.2f GiB now): it takes nothing' % size)
    setting = lim.get('host_gate.balloon_unreported', 'refuse')
    st['unreported_setting'] = setting
    if setting == 'admit':
        return dict(st, decision='ADMIT', reason='the host does not report the memory balloon size; the policy\'s '
                    'host_gate.balloon_unreported is admit')
    return dict(st, decision='REFUSE', reason='the host does not report the memory balloon size, and the policy\'s '
                'host_gate.balloon_unreported is %s' % setting)


def admit(services, policy, store_root, host=None, requested_memory_mib=None, requested_cpu_milli=None, now=None):
    """Capacity verdict for a world of `services` services on this host now. Never raises.
    Beyond EXTRAPOLATION_FACTOR x the largest calibrated world the projection is at least the world's requested memory (the
    per-service model is not trusted outside its evidence). Requested CPU must fit the physical CPUs (counted once) less the
    measured idle overhead: there is no CPU usage evidence, so requests are the conservative bound."""
    host = host or probe()
    lim = safety_policy.effective_limits(policy)['limits']
    floor = float(lim.get('guard.floors.mem_available_min_gib', 4))
    per, reserve, ev = model(effective_calibration(store_root))
    balloon = balloon_state(host, lim)
    rec = {'schema': SCHEMA, 'services': services, 'host': host, 'guard_floor_gib': floor, 'model': ev, 'balloon': balloon}
    if balloon['decision'] == 'REFUSE':
        return dict(rec, status=REFUSED, reason=balloon['reason'])
    if balloon['decision'] != 'ADMIT':
        return dict(rec, status=NOT_VERIFIED, reason='admission needs a measured host: %s' % balloon['reason'])
    if per is None and not has_history(store_root):
        try:
            return _admit_first_world(rec, services, policy, store_root, host, lim, floor, requested_memory_mib,
                                      requested_cpu_milli, now)
        except Exception as e:   # noqa: BLE001 - admit never raises, and a first-world check that cannot run admits nothing
            return dict(rec, status=NOT_VERIFIED, reason='first-world admission could not be evaluated: %s: %s' % (type(e).__name__, e))
    if per is None:
        return dict(rec, status=NOT_VERIFIED, reason='no calibration evidence for this host: capacity cannot be admitted '
                    '(record one with host_capacity.derive_from_guard_ledger from a completed episode)')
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
        return dict(rec, status=REFUSED, risk='BALLOON_ABORT_RISK',
                    reason='a balloon excursion like the recorded %.1f GiB would take MemAvailable below the %.0f GiB guard '
                           'floor with this world (projected %.1f GiB): the guard would abort it. Choose a smaller world, '
                           'free host memory or use a VM without memory ballooning' % (reserve, floor, world))
    return dict(rec, status=VERIFIED, reason='projected world %.1f GiB fits: OOM budget %.1f GiB, completion budget %.1f GiB '
                '(guard floor %.0f GiB and balloon reserve %.1f GiB kept)' % (world, rec['oom_budget_gib'],
                                                                        rec['completion_budget_gib'], floor, reserve))


# The largest world a run profile generates is large-dense (120-200 services); the search goes well past it, so a host
# that admits a 200-service world is reported as such and never capped at the search bound.
MAX_SERVICES_SEARCH = 512


def max_services(policy, store_root, host=None):
    """The largest service count admit() would accept now (0 when none, MAX_SERVICES_SEARCH at most), for the planner's
    explanations."""
    host = host or probe()
    best = 0
    for n in range(1, MAX_SERVICES_SEARCH + 1):
        if admit(n, policy, store_root, host=host)['status'] != VERIFIED:
            break
        best = n
    return best


def host_gate(policy, probe_fn=probe, sleep=time.sleep, clock=time.monotonic, on_wait=None):
    """The V1 host gate on the physical host, using the adopted policy's host_gate values: balloon <= balloon_kb_max,
    MemAvailable and disk above their floors, settled for settle_min_samples samples spanning settle_s, polled every
    poll_s, waiting at most max_hold_s. Returns VERIFIED with the samples, or REFUSED with the last reason. A balloon whose
    size the host does not report never settles by waiting: host_gate.balloon_unreported decides at once (balloon_state)."""
    lim = safety_policy.effective_limits(policy)['limits']
    g = lambda k, d: lim.get('host_gate.' + k, d)   # noqa: E731
    bmax, mem_min, disk_min = g('balloon_kb_max', 0), g('mem_available_min_gib', 25), g('disk_free_min_gib', 36)
    settle_s, need, poll, hold = g('settle_s', 120), int(g('settle_min_samples', 3)), g('poll_s', 30), g('max_hold_s', 1800)
    t0, clean, samples = clock(), [], []
    while True:
        h = probe_fn()
        why, b = [], balloon_state(h, lim)
        if b['present'] and not b['reported']:
            if b['decision'] != 'ADMIT':
                return {'status': REFUSED, 'samples': samples + [dict(h, clean=False, reasons=[b['reason']])],
                        'waited_s': round(clock() - t0, 1), 'balloon': b, 'reason': 'host gate: %s' % b['reason']}
        elif (h['balloon_now_gib'] or 0.0) * GIB / 1024 > bmax:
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
    """Print the host probe and the capacity model of a store (read-only)."""
    import sys
    argv = sys.argv[1:] if argv is None else argv
    store = argv[0] if argv else None
    out = {'host': probe()}
    if store:
        out['model'] = model(effective_calibration(store))[2]
        out['has_history'] = has_history(store)
    print(json.dumps(out, indent=1, sort_keys=True, default=str))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
