// Package remediationaudit reads the ODYS executor's intervention audit
// (factory/connector/executor.py InterventionAudit) and attributes a change of
// a fault target to one ODYS remediation (INTERFACES section 4,
// REPLACED_BY_REMEDIATION).
//
// The layout is the executor's, unchanged: <dir>/<decision dir>/
// PRE-INTERVENTION.json (odys.pre-intervention.v1, written before the
// action) and INTERVENTION-OUTCOME.json (odys.intervention-outcome.v1, after
// it). The harness only reads it: it is evidence, never a harness state, and
// an absent, relative or unreadable directory attributes nothing (the
// harness then behaves exactly as without it). A malformed record is
// skipped, never fatal.
package remediationaudit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// The executor's record names and schemas.
const (
	PreFile       = "PRE-INTERVENTION.json"
	OutcomeFile   = "INTERVENTION-OUTCOME.json"
	PreSchema     = "odys.pre-intervention.v1"
	OutcomeSchema = "odys.intervention-outcome.v1"
	// WorldPostgres is the generic dependency name of a world's one
	// PostgreSQL (connector/engine.py WORLD_POSTGRES).
	WorldPostgres = "postgres"
	// maxRecordBytes bounds one record read.
	maxRecordBytes = 1 << 20
)

// attributingOps are the ops that can replace or clear a fault target.
var attributingOps = map[string]bool{"rollout_restart": true, "rollout_undo": true, "scale": true, "pg_terminate": true}

// notRun are the outcomes of an action that never ran.
var notRun = map[string]bool{"REFUSED": true, "NO_ACTION": true}

// Target is what an ODYS remediation of a fault target acts on: the episode
// namespace and the target's workload. For a PostgreSQL target, Workload is
// the world's PostgreSQL datastore and Postgres is set, so pg_terminate on
// the world PostgreSQL designates it too.
type Target struct {
	Namespace string
	Workload  string
	Postgres  bool
}

// Audit is the executor's intervention audit directory (absolute).
type Audit struct{ Dir string }

type preRecord struct {
	Schema     string `json:"schema"`
	DecisionID string `json:"decision_id"`
	RecordedAt string `json:"recorded_at"`
	Op         struct {
		Op         string `json:"op"`
		Namespace  string `json:"namespace"`
		Name       string `json:"name"`
		Dependency string `json:"dependency"`
	} `json:"op"`
}

type outcomeRecord struct {
	Schema                string `json:"schema"`
	Outcome               string `json:"outcome"`
	PreInterventionSHA256 string `json:"pre_intervention_sha256"`
}

// Attribute is the REPLACED_BY_REMEDIATION rule for a target change found at
// instant at: the latest pre-intervention record whose op is in the episode
// namespace, is one of rollout_restart, rollout_undo, scale, pg_terminate,
// designates the target's workload by name (or dependency) -- or the world
// PostgreSQL for pg_terminate on a PostgreSQL target --, was recorded at or
// before at, and has no outcome or an outcome other than REFUSED and
// NO_ACTION (an outcome not bound to that record's sha256 is not its outcome).
func (a Audit) Attribute(t Target, at time.Time) (controlstate.Remediation, bool) {
	if a.Dir == "" || !filepath.IsAbs(a.Dir) || t.Namespace == "" || t.Workload == "" {
		return controlstate.Remediation{}, false
	}
	entries, err := os.ReadDir(a.Dir)
	if err != nil {
		return controlstate.Remediation{}, false
	}
	var (
		best  controlstate.Remediation
		found bool
	)
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		m, ok := a.match(filepath.Join(a.Dir, e.Name()), t, at)
		if !ok {
			continue
		}
		if !found || m.At.After(best.At) || m.At.Equal(best.At) && m.DecisionID > best.DecisionID {
			best, found = m, true
		}
	}

	return best, found
}

func (a Audit) match(dir string, t Target, at time.Time) (controlstate.Remediation, bool) {
	raw, ok := readRecord(filepath.Join(dir, PreFile))
	if !ok {
		return controlstate.Remediation{}, false
	}
	var pre preRecord
	if json.Unmarshal(raw, &pre) != nil || pre.Schema != PreSchema {
		return controlstate.Remediation{}, false
	}
	recordedAt, err := time.Parse(time.RFC3339, pre.RecordedAt)
	if err != nil || recordedAt.After(at) {
		return controlstate.Remediation{}, false
	}
	op := pre.Op
	if op.Namespace != t.Namespace || !attributingOps[op.Op] || !designates(op.Op, op.Name, op.Dependency, t) {
		return controlstate.Remediation{}, false
	}
	sum := sha256.Sum256(raw)
	m := controlstate.Remediation{DecisionID: pre.DecisionID, PreInterventionSHA256: hex.EncodeToString(sum[:]), At: recordedAt.UTC()}
	if m.Validate() != nil {
		return controlstate.Remediation{}, false
	}
	if out, ok := readRecord(filepath.Join(dir, OutcomeFile)); ok {
		var o outcomeRecord
		if json.Unmarshal(out, &o) == nil && o.Schema == OutcomeSchema && o.PreInterventionSHA256 == m.PreInterventionSHA256 && notRun[o.Outcome] {
			return controlstate.Remediation{}, false
		}
	}

	return m, true
}

// designates reports whether an op names the target.
func designates(op, name, dependency string, t Target) bool {
	if op == "pg_terminate" {
		return t.Postgres && (dependency == WorldPostgres || dependency == t.Workload)
	}
	if name == "" {
		name = dependency
	}

	return name == t.Workload
}

// readRecord reads one regular, non-symlink record file of bounded size.
func readRecord(path string) ([]byte, bool) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxRecordBytes {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil || len(raw) > maxRecordBytes {
		return nil, false
	}

	return raw, true
}
