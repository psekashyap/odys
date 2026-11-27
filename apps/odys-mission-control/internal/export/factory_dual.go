package export

import (
	"bytes"
	"encoding/json"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/factoryeval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
)

// Dual-cadence evidence packs (SI3 decision 3). An evidence pack index entry
// names the episode's 15 s view and, in apps/odys-demo/evidence_pack.py's
// dual-cadence shape, a nested brainview_5s block for the BRAIN_5S view
// (status EXPORTED, file <ep>.brainview-5s.json). A 5 s-only pack (the
// diagnostic replay shape) names the BRAIN_5S view in the entry itself. In
// every shape the view's cadence is decided by which verified BRAIN archive
// member its bytes equal, never by a name or a claim; a stated cadence or
// profile must agree.

// packView is one pack view the bundle exports.
type packView struct {
	file       string // the pack's file name under brain/
	sha        string
	size       int64
	is5s       bool
	member     string // the archive member it equals
	bundleName string // its name in the bundle: <ep>.brainview.json or <ep>.brainview-5s.json
	nested     bool   // named by the nested brainview_5s block
}

// packEntry is the verified index entry of one episode.
type packEntry struct {
	raw   json.RawMessage
	kind  string
	views []packView
	// nested5s is the nested block's status when it names no exported view
	// (REFUSED or NOT_NAMED_BY_RECORD), "" otherwise; nested5sReason is the
	// chain's recorded reason (evaluator side only: it may quote what the
	// chain's precheck found)
	nested5s       string
	nested5sReason string
}

// Statuses of the pack's nested brainview_5s block
// (apps/odys-demo/evidence_pack.py build): EXPORTED names a view that passed
// the pack's BRAIN_5S leakage precheck; REFUSED (a record problem, a failed
// export or a failed precheck) and NOT_NAMED_BY_RECORD name none. The keys
// each status may carry are closed: any other status or key refuses the
// export (EPack5sBlock).
var pack5sKeys = map[string]map[string]bool{
	"EXPORTED": set("cadence", "profile", "status", "file", "brainview_5s_sha256", "bytes", "window", "leakage_precheck",
		"leakage_problems", "leakage_tolerated", "leakage_scan_stats", "record_status"),
	"REFUSED":             set("cadence", "profile", "status", "reason", "record_status", "brainview_5s_sha256_named"),
	"NOT_NAMED_BY_RECORD": set("status", "record_status"),
}

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}

	return m
}

// EPack5sBlock refuses a pack whose nested brainview_5s block has a status or
// key shape the chain does not write.
const EPack5sBlock = "E_PACK_5S_BLOCK_REFUSED"

func (e packEntry) shas() []string {
	out := make([]string, 0, len(e.views))
	for _, v := range e.views {
		out = append(out, v.sha)
	}

	return out
}

// without5s is e with its 5 s view withheld from the Brain partition under
// status (R-1): the view is dropped and the bundle index entry carries no
// brainview_5s block (bundleIndexEntry). It reports false when no view would
// remain (a 5 s-only pack).
func (e packEntry) without5s(status string) (packEntry, bool) {
	out := e
	out.views = nil
	for _, v := range e.views {
		if !v.is5s {
			out.views = append(out.views, v)
		}
	}
	out.nested5s, out.nested5sReason = status, ""

	return out, len(out.views) > 0
}

func (e packEntry) has5s() bool {
	for _, v := range e.views {
		if v.is5s {
			return true
		}
	}

	return false
}

