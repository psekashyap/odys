package episodestore

import (
	"bytes"
	"context"
	"crypto/subtle"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fsseam"
)

// Input is one archived episode's material, ready to finalize.
type Input struct {
	// Sealed must be an ARCHIVED episode snapshot.
	Sealed episode.SealedEpisode
	// BrainView is the only Brain-facing material.
	BrainView brainview.BrainView
	// Truth is the evaluator's sealed truth; its canonical bytes and seal
	// are archived exactly as the evaluator produced them.
	Truth evaluator.SealedTruth
	// Outcome must reference Truth's seal.
	Outcome evaluator.EvaluatorOutcome
	// Observations is optional raw plane data kept for replay/evaluation. It
	// is evaluator-class: raw planes may hold identity the BrainView drops.
	Observations Observations

	// BrainView5s (DUAL-CADENCE CANDIDATE) is the optional BRAIN_5S view,
	// archived as brain/brainview-5s.json together with its raw record
	// Observations.BrainMetrics5s; nil on a 72427b7 episode.
	BrainView5s *brainview.BrainView5s
}

// Observations holds optional raw plane captures (opaque, already
// serialized by the collector).
type Observations struct {
	Logs       []byte
	Metrics    []byte
	Traces     []byte
	Kubernetes []byte
	// BrainMetrics5s is the raw record of the BRAIN_5S metric plane
	// (observation/brain-metrics-5s.json); only with Input.BrainView5s.
	BrainMetrics5s []byte
}

// Result describes a finalized archive.
type Result struct {
	EpisodeID     string
	ArchiveSHA256 string
	ArchiveSize   int64
	TruthSeal     evaluator.TruthSeal
	// AlreadyFinalized is true when an identical archive was already
	// complete and nothing was written.
	AlreadyFinalized bool
	// BrainPlane5s (DUAL-CADENCE CANDIDATE) is ARCHIVED when the input's
	// Brain plane is in the archive, why it was dropped otherwise, and ""
	// when the input had none. In-process only.
	BrainPlane5s brainview.Plane5sStatus
}

// LocalStore is the local episode store.
type LocalStore struct {
	root string
	fs   fsseam.FS
	// contract is the archive size contract this store writes and reads
	// under: EpisodeArchiveContract outside tests.
	contract ArchiveContract
}

// NewLocalStore opens (creating if needed) a store at root.
func NewLocalStore(root string, fsys fsseam.FS) (*LocalStore, error) {
	if fsys == nil {
		fsys = fsseam.OS{}
	}
	if root == "" {
		return nil, fmt.Errorf("%w: empty root", ErrInvalidEpisode)
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	s := &LocalStore{root: root, fs: fsys, contract: EpisodeArchiveContract}
	for _, d := range []string{"", "staging", "episodes", "envelopes"} {
		p := filepath.Join(root, d)
		if err := fsseam.MkdirAllDurable(fsys, p, 0o700); err != nil {
			return nil, err
		}
		if err := s.requireRealDir(p); err != nil {
			return nil, err
		}
	}

	return s, nil
}

func (s *LocalStore) requireRealDir(p string) error {
	info, err := s.fs.Lstat(p)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is not a real directory", ErrInvalidEpisode, p)
	}

	return nil
}

func (s *LocalStore) episodeDir(id string) string { return filepath.Join(s.root, "episodes", id) }
func (s *LocalStore) stagingDir(id string) string { return filepath.Join(s.root, "staging", id) }

func checkID(id string) error {
	if !controlstate.ValidEpisodeID(id) {
		return fmt.Errorf("%w: unsafe episode id", ErrInvalidEpisode)
	}

	return nil
}

