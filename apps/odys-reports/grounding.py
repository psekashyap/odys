"""The grounding check of an LLM-written incident report (stdlib). The LLM text is untrusted: it is shown only when check()
returns no problem; otherwise the deterministic template report is shown and the problems are recorded. The check fails
closed: whatever it cannot prove is in the bundle is refused, and the template is the safe default.

`bundle` is the report input (report_input.build_bundle): the only facts the text may state.

The narrator writes only the NARRATIVE sections (what happened and why). The sections that can carry advice, TEMPLATE_ONLY
(Actions taken and rejected, Recovery, Open questions), are always the template's, rendered from ODYS's records (what
ODYS proposed and did, the governance verdict, the connector's answer, what ODYS left unresolved): an answer that holds
one of them is refused, and an accepted narrative is shown followed by the template's own TEMPLATE_ONLY sections
(template.compose). Phase 2 (remediation suggestions) is not built, so no text the narrator writes may suggest an action.

Rules
  characters  ASCII, the typographic marks TYPOGRAPHY and the non-ASCII characters the bundle's strings use; no control
              or invisible character; no numeral other than the ASCII digits (no superscript, fraction, roman, circled,
              fullwidth or other-script digit).
  structure   the text starts with `## Summary`; it holds exactly the sections NARRATIVE, once each, in that order, each
              non-empty; no other heading in any Markdown form (ATX, setext underline, a heading inside a list item, a
              horizontal rule); at most MAX_CHARS characters.
  markup      no HTML or entity (no '<', no '&' before a letter, digit or '#'), no '>' (a quote block or a comparison), no
              '|' (a table), no backslash, no backtick, no Markdown link, image or reference definition (`](`, `![`, `]:`),
              no URL, scheme (`word:` followed by text), `//`, `www.`, domain name (host.tld, unless the bundle writes it)
              or e-mail address: the UI renders text and the .md file opens in Markdown viewers.
  citations   a citation is `[ev:<id>]` (several may share brackets: `[ev:a, ev:b]`); every cited id is an id of
              bundle['evidence']; any other bracket, and any `ev:` outside a valid citation, is refused.
  clauses     in every NARRATIVE section every clause carries a citation: each claims something of the incident (its
              cause above all), so each names its evidence. A clause ends at a line end and at . ! ? ... ; : ( ) and at a
              joining mark: an em or en dash (an en dash between two digits is a range), a spaced hyphen, a middle dot, a
              bullet, a slash, a pipe or a quote that closes before one opens (a '.' or ':' between two digits, and a '.',
              ':', '/' or dash inside a word the bundle writes, do not end one; a leading label of one to three
              capitalised words or bundle words before ':' belongs to its clause). A clause joined to another by 'and'
              or a comma cannot be told apart at this level: an uncited claim joined so rides with the cited one; the
              advice rules below still read every comma segment.
  confidence  `Likely root cause` states the decision's confidence (decision.confidence.value), as the number or as
              that number times 100 with %.
  suggestions no modal verb (should, shall, could, would, might, may, must, can, will, ought, need(s) to, have/has to, had
              better, want(s) to), no recommend/suggest/advise/consider/propose/urge/encourage in any inflection, no
              deontic word (required, needed, necessary, warranted, the fix, remedy, solution, mitigation, ...), no '<be>
              to <verb>' ('the fix is to roll back'), no 'next step', 'to prevent', 'going forward', 'you', 'please', 'let
              us', no 'to' before an imperative verb ('time to roll back'). Every clause, every segment after a label's
              ':' and every comma segment that opens with a joining word (so, then, thus, and, ...) begins with its
              subject: a determiner, pronoun, preposition or conjunction (STARTERS), a number, a citation, a capitalised
              word the bundle writes, or a word that cannot be a bare imperative (a past form in -ed, a plural or third
              person in -s); a clause that begins otherwise may be an imperative of any verb ('Pin svc-001 ...'), so it
              is refused without a list of verbs. No comma segment begins with an imperative verb (IMPERATIVES). ODYS's
              own wording, a clause of two words and twelve characters or more copied from a bundle string, is not
              looked at for these.
  times       a timestamp (date, clock and offset: Z, UTC, GMT or +HH:MM) is compared as one instant with the bundle's;
              one without an offset is refused. A bare clock time HH:MM:SS[.f][Z] is allowed when it is the clock of a
              bundle instant or a clock the bundle writes; with any other offset, or without seconds (HH:MM, unless the
              bundle writes it), it is refused. A date (bare, or the date of a timestamp) and a bare clock in one
              paragraph or list item (its soft-wrapped lines joined, as Markdown joins them) must make a bundle instant.
              Dates (YYYY-MM-DD) compare with the bundle's dates. 'am', 'pm', 'noon', 'midnight', "o'clock", a month
              name beside a number, and a weekday, month or relative day ('Tuesday', 'November', 'yesterday', 'last
              night') the bundle does not write are refused.
  numbers     every numeric token appears in the bundle, compared exactly (no tolerance, no rounding):
                - a plain number (an int or a decimal, optionally negative; a Unicode minus or dash counts as '-')
                  compares as a decimal (0.80 = 0.8; 0.73 != 0.733); N% or N percent when N/100 is in the bundle, or N
                  is itself a percentage there (written N% in a bundle string, or the value of a *pct* / *percent* key);
                - a duration (ms, s, min, h, d, day, week, month = 30 days, year = 365 days, in words or glued) is
                  converted to seconds and that value must be in the bundle; a magnitude (k, M, G, B, thousand, million,
                  billion, dozen, ...) multiplies the number;
                - any other token with a digit (svc-001, p99, top-500, x4000, 15k, 3e5, .97, 1st, v1.2, 7,000) must be a
                  token the bundle writes, character for character;
                - a spelled-out number (zero..nineteen, twenty..ninety and their compounds, hundred, thousand,
                  million, billion, trillion, dozen, half, quarter, once, twice, thrice, single, double(d), triple(d),
                  N-fold with a number word for N, the ordinals) is read as its value and must be in the bundle. It fails
                  closed: any other word made of number parts (Fortyseven, thirds, halved, lakh, ...) and a fraction in
                  words ('a fifth', 'one third', 'two-thirds') are refused; 'hundreds', 'thousands', 'dozens', ... and a
                  hedge or bound (approximately, roughly, about, around, nearly, almost, circa, some, more/less/fewer
                  than, at least, at most, up to, over, under, above, below, ~, >=, ...) before a number are refused; a
                  roman numeral of any case and length (V, iv, XII) is a token the bundle must write.
              The allowed set is every numeric value of the bundle (booleans excluded) plus every number, percentage
              (N and N/100), duration (N and its seconds), spelled-out number, timestamp, clock time and date written
              inside the bundle's strings, found with the same rules.
"""
import collections
import datetime
import decimal
import re
import unicodedata

