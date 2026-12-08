"""Bounded, read-only investigation: rounds of discriminating queries and Bayesian posterior updates with stated reasons.

Each round takes the LEADERS most probable non-UNKNOWN hypotheses and runs up to QUERIES_PER_ROUND not-yet-run queries
that can discriminate them (ranked by the posterior mass they bear on). Each query yields likelihood factors per
hypothesis; posteriors are renormalized over all hypotheses (UNKNOWN keeps factor 1, so it absorbs mass when evidence
contradicts every modelled cause). Termination:
  CONFIDENT             top posterior >= CONFIDENT_P and >= CONFIDENT_RATIO x the runner-up
  BUDGET_EXHAUSTED      the round or query budget is used up
  NO_FURTHER_QUERIES    no unrun query bears on the leaders
  INSUFFICIENT_EVIDENCE every query run so far returned no data, no hypothesis gained support, or the real wall-clock
                        budget ran out (that last case is reported in the non-sealed sidecar). A round whose queries all
                        return no data after informative rounds (streams absent from the view, e.g. a live view without
                        traces or logs) does not void the evidence already gathered: the investigation goes on.
The nominal clock (data cutoff + NOMINAL_COST_S per query) gives deterministic trace timestamps.
"""
import collections
import time

from . import queries
from .common import iso, r6

DEFAULT_BUDGET = {'max_rounds': 5, 'max_queries': 15, 'max_wall_s': 30.0}
QUERIES_PER_ROUND = 3
LEADERS = 3
CONFIDENT_P, CONFIDENT_RATIO = 0.85, 4.0
KIND_ORDER = {k: i for i, k in enumerate(('K8S_STATUS', 'METRIC_RANGE', 'TRACE_LOOKUP', 'LOG_SEARCH', 'TOPOLOGY',
                                          'MODEL_SCORE_LOOKUP'))}


class Evidence:
    """Global evidence registry (deterministic ids ev-001...)."""

    def __init__(self, view_sha, quality=None):
        self.view_sha = view_sha
        self.items = []
        self.quality = quality      # pointer -> evidence-quality note ('' when nothing to note)

    def add(self, kind, pointer, summary, source=None):
        eid = 'ev-%03d' % (len(self.items) + 1)
        if self.quality is not None and source is None:
            summary += self.quality(pointer)
        self.items.append({'evidence_id': eid, 'kind': kind, 'source_sha256': source or self.view_sha,
                           'json_pointer': pointer, 'summary': summary})
        return eid


def leaders(state, hyps, n=LEADERS):
    known = [h['hypothesis_id'] for h in hyps if h['mechanism'] != 'UNKNOWN']
    return sorted(known, key=lambda x: (-state[x], x))[:n]