func (s *LocalStore) collect(in Input) (id string, entries map[string][]byte, err error) {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidEpisode, fmt.Sprintf(format, args...))
	}
	id = in.Sealed.ID()
	if err := checkID(id); err != nil {
		return "", nil, err
	}
	if in.Sealed.State() != episode.EpisodeArchived {
		return "", nil, bad("episode is %s, not ARCHIVED", in.Sealed.State())
	}
	if in.Truth.Seal().IsZero() {
		return "", nil, bad("truth is not sealed")
	}
	if in.Truth.Truth().EpisodeID != id {
		return "", nil, bad("truth belongs to a different episode")
	}
	if !in.Outcome.TruthSeal.Equal(in.Truth.Seal()) {
		return "", nil, bad("outcome does not reference the truth seal")
	}
	if in.Outcome.Verdict.Validity != in.Sealed.Verdict().Validity {
		return "", nil, bad("outcome verdict disagrees with the sealed episode")
	}

	brain, err := brainview.Marshal(in.BrainView)
	if err != nil {
		return "", nil, err
	}
	outcome, err := evaluator.MarshalOutcome(in.Outcome)
	if err != nil {
		return "", nil, err
	}
	history := make([]string, 0)
	for _, h := range in.Sealed.History() {
		history = append(history, string(h))
	}
	meta, err := marshalJSON(Meta{
		SchemaVersion:    metaSchema,
		EpisodeID:        id,
		State:            string(in.Sealed.State()),
		History:          history,
		RunEnvelopeStart: string(episode.EnvelopeArchived),
	})
	if err != nil {
		return "", nil, err
	}

	entries = map[string][]byte{
		EntryMeta:      meta,
		EntryBrainView: brain,
		EntryTruth:     in.Truth.Canonical(),
		EntryTruthSeal: []byte(in.Truth.Seal().String()),
		EntryOutcome:   outcome,
	}
	if err := addBrainPlane5s(entries, in); err != nil {
		return "", nil, err
	}
	for name, b := range map[string][]byte{
		EntryObsLogs:     in.Observations.Logs,
		EntryObsMetrics:  in.Observations.Metrics,
		EntryObsTraces:   in.Observations.Traces,
		EntryObsKubernet: in.Observations.Kubernetes,
	} {
		if b != nil {
			entries[name] = b
		}
	}

	return id, entries, nil
}

