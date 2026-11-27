"""lr_queue_effect_evidence.py (C13, schema lr-queue-effect-evidence.v1): measured fault-effect evidence of one sealed F07 / F08 E2
stage, offline, stdlib only, read-only.

  lr_queue_effect_evidence.py <stage-dir> <q01-record.json> [--out <file>]

<stage-dir> is a sealed CONTROLLED_FAULT episode directory (episodes/P00000N: plan/targets.json, run/journal/<episode>/<fault>.json,
prometheus-export/). It decides, from recorded evidence only, whether the fault produced the queue effect the family stands for, and
why not. It never changes, re-runs or re-judges a Q01 / DQ / admission verdict: it is an additional C13 admission precondition for
F07 / F08 (a FAIL or MISSING keeps the episode NOT_LOCAL_RESEARCH_TRAINABLE; a PASS admits nothing by itself), and, run on a C12
episode, it is analysis only.
Exit 0 PASS, 4 FAIL or MISSING (verdict in the JSON), 1 error, 2 usage.

F07 F-KAFKA-CONSUMER-SLOWDOWN (fetch pause) requires the C13 runtime's broker-side offset series queue_kafka_partition_offset
(arena/internal/queue/kafka_offsets.go; C12 does not record them: K1 is MISSING on every C12 episode):
  K0 IDENTITY        target kind kafka with a plain topic (plan/targets.json), journal F-KAFKA-CONSUMER-SLOWDOWN APPLIED and removed,
                     params.partition -1 (whole topic) or N >= 0
  K1 OFFSETS         log_end and position series of the target (service, queue slot) cover [applied - 30 s, removed + D] with no
                     gap > telemetry.max_gap_seconds
  K2 PARTITIONS      one partition set throughout; a partition-scoped pause names a partition of it
  K3 PAUSE_HELD      on the paused partitions, between applied + PAUSE_SETTLE_S and removed, the group position advanced by at most
                     max(PAUSE_SLACK_RECORDS, PAUSE_SLACK_FRACTION x the log-end advance): the consumer did not consume
  K4 PRODUCTION      the log-end advance on the paused partitions over the same interval is >= the Q01 criterion G: the backlog is
                     real production that the paused consumer owes, not a stale or reset offset
  K5 LAG_CONSISTENT  at >= LAG_AGREE_FRACTION of the queue_depth samples of the target in [applied, removed], queue_depth agrees with
                     sum(log_end - position) within 1 + measured production rate x 2 x 5 s (the two 5 s sample grids)
  K6 EFFECT          offsets-derived lag growth max(lag over X) - max(lag over B) >= G, X = [applied + 15 s, removed], B = the 120 s
                     before applied - 180 s ... applied (pre-fault)
  K7 CATCH_UP        after the removal the position reaches the log end of the removal instant on every paused partition, and the
                     lag is <= max(lag over B) + ceiling, by removal + D (D = queue_drain.drain_seconds, else the RJ offset)
F08 F-RABBIT-CONSUMER-SLOWDOWN (handler delay) uses series C12 already records (queue_consume_duration_seconds_{sum,count},
queue_depth):
  R0 IDENTITY        target kind rabbitmq, journal F-RABBIT-CONSUMER-SLOWDOWN APPLIED and removed, params.delay_ms > 0
  R1 HANDLER_DELAY   mean handler time over X >= HANDLER_FRACTION x delay; over B < HANDLER_FRACTION x delay
  R2 THROTTLED       consumed rate over X <= CAPACITY_SLACK x concurrency / mean handler time over X
  R3 ARRIVAL         measured arrival rate over X, (consumed + depth increase) / |X|, exceeds the measured consumed rate by enough
                     for G: (lam - mu) x |X| >= G; otherwise INSUFFICIENT_ARRIVAL (lr-d2-p03: 0.445/s against 0.445/s consumed)
  R4 EFFECT          max(depth over X) - max(depth over B) >= G (the Q01-EFFECT metric, recomputed)
  R5 DRAIN           depth <= max(depth over B) + ceiling by removal + D
Constants are fixed here before any C13 outcome exists.
"""
import datetime, glob, json, math, os, re, sys

