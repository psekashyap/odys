"""Field-spec primitives shared by the iface modules (stdlib only; private to ops/factory/v2/iface).

A spec checks one value and appends `path: problem` strings to `out`; it never raises on bad input. Objects are strict by default
(unknown keys refused); `Obj(open=True)` is used only where a section's content is owned by another module (for example the
experiment-contract.v1 sections carried into v2 unchanged). `walk()` yields (path, spec) for every leaf actually present, so the
tests can corrupt each sha256 / timestamp field of an example generically.
"""
import datetime
import math
import re

from .. import common

SHA_RE = re.compile(r'^[0-9a-f]{64}$')
TS_RE = re.compile(r'^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?Z$')
NAME_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._:/#+-]{0,127}$')     # ids that may carry upper case (Q01-EFFECT, F-POD-CRASH)
LID_RE = common.ID_RE                                               # lowercase ids (profile_id, policy_id, ...)
FAMILY_RE = re.compile(r'^F[0-9]{2}$')
DNS_RE = re.compile(r'^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$')
LE_RE = re.compile(r'^(\+Inf|[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?)$')  # histogram bucket upper bound (Prometheus `le`)
PROVENANCES = ('MEASURED', 'V1_REFERENCE', 'ESTIMATE', 'DECLARED')  # = derive.PROVENANCES = contract_builder.PROVENANCES (tested)


def _p(path, k):
    return '%s.%s' % (path, k) if path else str(k)


def is_num(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v)


def ts_epoch(s):
    """Epoch seconds of an RFC 3339 Z timestamp (validated by Ts)."""
    base, _, frac = s.rstrip('Z').partition('.')
    t = datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp()
    return t + (float('0.' + frac) if frac else 0.0)


class Spec:
    kind = 'any'

    def check(self, v, path, out):
        raise NotImplementedError

    def walk(self, v, path, keys=()):
        yield path, self, keys


class Any(Spec):
    def __init__(self, *types):
        self.types = types

    def check(self, v, path, out):
        if self.types and (not isinstance(v, self.types) or (isinstance(v, bool) and bool not in self.types)):
            out.append('%s: must be %s' % (path, '|'.join(t.__name__ for t in self.types)))


class Str(Spec):
    kind = 'str'

    def __init__(self, rx=None, max_len=4096):
        self.rx, self.max_len = rx, max_len

    def check(self, v, path, out):
        if not isinstance(v, str) or not v.strip() or len(v) > self.max_len:
            out.append('%s: must be a non-empty string of at most %d chars' % (path, self.max_len))
        elif self.rx is not None and not self.rx.fullmatch(v):
            out.append('%s: %r must match %s' % (path, v[:80], self.rx.pattern))


class Sha(Spec):
    kind = 'sha'

    def check(self, v, path, out):
        if not isinstance(v, str) or not SHA_RE.fullmatch(v):
            out.append('%s: must be a 64-hex lowercase sha256' % path)


class Ts(Spec):
    kind = 'ts'

    def check(self, v, path, out):
        if not isinstance(v, str) or not TS_RE.fullmatch(v):
            out.append('%s: must be an RFC 3339 UTC timestamp ending in Z' % path)
            return
        try:
            ts_epoch(v)
        except ValueError:
            out.append('%s: %r is not a calendar instant' % (path, v))


class Int(Spec):
    def __init__(self, lo=None, hi=None):
        self.lo, self.hi = lo, hi

    def check(self, v, path, out):
        if not isinstance(v, int) or isinstance(v, bool) or (self.lo is not None and v < self.lo) or (self.hi is not None and v > self.hi):
            out.append('%s: must be an integer in [%s, %s]' % (path, self.lo, self.hi))


class Num(Spec):
    """A finite number in [lo, hi]; lo_open / hi_open make an end exclusive."""

    def __init__(self, lo=None, hi=None, lo_open=False, hi_open=False):
        self.lo, self.hi, self.lo_open, self.hi_open = lo, hi, lo_open, hi_open

    def check(self, v, path, out):
        ok = is_num(v)
        if ok and self.lo is not None:
            ok = v > self.lo if self.lo_open else v >= self.lo
        if ok and self.hi is not None:
            ok = v < self.hi if self.hi_open else v <= self.hi
        if not ok:
            out.append('%s: must be a finite number in %s%s, %s%s' % (path, '(' if self.lo_open else '[', self.lo, self.hi,
                                                                     ')' if self.hi_open else ']'))


