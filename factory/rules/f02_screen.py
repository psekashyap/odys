"""F02 (F-SERVICE-LATENCY) traffic screen, with no records and no approvals (rule F02-MTA-1, layer L2).

The hazard: a latency fault on a service multiplies the internal request rate of its callers (retries, fan-out). F02-MTA-1
admits an injection only when the episode's own healthy baseline, amplified by the worst amplification seen and a stress
factor, stays under the guard's internal-rate ceiling:

    B x A x stress < ceiling_rps
    B       median guard internal_http_rps of the RUNNING ticks in [t_inject - 120 s, t_inject - 15 s] of THIS episode,
            measured by the executor immediately before it injects (arena-gate factory-run, the pre-injection gate);
    A       max(a_floor 6.43, the largest amplification recorded for an earlier F02 episode of the same build on the same
            cluster), raise-only. A = 6.43 floor until a measured value exists (the measurement is below);
    stress  1.25 (the registered floor; never lowered);
    ceiling the compiled guard internal ceiling (300 rps), never raised.

Why this keeps the rule's intent without a record or an approval: B already comes from the episode's own baseline, so the
only parameter that needed evidence is A. Instead of an operator-adopted bootstrap lane (5 lane episodes at the V1 floor,
then a human lift), A is the V1 floor, the largest amplification ever sealed (6.43), until a measured value exists for
this build on this cluster (amplification(), cached per build and cluster under the store; a higher value only tightens
the screen, nothing lowers A).

The measurement (measure(), record_episode()): after every F02 episode factory_episode.run reads the SEALED stage and
records amp = the guard ledger's peak RUNNING internal_http_rps over [fault applied, fault removed + 2 guard intervals]
divided by B, the baseline the executor itself measured and screened with (the episode manifest's pre_injection_gate
record). Only a plain F02 E2 run that the screen admitted, with exactly one latency fault journal that was applied and
removed, is measured; anything missing, ambiguous or changed after the seal records nothing. The record is data from
this build on this cluster, not an approval. A breaching guard tick is not handled here: the guard aborts the episode and
the cleanup runs, as for every family.

The executor does the decision (it refuses the injection, the episode ends TRAFFIC_ADMISSION_REFUSED with no fault). The
planner stages the gate file (gate()); admission checks that it is staged and sound (admission_causes()).
"""
import datetime
import glob
import json
import os
import re

from .. import common, executor_config as ec

RULE_ID = 'F02-MTA-1'
FAMILY = 'F02'
ACTUATOR = 'F-SERVICE-LATENCY'
A_FLOOR = ec.GATE_AMPLIFICATION_FLOOR      # 6.43, the sealed maximum amp of the 5 V1 F02 E2 stages (lr-d2-p58)
STRESS = ec.GATE_STRESS_FLOOR              # 1.25
CEILING_RPS = 300.0                        # guardbridge Ceilings internal_http_rps_max
GATE_FILE = ec.GATE_FILE
OBS_SCHEMA = common.schema('f02-amplification')
_SAFE = re.compile(r'[^A-Za-z0-9._-]')
# scenario identities (unchanged from the historical Path A route, so sealed evidence and the evaluators keep reading them):
# F02 runs as the ordinary E2 behind the run-level gate; DC-1 v2 is the E4/v11 chain F02 > F01 behind the same gate
SCENARIO_IDENTITY = 'V2-F02:E2/v1'
KEY_FAMILY = 'F02A'                       # planner candidate keys f02a.N
NON_COMPARABLE_WITH = ('V2-F02:E2v8/v1',)
DC1_KEY = 'DC-1v2'
DC1_ID = 'V2-DC-1:F02>F01/v2'
DC1_SUPERSEDES = 'V2-DC-1:F02>F01/v1'
REMOVAL_TAIL_TICKS = 2                    # the fault window ends 2 guard intervals after removal (as f02_mta1 defines amp)
DEFAULT_INTERVAL_S = 15.0                 # the guard interval when the ledger does not state one


def cache_dir(store_root, build_id, cluster_uid):
    """<store>/f02-screen/<build id>/<cluster uid>/: the measured amplifications of one build on one cluster."""
    return os.path.join(store_root, 'f02-screen', _SAFE.sub('_', str(build_id))[:80], _SAFE.sub('_', str(cluster_uid))[:80])