// packEntryOf returns ep's verified entry of the evidence pack index raw,
// against the archive v.
func packEntryOf(raw []byte, ep string, v *archive.Verified) (packEntry, error) {
	var ix struct {
		Schema    string            `json:"schema"`
		DataState string            `json:"data_state"`
		PackKind  string            `json:"pack_kind"`
		Episodes  []json.RawMessage `json:"episodes"`
	}
	// MEDIUM-2: read case-exactly (no duplicate or case-folded keys at any depth)
	if err := factoryeval.Exact(raw, &ix); err != nil {
		return packEntry{}, fail(ERecordRefused, "pack:brain/BRAIN-INDEX.json: %v", err)
	}
	if err := json.Unmarshal(raw, &ix); err != nil || ix.Schema != odysrec.IndexEvidencePack || ix.DataState != providers.DataReplay {
		return packEntry{}, fail(ERecordRefused, "pack:brain/BRAIN-INDEX.json is not a REPLAY %s", odysrec.IndexEvidencePack)
	}
	type nested struct {
		Status          string   `json:"status"`
		File            string   `json:"file"`
		SHA256          string   `json:"brainview_5s_sha256"`
		Cadence         string   `json:"cadence"`
		Profile         string   `json:"profile"`
		LeakagePrecheck string   `json:"leakage_precheck"`
		LeakageProblems []string `json:"leakage_problems"`
		Reason          string   `json:"reason"`
		RecordStatus    string   `json:"record_status"`
	}
	var out packEntry
	found := false
	for _, e := range ix.Episodes {
		var x struct {
			SHA256          string   `json:"brainview_sha256"`
			EpisodeID       string   `json:"episode_id"`
			File            string   `json:"file"`
			LeakagePrecheck string   `json:"leakage_precheck"`
			LeakageProblems []string `json:"leakage_problems"`
			Cadence         string   `json:"cadence"`
			Profile         string   `json:"profile"`
			BrainView5s     *nested  `json:"brainview_5s"`
		}
		if err := factoryeval.Exact(e, &x); err != nil {
			return packEntry{}, fail(ERecordRefused, "pack:brain/BRAIN-INDEX.json entry: %v", err)
		}
		if json.Unmarshal(e, &x) != nil || x.EpisodeID != ep {
			continue
		}
		if found {
			return packEntry{}, fail(EIdentityMismatch, "the evidence pack index names %s twice", ep)
		}
		found = true
		bad := func(why string) error {
			return fail(EIdentityMismatch, "the evidence pack index entry of %s: %s", ep, why)
		}
		if x.LeakagePrecheck != "PASS" || len(x.LeakageProblems) > 0 {
			return packEntry{}, bad("no PASS leakage precheck")
		}
		var flat packView
		switch {
		case x.SHA256 == v.BrainViewSHA256:
			if x.File != ep+".brainview.json" || x.Cadence != "" && x.Cadence != "15s" || x.Profile != "" && x.Profile != brainplane.ProfileFactory72427B7 {
				return packEntry{}, bad("the 15 s view's file, cadence or profile")
			}
			flat = packView{file: x.File, sha: x.SHA256, size: v.BrainViewSize, member: arenafmt.EntryBrainView, bundleName: ep + ".brainview.json"}
		case v.HasBrainView5s && x.SHA256 == v.BrainView5sSHA256:
			if x.File != ep+".brainview.json" && x.File != ep+".brainview-5s.json" || x.Cadence != "" && x.Cadence != "5s" ||
				x.Profile != "" && x.Profile != brainplane.ProfileBrain5S || x.BrainView5s != nil {
				return packEntry{}, bad("the 5 s view's file, cadence, profile or a second 5 s block")
			}
			flat = packView{file: x.File, sha: x.SHA256, size: v.BrainView5sSize, is5s: true, member: arenafmt.EntryBrainView5s, bundleName: ep + ".brainview-5s.json"}
		default:
			return packEntry{}, bad("it names none of the archive's BRAIN views")
		}
		out.views = append(out.views, flat)
		if n := x.BrainView5s; n != nil {
			var keys map[string]json.RawMessage
			var probe struct {
				Entry struct {
					B json.RawMessage `json:"brainview_5s"`
				}
			}
			_ = json.Unmarshal(e, &probe.Entry)
			if json.Unmarshal(probe.Entry.B, &keys) != nil {
				return packEntry{}, fail(EPack5sBlock, "the evidence pack's brainview_5s block of %s is not an object", ep)
			}
			allowed, known := pack5sKeys[n.Status]
			if !known {
				return packEntry{}, fail(EPack5sBlock, "the evidence pack's brainview_5s block of %s has status %q, which the chain does not write", ep, n.Status)
			}
			for k := range keys {
				if !allowed[k] {
					return packEntry{}, fail(EPack5sBlock, "the evidence pack's %s brainview_5s block of %s carries key %q", n.Status, ep, k)
				}
			}
			if n.Status != "EXPORTED" {
				// the chain names no 5 s view: whatever the record says, the 5 s
				// view is withheld from the Brain partition (RunFactoryEpisode)
				if n.File != "" || n.SHA256 != "" {
					return packEntry{}, bad("a 5 s block that is not EXPORTED names a view")
				}
				out.nested5s, out.nested5sReason = n.Status, n.Reason
			} else {
				if !v.HasBrainView5s || n.SHA256 != v.BrainView5sSHA256 || n.File != ep+".brainview-5s.json" || n.Cadence != "5s" ||
					n.Profile != brainplane.ProfileBrain5S || n.LeakagePrecheck != "PASS" || len(n.LeakageProblems) > 0 ||
					n.RecordStatus != "" && n.RecordStatus != "ARCHIVED" {
					return packEntry{}, bad("the 5 s block does not name the archive's BRAIN_5S view (file, cadence, profile, PASS precheck)")
				}
				out.views = append(out.views, packView{file: n.File, sha: n.SHA256, size: v.BrainView5sSize, is5s: true,
					member: arenafmt.EntryBrainView5s, bundleName: n.File, nested: true})
			}
		}
		var c bytes.Buffer
		if err := json.Compact(&c, e); err != nil {
			return packEntry{}, fail(ERecordRefused, "index entry: %v", err)
		}
		out.raw = c.Bytes()
	}
	if !found {
		return packEntry{}, fail(EMissingRecord, "the evidence pack index has no entry for %s", ep)
	}
	out.kind = ix.PackKind

	return out, nil
}

// bundleIndexEntry is the pack entry as the bundle index carries it: every
// file is the bundle's own member name, a 5 s view named by the entry itself
// states its cadence and profile, and every other field is the pack's,
// verbatim.
func bundleIndexEntry(e packEntry) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(e.raw, &m); err != nil {
		return nil, fail(ERecordRefused, "index entry: %v", err)
	}
	// a nested block that names no exported view (REFUSED and its reason,
	// NOT_NAMED_BY_RECORD) is the chain's verdict on a withheld view: it is
	// recorded on the evaluator side only, never in the Brain partition
	if e.nested5s != "" {
		delete(m, "brainview_5s")
	}
	str := func(v string) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	for _, v := range e.views {
		if v.nested {
			var n map[string]json.RawMessage
			if err := json.Unmarshal(m["brainview_5s"], &n); err != nil {
				return nil, fail(ERecordRefused, "index entry: %v", err)
			}
			n["file"] = str(v.bundleName)
			b, err := json.Marshal(n)
			if err != nil {
				return nil, err
			}
			m["brainview_5s"] = b
			continue
		}
		m["file"] = str(v.bundleName)
		if v.is5s {
			m["cadence"], m["profile"] = str("5s"), str(brainplane.ProfileBrain5S)
		}
	}
	b, err := encode(m)
	if err != nil {
		return nil, err
	}
	var c bytes.Buffer
	if err := json.Compact(&c, b); err != nil {
		return nil, fail(ERecordRefused, "index entry: %v", err)
	}

	return c.Bytes(), nil
}
