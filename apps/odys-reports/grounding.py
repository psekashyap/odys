"""The grounding check of an LLM-written incident report (stdlib). The LLM text is untrusted: it is shown only when check()
returns no problem; otherwise the deterministic template report is shown and the problems are recorded.

`bundle` is the report input (report_input.build_bundle): the only facts the text may state.

Rules
  structure   the text starts with `## Summary`; it holds exactly the sections SECTIONS, once each, in that order, each
              non-empty; no other heading; at most MAX_CHARS characters.
  markup      no HTML (a tag or an entity), no Markdown link or image, no URL or scheme, no backtick: the UI renders text.
  citations   a citation is `[ev:<id>]` (several may share brackets: `[ev:a, ev:b]`); every cited id is an id of
              bundle['evidence']; any other bracketed text is refused.
  sentences   every sentence of `Likely root cause` and `Evidence` carries at least one citation (a sentence ends at
              . ! or ? followed by white space, or at a line end; a list item is a line).
  confidence  `Likely root cause` states the decision's confidence (decision.confidence.value), as the number or as
              that number times 100 with %.
  suggestions no suggested action (should, ought to, suggest, advise, consider, next step, we/I recommend): the text
              restates what ODYS knows; it never decides or suggests.
  numbers     every number in the text appears in the bundle, compared after the normalisation below, exactly (no
              tolerance, no rounding):
                - citations and their ids are removed first; a digit run glued to a preceding letter, digit, '_', '.'
                  or '<letter|digit|_>-' is part of a name (svc-001, M1, p99, d001, ev-2) and is not a number;
                - timestamps (YYYY-MM-DDTHH:MM:SS[.f]Z) compare as instants with the bundle's timestamps (".000" and no
                  fraction are the same instant); clock times (HH:MM:SS[.f][Z]) with the clock part of a bundle
                  timestamp or a clock time written in a bundle string; dates (YYYY-MM-DD) with their dates;
                - a number is an int or a decimal, optionally negative (a '-' after white space or at the start);
                  values compare as decimals (0.80 = 0.8; 0.73 != 0.733);
                - a percentage (N% or N percent) is allowed when N or N/100 is in the bundle;
                - a duration (N ms|s|sec|secs|second(s)|min|mins|minute(s)|h|hr|hrs|hour(s)) is converted to seconds and
                  allowed when that number of seconds (or N itself, for seconds) is in the bundle;
                - the spelled-out numbers two..twenty, hundred, thousand and million count as numbers;
                - a hedge before a number (approximately, roughly, about, around, nearly, almost, circa, ~, ≈) is refused.
              The allowed set is every numeric value of the bundle (booleans excluded) plus every number, percentage
              (N and N/100), duration (N and its seconds), timestamp and clock time written inside the bundle's strings,
              found with the same rules.
"""
import collections
import datetime
import decimal
import re

SECTIONS = ('Summary', 'Impact', 'Timeline', 'Likely root cause', 'Evidence', 'Actions taken and rejected', 'Recovery',
            'Open questions')
CITED_SECTIONS = ('Likely root cause', 'Evidence')
MAX_CHARS = 20000

ID = r'[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}'
CITATION = re.compile(r'\[ev:%s(?:\s*,\s*ev:%s)*\]' % (ID, ID))
CITED_ID = re.compile(r'ev:(%s)' % ID)
TIMESTAMP = re.compile(r'(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(\.\d+)?Z')
CLOCK = re.compile(r'(?<![0-9:])(\d{2}):(\d{2}):(\d{2})(\.\d+)?Z?(?![0-9:])')
DATE = re.compile(r'(?<![0-9-])(\d{4})-(\d{2})-(\d{2})(?![0-9])')
UNITS = {'%': 'pct', 'percent': 'pct', 'ms': 0.001, 'millisecond': 0.001, 'milliseconds': 0.001, 's': 1, 'sec': 1, 'secs': 1,
         'second': 1, 'seconds': 1, 'min': 60, 'mins': 60, 'minute': 60, 'minutes': 60, 'h': 3600, 'hr': 3600, 'hrs': 3600,
         'hour': 3600, 'hours': 3600}
NUMBER = re.compile(r'(?<![A-Za-z0-9_.])(?<![A-Za-z0-9_]-)(-?\d+(?:\.\d+)?)(?:\s?(%|percent\b|milliseconds?\b|ms\b|seconds?\b|'
                    r'secs?\b|s\b|minutes?\b|mins?\b|min\b|hours?\b|hrs?\b|hr\b|h\b))?')