SCHEMA = 'lr-queue-effect-evidence.v1'
PAUSE_SETTLE_S = 5.0          # a record taken before the pause may still complete (one export step)
PAUSE_SLACK_RECORDS = 2       # in-flight record + the one fetched before the pause took effect
PAUSE_SLACK_FRACTION = 0.05
LAG_AGREE_FRACTION = 0.9
HANDLER_FRACTION = 0.9
CAPACITY_SLACK = 1.1
EFFECT_OFFSET_S = 15.0        # Q01 effect_window start_offset_seconds (families.*.effect_window)
BASELINE_S = 120.0            # contracts.harness_baseline_seconds
PRE_S = 180.0                 # Q01 timing.pre_injection_seconds
COVER_BEFORE_S = 30.0


def parse_ts(s):
    m = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?Z', s or '')
    if not m:
        raise ValueError('not an RFC 3339 UTC instant: %r' % s)
    t = datetime.datetime.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    return t + (float('0' + m.group(2)) if m.group(2) else 0.0)


def series(export, name, **labels):
    p = os.path.join(export, name + '.json')
    if not os.path.isfile(p):
        return []
    d = json.load(open(p))
    out = []
    for s in d['data']['result']:
        if all(s['metric'].get(k) == v for k, v in labels.items()):
            out.append((s['metric'], [(float(t), float(v)) for t, v in s['values']]))
    return out


def at_or_before(vals, t):
    v = [x for x in vals if x[0] <= t]
    return v[-1] if v else None


def first_at_or_after(vals, t):
    v = [x for x in vals if x[0] >= t]
    return v[0] if v else None


def window(vals, a, b):
    return [x for x in vals if a <= x[0] <= b]


def max_gap(vals, a, b):
    pts = sorted({a, b} | {t for t, _ in vals if a <= t <= b})
    return max((y - x for x, y in zip(pts, pts[1:])), default=b - a)


class Result:
    def __init__(self):
        self.rules = []

    def put(self, rid, status, detail, **values):
        self.rules.append({'id': rid, 'status': status, 'detail': detail, 'values': values})
        return status == 'PASS'

    def verdict(self):
        st = {r['status'] for r in self.rules}
        return 'MISSING' if 'MISSING' in st and 'FAIL' not in st else ('FAIL' if 'FAIL' in st else 'PASS')


def load_stage(stage):
    tg = json.load(open(os.path.join(stage, 'plan', 'targets.json')))
    faults = tg['episode']['faults']
    if len(faults) != 1:
        raise ValueError('expected exactly one episode fault, got %s' % sorted(faults))
    fid, f = next(iter(faults.items()))
    target = tg['targets'][f['ref']]
    js = glob.glob(os.path.join(stage, 'run', 'journal', '*', fid + '.json'))
    if len(js) != 1:
        raise ValueError('expected one journal record for %s, got %d' % (fid, len(js)))
    return fid, f, target, json.load(open(js[0]))