// Finalize writes the episode archive. Sequence: temp archive in staging,
// fsync, rename into place, fsync directory; sidecar the same way; the
// completion marker last. Nothing reads as complete before the marker.
//
// If a complete archive already exists it is verified: identical content
// returns AlreadyFinalized, different content is ErrConflictingArchive and
// nothing is overwritten.
func (s *LocalStore) Finalize(ctx context.Context, in Input) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	id, entries, err := s.collect(in)
	if err != nil {
		return Result{}, err
	}
	seal := in.Truth.Seal()
	// One contract for writer and reader: content the reader
	// would refuse is never written, and nothing is marked COMPLETE that the
	// reader has not just consumed under the same contract.
	contract := s.contract
	plane := brainPlane5sOffered(entries)
	if err := contract.admit(entries); err != nil {
		// DUAL-CADENCE CANDIDATE: the optional Brain plane never costs the
		// Factory archive; without it the archive is the 72427b7 one.
		if !dropBrainPlane5s(entries) {
			return Result{}, err
		}
		plane = brainview.Plane5sDroppedArchiveContract
		if err := contract.admit(entries); err != nil {
			return Result{}, err
		}
	}
	archive, manifestBytes, err := buildArchive(id, seal.String(), entries)
	if err != nil {
		return Result{}, err
	}
	if int64(len(archive)) > contract.MaxArchiveBytes && dropBrainPlane5s(entries) {
		plane = brainview.Plane5sDroppedArchiveContract
		if archive, manifestBytes, err = buildArchive(id, seal.String(), entries); err != nil {
			return Result{}, err
		}
	}
	if int64(len(archive)) > contract.MaxArchiveBytes {
		return Result{}, fmt.Errorf("%w: compressed archive is %d bytes, contract allows %d",
			ErrArchiveContract, len(archive), contract.MaxArchiveBytes)
	}
	sha := sumHex(archive)
	if _, err := verifyArchiveBytes(id, archive, sha, contract, retainNothing); err != nil {
		// DUAL-CADENCE CANDIDATE: a Brain plane the reader would refuse
		// is dropped; the Factory archive is then the 72427b7 one.
		if !dropBrainPlane5s(entries) {
			return Result{}, fmt.Errorf("%w: the reader refuses the archive about to be finalized: %w", ErrArchiveContract, err)
		}
		plane = brainview.Plane5sDroppedReaderRefused
		if archive, manifestBytes, err = buildArchive(id, seal.String(), entries); err != nil {
			return Result{}, err
		}
		sha = sumHex(archive)
		if _, err := verifyArchiveBytes(id, archive, sha, contract, retainNothing); err != nil {
			return Result{}, fmt.Errorf("%w: the reader refuses the archive about to be finalized: %w", ErrArchiveContract, err)
		}
	}
	res := Result{EpisodeID: id, ArchiveSHA256: sha, ArchiveSize: int64(len(archive)), TruthSeal: seal, BrainPlane5s: plane}

	dir := s.episodeDir(id)
	mu := lockFor(dir)
	mu.Lock()
	defer mu.Unlock()

	// Completion is authoritative only when COMPLETE exists and no
	// FINALIZING guard does. A guard left by an interrupted or failed attempt
	// means the previous attempt never committed, so the episode is
	// unfinalized and may be finalized again.
	guarded, err := s.exists(filepath.Join(dir, finalizingFile))
	if err != nil {
		return Result{}, err
	}
	hasMarker, err := s.exists(filepath.Join(dir, markerFile))
	if err != nil {
		return Result{}, err
	}
	if hasMarker && !guarded {
		v, err := s.verify(id)
		if err != nil {
			return Result{}, fmt.Errorf("existing archive for %s is unreadable, not overwriting: %w", id, err)
		}
		if !bytes.Equal(v.manifestBytes, manifestBytes) {
			return Result{}, ErrConflictingArchive
		}
		if err := s.fs.SyncDir(dir); err != nil {
			return Result{}, fmt.Errorf("finalize completion marker: %w", err)
		}
		res.AlreadyFinalized = true
		res.ArchiveSHA256, res.ArchiveSize = v.archiveSHA, v.archiveSize

		return res, nil
	}

	stage := s.stagingDir(id)
	for _, d := range []string{dir, stage} {
		if err := fsseam.MkdirAllDurable(s.fs, d, 0o700); err != nil {
			return Result{}, err
		}
		if err := s.requireRealDir(d); err != nil {
			return Result{}, err
		}
	}
	// Leftover temps from an interrupted attempt are safe to clear.
	if stale, err := s.fs.ReadDir(stage); err == nil {
		for _, e := range stale {
			_ = s.fs.Remove(filepath.Join(stage, e.Name()))
		}
	}

	// Commit protocol: the FINALIZING guard is made durable first; readers
	// treat the episode as unfinalized while it exists. It is removed only
	// after the archive, sidecar and marker are all durable.
	guardPath := filepath.Join(dir, finalizingFile)
	if err := fsseam.Publish(s.fs, stage, guardPath, "FINALIZING.", []byte("finalizing\n")); err != nil {
		return Result{}, fmt.Errorf("finalize guard: %w", err)
	}
	if err := fsseam.Publish(s.fs, stage, filepath.Join(dir, archiveFile), "archive.tar.zst.", archive); err != nil {
		return Result{}, fmt.Errorf("finalize archive: %w", err)
	}
	if err := fsseam.Publish(s.fs, stage, filepath.Join(dir, sidecarFile), "archive.sha256.", sidecarBytes(sha)); err != nil {
		return Result{}, fmt.Errorf("finalize sidecar: %w", err)
	}
	marker, err := marshalJSON(completionMarker{
		SchemaVersion: markerSchema, EpisodeID: id, ArchiveSchema: ArchiveSchema,
		ArchiveSHA256: sha, ArchiveSize: int64(len(archive)),
	})
	if err != nil {
		return Result{}, err
	}
	if err := fsseam.Publish(s.fs, stage, filepath.Join(dir, markerFile), "COMPLETE.", marker); err != nil {
		return Result{}, fmt.Errorf("finalize completion marker: %w", err)
	}
	// Commit point: dropping the guard makes the episode authoritative. If
	// the removal cannot be made durable, put the guard back (best effort) so
	// a failed Finalize is never readable as complete.
	if err := s.fs.Remove(guardPath); err != nil {
		return Result{}, fmt.Errorf("finalize commit: %w", err)
	}
	if err := s.fs.SyncDir(dir); err != nil {
		_ = fsseam.Publish(s.fs, stage, guardPath, "FINALIZING.", []byte("finalizing\n"))

		return Result{}, fmt.Errorf("finalize commit: %w", err)
	}

	return res, nil
}