WORDS = {'two': 2, 'three': 3, 'four': 4, 'five': 5, 'six': 6, 'seven': 7, 'eight': 8, 'nine': 9, 'ten': 10, 'eleven': 11,
         'twelve': 12, 'thirteen': 13, 'fourteen': 14, 'fifteen': 15, 'sixteen': 16, 'seventeen': 17, 'eighteen': 18,
         'nineteen': 19, 'twenty': 20, 'hundred': 100, 'thousand': 1000, 'million': 1000000}
WORD = re.compile(r'\b(%s)\b' % '|'.join(WORDS), re.I)
HEDGE = re.compile(r'(\b(approximately|roughly|about|around|nearly|almost|circa)\s+-?\d|[~≈]\s*-?\d)', re.I)
SUGGESTION = re.compile(r'\b(should|ought to|suggest\w*|advis\w*|consider\w*|next steps?|we recommend|i recommend)\b', re.I)
HTML = re.compile(r'<\s*/?\s*[A-Za-z!?]|&[A-Za-z]+;|&#\d+;')
LINK = re.compile(r'\]\s*\(|!\[')
URL = re.compile(r'(https?://|www\.|\b(javascript|data|file|ftp|mailto|vbscript):)', re.I)
HEADING = re.compile(r'^\s{0,3}#{1,6}\s*(.*?)\s*#*\s*$')
SENTENCE_END = re.compile(r'(?<=[.!?])\s+')

Allowed = collections.namedtuple('Allowed', 'numbers instants clocks dates ids')


def dec(s):
    return decimal.Decimal(str(s))


def _instant(m):
    t = datetime.datetime(int(m.group(1)), int(m.group(2)), int(m.group(3)), int(m.group(4)), int(m.group(5)), int(m.group(6)),
                          tzinfo=datetime.timezone.utc)
    return dec(int(t.timestamp())) + (dec('0' + m.group(7)) if m.group(7) else 0)


def _clock_of(h, m, s, frac):
    frac = (frac or '').rstrip('0').rstrip('.')
    return '%s:%s:%s%s' % (h, m, s, frac)


def _tokens(text):
    """Facts written in one string: (instants, clocks, dates, [(value, unit)], [spelled numbers]). Clocks and dates hold
    those of the timestamps first (n_ts of each), then the free-standing ones."""
    instants, clocks, dates = [], [], []
    for m in TIMESTAMP.finditer(text):
        instants.append(_instant(m))
        clocks.append(_clock_of(m.group(4), m.group(5), m.group(6), m.group(7)))
        dates.append('%s-%s-%s' % (m.group(1), m.group(2), m.group(3)))
    text = TIMESTAMP.sub(' ', text)
    clocks += [_clock_of(*m.groups()) for m in CLOCK.finditer(text)]
    text = CLOCK.sub(' ', text)
    dates += [m.group(0) for m in DATE.finditer(text)]
    text = DATE.sub(' ', text)
    numbers = [(dec(m.group(1)), (m.group(2) or '').lower()) for m in NUMBER.finditer(text)]
    words = [WORDS[m.group(1).lower()] for m in WORD.finditer(text)]
    return instants, clocks, dates, numbers, words


def allowed(bundle):
    """The facts a report may state: numbers (decimals), instants, clock times, dates and the citable evidence ids."""
    nums, instants, clocks, dates = set(), set(), set(), set()

    def walk(v):
        if isinstance(v, bool) or v is None:
            return
        if isinstance(v, (int, float)):
            nums.add(dec(repr(v)) if isinstance(v, float) else dec(v))
        elif isinstance(v, str):
            i, c, d, n, w = _tokens(v)
            instants.update(i)
            clocks.update(c)
            dates.update(d)
            nums.update(dec(x) for x in w)
            for value, unit in n:
                nums.add(value)
                u = UNITS.get(unit)
                if u == 'pct':
                    nums.add(value / 100)
                elif u:
                    nums.add(value * dec(u))
        elif isinstance(v, dict):
            for x in v.values():
                walk(x)
        elif isinstance(v, (list, tuple)):
            for x in v:
                walk(x)
    walk(bundle)
    ids = {e.get('id') for e in bundle.get('evidence') or [] if isinstance(e, dict)}
    return Allowed(nums, instants, clocks, dates, ids)


