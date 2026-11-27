package liveworld

import (
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

func TestDay4ATrafficQualificationCarriesPrivateSemanticProber(
	t *testing.T,
) {
	t.Parallel()

	verifierType := reflect.TypeOf(
		kubectlTrafficQualificationVerifier{},
	)

	field, ok := verifierType.FieldByName(
		"prober",
	)
	if !ok {
		t.Fatal(
			"kubectlTrafficQualificationVerifier missing private semantic prober",
		)
	}

	if field.PkgPath == "" {
		t.Fatal(
			"traffic qualification semantic prober must remain private",
		)
	}

	wantType := reflect.TypeOf(
		(*readiness.SemanticProber)(nil),
	).Elem()

	if field.Type != wantType {
		t.Fatalf(
			"prober type=%v want %v",
			field.Type,
			wantType,
		)
	}
}