func (s *LocalStore) exists(p string) (bool, error) {
	if _, err := s.fs.Lstat(p); err != nil {
		if fsseam.IsNotExist(err) {
			return false, nil
		}

		return false, err
	}

	return true, nil
}

func sidecarBytes(sha string) []byte { return []byte(sha + "  " + archiveFile + "\n") }

var sidecarPattern = regexp.MustCompile(`^([0-9a-f]{64})  archive\.tar\.zst\n$`)

// verified is a fully validated archive. entries holds the members the
// readers return (everything but the raw observation planes); every
// member, retained or not, was hashed and checked against the manifest.
type verified struct {
	manifest      Manifest
	manifestBytes []byte
	entries       map[string][]byte
	digests       map[string]memberDigest
	archiveSHA    string
	archiveSize   int64
	truth         evaluator.SealedTruth
}

// retainForReaders keeps what checkContent and the readers return. The raw
// observation planes, the largest members, are verified by digest only and
// re-extracted on demand (EvaluatorArchive.Observation).
func retainForReaders(name string) bool {
	switch name {
	case EntryObsLogs, EntryObsMetrics, EntryObsTraces, EntryObsKubernet, EntryObsBrainMetrics5s:
		return false
	case EntryBrainView5s:
		// DUAL-CADENCE: the 5 s view is digest-checked like every member
		// but never held or re-validated by the Factory readers, so a
		// Factory archive's readability never depends on it; its own
		// readers re-extract and validate it (BrainView5sJSON).
		return false
	}

	return true
}

// retainNothing keeps only what verification itself needs.
func retainNothing(name string) bool {
	switch name {
	case EntryTruth, EntryTruthSeal, EntryOutcome, EntryMeta, EntryBrainView, EntryBrainView5s:
		return true
	}

	return false
}

// verifyArchiveBytes runs every content check on an archive's bytes: the
// whole-file digest against the expected one, structure and bounds under
// the contract, the manifest against every member's digest, and the truth
// seal, outcome, meta and BrainView. The writer runs it before COMPLETE;
// every reader runs it after the on-disk marker and sidecar checks.
func verifyArchiveBytes(id string, archive []byte, wantSHA string, c ArchiveContract, retain func(string) bool) (*verified, error) {
	if int64(len(archive)) > c.MaxArchiveBytes {
		return nil, corrupt("archive too large")
	}
	actual := sumHex(archive)
	if subtle.ConstantTimeCompare([]byte(actual), []byte(wantSHA)) != 1 {
		return nil, corrupt("archive SHA-256 does not match sidecar")
	}
	members, digests, err := scanArchive(archive, c, retain)
	if err != nil {
		return nil, err
	}
	v := &verified{entries: members, digests: digests, archiveSHA: actual, archiveSize: int64(len(archive))}
	if err := v.checkManifest(id); err != nil {
		return nil, err
	}
	if err := v.checkContent(id); err != nil {
		return nil, err
	}

	return v, nil
}

