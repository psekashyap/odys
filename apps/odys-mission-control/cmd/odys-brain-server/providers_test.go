package main

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// eager is a TEST provider that claims data for every capability. No
// producer is authorized in v1, so none of it may ever be served.
type eager struct{}

func items[T any](n int) providers.Result[T] { return providers.Result[T]{Items: make([]T, n)} }

func (eager) Models(context.Context) providers.Result[providers.ModelDescriptor] {
	return items[providers.ModelDescriptor](3)
}
func (eager) Health(context.Context, providers.Query) providers.Result[providers.ModelHealth] {
	return items[providers.ModelHealth](3)
}
func (eager) Telemetry(context.Context, providers.Query) providers.Result[providers.InferenceTelemetry] {
	return items[providers.InferenceTelemetry](3)
}
func (eager) Detections(context.Context, providers.Query) providers.Result[providers.InferenceRecord] {
	return items[providers.InferenceRecord](3)
}
func (eager) ScoreDistributions(context.Context, providers.Query) providers.Result[providers.ScoreDistribution] {
	return items[providers.ScoreDistribution](3)
}
func (eager) Incidents(context.Context, providers.Query) providers.Result[providers.Incident] {
	return items[providers.Incident](3)
}
func (eager) Clusters(context.Context, providers.Query) providers.Result[providers.IncidentCluster] {
	return items[providers.IncidentCluster](3)
}
func (eager) Hypotheses(context.Context, providers.Query) providers.Result[providers.RCAHypothesis] {
	return items[providers.RCAHypothesis](3)
}
func (eager) Explanations(context.Context, providers.Query) providers.Result[providers.Explanation] {
	return items[providers.Explanation](3)
}
func (eager) Decisions(context.Context, providers.Query) providers.Result[providers.Decision] {
	return items[providers.Decision](3)
}
func (eager) PolicyEvaluations(context.Context, providers.Query) providers.Result[providers.PolicyEvaluation] {
	return items[providers.PolicyEvaluation](3)
}
func (eager) Budgets(context.Context, providers.Query) providers.Result[providers.SafetyBudget] {
	return items[providers.SafetyBudget](3)
}
func (eager) Approvals(context.Context, providers.Query) providers.Result[providers.Approval] {
	return items[providers.Approval](3)
}
func (eager) Recoveries(context.Context, providers.Query) providers.Result[providers.RecoveryObservation] {
	return items[providers.RecoveryObservation](3)
}

func TestProviderDataIsNeverServedInV1(t *testing.T) {
	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	e := eager{}
	store.SetProviders(providers.Registry{Models: e, Health: e, Detections: e, Incidents: e, RCA: e, Explanation: e, Decisions: e, Safety: e})
	h := Handler(store, nil, httpx.DefaultLimits, testkit.Hosts)
	digit := regexp.MustCompile(`[0-9]`)
	for _, c := range brainplane.Capabilities {
		code, b := testkit.Get(t, h, "/api/v1/brain/"+c.Route, "")
		body := strings.ReplaceAll(string(b), "odys.api.v1", "")
		if code != 200 || !strings.Contains(body, `"UNAVAILABLE"`) || !strings.Contains(body, brainplane.ReasonProducerNotVerified) || digit.MatchString(body) {
			t.Errorf("%s: %d %s", c.Route, code, b)
		}
		testkit.ValidateSchema(t, "EnvValueFree", b)
	}
}

func TestDefaultCapabilitiesUnchanged(t *testing.T) {
	h := open(t, synth.Default)
	for _, c := range brainplane.Capabilities {
		_, b := testkit.Get(t, h, "/api/v1/brain/"+c.Route, "")
		want := `{"api_version":"odys.api.v1","state":"NOT_IMPLEMENTED","contract_ref":"` + c.Contract + `","source":{"kind":"NONE"},"data":null}`
		if strings.TrimSpace(string(b)) != want {
			t.Errorf("%s changed: %s", c.Route, b)
		}
	}
}
