package episode

import (
	"errors"
	"reflect"
	"testing"
)

var cleanupPaths = map[CleanupOutcome][][]EnvelopeState{
	CleanupClean: {
		{EnvelopeDestroying, EnvelopeDestroyed, EnvelopeComplete},
	},
	CleanupFailed: {
		{EnvelopeFailedCleanup},
		{EnvelopeDestroying, EnvelopeFailedCleanup},
	},
}

// Every recorded outcome combination is driven end-to-end through the
// episode, then through every cleanup path. The sealed verdict must equal
// the pure derivation, and cleanup must never change it.
func TestEnvelopeExhaustiveOutcomesCleanupNeverChangesValidity(
	t *testing.T,
) {
	for _, row := range verdictTable {
		for cleanup, paths := range cleanupPaths {
			for _, path := range paths {
				row, cleanup, path := row, cleanup, path

				t.Run(row.name()+"/"+string(cleanup), func(t *testing.T) {
					f := mustFault(t, "f", row.exp)
					ep := mustEpisode(t, "ep", f)

					verdict := runEpisode(t, ep, outcomeDriver(map[string]FaultOutcome{"f": row.outcome("f")}))

					if !reflect.DeepEqual(verdict, DeriveVerdict([]FaultOutcome{row.outcome("f")})) {
						t.Fatalf("episode verdict %+v diverges from pure derivation", verdict)
					}

					if verdict.Validity != row.want {
						t.Fatalf("validity=%s want %s", verdict.Validity, row.want)
					}

					if row.want == Invalid {
						if ep.State() != EpisodeInvalid {
							t.Fatalf("state=%s want INVALID", ep.State())
						}

						_, err := ep.Seal()
						assertOperation(t, err)

						return
					}

					sealed, err := ep.Seal()
					if err != nil {
						t.Fatal(err)
					}

					env, err := NewRunEnvelope(sealed)
					if err != nil {
						t.Fatal(err)
					}

					for _, s := range path {
						if err := env.Advance(s); err != nil {
							t.Fatal(err)
						}
					}

					got, ok := env.Cleanup()
					if !ok || got != cleanup {
						t.Fatalf("cleanup=%s,%v want %s", got, ok, cleanup)
					}

					if !reflect.DeepEqual(env.Episode().Verdict(), verdict) {
						t.Fatalf("sealed verdict changed by cleanup %s", cleanup)
					}

					if env.Episode().Verdict().Validity != Valid {
						t.Fatalf("valid episode lost validity at %s", env.State())
					}

					if ep.State() != EpisodeArchived {
						t.Fatalf("envelope mutated episode state to %s", ep.State())
					}

					if live, _ := ep.Verdict(); !reflect.DeepEqual(live, verdict) {
						t.Fatalf("envelope mutated episode verdict")
					}
				})
			}
		}
	}
}

func TestEnvelopeFailedCleanupKeepsEpisodeValid(
	t *testing.T,
) {
	f := mustFault(t, "f", ExpectedRequired)
	ep := mustEpisode(t, "ep", f)
	runEpisode(t, ep, outcomeDriver(cleanOutcomes(f)))

	sealed, err := ep.Seal()
	if err != nil {
		t.Fatal(err)
	}

	env, err := NewRunEnvelope(sealed)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := env.Cleanup(); ok {
		t.Fatalf("cleanup outcome before terminal envelope")
	}

	if err := steps(
		func() error { return env.Advance(EnvelopeDestroying) },
		func() error { return env.Advance(EnvelopeFailedCleanup) },
	); err != nil {
		t.Fatal(err)
	}

	if env.Episode().Verdict().Validity != Valid || env.Episode().State() != EpisodeArchived {
		t.Fatalf("FAILED_CLEANUP altered sealed episode: %+v", env.Episode())
	}

	if got, _ := env.Cleanup(); got != CleanupFailed {
		t.Fatalf("cleanup=%s", got)
	}

	assertIllegal(t, env.Advance(EnvelopeComplete), MachineRunEnvelope, "FAILED_CLEANUP", "COMPLETE")
}

func TestSealedEpisodeIsImmutable(
	t *testing.T,
) {
	f := mustFault(t, "f", ExpectedPermitted)
	ep := mustEpisode(t, "ep", f)
	runEpisode(t, ep, outcomeDriver(map[string]FaultOutcome{
		"f": {Actuation: aA, Effect: eN, Recovery: rN},
	}))

	sealed, err := ep.Seal()
	if err != nil {
		t.Fatal(err)
	}

	env, err := NewRunEnvelope(sealed)
	if err != nil {
		t.Fatal(err)
	}

	before := env.Episode()

	// Mutating every returned slice must not reach the sealed snapshot.
	h := sealed.History()
	h[0] = "TAMPERED"

	v := sealed.Verdict()
	v.Findings[0].Kind = "tampered"
	v.Validity = Invalid

	o := sealed.Outcomes()
	o[0].Recovery = rU

	e := env.Episode()
	e.History()[0] = "TAMPERED"
	e.Verdict().Findings[0].Kind = "tampered"

	if err := env.Advance(EnvelopeDestroying); err != nil {
		t.Fatal(err)
	}

	after := env.Episode()

	if !reflect.DeepEqual(before.History(), after.History()) ||
		!reflect.DeepEqual(before.Verdict(), after.Verdict()) ||
		!reflect.DeepEqual(before.Outcomes(), after.Outcomes()) {
		t.Fatalf("sealed episode mutated:\nbefore=%+v\nafter=%+v", before, after)
	}

	if !reflect.DeepEqual(sealed.History(), EpisodePath()) {
		t.Fatalf("sealed history mutated: %v", sealed.History())
	}

	// The archived episode itself accepts no further transitions.
	for s := range specEpisodeEdges {
		assertIllegal(t, ep.Advance(s), MachineEpisode, "ARCHIVED", string(s))
	}
}

func TestNewRunEnvelopeRequiresSealedArchivedEpisode(
	t *testing.T,
) {
	_, err := NewRunEnvelope(SealedEpisode{})
	assertOperation(t, err)

	forged := SealedEpisode{id: "forged", state: EpisodeArchived}
	_, err = NewRunEnvelope(forged)
	assertOperation(t, err)

	if !errors.Is(err, ErrOperationRejected) {
		t.Fatalf("err=%v", err)
	}
}