// verify runs every reader check and fails closed. It is shared by both
// readers; what each reader may return is decided by its own type.
func (s *LocalStore) verify(id string) (*verified, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	dir := s.episodeDir(id)
	if info, err := s.fs.Lstat(dir); err != nil {
		if fsseam.IsNotExist(err) {
			return nil, ErrNotFinalized
		}

		return nil, err
	} else if !info.IsDir() {
		return nil, corrupt("episode path is not a directory")
	}

	if guarded, err := s.exists(filepath.Join(dir, finalizingFile)); err != nil {
		return nil, err
	} else if guarded {
		return nil, ErrNotFinalized
	}

	markerBytes, err := s.fs.ReadFile(filepath.Join(dir, markerFile))
	if err != nil {
		if fsseam.IsNotExist(err) {
			return nil, ErrNotFinalized
		}

		return nil, corrupt("completion marker: %v", err)
	}
	var marker completionMarker
	if err := strictDecode(markerBytes, &marker); err != nil {
		return nil, corrupt("completion marker: %v", err)
	}
	if marker.SchemaVersion != markerSchema || marker.ArchiveSchema != ArchiveSchema {
		return nil, fmt.Errorf("%w: marker %q / archive %q", ErrUnsupportedSchema, marker.SchemaVersion, marker.ArchiveSchema)
	}
	if marker.EpisodeID != id {
		return nil, corrupt("completion marker names another episode")
	}

	sidecar, err := s.fs.ReadFile(filepath.Join(dir, sidecarFile))
	if err != nil {
		return nil, corrupt("sidecar: %v", err)
	}
	m := sidecarPattern.FindSubmatch(sidecar)
	if m == nil {
		return nil, corrupt("malformed sidecar")
	}
	sidecarSHA := string(m[1])

	archive, err := s.readArchiveFile(dir)
	if err != nil {
		return nil, err
	}
	if marker.ArchiveSHA256 != sidecarSHA || marker.ArchiveSize != int64(len(archive)) {
		return nil, corrupt("archive does not match completion marker")
	}

	return verifyArchiveBytes(id, archive, sidecarSHA, s.contract, retainForReaders)
}

// readArchiveFile reads the compressed archive, refusing a file larger than
// the contract before reading it.
func (s *LocalStore) readArchiveFile(dir string) ([]byte, error) {
	p := filepath.Join(dir, archiveFile)
	if info, err := s.fs.Lstat(p); err == nil && info.Mode().IsRegular() && info.Size() > s.contract.MaxArchiveBytes {
		return nil, corrupt("archive too large")
	}
	archive, err := s.fs.ReadFile(p)
	if err != nil {
		return nil, corrupt("archive: %v", err)
	}

	return archive, nil
}

func (v *verified) checkManifest(id string) error {
	mb, ok := v.entries[EntryManifest]
	if !ok {
		return corrupt("missing manifest")
	}
	v.manifestBytes = mb
	if err := strictDecode(mb, &v.manifest); err != nil {
		return corrupt("manifest: %v", err)
	}
	if v.manifest.SchemaVersion != ArchiveSchema {
		return fmt.Errorf("%w: %q", ErrUnsupportedSchema, v.manifest.SchemaVersion)
	}
	if v.manifest.EpisodeID != id {
		return corrupt("manifest names another episode")
	}
	// The manifest must be exactly its canonical encoding.
	if again, err := marshalJSON(v.manifest); err != nil || !bytes.Equal(again, mb) {
		return corrupt("manifest is not canonical")
	}

	listed := map[string]bool{}
	prev := ""
	for _, e := range v.manifest.Entries {
		spec, known := entryTable[e.Path]
		if !known {
			return corrupt("manifest lists unknown entry %q", e.Path)
		}
		if listed[e.Path] || e.Path <= prev {
			return corrupt("manifest entry %q duplicated or out of order", e.Path)
		}
		prev = e.Path
		listed[e.Path] = true
		if e.Class != spec.class {
			return corrupt("manifest classifies %q as %s", e.Path, e.Class)
		}
		digest, present := v.digests[e.Path]
		if !present {
			return corrupt("manifest entry %q has no member", e.Path)
		}
		if digest.size != e.Size || e.SHA256 != digest.sha256 {
			return corrupt("manifest entry %q does not match member", e.Path)
		}
	}
	for name := range v.digests {
		if name != EntryManifest && !listed[name] {
			return corrupt("member %q is not in the manifest", name)
		}
	}
	for name, spec := range entryTable {
		if spec.required && !listed[name] {
			return corrupt("missing mandatory entry %q", name)
		}
	}

	return nil
}

