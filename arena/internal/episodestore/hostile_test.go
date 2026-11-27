package episodestore

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/psekashyap/odys/arena/internal/evaluator"
)

type member struct {
	name     string
	body     []byte
	typeflag byte
	link     string
}

func reg(name string, body []byte) member {
	return member{name: name, body: body, typeflag: tar.TypeReg}
}

// goodMembers finalizes a real archive and returns its members in canonical
// order, ready to be mutated.
func goodMembers(t *testing.T) []member {
	t.Helper()
	s, root := newStore(t, nil)
	mustFinalize(t, s, fixture(t, testEpisodeID))
	b, err := os.ReadFile(filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseArchive(b)
	if err != nil {
		t.Fatal(err)
	}
	var out []member
	for n, body := range parsed {
		out = append(out, reg(n, body))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })

	return out
}

func replaceMember(ms []member, name string, m member) []member {
	out := append([]member(nil), ms...)
	out[find(out, name)] = m

	return out
}

func find(ms []member, name string) int {
	for i, m := range ms {
		if m.name == name {
			return i
		}
	}
	panic("no member " + name)
}

// withManifest recomputes a consistent manifest over every non-manifest
// member that the closed table knows, so a hostile change is caught by the
// specific check under test and not merely by a stale manifest.
func withManifest(t *testing.T, ms []member, mutate func(*Manifest)) []member {
	t.Helper()
	var good Manifest
	if err := strictDecode(ms[find(ms, EntryManifest)].body, &good); err != nil {
		t.Fatal(err)
	}
	m := Manifest{SchemaVersion: ArchiveSchema, EpisodeID: testEpisodeID, TruthSeal: good.TruthSeal, Entries: []ManifestEntry{}}
	for _, x := range ms {
		spec, ok := entryTable[x.name]
		if !ok {
			continue
		}
		m.Entries = append(m.Entries, ManifestEntry{Path: x.name, Class: spec.class, Size: int64(len(x.body)), SHA256: sumHex(x.body)})
	}
	sort.Slice(m.Entries, func(i, j int) bool { return m.Entries[i].Path < m.Entries[j].Path })
	if mutate != nil {
		mutate(&m)
	}
	b, err := marshalJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	out := append([]member(nil), ms...)
	out[find(out, EntryManifest)] = reg(EntryManifest, b)

	return out
}

