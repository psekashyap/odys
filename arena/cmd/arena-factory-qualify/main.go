// Command arena-factory-qualify runs the Factory-v4 source-level regime
// qualification (factory.QualifyRegimes) over a deterministic seed sample
// and writes its machine-readable report. It generates worlds in-process
// only: it has no cluster access, deploys nothing and drives no workload.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/factory"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "arena-factory-qualify: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("arena-factory-qualify", flag.ContinueOnError)
	regimes := flags.String("regimes", "small_sparse,small_dense,medium_mixed,large_sparse,large_dense", "comma-separated regimes")
	seedStart := flags.Int64("seed-start", 900000, "first seed of every regime's sample")
	seeds := flags.Int("seeds", 40, "seeds per regime")
	generatorSHA := flags.String("generator-sha", "", "generator SHA the worlds are generated under (provider selection hashes it)")
	worldSchema := flags.String("world-schema-version", "v1", "world schema version")
	workers := flags.Int("workers", 0, "concurrent generations (0: GOMAXPROCS); never changes the report")
	out := flags.String("out", "", "report path; written once, never overwritten")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" || *generatorSHA == "" {
		return errors.New("-out and -generator-sha are required")
	}

	report, err := factory.QualifyRegimes(factory.RegimeQualificationConfig{
		Regimes:            strings.Split(*regimes, ","),
		SeedStart:          *seedStart,
		SeedCount:          *seeds,
		GeneratorSHA:       *generatorSHA,
		WorldSchemaVersion: *worldSchema,
		Workers:            *workers,
	})
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()

		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	for _, r := range report.Regimes {
		fmt.Fprintf(stdout, "%s\t%s\temitted=%d/%d\tunsafe=%d\tpeak_milli_p50=%.0f\thops_p50/max=%.0f/%.0f\tservices=%.0f..%.0f\tfail_closed=%v\n",
			r.Regime, r.Verdict, r.Emitted, r.Attempted, r.CapacityUnsafe, r.SafePeakMilliRPS.P50,
			r.CriticalPathHops.P50, r.CriticalPathHops.Max, r.ServiceCount.Min, r.ServiceCount.Max, r.FailClosedClasses)
		profiles := make([]string, 0, len(r.Profiles))
		for p := range r.Profiles {
			profiles = append(profiles, p)
		}
		sort.Strings(profiles)
		for _, p := range profiles {
			ps := r.Profiles[p]
			fmt.Fprintf(stdout, "  %-24s %-60s eligible=%d ineligible=%v not_applicable=%d\n", p, ps.Status, ps.Eligible, ps.Ineligible, ps.NotApplicable)
		}
		if len(r.VerdictReasons) > 0 {
			fmt.Fprintf(stdout, "  reasons: %s\n", strings.Join(r.VerdictReasons, "; "))
		}
		fmt.Fprintf(stdout, "  derivation_spot_check=%s\n", r.DerivationSpotCheck)
	}
	fmt.Fprintf(stdout, "VERDICT\t%s\n", report.Verdict)

	return nil
}
