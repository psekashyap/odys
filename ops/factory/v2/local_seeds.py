"""Seed management for the local environment: automatic allocation, explicit seeds, reservation and consumption (stdlib).

A user never chooses or tracks a seed to run an ordinary local experiment. This module allocates one, reserves it for
the running command, and records what became of it. It is not a second seed system: it is the Factory's seed stream
(planner.py, "the seed stream") kept in the local home instead of an operator store.

What is reused, unchanged:
- the derivation: seed = campaign.entry_seed(campaign id, key), with campaign id `odys-factory/<cluster uid prefix>/<scenario>`
  and key `<scenario>.<index>`. A seed is fixed by the cluster, the scenario and an index before any world exists, so
  it cannot depend on an outcome;
- the record: one append-only, hash-chained, fsync'd event log per stream, <home>/seeds/streams/<id>/STREAM.jsonl, with
  its checkpoint, written only under the store-wide seed lock (planner.seed_lock, flock);
- the reservation: a RESERVED event with the holder and a lease (process id, host, process start time);
- the consumption: planner.seed_go_problems and planner.record_go_consumption, the check and the write the Factory's
  runner GO performs. A local store that the Factory's planner later reads sees the same records.

The reservation contract, as the existing code defines it (planner._stream_pick, _lease_live):
- a reservation excludes other LIVE planners. It is a lease held by a process, not ownership of the seed;
- when the holding process is gone, its reservation is offered again. A plan-only command exits without consuming, so
  the next command is offered the same seed: this is the contract, not a defect. Nothing was started with it;
- what makes a seed run at most once is consumption: under the seed lock, the seed is refused if any record consumed it,
  and the CONSUMED event is written before anything is started. Two plans of one seed can never both run.

What this module adds for the local profile:
- allocation without the planner binary: the lowest index whose seed is neither consumed, retired nor held by a live
  reservation, in the regime and key range the planner uses for that scenario (stream_for). Nothing is judged here: the
  seed is a candidate. Whether its world can carry the scenario is decided when the world is planned, and the planner
  may then move on to a later index of the same stream;
- explicit seeds (`--seed N`): validated, reserved in a stream of their own, refused when already consumed unless the
  caller asks for a reproduction, which is then recorded as one and never as an independent sample;
- release with a stated consequence: a reservation released before anything was created is offered again; one released
  after a world existed is retired and never offered again.

A seed and the scenario it is paired with are evaluator-side facts: they identify the injected fault. Nothing here
writes into a Brain-safe view, and the plan records that carry them live under the local home, outside every view.
"""
import os
import time

from . import campaign as cm
from . import common, planner

SCHEMA = 'odys.local.seeds.v1'
REGIME = 'small_sparse'            # the world regime the Factory launches single scenarios in (planner.world_block)
FIRST_INDEX = 1
EXPLICIT_REGIME = 'explicit'       # the stream of seeds the user named; its indices only order the requests
SEED_MAX = 2 ** 63 - 1             # campaign.entry_seed yields 63-bit values; the executor reads an unsigned 64-bit integer
SCAN_LIMIT = 1 << 20               # indices examined by one allocation before it gives up (a full stream, or a defect)
DERIVED, EXPLICIT = 'DERIVED', 'EXPLICIT'


class SeedRefused(RuntimeError):
    pass


def valid_seed(seed):
    return isinstance(seed, int) and not isinstance(seed, bool) and 0 <= seed <= SEED_MAX


def parse_seed(text):
    """A seed given on a command line: decimal digits only, in range. Anything else is refused, never coerced."""
    if not isinstance(text, str) or not text.isascii() or not text.isdigit() or len(text) > 19 or (len(text) > 1 and text[0] == '0'):
        raise SeedRefused('a seed is a whole number from 0 to %d, written in decimal digits (got %r)' % (SEED_MAX, text))
    seed = int(text)
    if not valid_seed(seed):
        raise SeedRefused('a seed is a whole number from 0 to %d (got %s)' % (SEED_MAX, text))
    return seed