def investigate(view, ctx, hyps, evidence, budget=None, clock=time.monotonic):
    budget = dict(DEFAULT_BUDGET, **(budget or {}))
    state = {h['hypothesis_id']: h['prior'] for h in hyps}
    qmap = collections.defaultdict(set)
    from .hypotheses import candidate_queries
    for h in hyps:
        for q in candidate_queries(h):
            qmap[q].add(h['hypothesis_id'])
    support, contra = collections.defaultdict(list), collections.defaultdict(list)
    why = collections.defaultdict(list)     # hid -> [(factor, reason, [evidence ids])]
    executed, rounds = set(), []
    nominal = ctx['t']
    n_q = 0
    # the score gate is consulted once whenever score records were offered (admitted or refused), so the telemetry
    # query plan does not depend on what the gate admits
    scores_pending = bool(ctx.get('offered', len(ctx['scores']) + len(ctx.get('rejected') or ())))
    msup, mcon = collections.defaultdict(list), collections.defaultdict(list)
    start = clock()
    wall_exceeded = False
    termination = None
    all_nodata = True       # every query run so far returned no data
    for rnum in range(1, budget['max_rounds'] + 1):
        if n_q >= budget['max_queries']:
            termination = 'BUDGET_EXHAUSTED'
            break
        if clock() - start > budget['max_wall_s']:
            termination, wall_exceeded = 'INSUFFICIENT_EVIDENCE', True
            break
        lead = leaders(state, hyps)
        cands = [(q, sum(state[h] for h in qmap[q] if h in lead)) for q in qmap if q not in executed and qmap[q] & set(lead)]
        if not cands and not scores_pending:
            termination = 'NO_FURTHER_QUERIES'
            break
        room = budget['max_queries'] - n_q
        pick = [q for q, _ in sorted(cands, key=lambda x: (-round(x[1], 9), KIND_ORDER[x[0][0]], x[0][1]))]
        pick = pick[:min(QUERIES_PER_ROUND, room)]
        if scores_pending and len(pick) < room:
            # model scores are consulted once, on top of the discriminating queries (they cannot discriminate)
            pick.append(('MODEL_SCORE_LOOKUP', 'scores:%d' % ctx.get('offered', len(ctx['scores']) +
                                                                     len(ctx.get('rejected') or ()))))
            scores_pending = False
        round_start = nominal
        qrecs, factors = [], collections.defaultdict(lambda: 1.0)
        r_reasons, r_evs = collections.defaultdict(list), collections.defaultdict(list)
        nodata = []
        for q in pick:
            if clock() - start > budget['max_wall_s']:
                wall_exceeded = True
                break
            executed.add(q)
            n_q += 1
            res = queries.run(view, ctx, q[0], q[1])
            nominal += queries.NOMINAL_COST_S[q[0]]
            ids = {e['key']: evidence.add(e['kind'], e['pointer'], e['summary'], e['source']) for e in res.evidence}
            for hid_, effs in sorted(res.effects.items()):
                for f, reason, keys in effs:
                    eids = [ids[k] for k in keys if k in ids]
                    factors[hid_] *= f
                    r_reasons[hid_].append('%s: %s (x%g)' % (q[0], reason, f))
                    r_evs[hid_] += eids
                    why[hid_].append((f, reason, eids))
                    (support if f > 1 else contra)[hid_].extend(eids)
            for hid_, side, k in res.citations:
                (msup if side == 'support' else mcon)[hid_].append(ids[k])
            purpose = sorted(qmap[q] & set(lead)) if q in qmap else list(lead)
            qrecs.append({'query_id': 'q-%02d' % n_q, 'kind': q[0], 'target': q[1], 'read_only': True,
                          'purpose_hypothesis_ids': purpose, 'result_sha256': res.result_sha256,
                          'result_summary': res.summary, 'evidence_ids': [ids[e['key']] for e in res.evidence]})
            nodata.append(res.nodata)
        if not qrecs:
            termination = 'INSUFFICIENT_EVIDENCE'
            break
        raw = {h: state[h] * factors[h] for h in state}
        z = sum(raw.values())
        new = {h: r6(v / z) for h, v in raw.items()}
        updates = []
        for h in hyps:
            x = h['hypothesis_id']
            if x in factors or abs(new[x] - state[x]) > 0:
                reason = '; '.join(r_reasons[x]) if x in r_reasons else \
                    'no direct evidence this round; renormalized after other hypotheses were updated'
                updates.append({'hypothesis_id': x, 'prior': state[x], 'posterior': new[x], 'reason': reason,
                                'evidence_ids': sorted(set(r_evs.get(x, [])))})
        state = new
        rounds.append({'round': rnum, 'started_at': iso(round_start), 'queries': qrecs, 'hypothesis_updates': updates})
        if wall_exceeded:
            termination = 'INSUFFICIENT_EVIDENCE'
            break
        all_nodata = all_nodata and all(nodata)
        if all_nodata:
            # every query so far returned no data: nothing is known (an all-NODATA round after informative ones only
            # means its streams are not in the view, e.g. a live view without traces or logs: it voids nothing)
            termination = 'INSUFFICIENT_EVIDENCE'
            break
        top = sorted(state.values(), reverse=True)
        if top[0] >= CONFIDENT_P and top[0] >= CONFIDENT_RATIO * (top[1] if len(top) > 1 else 0.0):
            termination = 'CONFIDENT'
            break
    else:
        termination = 'BUDGET_EXHAUSTED'
    if termination == 'NO_FURTHER_QUERIES' and not any(support.values()):
        termination = 'INSUFFICIENT_EVIDENCE'
    for x in list(support):
        both = set(support[x]) & set(contra.get(x, []))
        if both:
            support[x] = [e for e in support[x] if e not in both]
            contra[x] = [e for e in contra[x] if e not in both]
    return {'state': state, 'rounds': rounds, 'termination': termination, 'queries': n_q, 'ended_at': nominal,
            'support': {k: sorted(set(v)) for k, v in support.items()},
            'contra': {k: sorted(set(v)) for k, v in contra.items()}, 'why': dict(why), 'budget': budget,
            'wall_exceeded': wall_exceeded, 'wall_s': clock() - start,
            'model_support': {k: sorted(set(v)) for k, v in msup.items()},
            'model_contra': {k: sorted(set(v)) for k, v in mcon.items()}}
