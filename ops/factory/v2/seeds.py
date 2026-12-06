"""V2 seed integrity: one seed per episode, an append-only hash-chained ledger (odys.factory.v2.seed-ledger.v1).

Domain. A V2 seed domain record (odys.factory.v2.seed-domain.v1) is a JSON file naming [start, end), the partition size (1e6 =
the V1 PilotMinCaseSubDomain), the case-id format (fault-only namespace: it must carry the `-fo-` token, exactly as V1 FO-1
fo_namespace_problems requires), the per-partition claim limit and the selector inputs.
Ordinals (WP3, REMOVE SMALL-WORLD LIMITATIONS ef67959f). per_partition_limit L in 1..3. L = 1 is the reviewed v2-fo1 record, bit for
bit. L > 1 requires `ordinal_case_id_format` (one more integer field, e.g. 'lr-d4-fo-p%02d-r%d'): ordinal r = 0 keeps the base case id
and its derivation unchanged; ordinal r >= 1 is the DISTINCT case id ordinal_case_id_format % (k, r), so its seed (which hashes the
case id) is independent of r = 0 and still lies in partition k. Every (partition, ordinal) is one case = one episode = one seed;
the ledger refuses a second claim of the same (k, r) and more than L claims per partition. Raising L changes the domain record, so
it needs the recorded domain-adoption procedure (A3/A4), an amendment of V2-SC-1 r3 section 1 (adopted text: "lr-d4-fo-p%02d, limit 1")
with its own independent review, and the review of this code; the code alone grants nothing.
Every (k, r) id, over all k < K and r < L, must be globally distinct, <= 63 chars and match the Go caseIDPattern (validate_domain).
Claim order (L > 1 only). The record must declare claim_order = CLAIM_ORDER: claims follow r-major order, k ascending, and each
claim is the first never-claimed (k, r) (a retired claim counts as claimed); c is the first candidate not skipped and a claim at
c > 0 carries the skipped candidates 0..c-1, each with a reason, recorded in its CLAIM event. A caller that selects partitions
without this order (f06_smoke next_partition) gets only L = 1: load_domain refuses an L > 1 record unless ordinals=True.
L = 1 records keep the reviewed e6e9d8b behaviour (derivation, case ids, ledger refusals and messages, CLAIM fields, verify-domain
report). Tightened at WP3: per_partition_limit 1.0 or True (accepted at e6e9d8b by `!= 1`) is refused, and a base case_id_format
whose ids are not caseIDPattern-valid is refused.
Only a record with status ADOPTED admits a claim; `candidate_domain()` is the operator-approved CANDIDATE
[1901000000, 1919000000) with case ids lr-d4-fo-pNN (the X32 proposal lr-alloc-fo1-v1, ALLOCATION-FO1.UNSIGNED.json).

Derivation (the V1 rule, reused bit for bit). arena/internal/factory/production/template.go seedAt, revision-3 case-partitioned:
    seed = sub.start + uint64(sha256("<version>|seed|<campaign>|<generator_sha>|e<epoch>|s<slot>|c<c>|k<k>/<K>|<case_id>")[0:8]) mod sub.size
where K = number of partitions, sub = [start + k*size/K, +size/K) (pilot_authority.go CasePartition.SubDomain) and version =
"arena.factory.production-selector.d9.v1-case-v1". A FO-1 case is epoch 1, slot 0; c = 0, 1, ... are the candidate counters the
executor draws in order (schedule.go selectSlot). The hash core is checked against the Go golden rev2GoldenSeeds128 in the tests.
The generator sha is the executor release's; a domain record without one can verify ranges but derives no seed.

Forbidden. A forbidden-range JSON is a list of {start, end, basis} (end exclusive) or any record holding forbidden_seed_ranges_added.
`load_v1_forbidden()` READS (never writes) the V1 adopted allocation lr-alloc-d4-v1.json forbidden_seed_ranges_added plus every seed
in LR/factory/SEED-CLAIMS.jsonl and LR/factory/RETIRED-SEEDS.jsonl. A forbidden range is waived only when it is exactly the V2
domain AND the domain record names it in `supersedes_reservations` (the V1 FO1 reservation of this very domain); verify-domain
always reports it.

Ledger. <store>/SEED-LEDGER.jsonl, one JSON object per line {seq, at, op, seed, ..., prev, sha256} (the lifecycle EventLog chain),
appended under an exclusive fcntl lock on <store>/SEED-LEDGER.lock that also covers the replay and every check. Ops: CLAIM,
CONSUME (CLAIMED -> CONSUMED), RETIRE (CLAIMED -> RETIRED). Refused: a domain that is not ADOPTED, a seed outside the domain, a case
id that is not one of the seed's partition ids (k, r), a seed that is not the derived candidate c of that (k, r), a forbidden
range or seed, a duplicate, any reuse after consume or retire, a claim beyond the partition limit L (every claim ever counts,
retired ones too), a case id already claimed in any partition, a grant's claim beyond its max_seeds, a broken chain, and (L > 1)
an out-of-order (k, r) or a c > 0 claim without its recorded skips.

  python3 -I -B ops/factory/v2/seeds.py verify-domain [--start 1901000000 --end 1919000000] [--domain D.json] [--lr LR_ROOT] [--provenance]
(--provenance adds this tool's sha256 to the report, so a re-scan names the code it ran; without it the L = 1 report is e6e9d8b's.)
"""
import argparse
import fcntl
import hashlib
import json
import os
import re
import sys

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common, lifecycle  # noqa: E402
else:
    from . import common, lifecycle

