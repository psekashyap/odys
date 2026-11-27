package brainplane

import (
	"errors"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
)

// Time-cursor pagination over a time-ordered chunked plane. With at_s a
// page starts at that instant inside the range (a list anchored at the
// cursor), and prev_cursor resumes the other way. A cursor names the record
// where the next page resumes, in the page's direction, as <t_ms>.<seq>:
// t_ms is floor(t_s x 1000) of that record and seq its position among the
// records of that millisecond (G4.2 contract). Bundles are immutable, so a
// cursor stays valid; one that names no record is refused (400). A page
// starts at from_s (asc) or to_s (desc) by binary search over the chunk
// index, so reaching any instant costs one chunk decode, never a scan from
// the start. A page stops at limit matches, at the end of the range, or
// after MaxScan records, whichever comes first; next_cursor is set whenever
// records of the range remain.

// MaxScan bounds the records one page request examines: at most about five
// cold chunk decodes, so a rare filter answers within the per-request
// latency budget with next_cursor set, and the client asks again (G4
// closure: 50,000 cost up to ~200 ms cold on the stress fixture; see
// docs/EXPORT.md and TestScanBudgetProfile).
const MaxScan = 5_000

var maxScan = MaxScan

type pageQuery struct {
	from, to float64
	at       float64 // start instant inside [from, to] when no cursor; -1: the range's edge
	cursor   string  // "": none
	limit    int
	desc     bool
}

func pageParams(r *http.Request, win Window, maxLimit int) (pageQuery, error) {
	from, to, err := timeRange(r, win)
	if err != nil {
		return pageQuery{}, err
	}
	c, err := httpx.Match(r, "cursor", timeCursorParam)
	if err != nil {
		return pageQuery{}, err
	}
	o, err := httpx.Match(r, "order", orderParam)
	if err != nil {
		return pageQuery{}, err
	}
	limit, err := httpx.Int(r, "limit", maxLimit, 1, maxLimit)
	if err != nil {
		return pageQuery{}, err
	}
	at, err := httpx.Float(r, "at_s", -1, 0, win.DurationS)
	if err != nil && r.URL.Query().Has("at_s") {
		return pageQuery{}, err
	}
	if !r.URL.Query().Has("at_s") {
		at = -1
	}
	q := pageQuery{from: from, to: to, at: at, cursor: c, limit: limit, desc: o == "desc"}

	return q, nil
}

type plane[T any] struct {
	s      *Store
	l      *loaded
	name   string
	chunks []TimeChunk
	starts []int
	recs   func(*cacheEntry) []T
	ts     func(*T) float64

	// the chunk currently held
	ci  int
	cur []T
}

func (p *plane[T]) total() int { return p.starts[len(p.starts)-1] }

// at returns the record at ordinal ord.
func (p *plane[T]) at(ord int) (*T, error) {
	if p.cur == nil || ord < p.starts[p.ci] || ord >= p.starts[p.ci+1] {
		i := sort.Search(len(p.chunks), func(i int) bool { return p.starts[i+1] > ord })
		e, err := p.s.chunk(p.l, p.name, i)
		if err != nil {
			return nil, err
		}
		p.ci, p.cur = i, p.recs(e)
	}

	return &p.cur[ord-p.starts[p.ci]], nil
}

// firstAtOrAfter is the ordinal of the first record at or after t (total
// when none).
func (p *plane[T]) firstAtOrAfter(t float64) (int, error) {
	i := sort.Search(len(p.chunks), func(i int) bool { return p.chunks[i].ToS >= t })
	if i == len(p.chunks) {
		return p.total(), nil
	}
	if _, err := p.at(p.starts[i]); err != nil {
		return 0, err
	}
	j := sort.Search(len(p.cur), func(j int) bool { return p.ts(&p.cur[j]) >= t })

	return p.starts[i] + j, nil
}

// lastAtOrBefore is the ordinal of the last record at or before t (-1 when
// none).
func (p *plane[T]) lastAtOrBefore(t float64) (int, error) {
	i := sort.Search(len(p.chunks), func(i int) bool { return p.chunks[i].FromS > t }) - 1
	if i < 0 {
		return -1, nil
	}
	if _, err := p.at(p.starts[i]); err != nil {
		return 0, err
	}
	j := sort.Search(len(p.cur), func(j int) bool { return p.ts(&p.cur[j]) > t }) - 1

	return p.starts[i] + j, nil
}

// ErrBadCursor is a cursor that names no record of the plane.
var ErrBadCursor = errors.New("cursor names no record")

