"""The strict grounding check of an LLM-written incident report (stdlib). The LLM text is untrusted: it is shown only when
check() finds no failing sentence; one failing sentence rejects the whole text, the deterministic template report is
shown instead, and the failures are recorded. The check is an allowlist: a sentence passes only when every part of it
is positively grounded, and whatever it cannot ground fails. It rejects often; the template is always correct.

`bundle` is the report input (report_input.build_bundle): the only facts the text may state.

The narrator writes only the NARRATIVE sections (what happened and why). The sections that can carry advice, TEMPLATE_ONLY
(Actions taken and rejected, Recovery, Open questions), are always the template's (template.compose).

Format: the text is the headings `## Summary`, `## Impact`, `## Timeline`, `## Likely root cause`, `## Evidence`, once
each, in that order, each followed by plain prose: paragraphs of sentences, no list, no other heading, no markup. A prose
line starts with a letter or a digit and uses only ASCII letters, digits, spaces and . , : - % _ / (and the brackets of a
citation); '.' and ':' only between two digits; '-', '_' and '%' only inside a word or after a number; '/' only between
two letters or digits (service/svc-020, 0.63/s).

Every sentence must (rules, as recorded):
  citation  end with one or more citations [ev:<id>] (several ids may share brackets: [ev:a, ev:b]) and then '.', every
            id an evidence id of the bundle; no bracket elsewhere.
  number    have every word with a digit (a number, a percentage, a name such as svc-001) written, character for
            character, in the text of the evidence items it cites (their kind and summary; not elsewhere in the bundle),
            with the same unit word after it (16 s, 2400 ms, or none); no unit word without its number; no spelled-out
            number (one, twice, a dozen, a third, ...) and no hedge or bound (about, roughly, over, at least, ...) within
            two words of a number. An entity name (a word with a digit that begins with a letter: svc-008, queue:q0,
            h-latency-svc-001; not x34.63) passes when the bundle writes it anywhere.
  time      write a date or a clock time only as a whole UTC instant (2026-01-01T00:05:21Z) that its cited evidence
            writes; no time-of-day, calendar or time-zone word (noon, morning, Tuesday, PST, local, UTC, ...).
  word      have every other word in VOCABULARY (neutral narrative words, reviewed) or in the bundle's text (the parts of a
            joined code included: QUEUE_CONSUMER_SLOWDOWN gives slowdown), compared case-folded with the plural, -ed and
            -ing stems (stems); a hyphenated word passes whole or when each part passes.
  code      (recorded as advice when the code is an ADVICE word, else as word) have every upper-case code (RECOMMEND,
            INSUFFICIENT_EVIDENCE) written, as is, in the text of the evidence items it cites: a code is a value.
  advice    contain no advice: no modal, no word of obligation, recommendation or judgement of what to do (ADVICE), no
            '<be> to' ('the fix is to ...'), no action verb in its base form unless a determiner reads it as a noun
            (IMPERATIVES: 'the rollback' passes, 'rollback svc-001' and 'to restart' fail); the sentence, every comma
            segment and every word after and/or/but/nor begin with a word that cannot be a bare imperative: STARTERS
            (FOLLOWERS after the first), a word with a digit, a past form in -ed or a form in -s after the first, or any
            other known word (VOCABULARY, the bundle's) that is not an action verb (IMPERATIVES, BASE_VERBS), advice, a
            number word, a hedge or a time word.
  markup    be plain prose (see Format).
`Likely root cause` states the decision's confidence (decision.confidence.value) as its cited evidence writes it.

check() returns the failures, each {section, sentence, rule, token}: the section (None for the whole text), the sentence
index within it (1-based, None for a structural failure), the rule, and the offending word (never the sentence).
describe() is a failure in words, for display.
"""
import re

SECTIONS = ('Summary', 'Impact', 'Timeline', 'Likely root cause', 'Evidence', 'Actions taken and rejected', 'Recovery',
            'Open questions')
