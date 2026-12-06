"""JSON and time decoding with the semantics the sealed evidence was written for (stdlib only).

The stage files are written by Go (encoding/json, time.Time). The independent evaluator does not run or import Go; it decodes the
same bytes under the same rules where those rules change a value or turn a file unreadable:
  * a file is read as its FIRST JSON value (json.NewDecoder(...).Decode reads one value; trailing bytes are never read);
  * a struct field decodes from an exact key, else from a case-insensitive key match (encoding/json field matching);
  * null or an absent key leaves the zero value; a value of the wrong JSON type makes the document unreadable;
  * time.Time decodes RFC 3339 with an optional fraction (nanosecond resolution); "0001-01-01T00:00:00Z" is the zero time.
"""
import json
import re

ZERO_SEC = -62135596800   # 0001-01-01T00:00:00Z as Unix seconds


class DecodeError(ValueError):
    """The document would be refused for the target shape (the caller treats the file as unreadable)."""


def _no_constants(s):
    raise DecodeError('invalid JSON constant %s' % s)


def _finite_float(s):
    v = float(s)
    if v in (float('inf'), float('-inf')):
        raise DecodeError('number %s out of range' % s)
    return v


_DECODER = json.JSONDecoder(parse_constant=_no_constants, parse_float=_finite_float)


def first_value(raw):
    """The first JSON value of raw (bytes), like json.NewDecoder(r).Decode."""
    try:
        text = raw.decode('utf-8')
    except UnicodeDecodeError as e:
        raise DecodeError(str(e))
    i = len(text) - len(text.lstrip(' \t\r\n'))
    try:
        v, _ = _DECODER.raw_decode(text, i)
    except ValueError as e:
        raise DecodeError(str(e))
    return v


def whole_value(raw):
    """Exactly one JSON value (json.Unmarshal: trailing non-space data refused)."""
    try:
        text = raw.decode('utf-8')
        return _DECODER.decode(text)
    except (UnicodeDecodeError, ValueError) as e:
        raise DecodeError(str(e))


def read_first(path):
    with open(path, 'rb') as f:
        return first_value(f.read())


def lookup(obj, key):
    """encoding/json field matching: exact key first, else the last case-insensitive match (absent: None)."""
    if not isinstance(obj, dict):
        return None
    if key in obj:
        return obj[key]
    low = key.lower()
    hit = None
    for k, v in obj.items():
        if k.lower() == low:
            hit = v
    return hit


def is_number(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool)


def field(obj, key, kind):
    """One typed struct field; null / absent is the zero value, a wrong type raises DecodeError."""
    v = lookup(obj, key)
    if v is None:
        return {'str': '', 'int': 0, 'float': 0.0, 'bool': False, 'time': GoTime.zero(), 'obj': {}, 'list': []}[kind]
    ok = {'str': isinstance(v, str), 'int': isinstance(v, int) and not isinstance(v, bool),
          'float': is_number(v), 'bool': isinstance(v, bool), 'time': isinstance(v, str),
          'obj': isinstance(v, dict), 'list': isinstance(v, list)}[kind]
    if not ok:
        raise DecodeError('field %s: %r is not a %s' % (key, v, kind))
    if kind == 'int' and not (-(1 << 63) <= v < (1 << 63)):
        raise DecodeError('field %s: %r overflows int64' % (key, v))
    if kind == 'float':
        return float(v)
    if kind == 'time':
        return GoTime.parse(v)
    return v


_RFC3339 = re.compile(r'^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(?:([Zz])|([+-])(\d{2}):(\d{2}))$')


def _days_from_civil(y, m, d):
    y -= m <= 2
    era = (y if y >= 0 else y - 399) // 400
    yoe = y - era * 400
    doy = (153 * (m + (-3 if m > 2 else 9)) + 2) // 5 + d - 1
    doe = yoe * 365 + yoe // 4 - yoe // 100 + doy
    return era * 146097 + doe - 719468


def wrap64(n):
    n &= (1 << 64) - 1
    return n - (1 << 64) if n >= 1 << 63 else n


class GoTime(object):
    """An instant with nanosecond resolution: (Unix seconds, nanoseconds)."""
    __slots__ = ('sec', 'nsec')

    def __init__(self, sec, nsec):
        self.sec, self.nsec = sec, nsec

    @classmethod
    def zero(cls):
        return cls(ZERO_SEC, 0)

    @classmethod
    def parse(cls, s):
        m = _RFC3339.match(s)
        if not m:
            raise DecodeError('time %r is not RFC 3339' % s)
        y, mo, d, hh, mm, ss = (int(m.group(i)) for i in range(1, 7))
        if not (1 <= mo <= 12 and 1 <= d <= 31 and hh < 24 and mm < 60 and ss < 60):
            raise DecodeError('time %r out of range' % s)
        dim = [31, 29 if (y % 4 == 0 and (y % 100 != 0 or y % 400 == 0)) else 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][mo - 1]
        if d > dim:
            raise DecodeError('time %r: day out of range' % s)
        frac = m.group(7) or ''
        nsec = int((frac + '000000000')[:9]) if frac else 0
        off = 0
        if m.group(9):
            oh, om = int(m.group(10)), int(m.group(11))
            if oh >= 24 or om >= 60:
                raise DecodeError('time %r: bad offset' % s)
            off = (oh * 3600 + om * 60) * (1 if m.group(9) == '+' else -1)
        sec = _days_from_civil(y, mo, d) * 86400 + hh * 3600 + mm * 60 + ss - off
        return cls(sec, nsec)

    def is_zero(self):
        return self.sec == ZERO_SEC and self.nsec == 0

    def unix(self):
        """float64(t.UnixNano()) / 1e9, with UnixNano's int64 wrap for out-of-range instants."""
        return float(wrap64(self.sec * 1000000000 + self.nsec)) / 1e9

    def key(self):
        return (self.sec, self.nsec)

    def after(self, o):
        return self.key() > o.key()

    def before(self, o):
        return self.key() < o.key()

    def equal(self, o):
        return self.key() == o.key()

    def __repr__(self):
        return 'GoTime(%d, %d)' % (self.sec, self.nsec)