def stream_for(scenario):
    """(regime, first key index) of the stream a scenario's candidates come from: the planner's own table. A compound of
    two independent faults is searched in the larger regime, in its own key range, because no world of the small regime
    has two structurally independent services (planner.INDEPENDENT_REGIMES); everything else uses the small regime."""
    regimes = (planner.COMPOUNDS.get(scenario) or {}).get('regimes')
    return tuple(regimes[-1]) if regimes else (REGIME, FIRST_INDEX)


def derive(cluster_uid, scenario, index):
    """(campaign id, key, seed) of one index of a scenario's stream on a cluster: the Factory's derivation, bit for bit."""
    if not isinstance(cluster_uid, str) or len(cluster_uid) < 8:
        raise SeedRefused('a seed is derived from the cluster identity: no cluster UID is recorded (run `odys local up`)')
    if not isinstance(index, int) or isinstance(index, bool) or index < FIRST_INDEX:
        raise SeedRefused('a stream index is a whole number from %d (got %r)' % (FIRST_INDEX, index))
    cid = planner.campaign_id(cluster_uid, scenario)
    key = '%s.%d' % (scenario.lower(), index)
    return cid, key, cm.entry_seed(cid, key)


def _stream_dir(home, sid):
    return os.path.join(planner._streams_root(home), sid[:16])


def _open(home, cid, scenario, regime, start):
    """The stream's id and replayed state, opened (OPENED event) when it does not exist. Caller holds the seed lock."""
    sid = planner.stream_id(cid, regime, start)
    st, _ = planner.load_stream(_stream_dir(home, sid))
    if st is None:
        st = planner._append(home, sid, [('OPENED', {'stream_id': sid, 'campaign_id': cid, 'family': scenario, 'regime': regime,
                                                    'start': start, 'version': planner.STREAM_VERSION})])
    return sid, st


def _retired(home, sid):
    """Indices released with reoffer False: a world existed for them, so they are never offered again."""
    out = set()
    for e in planner.read_stream(os.path.join(_stream_dir(home, sid), 'STREAM.jsonl')):
        if e.get('kind') == 'RELEASED' and e.get('reoffer') is False:
            out.add(e.get('index'))
    return out


def _live_seeds(home):
    """Seeds held by a live reservation in any stream of this store, whoever holds it. A holder that asks twice gets two
    seeds; a reservation whose process is gone is not live and is offered again (the stream's contract)."""
    return {r['seed'] for _, st in planner._all_states(home) for r in st['reserved'].values() if planner._lease_live(r.get('lease'))}


def _consumed_by(home, seed):
    """The episodes that consumed a seed in this store, from the ledger and from every stream. Caller holds the seed lock."""
    return sorted({str(x.get('episode_id')) for x in planner._ledger_lines(home) if x['seed'] == seed} |
                  {str(c.get('episode_id')) for _, s in planner._all_states(home) for c in s['consumed'].values() if c['seed'] == seed})


def allocate(home, cluster_uid, scenario, holder, avoid=()):
    """Reserve the next seed of a scenario's stream for `holder` and return the reservation.

    The lowest index from 1 whose seed is not consumed (by any record of this store), not retired, not held by another
    live reservation and not in `avoid` (the seeds a campaign already took: no seed repeats within one campaign). The
    choice and the RESERVED event happen under the seed lock, so two commands never get the same seed while both live."""
    cid = planner.campaign_id(cluster_uid, scenario) if isinstance(cluster_uid, str) and len(cluster_uid) >= 8 else None
    if cid is None:
        derive(cluster_uid, scenario, FIRST_INDEX)                              # raises with the reason
    avoid = set(avoid)
    try:
        with planner.seed_lock(home):
            regime, first = stream_for(scenario)
            sid, st = _open(home, cid, scenario, regime, first)
            consumed = planner.consumed_seeds(home)
            retired = _retired(home, sid)
            live = _live_seeds(home)
            for index in range(first, first + SCAN_LIMIT):
                _, key, seed = derive(cluster_uid, scenario, index)
                if index in retired or str(index) in st['consumed'] or seed in consumed or seed in live or seed in avoid:
                    continue
                planner._append(home, sid, [('RESERVED', {'index': index, 'key': key, 'seed': seed, 'holder': holder, 'lease': planner._lease(),
                                                          'fold': planner.fold(seed), 'origin': DERIVED})])
                return {'schema': SCHEMA, 'origin': DERIVED, 'scenario': scenario, 'seed': seed, 'seed_text': str(seed), 'index': index,
                        'key': key, 'campaign_id': cid, 'stream_id': sid, 'regime': regime, 'holder': holder, 'fold': planner.fold(seed),
                        'reproduction_of': []}
    except planner.PlannerRefused as e:
        raise SeedRefused('the seed records of %s cannot be used: %s' % (home, e))
    raise SeedRefused('no free seed among the first %d indices of the %s stream' % (SCAN_LIMIT, scenario))


