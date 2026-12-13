package liveenv

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/tracesink"
)

// TestNoPrivilegedIdentityReachesTheBrainFromTheLiveCollection is hostile:
// every privileged string the live environment holds is planted somewhere a
// careless collector would copy it through, and none of it may appear in the
// Brain-visible bytes.
func TestNoPrivilegedIdentityReachesTheBrainFromTheLiveCollection(t *testing.T) {
	t.Parallel()

	const (
		bundleSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		truthSHA  = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		namespace = "arena-ep-leak-probe"
		datastore = "orders-db-primary"
		password  = "hunter2"
		faultID   = "F-POD-CRASH"
	)

	s := healthySession()
	s.identity.WorldBundleSHA256 = bundleSHA
	s.identity.WorldTruthSHA256 = truthSHA
	s.identity.Namespace = namespace

	// A metric series carrying scrape-added and privileged labels. The pod
	// label uses a distinctive value: the Kubernetes plane legitimately
	// carries an arena-owned pod's own name, so reusing it here would make
	// the check ambiguous.
	s.metrics.Series = append(s.metrics.Series, liveworld.EpisodeMetricSeries{
		Labels: map[string]string{
			"__name__":  "datastore_ops_total",
			"service":   "svc-001",
			"kind":      "postgres",
			"op":        "query",
			"namespace": namespace,
			"pod":       "scrape-pod-label-must-not-appear",
			"instance":  "10.1.2.3:9090",
			"fault_id":  faultID,
			"target":    datastore,
		},
		Samples: []liveworld.EpisodeMetricSample{{Timestamp: fmt.Sprintf("%d", base.Add(time.Minute).Unix()), Value: "3"}},
	})

	// A log line carrying real dependency identity and a credential.
	s.logs.Lines = append(s.logs.Lines, fmt.Sprintf(
		`{"event":"datastore_op","service":"svc-001","time":%q,"datastore_slot":"d0","kind":"postgres","op":"query",`+
			`"target":%q,"dsn":"postgres://arena:%s@%s:5432/orders","fault_id":%q,"namespace":%q}`,
		base.Add(time.Minute).Format(time.RFC3339Nano), datastore, password, datastore, faultID, namespace))

	// A span carrying a status message, an event and privileged attributes.
	s.spans.Spans = append(s.spans.Spans, tracesink.Span{
		TraceID:       hex('3', 32),
		SpanID:        hex('4', 16),
		Name:          "datastore query",
		Kind:          "SPAN_KIND_CLIENT",
		Start:         base.Add(time.Minute),
		End:           base.Add(time.Minute + time.Millisecond),
		StatusCode:    "STATUS_CODE_ERROR",
		StatusMessage: "dial postgres://arena:" + password + "@" + datastore,
		Events:        []string{"retry " + password},
		Resource:      map[string]string{"service.name": "svc-001", "k8s.namespace.name": namespace},
		Attributes: map[string]tracesink.AttrValue{
			"arena.datastore.slot": {Str: strPtr("d0")},
			"db.operation.name":    {Str: strPtr("query")},
			"server.address":       {Str: strPtr(datastore)},
			"arena.fault.id":       {Str: strPtr(faultID)},
		},
	})

	in, err := newEnv(t, s).Collect(context.Background(), window())
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	in.Window = window()

	view, err := brainview.Build(in)
	if err != nil {
		t.Fatalf("brainview build: %v", err)
	}
	encoded, err := brainview.Marshal(view)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(encoded)

	for name, forbidden := range map[string]string{
		"world bundle digest":     bundleSHA,
		"world truth digest":      truthSHA,
		"episode namespace":       namespace,
		"real datastore identity": datastore,
		"credential":              password,
		"fault identity":          faultID,
		"scrape pod label":        "scrape-pod-label-must-not-appear",
		"scrape instance label":   "10.1.2.3",
		"span status message":     "dial postgres",
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("the Brain-visible view leaked the %s (%q)", name, forbidden)
		}
	}

	// The projection is still substantive, so the absence above is not
	// merely an empty view.
	if len(view.Logs) == 0 || len(view.Metrics) == 0 || len(view.Traces) == 0 {
		t.Fatalf("the view is empty (logs %d metrics %d traces %d); the leak check would be vacuous",
			len(view.Logs), len(view.Metrics), len(view.Traces))
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &probe); err != nil {
		t.Fatalf("the Brain-visible view is not JSON: %v", err)
	}
}

func strPtr(s string) *string { return &s }

// TestTheEnvironmentCannotNameAnEvaluatorOrPlanType pins the boundary in
// source: the collection half of the environment must not be able to see a
// fault spec, control-state record, evaluator truth or episode plan, so
// none of them can be copied into collector material by accident.
func TestTheEnvironmentCannotNameAnEvaluatorOrPlanType(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "collect.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse collect.go: %v", err)
	}
	for _, spec := range file.Imports {
		path := strings.Trim(spec.Path.Value, `"`)
		for _, banned := range []string{
			"internal/evaluator",
			"internal/episode\"",
			"internal/fault/controlstate",
			"internal/config",
		} {
			if strings.HasSuffix(path+`"`, banned) || strings.HasSuffix(path, strings.TrimSuffix(banned, `"`)) {
				t.Errorf("the collection half imports %q", path)
			}
		}
	}
	if _, err := os.Stat("collect.go"); err != nil {
		t.Fatalf("collect.go is gone; the pin is vacuous: %v", err)
	}

	// The projection itself must remain brainview's.
	raw, err := os.ReadFile("collect.go")
	if err != nil {
		t.Fatalf("read collect.go: %v", err)
	}
	if !strings.Contains(string(raw), "brainview.RawKubernetesObject") {
		t.Error("the Kubernetes plane is no longer handed over as raw brainview input")
	}
	var found bool
	ast.Inspect(file, func(n ast.Node) bool { found = true; return false })
	_ = found
}
