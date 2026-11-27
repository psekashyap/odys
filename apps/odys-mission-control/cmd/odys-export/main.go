// Command odys-export turns one completed case, from an operator-authorized
// isolated evidence copy, into an ODYS Evidence Bundle. It only reads its
// source. The bundle kind is decided from verified provenance; there is no
// flag that sets it.
//
//	odys-export --evidence-root <copy> --case <copy>/case --case-result <copy>/records/CASE-RESULT.json \
//	    --out <new dir> [--disclosure f] [--oracle-bin dir] [--allow-synthetic] [--protected-root dir ...]
//	    [--approval <signed approval> --trust-anchor <operator anchor outside the copy>]
//
// One sealed Factory V2 episode (export kind FACTORY_V2_EPISODE, Phase H):
//
//	odys-export --evidence-root <copy> --factory-episode <copy>/episode --odys-dir <copy>/odys \
//	    --evidence-pack <copy>/pack --episode ep-<20 hex> --out <new dir> [--oracle-bin dir]
//	    [--approval <signed factory approval> --trust-anchor <anchor>] [--plan-sources]
//
// A source without synthetic signatures is exported (as SEALED_EXPORT) only
// under a signed operator approval verified against the trust anchor
// (docs/EXPORT.md, "Operator approval").
//
// Exit 0: bundle written (JSON summary on stdout). Exit 1: refused (one
// line "odys-export: <CODE>: <detail>" on stderr). Exit 2: usage.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("odys-export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o export.Options
	var protected multi
	fs.StringVar(&o.EvidenceRoot, "evidence-root", "", "operator-authorized isolated evidence copy (must hold "+export.AuthorizationFile+")")
	fs.StringVar(&o.CaseRoot, "case", "", "case live-root copy, inside the evidence root")
	fs.StringVar(&o.CaseResult, "case-result", "", "CASE-RESULT.json, inside the evidence root")
	fs.StringVar(&o.Disclosure, "disclosure", "", "selection disclosure, inside the evidence root (optional)")
	fs.StringVar(&o.Out, "out", "", "bundle directory to create (must not overlap the source or a protected root)")
	fs.StringVar(&o.Classification, "classification", "CLASSIFICATION.json", "classification rule file")
	fs.StringVar(&o.OracleBin, "oracle-bin", "", "pinned oracle bin directory (scripts/build-oracle.sh); required for SEALED_EXPORT")
	fs.BoolVar(&o.AllowSynthetic, "allow-synthetic", false, "accept a synthetic source (the result is always SYNTHETIC_TEST)")
	fs.StringVar(&o.Approval, "approval", "", "signed operator approval (odys.evidence-approval.v1, see odys-approve)")
	fs.StringVar(&o.TrustAnchor, "trust-anchor", "", "operator trust anchor (odys.trust-anchor.v1), held outside the evidence copy")
	fs.StringVar(&o.TrustAnchorSHA256, "trust-anchor-sha256", "", "pinned sha256 of the trust anchor, from operator configuration")
	fs.BoolVar(&o.PlanSources, "plan-sources", false, "verify the source, write nothing, and print the consumed-source manifest to approve")
	fs.Var(&protected, "protected-root", "directory the exporter must never read as evidence or write into (repeatable)")
	fs.Int64Var(&o.Limits.MaxArchiveBytes, "max-archive-bytes", 0, "ODYS compressed archive budget (default 1 GiB)")
	fs.Int64Var(&o.Limits.MaxEntryBytes, "max-entry-bytes", 0, "ODYS archive member budget (default 512 MiB)")
	fs.Int64Var(&o.Limits.MaxTotalBytes, "max-total-bytes", 0, "ODYS archive content budget (default 2 GiB)")
	fs.Int64Var(&o.Limits.MaxStreamBytes, "max-stream-bytes", 0, "ODYS decompressed stream budget")
	memLimit := fs.Int64("memory-limit", resource.DefaultBudget, "memory ceiling in bytes: Go soft limit and BrainView decode preflight")
	fs.DurationVar(&o.Timeout, "timeout", 30*time.Minute, "whole-export deadline")
	fs.Int64Var(&o.MaxRealBrainViewBytes, "max-real-brainview-bytes", resource.LargeRealEvidenceBytes,
		"largest BrainView accepted for a SEALED_EXPORT (raising the default awaits Command Center acceptance)")
	var fo export.FactoryOptions
	fs.StringVar(&fo.Episode, "factory-episode", "", "FACTORY_V2_EPISODE: copy of one sealed Factory V2 episode directory (lifecycle/, run/state/), inside the evidence root")
	fs.StringVar(&fo.ODYS, "odys-dir", "", "FACTORY_V2_EPISODE: copy of the episode's ODYS record directory, inside the evidence root")
	fs.StringVar(&fo.Pack, "evidence-pack", "", "FACTORY_V2_EPISODE: copy of the evidence pack (brain/BRAIN-INDEX.json, evaluator/SCENARIOS.json), inside the evidence root")
	fs.StringVar(&fo.EpisodeID, "episode", "", "FACTORY_V2_EPISODE: the arena episode id (ep-<20 hex>)")
	fs.StringVar(&fo.EvidenceClass, "evidence-class", "", "FACTORY_V2_EPISODE: RESHAPED_QUALIFICATION_STORE when the source is a reshaped qualification store, not an installed release (labels the episode accordingly on both origins)")
	fs.StringVar(&fo.EvidenceLabel, "evidence-label", "", "FACTORY_V2_EPISODE: the evidence source's provenance label, shown on both origins (export.EvidenceLabelPattern: no path, no colon)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	resource.SetBudget(*memLimit)
	o.ProtectedRoots = protected
	if fo.Episode != "" || fo.ODYS != "" || fo.Pack != "" || fo.EpisodeID != "" {
		return runFactory(o, fo, stdout, stderr)
	}
	if o.EvidenceRoot == "" || o.CaseRoot == "" || o.CaseResult == "" || (o.Out == "" && !o.PlanSources) || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "odys-export: --evidence-root, --case, --case-result and --out (or --plan-sources) are required")

		return 2
	}
	o.Limits = o.Limits.Normalize()
	res, err := export.Run(o)
	if err != nil {
		var e *export.Error
		if errors.As(err, &e) {
			fmt.Fprintf(stderr, "odys-export: %s: %s\n", e.Code, e.Detail)
		} else {
			fmt.Fprintf(stderr, "odys-export: E_IO: %v\n", err)
		}

		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", " ")
	if res.Plan != nil {
		_ = enc.Encode(res.Plan)

		return 0
	}
	_ = enc.Encode(struct {
		BundleID string         `json:"bundle_id"`
		Kind     string         `json:"bundle_kind"`
		Out      string         `json:"out"`
		Episodes []string       `json:"episodes"`
		Stats    export.Stats   `json:"stats"`
		Limits   archive.Limits `json:"limits"`
	}{res.BundleID, res.Kind, res.Out, res.Episodes, res.Stats, o.Limits})

	return 0
}

