package dataset

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var (
	t0    = time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC)
	start = t0.UnixNano()
	end   = t0.Add(12 * time.Minute).UnixNano()
)

func healthy() Evidence {
	return Evidence{
		Healthy: true, EpisodeState: StateArchived, Validity: ValidityValid,
		BaselineObservedRPS: 9.5, EffectiveRPS: 10, ObservationStart: start, ObservationEnd: end,
		ArchiveFinalized: true, ArchiveReadable: true, BrainViewValid: true, RequiredPlanesComplete: true,
		TruthPresent: true, CleanupState: CleanupStateComplete,
	}
}

func faulted() Evidence {
	e := healthy()
	e.Healthy = false
	e.Faults = []FaultFacts{{
		Actuation: ActuationApplied, Effect: EffectObserved, Recovery: RecoveryRecovered,
		AppliedAt: t0.Add(3 * time.Minute).UnixNano(), RemovedAt: t0.Add(7 * time.Minute).UnixNano(),
	}}
	e.RequiredSignals = []SignalFacts{{Name: "queue_depth", Present: true, Known: true}}

	return e
}

func TestValidEpisodesAreTrainable(t *testing.T) {
	if d := Decide(healthy()); d.Disposition != Trainable || len(d.Reasons) != 0 || d.RecoveryClass != RecoveryNone {
		t.Fatalf("healthy: %+v", d)
	}
	if d := Decide(faulted()); d.Disposition != Trainable || d.RecoveryClass != RecoveryComplete {
		t.Fatalf("faulted: %+v", d)
	}
	// Recovery beyond the window is an explicit, legitimate class.
	e := faulted()
	e.Faults[0].Recovery = RecoveryNotObserved
	e.Faults[0].RemovedAt = 0
	if d := Decide(e); d.Disposition != Trainable || d.RecoveryClass != RecoveryIncomplete {
		t.Fatalf("recovery incomplete: %+v", d)
	}
}

