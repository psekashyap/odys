package odysrec

import (
	"errors"
	"flag"
	"fmt"
	"strings"
)

// Flags are the server flags that configure an ODYS record source. Both
// servers take them; neither accepts them in release mode (the records are
// not part of a verified deployment release).
type Flags struct {
	Records    string
	Indexes    indexList
	Governance string
}

type indexList []string

func (m *indexList) String() string     { return strings.Join(*m, ",") }
func (m *indexList) Set(v string) error { *m = append(*m, v); return nil }

// Register adds --odys-records and --replay-index to fs.
func (f *Flags) Register(fs *flag.FlagSet) {
	fs.StringVar(&f.Records, "odys-records", "", "directory of ODYS contract records (odys.model.features.v1, odys.model.score.v1, odys.decision.v2, odys.investigation.trace.v1); each is schema-, rule- and seal-verified before it is served")
	fs.Var(&f.Indexes, "replay-index", "replay index naming sealed Factory BrainViews served as REPLAY (BRAIN-INDEX.json of the evidence pack, or the P6 fixture PROVENANCE.json); repeatable")
	fs.StringVar(&f.Governance, "governance", "", "directory of odys.governance.verdict.v1 files; each is stamp-verified and served only when bound to a verified decision from --odys-records")
}

// Configured reports whether any ODYS source flag was given.
func (f *Flags) Configured() bool { return f.Records != "" || len(f.Indexes) > 0 || f.Governance != "" }

// ErrReleaseMode refuses ODYS record flags in release mode.
var ErrReleaseMode = errors.New("--odys-records, --replay-index and --governance are not part of a verified deployment release: refused in release mode")

// Load loads the configured source; release refuses it.
func (f *Flags) Load(release, allowSynthetic bool) (*Set, error) {
	if release {
		return nil, ErrReleaseMode
	}

	if f.Governance != "" && f.Records == "" {
		return nil, errors.New("--governance needs --odys-records: a verdict is served only beside the verified decision it governs")
	}

	return Load(Options{RecordsDir: f.Records, ReplayIndexes: f.Indexes, AllowSynthetic: allowSynthetic, GovernanceDir: f.Governance})
}

// RefusalLog lists every refusal with its path, for the server log only
// (paths are never served).
func (s *Set) RefusalLog() []string {
	out := make([]string, 0, len(s.refusals)+len(s.govRefusals))
	for _, r := range append(append([]refusal(nil), s.refusals...), s.govRefusals...) {
		out = append(out, fmt.Sprintf("refused %s: %s %s", r.path, r.ref.Code, strings.Join(r.ref.Problems, "; ")))
	}

	return out
}

// Summary is a one-line description of a loaded set for the server log.
func (s *Set) Summary() string {
	return fmt.Sprintf("%d verified ODYS records, %d verified BrainViews, %d sequences, %d governance verdicts, %d refused (set %s)", len(s.records),
		len(s.viewList), len(s.sequences), len(s.gov), len(s.refusals)+len(s.govRefusals), s.setSHA[:16])
}