SECTIONS = ('Summary', 'Impact', 'Timeline', 'Likely root cause', 'Evidence', 'Actions taken and rejected', 'Recovery',
            'Open questions')
NARRATIVE = SECTIONS[:5]          # written by the narrator (and by the template, when it is shown)
TEMPLATE_ONLY = SECTIONS[5:]      # always the template's: the sections that can carry advice
CITED_SECTIONS = NARRATIVE
MAX_CHARS = 20000

ID = r'[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}'
CITATION = re.compile(r'\[ev:%s(?:\s*,\s*ev:%s)*\]' % (ID, ID))
CITED_ID = re.compile(r'ev:(%s)' % ID)
CITE = '\ue000'      # a checked citation, in the text the clause and number rules read
KEEP = '\ue001'      # a '.' or ':' inside a word the bundle writes, which ends no clause
QUOTE = ' Q\ue002 '  # ODYS's own wording, in the text the suggestion rules read

DASH_CHARS = '\u2010\u2011\u2012\u2013\u2014\u2015\u2212\ufe58\ufe63\uff0d'
TYPOGRAPHY = set('\u2018\u2019\u201c\u201d\u2026\u00b7\u2022\u00d7\u2039\u203a\u00a0' + DASH_CHARS)
DASHES = dict.fromkeys(map(ord, DASH_CHARS), '-')
DASHES[0xa0] = ' '

TIMESTAMP = re.compile(r'(?<![\w.])(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})(?::(\d{2})(\.\d+)?)?'
                       r'(?:\s?(Z|UTC|GMT)\b|([+-])(\d{2}):?(\d{2})\b|(Z))?')
CLOCK = re.compile(r'(?<![\w.:])(\d{1,2}):(\d{2})(?::(\d{2})(\.\d+)?)?(?:\s?(Z|UTC|GMT)\b|([+-])(\d{2}):?(\d{2})\b|(Z))?(?![\d:])')
DATE = re.compile(r'(?<![\w.-])(\d{4})-(\d{2})-(\d{2})(?![\w-])')

UNITS = {'ms': '0.001', 'msec': '0.001', 'millisecond': '0.001', 'milliseconds': '0.001', 's': '1', 'sec': '1', 'secs': '1',
         'second': '1', 'seconds': '1', 'm': '60', 'min': '60', 'mins': '60', 'minute': '60', 'minutes': '60', 'h': '3600',
         'hr': '3600', 'hrs': '3600', 'hour': '3600', 'hours': '3600', 'd': '86400', 'day': '86400', 'days': '86400',
         'w': '604800', 'wk': '604800', 'wks': '604800', 'week': '604800', 'weeks': '604800', 'month': '2592000',
         'months': '2592000', 'mo': '2592000', 'y': '31536000', 'yr': '31536000', 'yrs': '31536000', 'year': '31536000',
         'years': '31536000'}
GLUED_UNITS = ('ms', 's', 'sec', 'secs', 'min', 'mins', 'h', 'hr', 'hrs', 'd', 'w', 'wk', 'y', 'yr')
MAGNITUDES = {'k': '1000', 'K': '1000', 'thousand': '1000', 'M': '1000000', 'mn': '1000000', 'million': '1000000',
              'G': '1000000000', 'B': '1000000000', 'bn': '1000000000', 'billion': '1000000000', 'trillion': '1000000000000',
              'hundred': '100', 'dozen': '12'}
PERCENT = ('%', 'percent', 'per cent', 'pct')

CARDINALS = dict(zip('zero one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen '
                     'seventeen eighteen nineteen'.split(), range(20)))
CARDINALS.update(zip('twenty thirty forty fourty fifty sixty seventy eighty ninety'.split(), (20, 30, 40, 40, 50, 60, 70, 80, 90)))
SCALES = {'hundred': 100, 'thousand': 1000, 'million': 10 ** 6, 'billion': 10 ** 9, 'trillion': 10 ** 12}
ORDINALS = dict(zip('first second third fourth fifth sixth seventh eighth ninth tenth eleventh twelfth thirteenth fourteenth '
                    'fifteenth sixteenth seventeenth eighteenth nineteenth twentieth thirtieth fortieth fiftieth sixtieth '
                    'seventieth eightieth ninetieth hundredth thousandth millionth'.split(),
                    list(range(1, 21)) + [30, 40, 50, 60, 70, 80, 90, 100, 1000, 10 ** 6]))
OTHER_WORDS = {'dozen': 12, 'half': decimal.Decimal('0.5'), 'quarter': decimal.Decimal('0.25'), 'once': 1, 'twice': 2,
               'thrice': 3, 'single': 1, 'double': 2, 'doubled': 2, 'doubles': 2, 'doubling': 2, 'triple': 3, 'tripled': 3,
               'triples': 3, 'tripling': 3, 'quadruple': 4, 'quadrupled': 4, 'couple': 2}