DOMAIN_SCHEMA = common.schema('seed-domain')
LEDGER_SCHEMA = common.schema('seed-ledger')
DEFAULT_STORE = os.path.expanduser('~/day9-ops/factory-v2')
LR_ROOT = os.path.expanduser('~/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1')
V1_ALLOCATION = 'approved/factory/lr-alloc-d4-v1.json'
V1_CLAIMS = 'factory/SEED-CLAIMS.jsonl'
V1_RETIRED = 'factory/RETIRED-SEEDS.jsonl'
FO_TOKEN = '-fo-'
PARTITION_SIZE = 1000000
SELECTOR_VERSION = 'arena.factory.production-selector.d9.v1-case-v1'
V1_CAMPAIGN = 'D9_MULTISEED_PILOT_V1'
MAX_SEED = 2 ** 31 - 1
OPS = ('CLAIM', 'CONSUME', 'RETIRE')
MAX_V1_FILE = 16 << 20   # bounded reads
MAX_ORDINALS = 3
CASE_ID_MAX = 63
CASE_ID_RE = re.compile(r'^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$')   # the Go caseIDPattern
CLAIM_ORDER = 'r-major/k-ascending/first-never-claimed/c-first-not-skipped'


class SeedRefused(RuntimeError):
    pass


def candidate_domain(generator_sha256=None):
    """The operator-approved CANDIDATE V2 domain (status CANDIDATE: it admits no claim until adopted)."""
    return {'schema': DOMAIN_SCHEMA, 'domain_id': 'v2-fo1', 'status': 'CANDIDATE', 'start': 1901000000, 'end': 1919000000,
            'partition_size': PARTITION_SIZE, 'case_id_format': 'lr-d4-fo-p%02d', 'case_id_token': FO_TOKEN,
            'per_partition_limit': 1,  # ordinals: see the module docstring (L > 1 needs ordinal_case_id_format + adoption)
            'selector': {'version': SELECTOR_VERSION, 'campaign': V1_CAMPAIGN, 'generator_sha256': generator_sha256,
                         'epoch': 1, 'slot': 0},
            'supersedes_reservations': [{'start': 1901000000, 'end': 1919000000,
                                         'basis': 'X32 FO1 reservation (lr-alloc-fo1-v1 proposal; case ids lr-d4-fo-pNN)'}],
            'basis': 'X32 proposal lr-alloc-fo1-v1 (ALLOCATION-FO1.UNSIGNED.json): 18 fault-only partitions of 1e6, one seed per case'}


