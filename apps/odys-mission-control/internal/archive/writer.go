package archive

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

// The writer exists only to produce labelled SYNTHETIC archives and test
// fixtures in ODYS-owned scratch directories. It mirrors arena's
// buildArchive layout (USTAR, mode 0444, epoch mtime, sorted members, no
// directory entries, zstd SpeedDefault, concurrency 1, 8 MiB window) so the
// pinned oracle can verify its output; an archive's bytes being valid CP6
// never makes its content genuine evidence (provenance is decided by the
// exporter, internal/export).

// writerWindowBytes mirrors episodestore.writerWindowBytes.
const writerWindowBytes = 8 << 20

// Episode is the material of one synthetic archive.
type Episode struct {
	ID        string
	History   []string
	Truth     arenafmt.Truth
	Outcome   arenafmt.Outcome
	BrainView brainplane.ArenaView
	// BrainView5s, when set, is archived as the dual-cadence member
	// brain/brainview-5s.json in its BRAIN_5S canonical form (its raw
	// record observation/brain-metrics-5s.json goes in Observations; a
	// hostile fixture may omit one of the two).
	BrainView5s *brainplane.ArenaView
	// Observations maps an observation member name to its raw bytes.
	Observations map[string][]byte
}

// Entries builds the canonical member set (every member but the manifest)
// and returns it with the truth seal.
func (e Episode) Entries() (map[string][]byte, string, error) {
	entries, seal, err := e.small()
	if err != nil {
		return nil, "", err
	}
	bv, err := brainplane.MarshalArenaView(e.BrainView)
	if err != nil {
		return nil, "", err
	}
	entries[arenafmt.EntryBrainView] = bv
	if e.BrainView5s != nil {
		if entries[arenafmt.EntryBrainView5s], err = brainplane.MarshalArenaViewShape(*e.BrainView5s, brainplane.ShapeRC5S); err != nil {
			return nil, "", err
		}
	}

	return entries, seal, nil
}

// small builds every member but the manifest and the BrainView.
func (e Episode) small() (map[string][]byte, string, error) {
	truth, err := arenafmt.CanonicalTruth(e.Truth)
	if err != nil {
		return nil, "", err
	}
	seal := arenafmt.SealOf(truth)
	o := e.Outcome
	o.SchemaVersion, o.TruthSeal = arenafmt.OutcomeSchema, seal
	if o.Findings == nil {
		o.Findings = []arenafmt.OutcomeFinding{}
	}
	if o.Faults == nil {
		o.Faults = []arenafmt.OutcomeResult{}
	}
	if o.Reasons == nil {
		o.Reasons = []arenafmt.OutcomeReason{}
	}
	outcome, err := arenafmt.Marshal(o)
	if err != nil {
		return nil, "", err
	}
	history := e.History
	if history == nil {
		history = []string{}
	}
	meta, err := arenafmt.Marshal(arenafmt.Meta{SchemaVersion: arenafmt.MetaSchema, EpisodeID: e.ID, State: arenafmt.MetaStateArchived,
		History: history, RunEnvelopeStart: arenafmt.MetaStateArchived})
	if err != nil {
		return nil, "", err
	}
	entries := map[string][]byte{
		arenafmt.EntryMeta:      meta,
		arenafmt.EntryTruth:     truth,
		arenafmt.EntryTruthSeal: []byte(seal),
		arenafmt.EntryOutcome:   outcome,
	}
	for name, b := range e.Observations {
		if spec, ok := arenafmt.MemberTable[name]; !ok || spec.Required || spec.Class != arenafmt.ClassEvaluator {
			return nil, "", fmt.Errorf("archive: %q is not an observation member", name)
		}
		entries[name] = b
	}

	return entries, seal, nil
}

// Member is one raw tar member for BuildRaw (hostile fixtures).
type Member struct {
	Name     string
	Body     []byte
	Typeflag byte
	Linkname string
}