# a word made only of number parts: read by _numwords when it can, else refused (fail closed: Fortyseven, thirds, halved)
NUMBERISH = re.compile(r'(?:zero|one|two|three|thir|four|fourty|forty|fif|five|six|seven|eigh|eight|nine|nin|ten|eleven|twelve|'
                       r'twelf|twen|teen|ty|hundred|thousand|million|billion|trillion|half|halv|quarter|third|dozen|lakh|lac|'
                       r'crore|single|double|triple|quadruple|twice|thrice|once|fold)+(?:th|ths|s|es|ieth|ieths|ed|ing|ish|ly)?')
VAGUE = re.compile(r'\b(hundreds|thousands|millions|billions|trillions|dozens|tens)\b|\b(few|several|many|multiple|'
                   r'numerous|some)\s+(ms|milliseconds?|seconds?|minutes?|hours?|days?|weeks?|months?|years?)\b', re.I)
NUMWORDS = sorted(set(CARDINALS) | set(SCALES) | set(ORDINALS) | set(OTHER_WORDS), key=len, reverse=True)
HEDGE = re.compile(r'(?:\b(?:approximately|approx|roughly|about|around|nearly|almost|circa|some|close\s+to|upwards\s+of|'
                   r'or\s+so|(?:more|less|fewer|greater|higher|lower|larger|smaller)\s+than|at\s+(?:least|most)|up\s+to|over|'
                   r'under|above|below|exceeding|in\s+excess\s+of)\s+(?:-?\.?\d|(?:%s)\b))|[~\u2248\u00b1\u223c\u2264\u2265]|'
                   r'[<>]=?\s*-?\.?\d' % '|'.join(NUMWORDS), re.I)
TIME_WORDS = re.compile(r"(?:\d\s*(?:am|pm|a\.m\.|p\.m\.)(?![A-Za-z]))|\b(?:noon|midnight|o'clock|o\u2019clock)\b", re.I)
MONTHS = r'(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|june?|july?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|' \
         r'nov(?:ember)?|dec(?:ember)?)'
MONTH_DATE = re.compile(r'\b%s\.?\s+\d|\d(?:st|nd|rd|th)?\s+(?:of\s+)?%s\b' % (MONTHS, MONTHS), re.I)
ROMAN = re.compile(r'M{0,3}(?:CM|CD|D?C{0,3})(?:XC|XL|L?X{0,3})(?:IX|IV|V?I{0,3})')   # fullmatch, any case, any length
ROMAN_WORDS = frozenset(('mix',))   # an English word that is also a lowercase roman numeral
CALENDAR = re.compile(r'\b(?:(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday|tues|weds|thurs|january|february|april|'
                      r'june|july|september|october|november|december|weekend|weekday)s?|yesterday|today|tonight|tomorrow|'
                      r'overnight|(?:last|this|next)\s+(?:night|morning|afternoon|evening|week|month|year))\b', re.I)
CALENDAR_CASED = re.compile(r'\b(?:March|August)\b')

MODAL = re.compile(r"\b(should|shall|could|would|might|may|must|can|cannot|can't|will|won't|ought|need(?:s|ed)?\s+to|needs|"
                   r"have\s+to|has\s+to|had\s+better|"
                   r"want(?:s|ed)?\s+to|it\s+is\s+(?:wise|advisable|best|important|essential|necessary|critical)\s+to)\b", re.I)
SUGGESTION = re.compile(r"\b(recommend(?:s|ed|ing|ation|ations)?|suggest(?:s|ed|ing|ion|ions)?|advis(?:e|es|ed|ing|able)|"
                        r"consider(?:s|ed|ing)?|propos(?:e|es|ed|ing|al|als)|urg(?:e|es|ed|ing)|encourag(?:e|es|ed|ing)|"
                        r"next\s+steps?|action\s+items?|to\s+prevent|going\s+forward|in\s+(?:the\s+)?future|you|your|yours|"
                        r"let'?s|let\s+us|please|wise|best\s+practices?)\b", re.I)
IMPERATIVES = frozenset((
    'roll', 'rollback', 'revert', 'undo', 'restart', 'reboot', 'redeploy', 'deploy', 'scale', 'increase', 'decrease', 'reduce',
    'raise', 'lower', 'add', 'remove', 'delete', 'drop', 'kill', 'terminate', 'stop', 'start', 'pause', 'resume', 'drain', 'cordon',
    'uncordon', 'evict', 'page', 'notify', 'escalate', 'contact', 'email', 'create', 'check', 'inspect', 'investigate', 'examine',
    'review', 'audit', 'monitor', 'watch', 'verify', 'validate', 'confirm', 'ensure', 'make', 'keep', 'set', 'change', 'update',
    'upgrade', 'downgrade', 'patch', 'fix', 'repair', 'restore', 'recover', 'replace', 'rotate', 'configure', 'reconfigure', 'tune',
    'adjust', 'enable', 'disable', 'run', 'rerun', 'execute', 'apply', 'try', 'retry', 'avoid', 'prevent', 'limit', 'throttle',
    'shed', 'block', 'isolate', 'quarantine', 'migrate', 'failover', 'flush', 'clear', 'purge', 'reset', 'do', "don't", 'dont',
    'never', 'always', 'wait', 'schedule', 'prioritize', 'prioritise', 'implement', 'introduce', 'establish', 'analyse', 'analyze',
    'determine', 'identify', 'compare', 'collect', 'gather', 'look', 'go', 'get', 'bump', 'provision', 'allocate', 'expand',
    'shrink', 'resize', 'reroute', 'redirect', 'route', 'switch', 'move', 'use'))
LEAD_INS = frozenset(('and', 'then', 'also', 'so', 'first', 'next', 'finally', 'immediately', 'just', 'simply', 'now', 'or',
                      'quickly', 'afterwards', 'subsequently', 'additionally', 'lastly', 'second', 'third', 'thus', 'hence',
                      'therefore', 'consequently', 'accordingly', 'instead', 'otherwise', 'please'))
