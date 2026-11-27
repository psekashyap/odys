package productionrun

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// SealEpoch derives epoch e's schedule from exactly its inputs -- the
// sealed authority, the runtime, the sealed Gate-A parameters, the epoch
// index and the prior epoch's sealed schedule (read back from its file and
// checked against the digest the ledger pinned) -- and writes it
// write-once, read-only. It reads no ledger outcome, manifest, sidecar or
// experiment truth: the function has no parameter through which one could
// reach it. An existing schedule file (a crash between write and ledger
// record) must be the identical bytes.
func SealEpoch(l production.Layout, s production.Sealed, rt production.Runtime, params *production.SealedParametersFile, epoch int64,
	priorSHA256 string, judge production.Judge) (production.Schedule, string, error) {
	in := production.DeriveInput{Sealed: s, Runtime: rt, Params: params, Epoch: epoch, Judge: judge}
	if epoch > 1 {
		raw, err := os.ReadFile(l.SchedulePath(epoch - 1))
		if err != nil {
			return production.Schedule{}, "", err
		}
		prior, err := production.DecodeSchedule(raw, priorSHA256)
		if err != nil {
			return production.Schedule{}, "", err
		}
		in.Prior, in.PriorSHA256 = &prior, priorSHA256
	}
	sched, err := production.Derive(in)
	if err != nil {
		return production.Schedule{}, "", err
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		return production.Schedule{}, "", err
	}
	path := l.SchedulePath(epoch)
	if err := writeOnce(path, raw); err != nil {
		return production.Schedule{}, "", err
	}

	return sched, sha, nil
}

// ReadSchedule reads a sealed schedule back and checks its pinned digest.
func ReadSchedule(l production.Layout, epoch int64, sha string) (production.Schedule, error) {
	raw, err := os.ReadFile(l.SchedulePath(epoch))
	if err != nil {
		return production.Schedule{}, err
	}

	return production.DecodeSchedule(raw, sha)
}

// SealPilotEpoch derives the D9 pilot epoch schedule (production.DerivePilot)
// from exactly the sealed pilot authority, the runtime and the epoch index,
// and writes it write-once. Like SealEpoch it reads no outcome.
func SealPilotEpoch(l production.Layout, p production.PilotSealed, rt production.Runtime, epoch int64, judge production.Judge) (production.Schedule, string, error) {
	sched, err := production.DerivePilot(production.PilotDeriveInput{Sealed: p, Runtime: rt, Epoch: epoch, Judge: judge})
	if err != nil {
		return production.Schedule{}, "", err
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		return production.Schedule{}, "", err
	}
	if err := writeOnce(l.SchedulePath(epoch), raw); err != nil {
		return production.Schedule{}, "", err
	}

	return sched, sha, nil
}

// readSchedule reads seq's sealed epoch schedule (D7 or D9 pilot).
func (c *Controller) readSchedule(epoch int64, sha string) (production.Schedule, error) {
	if !c.d9() {
		return ReadSchedule(c.layout(), epoch, sha)
	}
	raw, err := os.ReadFile(c.layout().SchedulePath(epoch))
	if err != nil {
		return production.Schedule{}, err
	}

	return production.DecodePilotSchedule(raw, sha, c.Cfg.D9.Pilot.Authority)
}

// ErrWriteOnce reports an attempt to replace a write-once file with
// different bytes.
var ErrWriteOnce = errors.New("productionrun: write-once file exists with different bytes")

// writeOnce creates path read-only with raw, or accepts an existing
// identical file.
func writeOnce(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if errors.Is(err, os.ErrExist) {
		old, rerr := os.ReadFile(path)
		if rerr == nil && bytes.Equal(old, raw) {
			return nil
		}

		return fmt.Errorf("%w: %s", ErrWriteOnce, path)
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()

		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()

		return err
	}

	return f.Close()
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}
