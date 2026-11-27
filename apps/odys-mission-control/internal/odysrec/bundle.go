package odysrec

import (
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// Partition layout of the ODYS members of a FACTORY_V2_EPISODE Brain
// partition (Phase H), relative to the partition root.
const (
	BundleODYSDir       = "odys"
	BundleRecordsDir    = "odys/records"
	BundleGovernanceDir = "odys/governance"
	BundleIndexFile     = "odys/BRAIN-INDEX.json"
)

// LoadBundle loads the ODYS records a FACTORY_V2_EPISODE export bound into
// the Brain partition at brainDir (the partition directory). The records
// are part of the verified release: the partition was opened and every
// file checked against its seal before this runs (sealed returns the
// sealed sha256 of a partition-relative path, "" when not sealed). Then:
//
//   - exactly the members the manifest lists are read (index, view,
//     records, governance verdicts), each with the same checks as
//     --odys-records, and every one must verify: a refusal is an integrity
//     failure here, not a served refusal;
//   - every byte odysrec used must be the sealed byte: each record and
//     verdict file's sha256, the index's and the view's must equal the
//     partition seal, and the view's excerpts must re-verify;
//   - a SYNTHETIC bundle index needs allowSynthetic and is never REPLAY.
//
// The --odys-records, --replay-index and --governance flags stay refused in
// release mode; this is the only way ODYS records reach a released server.
func LoadBundle(brainDir string, m bundle.BrainODYS, sealed func(rel string) string, allowSynthetic bool) (*Set, error) {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: odys members: %s", bundle.ErrInvalid, fmt.Sprintf(format, args...))
	}
	if m.Index != BundleIndexFile || path.Dir(m.View) != BundleODYSDir || !strings.HasSuffix(m.View, ".brainview.json") && !strings.HasSuffix(m.View, ".brainview-5s.json") {
		return nil, bad("index or view path")
	}
	want := map[string]map[string]bool{"records": {}, "governance": {}}
	for kind, list := range map[string][]string{"records": m.Records, "governance": m.Governance} {
		prefix := map[string]string{"records": BundleRecordsDir, "governance": BundleGovernanceDir}[kind] + "/"
		for _, rel := range list {
			if !strings.HasPrefix(rel, prefix) || path.Clean(rel) != rel || sealed(rel) == "" {
				return nil, bad("%s member %q is not a sealed path under %s", kind, rel, prefix)
			}
			want[kind][strings.TrimPrefix(rel, prefix)] = true
		}
	}
	views := []string{m.View}
	if m.View5s != "" {
		if m.View5s != BundleODYSDir+"/"+strings.TrimSuffix(path.Base(m.View), ".brainview.json")+".brainview-5s.json" {
			return nil, bad("view_5s path")
		}
		views = append(views, m.View5s)
	}
	for _, rel := range append([]string{m.Index}, views...) {
		if sealed(rel) == "" {
			return nil, bad("%s is not sealed", rel)
		}
	}
	o := Options{ReplayIndexes: []string{filepath.Join(brainDir, filepath.FromSlash(m.Index))}, AllowSynthetic: allowSynthetic,
		Include: func(kind, rel string) bool { return want[kind][rel] }}
	if len(m.Records) > 0 {
		o.RecordsDir = filepath.Join(brainDir, filepath.FromSlash(BundleRecordsDir))
	}
	if len(m.Governance) > 0 {
		o.GovernanceDir = filepath.Join(brainDir, filepath.FromSlash(BundleGovernanceDir))
	}
	s, err := Load(o)
	if err != nil {
		return nil, err
	}
	if n := len(s.refusals) + len(s.govRefusals); n > 0 {
		return nil, bad("%d bound record(s) refused: %s", n, strings.Join(s.RefusalLog(), "; "))
	}
	if s.integrityFailed {
		return nil, bad("the BrainView no longer hashes to its sealed digest")
	}
	if len(s.viewList) != len(views) {
		return nil, bad("the index must name exactly the sealed view(s)")
	}
	bySHA := map[string]providers.BrainViewRef{}
	for _, v := range s.viewList {
		bySHA[v.SHA256] = v
	}
	for _, rel := range views {
		v, ok := bySHA[sealed(rel)]
		if !ok || path.Dir(rel) != BundleODYSDir || !BundleViewName(v.EpisodeID, path.Base(rel)) {
			return nil, bad("the index must name exactly the sealed view(s)")
		}
		// a BRAIN_5S member name is a promise of the 5 s shape: it must have
		// verified under the release-candidate rules, and a 15 s name under 72427b7
		if is5s := strings.HasSuffix(rel, ".brainview-5s.json"); is5s != (v.Shape == brainplane.ShapeRC5S.String()) {
			return nil, bad("the view member name does not match the verified view shape %s", v.Shape)
		}
		if v.Index.SHA256 != sealed(m.Index) {
			return nil, bad("the index read is not the sealed index")
		}
	}
	got := 0
	for _, r := range s.records {
		if sealed(BundleRecordsDir+"/"+r.file) != r.fileSHA {
			return nil, bad("record %s is not the sealed file", r.file)
		}
		got++
	}
	if got != len(m.Records) {
		return nil, bad("%d records listed, %d verified", len(m.Records), got)
	}
	for p, sha := range s.govFiles {
		if sealed(BundleGovernanceDir+"/"+p) != sha {
			return nil, bad("verdict %s is not the sealed file", p)
		}
	}
	if len(s.govFiles) != len(m.Governance) || len(s.gov) == 0 && len(m.Governance) > 0 {
		return nil, bad("%d verdicts listed, %d read", len(m.Governance), len(s.govFiles))
	}

	return s, nil
}