DEONTIC = re.compile(r"\b(required|requires?|requiring|needed|need|necessary|necessitat\w*|advisable|essential|warrant(?:s|ed)?|"
                     r"prudent|imperative|urgent(?:ly)?|ideal(?:ly)?|preferabl[ey]|calls?\s+for|called\s+for|remed(?:y|ies|iate|"
                     r"iated|iation|ial)|fix|fixes|solution|solve[sd]?|cure|workaround|mitigat\w*|way\s+forward|best\s+course|"
                     r"course\s+of\s+action|todo)\b", re.I)
BE_TO = re.compile(r"\b(?:is|are|was|were|be|been|being)\s+to\s+[A-Za-z]", re.I)   # 'the fix is to roll back'
TO_ACTION = re.compile(r"\bto\s+([A-Za-z']+)", re.I)     # an infinitive of an action verb ('time to roll back', 'to recover')
# the words a clause may begin with (its subject or what introduces it); a clause that begins otherwise may be an imperative
STARTERS = frozenset('''the a an this that these those its it their they them there here he she his her each every all both either
    neither no not none nothing nobody only another other others such some any most many much more less few several when
    while whereas although though because since as after before during until till between within without with by from at on
    in into onto of over under across among along around against toward towards per via upon than once if unless whether but
    and or nor yet so then also however meanwhile later earlier shortly soon throughout following despite given which who
    whose what where why how odys brain governance'''.split())

HTML = re.compile(r'<|&[#A-Za-z0-9]')
UNDERLINE = re.compile(r'^[ \t]{0,3}(?:=+|-+|(?:[-*_][ \t]*){3,})[ \t]*$', re.M)          # setext heading underline, rule
LIST_HEADING = re.compile(r'^[ \t]*(?:(?:[-*+\u2022]|\d+[.)])[ \t]+)+#{1,6}(?:[ \t]|$)', re.M)
DOMAIN = re.compile(r'(?i)(?<![\w@.\-/])(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z](?![\w-])')
LINK = re.compile(r'\]\s*[(:]|!\[|\[\s*\]')
URL = re.compile(r'(?i)(?<![\w.-])[a-z][a-z0-9+.\-]{0,30}:(?=[^\s\d])|//|\bwww\.|[\w.+-]+@[\w-]+(?:\.[\w-]+)+')
STRAY_EV = re.compile(r'(?i)\bev\s*:')
HEADING = re.compile(r'^\s{0,3}#{1,6}\s*(.*?)\s*#*\s*$')
BULLET = re.compile(r'^\s*[-*+\u2022]\s+')
BOUNDARY = re.compile(r'(?<!\d)[.:]|[.:](?!\d)|[!?;\u2026\u3002\uff01\uff1f\uff1b()\uff08\uff09\u00b7\u2022|/\u2014\u2015\ufe58]|'
                      r'(?<!\d)\u2013|\u2013(?!\d)|\s-{1,2}\s|["\u201d]\s*["\u201c]')
JOINS = '\u00b7\u2022|/\u2014\u2015\ufe58\u2013'    # joining marks that end a clause (a '/' or dash inside a bundle word does not)
SEGMENT = re.compile(r'\s*(,|(?<!\d):|:(?!\d))\s*')    # a comma, or the ':' after a label
LSTRIP, RSTRIP = '("\'\u201c\u2018*_', '.,;:!?)"\'\u201d\u2019*_'
PURE = re.compile(r'(-?\d+(?:\.\d+)?)(%%|%s)?' % '|'.join(GLUED_UNITS))

Allowed = collections.namedtuple('Allowed', 'numbers instants clocks dates ids corpus fragments percents lower')


def dec(s):
    return decimal.Decimal(str(s))


def plain(s, clause=False):
    """Bundle text as report text (used by the template): one line; no bracket, backtick, angle bracket, pipe, backslash,
    entity, scheme, '//', e-mail address or 'ev:'; no trailing sentence end. clause=True: also no clause boundary (. ! ? ...
    ; : ( ), a spaced hyphen or slash, a dash, a middle dot or a bullet become commas), so a quoted string stays inside its
    cited clause."""
    s = re.sub(r'\s+', ' ', str(s if s is not None else '')).strip()
    s = s.replace('[', '(').replace(']', ')').replace('`', "'").replace('<', '\u2039').replace('>', '\u203a').replace('\\', '/')
    s = s.replace('|', '/')
    s = re.sub(r'&(?=[#A-Za-z0-9])', 'and ', s)
    s = re.sub(r'[~\u2248\u223c]\s*', 'approximately ', s)
    s = re.sub(r'(?i)\bev\s*:', 'ev ', s)
    s = re.sub(r'(?i)(?<![\w.-])([a-z][a-z0-9+.\-]{0,30}):(?=[^\s\d])', r'\1: ', s)
    s = re.sub(r'/{2,}', '/', s).replace('@', ' at ')
    if clause:
        s = re.sub(r'(?<=[a-z])\.(?=[A-Z])|\.(?=\s|$)|(?<=\s)\.|(?<!\d):|:(?!\d)|[!?;\u2026()\u00b7\u2022\u2014\u2015\ufe58]|'
                   r'(?<!\d)\u2013|\u2013(?!\d)|\s-{1,2}\s|\s/|/\s', ', ', s)
        s = re.sub(r'\s*,(\s*,)*\s*', ', ', s).strip(' ,')
    return s.rstrip('.!? ')


def _strip(w):
    w = w.lstrip(LSTRIP).rstrip(RSTRIP)
    return w[:-2] if w[-2:] in ("'s", '\u2019s') else w


def _when(y, mo, d, h, mi, sec, frac, zone, sign, oh, om, z2):
    """(UTC instant as a Decimal, has an offset) of a parsed timestamp; ValueError when it is not a real date and time."""
    t = datetime.datetime(int(y), int(mo), int(d), int(h), int(mi), int(sec or 0), tzinfo=datetime.timezone.utc)
    v = dec(int(t.timestamp())) + (dec('0' + frac) if frac else 0)
    if sign:
        off = (int(oh) * 60 + int(om)) * 60
        if int(oh) > 23 or int(om) > 59:
            raise ValueError('offset')
        v -= off if sign == '+' else -off
    return v, bool(zone or sign or z2)