NARRATIVE = SECTIONS[:5]          # written by the narrator (and by the template, when it is shown)
TEMPLATE_ONLY = SECTIONS[5:]      # always the template's: the sections that can carry advice
MAX_CHARS = 20000
MAX_FAILURES = 50

ID = r'[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}'
CITATION = re.compile(r'\[ev:%s(?:\s*,\s*ev:%s)*\]' % (ID, ID))
CITED_ID = re.compile(r'ev:(%s)' % ID)
SENTENCE = re.compile(r'(.*?)\s*((?:\[[^\[\]]*\]\s*)+)\.')       # a body, its citations, '.'
TOKEN = re.compile(r'[A-Za-z0-9](?:[A-Za-z0-9_.:-]*[A-Za-z0-9])?%?')
INSTANT = re.compile(r'\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z')
TIMELIKE = re.compile(r'\d:\d|\d{4}-\d{2}-\d{2}')
PROSE_CHARS = frozenset('abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 .,:-%_/')
SLASH = re.compile(r'(?<=[A-Za-z0-9])/(?=[A-Za-z0-9])')   # '/' only inside a name: service/svc-020, 0.63/s

# A unit word after a number: the number and its unit are compared as a pair.
UNITS = frozenset('''ms msec millisecond milliseconds s sec secs second seconds m min mins minute minutes h hr hrs hour hours
    d day days w wk wks week weeks mo month months y yr yrs year years percent pct'''.split())

# The neutral narrative words a sentence may use whatever the bundle says (reviewed; keep it short).
VOCABULARY = frozenset('''a an the this that these those it its their there is are was were be been being has have had
    of in on at to from by with for after before during between within into across through and or but nor not no as while
    when which who whose than same also both each all only none
    service services error errors latency rate ratio request requests rose fell began started stopped remained stayed
    changed increased decreased reached recorded observed reported measured detected opened ended selected
    decision incident evidence cause caused root likely confidence value odys brain governance verdict outcome'''.split()) | \
    frozenset('''against because since where whether among per via without upon until across toward towards throughout
    other others them they also likewise later earlier having did does done
    show shows showed shown state states stated write writes wrote written say says said keep keeps kept make makes made
    take takes took taken see sees saw seen hold holds held give gives gave given find finds found go goes went gone
    lead leads led rise rises rose risen become becomes became follow follows followed occur occurs occurred happen
    happens happened include includes included describe describes described mark marks marked place places placed
    grade graded number numbered carry carries carried handle handles handled support supports supported contradict
    contradicts contradicting cite cites cited citing list lists listed name names named read reads remain remains
    remained raise raised cut off out ruled item items part parts example result results gap window windows sample
    samples trace traces alternative concentrated period time times'''.split())

# The words a sentence may begin with (its subject), and a comma segment or a conjunct: never a bare imperative.
STARTERS = frozenset('''the a an this that these those its their there each both no none neither all only odys brain
    governance decision'''.split())
FOLLOWERS = STARTERS | frozenset('''it not and or but nor at on in after before during between from by with within until since
    while when as because although which who whose'''.split())
CONJUNCTIONS = frozenset(('and', 'or', 'but', 'nor'))
# An action verb in its base form is read as a noun only after a determiner (the rollback, a new restart); anywhere else it
# may be an imperative or an infinitive of advice ('At ... rollback svc-001', 'to restart').
IMPERATIVES = frozenset('''roll rollback revert undo restart reboot redeploy deploy scale increase decrease reduce raise lower add
    remove delete drop kill terminate stop start pause resume drain cordon uncordon evict page notify escalate contact email
    create check inspect investigate examine review audit monitor watch verify validate confirm ensure make keep set change
    update upgrade downgrade patch fix repair restore recover replace rotate configure reconfigure tune adjust enable disable
    run rerun execute apply try retry avoid prevent limit throttle shed block isolate quarantine migrate failover flush clear
    purge reset do dont never always wait schedule prioritize prioritise implement introduce establish analyse analyze
    determine identify compare collect gather look go get bump provision allocate expand shrink resize reroute redirect route
    switch move use reassess reevaluate approve deny freeze pin unpin hold'''.split())
