// Package datasetsplit builds the deterministic world-group split manifest
// (Day 9 E7): every episode of one world (group key world_bundle_sha256)
// lands in exactly one split, the manifest is frozen (write-once, with its
// own sha256) before any model is fitted, and a leak checker refuses any
// group that appears in more than one split.
//
// A record without a group key is refused, never defaulted: an episode
// whose world is unknown cannot be placed without risking a leak.
package datasetsplit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Schema identifies the manifest encoding.
const Schema = "arena.day9.world-group-split.v1"

// GroupKey is the only admissible group key.
const GroupKey = "world_bundle_sha256"

var (
	// ErrRefused reports input that cannot be split without risking a leak.
	ErrRefused = errors.New("datasetsplit: refused")
	sha256Re   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	splitRe    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	episodeRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// Record is one admitted episode and its world.
type Record struct {
	EpisodeID         string `json:"episode_id"`
	WorldBundleSHA256 string `json:"world_bundle_sha256"`
	// Source names where the record was read (ledger or admission record
	// path), for provenance only; it never affects the assignment.
	Source string `json:"source,omitempty"`
}

// Split is one named split and its target share of episodes.
type Split struct {
	Name     string `json:"name"`
	Fraction int    `json:"fraction_permille"`
}

// Policy is the deterministic assignment policy.
type Policy struct {
	// Seed is a non-empty string mixed into the group order.
	Seed string `json:"seed"`
	// Splits in declaration order; permille fractions sum to 1000.
	Splits []Split `json:"splits"`
}

// GroupAssignment is one world and its episodes.
type GroupAssignment struct {
	WorldBundleSHA256 string   `json:"world_bundle_sha256"`
	Split             string   `json:"split"`
	Episodes          []string `json:"episodes"`
}

// Manifest is the frozen split.
type Manifest struct {
	Schema   string `json:"schema"`
	GroupKey string `json:"group_key"`
	Policy   Policy `json:"policy"`
	// InputSHA256 is the sha256 of the canonical sorted input records
	// (episode_id, world_bundle_sha256), so the split is reproducible.
	InputSHA256 string            `json:"input_sha256"`
	Groups      []GroupAssignment `json:"groups"`
	// Counts are episodes and groups per split.
	EpisodeCounts map[string]int `json:"episode_counts"`
	GroupCounts   map[string]int `json:"group_counts"`
	// FrozenBeforeFit is a promise the caller makes by writing the manifest
	// (write-once) before any model fit; it is always true in a manifest.
	FrozenBeforeFit bool `json:"frozen_before_fit"`
}

func (p Policy) validate() error {
	if strings.TrimSpace(p.Seed) == "" {
		return fmt.Errorf("%w: empty seed", ErrRefused)
	}
	if len(p.Splits) < 2 {
		return fmt.Errorf("%w: a split needs at least two parts", ErrRefused)
	}
	total, seen := 0, map[string]bool{}
	for _, s := range p.Splits {
		if !splitRe.MatchString(s.Name) || seen[s.Name] {
			return fmt.Errorf("%w: split name %q", ErrRefused, s.Name)
		}
		seen[s.Name] = true
		if s.Fraction <= 0 {
			return fmt.Errorf("%w: split %s fraction %d", ErrRefused, s.Name, s.Fraction)
		}
		total += s.Fraction
	}
	if total != 1000 {
		return fmt.Errorf("%w: fractions sum to %d permille, not 1000", ErrRefused, total)
	}

	return nil
}

// normalize validates and de-duplicates records. Missing or malformed keys
// refuse; one episode named with two worlds refuses.
func normalize(recs []Record) (map[string][]string, []Record, error) {
	if len(recs) == 0 {
		return nil, nil, fmt.Errorf("%w: no records", ErrRefused)
	}
	worldOf := map[string]string{}
	for i, r := range recs {
		if !episodeRe.MatchString(r.EpisodeID) {
			return nil, nil, fmt.Errorf("%w: record %d: episode id %q", ErrRefused, i, r.EpisodeID)
		}
		if r.WorldBundleSHA256 == "" {
			return nil, nil, fmt.Errorf("%w: record %d (%s): no %s (a missing group key is never defaulted)", ErrRefused, i, r.EpisodeID, GroupKey)
		}
		if !sha256Re.MatchString(r.WorldBundleSHA256) {
			return nil, nil, fmt.Errorf("%w: record %d (%s): %s %q is not a sha256", ErrRefused, i, r.EpisodeID, GroupKey, r.WorldBundleSHA256)
		}
		if w, ok := worldOf[r.EpisodeID]; ok && w != r.WorldBundleSHA256 {
			return nil, nil, fmt.Errorf("%w: episode %s is recorded in two worlds (%s, %s)", ErrRefused, r.EpisodeID, w, r.WorldBundleSHA256)
		}
		worldOf[r.EpisodeID] = r.WorldBundleSHA256
	}
	groups := map[string][]string{}
	canon := make([]Record, 0, len(worldOf))
	for e, w := range worldOf {
		groups[w] = append(groups[w], e)
		canon = append(canon, Record{EpisodeID: e, WorldBundleSHA256: w})
	}
	for _, eps := range groups {
		sort.Strings(eps)
	}
	sort.Slice(canon, func(i, j int) bool { return canon[i].EpisodeID < canon[j].EpisodeID })

	return groups, canon, nil
}

func inputDigest(canon []Record) string {
	h := sha256.New()
	for _, r := range canon {
		fmt.Fprintf(h, "%s\t%s\n", r.EpisodeID, r.WorldBundleSHA256)
	}

	return hex.EncodeToString(h.Sum(nil))
}

// Build assigns whole worlds to splits deterministically: groups are
// ordered by sha256(seed, group), then each goes to the split with the
// largest remaining episode deficit against its target (ties: declaration
// order). The result depends only on the records' (episode, world) pairs
// and the policy, never on input order or on any outcome.
func Build(recs []Record, p Policy) (Manifest, error) {
	if err := p.validate(); err != nil {
		return Manifest{}, err
	}
	groups, canon, err := normalize(recs)
	if err != nil {
		return Manifest{}, err
	}
	if len(groups) < len(p.Splits) {
		return Manifest{}, fmt.Errorf("%w: %d world group(s) cannot fill %d splits without sharing a world", ErrRefused, len(groups), len(p.Splits))
	}
	type keyed struct {
		world, key string
	}
	order := make([]keyed, 0, len(groups))
	for w := range groups {
		s := sha256.Sum256([]byte(p.Seed + "\x00" + w))
		order = append(order, keyed{w, hex.EncodeToString(s[:])})
	}
	sort.Slice(order, func(i, j int) bool { return order[i].key < order[j].key })

	total := len(canon)
	m := Manifest{Schema: Schema, GroupKey: GroupKey, Policy: p, InputSHA256: inputDigest(canon),
		EpisodeCounts: map[string]int{}, GroupCounts: map[string]int{}, FrozenBeforeFit: true}
	for _, s := range p.Splits {
		m.EpisodeCounts[s.Name], m.GroupCounts[s.Name] = 0, 0
	}
	for i, g := range order {
		remaining := len(order) - i
		best := ""
		// Every split must receive at least one world: when the remaining
		// worlds are exactly the empty splits, fill those first.
		empty := 0
		for _, s := range p.Splits {
			if m.GroupCounts[s.Name] == 0 {
				empty++
			}
		}
		bestDeficit := 0.0
		for _, s := range p.Splits {
			if remaining <= empty && m.GroupCounts[s.Name] != 0 {
				continue
			}
			deficit := float64(s.Fraction)*float64(total)/1000 - float64(m.EpisodeCounts[s.Name])
			if best == "" || deficit > bestDeficit {
				best, bestDeficit = s.Name, deficit
			}
		}
		eps := groups[g.world]
		m.Groups = append(m.Groups, GroupAssignment{WorldBundleSHA256: g.world, Split: best, Episodes: eps})
		m.EpisodeCounts[best] += len(eps)
		m.GroupCounts[best]++
	}
	sort.Slice(m.Groups, func(i, j int) bool { return m.Groups[i].WorldBundleSHA256 < m.Groups[j].WorldBundleSHA256 })
	if leaks := CheckManifest(m); len(leaks) > 0 {
		return Manifest{}, fmt.Errorf("%w: built manifest leaks: %v", ErrRefused, leaks)
	}

	return m, nil
}

// Canonical is the manifest's deterministic encoding.
func (m Manifest) Canonical() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(m); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// SHA256 is the sha256 of Canonical.
func (m Manifest) SHA256() (string, error) {
	b, err := m.Canonical()
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:]), nil
}