def _clock(h, mi, sec, frac):
    return '%02d:%s:%s%s' % (int(h), mi, sec, (frac or '').rstrip('0').rstrip('.'))


def _instant_of(date, clock):
    """The UTC instant of a date and a clock time (HH:MM:SS[.f]) written apart, as a Decimal."""
    y, mo, d = date.split('-')
    hms, _, frac = clock.partition('.')
    return _when(y, mo, d, *hms.split(':'), ('.' + frac) if frac else None, 'Z', None, None, None, None)[0]


def _fmt_clock(instant):
    t = datetime.datetime.fromtimestamp(int(instant), tz=datetime.timezone.utc)
    frac = str(instant - int(instant))[1:] if instant != int(instant) else ''
    return t.strftime('%H:%M:%S') + frac.rstrip('0').rstrip('.'), t.strftime('%Y-%m-%d')


def _fold(w):
    """The value of an N-fold word whose N is one number word (ninefold, hundredfold), else None."""
    n = w[:-4] if w.endswith('fold') else None
    return CARDINALS.get(n) if n in CARDINALS else SCALES.get(n)


def _numwords(tokens):
    """[(kind, value, raw, start, end)] of the spelled-out numbers in a list of lowercase word tokens (a cardinal compound
    is one value). kind is 'word', or 'fraction' for an ordinal after a/an/one or a cardinal ('a fifth', 'one third'),
    which no exact value stands for."""
    out, i = [], 0
    while i < len(tokens):
        w = tokens[i]
        if w in CARDINALS or w in SCALES or (w in ('a', 'an') and i + 1 < len(tokens) and tokens[i + 1] in SCALES):
            total, cur, raw, j = 0, 0, [], i
            while j < len(tokens):
                t = tokens[j]
                if t in CARDINALS:
                    cur += CARDINALS[t]
                elif t in ('a', 'an') and j + 1 < len(tokens) and tokens[j + 1] in SCALES and not raw:
                    cur = 1
                elif t in SCALES:
                    cur = (cur or 1) * SCALES[t]
                    if SCALES[t] >= 1000:
                        total, cur = total + cur, 0
                elif t == 'and' and raw and j + 1 < len(tokens) and tokens[j + 1] in CARDINALS:
                    pass
                elif t in ORDINALS and raw and ORDINALS[t] < 10 and cur >= 20 and cur % 10 == 0:
                    cur += ORDINALS[t]          # twenty-first
                    raw.append(t)
                    j += 1
                    break
                else:
                    break
                raw.append(t)
                j += 1
            if j < len(tokens) and tokens[j] in ORDINALS and ORDINALS[tokens[j]] >= 3:     # one fifth, two hundredths
                out.append(('fraction', None, ' '.join(raw + [tokens[j]]), i, j + 1))
                i = j + 1
                continue
            out.append(('word', dec(total + cur), ' '.join(raw), i, j))
            i = j
            continue
        prev = tokens[i - 1] if i else ''
        if w in ORDINALS and not (w == 'second' and prev in ('a', 'one', 'per', 'each', 'every', '#')):
            if prev in ('a', 'an') and ORDINALS[w] >= 3:
                out.append(('fraction', None, '%s %s' % (prev, w), i - 1, i + 1))
            else:
                out.append(('word', dec(ORDINALS[w]), w, i, i + 1))
        elif w in OTHER_WORDS:
            out.append(('word', dec(OTHER_WORDS[w]), w, i, i + 1))
        elif _fold(w) is not None:
            out.append(('word', dec(_fold(w)), w, i, i + 1))
        i += 1
    return out


def _paragraphs(text):
    """The paragraphs and list items of a text, each one line: a soft-wrapped continuation line joins the line before it,
    as Markdown joins it; a blank line, a list marker or a heading starts a new one."""
    out, cur = [], None
    for line in text.split('\n'):
        if not line.strip():
            cur = None
            continue
        if cur is None or BULLET.match(line) or HEADING.match(line):
            cur = [BULLET.sub('', line)]
            out.append(cur)
        else:
            cur.append(line.strip())
    return [' '.join(p) for p in out]