def evaluate(stage, q01):
    fid, f, target, j = load_stage(stage)
    if fid not in ('F-KAFKA-CONSUMER-SLOWDOWN', 'F-RABBIT-CONSUMER-SLOWDOWN'):
        raise ValueError('%s is not a queue-slowdown family' % fid)
    export = os.path.join(stage, 'prometheus-export')
    fam = (q01.get('families') or {}).get(fid)
    if fam is None:
        raise ValueError('%s has no Q01 family record' % fid)
    G = [x for x in fam['effect'] if x['metric'] == 'slot_queue_depth_growth'][0]['value']
    ceiling = [x for x in fam['recovery'] if x['metric'] == 'slot_queue_depth_growth'][0]['value']
    D = float((q01.get('queue_drain') or {}).get('drain_seconds') or q01['recovery_observation']['start_offset_seconds'])
    gap = float(q01['telemetry']['max_gap_seconds'])
    svc, slot = f['service'], f['slot']
    r = Result()
    applied = parse_ts(j.get('applied_at')) if j.get('applied_at') else None
    removed = parse_ts(j.get('removed_at')) if j.get('removed_at') else None
    doc = {'schema': SCHEMA, 'stage': os.path.abspath(stage), 'fault_id': fid, 'service': svc, 'queue_slot': slot, 'criterion': G,
           'ceiling': ceiling, 'drain_s': D, 'applied_at': j.get('applied_at'), 'removed_at': j.get('removed_at')}
    ident_ok = j.get('fault_id') == fid and j.get('actuation') == 'APPLIED' and applied is not None and removed is not None and removed > applied
    X = (applied + EFFECT_OFFSET_S, removed) if ident_ok else None
    B = (applied - PRE_S - BASELINE_S, applied) if ident_ok else None
    depth = series(export, 'queue_depth', service=svc, queue_slot=slot)
    dvals = depth[0][1] if len(depth) == 1 else []
    if fid == 'F-KAFKA-CONSUMER-SLOWDOWN':
        part = (f.get('params') or {}).get('partition')
        topic = target.get('topic') or ''
        ok0 = ident_ok and target.get('kind') == 'kafka' and re.fullmatch(r'[A-Za-z0-9._-]{1,249}', topic) is not None and isinstance(part, int) and part >= -1
        r.put('K0', 'PASS' if ok0 else 'FAIL', 'kafka target topic %r, partition %r, journal %s %s..%s' % (topic, part, j.get('actuation'), j.get('applied_at'), j.get('removed_at')))
        if not ok0:
            doc.update(rules=r.rules, verdict=r.verdict())
            return doc
        off = series(export, 'queue_kafka_partition_offset', service=svc, queue_slot=slot)
        by = {}
        for m, vals in off:
            by.setdefault(int(m['partition']), {})[m['offset']] = vals
        need = (applied - COVER_BEFORE_S, removed + D)
        cover = by and all(k in by[p] and window(by[p][k], *need) and max_gap(by[p][k], *need) <= gap for p in by for k in ('log_end', 'position'))
        if not r.put('K1', 'PASS' if cover else 'MISSING', ('broker offsets of %s/%s cover [applied - %gs, removed + %gs]' % (svc, slot, COVER_BEFORE_S, D)) if cover else
                     'no complete queue_kafka_partition_offset evidence for %s/%s over [applied - %gs, removed + %gs] (C12 runtimes do not record it)'
                     % (svc, slot, COVER_BEFORE_S, D), partitions=sorted(by)):
            doc.update(rules=r.rules, verdict=r.verdict())
            return doc
        parts = sorted(by)
        stamps = [{t for t, _ in by[p]['log_end'] if need[0] <= t <= need[1]} for p in parts]
        ok2 = all(s == stamps[0] for s in stamps) and (part == -1 or part in parts)
        if not r.put('K2', 'PASS' if ok2 else 'FAIL', 'partitions %s sampled together; paused scope %s' % (parts, 'whole topic' if part == -1 else part)):
            doc.update(rules=r.rules, verdict=r.verdict())
            return doc
        paused = parts if part == -1 else [part]
        a, b = applied + PAUSE_SETTLE_S, removed
        adv_pos = adv_end = 0.0
        for p in paused:
            p0, p1 = first_at_or_after(by[p]['position'], a), at_or_before(by[p]['position'], b)
            e0, e1 = first_at_or_after(by[p]['log_end'], a), at_or_before(by[p]['log_end'], b)
            if not (p0 and p1 and e0 and e1) or p1[0] <= p0[0]:
                r.put('K3', 'MISSING', 'partition %d has no two offset samples inside the pause' % p)
                doc.update(rules=r.rules, verdict=r.verdict())
                return doc
            adv_pos += p1[1] - p0[1]
            adv_end += e1[1] - e0[1]
        slack = max(PAUSE_SLACK_RECORDS, PAUSE_SLACK_FRACTION * adv_end)
        r.put('K3', 'PASS' if adv_pos <= slack else 'FAIL', 'position advanced %g records while paused (<= %g allowed); log end advanced %g' % (adv_pos, slack, adv_end),
              position_advance=adv_pos, log_end_advance=adv_end)
        r.put('K4', 'PASS' if adv_end >= G else 'FAIL', 'production during the pause %g records against >= %g (Q01 criterion)' % (adv_end, G), log_end_advance=adv_end)

        def lag_at(t):
            tot = 0.0
            for p in parts:
                e, q = at_or_before(by[p]['log_end'], t), at_or_before(by[p]['position'], t)
                if e is None or q is None:
                    return None
                tot += e[1] - q[1]
            return tot
        rate = adv_end / max(1.0, b - a)
        tol = 1 + math.ceil(rate * 10.0)
        pts = [(t, v, lag_at(t)) for t, v in window(dvals, applied, removed)]
        pts = [x for x in pts if x[2] is not None]
        agree = [x for x in pts if abs(x[1] - x[2]) <= tol]
        frac = len(agree) / len(pts) if pts else 0.0
        r.put('K5', 'PASS' if pts and frac >= LAG_AGREE_FRACTION else ('MISSING' if not pts else 'FAIL'),
              'queue_depth agrees with sum(log_end - position) within %d at %d of %d samples (>= %g needed)' % (tol, len(agree), len(pts), LAG_AGREE_FRACTION),
              agree_fraction=frac, tolerance=tol)
        grid = sorted({t for p in parts for t, _ in by[p]['log_end']})
        lx = [lag_at(t) for t in grid if X[0] <= t <= X[1]]
        lb = [lag_at(t) for t in grid if B[0] <= t <= B[1]]
        lx, lb = [v for v in lx if v is not None], [v for v in lb if v is not None]
        if not lx or not lb:
            r.put('K6', 'MISSING', 'no offset-derived lag in the effect or baseline window')
        else:
            growth = max(lx) - max(lb)
            r.put('K6', 'PASS' if growth >= G else 'FAIL', 'offset-derived lag growth %g against >= %g' % (growth, G), growth=growth, baseline_max=max(lb))
            ok7 = True
            for p in paused:
                end_at_removal = at_or_before(by[p]['log_end'], removed)
                caught = [x for x in by[p]['position'] if removed < x[0] <= removed + D and x[1] >= end_at_removal[1]] if end_at_removal else []
                ok7 &= bool(caught)
            lj = [lag_at(t) for t in grid if removed + D <= t <= removed + D + 5.0]
            lj = [v for v in lj if v is not None]
            ok7 &= bool(lj) and lj[0] <= max(lb) + ceiling
            r.put('K7', 'PASS' if ok7 else 'FAIL', 'the group consumed every record produced during the pause and the lag is <= %g + %g by removal + %gs (lag then %s)'
                  % (max(lb), ceiling, D, lj[0] if lj else None))
    elif fid == 'F-RABBIT-CONSUMER-SLOWDOWN':
        delay = float((f.get('params') or {}).get('delay_ms') or 0) / 1000.0
        ok0 = ident_ok and target.get('kind') == 'rabbitmq' and delay > 0 and len(depth) == 1
        r.put('R0', 'PASS' if ok0 else 'FAIL', 'rabbitmq target %s/%s, delay %gs, journal %s, %d queue_depth series' % (svc, slot, delay, j.get('actuation'), len(depth)))
        if not ok0:
            doc.update(rules=r.rules, verdict=r.verdict())
            return doc
        cnt = series(export, 'queue_consume_duration_seconds_count', service=svc, queue_slot=slot)
        sm = series(export, 'queue_consume_duration_seconds_sum', service=svc, queue_slot=slot)
        if len(cnt) != 1 or len(sm) != 1:
            r.put('R1', 'MISSING', 'no single consume-duration series for %s/%s' % (svc, slot))
            doc.update(rules=r.rules, verdict=r.verdict())
            return doc
        cv, sv = cnt[0][1], sm[0][1]

        def delta(vals, w):
            a, b = first_at_or_after(vals, w[0]), at_or_before(vals, w[1])
            return (b[1] - a[1], b[0] - a[0]) if a and b and b[0] > a[0] else (None, None)
        nX, tX = delta(cv, X)
        sX, _ = delta(sv, X)
        nB, _ = delta(cv, B)
        sB, _ = delta(sv, B)
        if not nX or not nB:
            r.put('R1', 'MISSING', 'no consumption in the effect or baseline window')
            doc.update(rules=r.rules, verdict=r.verdict())
            return doc
        hX, hB = sX / nX, sB / nB
        r.put('R1', 'PASS' if hX >= HANDLER_FRACTION * delay and hB < HANDLER_FRACTION * delay else 'FAIL',
              'mean handler time %.3fs under the fault (>= %.3fs), %.3fs in the baseline' % (hX, HANDLER_FRACTION * delay, hB), handler_s=hX, baseline_handler_s=hB)
        mu = nX / tX
        cap = 1.0 / hX
        r.put('R2', 'PASS' if mu <= CAPACITY_SLACK * cap else 'FAIL', 'consumed %.4f/s under the fault, capacity 1/handler %.4f/s' % (mu, cap), consumed_per_s=mu, capacity_per_s=cap)
        d0, d1 = at_or_before(dvals, X[0]), at_or_before(dvals, X[1])
        lam = (nX + ((d1[1] - d0[1]) if d0 and d1 else 0.0)) / tX
        need = G / (X[1] - X[0])
        ok3 = lam - mu >= need
        r.put('R3', 'PASS' if ok3 else 'FAIL', ('measured arrivals %.4f/s exceed consumption %.4f/s by %.4f/s (>= %.4f/s for %g in %gs)' if ok3 else
                                               'INSUFFICIENT_ARRIVAL: measured arrivals %.4f/s, consumption %.4f/s, excess %.4f/s < %.4f/s needed for %g in %gs')
              % (lam, mu, lam - mu, need, G, X[1] - X[0]), arrival_per_s=lam, consumed_per_s=mu)
        dx, db = window(dvals, *X), window(dvals, *B)
        if not dx or not db:
            r.put('R4', 'MISSING', 'no queue depth in the effect or baseline window')
        else:
            growth = max(v for _, v in dx) - max(v for _, v in db)
            r.put('R4', 'PASS' if growth >= G else 'FAIL', 'queue depth growth %g against >= %g' % (growth, G), growth=growth, baseline_max=max(v for _, v in db))
            dj = first_at_or_after(dvals, removed + D)
            r.put('R5', 'PASS' if dj and dj[1] <= max(v for _, v in db) + ceiling else 'FAIL', 'depth %s at removal + %gs against <= %g'
                  % (dj[1] if dj else None, D, max(v for _, v in db) + ceiling))
    else:
        raise ValueError('%s is not a queue-slowdown family' % fid)
    doc.update(rules=r.rules, verdict=r.verdict())
    return doc


def main(argv):
    args, out = [], None
    it = iter(argv)
    for a in it:
        if a == '--out':
            out = next(it)
        else:
            args.append(a)
    if len(args) != 2:
        print(__doc__)
        return 2
    try:
        doc = evaluate(args[0], json.load(open(args[1])))
    except (OSError, ValueError, KeyError, IndexError) as e:
        print(json.dumps({'schema': SCHEMA, 'verdict': 'ERROR', 'error': '%s: %s' % (type(e).__name__, e)}))
        return 1
    text = json.dumps(doc, indent=1, sort_keys=True) + '\n'
    if out:
        with open(out, 'x') as fh:
            fh.write(text)
    sys.stdout.write(text)
    return 0 if doc['verdict'] == 'PASS' else 4


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
