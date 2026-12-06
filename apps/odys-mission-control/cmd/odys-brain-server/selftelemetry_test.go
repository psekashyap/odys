package main

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/odysrec"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

const selfTelemetryRoute = "/api/v1/brain/odys/self-telemetry"

// TestSelfTelemetryRouteConforms: ODYS's own telemetry (the odysrec TEST
// FIXTURE, made by the real producer over a synthetic run tree) is served in
// the data state the record states, conforms to openapi.yaml in each state,
// and the route answers NOT_CONFIGURED without --self-telemetry.
func TestSelfTelemetryRouteConforms(t *testing.T) {
	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(store, nil, httpx.DefaultLimits, testkit.Hosts)
	e := getODYS(t, h, selfTelemetryRoute, "EnvODYSSelfTelemetry")
	if e.State != "UNAVAILABLE" {
		t.Fatalf("unconfigured: %s", e.State)
	}
	rec, state, err := odysrec.LoadSelfTelemetry(filepath.Join("..", "..", "internal", "odysrec", "testdata", "self-telemetry-test-fixture"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ stated, served string }{
		{state, "SYNTHETIC"}, {"REPLAY", "REPLAY"}, {providers.DataStatedLive, "LIVE_NOT_VERIFIED"},
	} {
		store.SetSelfTelemetry(rec, c.stated)
		e = getODYS(t, h, selfTelemetryRoute, "EnvODYSSelfTelemetry")
		var got providers.SelfTelemetry
		if err := json.Unmarshal(e.Data, &got); err != nil || e.State != c.served || e.Source.Schema != "odys.self-telemetry.v1" ||
			e.Source.SHA256 != rec.FileSHA256 || len(got.Stages) != 11 || got.ContentSHA256 != rec.ContentSHA256 {
			t.Fatalf("%s: %s %s %v", c.stated, e.State, e.Source.Schema, err)
		}
		if e.State == "LIVE" {
			t.Fatal("self telemetry served LIVE")
		}
	}
	// an explicit empty record (a collect that read no episode) is an empty state, never REPLAY
	store.SetSelfTelemetry(rec, odysrec.SelfTelemetryEmpty)
	e = getODYS(t, h, selfTelemetryRoute, "EnvODYSSelfTelemetry")
	if e.State != "UNAVAILABLE" || e.ReasonCode != "NO_EPISODES" || string(e.Data) != "null" {
		t.Fatalf("empty record: %s %s %s", e.State, e.ReasonCode, e.Data)
	}
}
