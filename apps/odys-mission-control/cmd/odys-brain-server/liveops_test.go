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

// TestLiveOperationsRouteConforms: the operational records of governed LIVE
// decisions (the odysrec TEST FIXTURE, made over test doubles) are served
// LIVE_NOT_VERIFIED, conform to openapi.yaml, and the route answers
// NOT_CONFIGURED without --live-operations.
func TestLiveOperationsRouteConforms(t *testing.T) {
	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(store, nil, httpx.DefaultLimits, testkit.Hosts)
	e := getODYS(t, h, "/api/v1/brain/odys/live-operations", "EnvODYSLiveOperations")
	if e.State != "UNAVAILABLE" {
		t.Fatalf("unconfigured: %s", e.State)
	}
	set, err := odysrec.LoadLiveOperations(filepath.Join("..", "..", "internal", "odysrec", "testdata", "liveops-test-fixture"))
	if err != nil {
		t.Fatal(err)
	}
	store.SetLiveOperations(&set)
	e = getODYS(t, h, "/api/v1/brain/odys/live-operations", "EnvODYSLiveOperations")
	var got providers.LiveOperationSet
	if err := json.Unmarshal(e.Data, &got); err != nil || e.State != "LIVE_NOT_VERIFIED" || e.Source.Schema != "odys.live-operation.v1" ||
		len(got.Operations) != 2 || len(got.Refusals) != 0 {
		t.Fatalf("%s %s %+v %v", e.State, e.Source.Schema, got, err)
	}
}
