"""Compare a replay of sealed episodes with the post-seal outputs recorded when they were first processed (stdlib; read-only;
writes only --out).

A replay made by another commit, or at another time, cannot carry the same seals: every record embeds the commit that
produced it and when, and every seal, derived id and file digest follows from that. So this does not compare seals. It
compares CONTENT, and requires every difference to be one that provenance explains.

What is read. Every regular file below evidence/, run/, eval-seq2/ and eval-seq2-2/ of BOTH directories:
  evidence/      byte for byte (by sha256), whatever the file is called;
  *.json         leaf by leaf;
  *.jsonl        line by line (blank lines apart), each line as JSON, leaf by leaf;
  *.log          not compared (what a step printed while it ran): counted and listed under `not_compared` with that reason;
  anything else  byte for byte (a lock file, a file of a kind this tool does not know).
A file present on one side only is listed under `missing`, wherever it is and whatever its kind, a log included (a
directory one side lacks is named once, with the number of files below it). A symbolic link or a special file is never
read: it is listed as unexplained and counts as absent on its side. No file outside the four directories is opened; the
top-level entries that are not one of them are named under `not_compared`.

How two documents are compared. Objects pair by key, lists by position. A leaf is a number, a text, true, false, null,
an EMPTY list or an EMPTY object. Two leaves are the same when they have the same type and the same value: true is not
1, 1 is not 1.0, an empty list is neither null nor an absent key (NaN, which Python writes, is the same as NaN). A key,
a list element or a ledger line present on one side only is a difference. A file that is not valid UTF-8 JSON, or in
which an object writes a key twice, is a difference.

Which differences are provenance. In this order:
  1. An input is never another. An identity of the evidence pack is the sha256 of one of its files, or, in its index
     files (the JSON files of the pack of at most 1 MiB, such as BRAIN-INDEX.json and SCENARIOS.json), a text or an
     object key that is a digest (40 or 64 hex digits), an id (<letters>-<12 to 64 hex digits>) or a UUID, or a text
     under a key ending in _id, _sha256 or _ref: episode ids and Brain view digests are among them. A differing leaf
     whose recorded or replayed value is such an identity is unexplained, whatever it is called and in whatever record,
     a score record included.
  2. A reference follows what it refers to. The identities of a derived record are the sha256 of its file (of every
     file that is compared) and what it states of itself (rule `own identity`). They are paired across the two sides
     by the path of the file and, in a ledger, the number of the line; an identity of the evidence pack is never one of
     them. A text whose recorded value is an identity of a recorded record is accepted when the replayed value is the
     identity, of the same kind, of the record at the same path (of any of them, where recorded records share an
     identity because they are copies), and only then, whatever the leaf is called. It is unexplained when the replay
     names another record, names nothing, or names the RECORDED record itself (the same value on both sides although
     the replay has its own). A key of an object that is such an identity is paired the same way, so what is said under
     two keys cannot be exchanged. In the same spirit a text that is the same on both sides and holds the path of the
     RECORDED directory is unexplained: the replay has no reason to name it (not checked when the replay directory lies
     below the recorded one).
  3. Named provenance. What is no reference is accepted only by a rule of the table RULES, each of which needs BOTH
     the name of the leaf (with its parent, or its file, where the name alone also occurs as content) and the shape of
     the two values. An element of a list has the name of the list. The result carries the table, with what each rule
     needs and how many differences it accepted (`rules`); `provenance_differences` counts them by rule and leaf name.
     A text is never accepted because it differs "only inside a hex run": the texts named by rule `quoted identities`
     must be the same character for character except where the recorded one quotes an identity of a recorded record and
     the replayed one quotes the identity of the record at the same path. A decimal number is not an identity.
An operator-side request that was passed differently (blinding_requested: a claim the operator makes, which no derived
value depends on) is neither content nor provenance; it is reported by name under `input_differences`, never silently.

Every other difference is counted (`unexplained_count`) and the first 60 are listed under `unexplained`. The verdict:
  INCOMPLETE          `missing` is not empty: a file exists on one side only; a run summary (run/SUMMARY.brain.json) is
                      absent or unreadable, or names an episode the other does not; the recorded side has no evidence
                      pack; NO EPISODE WAS COMPARED (the two summaries name none in common, or nothing below
                      run/<episode>/ was compared for one they name); or the two directories are one and the same.
                      Unexplained differences, if any, are still counted and listed;
  CONTENT_DIFFERS     nothing is missing and at least one difference is unexplained;
  CONTENT_REPRODUCED  nothing is missing, at least one episode was compared, and every difference found is provenance:
                      the same evidence gave the same scores, the same decisions and the same evaluation.

Limits. This is a comparison, not a verification:
  - no seal, content digest, id or hash chain is recomputed. What a record states of itself is taken as stated, and so
    is a digest of something that is not a file here (rule `score lookup digest`). Replay records that exchanged their
    identities AND every reference to them consistently would not be told apart from the recorded ones;
  - a log is not compared, and no file outside the four directories is opened (REPLAY.json, logs/, episode-science/);
  - the large files of the evidence pack are compared by digest only: the identities inside them (the trace ids of a
    Brain view) are not collected, and nothing is said about which part of the evidence a record used;
  - an identity quoted inside a longer text is followed only in the leaves rule `quoted identities` names; in any
    other text it must simply be the same on both sides;
  - it does not tell how the replay was made, nor whether the recorded outputs or the replay are right: only whether
    the two say the same;
  - paths are judged against the two directories as given: a tree that was moved after it was written has its paths
    reported as unexplained;
  - a name the provenance rules use (produced_at, wall_s, ...) is trusted to mean what it means in today's records: a
    later record kind that stored content under such a name, at such a place and with such a shape, would have it
    accepted. The rules were written from the records of the recorded campaigns; a record kind they do not know is
    compared strictly, so it can only add unexplained differences.

  python3 -I -B apps/odys-demo/replay_compare.py --recorded <post-seal dir> --replay <replay dir> [--out FILE]
Exit 0 CONTENT_REPRODUCED, 1 CONTENT_DIFFERS, 3 INCOMPLETE; 2 refused (--out exists, or lies where no tool writes).
"""
import argparse
import hashlib
import itertools
import json
import math
import os
import re
import sys