// Every hostile case is NOT_TRAINABLE with its own explicit reason.
func TestBadEpisodesNeverBecomeTrainingData(t *testing.T) {
	cases := map[string]struct {
		mutate func(*Evidence)
		want   Reason
	}{
		"baseline failed":          {func(e *Evidence) { e.BaselineFailed, e.RunFailed, e.EpisodeState = true, true, "FAILED" }, ReasonInvalidBaseline},
		"telemetry failed":         {func(e *Evidence) { e.TelemetryFailed, e.RunFailed, e.EpisodeState = true, true, "FAILED" }, ReasonMissingRequiredTelemetry},
		"workload not observed":    {func(e *Evidence) { e.BaselineObservedRPS = 2 }, ReasonWorkloadNotObserved},
		"no effective traffic":     {func(e *Evidence) { e.EffectiveRPS = 0 }, ReasonWorkloadNotObserved},
		"stale required plane":     {func(e *Evidence) { e.RequiredPlanesComplete = false }, ReasonStaleRequiredSignal},
		"required signal missing":  {func(e *Evidence) { e.RequiredSignals[0].Present = false }, ReasonMissingRequiredTelemetry},
		"required signal unknown":  {func(e *Evidence) { e.RequiredSignals[0].Known = false }, ReasonRequiredSignalUnknown},
		"target replaced":          {func(e *Evidence) { e.Faults[0].TargetReplaced = true }, ReasonTargetReplaced},
		"intervened":               {func(e *Evidence) { e.Faults[0].Intervened = true }, ReasonIntervened},
		"actuation unverifiable":   {func(e *Evidence) { e.Faults[0].Actuation = "UNVERIFIABLE" }, ReasonActuationUnverifiable},
		"effect unverifiable":      {func(e *Evidence) { e.Faults[0].Effect = "UNVERIFIABLE" }, ReasonActuationUnverifiable},
		"effect not observed":      {func(e *Evidence) { e.Faults[0].Effect = EffectNotObserved }, ReasonEffectNotObserved},
		"recovery unverifiable":    {func(e *Evidence) { e.Faults[0].Recovery = "RECOVERY_UNVERIFIABLE" }, ReasonRecoveryInvalid},
		"removed before applied":   {func(e *Evidence) { e.Faults[0].RemovedAt = e.Faults[0].AppliedAt - 1 }, ReasonInvalidLifecycle},
		"never applied":            {func(e *Evidence) { e.Faults[0].AppliedAt = 0 }, ReasonInvalidLifecycle},
		"onset outside window":     {func(e *Evidence) { e.Faults[0].AppliedAt = end + 1 }, ReasonInvalidEffectWindow},
		"no observation window":    {func(e *Evidence) { e.ObservationEnd = e.ObservationStart }, ReasonInvalidLifecycle},
		"foreign journal record":   {func(e *Evidence) { e.ForeignJournalRecords = 1 }, ReasonWorldOwnershipMismatch},
		"invalid episode":          {func(e *Evidence) { e.EpisodeState, e.Validity = StateInvalid, "INVALID" }, ReasonEpisodeInvalid},
		"archive not finalized":    {func(e *Evidence) { e.ArchiveFinalized = false }, ReasonArchiveIncomplete},
		"archive unreadable":       {func(e *Evidence) { e.ArchiveReadable = false }, ReasonArchiveIncomplete},
		"brainview invalid":        {func(e *Evidence) { e.BrainViewValid = false }, ReasonBrainViewInvalid},
		"hidden truth leak":        {func(e *Evidence) { e.LeakedTokens = []string{"F-KAFKA-CONSUMER-SLOWDOWN"} }, ReasonHiddenTruthLeak},
		"truth missing":            {func(e *Evidence) { e.TruthPresent = false }, ReasonTruthMissing},
		"expectation mismatch":     {func(e *Evidence) { e.ExpectationErrors = []string{"recovery"} }, ReasonExpectationMismatch},
		"faulted with no fault":    {func(e *Evidence) { e.Faults = nil }, ReasonExpectationMismatch},
		"cleanup failed":           {func(e *Evidence) { e.CleanupState = "FAILED_CLEANUP" }, ReasonCleanupFailed},
		"run failed after archive": {func(e *Evidence) { e.RunFailed = true }, ReasonEpisodeFailed},
	}
	for name, c := range cases {
		e := faulted()
		c.mutate(&e)
		d := Decide(e)
		if d.Disposition != NotTrainable || !contains(d.Reasons, c.want) {
			t.Errorf("%s: %+v, want NOT_TRAINABLE with %s", name, d, c.want)
		}
		if d.RecoveryClass != "" {
			t.Errorf("%s: a rejected episode carries a recovery class", name)
		}
	}
	// A healthy control that carries a fault is not a control.
	h := healthy()
	h.Faults = faulted().Faults
	if d := Decide(h); d.Disposition != NotTrainable || !contains(d.Reasons, ReasonExpectationMismatch) {
		t.Fatalf("healthy with a fault: %+v", d)
	}
}

func TestDecisionListsEveryReasonDeterministically(t *testing.T) {
	e := faulted()
	e.ArchiveFinalized, e.ForeignJournalRecords, e.CleanupState = false, 2, "FAILED_CLEANUP"
	a, b := Decide(e), Decide(e)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("decision is not deterministic")
	}
	want := []Reason{ReasonArchiveIncomplete, ReasonCleanupFailed, ReasonWorldOwnershipMismatch}
	if !reflect.DeepEqual(a.Reasons, want) {
		t.Fatalf("reasons %v, want %v", a.Reasons, want)
	}
}

func manifest(d Decision) Manifest {
	return Manifest{
		Schema: ManifestSchema, EpisodeID: "ep-7f3a", CatalogueID: "S-HEALTHY", CatalogueVersion: 1,
		ScenarioShape: "E1", ScenarioVersion: 4, ScenarioDigest: "sha256:x", EpisodeSeed: 1,
		WindowStart: t0, WindowEnd: t0.Add(2 * time.Minute),
		BrainViewSHA256: "b", TruthSeal: "sha256:t", ArchiveSHA256: "a", ArchiveComplete: true,
		EpisodeState: StateArchived, CleanupState: CleanupStateComplete, Decision: d,
		Phases: healthyPhases(),
	}
}

