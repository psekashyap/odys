package oracle_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/oracle"
)

// requireOracle returns the oracle bin directory. Without one the parity
// tests are SKIPPED with a reason (never reported as passing), unless
// ODYS_REQUIRE_ORACLE=1, which the verify.sh gate sets.
func requireOracle(t *testing.T) string {
	t.Helper()
	bin := oracle.Bin()
	if bin == "" {
		if os.Getenv(oracle.EnvRequire) == "1" {
			t.Fatal("ODYS_REQUIRE_ORACLE=1 but ODYS_ORACLE_BIN is not set (run scripts/build-oracle.sh)")
		}
		t.Skip("SKIPPED: ODYS_ORACLE_BIN not set; build the pinned oracle with scripts/build-oracle.sh")
	}

	return bin
}

func at(s float64) time.Time { return archivetest.T0.Add(time.Duration(s * float64(time.Second))) }

func ip(v int) *int            { return &v }
func bp(v bool) *bool          { return &v }
func fp(v float64) *float64    { return &v }
func sp(id byte, n int) string { return strings.Repeat(string(id), n) }

// richEpisode exercises every BrainView record kind, closed-set "other"
// projections, ties broken by the JSON tie-break, HTML-sensitive bytes, a
// two-fault independent plan with BURST traffic and multi-target routes.
// Collections are given out of order on purpose: the bytes ODYS writes are
// accepted by arena only if ODYS's canonical order is arena's.
func richEpisode(id string) archive.Episode {
	v := archivetest.View()
	v.Logs = []brainplane.ArenaLogRecord{
		{At: at(30), Event: "datastore_op", Service: "svc-b", DatastoreSlot: "d0", DatastoreKind: "postgres", Op: "query", Outcome: "other", LatencyMS: fp(12.5)},
		{At: at(30), Event: "downstream_call", Service: "svc-b", CallSlot: "c10", Outcome: "timeout", Attempt: ip(2), Required: bp(true)},
		{At: at(30), Event: "downstream_call", Service: "svc-b", CallSlot: "c2", Outcome: "ok"},
		{At: at(2), Event: "request_complete", Service: "svc-a", Role: "front_door", Endpoint: "/api/v1/orders", Status: ip(503), Degraded: bp(true),
			RequestID: "req-1a-2b", TraceID: sp('2', 32), SpanID: sp('b', 16), OrderID: "0123abcd-4567", DecisionID: "89abcdef"},
		{At: at(2), Event: "queue_consume", Service: "svc-c", QueueSlot: "q1", EventID: sp('e', 32), Outcome: "success"},
	}
	v.Metrics = append([]brainplane.ArenaMetricSeries{
		{Name: "http_request_duration_seconds_bucket", Service: "svc-a", Endpoint: "/", BucketLE: "+Inf",
			Samples: []brainplane.ArenaSample{{At: at(15), Value: 4}, {At: at(0), Value: 0}}},
		{Name: "http_request_duration_seconds_bucket", Service: "svc-a", Endpoint: "/", BucketLE: "0.25",
			Samples: []brainplane.ArenaSample{{At: at(0), Value: 0}, {At: at(15), Value: 3}}},
		{Name: "datastore_ops_total", Service: "svc-b", DatastoreSlot: "d0", DatastoreKind: "other", Op: "query", Outcome: "success",
			Samples: []brainplane.ArenaSample{{At: at(45), Value: 9}, {At: at(15), Value: 2.5}}},
		{Name: "queue_poison_total", Service: "svc-c", QueueSlot: "q1", Reason: "handler_panic", Samples: []brainplane.ArenaSample{}},
		{Name: "inflight_requests", Service: "svc-a", Samples: []brainplane.ArenaSample{{At: at(60), Value: 1e-7}, {At: at(0), Value: 3}}},
	}, v.Metrics...)
	v.Traces = append(v.Traces,
		brainplane.ArenaSpan{TraceID: sp('2', 32), SpanID: sp('c', 16), ParentSpanID: sp('b', 16), Service: "svc-b", Name: "http client",
			Kind: "CLIENT", Start: at(2.01), End: at(70), Status: "ERROR", CallSlot: "c2", HTTPStatusCode: ip(504)},
		brainplane.ArenaSpan{TraceID: sp('2', 32), SpanID: sp('b', 16), Service: "svc-a", Name: "http POST /api/v1/orders",
			Kind: "SERVER", Start: at(2), End: at(2.5), Status: "ERROR", HTTPMethod: "POST", HTTPRoute: "/api/v1/orders", EndpointIndex: ip(0)},
		brainplane.ArenaSpan{TraceID: sp('3', 32), SpanID: sp('d', 16), Service: "svc-c", Name: "queue consume", Kind: "CONSUMER",
			Start: at(3), End: at(3.5), Status: "UNSET", QueueSlot: "q1", MessageID: sp('e', 32), ConsumerAttempt: ip(1), CacheHit: bp(false)},
		brainplane.ArenaSpan{TraceID: sp('3', 32), SpanID: sp('f', 16), Service: "svc-c", Name: "other", Kind: "other", Start: at(3), End: at(3.1), Status: "OK"},
	)
	v.Kubernetes.Events = []brainplane.ArenaKubernetesEvent{
		{At: at(40), Type: "Warning", Reason: "BackOff", ObjectKind: "Pod", ObjectName: "svc-b-7c9d5b6f4-x2x2x", Count: 3},
		{At: at(40), Type: "Normal", Reason: "other", ObjectKind: "Deployment", ObjectName: "svc-b", Count: 1},
	}
	v.Kubernetes.Pods = append(v.Kubernetes.Pods, brainplane.ArenaPodStatus{ObservedAt: at(0), Workload: "svc-b", Pod: "svc-b-7c9d5b6f4-x2x2x",
		Phase: "Running", Ready: bp(false), Containers: []brainplane.ContainerStatus{
			{Name: "sidecar", State: "waiting", StateReason: "CrashLoopBackOff", RestartCount: 4, LastTerminationReason: "OOMKilled", LastExitCode: ip(137)},
			{Name: "arena-node", Ready: true, State: "running"}}})
	tr := archivetest.Truth(id, true)
	tr.Traffic = arenafmt.TruthTraffic{Kind: "BURST", BaseRPS: 2.5, PeakRPS: 7.25, BurstDurationNS: int64(5 * time.Second), BurstPeriodNS: int64(20 * time.Second)}
	tr.Relationship = "independent"
	tr.Faults = append([]arenafmt.TruthFault{{FaultID: "F-PG-LOCK-CONTENTION", OffsetNS: int64(5 * time.Second), TTLNS: int64(30 * time.Second),
		Expected: "PERMITTED", Target: arenafmt.TruthTarget{Service: "svc-b", Slot: "d0", ProviderKind: "postgresql", ProviderRef: "postgresql/pg-a"},
		RecoveryMode: "EXTERNAL_LEASE_TTL", Params: []arenafmt.TruthParam{{Name: "lock_ms", Value: 900}, {Name: "holders", Value: 2}}}}, tr.Faults...)
	tr.SlotMappings = []arenafmt.TruthSlotMapping{
		{Service: "svc-b", Slots: []arenafmt.TruthSlotBinding{{Slot: "c10", Targets: []string{"svc-d"}}, {Slot: "r1", Targets: []string{"svc-c", "svc-a"}},
			{Slot: "c2", Targets: []string{"svc-c"}}, {Slot: "d0", Targets: []string{"postgresql/pg-a"}}}},
		{Service: "svc-a", Slots: []arenafmt.TruthSlotBinding{{Slot: "c0", Targets: []string{"svc-b"}}}},
	}

	return archive.Episode{ID: id, History: []string{"PLANNED", "TRUTH_SEALED", "OBSERVING", "ARCHIVED"}, Truth: tr, BrainView: v,
		Outcome: arenafmt.Outcome{Validity: "VALID",
			Faults: []arenafmt.OutcomeResult{
				{FaultID: "F-PG-LOCK-CONTENTION", Actuation: "APPLIED", Effect: "OBSERVED", Recovery: "RECOVERED",
					AppliedAt: at(5).Format(time.RFC3339Nano), RemovedAt: at(35).Format(time.RFC3339Nano)},
				{FaultID: "F-ERROR-RATE", Actuation: "APPLIED", Effect: "OBSERVED", Recovery: "RECOVERED", AppliedAt: at(20).Format(time.RFC3339Nano)}},
			Findings: []arenafmt.OutcomeFinding{{FaultID: "F-ERROR-RATE", Kind: "<late&removal>"}}},
		Observations: map[string][]byte{
			arenafmt.EntryObsLogs:     []byte("{\"lines\":[\"<raw & unescaped>\"]}"),
			arenafmt.EntryObsTraces:   bytes.Repeat([]byte("t"), 3000),
			arenafmt.EntryObsKubernet: []byte("[]"),
		}}
}