def _sections(text, problems):
    found, cur, pre = [], None, []
    for line in text.split('\n'):
        m = HEADING.match(line)
        if m:
            if not line.startswith('## ') or m.group(1) not in SECTIONS:
                problems.append('heading %r is not one of the report sections' % line.strip()[:60])
                continue
            cur = [m.group(1), []]
            found.append(cur)
        elif cur is None:
            if line.strip():
                pre.append(line)
        else:
            cur[1].append(line)
    if pre:
        problems.append('text before the first section (## Summary)')
    names = [s for s, _ in found]
    if names != list(SECTIONS):
        problems.append('the sections must be exactly %s in order (found %s)' % (', '.join(SECTIONS), ', '.join(names) or 'none'))
    for name, lines in found:
        if not '\n'.join(lines).strip():
            problems.append('section %s is empty' % name)
    return {name: '\n'.join(lines) for name, lines in found}


def _sentences(body):
    for line in body.split('\n'):
        line = re.sub(r'^\s*([-*+]|\d+\.)\s+', '', line).strip()
        for s in SENTENCE_END.split(line):
            if s.strip():
                yield s.strip()


def check(text, bundle):
    """[problem] of an LLM-written report against its bundle; [] when it may be shown."""
    if not isinstance(text, str) or not text.strip():
        return ['the text is empty']
    if len(text) > MAX_CHARS:
        return ['the text is too long (%d characters, at most %d)' % (len(text), MAX_CHARS)]
    p = []
    ok = allowed(bundle)
    if HTML.search(text):
        p.append('HTML markup is not allowed')
    if LINK.search(text):
        p.append('a Markdown link or image is not allowed')
    if URL.search(text):
        p.append('a URL or scheme is not allowed')
    if '`' in text:
        p.append('code (a backtick) is not allowed')
    m = SUGGESTION.search(text)
    if m:
        p.append('a suggested action (%r): the report restates what ODYS knows and never suggests' % m.group(0))
    sections = _sections(text, p)
    for c in CITATION.finditer(text):
        for i in CITED_ID.findall(c.group(0)):
            if i not in ok.ids:
                p.append('cites %s, which is not evidence of this decision' % i)
    bare = CITATION.sub(' ', text)
    for b in re.findall(r'\[[^\]]*\]?', bare):
        p.append('a bracket that is not a citation [ev:<id>]: %r' % b[:40])
    for name in CITED_SECTIONS:
        for s in _sentences(sections.get(name, '')):
            if not CITATION.search(s):
                p.append('a sentence in %s without a citation: %r' % (name, s[:80]))
    conf = ((bundle.get('decision') or {}).get('confidence') or {}).get('value')
    if conf is not None and 'Likely root cause' in sections:
        _, _, _, nums, _ = _tokens(CITATION.sub(' ', sections['Likely root cause']))
        c = dec(repr(conf)) if isinstance(conf, float) else dec(conf)
        if not any(v == c or (UNITS.get(u) == 'pct' and v / 100 == c) for v, u in nums):
            p.append('Likely root cause does not state the confidence (%s)' % conf)
    for m in HEDGE.finditer(bare):
        p.append('an approximate number (%r): numbers are copied exactly' % m.group(0).strip())
    headless = '\n'.join(line for line in bare.split('\n') if not HEADING.match(line))
    instants, clocks, dates, nums, words = _tokens(headless)
    for m in TIMESTAMP.finditer(headless):
        if _instant(m) not in ok.instants:
            p.append('timestamp %s is not in the evidence' % m.group(0))
    for c in clocks[len([1 for _ in TIMESTAMP.finditer(headless)]):]:
        if c not in ok.clocks:
            p.append('clock time %s is not in the evidence' % c)
    for d in dates[len([1 for _ in TIMESTAMP.finditer(headless)]):]:
        if d not in ok.dates:
            p.append('date %s is not in the evidence' % d)
    for w in WORD.finditer(headless):
        if dec(WORDS[w.group(1).lower()]) not in ok.numbers:
            p.append('number %r (twelve, hundred, ...) is not in the evidence' % w.group(1).lower())
    for value, unit in nums:
        u = UNITS.get(unit)
        if u == 'pct':
            good = value in ok.numbers or value / 100 in ok.numbers
        elif u:
            good = value * dec(u) in ok.numbers
        else:
            good = value in ok.numbers
        if not good:
            p.append('number %s%s is not in the evidence' % (value, (' ' + unit) if unit else ''))
    return p