def _scan(text):
    """The facts one text states, as (kind, value, raw):
    instant (Decimal) / bare_ts (no offset) / bad_ts / clock ('HH:MM:SS[.f]') / offset_clock / hhmm / date / pair
    ((dates, clock)) / num ((Decimal, unit multiplier, 'pct' or None)) / word (Decimal) / token (a word with a digit that is
    not a plain number) / leading_dot / roman / vague / time_word / month_date / calendar / numberish (a word of number
    parts that is not read) / fraction. A paragraph (or list item) is read as one line."""
    facts = []
    for line in _paragraphs(text):
        line = line.translate(DASHES)
        dates, clocks = [], []

        def ts(m):
            try:
                v, has_offset = _when(*m.groups())
            except ValueError:
                facts.append(('bad_ts', None, m.group(0)))
                return ' '
            facts.append(('instant' if has_offset else 'bare_ts', v, m.group(0)))
            dates.append('%s-%s-%s' % m.groups()[:3])       # a bare clock beside it pairs with its date
            return ' '
        line = TIMESTAMP.sub(ts, line)

        def clock(m):
            h, mi, sec, frac, zone, sign, oh, om, z2 = m.groups()
            if sec is None:
                facts.append(('hhmm', None, m.group(0)))
            elif int(h) > 23 or int(mi) > 59 or int(sec) > 60:
                facts.append(('bad_ts', None, m.group(0)))
            elif sign and (oh, om) != ('00', '00'):
                facts.append(('offset_clock', None, m.group(0)))
            else:
                c = _clock(h, mi, sec, frac)
                clocks.append(c)
                facts.append(('clock', c, m.group(0)))
            return ' '
        line = CLOCK.sub(clock, line)

        def date(m):
            try:
                datetime.date(int(m.group(1)), int(m.group(2)), int(m.group(3)))
            except ValueError:
                facts.append(('bad_ts', None, m.group(0)))
                return ' '
            dates.append(m.group(0))
            facts.append(('date', m.group(0), m.group(0)))
            return ' '
        line = DATE.sub(date, line)
        if dates and clocks:
            for c in clocks:
                facts.append(('pair', (tuple(dates), c), c))
        for m in TIME_WORDS.finditer(line):
            facts.append(('time_word', None, m.group(0)))
        for m in MONTH_DATE.finditer(line):
            facts.append(('month_date', None, m.group(0)))
        for m in VAGUE.finditer(line):
            facts.append(('vague', None, m.group(0)))
        for rx in (CALENDAR, CALENDAR_CASED):
            for m in rx.finditer(line):
                facts.append(('calendar', None, m.group(0)))
        words = [_strip(w) for w in line.split()]
        for w in words:
            if w.isalpha() and w.isascii() and (w.isupper() or w.islower()) and ROMAN.fullmatch(w.upper()) and w not in ROMAN_WORDS:
                facts.append(('roman', None, w))
        letters = []
        i = 0
        while i < len(words):
            w = words[i]
            if not w:
                i += 1
                continue
            if not any(c.isdigit() for c in w):
                letters += [x for x in re.split(r'[-/]', w.lower()) if x]
                i += 1
                continue
            letters.append('#')
            if re.match(r'-?\.\d', w):
                facts.append(('leading_dot', None, w))
                i += 1
                continue
            m = PURE.fullmatch(w)
            if not m:
                facts.append(('token', None, w))
                i += 1
                continue
            v, unit, raw = dec(m.group(1)), m.group(2), w
            nxt = words[i + 1] if i + 1 < len(words) else ''
            if unit is None and nxt:
                low = nxt.lower()
                if nxt == '%' or low in ('percent', 'pct') or (low == 'per' and i + 2 < len(words) and words[i + 2].lower() == 'cent'):
                    unit, raw = '%', w + ' ' + nxt
                    i += 2 if low == 'per' else 1
                elif low in UNITS and low != 'm':
                    unit, raw = low, w + ' ' + nxt
                    i += 1
                elif nxt in MAGNITUDES or low in MAGNITUDES:
                    facts.append(('num', (v, dec(MAGNITUDES.get(nxt) or MAGNITUDES[low]), None), w + ' ' + nxt))
                    i += 2
                    continue
            if unit == '%':
                facts.append(('num', (v, None, 'pct'), raw))
            else:
                facts.append(('num', (v, dec(UNITS[unit]) if unit else None, None), raw))
            i += 1
        facts += _word_numbers(letters)
    return facts


SPELLED_UNITS = frozenset(u for u in UNITS if len(u) > 2)


def _word_numbers(letters):
    """The spelled-out numbers of one line's word tokens ('#' stands for a written number): a number followed by a duration
    unit ('seven days', 'an hour') is a duration, converted like a written one. A word of number parts that is not read as
    a number is 'numberish', and refused (fail closed)."""
    out, used = [], set()
    for kind, v, raw, start, end in _numwords(letters):
        used.update(range(start, end))
        unit = letters[end] if end < len(letters) else ''
        if kind == 'fraction':
            out.append(('fraction', None, raw))
        elif unit in SPELLED_UNITS:
            out.append(('num', (v, dec(UNITS[unit]), None), '%s %s' % (raw, unit)))
        else:
            out.append(('word', v, raw))
    for j, w in enumerate(letters[:-1]):
        if w in ('a', 'an') and letters[j + 1] in SPELLED_UNITS and letters[j + 1] not in ('second',):
            out.append(('num', (dec(1), dec(UNITS[letters[j + 1]]), None), '%s %s' % (w, letters[j + 1])))
    for j, w in enumerate(letters):
        if j not in used and NUMBERISH.fullmatch(w) and not VAGUE.fullmatch(w):
            out.append(('numberish', None, w))
    return out


def _clauses(line, corpus):
    """The clauses of one line (citations already CITE): a '.', ':', '/' or dash inside a bundle word ends none; a leading
    label of one to three capitalised or bundle words before ':' joins the clause after it (the ':' kept)."""
    words = line.split(' ')
    for k, w in enumerate(words):
        sw = _strip(w)
        if sw in corpus and any(c in sw for c in '.:' + JOINS):
            words[k] = w.replace(sw, re.sub('[.:%s]' % JOINS, KEEP, sw))
    line = ' '.join(words)
    parts, last, seps = [], 0, []
    for m in BOUNDARY.finditer(line):
        parts.append(line[last:m.start()])
        seps.append(m.group(0))
        last = m.end()
    parts.append(line[last:])
    if len(parts) > 1 and seps[0] == ':':
        label = parts[0].split()
        if 1 <= len(label) <= 3 and all(x[:1].isupper() or x[:1].isdigit() or _strip(x) in corpus for x in label):
            parts = [parts[0] + ': ' + parts[1]] + parts[2:]
    return [p.strip() for p in parts if re.search(r'[A-Za-z0-9%s]' % CITE, p)]


def _walk_strings(v, out, keys):
    if isinstance(v, str):
        out.append(v)
    elif isinstance(v, dict):
        for k, x in v.items():
            keys.append(str(k))
            _walk_strings(x, out, keys)
    elif isinstance(v, (list, tuple)):
        for x in v:
            _walk_strings(x, out, keys)


def _add(facts, nums, instants, clocks, dates, percents):
    for kind, v, raw in facts:
        if kind == 'instant':
            instants.add(v)
            c, d = _fmt_clock(v)
            clocks.add(c)
            dates.add(d)
        elif kind == 'clock':
            clocks.add(v)
        elif kind == 'date':
            dates.add(v)
        elif kind == 'word':
            nums.add(v)
        elif kind == 'num':
            value, mult, pct = v
            nums.add(value)
            if pct:
                nums.add(value / 100)
                percents.add(value)
            elif mult is not None:
                nums.add(value * mult)


