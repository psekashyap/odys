package dataset

import (
	"slices"
	"testing"
)

// TestFactoryEpisodeIsNeverTrainable: a FACTORY episode carries
// FACTORY_NOT_QUALIFIED and is NOT_TRAINABLE whatever else it shows.
func TestFactoryEpisodeIsNeverTrainable(t *testing.T) {
	d := Decide(Evidence{FactoryEpisode: true})
	if d.Disposition != NotTrainable || !slices.Contains(d.Reasons, ReasonFactoryNotQualified) {
		t.Fatalf("decision %+v", d)
	}
	if slices.Contains(Decide(Evidence{}).Reasons, ReasonFactoryNotQualified) {
		t.Fatal("a non-FACTORY episode got FACTORY_NOT_QUALIFIED")
	}
}
