// Package archivetest holds the labelled synthetic CP6 fixtures and the
// hostile-archive case table shared by the ODYS reader tests and the
// pinned-oracle parity tests. Every archive here is SYNTHETIC test data
// (plan ids "odys-synthetic-*", generator "odys-synth"); none is, or is
// presented as, Day 9 evidence.
package archivetest

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

// FID is the fixture episode id.
const FID = "odys-synthetic-e2"

// T0 is the fixture window start.
var T0 = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func at(s float64) time.Time { return T0.Add(time.Duration(s * float64(time.Second))) }

// View is a small arena-valid BrainView over a 60 s window.
func View() brainplane.ArenaView {
	w := brainplane.ArenaWindow{Start: T0, End: at(60)}
	full := brainplane.ArenaPlaneCompleteness{Status: brainplane.PlaneComplete, Covered: &w}
	one := 1

	return brainplane.ArenaView{
		SchemaVersion: brainplane.BrainViewSchema,
		Window:        w,
		Completeness:  brainplane.ArenaCompleteness{Logs: full, Metrics: full, Traces: full, Kubernetes: full},
		Logs:          []brainplane.ArenaLogRecord{{At: at(5), Event: "request_complete", Service: "svc-a", Role: "entry", Endpoint: "/"}},
		Metrics: []brainplane.ArenaMetricSeries{{Name: "http_requests_total", Service: "svc-a", Endpoint: "/", Status: "200",
			Samples: []brainplane.ArenaSample{{At: at(0), Value: 1}, {At: at(15), Value: 20}, {At: at(30), Value: 41}, {At: at(45), Value: 60}, {At: at(60), Value: 80}}}},
		Traces: []brainplane.ArenaSpan{{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("a", 16), Service: "svc-a",
			Name: "http GET /", Kind: "SERVER", Start: at(1), End: at(1.25), Status: "OK", HTTPMethod: "GET", HTTPRoute: "/"}},
		Kubernetes: brainplane.ArenaKubernetesView{
			Pods: []brainplane.ArenaPodStatus{{ObservedAt: at(0), Workload: "svc-a", Pod: "svc-a-7c9d5b6f4-bfhpd", Phase: "Running",
				Containers: []brainplane.ContainerStatus{{Name: "arena-node", Ready: true, State: "running"}}}},
			Deployments: []brainplane.ArenaDeploymentStatus{{ObservedAt: at(0), Workload: "svc-a", Revision: &one, DesiredReplicas: &one,
				ReadyReplicas: 1, AvailableReplicas: 1, UpdatedReplicas: 1, Available: "True", Progressing: "True"}},
			Events: []brainplane.ArenaKubernetesEvent{},
		},
	}
}

// Truth is a valid synthetic truth for id.
func Truth(id string, faulted bool) arenafmt.Truth {
	t := arenafmt.Truth{EpisodeID: id, PlanID: "odys-synthetic-plan-" + id, ObservationWindowNS: int64(60 * time.Second),
		Traffic: arenafmt.TruthTraffic{Kind: "NORMAL", BaseRPS: 2},
		Seeds:   arenafmt.TruthSeeds{World: 7, Episode: 11},
		World: arenafmt.TruthWorld{WorldBundleSHA256: strings.Repeat("b", 64), WorldTruthSHA256: strings.Repeat("c", 64),
			GeneratorSHA: "odys-synth"},
		SlotMappings: []arenafmt.TruthSlotMapping{{Service: "svc-a", Slots: []arenafmt.TruthSlotBinding{{Slot: "c0", Targets: []string{"svc-b"}}}}}}
	if faulted {
		t.Arm = "FAULTED"
		t.Faults = []arenafmt.TruthFault{{FaultID: "F-ERROR-RATE", OffsetNS: int64(20 * time.Second), TTLNS: int64(20 * time.Second),
			Expected: "REQUIRED", Target: arenafmt.TruthTarget{Service: "svc-b", ProviderKind: "kubernetes", ProviderRef: "arena-node/svc-b"},
			RecoveryMode: "TARGET_NATIVE_TTL", Params: []arenafmt.TruthParam{{Name: "error_permille", Value: 500}}}}
	} else {
		t.Arm, t.Variant = "HEALTHY", "STEADY"
	}

	return t
}