// runFactory runs a FACTORY_V2_EPISODE export with the shared flags.
func runFactory(o export.Options, fo export.FactoryOptions, stdout, stderr io.Writer) int {
	if o.CaseRoot != "" || o.CaseResult != "" || o.Disclosure != "" {
		fmt.Fprintln(stderr, "odys-export: --case, --case-result and --disclosure belong to a Day 9 case export, not --factory-episode")

		return 2
	}
	if o.EvidenceRoot == "" || fo.Episode == "" || fo.ODYS == "" || fo.Pack == "" || fo.EpisodeID == "" || (o.Out == "" && !o.PlanSources) {
		fmt.Fprintln(stderr, "odys-export: --evidence-root, --factory-episode, --odys-dir, --evidence-pack, --episode and --out (or --plan-sources) are required")

		return 2
	}
	fo.EvidenceRoot, fo.Out, fo.ProtectedRoots, fo.Classification = o.EvidenceRoot, o.Out, o.ProtectedRoots, o.Classification
	fo.AllowSynthetic, fo.OracleBin, fo.Limits = o.AllowSynthetic, o.OracleBin, o.Limits.Normalize()
	fo.Approval, fo.TrustAnchor, fo.TrustAnchorSHA256, fo.PlanSources = o.Approval, o.TrustAnchor, o.TrustAnchorSHA256, o.PlanSources
	fo.Timeout, fo.MaxRealBrainViewBytes = o.Timeout, o.MaxRealBrainViewBytes
	res, err := export.RunFactoryEpisode(fo)
	if err != nil {
		var e *export.Error
		if errors.As(err, &e) {
			fmt.Fprintf(stderr, "odys-export: %s: %s\n", e.Code, e.Detail)
		} else {
			fmt.Fprintf(stderr, "odys-export: E_IO: %v\n", err)
		}

		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", " ")
	if res.FactoryPlan != nil {
		_ = enc.Encode(res.FactoryPlan)

		return 0
	}
	_ = enc.Encode(struct {
		BundleID   string         `json:"bundle_id"`
		Kind       string         `json:"bundle_kind"`
		ExportKind string         `json:"export_kind"`
		Out        string         `json:"out"`
		Episodes   []string       `json:"episodes"`
		Stats      export.Stats   `json:"stats"`
		Limits     archive.Limits `json:"limits"`
	}{res.BundleID, res.Kind, res.Provenance.ExportKind, res.Out, res.Episodes, res.Stats, fo.Limits})

	return 0
}