SCHEMA = 'odys.evaluator.replay-comparison.v2'
TOPS = ('evidence', 'run', 'eval-seq2', 'eval-seq2-2')
SIDES = ('recorded', 'replay')
ABSENT = object()                                            # a ledger line one side does not have
KEPT = 60                                                    # how many unexplained differences are listed (all are counted)
INDEX_MAX = 1 << 20                                          # a JSON file of the evidence pack this small is read as an index
SHA256 = re.compile(r'^[0-9a-f]{64}$')
COMMIT = re.compile(r'^[0-9a-f]{40}$')
ID = re.compile(r'^([a-z][a-z0-9]*)-[0-9a-f]{12,64}$')       # dec-<hex>, tr-<hex>: an id derived from a digest
IDENTITY = re.compile(r'^([0-9a-f]{40}|[0-9a-f]{64}|[A-Za-z][A-Za-z0-9]*-[0-9a-f]{12,64}|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12})$')
TOKEN = re.compile(r'(?:[a-z][a-z0-9]*-)?[0-9a-f]{12,}')     # what a text may quote: an id, or a run of hex digits
ISO = re.compile(r'^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$')
DECISION_RECORD = re.compile(r'^(decision|d\d+\.DECISION\.v\d+)\.json$')
TRACE_RECORD = re.compile(r'^(trace|d\d+\.TRACE\.v\d+)\.json$')
DURATIONS = ('wall_s', 'investigation_wall_s', 'brain_wall_s', 'models_wall_s', 'max_rss_mib')
REQUESTS = {'blinding_requested': ('NON_BLIND', 'BLIND_CANDIDATE')}      # what pipeline.py run-seq accepts for --blinding
NOT_COMPARED = {'log': ('*.log', 'a log: the text a step printed while it ran (times, paths, counts). The records that step wrote are compared; '
                                 'what it printed is not')}