def reserve_explicit(home, cluster_uid, scenario, seed, holder, reproduce=False):
    """Reserve a seed the user named. Refused when another live command holds it, and when it was already consumed here,
    unless reproduce=True: then the reservation lists the episodes it reproduces, and its consumption is recorded as a
    reproduction. A reproduction is a deliberate repeat of a world, never a new independent sample."""
    if not valid_seed(seed):
        raise SeedRefused('a seed is a whole number from 0 to %d (got %r)' % (SEED_MAX, seed))
    if not isinstance(cluster_uid, str) or len(cluster_uid) < 8:
        raise SeedRefused('no cluster UID is recorded (run `odys local up`)')
    cid = planner.campaign_id(cluster_uid, scenario)
    try:
        with planner.seed_lock(home):
            prior = _consumed_by(home, seed)
            if (prior or seed in planner.started_run_seeds(home)) and not reproduce:
                raise SeedRefused('seed %d was already used here (%s): a seed runs once. To repeat that world on purpose, add '
                                  '--reuse-seed; the run is then recorded as a reproduction' % (seed, ', '.join(prior) or 'a started run'))
            if seed in _live_seeds(home):
                raise SeedRefused('seed %d is reserved by a running command: wait for it, or name another seed' % seed)
            sid, st = _open(home, cid, scenario, EXPLICIT_REGIME, FIRST_INDEX)
            events = planner.read_stream(os.path.join(_stream_dir(home, sid), 'STREAM.jsonl'))
            index = 1 + max([e['index'] for e in events if e.get('kind') == 'RESERVED'] or [0])
            key = 'explicit.%d' % seed
            planner._append(home, sid, [('RESERVED', {'index': index, 'key': key, 'seed': seed, 'holder': holder, 'lease': planner._lease(),
                                                      'fold': planner.fold(seed), 'origin': EXPLICIT, 'reproduction_of': prior})])
            return {'schema': SCHEMA, 'origin': EXPLICIT, 'scenario': scenario, 'seed': seed, 'seed_text': str(seed), 'index': index, 'key': key,
                    'campaign_id': cid, 'stream_id': sid, 'regime': EXPLICIT_REGIME, 'holder': holder, 'fold': planner.fold(seed),
                    'reproduction_of': prior}
    except planner.PlannerRefused as e:
        raise SeedRefused('the seed records of %s cannot be used: %s' % (home, e))


def release(home, reservation, why, reoffer):
    """End a reservation without consuming it. reoffer=True: nothing was created with the seed, so it is offered again.
    reoffer=False: a world existed, so the index is retired. Only the holder's own, still-held reservation is released;
    returns whether an event was written."""
    if not isinstance(reoffer, bool):
        raise TypeError('reoffer must be True or False: the consequence of a release is always stated')
    try:
        with planner.seed_lock(home):
            st, _ = planner.load_stream(_stream_dir(home, reservation['stream_id']))
            res = (st or {}).get('reserved', {}).get(str(reservation['index']))
            if not res or res.get('holder') != reservation['holder'] or res.get('seed') != reservation['seed']:
                return False
            planner._append(home, reservation['stream_id'], [('RELEASED', {'index': reservation['index'], 'seed': reservation['seed'],
                                                                         'holder': reservation['holder'], 'why': str(why)[:300],
                                                                         'reoffer': reoffer})])
            return True
    except planner.PlannerRefused as e:
        raise SeedRefused('the seed records of %s cannot be used: %s' % (home, e))