func compact(t *testing.T, raw json.RawMessage) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

func TestValidArchiveParity(t *testing.T) {
	bin := requireOracle(t)
	episodes := []archive.Episode{
		archivetest.Episode("odys-synthetic-e1", false),
		archivetest.Episode("odys-synthetic-e2", true),
		richEpisode("odys-synthetic-rich"),
	}
	for _, ep := range episodes {
		t.Run(ep.ID, func(t *testing.T) {
			src := t.TempDir()
			sha, err := archive.WriteEpisode(src, ep)
			if err != nil {
				t.Fatal(err)
			}
			before, _ := archivetest.TreeState(src)
			root, err := os.OpenRoot(src)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			obs := map[string]*bytes.Buffer{}
			v, err := archive.Open(root, ep.ID, archive.Options{Observation: func(m string) io.Writer {
				obs[m] = &bytes.Buffer{}

				return obs[m]
			}})
			if err != nil {
				t.Fatalf("ODYS refused a valid archive: %v", err)
			}

			scratch := t.TempDir()
			if err := oracle.ScratchCopy(src, scratch); err != nil {
				t.Fatal(err)
			}
			vr, err := oracle.Verify(bin, scratch, ep.ID)
			if err != nil || vr.Exit != 0 || !bytes.Contains(vr.Stdout, []byte("result: VERIFIED")) ||
				!bytes.Contains(vr.Stdout, []byte("archive_sha256: "+sha)) {
				t.Fatalf("episode-archive verify: exit %d %s %s", vr.Exit, vr.Stdout, vr.Stderr)
			}

			er, err := oracle.Inspect(bin, "evaluator", scratch, ep.ID)
			if err != nil || er.Exit != 0 {
				t.Fatalf("episode-inspect --evaluator: exit %d %s", er.Exit, er.Stderr)
			}
			var ev struct {
				Mode          string            `json:"mode"`
				EpisodeID     string            `json:"episode_id"`
				Meta          arenafmt.Meta     `json:"meta"`
				ArchiveSHA256 string            `json:"archive_sha256"`
				Manifest      arenafmt.Manifest `json:"manifest"`
				TruthSeal     string            `json:"truth_seal"`
				Truth         json.RawMessage   `json:"truth"`
				Outcome       json.RawMessage   `json:"outcome"`
				BrainView     json.RawMessage   `json:"brain_view"`
				Observations  map[string]string `json:"observations"`
			}
			dec := json.NewDecoder(bytes.NewReader(er.Stdout))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&ev); err != nil {
				t.Fatal(err)
			}
			if ev.Mode != "evaluator" || ev.EpisodeID != ep.ID || ev.ArchiveSHA256 != v.ArchiveSHA256 || ev.TruthSeal != v.TruthSeal {
				t.Fatalf("identity parity: oracle %s %s, ODYS %s %s", ev.ArchiveSHA256, ev.TruthSeal, v.ArchiveSHA256, v.TruthSeal)
			}
			for name, pair := range map[string][2][]byte{
				"truth":   {compact(t, ev.Truth), v.TruthBytes},
				"outcome": {compact(t, ev.Outcome), v.OutcomeBytes},
			} {
				if !bytes.Equal(pair[0], pair[1]) {
					t.Fatalf("%s bytes differ:\noracle %s\nODYS   %s", name, pair[0], pair[1])
				}
			}
			if arenafmt.SumHex(compact(t, ev.BrainView)) != v.BrainViewSHA256 {
				t.Fatal("evaluator-mode brain_view differs from the archived member")
			}
			if mb, _ := arenafmt.Marshal(ev.Manifest); !bytes.Equal(mb, v.ManifestBytes) {
				t.Fatalf("manifest parity:\n%s\n%s", mb, v.ManifestBytes)
			}
			if mb, _ := arenafmt.Marshal(ev.Meta); !bytes.Equal(mb, v.MetaBytes) {
				t.Fatal("meta parity")
			}
			if arenafmt.SealOf(v.TruthBytes) != ev.TruthSeal {
				t.Fatal("ODYS seal computation differs from the oracle's seal")
			}
			planes := map[string]string{"logs": arenafmt.EntryObsLogs, "metrics": arenafmt.EntryObsMetrics, "traces": arenafmt.EntryObsTraces, "kubernetes": arenafmt.EntryObsKubernet}
			for plane, member := range planes {
				b64, inOracle := ev.Observations[plane]
				got, inODYS := obs[member]
				if inOracle != inODYS {
					t.Fatalf("observation %s presence: oracle %v ODYS %v", plane, inOracle, inODYS)
				}
				if inOracle {
					raw, err := base64.StdEncoding.DecodeString(b64)
					if err != nil || !bytes.Equal(raw, got.Bytes()) {
						t.Fatalf("observation %s bytes differ", plane)
					}
				}
			}

			br, err := oracle.Inspect(bin, "brain-safe", scratch, ep.ID)
			if err != nil || br.Exit != 0 {
				t.Fatalf("episode-inspect --brain-safe: exit %d %s", br.Exit, br.Stderr)
			}
			var bs struct {
				Mode      string          `json:"mode"`
				EpisodeID string          `json:"episode_id"`
				BrainView json.RawMessage `json:"brain_view"`
			}
			if err := json.Unmarshal(br.Stdout, &bs); err != nil {
				t.Fatal(err)
			}
			obv := compact(t, bs.BrainView)
			if arenafmt.SumHex(obv) != v.BrainViewSHA256 || int64(len(obv)) != v.BrainViewSize {
				t.Fatal("brain-safe brain_view bytes differ from the archived member")
			}
			// the streaming path (no buffered oracle output) reaches the same digest
			var streamed oracle.FieldDigest
			sr, err := oracle.InspectStream(bin, "brain-safe", scratch, ep.ID, func(r io.Reader) error {
				var err error
				streamed, err = oracle.DigestField(r, "brain_view", nil)

				return err
			})
			if err != nil || sr.Exit != 0 || streamed.SHA256 != v.BrainViewSHA256 || streamed.Bytes != v.BrainViewSize {
				t.Fatalf("streamed brain_view digest %+v differs from the member %s: %v %d", streamed, v.BrainViewSHA256, err, sr.Exit)
			}
			// projection parity: the oracle's brain_view, streamed through
			// the same verifier and chunk projector, writes byte-identical
			// chunk files to the ODYS-verified member's projection
			sum := v.BrainViewSHA256
			project := func(feed func(w io.Writer) error) map[string]string {
				t.Helper()
				pr, pw := io.Pipe()
				proj := brainplane.NewArenaProjector(t.TempDir())
				done := make(chan error, 1)
				go func() {
					_, err := brainplane.VerifyArenaStream(pr, proj, brainplane.DefaultMaxElementBytes)
					pr.CloseWithError(err)
					done <- err
				}()
				pw.CloseWithError(feed(pw))
				if err := <-done; err != nil {
					t.Fatalf("stream projection: %v", err)
				}
				files, err := proj.Finish(sum, "SYNTHETIC_FIXTURE")
				if err != nil {
					t.Fatal(err)
				}
				out := map[string]string{}
				for _, f := range files {
					out[f.Name] = f.SHA256
				}

				return out
			}
			fromOracle := project(func(w io.Writer) error {
				_, err := oracle.InspectStream(bin, "brain-safe", scratch, ep.ID, func(r io.Reader) error {
					_, err := oracle.DigestField(r, "brain_view", w)

					return err
				})

				return err
			})
			member, err := brainplane.MarshalArenaView(v.BrainView)
			if err != nil {
				t.Fatal(err)
			}
			fromMember := project(func(w io.Writer) error { _, err := w.Write(member); return err })
			if len(fromMember) < 5 || !reflect.DeepEqual(fromOracle, fromMember) {
				t.Fatalf("projection parity: %d oracle chunk files vs %d", len(fromOracle), len(fromMember))
			}

			if after, _ := archivetest.TreeState(src); after != before {
				t.Fatal("source tree changed during parity (oracle must only touch the scratch copy)")
			}
		})
	}
}