// checkContent verifies the truth against its evaluator seal (the archive SHA is a
// different, whole-file value checked earlier), and that the outcome, meta
// and BrainView are well formed and bound to this episode.
func (v *verified) checkContent(id string) error {
	seal, err := evaluator.ParseTruthSeal(string(v.entries[EntryTruthSeal]))
	if err != nil {
		return corrupt("truth seal: %v", err)
	}
	if v.manifest.TruthSeal != seal.String() {
		return corrupt("manifest truth seal differs from the sealed entry")
	}
	sealed, err := evaluator.VerifySealedTruth(v.entries[EntryTruth], seal)
	if err != nil {
		return corrupt("truth: %v", err)
	}
	if sealed.Truth().EpisodeID != id {
		return corrupt("truth belongs to another episode")
	}
	v.truth = sealed

	var outcome struct {
		SchemaVersion string `json:"schema_version"`
		TruthSeal     string `json:"truth_seal"`
		Validity      string `json:"validity"`
	}
	if err := decodeLoose(v.entries[EntryOutcome], &outcome); err != nil {
		return corrupt("outcome: %v", err)
	}
	if outcome.SchemaVersion != evaluator.OutcomeSchemaVersion {
		return fmt.Errorf("%w: outcome %q", ErrUnsupportedSchema, outcome.SchemaVersion)
	}
	if outcome.TruthSeal != seal.String() {
		return corrupt("outcome references a different truth seal")
	}

	var meta Meta
	if err := strictDecode(v.entries[EntryMeta], &meta); err != nil {
		return corrupt("meta: %v", err)
	}
	if meta.SchemaVersion != metaSchema {
		return fmt.Errorf("%w: meta %q", ErrUnsupportedSchema, meta.SchemaVersion)
	}
	if meta.EpisodeID != id || meta.State != string(episode.EpisodeArchived) {
		return corrupt("meta does not describe this archived episode")
	}

	if _, err := decodeBrainView(v.entries[EntryBrainView]); err != nil {
		return err
	}
	if err := v.checkBrainPlane5s(); err != nil {
		return err
	}

	return nil
}

// decodeLoose decodes a JSON object ignoring fields the store does not own
// (the outcome encoding belongs to the evaluator package).
func decodeLoose(data []byte, v any) error {
	return jsonUnmarshalOne(data, v)
}

func decodeBrainView(data []byte) (brainview.BrainView, error) {
	var bv brainview.BrainView
	if err := strictDecode(data, &bv); err != nil {
		return brainview.BrainView{}, corrupt("brainview: %v", err)
	}
	if bv.SchemaVersion != brainview.SchemaVersion {
		return brainview.BrainView{}, fmt.Errorf("%w: brainview %q", ErrUnsupportedSchema, bv.SchemaVersion)
	}
	again, err := brainview.Marshal(bv)
	if err != nil {
		return brainview.BrainView{}, corrupt("brainview: %v", err)
	}
	if !bytes.Equal(again, data) {
		return brainview.BrainView{}, corrupt("brainview is not canonical")
	}

	return bv, nil
}

// BrainArchive is the Brain-safe reader result. It holds the BrainView and
// nothing else: no truth, seal, outcome, meta, manifest or observation.
type BrainArchive struct {
	view  brainview.BrainView
	bytes []byte
}

// BrainView returns a copy of the archived view.
func (b *BrainArchive) BrainView() brainview.BrainView { return b.view }

// BrainViewJSON returns the canonical BrainView bytes.
func (b *BrainArchive) BrainViewJSON() []byte { return append([]byte(nil), b.bytes...) }

// OpenBrain opens a finalized archive for a Brain-facing stage. The whole
// archive is verified, but only the BrainView leaves this function.
func (s *LocalStore) OpenBrain(id string) (*BrainArchive, error) {
	v, err := s.verify(id)
	if err != nil {
		return nil, err
	}
	raw := v.entries[EntryBrainView]
	view, err := decodeBrainView(raw)
	if err != nil {
		return nil, err
	}

	return &BrainArchive{view: view, bytes: append([]byte(nil), raw...)}, nil
}