// Attach loads the ODYS records a FACTORY_V2_EPISODE bundle binds into
// the Brain partition of store (LoadBundle) and attaches them as its ODYS
// provider. A store of any other bundle has none (nil, nil).
func Attach(store *brainplane.Store, bundleDir string, allowSynthetic bool) (*Set, error) {
	m := store.Manifest()
	if m.ODYS == nil {
		return nil, nil
	}
	set, err := LoadBundle(filepath.Join(bundleDir, bundle.PartitionBrain), *m.ODYS, store.Sealed, allowSynthetic && store.Synthetic)
	if err != nil {
		return nil, err
	}
	reg := providers.Default()
	reg.ODYS = set
	store.SetProviders(reg)

	return set, nil
}

// Refused is the number of refused records and verdicts.
func (s *Set) Refused() int { return len(s.refusals) + len(s.govRefusals) }

// IntegrityFailed reports a view that no longer hashed to its index digest
// while excerpts were resolved.
func (s *Set) IntegrityFailed() bool { return s.integrityFailed }

// FileRef is one verified file of a set.
type FileRef struct {
	Kind     string // records, governance
	Path     string // relative to its directory
	SHA256   string
	Contract string
	State    string
}

// Files lists the verified record and governance files of the set, sorted.
func (s *Set) Files() []FileRef {
	var out []FileRef
	for _, r := range s.records {
		out = append(out, FileRef{Kind: "records", Path: r.file, SHA256: r.fileSHA, Contract: r.contract, State: r.state})
	}
	for p, sha := range s.govFiles {
		out = append(out, FileRef{Kind: "governance", Path: p, SHA256: sha, Contract: GovernanceSchema})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind+out[i].Path < out[j].Kind+out[j].Path })

	return out
}

// IndexSHA256 is the sha256 of the (first) replay index read ("" without).
func (s *Set) IndexSHA256() string {
	if len(s.viewList) == 0 {
		return ""
	}

	return s.viewList[0].Index.SHA256
}

// Views lists the verified views.
func (s *Set) Views() []string {
	out := make([]string, 0, len(s.viewList))
	for _, v := range s.viewList {
		out = append(out, v.SHA256)
	}

	return out
}