// parityRow is one line of the invalid-archive parity report.
type parityRow struct {
	Case        string `json:"case"`
	ODYS        string `json:"odys_category"`
	ODYSCode    string `json:"odys_code"`
	OracleCode  string `json:"oracle_code"`
	OracleClass string `json:"oracle_category"`
	Verdict     string `json:"verdict"`
}

func TestInvalidArchiveParity(t *testing.T) {
	bin := requireOracle(t)
	cases, err := archivetest.Cases()
	if err != nil {
		t.Fatal(err)
	}
	var rows []parityRow
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			src := t.TempDir()
			if err := c.Install(src); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(src)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			_, odysErr := archive.Open(root, c.ReadID(), archive.Options{Limits: c.Limits})
			e, _ := odysErr.(*archive.Error)
			if e == nil {
				t.Fatalf("ODYS accepted hostile case: %v", odysErr)
			}
			scratch := t.TempDir()
			if err := oracle.ScratchCopy(src, scratch); err != nil {
				t.Fatal(err)
			}
			vr, err := oracle.Verify(bin, scratch, c.ReadID())
			if err != nil {
				t.Fatal(err)
			}
			row := parityRow{Case: c.Name, ODYS: string(e.Category), ODYSCode: e.Code, OracleCode: vr.Code(), OracleClass: string(vr.Category())}
			if vr.Exit == 0 {
				row.OracleCode, row.OracleClass = "VERIFIED", "VERIFIED"
			}
			switch {
			case e.Category == archive.CatResourceLimit:
				// CP6-valid input beyond an ODYS budget: arena admits it
				if vr.Exit != 0 {
					t.Fatalf("RESOURCE_LIMIT case: oracle refused (%s); the input is not CP6-valid", vr.Code())
				}
				row.Verdict = "EXPECTED_DIVERGENCE: ODYS budget refusal, arena VERIFIED"
			case vr.Exit == 0:
				t.Fatalf("oracle accepted a case ODYS refused as %s", e.Category)
			case vr.Category() != e.Category:
				t.Fatalf("category mismatch: ODYS %s (%s), oracle %s (%s)", e.Category, e.Code, vr.Category(), vr.Code())
			default:
				row.Verdict = "MATCH"
			}
			rows = append(rows, row)
		})
	}
	if out := os.Getenv("ODYS_PARITY_REPORT"); out != "" && len(rows) == len(cases) {
		sort.Slice(rows, func(i, j int) bool { return rows[i].Case < rows[j].Case })
		b, _ := json.MarshalIndent(rows, "", "  ")
		if err := os.WriteFile(filepath.Clean(out), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