var timeCursorParam = regexp.MustCompile(`^([0-9]{1,10})\.([0-9]{1,6})$`)

func tms(t float64) int64 { return int64(math.Floor(t * 1000)) }

// cursorAt encodes the cursor of the record at ordinal ord.
func (p *plane[T]) cursorAt(ord int) (string, error) {
	rec, err := p.at(ord)
	if err != nil {
		return "", err
	}
	m := tms(p.ts(rec))
	base, err := p.firstOfMillis(m, ord)
	if err != nil {
		return "", err
	}

	return strconv.FormatInt(m, 10) + "." + strconv.Itoa(ord-base), nil
}

// firstOfMillis is the ordinal of the first record whose millisecond is at
// least m, found by binary search and settled by stepping over the float
// boundary; hint (or -1) is an ordinal known to be in millisecond m.
func (p *plane[T]) firstOfMillis(m int64, hint int) (int, error) {
	base := hint
	if base < 0 {
		var err error
		if base, err = p.firstAtOrAfter(float64(m) / 1000); err != nil {
			return 0, err
		}
	}
	for base > 0 {
		r, err := p.at(base - 1)
		if err != nil {
			return 0, err
		}
		if tms(p.ts(r)) < m {
			break
		}
		base--
	}
	for base < p.total() {
		r, err := p.at(base)
		if err != nil {
			return 0, err
		}
		if tms(p.ts(r)) >= m {
			break
		}
		base++
	}

	return base, nil
}

// ordinalOf decodes a cursor to the ordinal of the record it names.
func (p *plane[T]) ordinalOf(c string) (int, error) {
	g := timeCursorParam.FindStringSubmatch(c)
	if g == nil {
		return 0, ErrBadCursor
	}
	m, _ := strconv.ParseInt(g[1], 10, 64)
	seq, _ := strconv.Atoi(g[2])
	base, err := p.firstOfMillis(m, -1)
	if err != nil {
		return 0, err
	}
	ord := base + seq
	if ord >= p.total() {
		return 0, ErrBadCursor
	}
	r, err := p.at(ord)
	if err != nil {
		return 0, err
	}
	if tms(p.ts(r)) != m {
		return 0, ErrBadCursor
	}

	return ord, nil
}

// pageResult is one page: its records, the cursor resuming in the page's
// direction (next) and the cursor resuming in the opposite direction from
// just before the page's first examined record (prev), each empty when no
// record of the range remains that way.
type pageResult[T any] struct {
	recs       []T
	next, prev string
	total      int
}

func (p *plane[T]) page(q pageQuery, match func(*T) bool) (pageResult[T], error) {
	out := pageResult[T]{recs: []T{}}
	first, err := p.firstAtOrAfter(q.from)
	if err != nil {
		return out, err
	}
	last, err := p.lastAtOrBefore(q.to)
	if err != nil {
		return out, err
	}
	out.total = max(0, last-first+1)
	if out.total == 0 {
		return out, nil
	}
	step, ord := 1, first
	if q.desc {
		step, ord = -1, last
	}
	switch {
	case q.cursor != "":
		c, err := p.ordinalOf(q.cursor)
		if err != nil {
			return pageResult[T]{}, err
		}
		// a cursor outside the range has nothing left to resume
		if c < first || c > last {
			return out, nil
		}
		ord = c
	case q.at >= 0 && !q.desc:
		// anchored: the first record at or after at_s, within the range
		if ord, err = p.firstAtOrAfter(max(q.at, q.from)); err != nil {
			return pageResult[T]{}, err
		}
	case q.at >= 0:
		if ord, err = p.lastAtOrBefore(min(q.at, q.to)); err != nil {
			return pageResult[T]{}, err
		}
	}
	in := func(o int) bool { return o >= first && o <= last }
	if in(ord - step) {
		if out.prev, err = p.cursorAt(ord - step); err != nil {
			return pageResult[T]{}, err
		}
	}
	for scanned := 0; in(ord); scanned++ {
		if scanned == maxScan {
			if out.next, err = p.cursorAt(ord); err != nil {
				return pageResult[T]{}, err
			}
			return out, nil
		}
		rec, err := p.at(ord)
		if err != nil {
			return pageResult[T]{}, err
		}
		ord += step
		if !match(rec) {
			continue
		}
		out.recs = append(out.recs, *rec)
		if len(out.recs) == q.limit {
			break
		}
	}
	if in(ord) {
		if out.next, err = p.cursorAt(ord); err != nil {
			return pageResult[T]{}, err
		}
	}

	return out, nil
}