func TestManifestIsWriteOnceAndCorpusHoldsOnlyTrainable(t *testing.T) {
	dir := t.TempDir()
	good := manifest(Decide(healthy()))
	if _, err := Write(dir, good); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(dir, good); err != nil {
		t.Fatalf("identical rewrite: %v", err)
	}
	flipped := good
	flipped.Decision = Decision{Disposition: NotTrainable, Reasons: []Reason{ReasonCleanupFailed}}
	if _, err := Write(dir, flipped); err == nil {
		t.Fatal("a recorded decision was rewritten")
	}

	bad := manifest(Decide(func() Evidence { e := faulted(); e.Faults[0].TargetReplaced = true; return e }()))
	bad.EpisodeID = "ep-99c1"
	if _, err := Write(dir, bad); err != nil {
		t.Fatal(err)
	}

	// A manifest that claims TRAINABLE while carrying reasons, one with no
	// archive, and one filed under another episode's name are all refused
	// by Write and excluded by the corpus even when planted on disk.
	forged := manifest(Decision{Disposition: Trainable, Reasons: []Reason{ReasonHiddenTruthLeak}, RecoveryClass: RecoveryNone})
	forged.EpisodeID = "ep-f0f0"
	if _, err := Write(dir, forged); err == nil {
		t.Fatal("TRAINABLE with reasons was written")
	}
	noArchive := manifest(Decision{Disposition: Trainable, Reasons: []Reason{}, RecoveryClass: RecoveryNone})
	noArchive.EpisodeID, noArchive.ArchiveComplete = "ep-a0a0", false
	if _, err := Write(dir, noArchive); err == nil {
		t.Fatal("TRAINABLE without an archive was written")
	}
	for name, m := range map[string]Manifest{"ep-f0f0.json": forged, "ep-a0a0.json": noArchive, "ep-other.json": good} {
		b, _ := encode(m)
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Bundle verification is exercised against real archives in arena-gate
	// (F1-06); here every referenced bundle is taken as verified, and a
	// corpus with no verifier admits nothing.
	if none, _, err := Corpus(dir, nil); err != nil || len(none) != 0 {
		t.Fatalf("a corpus without bundle verification admitted %d: %v", len(none), err)
	}
	trainable, excluded, err := Corpus(dir, func(Manifest) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(trainable) != 1 || trainable[0].Manifest.EpisodeID != "ep-7f3a" {
		t.Fatalf("trainable %+v", trainable)
	}
	if len(excluded) != 4 {
		t.Fatalf("excluded %d entries, want 4: %+v", len(excluded), excluded)
	}
}

func TestForbiddenKeysFindTruthFieldsAtAnyDepth(t *testing.T) {
	clean := []byte(`{"schema_version":"arena.brainview.v1","metrics":[{"name":"queue_depth","service":"svc-a","samples":[]}],"kubernetes":{"pods":[{"labels":{"app":"svc-a"}}]}}`)
	if keys, err := ForbiddenKeys(clean); err != nil || len(keys) != 0 {
		t.Fatalf("clean view flagged %v %v", keys, err)
	}
	dirty := []byte(`{"metrics":[{"name":"x","fault_id":"F-X"}],"meta":{"Expected_Onset":1,"trainable":true,"target_pod_uid":"u"}}`)
	keys, err := ForbiddenKeys(dirty)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"$.metrics[].fault_id", "$.meta.Expected_Onset", "$.meta.trainable", "$.meta.target_pod_uid"} {
		if !containsString(keys, want) {
			t.Errorf("missing %s in %v", want, keys)
		}
	}
}

func TestSignalKnownStateIsHonest(t *testing.T) {
	view := func(known ...float64) []byte {
		var ks []string
		for i, k := range known {
			ks = append(ks, `{"at":"`+t0.Add(time.Duration(i+1)*time.Second).Format(time.RFC3339)+`","value":`+strings.TrimRight(strings.TrimRight(ftoa(k), "0"), ".")+`}`)
		}

		return []byte(`{"schema_version":"arena.brainview.v1","window":{"start":"` + t0.Format(time.RFC3339) + `","end":"` + t0.Add(time.Minute).Format(time.RFC3339) + `"},` +
			`"completeness":{"logs":{"status":"MISSING"},"metrics":{"status":"COMPLETE","covered":{"start":"` + t0.Format(time.RFC3339) + `","end":"` + t0.Add(time.Minute).Format(time.RFC3339) + `"}},"traces":{"status":"MISSING"},"kubernetes":{"status":"MISSING"}},` +
			`"logs":[],"traces":[],"kubernetes":{"pods":[],"deployments":[],"events":[]},` +
			`"metrics":[{"name":"queue_depth","service":"svc-a","queue_slot":"q0","samples":[{"at":"` + t0.Add(time.Second).Format(time.RFC3339) + `","value":0}]},` +
			`{"name":"queue_depth_known","service":"svc-a","queue_slot":"q0","samples":[` + strings.Join(ks, ",") + `]}]}`)
	}
	req := []RequiredSignal{{Name: "queue_depth", Service: "svc-a", Slot: "q0"}}
	f := InspectBrainView(view(1, 1, 1), PlanePolicy{Required: []string{"metrics"}, SignalMaxGap: time.Minute}, req)
	if !f.Valid || !f.PlanesComplete || !f.Signals[0].Present || !f.Signals[0].Known {
		t.Fatalf("known signal: %+v", f)
	}
	// Mostly-unknown depth reads as zero but must never pass as known.
	if f := InspectBrainView(view(0, 0, 1), PlanePolicy{Required: []string{"metrics"}, SignalMaxGap: time.Minute}, req); f.Signals[0].Known {
		t.Fatalf("unknown depth passed as known: %+v", f)
	}
	if f := InspectBrainView(view(1), PlanePolicy{Required: []string{"metrics", "traces"}, SignalMaxGap: time.Minute}, req); f.PlanesComplete {
		t.Fatal("a MISSING required plane passed")
	}
	other := []RequiredSignal{{Name: "queue_depth", Service: "svc-b"}}
	if f := InspectBrainView(view(1), PlanePolicy{SignalMaxGap: time.Minute}, other); f.Signals[0].Present {
		t.Fatal("another service's series satisfied a target-scoped signal")
	}
	if f := InspectBrainView([]byte(`{"schema_version":"arena.brainview.v1","scenario":"S-X"}`), PlanePolicy{}, req); f.Valid {
		t.Fatal("a BrainView with an unknown field validated")
	}
}

func ftoa(f float64) string {
	if f == 1 {
		return "1.0"
	}

	return "0.0"
}

func contains(rs []Reason, r Reason) bool {
	for _, x := range rs {
		if x == r {
			return true
		}
	}

	return false
}

func containsString(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}

	return false
}