// Episode is the fixture archive material.
func Episode(id string, faulted bool) archive.Episode {
	return archive.Episode{ID: id, History: []string{"PLANNED", "ARCHIVED"}, Truth: Truth(id, faulted),
		Outcome:      arenafmt.Outcome{Validity: "VALID"},
		BrainView:    View(),
		Observations: map[string][]byte{arenafmt.EntryObsLogs: []byte(`{"lines":[]}`)}}
}

// Valid builds the faulted fixture archive for FID.
func Valid() (entries map[string][]byte, seal string, a, manifest []byte, err error) {
	entries, seal, err = Episode(FID, true).Entries()
	if err != nil {
		return nil, "", nil, nil, err
	}
	a, manifest, err = archive.BuildArchive(FID, seal, entries)

	return entries, seal, a, manifest, err
}

// Members lists entries plus the manifest in canonical order.
func Members(entries map[string][]byte, manifest []byte) []archive.Member {
	out := []archive.Member{{Name: arenafmt.EntryManifest, Body: manifest}}
	for n, b := range entries {
		out = append(out, archive.Member{Name: n, Body: b})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out
}

// Case is one hostile archive. Category is the ODYS refusal class;
// a RESOURCE_LIMIT case is CP6-valid and arena must accept it.
type Case struct {
	Name     string
	Category archive.Category
	Code     string
	// Archive is installed (with matching sidecar and marker) unless nil.
	Archive []byte
	// Mutate then alters the installed episode directory.
	Mutate func(epDir string) error
	// ID overrides FID for the read.
	ID     string
	Limits archive.Limits
}

// Install installs c into a fresh store directory.
func (c Case) Install(storeDir string) error {
	if c.Archive != nil {
		if err := archive.Install(storeDir, FID, c.Archive); err != nil {
			return err
		}
	} else if err := os.MkdirAll(filepath.Join(storeDir, "episodes"), 0o755); err != nil {
		return err
	}
	if c.Mutate != nil {
		return c.Mutate(filepath.Join(storeDir, "episodes", FID))
	}

	return nil
}

// ReadID is the id the case is read with.
func (c Case) ReadID() string {
	if c.ID != "" {
		return c.ID
	}

	return FID
}

func rewrite(name string, body []byte) func(string) error {
	return func(dir string) error {
		p := filepath.Join(dir, name)
		if err := os.Chmod(p, 0o644); err != nil {
			return err
		}

		return os.WriteFile(p, body, 0o644)
	}
}

func marker(a []byte, schema string, size int) []byte {
	b, _ := arenafmt.Marshal(arenafmt.CompletionMarker{SchemaVersion: schema, EpisodeID: FID, ArchiveSchema: arenafmt.ArchiveSchema,
		ArchiveSHA256: arenafmt.SumHex(a), ArchiveSize: int64(size)})

	return b
}

func replace(ms []archive.Member, name string, body []byte) []archive.Member {
	out := append([]archive.Member(nil), ms...)
	for i := range out {
		if out[i].Name == name {
			out[i].Body = body
		}
	}

	return out
}

func insert(ms []archive.Member, m archive.Member) []archive.Member {
	out := append(append([]archive.Member(nil), ms...), m)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out
}

// truncatedTar compresses a tar stream cut inside a member body.
func truncatedTar(ms []archive.Member) ([]byte, error) {
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	for _, m := range ms {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: m.Name, Size: int64(len(m.Body)), Mode: 0o444,
			ModTime: time.Unix(0, 0).UTC(), Format: tar.FormatUSTAR}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(m.Body); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	zw, err := zstd.NewWriter(&out, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(tb.Bytes()[:tb.Len()/2]); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}

	return out.Bytes(), nil
}

// Cases builds the hostile-archive table.
func Cases() ([]Case, error) {
	entries, seal, valid, manifest, err := Valid()
	if err != nil {
		return nil, err
	}
	ms := Members(entries, manifest)
	var firstErr error
	raw := func(members []archive.Member, trailer []byte) []byte {
		a, err := archive.BuildRaw(members, trailer)
		if err != nil && firstErr == nil {
			firstErr = err
		}

		return a
	}
	rebuilt := func(mutate func(e map[string][]byte) string) []byte {
		e := map[string][]byte{}
		for k, v := range entries {
			e[k] = append([]byte(nil), v...)
		}
		s := seal
		if ns := mutate(e); ns != "" {
			s = ns
		}
		a, _, err := archive.BuildArchive(FID, s, e)
		if err != nil && firstErr == nil {
			firstErr = err
		}

		return a
	}
	resealTruth := func(e map[string][]byte, truth []byte) string {
		s := arenafmt.SealOf(truth)
		e[arenafmt.EntryTruth], e[arenafmt.EntryTruthSeal] = truth, []byte(s)
		e[arenafmt.EntryOutcome] = bytes.Replace(e[arenafmt.EntryOutcome], []byte(seal), []byte(s), 1)

		return s
	}
	withName := func(i int, name string) []archive.Member {
		out := append([]archive.Member(nil), ms...)
		out[i].Name = name

		return out
	}
	flip := append([]byte(nil), valid...)
	flip[len(flip)/2] ^= 0x40
	truncTar, err := truncatedTar(ms)
	if err != nil {
		return nil, err
	}
	paddedMarker := append(marker(valid, arenafmt.MarkerSchema, len(valid)), bytes.Repeat([]byte(" "), 70<<10)...)
	C, U, R := archive.CatCorrupt, archive.CatUnsupported, archive.CatResourceLimit

	cases := []Case{
		{Name: "invalid-id", Category: archive.CatInvalidID, Code: archive.EInvalidID, Archive: valid, ID: "..escape"},
		{Name: "secret-word-id", Category: archive.CatInvalidID, Code: archive.EInvalidID, Archive: valid, ID: "ep-token-1"},
		{Name: "no-episode", Category: archive.CatNotFinalized, Code: archive.ENotFinalized},
		{Name: "finalizing-guard", Category: archive.CatNotFinalized, Code: archive.ENotFinalized, Archive: valid,
			Mutate: func(d string) error {
				return os.WriteFile(filepath.Join(d, "FINALIZING"), []byte("finalizing\n"), 0o644)
			}},
		{Name: "no-marker", Category: archive.CatNotFinalized, Code: archive.ENotFinalized, Archive: valid,
			Mutate: func(d string) error { return os.Remove(filepath.Join(d, "COMPLETE")) }},
		{Name: "marker-schema-v2", Category: U, Code: archive.EUnsupported, Archive: valid,
			Mutate: rewrite("COMPLETE", marker(valid, "arena.episode.complete.v2", len(valid)))},
		{Name: "marker-malformed", Category: C, Code: archive.EMalformedMarker, Archive: valid, Mutate: rewrite("COMPLETE", []byte("{"))},
		{Name: "marker-size", Category: C, Code: archive.EMarkerMismatch, Archive: valid,
			Mutate: rewrite("COMPLETE", marker(valid, arenafmt.MarkerSchema, len(valid)+1))},
		{Name: "sidecar-format", Category: C, Code: archive.EMalformedMarker, Archive: valid,
			Mutate: rewrite("archive.sha256", []byte(arenafmt.SumHex(valid)+"\n"))},
		{Name: "sidecar-missing", Category: C, Code: archive.EMalformedMarker, Archive: valid,
			Mutate: func(d string) error { return os.Remove(filepath.Join(d, "archive.sha256")) }},
		{Name: "flipped-byte", Category: C, Code: archive.EDigestMismatch, Archive: valid, Mutate: rewrite("archive.tar.zst", flip)},
		{Name: "flipped-byte-resealed", Category: C, Code: archive.ECorruptStream, Archive: flip},
		{Name: "truncated-zstd", Category: C, Code: archive.ETruncated, Archive: valid[:len(valid)-40]},
		{Name: "truncated-tar", Category: C, Code: archive.ETruncated, Archive: truncTar},
		{Name: "trailing-data", Category: C, Code: archive.ETrailingData, Archive: raw(ms, []byte("garbage"))},
		{Name: "trailing-garbage-frame", Category: C, Code: archive.ECorruptStream, Archive: append(append([]byte(nil), valid...), 0xde, 0xad, 0xbe, 0xef, 1, 2, 3, 4)},
		{Name: "unknown-member", Category: C, Code: archive.EUnknownMember, Archive: raw(withName(len(ms)-1, "observation/zz.json"), nil)},
		{Name: "traversal-name", Category: C, Code: archive.EUnsafeMember, Archive: raw(withName(0, "../brain/brainview.json"), nil)},
		{Name: "unsorted-members", Category: C, Code: archive.EMemberOrder, Archive: raw(append([]archive.Member{ms[1], ms[0]}, ms[2:]...), nil)},
		{Name: "duplicate-member", Category: C, Code: archive.EMemberOrder, Archive: raw(append(append([]archive.Member(nil), ms...), ms[len(ms)-1]), nil)},
		{Name: "directory-entry", Category: C, Code: archive.EUnsafeMember, Archive: raw(append([]archive.Member{{Name: "brain", Typeflag: tar.TypeDir}}, ms...), nil)},
		{Name: "symlink-entry", Category: C, Code: archive.EUnsafeMember,
			Archive: raw(append([]archive.Member{{Name: "brain/a", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}}, ms...), nil)},
		{Name: "manifest-noncanonical", Category: C, Code: archive.ENonCanonical,
			Archive: raw(replace(ms, arenafmt.EntryManifest, bytes.ReplaceAll(manifest, []byte(`,"entries"`), []byte(`, "entries"`))), nil)},
		{Name: "manifest-schema-v2", Category: U, Code: archive.EUnsupported,
			Archive: raw(replace(ms, arenafmt.EntryManifest, bytes.Replace(manifest, []byte("archive.v1"), []byte("archive.v2"), 1)), nil)},
		{Name: "member-digest", Category: C, Code: archive.EManifestMismatch, Archive: raw(replace(ms, arenafmt.EntryObsLogs, []byte(`{"lines":[1]}`)), nil)},
		{Name: "unlisted-member", Category: C, Code: archive.EManifestMismatch,
			Archive: raw(insert(ms, archive.Member{Name: arenafmt.EntryObsTraces, Body: []byte("{}")}), nil)},
		{Name: "wrong-seal", Category: C, Code: archive.ESealMismatch, Archive: rebuilt(func(e map[string][]byte) string {
			s := arenafmt.SealOf([]byte("other"))
			e[arenafmt.EntryTruthSeal] = []byte(s)
			e[arenafmt.EntryOutcome] = bytes.Replace(e[arenafmt.EntryOutcome], []byte(seal), []byte(s), 1)

			return s
		})},
		{Name: "truth-tampered", Category: C, Code: archive.ESealMismatch, Archive: rebuilt(func(e map[string][]byte) string {
			e[arenafmt.EntryTruth] = bytes.Replace(e[arenafmt.EntryTruth], []byte(`"seeds":{"world":7`), []byte(`"seeds":{"world":8`), 1)

			return ""
		})},
		{Name: "truth-invalid-but-sealed", Category: C, Code: archive.ENonCanonical, Archive: rebuilt(func(e map[string][]byte) string {
			return resealTruth(e, bytes.Replace(e[arenafmt.EntryTruth], []byte(`"variant":""`), []byte(`"variant":"STEADY"`), 1))
		})},
		{Name: "truth-noncanonical-sealed", Category: C, Code: archive.ENonCanonical, Archive: rebuilt(func(e map[string][]byte) string {
			return resealTruth(e, append(append([]byte(nil), e[arenafmt.EntryTruth]...), ' '))
		})},
		{Name: "truth-schema-v2", Category: C, Code: archive.ENonCanonical, Archive: rebuilt(func(e map[string][]byte) string {
			return resealTruth(e, bytes.Replace(e[arenafmt.EntryTruth], []byte("truth.v1"), []byte("truth.v2"), 1))
		})},
		{Name: "outcome-schema-v2", Category: U, Code: archive.EUnsupported, Archive: rebuilt(func(e map[string][]byte) string {
			e[arenafmt.EntryOutcome] = bytes.Replace(e[arenafmt.EntryOutcome], []byte("outcome.v1"), []byte("outcome.v2"), 1)

			return ""
		})},
		{Name: "outcome-other-seal", Category: C, Code: archive.ENonCanonical, Archive: rebuilt(func(e map[string][]byte) string {
			e[arenafmt.EntryOutcome] = bytes.Replace(e[arenafmt.EntryOutcome], []byte(seal), []byte(arenafmt.SealOf(nil)), 1)

			return ""
		})},
		{Name: "meta-not-archived", Category: C, Code: archive.ENonCanonical, Archive: rebuilt(func(e map[string][]byte) string {
			e[arenafmt.EntryMeta] = bytes.Replace(e[arenafmt.EntryMeta], []byte(`"state":"ARCHIVED"`), []byte(`"state":"OBSERVING"`), 1)

			return ""
		})},
		{Name: "meta-schema-v2", Category: U, Code: archive.EUnsupported, Archive: rebuilt(func(e map[string][]byte) string {
			e[arenafmt.EntryMeta] = bytes.Replace(e[arenafmt.EntryMeta], []byte("meta.v1"), []byte("meta.v2"), 1)

			return ""
		})},
		{Name: "brainview-schema-v2", Category: U, Code: archive.EUnsupported, Archive: rebuilt(func(e map[string][]byte) string {
			e[arenafmt.EntryBrainView] = bytes.Replace(e[arenafmt.EntryBrainView], []byte("brainview.v1"), []byte("brainview.v2"), 1)

			return ""
		})},
		{Name: "brainview-unknown-field", Category: C, Code: archive.ENonCanonical, Archive: rebuilt(func(e map[string][]byte) string {
			e[arenafmt.EntryBrainView] = bytes.Replace(e[arenafmt.EntryBrainView], []byte(`"window"`), []byte(`"fault_family":"F03","window"`), 1)

			return ""
		})},
		{Name: "brainview-noncanonical", Category: C, Code: archive.ENonCanonical, Archive: rebuilt(func(e map[string][]byte) string {
			e[arenafmt.EntryBrainView] = append(e[arenafmt.EntryBrainView], ' ')

			return ""
		})},
		{Name: "brainview-unknown-metric", Category: C, Code: archive.ENonCanonical, Archive: rebuilt(func(e map[string][]byte) string {
			e[arenafmt.EntryBrainView] = bytes.Replace(e[arenafmt.EntryBrainView], []byte(`"http_requests_total"`), []byte(`"arena_fault_active"`), 1)

			return ""
		})},
		// CP6-valid archives that exceed an ODYS operational budget: arena
		// admits them, ODYS refuses them as RESOURCE_LIMIT.
		{Name: "limit-archive-bytes", Category: R, Code: archive.ELimitExceeded, Archive: valid, Limits: archive.Limits{MaxArchiveBytes: int64(len(valid) - 1)}},
		{Name: "limit-entry-bytes", Category: R, Code: archive.ELimitExceeded, Archive: valid, Limits: archive.Limits{MaxEntryBytes: 64}},
		{Name: "limit-total-bytes", Category: R, Code: archive.ELimitExceeded, Archive: valid, Limits: archive.Limits{MaxEntryBytes: 4096, MaxTotalBytes: 512}},
		{Name: "limit-stream-bytes", Category: R, Code: archive.ELimitExceeded, Archive: raw(ms, make([]byte, 1<<20)), Limits: archive.Limits{MaxStreamBytes: 512 << 10}},
		{Name: "limit-marker-bytes", Category: R, Code: archive.ELimitExceeded, Archive: valid, Mutate: rewrite("COMPLETE", paddedMarker)},
	}
	if firstErr != nil {
		return nil, firstErr
	}

	return cases, nil
}

// TreeState is a path/mode/mtime/sha256 listing of dir, for proving a
// reader left its source untouched.
func TreeState(dir string) (string, error) {
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h := ""
		if d.Type().IsRegular() {
			body, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			s := sha256.Sum256(body)
			h = hex.EncodeToString(s[:])
		}
		rel, _ := filepath.Rel(dir, p)
		b.WriteString(rel + " " + info.Mode().String() + " " + info.ModTime().UTC().Format(time.RFC3339Nano) + " " + h + "\n")

		return nil
	})

	return b.String(), err
}