# The base forms of the narrative verbs VOCABULARY admits: words in the middle of a sentence, never its first word or the
# first word of a comma segment or conjunct, where they may read as an imperative ('Show the svc-001 logs').
BASE_VERBS = frozenset('''show state write say keep make take see hold give find go lead rise become follow occur happen
    include describe mark place grade number carry handle support contradict cite list name read remain raise cut do have
    be record report change increase decrease reach observe detect open end select begin start stop stay note ignore accept
    proceed continue close call ask tell ping bounce kick cycle recycle cancel abort lock unlock trigger kubectl'''.split())
DETERMINERS = frozenset('the a an this that these those its their no each every any another all both'.split())
BE = frozenset(('is', 'are', 'was', 'were', 'be', 'been', 'being', 'time'))

# Advice in any phrasing: a modal, obligation, recommendation, or a judgement of what to do.
ADVICE = frozenset('''should shall could would might may must can cannot cant will wont ought need needs needed needing
    require requires required requiring requirement requirements necessary essential important critical vital crucial
    advisable advise advised advises advising advice recommend recommends recommended recommending recommendation
    recommendations suggest suggests suggested suggesting suggestion suggestions consider considers considered considering
    propose proposes proposed proposing proposal proposals urge urges urged urging encourage encourages encouraged
    appropriate inappropriate expect expects expected expecting expectation expectations safe safer safest best better
    worth wise unwise prudent sensible reasonable optimal ideal ideally preferable preferably prefer prefers preferred
    warrant warrants warranted justified justify fix fixes remedy remedies remediate remediation mitigate mitigates
    mitigation workaround solution solutions solve resolve path option options way course plan plans step steps next
    todo forward prevent prevents prevention avoid ensure let lets please you your yours we our us i if unless otherwise
    so therefore thus hence then instead now immediately urgent urgently asap try priority prioritize prioritise'''.split())

# A quantity that is not an exact copy: spelled-out numbers, multiples and fractions, hedges and bounds.
NUMBER_WORDS = frozenset('''zero one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen
    sixteen seventeen eighteen nineteen twenty thirty forty fourty fifty sixty seventy eighty ninety hundred thousand
    million billion trillion first second third fourth fifth sixth seventh eighth ninth tenth dozen dozens hundreds
    thousands millions billions tens half halves halved quarter quarters thirds once twice thrice single double doubled
    doubles doubling triple tripled triples tripling quadruple quadrupled couple lakh crore'''.split())
NUMBERISH = re.compile(r'(?:zero|one|two|three|thir|four|fourty|forty|fif|five|six|seven|eigh|eight|nine|nin|ten|eleven|twelve|'
                       r'twelf|twen|teen|ty|hundred|thousand|million|billion|trillion|half|halv|quarter|third|dozen|lakh|lac|'
                       r'crore|single|double|triple|quadruple|twice|thrice|once|fold)+(?:th|ths|s|es|ieth|ieths|ed|ing|ish|ly)?')
HEDGES = frozenset('''about around approximately approx roughly nearly almost circa some several many few multiple numerous
    over under above below exceeding beyond more less fewer least most greater larger smaller higher lower up upward
    upwards excess'''.split())

# A time that is not a whole UTC instant: time of day, calendar words and time zones.
TIME_WORDS = frozenset('''am pm noon midnight morning mornings afternoon afternoons evening evenings night nights tonight
    today yesterday tomorrow overnight daily hourly weekly weekend weekends weekday weekdays local zone timezone utc gmt
    pst pdt est edt cst cdt mst mdt bst cet cest eet eest ist jst aest hst akst wet clock oclock monday tuesday wednesday
    thursday friday saturday sunday mon tue tues wed thu thur thurs fri sat sun january february march april june july
    august september october november december jan feb mar apr jun jul aug sep sept oct nov dec'''.split())