class Bool(Spec):
    def check(self, v, path, out):
        if not isinstance(v, bool):
            out.append('%s: must be a boolean' % path)


class Enum(Spec):
    def __init__(self, *values):
        self.values = values

    def check(self, v, path, out):
        if isinstance(v, bool) or v not in self.values:
            out.append('%s: %r must be one of %s' % (path, v, list(self.values)))


class Const(Spec):
    def __init__(self, value):
        self.value = value

    def check(self, v, path, out):
        if type(v) is not type(self.value) or v != self.value:
            out.append('%s: must be %r' % (path, self.value))


class Nullable(Spec):
    def __init__(self, spec):
        self.spec = spec

    def check(self, v, path, out):
        if v is not None:
            self.spec.check(v, path, out)

    def walk(self, v, path, keys=()):
        if v is not None:
            yield from self.spec.walk(v, path, keys)


class Obj(Spec):
    kind = 'obj'

    def __init__(self, required=None, optional=None, open=False):
        self.required, self.optional, self.open = dict(required or {}), dict(optional or {}), open

    def check(self, v, path, out):
        if not isinstance(v, dict):
            out.append('%s: must be an object' % (path or 'record'))
            return
        for k, s in self.required.items():
            if k not in v:
                out.append('%s: is required' % _p(path, k))
            else:
                s.check(v[k], _p(path, k), out)
        for k, s in self.optional.items():
            if k in v:
                s.check(v[k], _p(path, k), out)
        if not self.open:
            for k in sorted(set(v) - set(self.required) - set(self.optional), key=str):
                out.append('%s: is not a known field' % _p(path, k))

    def walk(self, v, path, keys=()):
        yield path, self, keys
        if isinstance(v, dict):
            for k, s in list(self.required.items()) + list(self.optional.items()):
                if k in v:
                    yield from s.walk(v[k], _p(path, k), keys + (k,))


class List(Spec):
    def __init__(self, item, min_len=0, max_len=10000):
        self.item, self.min_len, self.max_len = item, min_len, max_len

    def check(self, v, path, out):
        if not isinstance(v, list) or not self.min_len <= len(v) <= self.max_len:
            out.append('%s: must be a list of %d..%d items' % (path, self.min_len, self.max_len))
            return
        for i, x in enumerate(v):
            self.item.check(x, '%s[%d]' % (path, i), out)

    def walk(self, v, path, keys=()):
        yield path, self, keys
        if isinstance(v, list):
            for i, x in enumerate(v):
                yield from self.item.walk(x, '%s[%d]' % (path, i), keys + (i,))


class Map(Spec):
    def __init__(self, value, key_rx=NAME_RE, min_len=0, max_len=10000):
        self.value, self.key_rx, self.min_len, self.max_len = value, key_rx, min_len, max_len

    def check(self, v, path, out):
        if not isinstance(v, dict) or not self.min_len <= len(v) <= self.max_len:
            out.append('%s: must be an object of %d..%d entries' % (path, self.min_len, self.max_len))
            return
        for k in sorted(v, key=str):
            if not isinstance(k, str) or (self.key_rx is not None and not self.key_rx.fullmatch(k)):
                out.append('%s: key %r must match %s' % (path, k, self.key_rx.pattern if self.key_rx else 'a string'))
            else:
                self.value.check(v[k], _p(path, k), out)

    def walk(self, v, path, keys=()):
        yield path, self, keys
        if isinstance(v, dict):
            for k in sorted(v, key=str):
                yield from self.value.walk(v[k], _p(path, k), keys + (k,))


class Scalar(Spec):
    """A JSON scalar label value (string, finite number, bool or null)."""

    def check(self, v, path, out):
        if not (v is None or isinstance(v, (str, bool)) or is_num(v)):
            out.append('%s: must be a string, finite number, boolean or null' % path)


def Ref(schema=None, extra=None):
    """A sha-pinned reference to another record: {schema, sha256} (+ path / id where given)."""
    req = {'schema': Const(schema) if schema else Str(NAME_RE), 'sha256': Sha()}
    return Obj(req, dict({'path': Str(), 'id': Str(NAME_RE)}, **(extra or {})))


