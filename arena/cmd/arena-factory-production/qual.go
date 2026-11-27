package main

// Day 9 qualification supervisor (qualsup). A testing supervisor over a
// frozen, human-authorized manifest of independent cases; each case is one
// `d9-gatea`/`d9-run` of this executable with its own configuration and
// authorization. It never decides admission and never resolves or resumes a
// stopped case root.
//
//	qual-check  -manifest M -manifest-sha S                 offline: validate the manifest and verify every pin; runs nothing
//	qual-status -manifest M -manifest-sha S                 read-only: the campaign ledger's progress
//	qual-run    -manifest M -manifest-sha S -live -i-am-the-operator NAME   LIVE (a separately authorized human step)

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
	"github.com/psekashyap/odys/arena/internal/factory/qualsup"
)

// qualDeps are the seams the offline tests replace (nil in the binary).
var qualDeps struct {
	wire func(*qualsup.Supervisor)
}

func qualCommand(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("arena-factory-production "+args[0], flag.ContinueOnError)
	var manifest, sha, operator string
	var live bool
	fs.StringVar(&manifest, "manifest", "", "frozen qualification campaign manifest")
	fs.StringVar(&sha, "manifest-sha", "", "pinned manifest SHA-256")
	fs.StringVar(&operator, "i-am-the-operator", "", "live: the operator the manifest names")
	fs.BoolVar(&live, "live", false, "live: acknowledge a LIVE campaign")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %v", fs.Args())
	}
	m, _, err := qualsup.LoadManifest(manifest, sha)
	switch args[0] {
	case "qual-check":
		problems := qualsup.Preflight(m, startedCases(m))
		if err != nil {
			problems = append([]string{err.Error()}, problems...)
		}
		verdict := "PASS"
		if len(problems) > 0 {
			verdict = "REFUSED"
		}
		_, _ = out.Write(encode(map[string]any{"verdict": verdict, "scope": "CHECK_OFFLINE", "campaign_id": m.CampaignID, "cases": len(m.Cases), "problems": problems}))
		if verdict != "PASS" {
			return errors.New("qual-check: manifest refused (fail closed)")
		}

		return nil
	case "qual-status":
		if err != nil {
			return err
		}
		l, err := qualsup.OpenLedgerReadOnly(m.CampaignDir)
		if err != nil {
			return err
		}
		p, err := l.Replay()
		if err != nil {
			return err
		}
		_, _ = out.Write(encode(map[string]any{"manifest_sha256": p.ManifestSHA256, "started": p.Started, "cases": p.Cases, "halted": p.Halted,
			"quarantined": p.Quarantined, "ended": p.Ended, "ledger_head_sha256": l.Head(), "ledger_entries": len(l.Entries())}))

		return nil
	case "qual-run":
		if !live || strings.TrimSpace(operator) == "" {
			return errors.New("qual-run is LIVE: it needs -live and -i-am-the-operator NAME")
		}
		if err != nil {
			return err
		}
		if operator != m.Operator {
			return fmt.Errorf("operator %q is not the manifest's operator %q", operator, m.Operator)
		}
		if problems := qualsup.Preflight(m, startedCases(m)); len(problems) > 0 {
			return fmt.Errorf("qual-run refused: %s", strings.Join(problems, "; "))
		}
		s, err := qualsup.NewLive(m, externaldq.SharedStackRunner)
		if err != nil {
			return err
		}
		if s.Ledger, err = qualsup.OpenLedger(m.CampaignDir); err != nil {
			return err
		}
		s.ManifestSHA, s.Out = sha, out
		if qualDeps.wire != nil {
			qualDeps.wire(s)
		}
		sum, err := s.Run(ctx)
		_, _ = out.Write(encode(sum))

		return err
	}

	return fmt.Errorf("unknown subcommand %q", args[0])
}

// startedCases are the cases an existing campaign ledger records as started
// (their roots exist by design; R5-F1). No ledger: none. An unreadable
// ledger: every case counts as not started, so Preflight refuses any
// existing root (fail closed) and Run then refuses the ledger.
func startedCases(m qualsup.Manifest) map[string]bool {
	out := map[string]bool{}
	if _, err := os.Stat(filepath.Join(m.CampaignDir, qualsup.LedgerFile)); err != nil {
		return out
	}
	l, err := qualsup.OpenLedgerReadOnly(m.CampaignDir)
	if err != nil {
		return out
	}
	p, err := l.Replay()
	if err != nil {
		return out
	}
	for _, id := range p.StartedCases() {
		out[id] = true
	}

	return out
}