RULES = {'structure': 'the text is not the five narrative sections in order',
         'characters': 'a character that is not plain ASCII prose',
         'markup': 'markup, a list or a heading where plain prose belongs',
         'citation': 'the sentence does not end with a citation of this decision\'s evidence',
         'number': 'a number, unit, spelled-out number or hedge that its cited evidence does not write',
         'time': 'a time that is not a UTC instant its cited evidence writes',
         'word': 'a word that is neither a neutral narrative word nor in the evidence',
         'advice': 'advice, a judgement of what to do, or a sentence that may begin with an imperative',
         'confidence': 'Likely root cause does not state the decision\'s confidence as its cited evidence writes it'}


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


def fold(w):
    """A word case-folded, with one plural, -ed or -ing ending removed."""
    w = w.lower()
    for suffix in ('ing', 'ed', 'es', 's'):
        if w.endswith(suffix) and len(w) - len(suffix) >= 3:
            return w[:-len(suffix)]
    return w


def stems(w):
    """The word case-folded and the stems a plural, -ed or -ing ending may hide (states: state, stat; carried: carry)."""
    w = w.lower()
    out = {w, fold(w)}
    for suffix, add in (('s', ''), ('es', ''), ('ed', ''), ('ed', 'e'), ('d', ''), ('ing', ''), ('ing', 'e'), ('ies', 'y'),
                        ('ied', 'y')):
        if w.endswith(suffix) and len(w) - len(suffix) >= 3:
            out.add(w[:-len(suffix)] + add)
    return out


def _strings(v, out):
    if isinstance(v, str):
        out.append(v)
    elif isinstance(v, dict):
        for x in v.values():
            _strings(x, out)
    elif isinstance(v, (list, tuple)):
        for x in v:
            _strings(x, out)
    return out


def _has_digit(t):
    return any(c.isdigit() for c in t)


def _pairs(tokens):
    """{(word with a digit, the unit word after it or None)} of a token list."""
    out = set()
    for i, t in enumerate(tokens):
        if _has_digit(t):
            nxt = tokens[i + 1].lower() if i + 1 < len(tokens) else None
            out.add((t, nxt if nxt in UNITS else None))
    return out


def vocabulary(bundle):
    """The words of the bundle's text, case-folded and folded, for the word rule; the parts of a joined name or code
    (QUEUE_CONSUMER_SLOWDOWN: queue, consumer, slowdown) are words of the bundle too."""
    words = set()
    for s in _strings(bundle, []):
        for t in TOKEN.findall(s):
            for part in [t] + re.split(r'[-_.:]', t):
                if part and not _has_digit(part):
                    words.update(stems(part))
    return words


def names(bundle):
    """The entity names the bundle writes anywhere: tokens with a digit that begin with a letter (svc-008, queue:q0,
    datastore:d0:redis, h-latency-svc-001), not a number with a prefix or a unit (x34.63, 7.02e-05, 180s)."""
    out = set()
    for s in _strings(bundle, []):
        for t in TOKEN.findall(SLASH.sub(' ', s)):
            if _is_name(t):
                out.add(t)
    return out


def _is_name(t):
    return _has_digit(t) and t[:1].isalpha() and not re.fullmatch(r'[xX]\d[\d.]*', t)


def _is_code(t):
    """An upper-case word such as RECOMMEND or INSUFFICIENT_EVIDENCE: a value, checked like a number."""
    return len(t) > 1 and t.isupper() and not _has_digit(t)


def _known(w, words):
    return any(x in VOCABULARY or x in words for x in stems(w))


def _word_ok(t, words):
    if _known(t, words):
        return True
    parts = [p for p in re.split(r'[-_]', t.lower()) if p]
    return len(parts) > 1 and all(_known(p, words) for p in parts)


def _numeric(t):
    """A number or a number word: what a hedge or bound may not qualify."""
    lw = t.lower()
    return (_has_digit(t) and not _is_name(t)) or lw in NUMBER_WORDS or bool(NUMBERISH.fullmatch(lw))