def validate_domain(d):
    p = []
    if not isinstance(d, dict) or d.get('schema') != DOMAIN_SCHEMA:
        return ['not a %s record' % DOMAIN_SCHEMA]
    s, e, z = d.get('start'), d.get('end'), d.get('partition_size')
    if not all(isinstance(x, int) and not isinstance(x, bool) for x in (s, e, z)):
        return ['start/end/partition_size must be integers']
    if not (0 < s < e <= MAX_SEED):
        p.append('domain [%s, %s) must satisfy 0 < start < end <= 2^31-1' % (s, e))
    if z < PARTITION_SIZE or (e - s) % z:
        p.append('partition_size %d must be >= %d and divide the domain size %d' % (z, PARTITION_SIZE, e - s))
    elif (e - s) // z > 64:
        p.append('more than 64 partitions (V1 PilotMaxCases)')
    fmt = d.get('case_id_format', '')
    fmt_ok = isinstance(fmt, str) and FO_TOKEN in fmt and fmt.count('%') == 1
    if not fmt_ok:
        p.append('case_id_format %r must carry the fault-only token %r and one integer field' % (fmt, FO_TOKEN))
    L = d.get('per_partition_limit')
    of = None
    if not isinstance(L, int) or isinstance(L, bool) or not 1 <= L <= MAX_ORDINALS:
        p.append('per_partition_limit must be an integer in 1..%d (one case = one episode = one seed per ordinal)' % MAX_ORDINALS)
        fmt_ok = False
    elif L > 1:
        of = d.get('ordinal_case_id_format', '')
        if not isinstance(of, str) or FO_TOKEN not in of or of.count('%') != 2:
            p.append('per_partition_limit %d needs ordinal_case_id_format carrying %r and two integer fields' % (L, FO_TOKEN))
            fmt_ok = False
        if d.get('claim_order') != CLAIM_ORDER:
            p.append('per_partition_limit %d needs claim_order %r (ordinals are claimed in one fixed order)' % (L, CLAIM_ORDER))
    else:
        if 'ordinal_case_id_format' in d:
            p.append('ordinal_case_id_format given but per_partition_limit is 1')
        if 'claim_order' in d:
            p.append('claim_order given but per_partition_limit is 1 (an L = 1 record is the reviewed record)')
    if fmt_ok and not p:
        p += _case_id_problems(fmt, of, (e - s) // z, L)
    if d.get('status') not in ('CANDIDATE', 'ADOPTED'):
        p.append('status %r' % d.get('status'))
    return p


def _case_id_problems(fmt, of, K, L):
    """Every (k, r) id for k < K, r < L: globally distinct, <= 63 chars, Go caseIDPattern."""
    try:
        ids = [(k, r, fmt % k if r == 0 else of % (k, r)) for r in range(L) for k in range(K)]
    except (TypeError, ValueError) as ex:
        return ['case id format %r / %r: %s' % (fmt, of, ex)]
    p, seen = [], {}
    for k, r, i in ids:
        if i in seen:
            p.append('case id %r is both (k=%d, r=%d) and (k=%d, r=%d): ids must be globally distinct' % (i, seen[i][0], seen[i][1], k, r))
        seen.setdefault(i, (k, r))
        if len(i) > CASE_ID_MAX or not CASE_ID_RE.match(i):
            p.append('case id %r (k=%d, r=%d) is longer than %d chars or does not match the Go caseIDPattern %s' % (
                i, k, r, CASE_ID_MAX, CASE_ID_RE.pattern))
    return p[:8] + (['... %d more case-id problems' % (len(p) - 8)] if len(p) > 8 else [])


def load_domain(path, ordinals=False):
    """A validated domain record. An L > 1 record is refused unless the caller passes ordinals=True, i.e. it follows claim_order
    (next_claim); a partition selector without ordinals (f06_smoke next_partition, L = 1 only) therefore refuses at L > 1."""
    d = common.read_json(path)
    why = validate_domain(d)
    if why:
        raise SeedRefused('%s: %s' % (path, '; '.join(why)))
    if d['per_partition_limit'] > 1 and not ordinals:
        raise SeedRefused('%s: per_partition_limit %d needs an ordinal-aware caller (claim_order %s); this caller selects '
                          'partitions for L = 1 only' % (path, d['per_partition_limit'], CLAIM_ORDER))
    return d


def n_partitions(d):
    return (d['end'] - d['start']) // d['partition_size']


def partition_of(d, seed):
    return (seed - d['start']) // d['partition_size'] if d['start'] <= seed < d['end'] else None


def case_id(d, k, r=0):
    if not 0 <= k < n_partitions(d):
        raise SeedRefused('partition %r outside 0..%d' % (k, n_partitions(d) - 1))
    if not isinstance(r, int) or isinstance(r, bool) or not 0 <= r < d.get('per_partition_limit', 1):
        raise SeedRefused('ordinal %r outside 0..%d' % (r, d.get('per_partition_limit', 1) - 1))
    return d['case_id_format'] % k if r == 0 else d['ordinal_case_id_format'] % (k, r)


def ordinal_of(d, k, case):
    """The ordinal r with case_id(d, k, r) == case, else None."""
    for r in range(d.get('per_partition_limit', 1)):
        if case_id(d, k, r) == case:
            return r
    return None


def claimed_keys(states):
    """{(partition, ordinal)} of every claim ever made (states: seed -> ledger events, first event = the CLAIM)."""
    return {(ev[0].get('partition'), ev[0].get('ordinal', 0)) for ev in states.values() if ev}


def next_claim(d, states):
    """claim_order: the first never-claimed (k, r) in r-major order, k ascending -> (k, r, case_id)."""
    used = claimed_keys(states)
    for r in range(d['per_partition_limit']):
        for k in range(n_partitions(d)):
            if (k, r) not in used:
                return k, r, case_id(d, k, r)
    raise SeedRefused('every (partition, ordinal) of %s is claimed' % d.get('domain_id'))


SKIP_REASONS = ('FORBIDDEN', 'NOT_ELIGIBLE', 'GUARD_CEILING')


def skip_record(d, k, r, c, skipped, forbidden=None):
    """The CLAIM event's skipped list for a claim at candidate c of (k, r): exactly c entries {c: 0..c-1, reason}, each seed
    re-derived here (a given seed must equal it). Reasons are a closed set (delta review D-s1): FORBIDDEN is re-verified with
    forbidden_reason(); NOT_ELIGIBLE / GUARD_CEILING must cite the sha256 of the planner output that refused the candidate
    (factory-target / contract record) as evidence_sha256."""
    if not isinstance(c, int) or isinstance(c, bool) or c < 0:
        raise SeedRefused('candidate c %r is not a non-negative integer' % (c,))
    skipped = [] if skipped is None else skipped
    if not isinstance(skipped, list) or len(skipped) != c:
        raise SeedRefused('a claim at c=%d must carry the %d skipped candidate(s) 0..%d, each with a reason (got %r)' % (
            c, c, c - 1, skipped if not isinstance(skipped, list) else len(skipped)))
    out = []
    for i, x in enumerate(skipped):
        if not isinstance(x, dict) or set(x) - {'c', 'seed', 'reason', 'evidence_sha256'} or x.get('c') != i or \
                isinstance(x.get('c'), bool):
            raise SeedRefused('skipped candidate %d must be {c: %d, reason[, seed, evidence_sha256]}: %r' % (i, i, x))
        if x.get('reason') not in SKIP_REASONS:
            raise SeedRefused('skipped candidate c=%d reason %r is not one of %s' % (i, x.get('reason'), SKIP_REASONS))
        sd = derive_seed(d, k, i, r)
        if 'seed' in x and x['seed'] != sd:
            raise SeedRefused('skipped candidate c=%d seed %r is not the derived %d' % (i, x['seed'], sd))
        rec = {'c': i, 'seed': sd, 'reason': x['reason']}
        if x['reason'] == 'FORBIDDEN':
            if forbidden is None or not forbidden_reason(d, forbidden, sd):
                raise SeedRefused('skipped candidate c=%d seed %d is claimed FORBIDDEN but is not forbidden' % (i, sd))
        else:
            ev = x.get('evidence_sha256')
            if not (isinstance(ev, str) and re.match(r'^[0-9a-f]{64}$', ev)):
                raise SeedRefused('skipped candidate c=%d reason %s needs evidence_sha256 (planner output sha)' % (i, x['reason']))
            rec['evidence_sha256'] = ev
        out.append(rec)
    return out


def v1_seed_at(version, campaign, generator_sha, epoch, slot, c, start, size, case_index=None, case_count=None, cid=None):
    """Exact port of template.go selectorKeys.seedAt (revision 2 when case_index is None, revision 3 otherwise)."""
    parts = [version, 'seed', campaign, generator_sha, 'e%d' % epoch, 's%d' % slot, 'c%d' % c]
    if case_index is not None:
        parts += ['k%d/%d' % (case_index, case_count), cid]
        q = size // case_count
        start, size = start + case_index * q, q
    h = hashlib.sha256('|'.join(parts).encode()).digest()
    return start + int.from_bytes(h[:8], 'big') % size


def derive_seed(d, k, c=0, r=0):
    sel = d.get('selector') or {}
    if not sel.get('generator_sha256'):
        raise SeedRefused('the domain record names no generator_sha256: no seed can be derived')
    K = n_partitions(d)
    return v1_seed_at(sel['version'], sel['campaign'], sel['generator_sha256'], sel.get('epoch', 1), sel.get('slot', 0), c,
                      d['start'], d['end'] - d['start'], k, K, case_id(d, k, r))


# ------------------------------------------------------------------------------------------------------------ forbidden sets

def _ranges_of(obj):
    rs = obj.get('forbidden_seed_ranges_added', obj.get('forbidden_seed_ranges')) if isinstance(obj, dict) else obj
    out = []
    for r in rs or ():
        if not (isinstance(r.get('start'), int) and isinstance(r.get('end'), int) and r['start'] < r['end']):
            raise SeedRefused('malformed forbidden range %r' % (r,))
        out.append({'start': r['start'], 'end': r['end'], 'basis': r.get('basis', '')})
    return out


def load_forbidden(path):
    """A forbidden-range JSON (list, or record with forbidden_seed_ranges_added) -> {'ranges', 'seeds', 'sources'}."""
    return {'ranges': _ranges_of(common.read_json(path)), 'seeds': {}, 'sources': [_src(path)]}


def _src(path, rows=None):
    s = {'path': path, 'sha256': common.sha256_file(path)}
    if rows is not None:
        s['rows'] = rows
    return s


def _bounded_lines(path):
    if os.path.getsize(path) > MAX_V1_FILE:
        raise SeedRefused('%s exceeds the %d-byte read bound' % (path, MAX_V1_FILE))
    with open(path, 'rb') as f:
        data = f.read(MAX_V1_FILE + 1)
    return [json.loads(l) for l in data.decode().splitlines() if l.strip()]


def load_v1_forbidden(lr_root=LR_ROOT):
    """READ-ONLY: V1 forbidden ranges (lr-alloc-d4-v1) + every V1 claimed and retired seed. seeds maps seed -> provenance."""
    alloc = os.path.join(lr_root, V1_ALLOCATION)
    a = common.read_json(alloc)
    if a.get('status') != 'ADOPTED':
        raise SeedRefused('%s is not ADOPTED' % alloc)
    out = {'ranges': _ranges_of(a), 'seeds': {}, 'sources': [_src(alloc)], 'claimed': 0, 'retired': 0,
           'claimed_distinct': set(), 'retired_distinct': set()}
    cpath, rpath = os.path.join(lr_root, V1_CLAIMS), os.path.join(lr_root, V1_RETIRED)
    claims = _bounded_lines(cpath)
    for c in claims:
        for s in c['seeds']:
            out['seeds'].setdefault(int(s), 'V1 claim %s' % c.get('campaign'))
            out['claimed'] += 1
            out['claimed_distinct'].add(int(s))
    retired = _bounded_lines(rpath)
    for r in retired:
        out['seeds'].setdefault(int(r['seed']), 'V1 retired %s %s' % (r.get('campaign'), r.get('case_id')))
        out['retired'] += 1
        out['retired_distinct'].add(int(r['seed']))
    out['sources'] += [_src(cpath, len(claims)), _src(rpath, len(retired))]
    out['claimed_distinct'], out['retired_distinct'] = len(out['claimed_distinct']), len(out['retired_distinct'])
    return out


def merge_forbidden(*fs):
    out = {'ranges': [], 'seeds': {}, 'sources': []}
    for f in fs:
        for k in ('claimed', 'retired', 'claimed_distinct', 'retired_distinct'):
            if k in f:
                out[k] = out.get(k, 0) + f[k]
        out['ranges'] += f['ranges']
        out['sources'] += f.get('sources', [])
        for s, why in f['seeds'].items():
            out['seeds'].setdefault(s, why)
    return out


def _waived(d, r):
    return r['start'] == d['start'] and r['end'] == d['end'] and any(
        x.get('start') == r['start'] and x.get('end') == r['end'] for x in d.get('supersedes_reservations') or ())


def forbidden_reason(d, forbidden, seed):
    for r in forbidden['ranges']:
        if r['start'] <= seed < r['end'] and not _waived(d, r):
            return 'seed %d is in forbidden range [%d, %d) (%s)' % (seed, r['start'], r['end'], r['basis'])
    if seed in forbidden['seeds']:
        return 'seed %d is forbidden (%s)' % (seed, forbidden['seeds'][seed])
    return None


def verify_domain(d, forbidden, provenance=False):
    """Disjointness of the domain against every forbidden range and seed. Read-only; returns a report. An L = 1 record's report
    is e6e9d8b's key for key; an ordinal record adds per_partition_limit, case_capacity, ordinal_case_id_format and claim_order."""
    s, e = d['start'], d['end']
    overl = [r for r in forbidden['ranges'] if r['start'] < e and s < r['end']]
    waived = [r for r in overl if _waived(d, r)]
    blocking = [r for r in overl if not _waived(d, r)]
    in_dom = sorted(x for x in forbidden['seeds'] if s <= x < e)
    rep = {'schema': common.schema('seed-domain-verification'), 'domain': [s, e], 'domain_id': d.get('domain_id'),
           'partitions': n_partitions(d), 'partition_size': d['partition_size'], 'case_id_format': d['case_id_format'],
           'domain_problems': validate_domain(d), 'forbidden_ranges_checked': len(forbidden['ranges']),
           'forbidden_ranges_overlapping': len(overl), 'overlapping_ranges_waived_self_reservation': waived,
           'overlapping_ranges_blocking': blocking, 'v1_seeds_checked': len(forbidden['seeds']),
           'v1_claimed_seed_entries': forbidden.get('claimed'), 'v1_claimed_seeds_distinct': forbidden.get('claimed_distinct'),
           'v1_retired_seed_rows': forbidden.get('retired'), 'v1_retired_seeds_distinct': forbidden.get('retired_distinct'),
           'v1_seeds_in_domain': in_dom, 'sources': forbidden['sources']}
    L = d.get('per_partition_limit')
    ordinal = L != 1 or 'ordinal_case_id_format' in d or 'claim_order' in d   # an L = 1 report stays e6e9d8b's, key for key
    if ordinal:
        rep.update(per_partition_limit=L, case_capacity=n_partitions(d) * L if isinstance(L, int) and not isinstance(L, bool) else None,
                   ordinal_case_id_format=d.get('ordinal_case_id_format'), claim_order=d.get('claim_order'))
    if provenance:
        rep['tool'] = {'path': os.path.abspath(__file__), 'sha256': common.sha256_file(os.path.abspath(__file__))}
    rep['verdict'] = 'DISJOINT' if not (blocking or in_dom or rep['domain_problems']) else 'NOT_DISJOINT'
    if waived and not ordinal:
        rep['note'] = ('the domain is exactly a V1 reservation it supersedes; V1 must never adopt that reservation (lr-alloc-fo1-v1) '
                       'once V2 claims in it, because the same case ids under the same selector derive the same seeds')
    elif waived:
        rep['note'] = ('the domain is exactly a V1 reservation it supersedes; no V1 allocation may ever cover [%d, %d) once V2 claims '
                       'in it: ordinal 0 uses the V1 FO1 case ids (same selector + same case ids => same seeds), and every ordinal '
                       'r >= 1 seed lies in the same partitions' % (s, e))
    return common.stamp(rep)


# ------------------------------------------------------------------------------------------------------------ ledger

class Ledger:
    def __init__(self, store, domain, forbidden):
        why = validate_domain(domain)
        if why:
            raise SeedRefused('domain: ' + '; '.join(why))
        self.store, self.domain, self.forbidden = store, domain, forbidden
        self.domain_sha256 = common.sha256_obj(domain)
        self.path = os.path.join(store, 'SEED-LEDGER.jsonl')
        self.lock_path = os.path.join(store, 'SEED-LEDGER.lock')

    # -- locking and replay
    def _locked(self):
        os.makedirs(self.store, exist_ok=True)
        fd = os.open(self.lock_path, os.O_RDWR | os.O_CREAT, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX)
        return fd

    def _replay(self):
        if not os.path.exists(self.path):
            return {}, '0' * 64, 0
        v = lifecycle.verify_log(self.path)
        if not v['ok']:
            raise SeedRefused('ledger chain broken: %s' % '; '.join(v['errors'][:3]))
        st, other = {}, set()
        with open(self.path) as f:
            for line in f:
                e = json.loads(line)
                if e.get('domain_sha256') != self.domain_sha256:
                    other.add(e.get('domain_sha256'))
                st.setdefault(e['seed'], []).append(e)
        if other:   # delta review D-s2: one store = one domain record (a changed record needs a new store)
            raise SeedRefused('ledger %s holds events of another domain record %s (this record %s): refused' % (
                self.path, sorted(str(x)[:16] for x in other), self.domain_sha256[:16]))
        return st, v['head'], v['events']

    def _append(self, head, seq, op, seed, **data):
        e = {'seq': seq + 1, 'at': common.utcnow(), 'op': op, 'seed': seed, 'schema': LEDGER_SCHEMA,
             'domain_sha256': self.domain_sha256, 'prev': head}
        e.update(data)
        e['sha256'] = common.sha256_obj(e)
        fd = os.open(self.path, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o644)
        try:
            os.write(fd, (json.dumps(e, sort_keys=True) + '\n').encode())
            os.fsync(fd)
        finally:
            os.close(fd)
        return e

    def _txn(self, fn):
        fd = self._locked()
        try:
            st, head, seq = self._replay()
            return fn(st, head, seq)
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)
            os.close(fd)

    # -- queries
    @staticmethod
    def _state(events):
        return {'CLAIM': 'CLAIMED', 'CONSUME': 'CONSUMED', 'RETIRE': 'RETIRED'}[events[-1]['op']]

    def states(self):
        st = self._txn(lambda st, h, n: st)
        return {s: dict(ev[0], state=self._state(ev), events=len(ev)) for s, ev in st.items()}

    def usage(self, grant_id):
        u = {'claimed': [], 'consumed': [], 'retired': [], 'wallclock_s': 0}
        for s, r in sorted(self.states().items()):
            if r.get('grant_id') == grant_id:
                u['claimed'].append(s)
                if r['state'] == 'CONSUMED':
                    u['consumed'].append(s)
                if r['state'] == 'RETIRED':
                    u['retired'].append(s)
        if os.path.exists(self.path):
            with open(self.path) as f:
                for line in f:
                    e = json.loads(line)
                    if e['op'] == 'CONSUME' and e.get('grant_id') == grant_id:
                        u['wallclock_s'] += int(e.get('wallclock_s') or 0)
        return u

    def verify(self):
        return lifecycle.verify_log(self.path) if os.path.exists(self.path) else {'ok': True, 'errors': [], 'events': 0}

    # -- writes
    def next_case(self):
        """claim_order (L > 1): the (k, r, case_id) the next claim must name."""
        return self._txn(lambda st, h, n: next_claim(self.domain, st))

    def claim(self, seed, case, grant_id, c=0, max_for_grant=None, allowed_seeds=None, skipped=None):
        """skipped (L > 1 only): the candidates 0..c-1 passed over, each {c, reason[, seed]}; recorded in the CLAIM event."""
        d = self.domain
        L = d['per_partition_limit']
        if d.get('status') != 'ADOPTED':
            raise SeedRefused('domain %s is %s, not ADOPTED: no claim' % (d.get('domain_id'), d.get('status')))
        if not isinstance(seed, int) or isinstance(seed, bool):
            raise SeedRefused('seed %r is not an integer' % (seed,))
        k = partition_of(d, seed)
        if k is None:
            raise SeedRefused('seed %d is outside the adopted domain [%d, %d)' % (seed, d['start'], d['end']))
        r = ordinal_of(d, k, case)
        if r is None:
            raise SeedRefused('case %r is not partition %d (%s) of seed %d' % (case, k, case_id(d, k), seed))
        if derive_seed(d, k, c, r) != seed:
            raise SeedRefused('seed %d is not the derived candidate c=%d of %s' % (seed, c, case))
        why = forbidden_reason(d, self.forbidden, seed)
        if why:
            raise SeedRefused(why)
        if allowed_seeds is not None and seed not in allowed_seeds:
            raise SeedRefused('seed %d is not in grant %s' % (seed, grant_id))
        if L == 1 and skipped is not None:
            raise SeedRefused('skipped candidates are recorded only under an L > 1 claim_order domain')
        skips = skip_record(d, k, r, c, skipped, self.forbidden) if L > 1 else None

        def fn(st, head, seq):
            if seed in st:
                raise SeedRefused('seed %d already %s (never reused)' % (seed, self._state(st[seed])))
            used = [s for s, ev in st.items() if ev[0].get('partition') == k]
            if len(used) >= d['per_partition_limit']:
                raise SeedRefused('partition %d (%s) already holds %d claim(s) (limit %d): %s' % (
                    k, case, len(used), d['per_partition_limit'], used))
            same = [s for s, ev in st.items() if ev[0].get('case_id') == case]   # in any partition
            if same:
                raise SeedRefused('case %s (partition %d, ordinal %d) already holds a claim: %s' % (case, k, r, same))
            if L > 1:
                nk, nr, ncase = next_claim(d, st)
                if (nk, nr) != (k, r):
                    raise SeedRefused('claim order %s: the next claim is (k=%d, r=%d) %s, not (k=%d, r=%d) %s' % (
                        CLAIM_ORDER, nk, nr, ncase, k, r, case))
            if max_for_grant is not None:
                n = sum(1 for ev in st.values() if ev[0].get('grant_id') == grant_id)
                if n + 1 > max_for_grant:
                    raise SeedRefused('grant %s would claim %d seeds > max_seeds %d' % (grant_id, n + 1, max_for_grant))
            extra = {'ordinal': r} if r else {}
            if skips:
                extra['skipped'] = skips
            return self._append(head, seq, 'CLAIM', seed, partition=k, case_id=case, grant_id=grant_id, c=c, **extra)
        return self._txn(fn)

    def _transition(self, op, seed, **data):
        def fn(st, head, seq):
            if seed not in st:
                raise SeedRefused('seed %r was never claimed' % (seed,))
            cur = self._state(st[seed])
            if cur != 'CLAIMED':
                raise SeedRefused('seed %d is %s: %s refused (no reuse after consume or retire)' % (seed, cur, op))
            first = st[seed][0]
            return self._append(head, seq, op, seed, partition=first['partition'], case_id=first['case_id'],
                                grant_id=first['grant_id'], **data)
        return self._txn(fn)

    def consume(self, seed, episode_ref, wallclock_s=0):
        if not episode_ref:
            raise SeedRefused('consume needs an episode reference')
        return self._transition('CONSUME', seed, episode_ref=episode_ref, wallclock_s=int(wallclock_s))

    def retire(self, seed, reason):
        if not reason:
            raise SeedRefused('retire needs a reason')
        return self._transition('RETIRE', seed, reason=reason)