// EvaluatorArchive is the privileged reader result.
type EvaluatorArchive struct {
	v     *verified
	store *LocalStore
	id    string
}

// OpenEvaluator opens a finalized archive with evaluator privileges.
func (s *LocalStore) OpenEvaluator(id string) (*EvaluatorArchive, error) {
	v, err := s.verify(id)
	if err != nil {
		return nil, err
	}

	return &EvaluatorArchive{v: v, store: s, id: id}, nil
}

// Truth returns the evaluator's sealed truth, verified against its seal.
func (e *EvaluatorArchive) Truth() evaluator.SealedTruth { return e.v.truth }

// TruthSeal returns the evaluator truth seal.
func (e *EvaluatorArchive) TruthSeal() evaluator.TruthSeal { return e.v.truth.Seal() }

// OutcomeJSON returns the canonical EvaluatorOutcome bytes.
func (e *EvaluatorArchive) OutcomeJSON() []byte {
	return append([]byte(nil), e.v.entries[EntryOutcome]...)
}

// BrainViewJSON returns the archived BrainView bytes.
func (e *EvaluatorArchive) BrainViewJSON() []byte {
	return append([]byte(nil), e.v.entries[EntryBrainView]...)
}

// Meta returns the episode lifecycle summary.
func (e *EvaluatorArchive) Meta() Meta {
	var m Meta
	_ = strictDecode(e.v.entries[EntryMeta], &m)

	return m
}

// Manifest returns the verified manifest.
func (e *EvaluatorArchive) Manifest() Manifest {
	m := e.v.manifest
	m.Entries = append([]ManifestEntry(nil), m.Entries...)

	return m
}

// ArchiveSHA256 is the whole-file digest checked against the sidecar. It is
// not the truth seal.
func (e *EvaluatorArchive) ArchiveSHA256() string { return e.v.archiveSHA }

// Observation returns one raw plane capture, if archived. Raw planes are
// not held in memory after verification: the plane is re-read from the
// archive, which must still be the verified file, and its bytes must match
// the verified manifest digest. Anything else returns no plane.
func (e *EvaluatorArchive) Observation(plane Plane) ([]byte, bool) {
	name, ok := planeEntries[plane]
	if !ok {
		return nil, false
	}
	digest, ok := e.v.digests[name]
	if !ok || e.store == nil {
		return nil, false
	}
	archive, err := e.store.readArchiveFile(e.store.episodeDir(e.id))
	if err != nil || sumHex(archive) != e.v.archiveSHA {
		return nil, false
	}
	kept, _, err := scanArchive(archive, e.store.contract, func(n string) bool { return n == name })
	if err != nil {
		return nil, false
	}
	b := kept[name]
	if int64(len(b)) != digest.size || sumHex(b) != digest.sha256 {
		return nil, false
	}

	return b, true
}

// Plane names a raw observation plane.
type Plane string

const (
	PlaneLogs       Plane = "logs"
	PlaneMetrics    Plane = "metrics"
	PlaneTraces     Plane = "traces"
	PlaneKubernetes Plane = "kubernetes"
	// PlaneBrainMetrics5s is the raw BRAIN_5S metric record (DUAL-CADENCE).
	PlaneBrainMetrics5s Plane = "brain-metrics-5s"
)

var planeEntries = map[Plane]string{
	PlaneLogs:       EntryObsLogs,
	PlaneMetrics:    EntryObsMetrics,
	PlaneTraces:     EntryObsTraces,
	PlaneKubernetes: EntryObsKubernet,

	PlaneBrainMetrics5s: EntryObsBrainMetrics5s,
}

var pathLocks sync.Map

func lockFor(path string) *sync.Mutex {
	m, _ := pathLocks.LoadOrStore(path, &sync.Mutex{})

	return m.(*sync.Mutex)
}