// BuildArchive mirrors episodestore.buildArchive: it derives the manifest,
// orders members and compresses deterministically.
func BuildArchive(id, seal string, entries map[string][]byte) (archive, manifest []byte, err error) {
	m := arenafmt.Manifest{SchemaVersion: arenafmt.ArchiveSchema, EpisodeID: id, TruthSeal: seal, Entries: []arenafmt.ManifestEntry{}}
	for name, body := range entries {
		spec, ok := arenafmt.MemberTable[name]
		if !ok {
			return nil, nil, fmt.Errorf("archive: unknown entry %q", name)
		}
		m.Entries = append(m.Entries, arenafmt.ManifestEntry{Path: name, Class: spec.Class, Size: int64(len(body)), SHA256: arenafmt.SumHex(body)})
	}
	sort.Slice(m.Entries, func(i, j int) bool { return m.Entries[i].Path < m.Entries[j].Path })
	manifest, err = arenafmt.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	members := []Member{{Name: arenafmt.EntryManifest, Body: manifest}}
	for name, body := range entries {
		members = append(members, Member{Name: name, Body: body})
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })
	archive, err = BuildRaw(members, nil)

	return archive, manifest, err
}

// BuildRaw writes members in the given order with arena's header and
// compression parameters, then appends trailer (uncompressed bytes after the
// tar end marker, inside the zstd stream). Hostile tests use it directly.
func BuildRaw(members []Member, trailer []byte) ([]byte, error) {
	var out bytes.Buffer
	zw, err := zstd.NewWriter(&out, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithWindowSize(writerWindowBytes))
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	for _, mb := range members {
		flag := mb.Typeflag
		if flag == 0 {
			flag = tar.TypeReg
		}
		hdr := &tar.Header{Typeflag: flag, Name: mb.Name, Linkname: mb.Linkname, Mode: 0o444,
			ModTime: time.Unix(0, 0).UTC(), Format: tar.FormatUSTAR}
		if flag == tar.TypeReg {
			hdr.Size = int64(len(mb.Body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = zw.Close()

			return nil, err
		}
		if flag == tar.TypeReg {
			if _, err := tw.Write(mb.Body); err != nil {
				_ = zw.Close()

				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		_ = zw.Close()

		return nil, err
	}
	if len(trailer) > 0 {
		if _, err := zw.Write(trailer); err != nil {
			_ = zw.Close()

			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}

	return out.Bytes(), nil
}

// Install writes a finalized episode (archive, sidecar, COMPLETE) under
// storeDir/episodes/<id>, creating directories. It is for ODYS-owned
// scratch and synthetic trees only and refuses to overwrite.
func Install(storeDir, id string, archive []byte) error {
	if !arenafmt.ValidEpisodeID(id) {
		return errors.New("archive: unsafe episode id")
	}
	dir := filepath.Join(storeDir, episodesDir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	sha := arenafmt.SumHex(archive)
	marker, err := arenafmt.Marshal(arenafmt.CompletionMarker{SchemaVersion: arenafmt.MarkerSchema, EpisodeID: id,
		ArchiveSchema: arenafmt.ArchiveSchema, ArchiveSHA256: sha, ArchiveSize: int64(len(archive))})
	if err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		body []byte
	}{{archiveFile, archive}, {sidecarFile, arenafmt.SidecarBytes(sha)}, {markerFile, marker}} {
		w, err := os.OpenFile(filepath.Join(dir, f.name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
		if err != nil {
			return err
		}
		if _, err := w.Write(f.body); err != nil {
			_ = w.Close()

			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
	}

	return nil
}

// WriteEpisode builds and installs one synthetic episode archive.
func WriteEpisode(storeDir string, e Episode) (sha string, err error) {
	entries, seal, err := e.Entries()
	if err != nil {
		return "", err
	}
	a, _, err := BuildArchive(e.ID, seal, entries)
	if err != nil {
		return "", err
	}
	if err := Install(storeDir, e.ID, a); err != nil {
		return "", err
	}

	return arenafmt.SumHex(a), nil
}

// WriteEpisodeStreamed builds and installs one synthetic episode archive
// whose BrainView member is the file at brainView (written by a streaming
// generator, never held in memory): the archive is compressed straight to
// disk with arena's member order, header and compression parameters.
func WriteEpisodeStreamed(storeDir string, e Episode, brainView string) (sha string, err error) {
	entries, seal, err := e.small()
	if err != nil {
		return "", err
	}
	bvSHA, err := fileSHA(brainView)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(brainView)
	if err != nil {
		return "", err
	}
	m := arenafmt.Manifest{SchemaVersion: arenafmt.ArchiveSchema, EpisodeID: e.ID, TruthSeal: seal, Entries: []arenafmt.ManifestEntry{}}
	for name, body := range entries {
		m.Entries = append(m.Entries, arenafmt.ManifestEntry{Path: name, Class: arenafmt.MemberTable[name].Class, Size: int64(len(body)), SHA256: arenafmt.SumHex(body)})
	}
	m.Entries = append(m.Entries, arenafmt.ManifestEntry{Path: arenafmt.EntryBrainView, Class: arenafmt.MemberTable[arenafmt.EntryBrainView].Class,
		Size: fi.Size(), SHA256: bvSHA})
	sort.Slice(m.Entries, func(i, j int) bool { return m.Entries[i].Path < m.Entries[j].Path })
	manifest, err := arenafmt.Marshal(m)
	if err != nil {
		return "", err
	}
	entries[arenafmt.EntryManifest] = manifest
	names := []string{arenafmt.EntryBrainView}
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)

	tmp, err := os.CreateTemp(filepath.Dir(brainView), ".archive-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	zw, err := zstd.NewWriter(io.MultiWriter(tmp, h), zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithWindowSize(writerWindowBytes))
	if err != nil {
		tmp.Close()
		return "", err
	}
	tw := tar.NewWriter(zw)
	for _, n := range names {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: 0o444, ModTime: time.Unix(0, 0).UTC(), Format: tar.FormatUSTAR}
		if n == arenafmt.EntryBrainView {
			hdr.Size = fi.Size()
			if err = tw.WriteHeader(hdr); err == nil {
				err = copyFile(tw, brainView)
			}
		} else {
			hdr.Size = int64(len(entries[n]))
			if err = tw.WriteHeader(hdr); err == nil {
				_, err = tw.Write(entries[n])
			}
		}
		if err != nil {
			zw.Close()
			tmp.Close()
			return "", err
		}
	}
	if err = tw.Close(); err == nil {
		err = zw.Close()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	sha = hex.EncodeToString(h.Sum(nil))
	st, err := os.Stat(tmp.Name())
	if err != nil {
		return "", err
	}
	if err := installFile(storeDir, e.ID, tmp.Name(), sha, st.Size()); err != nil {
		return "", err
	}

	return sha, nil
}

func copyFile(w io.Writer, p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)

	return err
}

func fileSHA(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// installFile is Install for an archive already on disk (moved into place).
func installFile(storeDir, id, archivePath, sha string, size int64) error {
	if !arenafmt.ValidEpisodeID(id) {
		return errors.New("archive: unsafe episode id")
	}
	dir := filepath.Join(storeDir, episodesDir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	marker, err := arenafmt.Marshal(arenafmt.CompletionMarker{SchemaVersion: arenafmt.MarkerSchema, EpisodeID: id,
		ArchiveSchema: arenafmt.ArchiveSchema, ArchiveSHA256: sha, ArchiveSize: size})
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, archiveFile)
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("archive: %s exists", dst)
	}
	if err := os.Rename(archivePath, dst); err != nil {
		return err
	}
	if err := os.Chmod(dst, 0o444); err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		body []byte
	}{{sidecarFile, arenafmt.SidecarBytes(sha)}, {markerFile, marker}} {
		w, err := os.OpenFile(filepath.Join(dir, f.name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
		if err != nil {
			return err
		}
		if _, err := w.Write(f.body); err != nil {
			_ = w.Close()

			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
	}

	return nil
}