// Leak is one leak-checker finding.
type Leak struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// Leak kinds.
const (
	LeakGroupInManySplits   = "GROUP_IN_MORE_THAN_ONE_SPLIT"
	LeakEpisodeInManySplits = "EPISODE_IN_MORE_THAN_ONE_SPLIT"
	LeakMissingGroup        = "EPISODE_WITHOUT_GROUP"
	LeakUnknownSplit        = "UNKNOWN_SPLIT"
	LeakCounts              = "COUNTS_DISAGREE"
	LeakEmptySplit          = "EMPTY_SPLIT"
)

// CheckManifest verifies a manifest's own invariants.
func CheckManifest(m Manifest) []Leak {
	var leaks []Leak
	add := func(kind, format string, args ...any) {
		leaks = append(leaks, Leak{kind, fmt.Sprintf(format, args...)})
	}
	if m.Schema != Schema || m.GroupKey != GroupKey || !m.FrozenBeforeFit {
		add(LeakCounts, "schema %q group key %q frozen %t", m.Schema, m.GroupKey, m.FrozenBeforeFit)
	}
	names := map[string]bool{}
	for _, s := range m.Policy.Splits {
		names[s.Name] = true
	}
	splitOfGroup := map[string]string{}
	splitOfEpisode := map[string]string{}
	eps, grs := map[string]int{}, map[string]int{}
	for _, g := range m.Groups {
		if g.WorldBundleSHA256 == "" {
			add(LeakMissingGroup, "a group without %s holds %v", GroupKey, g.Episodes)
		}
		if !names[g.Split] {
			add(LeakUnknownSplit, "group %s in split %q", g.WorldBundleSHA256, g.Split)
		}
		if s, ok := splitOfGroup[g.WorldBundleSHA256]; ok && s != g.Split {
			add(LeakGroupInManySplits, "world %s in %s and %s", g.WorldBundleSHA256, s, g.Split)
		}
		splitOfGroup[g.WorldBundleSHA256] = g.Split
		grs[g.Split]++
		for _, e := range g.Episodes {
			if s, ok := splitOfEpisode[e]; ok {
				add(LeakEpisodeInManySplits, "episode %s in %s and %s", e, s, g.Split)
			}
			splitOfEpisode[e] = g.Split
			eps[g.Split]++
		}
	}
	for n := range names {
		if eps[n] != m.EpisodeCounts[n] || grs[n] != m.GroupCounts[n] {
			add(LeakCounts, "split %s: %d episodes / %d groups listed, counts say %d / %d", n, eps[n], grs[n], m.EpisodeCounts[n], m.GroupCounts[n])
		}
		if grs[n] == 0 {
			add(LeakEmptySplit, "split %s holds no world", n)
		}
	}
	sort.Slice(leaks, func(i, j int) bool { return leaks[i].Detail < leaks[j].Detail })

	return leaks
}