def observations(store_root, build_id, cluster_uid):
    out = []
    d = cache_dir(store_root, build_id, cluster_uid)
    for n in sorted(os.listdir(d)) if os.path.isdir(d) else ():
        if not n.endswith('.json'):
            continue
        try:
            rec = common.read_json(os.path.join(d, n))
        except (OSError, ValueError):
            continue
        amp = rec.get('amplification') if isinstance(rec, dict) else None
        if rec.get('schema') == OBS_SCHEMA and common.verify_stamp(rec) and isinstance(amp, (int, float)) \
                and not isinstance(amp, bool) and amp > 0:
            out.append(rec)
    return out


def amplification(store_root, build_id, cluster_uid):
    """A = max(A_FLOOR, every amplification this build measured on this cluster), rounded up to 0.001 (raise-only)."""
    amps = [o['amplification'] for o in observations(store_root, build_id, cluster_uid)]
    a = max([A_FLOOR] + amps)
    return float('%.3f' % (int(a * 1000 + 0.999999) / 1000.0))


def record(store_root, build_id, cluster_uid, episode_id, amp, source):
    """Write one measured amplification of a finished F02 episode (write-once). It can only raise A for later episodes."""
    if not (isinstance(amp, (int, float)) and not isinstance(amp, bool) and amp > 0):
        return None
    d = cache_dir(store_root, build_id, cluster_uid)
    os.makedirs(d, exist_ok=True)
    path = os.path.join(d, '%s.json' % _SAFE.sub('_', str(episode_id))[:80])
    if os.path.lexists(path):
        return path
    common.write_once(path, common.stamp({'schema': OBS_SCHEMA, 'rule_id': RULE_ID, 'build_id': build_id,
                                          'cluster_uid': cluster_uid, 'episode_id': episode_id, 'amplification': float(amp),
                                          'source': source, 'at': common.utcnow()}))
    return path


def _instant(s):
    """An RFC 3339 UTC instant (up to nanoseconds) as epoch seconds, or None."""
    m = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|\+00:00)', str(s))
    if not m:
        return None
    t = datetime.datetime.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    return t + (int(m.group(2).ljust(9, '0')) / 1e9 if m.group(2) else 0.0)


def _rate(v):
    return float(v) if isinstance(v, (int, float)) and not isinstance(v, bool) and v >= 0 else None


