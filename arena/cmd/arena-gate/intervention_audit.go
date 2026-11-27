package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/psekashyap/odys/arena/internal/remediation"
)

// The intervention audit of the ODYS recovery handoff (remediation/audit.go):
//
//	ARENA_FACTORY_INTERVENTION_AUDIT_DIR  required with ARENA_BRAIN_HANDOFF_DIR: a
//	    clean absolute directory owned by this user, not group or world
//	    writable, and apart from (neither equal to, inside, nor holding) the
//	    handoff directory and the live lane directory, which ODYS reads.
//
// Per episode it holds <dir>/<episode-id>/PRE-INTERVENTION.json (written,
// fsynced and made read-only before the action runs) and
// INTERVENTION-OUTCOME.json (after it), each written once. One episode makes at
// most one handoff action (remediation.MaxHandoffActions), so one pair.
const (
	EnvInterventionAudit = "ARENA_FACTORY_INTERVENTION_AUDIT_DIR"
	preInterventionFile  = "PRE-INTERVENTION.json"
	interventionOutcome  = "INTERVENTION-OUTCOME.json"
)

func interventionAudit(getenv func(string) string, episodeID, handoffRoot, liveRoot string) (remediation.InterventionAudit, error) {
	root := getenv(EnvInterventionAudit)
	if handoffRoot == "" {
		if root != "" {
			return nil, fmt.Errorf("%s is set without %s", EnvInterventionAudit, EnvBrainHandoffDir)
		}

		return nil, nil
	}
	if root == "" {
		return nil, fmt.Errorf("%s needs %s: the pre-intervention evidence must be persisted before any action", EnvBrainHandoffDir, EnvInterventionAudit)
	}
	if err := ownedDir(EnvInterventionAudit, root); err != nil {
		return nil, err
	}
	// Compared as the filesystem resolves them: a symlink anywhere on either
	// path cannot place the audit inside (or around) a directory ODYS reads.
	// A path that cannot be resolved refuses (fail closed).
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("%s=%q cannot be resolved: %w", EnvInterventionAudit, root, err)
	}
	for env, other := range map[string]string{EnvBrainHandoffDir: handoffRoot, EnvBrainLiveDir: liveRoot} {
		if other == "" {
			continue
		}
		ro, err := filepath.EvalSymlinks(other)
		if err != nil {
			return nil, fmt.Errorf("%s=%q cannot be resolved to check it against %s: %w", env, other, EnvInterventionAudit, err)
		}
		if nested(real, ro) || nested(ro, real) {
			return nil, fmt.Errorf("%s=%q (%s) overlaps %s=%q (%s), which ODYS reads", EnvInterventionAudit, root, real, env, other, ro)
		}
	}
	root = real
	if filepath.Base(episodeID) != episodeID || episodeID == "" || episodeID == "." || episodeID == ".." {
		return nil, fmt.Errorf("episode id %q is not a path element", episodeID)
	}
	dir := filepath.Join(root, episodeID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		// one directory per episode, never shared or reused
		return nil, fmt.Errorf("intervention audit directory for %s: %w", episodeID, err)
	}

	return auditDir{dir: dir}, nil
}

// nested reports whether path is base or below it (both clean absolute).
func nested(path, base string) bool {
	return path == base || strings.HasPrefix(path, strings.TrimRight(base, string(os.PathSeparator))+string(os.PathSeparator))
}

type auditDir struct{ dir string }

func (a auditDir) Before(p remediation.PreIntervention) (string, error) {
	return a.writeDurable(preInterventionFile, p)
}

func (a auditDir) After(o remediation.InterventionOutcome) error {
	_, err := a.writeDurable(interventionOutcome, o)

	return err
}

// writeDurable writes one record once: O_EXCL, fsync of the file, 0444, then
// fsync of the directory, so the record survives a crash right after it.
func (a auditDir) writeDurable(name string, v any) (string, error) {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return "", err
	}
	b = append(b, '\n')
	p := filepath.Join(a.dir, name)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(p, 0o444)
	}
	if werr == nil {
		werr = syncDir(a.dir)
	}
	if werr != nil {
		return "", errors.Join(fmt.Errorf("intervention audit %s", name), werr)
	}
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:]), nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	serr := d.Sync()
	if cerr := d.Close(); serr == nil {
		serr = cerr
	}

	return serr
}