func buildTar(t *testing.T, ms []member) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range ms {
		h := &tar.Header{Typeflag: m.typeflag, Name: m.name, Mode: 0o444, Size: int64(len(m.body)), Linkname: m.link, Format: tar.FormatUSTAR}
		if m.typeflag != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write(m.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

func compress(t *testing.T, raw []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw, _ := zstd.NewWriter(&out)
	_, _ = zw.Write(raw)
	_ = zw.Close()

	return out.Bytes()
}

type install struct {
	skipMarker  bool
	sidecarBody *string
	markerMut   func(*completionMarker)
}

// installArchive writes archive bytes plus a sidecar and marker that are
// consistent with them (unless the option says otherwise), into a fresh
// store, and returns that store.
func installArchive(t *testing.T, archive []byte, o install) *LocalStore {
	t.Helper()
	s, root := newStore(t, nil)
	d := epDir(root, testEpisodeID)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	sha := sumHex(archive)
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(d, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("archive.tar.zst", archive)
	if o.sidecarBody != nil {
		write("archive.sha256", []byte(*o.sidecarBody))
	} else {
		write("archive.sha256", sidecarBytes(sha))
	}
	if !o.skipMarker {
		mk := completionMarker{SchemaVersion: markerSchema, EpisodeID: testEpisodeID, ArchiveSchema: ArchiveSchema, ArchiveSHA256: sha, ArchiveSize: int64(len(archive))}
		if o.markerMut != nil {
			o.markerMut(&mk)
		}
		b, _ := marshalJSON(mk)
		write("COMPLETE", b)
	}

	return s
}

func requireRejected(t *testing.T, s *LocalStore, want error) {
	t.Helper()
	if _, err := s.OpenBrain(testEpisodeID); err == nil {
		t.Fatal("OpenBrain accepted a hostile archive")
	} else if want != nil && !errors.Is(err, want) {
		t.Fatalf("OpenBrain err = %v, want %v", err, want)
	}
	if _, err := s.OpenEvaluator(testEpisodeID); err == nil {
		t.Fatal("OpenEvaluator accepted a hostile archive")
	} else if want != nil && !errors.Is(err, want) {
		t.Fatalf("OpenEvaluator err = %v, want %v", err, want)
	}
}

func TestHostileBaselineConstructionIsAccepted(t *testing.T) {
	// The hostile builders reproduce a valid archive exactly, so every
	// rejection below is caused by its one mutation.
	ms := withManifest(t, goodMembers(t), nil)
	s := installArchive(t, compress(t, buildTar(t, ms)), install{})
	if _, err := s.OpenEvaluator(testEpisodeID); err != nil {
		t.Fatalf("baseline rejected: %v", err)
	}
	if _, err := s.OpenBrain(testEpisodeID); err != nil {
		t.Fatalf("baseline rejected: %v", err)
	}
}

func TestReaderRejectsArchiveSHAMismatch(t *testing.T) {
	s, root := newStore(t, nil)
	mustFinalize(t, s, fixture(t, testEpisodeID))
	p := filepath.Join(epDir(root, testEpisodeID), "archive.tar.zst")
	b, _ := os.ReadFile(p)
	b[len(b)-1] ^= 0x01
	_ = os.WriteFile(p, b, 0o600)
	requireRejected(t, s, ErrCorruptArchive)

	// A wrong sidecar over an intact archive is equally rejected.
	s2 := installArchive(t, compress(t, buildTar(t, withManifest(t, goodMembers(t), nil))), install{sidecarBody: ptr(strings.Repeat("0", 64) + "  archive.tar.zst\n")})
	requireRejected(t, s2, ErrCorruptArchive)

	// Marker digest disagreeing with the file.
	s3 := installArchive(t, compress(t, buildTar(t, withManifest(t, goodMembers(t), nil))), install{markerMut: func(m *completionMarker) { m.ArchiveSHA256 = strings.Repeat("1", 64) }})
	requireRejected(t, s3, ErrCorruptArchive)
	s4 := installArchive(t, compress(t, buildTar(t, withManifest(t, goodMembers(t), nil))), install{markerMut: func(m *completionMarker) { m.ArchiveSize++ }})
	requireRejected(t, s4, ErrCorruptArchive)
}

func ptr(s string) *string { return &s }

func TestReaderRequiresCompletionMarker(t *testing.T) {
	s := installArchive(t, compress(t, buildTar(t, withManifest(t, goodMembers(t), nil))), install{skipMarker: true})
	requireRejected(t, s, ErrNotFinalized)
}

func TestReaderRejectsMalformedSidecarAndMarker(t *testing.T) {
	archive := compress(t, buildTar(t, withManifest(t, goodMembers(t), nil)))
	sha := sumHex(archive)
	for name, body := range map[string]string{
		"empty":         "",
		"no newline":    sha + "  archive.tar.zst",
		"wrong name":    sha + "  other\n",
		"short hash":    sha[:63] + "  archive.tar.zst\n",
		"upper hash":    strings.ToUpper(sha) + "  archive.tar.zst\n",
		"extra line":    sha + "  archive.tar.zst\n" + sha + "  archive.tar.zst\n",
		"single space":  sha + " archive.tar.zst\n",
		"json":          `{"sha256":"` + sha + `"}`,
		"leading space": " " + sha + "  archive.tar.zst\n",
	} {
		s := installArchive(t, archive, install{sidecarBody: ptr(body)})
		if _, err := s.OpenEvaluator(testEpisodeID); err == nil {
			t.Errorf("%s: sidecar accepted", name)
		}
	}
	for name, mut := range map[string]func(*completionMarker){
		"other episode": func(m *completionMarker) { m.EpisodeID = "ep-other" },
		"unknown ver":   func(m *completionMarker) { m.SchemaVersion = "arena.episode.complete.v9" },
		"unknown arch":  func(m *completionMarker) { m.ArchiveSchema = "arena.episode.archive.v9" },
	} {
		s := installArchive(t, archive, install{markerMut: mut})
		if _, err := s.OpenBrain(testEpisodeID); err == nil {
			t.Errorf("%s: marker accepted", name)
		}
	}
	// Marker with an unknown field or trailing data.
	s := installArchive(t, archive, install{})
	root := filepath.Dir(filepath.Dir(s.episodeDir(testEpisodeID)))
	mp := filepath.Join(root, "episodes", testEpisodeID, "COMPLETE")
	b, _ := os.ReadFile(mp)
	_ = os.WriteFile(mp, append(b, []byte(`{}`)...), 0o600)
	if _, err := s.OpenBrain(testEpisodeID); err == nil {
		t.Error("marker with trailing data accepted")
	}
	_ = os.WriteFile(mp, bytes.Replace(b, []byte(`"episode_id"`), []byte(`"x":1,"episode_id"`), 1), 0o600)
	if _, err := s.OpenBrain(testEpisodeID); err == nil {
		t.Error("marker with unknown field accepted")
	}
}

func TestReaderRejectsStructuralAttacks(t *testing.T) {
	base := goodMembers(t)
	dup := append(append([]member(nil), base...), reg(EntryBrainView, base[find(base, EntryBrainView)].body))
	// A duplicate placed in sorted position too (tar has no other rule).
	dupSorted := append([]member(nil), base[:find(base, EntryBrainView)+1]...)
	dupSorted = append(dupSorted, base[find(base, EntryBrainView)])
	dupSorted = append(dupSorted, base[find(base, EntryBrainView)+1:]...)

	unsorted := append([]member(nil), base...)
	unsorted[0], unsorted[1] = unsorted[1], unsorted[0]

	cases := map[string][]member{
		"duplicate member (end)":    dup,
		"duplicate member (sorted)": dupSorted,
		"out of order":              unsorted,
		"path traversal":            append(append([]member(nil), base...), reg("../evil.json", []byte("{}"))),
		"nested traversal":          append(append([]member(nil), base...), reg("brain/../../evil", []byte("{}"))),
		"absolute path":             append(append([]member(nil), base...), reg("/etc/passwd", []byte("x"))),
		"dot segment":               append(append([]member(nil), base...), reg("./brain/x", []byte("x"))),
		"backslash":                 append(append([]member(nil), base...), reg(`brain\x`, []byte("x"))),
		"unknown member":            withManifest(t, append(append([]member(nil), base...), reg("zzz/unknown.json", []byte("{}"))), nil),
		"extra brain-side entry":    withManifest(t, append(append([]member(nil), base...), reg("brain/truth.json", []byte("{}"))), nil),
		"symlink member":            append(append([]member(nil), base...), member{name: "zlink", typeflag: tar.TypeSymlink, link: "/etc/passwd"}),
		"hardlink member":           append(append([]member(nil), base...), member{name: "zhard", typeflag: tar.TypeLink, link: EntryTruth}),
		"known name as symlink":     replaceMember(base, EntryTruth, member{name: EntryTruth, typeflag: tar.TypeSymlink, link: "/etc/passwd"}),
		"known name as hardlink":    replaceMember(base, EntryBrainView, member{name: EntryBrainView, typeflag: tar.TypeLink, link: EntryTruth}),
		"directory member":          append(append([]member(nil), base...), member{name: "zdir", typeflag: tar.TypeDir}),
	}
	for name, ms := range cases {
		t.Run(name, func(t *testing.T) {
			requireRejected(t, installArchive(t, compress(t, buildTar(t, ms)), install{}), nil)
		})
	}
}

func TestReaderRejectsSymlinkedFilesOnDisk(t *testing.T) {
	s, root := newStore(t, nil)
	mustFinalize(t, s, fixture(t, testEpisodeID))
	d := epDir(root, testEpisodeID)
	real := filepath.Join(d, "archive.tar.zst")
	moved := filepath.Join(t.TempDir(), "elsewhere.tar.zst")
	if err := os.Rename(real, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, real); err != nil {
		t.Skip("no symlinks")
	}
	requireRejected(t, s, nil)
}

func TestReaderRejectsUnknownSchemaVersions(t *testing.T) {
	base := goodMembers(t)
	ms := withManifest(t, base, func(m *Manifest) { m.SchemaVersion = "arena.episode.archive.v2" })
	requireRejected(t, installArchive(t, compress(t, buildTar(t, ms)), install{}), ErrUnsupportedSchema)

	bv := append([]member(nil), base...)
	bv[find(bv, EntryBrainView)] = reg(EntryBrainView, bytes.Replace(bv[find(bv, EntryBrainView)].body, []byte("arena.brainview.v1"), []byte("arena.brainview.v9"), 1))
	requireRejected(t, installArchive(t, compress(t, buildTar(t, withManifest(t, bv, nil))), install{}), ErrUnsupportedSchema)

	oc := append([]member(nil), base...)
	oc[find(oc, EntryOutcome)] = reg(EntryOutcome, bytes.Replace(oc[find(oc, EntryOutcome)].body, []byte(evaluator.OutcomeSchemaVersion), []byte("arena.evaluator.outcome.v9"), 1))
	requireRejected(t, installArchive(t, compress(t, buildTar(t, withManifest(t, oc, nil))), install{}), ErrUnsupportedSchema)
}

func TestReaderRejectsMissingMandatoryEntry(t *testing.T) {
	base := goodMembers(t)
	for _, name := range []string{EntryMeta, EntryBrainView, EntryTruth, EntryTruthSeal, EntryOutcome} {
		t.Run(name, func(t *testing.T) {
			var ms []member
			for _, m := range base {
				if m.name != name {
					ms = append(ms, m)
				}
			}
			requireRejected(t, installArchive(t, compress(t, buildTar(t, withManifest(t, ms, nil))), install{}), ErrCorruptArchive)
		})
	}
	// No manifest at all.
	var noManifest []member
	for _, m := range base {
		if m.name != EntryManifest {
			noManifest = append(noManifest, m)
		}
	}
	requireRejected(t, installArchive(t, compress(t, buildTar(t, noManifest)), install{}), ErrCorruptArchive)
}

func TestReaderRejectsManifestMemberMismatch(t *testing.T) {
	base := goodMembers(t)
	good := withManifest(t, base, nil)

	body := append([]member(nil), good...)
	i := find(body, EntryOutcome)
	body[i] = reg(EntryOutcome, append(append([]byte(nil), body[i].body...), ' '))
	requireRejected(t, installArchive(t, compress(t, buildTar(t, body)), install{}), ErrCorruptArchive)

	for name, mut := range map[string]func(*Manifest){
		"missing entry":      func(m *Manifest) { m.Entries = m.Entries[1:] },
		"phantom entry":      func(m *Manifest) { m.Entries = append(m.Entries, ManifestEntry{Path: "zzz.json", Class: ClassBrain}) },
		"wrong hash":         func(m *Manifest) { m.Entries[0].SHA256 = strings.Repeat("0", 64) },
		"wrong size":         func(m *Manifest) { m.Entries[0].Size++ },
		"duplicate entry":    func(m *Manifest) { m.Entries = append(m.Entries, m.Entries[len(m.Entries)-1]) },
		"reordered":          func(m *Manifest) { m.Entries[0], m.Entries[1] = m.Entries[1], m.Entries[0] },
		"truth reclassified": func(m *Manifest) { reclass(m, EntryTruth, ClassBrain) },
		"brain reclassified": func(m *Manifest) { reclass(m, EntryBrainView, ClassEvaluator) },
		"other episode":      func(m *Manifest) { m.EpisodeID = "ep-other" },
		"other truth seal":   func(m *Manifest) { m.TruthSeal = "sha256:" + strings.Repeat("0", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			ms := withManifest(t, base, mut)
			requireRejected(t, installArchive(t, compress(t, buildTar(t, ms)), install{}), ErrCorruptArchive)
		})
	}

	// Manifest that is valid JSON but not the canonical encoding.
	ms := append([]member(nil), good...)
	mi := find(ms, EntryManifest)
	ms[mi] = reg(EntryManifest, append([]byte(" "), ms[mi].body...))
	requireRejected(t, installArchive(t, compress(t, buildTar(t, ms)), install{}), ErrCorruptArchive)
}

func reclass(m *Manifest, path string, c Class) {
	for i := range m.Entries {
		if m.Entries[i].Path == path {
			m.Entries[i].Class = c
		}
	}
}

func TestReaderRejectsTamperedTruthAndSeal(t *testing.T) {
	base := goodMembers(t)
	truth := base[find(base, EntryTruth)].body
	seal := base[find(base, EntryTruthSeal)].body

	mutate := func(name string, f func(ms []member)) {
		t.Run(name, func(t *testing.T) {
			ms := append([]member(nil), base...)
			f(ms)
			// Manifest is regenerated so the archive is internally
			// consistent: only the truth check can reject it.
			requireRejected(t, installArchive(t, compress(t, buildTar(t, withManifest(t, ms, func(m *Manifest) {
				m.TruthSeal = strings.TrimSpace(string(ms[find(ms, EntryTruthSeal)].body))
			}))), install{}), ErrCorruptArchive)
		})
	}

	mutate("mutated truth (seed)", func(ms []member) {
		ms[find(ms, EntryTruth)] = reg(EntryTruth, bytes.Replace(truth, []byte("424242"), []byte("424243"), 1))
	})
	mutate("mutated truth (provider ref)", func(ms []member) {
		ms[find(ms, EntryTruth)] = reg(EntryTruth, bytes.Replace(truth, []byte("orders-db"), []byte("orders-dc"), 1))
	})
	mutate("bad seal (other hash)", func(ms []member) {
		ms[find(ms, EntryTruthSeal)] = reg(EntryTruthSeal, []byte("sha256:"+strings.Repeat("0", 64)))
	})
	mutate("bad seal (malformed)", func(ms []member) {
		ms[find(ms, EntryTruthSeal)] = reg(EntryTruthSeal, []byte("not-a-seal"))
	})
	mutate("bad seal (archive sha used as seal)", func(ms []member) {
		ms[find(ms, EntryTruthSeal)] = reg(EntryTruthSeal, []byte("sha256:"+sumHex(truth)))
	})
	mutate("non-canonical truth (indented)", func(ms []member) {
		var out bytes.Buffer
		_ = jsonIndent(&out, truth)
		ms[find(ms, EntryTruth)] = reg(EntryTruth, out.Bytes())
	})
	mutate("non-canonical truth (trailing newline)", func(ms []member) {
		ms[find(ms, EntryTruth)] = reg(EntryTruth, append(append([]byte(nil), truth...), '\n'))
	})
	mutate("truth of another episode", func(ms []member) {
		other := sealedTruth(t, "ep-cp6-0009")
		ms[find(ms, EntryTruth)] = reg(EntryTruth, other.Canonical())
		ms[find(ms, EntryTruthSeal)] = reg(EntryTruthSeal, []byte(other.Seal().String()))
	})
	_ = seal

	// Outcome that references a different truth seal.
	t.Run("outcome for another truth", func(t *testing.T) {
		ms := append([]member(nil), base...)
		i := find(ms, EntryOutcome)
		old := []byte(strings.TrimSpace(string(seal)))
		ms[i] = reg(EntryOutcome, bytes.Replace(ms[i].body, old, []byte("sha256:"+strings.Repeat("0", 64)), 1))
		requireRejected(t, installArchive(t, compress(t, buildTar(t, withManifest(t, ms, nil))), install{}), ErrCorruptArchive)
	})
}

func TestReaderRejectsMalformedBrainViewAndMeta(t *testing.T) {
	base := goodMembers(t)
	bv := base[find(base, EntryBrainView)].body
	for name, body := range map[string][]byte{
		"unknown field":  bytes.Replace(bv, []byte(`"logs"`), []byte(`"secret_truth":"x","logs"`), 1),
		"trailing":       append(append([]byte(nil), bv...), '\n'),
		"not json":       []byte("not json"),
		"non canonical":  append([]byte(" "), bv...),
		"empty document": []byte("{}"),
	} {
		t.Run(name, func(t *testing.T) {
			ms := append([]member(nil), base...)
			ms[find(ms, EntryBrainView)] = reg(EntryBrainView, body)
			requireRejected(t, installArchive(t, compress(t, buildTar(t, withManifest(t, ms, nil))), install{}), nil)
		})
	}
	meta := base[find(base, EntryMeta)].body
	for name, body := range map[string][]byte{
		"not archived":  bytes.Replace(meta, []byte(`"state":"ARCHIVED"`), []byte(`"state":"INVALID"`), 1),
		"other episode": bytes.Replace(meta, []byte(testEpisodeID), []byte("ep-other"), 1),
		"unknown field": bytes.Replace(meta, []byte(`"history"`), []byte(`"x":1,"history"`), 1),
	} {
		t.Run("meta "+name, func(t *testing.T) {
			ms := append([]member(nil), base...)
			ms[find(ms, EntryMeta)] = reg(EntryMeta, body)
			requireRejected(t, installArchive(t, compress(t, buildTar(t, withManifest(t, ms, nil))), install{}), nil)
		})
	}
}

func TestReaderRejectsCorruptStreams(t *testing.T) {
	raw := buildTar(t, withManifest(t, goodMembers(t), nil))
	good := compress(t, raw)

	trunc := good[:len(good)/2]
	flipped := append([]byte(nil), good...)
	flipped[len(flipped)/2] ^= 0xff
	cases := map[string][]byte{
		"not zstd":            []byte("this is not a zstd stream at all"),
		"empty":               {},
		"truncated zstd":      trunc,
		"bit flipped zstd":    flipped,
		"zstd of garbage tar": compress(t, bytes.Repeat([]byte{0x41}, 2048)),
		"truncated tar":       compress(t, raw[:len(raw)/2]),
		"trailing garbage":    compress(t, append(append([]byte(nil), raw...), []byte("EXTRA-DATA-AFTER-TAR-END")...)),
		"plain tar (no zstd)": raw,
	}
	for name, archive := range cases {
		t.Run(name, func(t *testing.T) {
			requireRejected(t, installArchive(t, archive, install{}), nil)
		})
	}
}

func TestReaderRejectsOversizedMemberClaims(t *testing.T) {
	// A member whose header claims more than the per-entry cap is refused
	// before its body is read.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: EntryManifest, Mode: 0o444, Size: EpisodeArchiveContract.MaxEntryBytes + 1, Format: tar.FormatUSTAR})
	_ = time.Now
	requireRejected(t, installArchive(t, compress(t, buf.Bytes()), install{}), nil)
}

// The tar type guard must be the thing that rejects a non-regular member.
// The hostile member is an expected, optional, opaque entry with an empty
// body, and the manifest is regenerated to match, so with the guard removed
// every other check passes.
func TestNonRegularMembersAreRejectedByTypeGuardAlone(t *testing.T) {
	base := goodMembers(t)
	i := -1
	for j, m := range base {
		if m.name == EntryObsLogs {
			i = j
		}
	}
	if i < 0 {
		t.Fatal("fixture has no logs observation")
	}
	with := func(m member) []member {
		ms := append([]member(nil), base...)
		ms[i] = m

		return withManifest(t, ms, nil)
	}

	regular := with(reg(EntryObsLogs, nil))
	s := installArchive(t, compress(t, buildTar(t, regular)), install{})
	if _, err := s.OpenEvaluator(testEpisodeID); err != nil {
		t.Fatalf("regular empty member rejected: %v", err)
	}

	for name, m := range map[string]member{
		"symlink":  {name: EntryObsLogs, typeflag: tar.TypeSymlink, link: "/etc/passwd"},
		"hardlink": {name: EntryObsLogs, typeflag: tar.TypeLink, link: EntryTruth},
	} {
		t.Run(name, func(t *testing.T) {
			s := installArchive(t, compress(t, buildTar(t, with(m))), install{})
			for _, open := range []func() error{
				func() error { _, err := s.OpenBrain(testEpisodeID); return err },
				func() error { _, err := s.OpenEvaluator(testEpisodeID); return err },
			} {
				err := open()
				if !errors.Is(err, ErrCorruptArchive) || !strings.Contains(err.Error(), "not a regular file") {
					t.Fatalf("err = %v, want rejection for a non-regular member", err)
				}
			}
		})
	}
}