def consume(home, reservation, episode_id, run_dir):
    """Mark the seed consumed, before anything is started with it. Under the seed lock: the reservation must still be the
    holder's, and the seed must not have been consumed by any record (planner.seed_go_problems), except for a declared
    reproduction. The CONSUMED event and the ledger line are the Factory's (planner.record_go_consumption). After this
    the seed is never allocated again, whatever happens to the run."""
    try:
        with planner.seed_lock(home):
            st, _ = planner.load_stream(_stream_dir(home, reservation['stream_id']))
            res = (st or {}).get('reserved', {}).get(str(reservation['index']))
            if not res or res.get('holder') != reservation['holder'] or res.get('seed') != reservation['seed']:
                raise SeedRefused('seed %d is no longer reserved for this command: it is not consumed' % reservation['seed'])
            why = planner.seed_go_problems(home, reservation['seed'])
            if why and not reservation.get('reproduction_of'):
                raise SeedRefused('; '.join(why))
            rec = planner.record_go_consumption(home, reservation['seed'], episode_id, run_dir)
            return dict(rec, reproduction_of=list(reservation.get('reproduction_of') or []))
    except planner.PlannerRefused as e:
        raise SeedRefused('the seed records of %s cannot be used: %s' % (home, e))
    except OSError as e:
        raise SeedRefused('the seed consumption could not be recorded (%s): nothing is started' % e)


def reconstruct(entry, cluster_uid):
    """Problems (an empty list: none) of re-deriving a recorded seed from its recorded inputs alone. A DERIVED entry must
    be exactly campaign.entry_seed of its campaign id and key, and those must be the ones this cluster and scenario
    give; an EXPLICIT entry carries the seed itself. The text form must equal the number on every platform."""
    why = []
    seed = entry.get('seed')
    if not valid_seed(seed) or entry.get('seed_text') != str(seed):
        return ['seed %r and its text form %r do not agree' % (seed, entry.get('seed_text'))]
    if entry.get('origin') == DERIVED:
        try:
            cid, key, want = derive(cluster_uid, entry.get('scenario'), entry.get('index'))
        except (SeedRefused, AttributeError, TypeError) as e:
            return ['the recorded inputs do not derive a seed: %s' % e]
        if (entry.get('campaign_id'), entry.get('key')) != (cid, key):
            why.append('campaign id / key %r / %r are not those of this cluster, scenario and index (%r / %r)' % (
                entry.get('campaign_id'), entry.get('key'), cid, key))
        if seed != want or cm.entry_seed(entry.get('campaign_id') or '', entry.get('key') or '') != seed:
            why.append('seed %s is not the derivation of its recorded campaign id and key' % seed)
    elif entry.get('origin') != EXPLICIT:
        why.append('origin %r is neither %s nor %s' % (entry.get('origin'), DERIVED, EXPLICIT))
    if entry.get('fold') != planner.fold(seed):
        why.append('the recorded topology fold is not that of the seed')
    return why


def report(home):
    """Read-only: every stream of the local home (the Factory's stream report), with the live reservations."""
    if not os.path.isdir(planner._streams_root(home)):
        return []
    out = []
    for s in planner.stream_report(home):
        if s.get('status') == 'CORRUPT':
            out.append(s)
            continue
        out.append({k: s[k] for k in ('stream_id', 'campaign_id', 'family', 'regime', 'reserved', 'reserved_live', 'consumed',
                                      'consumed_without_go', 'released', 'events', 'cursor_checkpoint_current')})
    return out


def holder_id(tag='odys-local'):
    """A holder name unique to this process: reservations of a command that died are recognisably not ours."""
    return '%s:%d:%d' % (tag, os.getpid(), int(time.time() * 1000))