def PNum(value=None):
    """derive.num / contract_builder.num provenance triple {value, provenance, source} (+ at / evidence_id / n / ci)."""
    return Obj({'value': value or Any(int, float), 'provenance': Enum(*PROVENANCES), 'source': Str()},
               {'at': Ts(), 'evidence_id': Str(), 'n': Num(0), 'ci': List(Any(int, float), 2, 2), 'unit': Str()})


def run(spec, obj, *rules):
    """Structural check, then (only on a structurally valid record) each semantic rule(obj, out). Deterministic order."""
    out = []
    spec.check(obj, '', out)
    if not out:
        for r in rules:
            r(obj, out)
    return out


def stamp_rule(obj, out, key='content_sha256'):
    if not common.verify_stamp(obj, key):
        out.append('%s: is not the sha256 of the canonical record without it (common.stamp)' % key)


def ref(rec, **extra):
    """The {schema, sha256} reference of a stamped iface record."""
    r = {'schema': rec['schema'], 'sha256': rec['content_sha256']}
    r.update(extra)
    return r


def fields_of_kind(spec, obj, kind):
    """[(path, keys)] of every present leaf of `kind` ('sha' | 'ts') in obj; keys index the value (set_keys)."""
    return [(p, k) for p, s, k in spec.walk(obj, '') if getattr(s, 'kind', None) == kind]


def set_keys(obj, keys, value):
    cur = obj
    for k in keys[:-1]:
        cur = cur[k]
    cur[keys[-1]] = value


# worldgen/overrides.go + traffic bounds (class S; the Go side stays authoritative; mirrored here so a producer fails early).
MAX_TARGETED_STREAMS = 2
MAX_TARGETED_STREAM_MILLI_RPS = 3000
INGRESS_CEILING_MILLI_RPS = 3000


def targeted_load_rule(streams, path, out, front_door_peak_milli=None, allowed_services=None):
    """overrides.go TargetedLoad + CheckExternalLoad: <= 2 streams in service order, each 1..3000 milli-rps, sum <= 3000 and front
    door planned peak + sum <= the 3.0 rps ingress ceiling; services must be non-front-door services of the world when given."""
    names = [s['service'] for s in streams]
    if len(streams) > MAX_TARGETED_STREAMS:
        out.append('%s: %d streams, at most %d' % (path, len(streams), MAX_TARGETED_STREAMS))
    if names != sorted(names) or len(set(names)) != len(names):
        out.append('%s: streams must be in service order, each service once' % path)
    total = sum(s['milli_rps'] for s in streams)
    if total > MAX_TARGETED_STREAM_MILLI_RPS:
        out.append('%s: %d milli-rps in all, at most %d' % (path, total, MAX_TARGETED_STREAM_MILLI_RPS))
    if streams and front_door_peak_milli is not None and front_door_peak_milli + total > INGRESS_CEILING_MILLI_RPS:
        out.append('%s: front door %d + targeted %d milli-rps exceeds the %d ingress ceiling' % (
            path, front_door_peak_milli, total, INGRESS_CEILING_MILLI_RPS))
    if allowed_services is not None:
        for n in names:
            if n not in allowed_services:
                out.append('%s: %s is not a non-front-door service of the world' % (path, n))


def PVal(value=None):
    """A {value, provenance} number (1.2); source / at / evidence_id / n / ci / unit optional."""
    return Obj({'value': value or Any(int, float), 'provenance': Enum(*PROVENANCES)},
               {'source': Str(), 'at': Ts(), 'evidence_id': Str(), 'n': Num(0), 'ci': List(Any(int, float), 2, 2), 'unit': Str()})


def le_value(k):
    return math.inf if k == '+Inf' else float(k)


def cumulative_rule(h, at, out, bounds=None):
    """Latency `le` maps are CUMULATIVE Prometheus buckets (derive.quantile_from_buckets): counts never decrease with le, the
    +Inf bucket is present and holds the total; with bounds, every finite le is one of them."""
    if '+Inf' not in h:
        out.append('%s: a cumulative le map carries the +Inf bucket (the total)' % at)
    vals = [h[k] for k in sorted(h, key=le_value)]
    if any(b < a for a, b in zip(vals, vals[1:])):
        out.append('%s: le counts must be cumulative (non-decreasing in le)' % at)
    if bounds is not None:
        extra = sorted((k for k in h if k != '+Inf' and float(k) not in bounds), key=le_value)
        if extra:
            out.append('%s: buckets %s are not in histogram_bounds_s' % (at, extra))