def main(argv=None):
    ap = argparse.ArgumentParser(prog='odys-factory-seeds')
    sub = ap.add_subparsers(dest='cmd', required=True)
    v = sub.add_parser('verify-domain', help='read-only disjointness check of a V2 domain against V1 forbidden ranges and seeds')
    v.add_argument('--domain', help='a seed-domain record JSON (default: the operator-approved candidate)')
    v.add_argument('--start', type=int)
    v.add_argument('--end', type=int)
    v.add_argument('--lr', default=LR_ROOT)
    v.add_argument('--forbidden', action='append', default=[], help='extra forbidden-range JSON (repeatable)')
    v.add_argument('--provenance', action='store_true', help="add this tool's path and sha256 to the report")
    a = ap.parse_args(argv)
    d = load_domain(a.domain, ordinals=True) if a.domain else candidate_domain()
    if a.start is not None or a.end is not None:
        d = dict(d, start=a.start if a.start is not None else d['start'], end=a.end if a.end is not None else d['end'])
    fb = merge_forbidden(load_v1_forbidden(a.lr), *[load_forbidden(p) for p in a.forbidden])
    rep = verify_domain(d, fb, provenance=a.provenance)
    print(json.dumps(rep, indent=1, sort_keys=True))
    return 0 if rep['verdict'] == 'DISJOINT' else 3


if __name__ == '__main__':
    sys.exit(main())