// CheckAssignment checks ANY episode-to-split assignment (for example an
// episode-level split someone proposes) against the episodes' worlds: a
// world in more than one split leaks; an episode whose world is unknown
// cannot be shown not to leak and is reported, never assumed safe.
func CheckAssignment(splitOf map[string]string, recs []Record) []Leak {
	var leaks []Leak
	worldOf := map[string]string{}
	for _, r := range recs {
		worldOf[r.EpisodeID] = r.WorldBundleSHA256
	}
	splitsOfWorld := map[string]map[string]bool{}
	episodes := make([]string, 0, len(splitOf))
	for e := range splitOf {
		episodes = append(episodes, e)
	}
	sort.Strings(episodes)
	for _, e := range episodes {
		w := worldOf[e]
		if w == "" {
			leaks = append(leaks, Leak{LeakMissingGroup, fmt.Sprintf("episode %s has no %s", e, GroupKey)})

			continue
		}
		if splitsOfWorld[w] == nil {
			splitsOfWorld[w] = map[string]bool{}
		}
		splitsOfWorld[w][splitOf[e]] = true
	}
	worlds := make([]string, 0, len(splitsOfWorld))
	for w := range splitsOfWorld {
		worlds = append(worlds, w)
	}
	sort.Strings(worlds)
	for _, w := range worlds {
		if len(splitsOfWorld[w]) > 1 {
			var ss []string
			for s := range splitsOfWorld[w] {
				ss = append(ss, s)
			}
			sort.Strings(ss)
			leaks = append(leaks, Leak{LeakGroupInManySplits, fmt.Sprintf("world %s in splits %s", w, strings.Join(ss, ","))})
		}
	}

	return leaks
}

// Freeze writes the manifest write-once to path and its sha256 to
// path+".sha256". An existing different manifest is refused, so a split
// can never be silently re-drawn after a fit.
func Freeze(path string, m Manifest) (string, error) {
	if leaks := CheckManifest(m); len(leaks) > 0 {
		return "", fmt.Errorf("%w: manifest leaks: %v", ErrRefused, leaks)
	}
	b, err := m.Canonical()
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	sum := hex.EncodeToString(s[:])
	if existing, err := os.ReadFile(path); err == nil {
		if bytes.Equal(existing, b) {
			return sum, nil
		}

		return "", fmt.Errorf("%w: a different split manifest is already frozen at %s", ErrRefused, path)
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".split-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()

		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()

		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		return "", err
	}
	if err := os.WriteFile(path+".sha256", []byte(sum+"  "+filepath.Base(path)+"\n"), 0o444); err != nil {
		return "", err
	}
	_ = os.Chmod(path, 0o444)

	return sum, nil
}

// LoadFrozen reads a frozen manifest, verifies its sha256 against the pin
// the caller recorded (for example in the ledger) and re-runs the checker.
func LoadFrozen(path, wantSHA256 string) (Manifest, error) {
	if !sha256Re.MatchString(wantSHA256) {
		return Manifest{}, fmt.Errorf("%w: no recorded manifest sha256", ErrRefused)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	s := sha256.Sum256(b)
	if got := hex.EncodeToString(s[:]); got != wantSHA256 {
		return Manifest{}, fmt.Errorf("%w: manifest sha256 %s, recorded %s", ErrRefused, got, wantSHA256)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrRefused, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Manifest{}, fmt.Errorf("%w: trailing data", ErrRefused)
	}
	if again, err := m.Canonical(); err != nil || !bytes.Equal(again, b) {
		return Manifest{}, fmt.Errorf("%w: manifest is not canonical", ErrRefused)
	}
	if leaks := CheckManifest(m); len(leaks) > 0 {
		return Manifest{}, fmt.Errorf("%w: frozen manifest leaks: %v", ErrRefused, leaks)
	}

	return m, nil
}