def _may_begin(t, after, words=frozenset()):
    """True when a sentence (after=False) or a comma segment or conjunct (after=True) may begin with the word t: a
    subject word, a word with a digit, or any other known word (VOCABULARY or the bundle's) that is neither an action
    verb (IMPERATIVES), advice, a number word nor a hedge, so it cannot be read as a bare imperative."""
    lw = t.lower()
    if lw in (FOLLOWERS if after else STARTERS) or _has_digit(t):
        return True
    if after and ((lw.endswith('ed') and not lw.endswith('eed')) or (lw.endswith('s') and not lw.endswith(('ss', 'us', 'is')))):
        return True
    if lw in IMPERATIVES or lw in BASE_VERBS or lw in ADVICE or lw in NUMBER_WORDS or lw in HEDGES or lw in TIME_WORDS or lw in BE:
        return False
    return _is_code(t) or _word_ok(t, words)


def _sentence(body, cited, words, bundle_names=frozenset()):
    """[(rule, token)] of one sentence body (its citations removed) against the text of the evidence it cites."""
    out = []
    bad = sorted(set(body) - PROSE_CHARS)
    for ch in bad:
        out.append(('characters' if not (ch.isascii() and ch.isprintable()) else 'markup',
                    ch if ch.isascii() and ch.isprintable() else 'U+%04X' % ord(ch)))
    for ch in sorted(set(TOKEN.sub(' ', SLASH.sub(' ', body))) - set(' ,') - set(bad)):
        out.append(('markup', ch))                         # a stray . : - _ % (a leading dot, a spaced dash)
    tokens = TOKEN.findall(body)
    if not tokens:
        return out + [('word', None)]
    cited_tokens = set(TOKEN.findall(cited))
    cited_codes = {t for t in cited_tokens | set(TOKEN.findall(re.sub(r'[.:]', ' ', cited))) if _is_code(t)}
    pairs = _pairs(TOKEN.findall(cited))
    starts = {0}
    for m in re.finditer(r',\s*', body):
        starts.add(len(TOKEN.findall(body[:m.start()])))
    for i, t in enumerate(tokens):
        lw = t.lower()
        prev = tokens[i - 1].lower() if i else None
        if i in starts or prev in CONJUNCTIONS:
            k = i
            while k < len(tokens) and tokens[k].lower() in CONJUNCTIONS and k in starts:
                k += 1                                     # ', and the ...': the conjunction, then its subject
            if k < len(tokens) and not _may_begin(tokens[k], after=k > 0, words=words):
                out.append(('advice', tokens[k]))
        if lw in BE and i + 1 < len(tokens) and tokens[i + 1].lower() == 'to':
            out.append(('advice', '%s to' % t))
        if lw in IMPERATIVES and not (prev in DETERMINERS or (i >= 2 and tokens[i - 2].lower() in DETERMINERS and
                                                               prev not in IMPERATIVES)):
            out.append(('advice', t))
        if _has_digit(t):
            if TIMELIKE.search(t):
                if not (INSTANT.fullmatch(t) and t in cited_tokens):
                    out.append(('time', t))
                continue
            nxt = tokens[i + 1].lower() if i + 1 < len(tokens) else None
            unit = nxt if nxt in UNITS else None
            if (t, unit) not in pairs and not (unit is None and t in bundle_names):
                out.append(('number', t + (' ' + tokens[i + 1] if unit else '')))
            continue
        if lw in UNITS:
            if not (prev is not None and _has_digit(tokens[i - 1])):
                out.append(('number', t))                  # a duration or a percentage without its number
            continue
        if '.' in t or ':' in t:
            out.append(('markup', t))                      # a domain name, a scheme, an abbreviation
        elif lw in TIME_WORDS:
            out.append(('time', t))
        elif lw in NUMBER_WORDS or NUMBERISH.fullmatch(lw):
            out.append(('number', t))
        elif lw in HEDGES:
            # a hedge or bound is refused next to a number (about 0.22, over 5 s, 0.22 or more) and passes elsewhere
            # (above its baseline band): it may never qualify a quantity
            near = tokens[max(0, i - 2):i] + tokens[i + 1:i + 3]
            if any(_numeric(x) for x in near):
                out.append(('number', t))
        elif _is_code(t) and lw not in VOCABULARY:         # a code is a value: its cited evidence must write it (ODYS is a name)
            if t not in cited_codes:
                out.append(('advice' if lw in ADVICE else 'word', t))
        elif lw in ADVICE:
            out.append(('advice', t))
        elif not _word_ok(t, words):
            out.append(('word', t))
    return out