def measure(run_dir, episode_id):
    """(observation, problems) of one finished F02 episode, read-only from its sealed stage <run_dir>/state:
    B = the executor's own pre-injection baseline (run/dataset/<episode>.json pre_injection_gate.record baseline_median_rps
    of an admitted plain E2 screen), the fault window [applied_at, removed_at + REMOVAL_TAIL_TICKS guard intervals] of the one
    latency fault journal (run/journal/*/F-SERVICE-LATENCY.json), and the peak RUNNING guard internal_http_rps in that window
    (GUARD-LEDGER.jsonl). observation is None whenever problems is not empty. Never raises."""
    from ..evaluator import seal as sealmod
    st = os.path.join(run_dir, 'state')
    try:
        chk = sealmod.verify_structure(st, full=True)
        if not chk['ok']:
            return None, ['the stage is not sealed or changed after its seal: %s' % '; '.join(chk['problems'][:3])]
        man = common.read_json(os.path.join(st, 'run', 'dataset', '%s.json' % episode_id))
        rec = ((man or {}).get('pre_injection_gate') or {}).get('record') or {}
        b, why = _rate(rec.get('baseline_median_rps')), []
        if rec.get('verdict') != 'SCREEN_ADMITTED':
            why.append('the pre-injection screen did not admit the injection (%s)' % rec.get('verdict'))
        if rec.get('retry_bound'):
            why.append('a compound gate (K = %r) is not a plain F02 amplification' % rec.get('retry_bound'))
        if not b:
            why.append('no positive baseline B in the screen record (%r)' % rec.get('baseline_median_rps'))
        jps = glob.glob(os.path.join(st, 'run', 'journal', '*', ACTUATOR + '.json'))
        j = common.read_json(jps[0]) if len(jps) == 1 else {}
        applied, removed = _instant(j.get('applied_at')), _instant(j.get('removed_at'))
        if len(jps) != 1:
            why.append('%d %s fault journals (exactly one)' % (len(jps), ACTUATOR))
        elif j.get('actuation') != 'APPLIED' or applied is None or removed is None:
            why.append('the latency fault was not applied and removed (%s, %r, %r)' % (
                j.get('actuation'), j.get('applied_at'), j.get('removed_at')))
        if why:
            return None, why
        interval, ticks = DEFAULT_INTERVAL_S, []
        with open(os.path.join(st, 'GUARD-LEDGER.jsonl')) as f:
            for line in f:
                e = json.loads(line) if line.strip() else {}
                d = e.get('data') or {}
                if e.get('stage') == 'GUARD_STARTED' and _rate(d.get('interval_s')):
                    interval = float(d['interval_s'])
                if e.get('stage') == 'TICK' and d.get('phase') == 'RUNNING':
                    v = _rate(((d.get('observed') or {}).get('metrics') or {}).get('internal_http_rps'))
                    t = _instant(e.get('at'))
                    if v is not None and t is not None:
                        ticks.append((t, v))
        tail = REMOVAL_TAIL_TICKS * interval
        window = [v for t, v in ticks if applied <= t <= removed + tail]
        if not window:
            return None, ['no RUNNING guard tick in the fault window']
        peak = max(window)
        return {'episode_id': episode_id, 'baseline_rps': b, 'fault_window_max_rps': peak, 'amplification': peak / b,
                'window': {'applied_at': j['applied_at'], 'removed_at': j['removed_at'], 'tail_s': tail},
                'ticks_in_window': len(window), 'stage_seal_sha256': chk['manifest_sha256']}, []
    except (OSError, ValueError, TypeError, AttributeError) as e:
        return None, ['the stage evidence is unreadable: %s' % e]


def record_episode(store_root, build_id, cluster_uid, run_dir, episode_id):
    """Measure one finished F02 episode (measure()) and record its amplification for this build on this cluster (record()),
    so later F02 plans use A = max(floor, measured). {'status': RECORDED | NOT_MEASURED, 'amplification', 'path', 'problems',
    'a_now'}. Never raises: a finished run is never masked by its measurement."""
    obs, why = measure(run_dir, episode_id)
    out = {'status': 'NOT_MEASURED', 'amplification': None, 'path': None, 'problems': why}
    if obs is not None:
        src = dict({k: v for k, v in obs.items() if k != 'episode_id'}, kind='measured', run_dir=os.path.abspath(run_dir))
        try:
            path = record(store_root, build_id, cluster_uid, episode_id, obs['amplification'], src)
        except (OSError, ValueError) as e:
            path, out['problems'] = None, ['not recorded: %s' % e]
        if path:
            out.update(status='RECORDED', amplification=obs['amplification'], path=path)
    try:
        out['a_now'] = amplification(store_root, build_id, cluster_uid)
    except (OSError, ValueError):
        out['a_now'] = None
    return out


def gate(store_root, build_id, cluster_uid):
    """The canonical pre-injection gate document for the next F02 episode of this build on this cluster."""
    return ec.pre_injection_gate({'amplification': amplification(store_root, build_id, cluster_uid), 'stress': STRESS,
                                  'ceiling_rps': CEILING_RPS})


def write_gate(out_dir, doc):
    """Write the gate document `doc` (gate()) as GATE_FILE into out_dir (write-once); returns {'path', 'sha256', 'gate'}."""
    path = os.path.join(out_dir, GATE_FILE)
    os.makedirs(out_dir, exist_ok=True)
    return {'path': path, 'sha256': ec.write_gate(path, doc), 'gate': doc}


def admission_inputs(plan):
    """What admission needs for an F02 step: the gate file the plan staged (path and pin), from the plan itself."""
    files = ((plan or {}).get('experiment') or {}).get('files') or {}
    return {'gate': files.get(GATE_FILE)}