def allowed(bundle):
    """The facts a report may state: numbers (decimals), instants, clock times, dates, the citable evidence ids, the bundle's
    word tokens (corpus) and their lowercase (lower), its clauses (fragments: ODYS's own wording) and the numbers that are
    percentages there (percents: N written N%, or the value of a key that names a percentage)."""
    nums, instants, clocks, dates, percents = set(), set(), set(), set(), set()

    def walk(v, key=''):
        if isinstance(v, bool) or v is None:
            return
        if isinstance(v, (int, float)):
            nums.add(dec(repr(v)) if isinstance(v, float) else dec(v))
            if re.search(r'(?i)pct|percent', key):
                percents.add(dec(repr(v)) if isinstance(v, float) else dec(v))
        elif isinstance(v, dict):
            for k, x in v.items():
                walk(x, str(k))
        elif isinstance(v, (list, tuple)):
            for x in v:
                walk(x, key)
    walk(bundle)
    strings, keys = [], []
    _walk_strings(bundle, strings, keys)
    corpus = set(keys)
    for s in strings:
        _add(_scan(s), nums, instants, clocks, dates, percents)
        corpus.update(_strip(w) for w in s.translate(DASHES).split())
        corpus.update(_strip(w) for w in plain(s, True).split())
    corpus.discard('')
    fragments = set()
    for s in strings:
        for form in (s, plain(s), plain(s, True)):
            for line in form.split('\n'):
                for frag in [form.strip()] + _clauses(line, corpus) + [x.strip() for x in form.split(',')]:
                    frag = frag.strip(' ,.')
                    if len(frag) >= 12 and len(frag.split()) >= 2:
                        fragments.add(frag)
    ids = {e.get('id') for e in bundle.get('evidence') or [] if isinstance(e, dict)}
    return Allowed(nums, instants, clocks, dates, ids, corpus, sorted(fragments, key=len, reverse=True), percents,
                   {w.lower() for w in corpus})


def _sections(text, problems):
    """{section: its text} of the narrative; the problems of its structure (exactly NARRATIVE, once each, in order)."""
    found, cur, pre = [], None, []
    for line in text.split('\n'):
        m = HEADING.match(line)
        if m:
            if line.startswith('## ') and m.group(1) in TEMPLATE_ONLY:
                problems.append('section %s is written by the template from ODYS\'s records, never by the narrator' % m.group(1))
                cur = [m.group(1), []]                   # its text is not the narrative's: refused with it
                continue
            if not line.startswith('## ') or m.group(1) not in NARRATIVE:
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
    if names != list(NARRATIVE):
        problems.append('the sections must be exactly %s in order (found %s)' % (', '.join(NARRATIVE), ', '.join(names) or 'none'))
    for name, lines in found:
        if not '\n'.join(lines).strip():
            problems.append('section %s is empty' % name)
    return {name: '\n'.join(lines) for name, lines in found}


def _characters(text, bundle_chars):
    p = []
    for ch in sorted(set(text)):
        cat = unicodedata.category(ch)
        if ch in '\n\t' or (ch.isascii() and ch.isprintable()):
            continue
        if cat in ('Nd', 'Nl', 'No') or unicodedata.numeric(ch, None) is not None:
            p.append('a numeral other than the ASCII digits (U+%04X): numbers are written with 0-9' % ord(ch))
        elif cat[0] in 'CZ' and ch not in TYPOGRAPHY or (ch not in TYPOGRAPHY and ch not in bundle_chars):
            p.append('a character the evidence does not use (U+%04X)' % ord(ch))
    return p


def _mask(text, fragments):
    for f in fragments:
        if f in text:
            text = text.replace(f, QUOTE)
    return text


def _imperative(w, corpus):
    return w.lower() in IMPERATIVES and not (w.isupper() and w in corpus)


def _starter(w, corpus):
    """True when a clause may begin with the word w: its subject or what introduces it, never a bare imperative."""
    lw = w.lower()
    return not _imperative(w, corpus) and (
        lw in STARTERS or lw in NUMWORDS or any(c.isdigit() for c in w) or CITE in w or w == QUOTE.strip() or
        (w[:1].isupper() and w in corpus) or                        # a name the bundle writes, capitalised
        (lw.endswith('ed') and not lw.endswith('eed')) or (lw.endswith('s') and not lw.endswith(('ss', 'us'))))


def _suggestions(masked, corpus):
    """The suggested actions of the narrative (ODYS's own wording already masked)."""
    masked = re.sub(r'\b[A-Z][A-Z0-9_]+\b', lambda m: QUOTE if m.group(0) in corpus else m.group(0), masked)  # bundle enums
    p = []
    for rx in (MODAL, SUGGESTION, DEONTIC, BE_TO):
        m = rx.search(masked)
        if m:
            p.append('a suggested action (%r): the report restates what ODYS knows and never suggests' % m.group(0).strip())
    for m in TO_ACTION.finditer(masked):
        if _imperative(m.group(1), corpus):
            p.append('a suggested action (%r): the report restates what ODYS knows and never suggests' % m.group(0))
            break
    for line in masked.split('\n'):
        if HEADING.match(line):
            continue
        for c in _clauses(BULLET.sub('', line), corpus):
            parts = SEGMENT.split(c)                     # [segment, separator, segment, ...]
            for k in range(0, len(parts), 2):
                words = [w for w in (_strip(x) for x in parts[k].replace(CITE, ' ').split()) if w]
                led = False
                while words and words[0].lower() in LEAD_INS:
                    words, led = words[1:], True
                if not words:
                    continue
                if _imperative(words[0], corpus):
                    p.append('a suggested action: a clause begins with the imperative %r' % words[0])
                elif (k == 0 or led or parts[k - 1] == ':') and not _starter(words[0], corpus):
                    p.append('a suggested action: a clause begins with %r, not with its subject (an imperative?)' % words[0])
    return p