# Every rule that accepts a difference, and what it needs: where the leaf is, and the shape of its two values.
RULES = {
    'own identity': 'the place where a record states its own identity: seal/content_sha256 or content_sha256 at the top of a record; sha256 at the top '
                    'of a ledger line; decision_id at the top of a decision record (decision.json, dN.DECISION.vN.json); trace_id at the top of a trace '
                    'record (trace.json, dN.TRACE.vN.json); request_sha256 at the top of an AUDIT.jsonl line that holds the request; response_sha256 at '
                    'the top of CONNECTOR.json. Two sha256 digests, or two ids of one kind and length (dec-<hex>, tr-<hex>), none an input identity',
    'reference': 'any leaf. The recorded value is an identity of a recorded record (the sha256 of its file, or its own identity) and the replayed value '
                 'is the identity of the same kind of the record at the same path of the replay',
    'producing commit': 'source_git_sha. The recorded value is the commit the recorded run summary names and the replayed value the commit the replay '
                        'run summary names; two commits of 40 hex digits',
    'production time': 'produced_at; sealed_at; started_at under runtime; at under truth_access or at the top of a TRUTH-ACCESS.jsonl line. Two ISO-8601 '
                       'instants',
    'production epoch': 'sealed_at_ts; at_ts under truth_access or at the top of a TRUTH-ACCESS.jsonl line. Two finite numbers',
    'duration or size': 'wall_s, investigation_wall_s, brain_wall_s, models_wall_s, max_rss_mib; duration_ms under runtime; any leaf directly under '
                        'runtime_ms. Two finite numbers, neither negative',
    'path under the output root': 'inputs_opened; path under provenance; sequence_summary_5s under evaluation. Two texts, each a path below its own '
                                  'directory, and the same path relative to it',
    'score lookup digest': 'result_sha256 of a trace query whose kind is MODEL_SCORE_LOOKUP on both sides (the digest of an answer made of score '
                           'records, which is not a file here). Two sha256 digests',
    'quoted identities': 'detail under rules; evidence_ref; ref under evidence_refs; decision_id. Two texts that are the same character for character '
                         'except where the recorded one quotes an identity of a recorded record and the replayed one quotes an identity of the record '
                         'at the same path',
    'operator-side request': 'blinding_requested at the top of run/evaluator/SUMMARY.json. Two of the requests the pipeline accepts (NON_BLIND, '
                             'BLIND_CANDIDATE). Reported under input_differences; not counted as provenance',
}


