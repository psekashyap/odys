package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TEST sources only: no lineage or evaluation producer is authorized.
type lineageOf []evalplane.ModelLineage

func (l lineageOf) Lineage(context.Context) ([]evalplane.ModelLineage, *evalplane.Absence) {
	return l, nil
}

type scored struct{}

func (scored) Evaluations(context.Context, string) ([]evalplane.EvaluationRecord, *evalplane.Absence) {
	return []evalplane.EvaluationRecord{{Verdict: "TEST", Measures: []evalplane.Measure{{Name: "x", Value: 1}}}}, nil
}

func TestHistoricalModelNeverShownAsDeployed(t *testing.T) {
	for _, c := range []struct {
		l    evalplane.ModelLineage
		want error
	}{
		{evalplane.ModelLineage{ModelID: "iforest-hist", Status: evalplane.LineageHistorical}, nil},
		{evalplane.ModelLineage{ModelID: "iforest-hist", Status: evalplane.LineageDeployed}, evalplane.ErrDeploymentUnverified},
		{evalplane.ModelLineage{ModelID: "iforest-hist", Status: evalplane.LineageDeployed,
			Deployment: &evalplane.DeploymentEvidence{Environment: "claimed"}}, evalplane.ErrDeploymentUnverified},
	} {
		if err := evalplane.ValidateLineage(c.l); !errors.Is(err, c.want) && !(c.want == nil && err == nil) {
			t.Errorf("%+v: %v", c.l, err)
		}
	}
	if evalplane.ValidateLineage(evalplane.ModelLineage{Status: "LIVE"}) == nil {
		t.Error("unknown lineage status accepted")
	}

	f := setup(t, catalogue)
	f.eval.SetFutureSources(lineageOf{{ModelID: "iforest-hist", Status: evalplane.LineageDeployed}}, scored{})
	_, b := testkit.Get(t, f.h, "/api/v1/evaluator/model-lineage", f.token)
	if !strings.Contains(string(b), evalplane.ReasonLineageUnverified) || strings.Contains(string(b), "iforest") {
		t.Fatalf("DEPLOYED claim: %s", b)
	}
	f.eval.SetFutureSources(lineageOf{{ModelID: "iforest-hist", Status: evalplane.LineageHistorical}}, scored{})
	_, b = testkit.Get(t, f.h, "/api/v1/evaluator/model-lineage", f.token)
	if !strings.Contains(string(b), evalplane.ReasonProducerNotVerified) || strings.Contains(string(b), "iforest") {
		t.Fatalf("historical lineage served without a verified producer: %s", b)
	}
	for _, c := range evalplane.EvaluationCapabilities {
		_, b := testkit.Get(t, f.h, "/api/v1/evaluator/"+c.Route, f.token)
		if !strings.Contains(string(b), evalplane.ReasonProducerNotVerified) || strings.Contains(string(b), "TEST") {
			t.Errorf("%s: %s", c.Route, b)
		}
		testkit.ValidateSchema(t, "EnvValueFree", b)
	}
}
