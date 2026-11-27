package main

import (
	"debug/buildinfo"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/targetedcanary"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// targeted-check performs only read-only admission. targeted-plan writes a
// new bounded C plan once; neither command starts a world or a controller.
func runTargeted(args []string, stdout io.Writer) error {
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	path := f.String("authority", "", "immutable targeted authority")
	pin := f.String("authority-sha256", "", "exact authority SHA-256")
	root := f.String("root", "", "new bounded-canary root (targeted-plan only)")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("targeted canary: unexpected arguments")
	}
	in, err := targetedcanary.Load(*path, *pin)
	if err != nil {
		return err
	}
	if args[0] == "targeted-check" {
		info, err := buildinfo.ReadFile(in.Authority.Build.ArenaGate.Path)
		if err != nil {
			return err
		}
		b := qualification.BuildIdentity{ExecutableSHA256: in.Authority.Build.ArenaGate.SHA256, GoVersion: info.GoVersion}
		for _, v := range info.Settings {
			switch v.Key {
			case "vcs.revision":
				b.VCSRevision = v.Value
			case "vcs.modified":
				b.VCSModified = v.Value == "true"
			}
		}
		if err := in.VerifyConsumer(b); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "TARGETED_CANARY_PREFLIGHT=GREEN QUALIFICATION_TARGET/CANARY")
		return nil
	}
	if !filepath.IsAbs(*root) || filepath.Clean(*root) != *root {
		return fmt.Errorf("targeted canary root must be absolute and clean")
	}
	// Refuse an existing root; an interruption never overwrites prior input
	// evidence or automatically retries a scientific episode.
	if err := os.Mkdir(*root, 0700); err != nil {
		return err
	}
	// Transport the original files byte-for-byte. This issues no receipt
	// and changes neither the sealed compact projection nor its hash.
	credentialDir := filepath.Join(*root, "qualification-receipts")
	if err := os.Mkdir(credentialDir, 0700); err != nil {
		return err
	}
	for id, ref := range in.Authority.QualificationReceipts {
		raw, err := targetedcanary.ReadPinned(ref)
		if err != nil {
			return err
		}
		if err := writePlanOnce(filepath.Join(credentialDir, id+".json"), raw); err != nil {
			return err
		}
	}
	if err := targetedcanary.VerifyEpisodeReceiptStore(credentialDir, in.Authority.QualificationReceipts); err != nil {
		return err
	}
	var plans []production.SlotPlan
	for seq := int64(1); seq <= 4; seq++ {
		plan, err := production.BuildTargetedCanaryPlan(in.Sealed, in.Authority, production.ArtifactRef{Path: *path, SHA256: *pin}, in.Params, in.Schedules, *root, seq, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
		if err != nil {
			return err
		}
		for _, item := range plan.Files {
			if err := os.MkdirAll(filepath.Dir(item.Path), 0700); err != nil {
				return err
			}
			if err := writePlanOnce(item.Path, item.Raw); err != nil {
				return err
			}
		}
		for _, dir := range []string{plan.DQSidecarRoot, plan.ExperimentTruthRoot} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
		}
		plans = append(plans, plan)
	}
	raw, err := json.MarshalIndent(map[string]any{"schema": "d7a.targeted-canary-plan.v1", "canary_authority_sha256": in.SHA256, "production_root_consumed": false, "provenance_source": factory.SelectionQualificationTarget, "execution_mode": factory.QualificationCanary, "plans": plans}, "", "  ")
	if err != nil {
		return err
	}
	if err := writePlanOnce(filepath.Join(*root, "PLAN.json"), append(raw, '\n')); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "TARGETED_CANARY_PLANS=4 QUALIFICATION_TARGET/CANARY")
	return nil
}

func writePlanOnce(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0400)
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