def sha(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for chunk in iter(lambda: f.read(1 << 20), b''):
            h.update(chunk)
    return h.hexdigest()


def digest(p):
    """The sha256 of a file, or None when it cannot be read."""
    try:
        return sha(p)
    except OSError:
        return None


def _object(pairs):
    d = dict(pairs)
    if len(d) != len(pairs):
        raise ValueError('an object writes a key twice')
    return d


def parse(data, lines=False):
    """The JSON value of a file's bytes; with lines, the list of the JSON values of its non-blank lines."""
    text = data.decode('utf-8')
    if lines:
        return [json.loads(x, object_pairs_hook=_object) for x in text.split('\n') if x.strip()]
    return json.loads(text, object_pairs_hook=_object)


def listing(root, top):
    """(relative paths of the regular files below root/top, relative paths of what is a link or a special file there)."""
    files, odd = [], []
    base = os.path.join(root, top)
    if os.path.islink(base) or (os.path.lexists(base) and not os.path.isdir(base)):
        return files, [top]
    for d, dirs, names in os.walk(base):
        dirs.sort()
        here = os.path.relpath(d, root).replace(os.sep, '/')
        odd += ['%s/%s' % (here, n) for n in dirs if os.path.islink(os.path.join(d, n))]
        for n in sorted(names):
            p = os.path.join(d, n)
            (odd if os.path.islink(p) or not os.path.isfile(p) else files).append('%s/%s' % (here, n))
    return files, odd


def kind(rel):
    if rel.startswith('evidence/'):
        return 'evidence'
    return {'.json': 'json', '.jsonl': 'jsonl', '.log': 'log'}.get(os.path.splitext(rel)[1], 'bytes')


def count(x):
    """How many leaves a value has (an empty list or object is one)."""
    if type(x) is dict and x:
        return sum(count(v) for v in x.values())
    if type(x) is list and x:
        return sum(count(v) for v in x)
    return 1


def number(x):
    return type(x) in (int, float) and math.isfinite(x)


def dig(doc, keys):
    for k in keys:
        doc = doc.get(k) if type(doc) is dict else None
    return doc


def own_places(rel, a, b, line):
    """Where the two aligned records (a file, or a line of a ledger) state their own identity: [(keys, 'digest' | 'id')]."""
    base = os.path.basename(rel)
    places = [(('content_sha256',), 'digest'), (('seal', 'content_sha256'), 'digest')]
    if line:
        places.append((('sha256',), 'digest'))
        if base == 'AUDIT.jsonl' and type(a.get('request')) is dict and type(b.get('request')) is dict:
            places.append((('request_sha256',), 'digest'))
    elif base == 'CONNECTOR.json':
        places.append((('response_sha256',), 'digest'))
    elif DECISION_RECORD.match(base):
        places.append((('decision_id',), 'id'))
    elif TRACE_RECORD.match(base):
        places.append((('trace_id',), 'id'))
    return places


def same_kind(what, a, b):
    if type(a) is not str or type(b) is not str:
        return False
    if what == 'digest':
        return bool(SHA256.match(a) and SHA256.match(b))
    ma, mb = ID.match(a), ID.match(b)
    return bool(ma and mb and ma.group(1) == mb.group(1) and len(a) == len(b))


def harvest(doc, into, key=''):
    """The identities an index file of the evidence pack lists."""
    if type(doc) is dict:
        for k, v in doc.items():
            if IDENTITY.match(k):
                into.add(k)
            harvest(v, into, k)
    elif type(doc) is list:
        for v in doc:
            harvest(v, into, key)
    elif type(doc) is str and doc and (IDENTITY.match(doc) or key.endswith(('_id', '_sha256', '_ref'))):
        into.add(doc)


class Comparison:
    def __init__(self, recorded, replay):
        self.roots = (recorded, replay)
        self.out = {'schema': SCHEMA, 'plane': 'EVALUATOR', 'recorded': recorded, 'replay': replay, 'files': {'recorded': 0, 'replay': 0}, 'evidence_files': 0,
                    'json_files': 0, 'jsonl_files': 0, 'jsonl_lines': 0, 'other_files': 0, 'leaves': 0, 'score_records': 0, 'missing': [], 'unexplained': [],
                    'unexplained_count': 0, 'provenance_differences': {}, 'input_differences': {}, 'produced_by': {'recorded': None, 'replay': None},
                    'episodes': [], 'not_compared': []}
        self.inputs = set()            # the identities of the evidence pack
        self.same = {}                 # an identity of a recorded record -> the identities of the record at the same path of the replay
        self.commits = None            # (the commit the recorded run summary names, the one the replay run summary names)
        below = [r.rstrip('/') + '/' for r in self.roots]
        self.foreign = None if below[1].startswith(below[0]) else below[0]      # a path the replay has no reason to name
        self.accepted = dict.fromkeys(RULES, 0)
        self.shapes = {s: {'differing': 0, 'own identity': 0, 'reference': 0, 'unexplained': 0} for s in ('digests', 'ids')}
        self.compared = []             # the relative paths of the derived files that were compared
        self.rel, self.line, self.trail, self.objects, self.own, self.leaves = '', None, [], [], (), 0

    # -- what is reported ------------------------------------------------------------------------------------------------
    def missing(self, text):
        if text not in self.out['missing']:
            self.out['missing'].append(text)

    def where(self):
        return ('line %d' % self.line if self.line is not None else '') + ''.join('/%s' % x for x in self.trail)

    def unexplained(self, entry, rel=None):
        self.out['unexplained_count'] += 1
        if len(self.out['unexplained']) < KEPT:
            self.out['unexplained'].append(dict({'file': self.rel if rel is None else rel, 'leaf': '' if rel is not None else self.where()}, **entry))

    def one_sided(self, side, value):
        self.leaves += count(value) if side == 'recorded' else 0
        self.unexplained({'problem': 'present on the %s side only' % side})

    # -- the two passes over a pair of aligned files ---------------------------------------------------------------------
    def read(self, rel, how):
        """The two sides of an aligned file: ((sha256, sha256), records). records = [(line number or None, recorded value,
        replayed value)], a value being ABSENT where one side has no such line; or the reason (a text) why a side cannot
        be read as what the file is called. A digest is None for a file that cannot be read at all."""
        digests, docs, why = [], [], None
        for root, side in zip(self.roots, SIDES):
            seen = doc = None
            try:
                if how == 'bytes':
                    seen = sha(os.path.join(root, rel))
                else:
                    with open(os.path.join(root, rel), 'rb') as f:
                        data = f.read()
                    seen = hashlib.sha256(data).hexdigest()
                    doc = parse(data, how == 'jsonl')
            except (OSError, ValueError, RecursionError) as e:
                what = {'json': 'JSON', 'jsonl': 'lines of JSON'}.get(how, 'a file')
                why = why or 'the %s side cannot be read as %s (%s)' % (side, what, str(e)[:160])
            digests.append(seen)
            docs.append(doc)
        if why or how == 'bytes':
            return tuple(digests), why
        if how == 'json':
            return tuple(digests), [(None, docs[0], docs[1])]
        return tuple(digests), [(n + 1, a, b) for n, (a, b) in enumerate(itertools.zip_longest(docs[0], docs[1], fillvalue=ABSENT))]

    def declare(self, rel, how):
        """Pass 1: the identities of the two records at this path, paired. Returns the two file digests."""
        digests, recs = self.read(rel, how)
        if None not in digests and digests[0] not in self.inputs and digests[1] not in self.inputs:
            self.same.setdefault(digests[0], set()).add(digests[1])
        for line, a, b in recs if type(recs) is list else ():
            if type(a) is dict and type(b) is dict:
                for keys, what in own_places(rel, a, b, line is not None):
                    va, vb = dig(a, keys), dig(b, keys)
                    if same_kind(what, va, vb) and va not in self.inputs and vb not in self.inputs:
                        self.same.setdefault(va, set()).add(vb)
        return digests

    def compare(self, rel, how, before):
        """Pass 2: every leaf of the two records at this path. `before`: the two file digests pass 1 saw."""
        self.rel, self.line, self.trail, self.objects, self.own = rel, None, [], [], ()
        self.compared.append(rel)
        digests, recs = self.read(rel, how)
        self.out['other_files' if how == 'bytes' else 'json_files' if how == 'json' else 'jsonl_files'] += 1
        if digests != before:
            self.unexplained({'problem': 'the file changed while it was being compared'})
        if type(recs) is str:
            return self.unexplained({'problem': recs})
        if how == 'bytes':
            if digests[0] != digests[1]:
                self.unexplained({'problem': 'differs byte for byte (a file that is neither JSON nor a log is compared whole)'})
            return
        self.out['score_records'] += 1 if how == 'json' and rel.split('/')[-3:-1] == ['models', 'scores'] else 0
        for line, a, b in recs:
            self.line, self.trail, self.objects, self.own = line, [], [], ()
            self.out['jsonl_lines'] += 1 if line is not None else 0
            try:
                if a is ABSENT or b is ABSENT:
                    self.one_sided('replay' if a is ABSENT else 'recorded', b if a is ABSENT else a)
                    continue
                if type(a) is dict and type(b) is dict:
                    self.own = {keys for keys, _ in own_places(rel, a, b, line is not None)}
                self.walk(a, b)
            except RecursionError:
                self.trail = []
                self.unexplained({'problem': 'nested too deeply to be compared'})
        self.out['leaves'] += self.leaves
        self.leaves = 0

    # -- two values ----------------------------------------------------------------------------------------------------------
    def walk(self, a, b):
        ta, tb = type(a), type(b)
        if ta is dict and tb is dict and (a or b):
            self.objects.append((a, b))
            trail, same = self.trail, self.same
            if same.keys().isdisjoint(a):                    # no key is the identity of a record: keys pair by name
                used = a if a.keys() == b.keys() else set(a) & set(b)
                for k, v in a.items():
                    trail.append(k)
                    if k in b:
                        self.walk(v, b[k])
                    else:
                        self.one_sided('recorded', v)
                    trail.pop()
            else:                                            # a key that is the identity of a record pairs through that record
                used = set()
                for k, v in a.items():
                    trail.append(k)
                    hits = [x for x in same[k] if x in b] if k in same else [k] if k in b else []
                    if len(hits) == 1 and hits[0] not in used:
                        used.add(hits[0])
                        self.walk(v, b[hits[0]])
                    elif hits:
                        self.leaves += count(v)
                        self.unexplained({'problem': 'a key that is the identity of a record has more than one counterpart in the replay'})
                    else:
                        self.one_sided('recorded', v)
                    trail.pop()
            if len(used) != len(b):
                for k in b:
                    if k not in used:
                        trail.append(k)
                        self.one_sided('replay', b[k])
                        trail.pop()
            self.objects.pop()
        elif ta is list and tb is list and (a or b):
            trail, n = self.trail, min(len(a), len(b))
            for i in range(n):
                trail.append(i)
                self.walk(a[i], b[i])
                trail.pop()
            for i in range(n, max(len(a), len(b))):
                trail.append(i)
                self.one_sided('recorded' if i < len(a) else 'replay', a[i] if i < len(a) else b[i])
                trail.pop()
        elif ta is tb and (a == b or (ta is float and a != a and b != b)):
            self.leaves += 1
            if ta is str:                                    # the same text on both sides may still say that the replay read the recorded side
                if a in self.same and a not in self.same[a]:
                    self.unexplained({'recorded': a[:120], 'replay': b[:120], 'why': 'the replay names a record of the RECORDED side: the record at the '
                                      'same path of the replay has another identity'})
                elif self.foreign and self.foreign in a:
                    self.unexplained({'recorded': a[:120], 'replay': b[:120], 'why': 'the replay names a path below the RECORDED directory'})
        else:
            self.leaves += count(a)
            self.differ(a, b)

    def differ(self, a, b):
        keys = [x for x in self.trail if type(x) is str]
        name, parent = keys[-1] if keys else '', keys[-2] if len(keys) > 1 else ''
        text = type(a) is str and type(b) is str
        shape = None if not text else 'digests' if SHA256.match(a) and SHA256.match(b) else 'ids' if ID.match(a) and ID.match(b) else None
        rule, why = self.judge(a, b, keys, name, parent, text)
        if rule:
            self.accepted[rule] += 1
            if rule == 'operator-side request':
                self.out['input_differences'][name] = {'recorded': a, 'replay': b, 'file': self.rel}
            else:
                label = '%s: %s' % (rule, name)
                self.out['provenance_differences'][label] = self.out['provenance_differences'].get(label, 0) + 1
        else:
            self.unexplained(dict({'recorded': str(a)[:120], 'replay': str(b)[:120]}, **({'why': why} if why else {})))
        if shape:
            self.shapes[shape]['differing'] += 1
            self.shapes[shape][rule or 'unexplained'] = self.shapes[shape].get(rule or 'unexplained', 0) + 1

    def judge(self, a, b, keys, name, parent, text):
        """(the rule that explains this difference, None), or (None, why it is refused when there is more to say than 'no rule')."""
        if (type(a) is str and a in self.inputs) or (type(b) is str and b in self.inputs):
            return None, 'an identity of the evidence pack: an input is never another'
        if type(a) is str and a in self.same:                # the identity of a recorded record: it must follow that record
            if type(b) is str and b in self.same[a]:
                return ('own identity' if tuple(self.trail) in self.own else 'reference'), None
            return None, 'the recorded value is the identity of a record; the replayed value is not the identity of the record at the same path'
        rule, ok = None, False
        if name in REQUESTS:
            rule = 'operator-side request'
            ok = self.rel == 'run/evaluator/SUMMARY.json' and self.trail == [name] and a in REQUESTS[name] and b in REQUESTS[name]
        elif name == 'source_git_sha':
            rule, ok = 'producing commit', text and bool(COMMIT.match(a) and COMMIT.match(b)) and (a, b) == self.commits
        elif name in ('produced_at', 'sealed_at') or (name == 'started_at' and parent == 'runtime') or (name == 'at' and self.truth_access(keys)):
            rule, ok = 'production time', text and bool(ISO.match(a) and ISO.match(b))
        elif name == 'sealed_at_ts' or (name == 'at_ts' and self.truth_access(keys)):
            rule, ok = 'production epoch', number(a) and number(b)
        elif name in DURATIONS or (name == 'duration_ms' and parent == 'runtime') or parent == 'runtime_ms':
            rule, ok = 'duration or size', number(a) and number(b) and a >= 0 and b >= 0
        elif name == 'inputs_opened' or (name == 'path' and parent == 'provenance') or (name == 'sequence_summary_5s' and parent == 'evaluation'):
            ra, rb = (r.rstrip('/') + '/' for r in self.roots)
            rule, ok = 'path under the output root', text and a.startswith(ra) and b.startswith(rb) and a[len(ra):] == b[len(rb):]
        elif name == 'result_sha256':
            oa, ob = self.objects[-1] if self.objects else ({}, {})
            rule, ok = 'score lookup digest', (text and bool(SHA256.match(a) and SHA256.match(b)) and self.trail[-1:] == [name]
                                               and oa.get('kind') == 'MODEL_SCORE_LOOKUP' and ob.get('kind') == 'MODEL_SCORE_LOOKUP')
        elif (name == 'detail' and parent == 'rules') or name == 'evidence_ref' or (name == 'ref' and parent == 'evidence_refs') or name == 'decision_id':
            rule, ok = 'quoted identities', text and self.quoted(a, b)
        return (rule, None) if ok else (None, None)

    def truth_access(self, keys):
        return keys[-2:-1] == ['truth_access'] or (len(self.trail) == 1 and self.line is not None and os.path.basename(self.rel) == 'TRUTH-ACCESS.jsonl')

    def quoted(self, a, b):
        """The two texts are the same except where the recorded one quotes an identity of a recorded record and the replayed one
        quotes an identity of the record at the same path. A run of digits that is no such identity must be the same."""
        qa, qb = TOKEN.findall(a), TOKEN.findall(b)
        return len(qa) == len(qb) and TOKEN.split(a) == TOKEN.split(b) and all((y in self.same[x]) if x in self.same else x == y for x, y in zip(qa, qb))

    # -- the whole comparison ------------------------------------------------------------------------------------------------
    def run(self):
        out = self.out
        if os.path.realpath(self.roots[0]) == os.path.realpath(self.roots[1]):
            self.missing('the recorded directory and the replay directory are the same directory: nothing was compared with anything else')
        files = [dict(), dict()]                             # relative path -> True, for each side
        for n, (root, side) in enumerate(zip(self.roots, SIDES)):
            for top in TOPS:
                regular, odd = listing(root, top)
                files[n].update(dict.fromkeys(regular, True))
                for rel in odd:
                    self.unexplained({'problem': 'a symbolic link or a special file on the %s side: it is not read, so what it holds is not '
                                      'compared' % side}, rel)
            out['files'][side] = len(files[n])
        both = sorted(set(files[0]) & set(files[1]))
        self.one_sided_files(files)

        digests = {}
        for rel in (x for x in both if kind(x) == 'evidence'):       # the evidence pack first: its identities are the inputs
            digests[rel] = tuple(digest(os.path.join(root, rel)) for root in self.roots)
        for n, root in enumerate(self.roots):
            for rel in (x for x in sorted(files[n]) if kind(x) == 'evidence'):
                p = os.path.join(root, rel)
                self.inputs.add(digests[rel][n] if rel in digests else digest(p))
                try:
                    if rel.endswith('.json') and os.path.getsize(p) <= INDEX_MAX:
                        with open(p, 'rb') as f:
                            harvest(parse(f.read()), self.inputs)
                except (OSError, ValueError, RecursionError):
                    pass                                              # an index that is no JSON: its bytes are still compared
        self.inputs.discard(None)
        out['evidence_files'] = sum(1 for x in files[0] if kind(x) == 'evidence')
        out['input_identities'] = len(self.inputs)
        for rel, (ha, hb) in sorted(digests.items()):
            if ha != hb or ha is None:
                self.unexplained({'problem': 'evidence pack file differs byte for byte' if ha and hb else 'evidence pack file cannot be read'}, rel)
        if not out['evidence_files']:
            self.missing('the recorded directory holds no evidence pack')

        summaries = self.summaries(files)
        derived = [(rel, kind(rel)) for rel in both if kind(rel) != 'evidence']
        for how, (pattern, reason) in NOT_COMPARED.items():
            paths = [rel for rel, h in derived if h == how]
            if paths:
                out['not_compared'].append({'kind': pattern, 'reason': reason, 'files': len(paths), 'paths': paths[:20]})
        outside = {}
        for root, side in zip(self.roots, SIDES):
            try:
                outside[side] = sorted(x for x in os.listdir(root) if x not in TOPS)
            except OSError:
                outside[side] = []
        if outside['recorded'] or outside['replay']:
            out['not_compared'].append(dict(outside, kind='top-level entries other than evidence/, run/, eval-seq2/, eval-seq2-2/',
                                            reason='not an output of the four replayed steps: nothing outside the four directories is read'))
        derived = [(rel, how) for rel, how in derived if how not in NOT_COMPARED]
        for rel, how in derived:                                      # pass 1: which identity of one side is which of the other
            digests[rel] = self.declare(rel, how)
        for rel, how in derived:                                      # pass 2: every leaf
            self.compare(rel, how, digests[rel])
        self.episodes(summaries)
        return self.finish()

    def one_sided_files(self, files):
        """A file one side lacks is `missing`. A directory one side lacks is named once, with the number of files below it."""
        for n, (side, other) in enumerate((('replay', 1), ('recorded', 0))):
            gone = {}
            for rel in sorted(set(files[n]) - set(files[other])):
                parts, shown = rel.split('/'), rel
                for depth in range(1, len(parts)):
                    if not os.path.isdir(os.path.join(self.roots[other], *parts[:depth])):
                        shown = '/'.join(parts[:depth]) + '/'
                        break
                gone[shown] = gone.get(shown, 0) + 1
            for shown, k in gone.items():
                self.missing('%s lacks %s' % (side, shown) + (' (%d file%s)' % (k, '' if k == 1 else 's') if shown.endswith('/') else ''))

    def summaries(self, files):
        """The two run summaries (None for one that is absent or unreadable), and who produced each side."""
        docs = []
        for n, side in enumerate(SIDES):
            doc = None
            if 'run/SUMMARY.brain.json' not in files[n]:
                self.missing('%s lacks run/SUMMARY.brain.json' % side)
            else:
                try:
                    with open(os.path.join(self.roots[n], 'run', 'SUMMARY.brain.json'), 'rb') as f:
                        doc = parse(f.read())
                except (OSError, ValueError, RecursionError):
                    doc = None
                if type(doc) is not dict:
                    doc = None
                    self.missing('the run summary of the %s side (run/SUMMARY.brain.json) cannot be read as a JSON object' % side)
            docs.append(doc)
            self.out['produced_by'][side] = doc.get('source_git_sha') if doc else None
        commits = (self.out['produced_by']['recorded'], self.out['produced_by']['replay'])
        self.commits = commits if all(type(x) is str and COMMIT.match(x) for x in commits) else None
        return docs

    def episodes(self, summaries):
        """What the two run summaries say of each episode, and whether any episode was compared at all."""
        out, (sa, sb) = self.out, summaries
        if sa is None or sb is None:
            return self.missing('no episode was compared: a run summary is absent or unreadable')
        listed = [[e for e in s['episodes'] if type(e) is dict and type(e.get('episode_id')) is str] if type(s.get('episodes')) is list else []
                  for s in (sa, sb)]

        def counts(x):
            st = x['models_summary'].get('streams') if type(x.get('models_summary')) is dict else None
            return {k: v.get('status_counts') if type(v) is dict else v for k, v in st.items()} if type(st) is dict else st
        eb = {e.get('episode_id'): e for e in listed[1]}
        for e in listed[0]:
            eid, r = e.get('episode_id'), eb.get(e.get('episode_id'))
            if r is None:
                self.missing('replay summary lacks episode %s' % eid)
                continue
            same = {k: self.strictly(e.get(k), r.get(k))
                    for k in ('decisions', 'n_decisions', 'final_reason', 'incident_id', 'scores_used', 'contract_problems')}
            same['model_status_counts'] = self.strictly(counts(e), counts(r))
            below = sum(1 for x in self.compared if x.startswith('run/%s/' % eid)) if eid else 0
            out['episodes'].append({'episode_id': eid, 'decisions': e.get('n_decisions'), 'same': same, 'files': below})
            if not below:
                self.missing('episode %s: nothing below run/%s/ was compared' % (eid, eid))
        for eid in eb:
            if eid not in [e.get('episode_id') for e in listed[0]]:
                self.missing('recorded summary lacks episode %s' % eid)
        if not out['episodes']:
            self.missing('no episode was compared: the two run summaries name no episode in common')

    @staticmethod
    def strictly(a, b):
        """The same value with the same types all the way down (what the leaf-by-leaf comparison of the summaries also requires)."""
        return json.dumps(a, sort_keys=True) == json.dumps(b, sort_keys=True)

    def finish(self):
        out = self.out
        out['rules'] = [{'rule': rule, 'needs': needs, 'accepted': self.accepted[rule]} for rule, needs in RULES.items()]
        out['references_resolved'] = self.shapes
        out['verdict'] = 'INCOMPLETE' if out['missing'] else 'CONTENT_DIFFERS' if out['unexplained_count'] else 'CONTENT_REPRODUCED'
        return out


def compare(recorded, replay):
    return Comparison(recorded, replay).run()


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--recorded', required=True)
    ap.add_argument('--replay', required=True)
    ap.add_argument('--out')
    a = ap.parse_args(argv)
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    import protected_paths
    why = protected_paths.first_problem([('--out', a.out)])
    if why:
        print('refused: %s' % why, file=sys.stderr)
        return 2
    out = compare(os.path.realpath(os.path.expanduser(a.recorded)), os.path.realpath(os.path.expanduser(a.replay)))
    if a.out:
        with open(a.out, 'x') as f:
            json.dump(out, f, indent=1, sort_keys=True)
            f.write('\n')
    print('%s: evidence files %d (byte-identical unless listed), JSON files %d, ledger files %d (%d lines), other files %d, leaves %d, score records %d; '
          'provenance-only differences %d; unexplained %d; missing %d' % (
              out['verdict'], out['evidence_files'], out['json_files'], out['jsonl_files'], out['jsonl_lines'], out['other_files'], out['leaves'],
              out['score_records'], sum(out['provenance_differences'].values()), out['unexplained_count'], len(out['missing'])))
    for k, v in sorted(out['input_differences'].items()):
        print('  operator-side request differs (not content): %s recorded %s, replay %s' % (k, v['recorded'], v['replay']))
    for e in out['episodes']:
        print('  %s: %s decisions, %d files; %s' % (e['episode_id'], e['decisions'], e['files'],
                                                    ', '.join('%s %s' % (k, 'same' if v else 'DIFFERENT') for k, v in e['same'].items())))
    for r in out['rules']:
        if r['accepted']:
            print('  accepted %7d  %s' % (r['accepted'], r['rule']))
    for x in out['not_compared']:
        print('  NOT COMPARED %s: %s' % (x['kind'], '%d file(s); %s' % (x['files'], x['reason']) if 'files' in x else 'recorded %s; replay %s' % (
            ', '.join(x['recorded']) or '-', ', '.join(x['replay']) or '-')))
    for u in out['unexplained'][:10]:
        said = u.get('problem') or '%s | %s%s' % (u.get('recorded'), u.get('replay'), ' (%s)' % u['why'] if u.get('why') else '')
        print('  UNEXPLAINED %s %s: %s' % (u['file'], u['leaf'], said))
    for m in out['missing'][:10]:
        print('  MISSING %s' % m)
    return {'CONTENT_REPRODUCED': 0, 'CONTENT_DIFFERS': 1, 'INCOMPLETE': 3}[out['verdict']]


if __name__ == '__main__':
    sys.exit(main())