def admission_causes(step, inputs, store=None, approved_root=None):
    """[(class, check, detail)] for an F02 step: refused unless the plan stages a sound pre-injection gate."""
    sid = step.get('step_id', '?')
    ref = (inputs or {}).get('gate') if isinstance(inputs, dict) else None
    if not isinstance(ref, dict) or not ref.get('path'):
        return [('INADMISSIBLE', sid + '.F02-MTA-1.gate', 'F02 runs only behind the pre-injection traffic gate (B x A x stress '
                 '< ceiling, measured by the executor before injection); the plan stages no %s' % GATE_FILE)]
    doc, why = ec.verify_gate_file(ref['path'], ref.get('sha256'))
    out = [('INADMISSIBLE', sid + '.F02-MTA-1.gate', w) for w in why]
    if doc is not None and doc['ceiling_rps'] > CEILING_RPS + 1e-9:
        out.append(('INADMISSIBLE', sid + '.F02-MTA-1.ceiling', 'gate ceiling %g exceeds the guard ceiling %g' % (doc['ceiling_rps'], CEILING_RPS)))
    return out


def projection(rps, scenario='E2', retry_bound=0):
    """What the planner projects the executor will run under the gate."""
    return {'scenario_identity': DC1_ID if scenario == 'E4/v11' else SCENARIO_IDENTITY, 'executor_token': scenario,
            'scenario_version': 11 if scenario == 'E4/v11' else 5, 'front_door': {'mechanism': 'steady', 'judged_rps': rps},
            'gate_schema': ec.GATE_SCHEMA, 'retry_bound': retry_bound,
            'timeline_s': {'E2': 1560, 'E4/v11': 1680}[scenario], 'cleanup_s': 300}   # 22 min window + grace + recovery observation


def _is_int(v):
    return isinstance(v, int) and not isinstance(v, bool)


def dc1_presign(baseline_rps, retry_bound, screen):
    """DC-1 v2 selection pre-sign: B_pred x A x K x stress < ceiling with the gate's own A / stress / ceiling. (record,
    problems). It only narrows selection; the executor's gate re-checks on the measured B."""
    why = []
    if not isinstance(baseline_rps, (int, float)) or isinstance(baseline_rps, bool) or not baseline_rps >= 0:
        why.append('no predicted baseline internal rate')
    if not _is_int(retry_bound) or retry_bound < 1:
        why.append('the failure-retry bound K %r is not an integer >= 1' % (retry_bound,))
    if not isinstance(screen, dict):
        why.append('no screen')
    if why:
        return None, why
    proj = float(baseline_rps) * screen['amplification'] * retry_bound * screen['stress']
    rec = {'baseline_internal_rps': float(baseline_rps), 'retry_bound': retry_bound, 'amplification': screen['amplification'],
           'stress': screen['stress'], 'ceiling_rps': screen['ceiling_rps'], 'projected_rps': round(proj, 6),
           'rule': 'B_pred x A x K x stress < ceiling (the executor gate re-checks on the measured B)'}
    if not proj < screen['ceiling_rps']:
        why.append('B_pred %.3f x A %.3f x K %d x stress %.3f = %.3f >= ceiling %.1f rps' % (
            baseline_rps, screen['amplification'], retry_bound, screen['stress'], proj, screen['ceiling_rps']))
    return rec, why


def dc1_world_record(rec):
    """The factory-plan record subset the DC-1 v2 retry bound and queue-consumer exclusion read (bound into the spec)."""
    a = (rec or {}).get('amplification') or {}
    return {'amplification': {k: a.get(k) for k in ('world_edges', 'calls', 'queue_links', 'traffic_entries', 'http_multiplicity')}}


def describe(store_root, build_id, cluster_uid):
    """A plain-text line for `odys status`."""
    n = len(observations(store_root, build_id, cluster_uid))
    return 'F02 screen: A = %.3f (floor %.2f, %d measured episode(s) of this build on this cluster), stress %.2f, ceiling %g rps' % (
        amplification(store_root, build_id, cluster_uid), A_FLOOR, n, STRESS, CEILING_RPS)


if __name__ == '__main__':
    import sys
    a = sys.argv[1:]
    if len(a) != 3:
        print('usage: f02_screen.py STORE BUILD_ID CLUSTER_UID', file=sys.stderr)
        sys.exit(64)
    print(json.dumps(gate(*a), indent=1, sort_keys=True))