def _number_problems(facts, ok):
    p = []
    for kind, v, raw in facts:
        if kind == 'instant' and v not in ok.instants:
            p.append('timestamp %s is not an instant in the evidence' % raw)
        elif kind == 'bare_ts':
            p.append('timestamp %s has no offset (Z, UTC or +HH:MM): it is not an instant' % raw)
        elif kind == 'bad_ts':
            p.append('%s is not a real date or time' % raw)
        elif kind == 'clock' and v not in ok.clocks:
            p.append('clock time %s is not in the evidence' % raw)
        elif kind == 'offset_clock':
            p.append('clock time %s has an offset: write the instant as the evidence does' % raw)
        elif kind == 'hhmm' and raw not in ok.corpus:
            p.append('clock time %s has no seconds: write the instant as the evidence does' % raw)
        elif kind == 'date' and v not in ok.dates:
            p.append('date %s is not in the evidence' % raw)
        elif kind == 'pair':
            ds, c = v
            if not any(_instant_of(d, c) in ok.instants for d in ds):
                p.append('the date and the clock time %s of one paragraph are not an instant in the evidence' % c)
        elif kind in ('time_word', 'month_date'):
            p.append('%r: write the instant as the evidence does' % raw)
        elif kind == 'calendar' and raw.lower() not in ok.lower:
            p.append('%r is not in the evidence: write the instant as the evidence does' % raw)
        elif kind == 'numberish':
            p.append('%r is a number word that is not read as an exact number: numbers are written as the evidence writes them' % raw)
        elif kind == 'fraction':
            p.append('%r is a fraction in words: numbers are written as the evidence writes them' % raw)
        elif kind == 'vague':
            p.append('an approximate number (%r): numbers are copied exactly' % raw)
        elif kind == 'leading_dot':
            p.append('number %s is not written as the evidence writes it' % raw)
        elif kind in ('token', 'roman') and raw not in ok.corpus:
            p.append('%s is not written in the evidence (a number or a name the evidence does not hold)' % raw)
        elif kind == 'word' and v not in ok.numbers:
            p.append('number %r (%s) is not in the evidence' % (raw, v))
        elif kind == 'num':
            value, mult, pct = v
            if pct:
                good = value / 100 in ok.numbers or value in ok.percents
            elif mult is not None:
                good = value * mult in ok.numbers
            else:
                good = value in ok.numbers
            if not good:
                p.append('number %s is not in the evidence' % raw)
    return p


def check(text, bundle):
    """[problem] of an LLM-written narrative (the NARRATIVE sections) against its bundle; [] when it may be shown (followed
    by the template's TEMPLATE_ONLY sections: template.compose)."""
    if not isinstance(text, str) or not text.strip():
        return ['the text is empty']
    if len(text) > MAX_CHARS:
        return ['the text is too long (%d characters, at most %d)' % (len(text), MAX_CHARS)]
    ok = allowed(bundle)
    strings, keys = [], []
    _walk_strings(bundle, strings, keys)
    p = _characters(text, set(''.join(strings)))
    if HTML.search(text):
        p.append('HTML markup or an entity is not allowed')
    if '\\' in text:
        p.append('a backslash is not allowed')
    if '`' in text:
        p.append('code (a backtick) is not allowed')
    if '|' in text:
        p.append('a table or a pipe (|) is not allowed')
    if '>' in text:
        p.append("'>' is not allowed (a quote block or a comparison)")
    if UNDERLINE.search(text):
        p.append('a heading underline or a horizontal rule is not allowed (no other heading)')
    if LIST_HEADING.search(text):
        p.append('a heading inside a list item is not allowed (no other heading)')
    sections = _sections(text, p)
    for c in CITATION.finditer(text):
        for i in CITED_ID.findall(c.group(0)):
            if i not in ok.ids:
                p.append('cites %s, which is not evidence of this decision' % i)
    if LINK.search(text):
        p.append('a Markdown link, image or reference definition is not allowed')
    bare = CITATION.sub(' %s ' % CITE, text)
    if URL.search(bare.replace(CITE, ' ')):
        p.append('a URL, scheme or e-mail address is not allowed')
    for m in DOMAIN.finditer(bare.replace(CITE, ' ')):
        if m.group(0) not in ok.corpus and not any(m.group(0) in w for w in ok.corpus if '.' in w):
            p.append('a URL, scheme or e-mail address is not allowed (the domain name %r)' % m.group(0)[:60])
    for b in re.findall(r'\[[^\]]*\]?|\]', bare):
        p.append('a bracket that is not a citation [ev:<id>]: %r' % b[:40])
    if STRAY_EV.search(bare):
        p.append('an evidence id outside a citation [ev:<id>]: %r' % STRAY_EV.search(bare).group(0))
    body = {name: CITATION.sub(' %s ' % CITE, sections.get(name, '')) for name in NARRATIVE}
    for name in CITED_SECTIONS:
        for line in body[name].split('\n'):
            for c in _clauses(BULLET.sub('', line), ok.corpus):
                if CITE not in c:
                    p.append('a clause in %s without a citation: %r' % (name, c[:80]))
    conf = ((bundle.get('decision') or {}).get('confidence') or {}).get('value')
    if conf is not None and 'Likely root cause' in sections:
        c = dec(repr(conf)) if isinstance(conf, float) else dec(conf)
        nums = [v for kind, v, _ in _scan(body['Likely root cause'].replace(CITE, ' ')) if kind == 'num']
        if not any(v == c and m is None or (pct and v / 100 == c) for v, m, pct in nums):
            p.append('Likely root cause does not state the confidence (%s)' % conf)
    narrative = '\n\n'.join(body[name] for name in NARRATIVE)         # what the narrator wrote under its own headings
    headless = narrative.replace(CITE, ' ')
    masked = _mask(headless, ok.fragments)
    p += _suggestions(_mask(narrative, ok.fragments), ok.corpus)
    for m in HEDGE.finditer(masked):
        p.append('an approximate number (%r): numbers are copied exactly' % m.group(0).strip())
    p += _number_problems(_scan(headless), ok)
    return list(dict.fromkeys(p))