func TestFailedBeforeObservationDoesNotInventInvalidLifecycle(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		runFailed   bool
		start       int64
		end         int64
		wantInvalid bool
	}{
		{
			name:        "failed before observation began",
			runFailed:   true,
			start:       0,
			end:         0,
			wantInvalid: false,
		},
		{
			name:        "failed with start only",
			runFailed:   true,
			start:       start,
			end:         0,
			wantInvalid: true,
		},
		{
			name:        "failed with end only",
			runFailed:   true,
			start:       0,
			end:         end,
			wantInvalid: true,
		},
		{
			name:        "failed with reversed observation",
			runFailed:   true,
			start:       end,
			end:         start,
			wantInvalid: true,
		},
		{
			name:        "successful episode missing observation",
			runFailed:   false,
			start:       0,
			end:         0,
			wantInvalid: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := healthy()
			e.RunFailed = tc.runFailed
			e.ObservationStart = tc.start
			e.ObservationEnd = tc.end

			if tc.runFailed {
				e.EpisodeState = "FAILED"
			}

			d := Decide(e)

			if d.Disposition != NotTrainable {
				t.Fatalf("decision=%+v, want NOT_TRAINABLE", d)
			}

			if tc.runFailed && !contains(d.Reasons, ReasonEpisodeFailed) {
				t.Fatalf("decision=%+v, want %s", d, ReasonEpisodeFailed)
			}

			if got := contains(d.Reasons, ReasonInvalidLifecycle); got != tc.wantInvalid {
				t.Fatalf(
					"decision=%+v invalid_lifecycle=%v want=%v",
					d,
					got,
					tc.wantInvalid,
				)
			}
		})
	}
}
