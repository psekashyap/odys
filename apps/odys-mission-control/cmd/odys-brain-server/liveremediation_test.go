package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TestLiveRemediationRoutesConform: the approvals and live-episode routes,
// through the hardened brain-server handler, answer LIVE in the shape
// openapi.yaml declares, accept an approval POST from the same origin, and
// answer UNAVAILABLE NOT_CONFIGURED without --approvals/--connector-state.
func TestLiveRemediationRoutesConform(t *testing.T) {
	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(store, nil, httpx.DefaultLimits, testkit.Hosts)
	for _, p := range []string{"/api/v1/brain/odys/approvals", "/api/v1/brain/odys/live-episode"} {
		schema := map[bool]string{true: "EnvODYSApprovals", false: "EnvODYSLiveEpisode"}[p == "/api/v1/brain/odys/approvals"]
		if e := getODYS(t, h, p, schema); e.State != "UNAVAILABLE" {
			t.Fatalf("%s unconfigured: %s", p, e.State)
		}
	}

	root, state := t.TempDir(), t.TempDir()
	journal, err := os.ReadFile(filepath.Join("..", "..", "internal", "brainplane", "testdata", "connector-journal", "AUDIT.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "AUDIT.jsonl"), journal, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("conform"))
	hash := hex.EncodeToString(sum[:])
	now := time.Now().UTC().Truncate(time.Second)
	req, _ := json.MarshalIndent(map[string]any{"schema": brainplane.ApprovalRequestSchema, "decision_hash": hash, "round": 1,
		"requested_at": now.Format(time.RFC3339), "expires_at": now.Add(10 * time.Minute).Format(time.RFC3339), "ttl_s": 600,
		"decision_id": "dec-0002", "episode": "ep2", "incident": "inc-2", "action": map[string]any{"type": "rollback", "params": map[string]any{}},
		"target": map[string]any{"namespace": "arena-ep2", "workload": map[string]any{"kind": "deployment", "name": "checkout"}}, "tier": "HIGH",
		"evidence_ref": nil, "summary": "rollback on arena-ep2/deployment/checkout"}, "", " ")
	if err := os.MkdirAll(filepath.Join(root, hash), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, hash, "REQUEST-0001.json"), append(req, '\n'), 0o444); err != nil {
		t.Fatal(err)
	}
	lr, err := brainplane.NewLiveRemediation(brainplane.LiveRemediationConfig{ApprovalsDir: root, ConnectorState: state, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	store.SetLiveRemediation(lr)

	a := getODYS(t, h, "/api/v1/brain/odys/approvals", "EnvODYSApprovals")
	var set brainplane.ApprovalSet
	if err := json.Unmarshal(a.Data, &set); err != nil || a.State != "LIVE" || a.Source.Kind != "LIVE_JOURNAL" || len(set.Pending) != 1 ||
		set.Pending[0].Target != "arena-ep2/deployment/checkout" {
		t.Fatalf("approvals %s %+v %v", a.State, set, err)
	}
	l := getODYS(t, h, "/api/v1/brain/odys/live-episode?episode=ep2", "EnvODYSLiveEpisode")
	var live brainplane.LiveRemediationSet
	if err := json.Unmarshal(l.Data, &live); err != nil || l.State != "LIVE" || live.PendingApprovals != 1 || len(live.Decisions) != 1 ||
		live.Decisions[0].Status != "BLOCKED" {
		t.Fatalf("live episode %s %+v %v", l.State, live, err)
	}

	path := fmt.Sprintf("/api/v1/brain/odys/approvals/%s/approve", hash)
	code, body := testkit.Do(t, h, "POST", path, "", []byte(`{"reason":"checked"}`))
	if code != 200 {
		t.Fatalf("approve: %d %s", code, body)
	}
	testkit.ValidateSchema(t, "EnvODYSApprovalDecision", body)
	code, body = testkit.Do(t, h, "POST", path, "", []byte(`{}`))
	if code != 409 {
		t.Fatalf("a second decision: %d %s", code, body)
	}
	testkit.ValidateSchema(t, "Error", body)
	// the operator surface and any other POST stay refused
	if code, _ := testkit.Do(t, h, "POST", "/api/v1/brain/odys/approvals", "", []byte(`{}`)); code != 405 {
		t.Fatalf("POST on the listing: %d", code)
	}
}

// TestLiveRemediationFlagsMustNameDirectories: the flags
// name directories on this host; a relative or absent one is refused.
func TestLiveRemediationFlagsMustNameDirectories(t *testing.T) {
	for _, args := range [][]string{{"--approvals", "relative/dir"}, {"--connector-state", filepath.Join(t.TempDir(), "absent")}} {
		err := run(append([]string{"--bundle", testkit.Bundle(t, synth.Default), "--allow-synthetic", "--addr", "127.0.0.1:0"}, args...), &discard{})
		if err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}

// TestApprovalsDefaultToTheOneRoot: without --approvals the server reads
// ODYS_APPROVALS_DIR, the root governance and the connector Engine use (a
// relative one is refused like the flag).
func TestApprovalsDefaultToTheOneRoot(t *testing.T) {
	t.Setenv(approvalsRootEnv, "relative/dir")
	err := run([]string{"--bundle", testkit.Bundle(t, synth.Default), "--allow-synthetic", "--addr", "127.0.0.1:0"}, &discard{})
	if err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("ODYS_APPROVALS_DIR not used as the approvals root: %v", err)
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