def _fail(failures, section, sentence, rule, token):
    f = {'section': section, 'sentence': sentence, 'rule': rule, 'token': None if token is None else str(token)[:60]}
    if f not in failures:
        failures.append(f)


def check(text, bundle):
    """[failure] of an LLM-written narrative against its bundle, each {section, sentence, rule, token}; [] when it may be
    shown (followed by the template's TEMPLATE_ONLY sections: template.compose)."""
    failures = []
    if not isinstance(text, str) or not text.strip():
        _fail(failures, None, None, 'structure', None)
        return failures
    if len(text) > MAX_CHARS:
        _fail(failures, None, None, 'structure', '%d characters' % len(text))
        return failures
    evidence = {e.get('id'): '%s %s' % (e.get('kind') or '', e.get('summary') or '')
                for e in bundle.get('evidence') or [] if isinstance(e, dict) and isinstance(e.get('id'), str)}
    words = vocabulary(bundle)
    bundle_names = names(bundle)
    sections, current, order = {}, None, []
    for line in text.split('\n'):
        if line.startswith('#'):
            name = line[3:] if line.startswith('## ') else None
            if name in NARRATIVE and name not in sections:
                current = name
                sections[name] = []
                order.append(name)
            else:
                _fail(failures, current, None, 'structure' if name in TEMPLATE_ONLY else 'markup', line[:60])
                current = None                             # what follows a refused heading is refused with it
            continue
        if not line.strip():
            if current:
                sections[current].append('')
            continue
        if current is None:
            _fail(failures, None, None, 'structure', line.split()[0])
            continue
        if not line[:1].isalnum():
            _fail(failures, current, None, 'markup', line.strip()[:2] or line[:2])
        sections[current].append(line.strip())
    if order != list(NARRATIVE):
        _fail(failures, None, None, 'structure', ', '.join(order) or None)
    conf = ((bundle.get('decision') or {}).get('confidence') or {}).get('value')
    for name in order:
        paragraphs = [p for p in ' '.join(x if x else '\n' for x in sections[name]).split('\n') if p.strip()]
        if not paragraphs:
            _fail(failures, name, None, 'structure', 'empty')
        n, stated = 0, False
        for para in paragraphs:
            for piece in re.split(r'(?<=\]\.)\s+', para.strip()):
                n += 1
                m = SENTENCE.fullmatch(piece)
                if not m or '[' in m.group(1) or ']' in m.group(1):
                    _fail(failures, name, n, 'citation', None)
                    continue
                body, cites = m.group(1), m.group(2)
                ids = []
                for group in re.findall(r'\[[^\[\]]*\]', cites):
                    if not CITATION.fullmatch(group):
                        _fail(failures, name, n, 'citation', group[:60])
                    ids += CITED_ID.findall(group)
                unknown = [i for i in ids if i not in evidence]
                for i in unknown:
                    _fail(failures, name, n, 'citation', i)
                if not ids or unknown:
                    continue
                cited = ' '.join(evidence[i] for i in dict.fromkeys(ids))
                for rule, token in _sentence(body, cited, words, bundle_names):
                    _fail(failures, name, n, rule, token)
                if conf is not None and str(conf) in TOKEN.findall(body) and str(conf) in TOKEN.findall(cited):
                    stated = True
        if name == 'Likely root cause' and conf is not None and not stated:
            _fail(failures, name, None, 'confidence', str(conf))
    return failures[:MAX_FAILURES]


def describe(f):
    """One failure in words: where, which rule, and the offending word."""
    where = f['section'] or 'the text'
    if f['sentence'] is not None:
        where = '%s, sentence %d' % (where, f['sentence'])
    return '%s: %s%s' % (where, RULES.get(f['rule'], f['rule']), (' (%r)' % f['token']) if f['token'] else '')
