package synth

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
)

// Stress is the streaming LABELLED SYNTHETIC performance fixture: the same
// world and load model as the other fixtures, with traces generated one
// capture step at a time and written straight to their destination (a
// chunked Brain bundle, or an arena BrainView file inside a synthetic
// evidence tree), so generating a 1 GiB-class view never holds it. Every
// request logs; only SampleRatio of the traces record their spans, as with
// head-sampled tracing. Never scientific.
type Stress struct {
	Name          string
	Seed          uint64
	Services      int
	TracesPerStep int
	SampleRatio   float64
}

// StressOptions: 200 services, about 100k log records and 50k spans per
// episode.
var StressOptions = Stress{Name: "stress-v1", Seed: 0x57E5, Services: 199, TracesPerStep: 75, SampleRatio: 0.5}

func (s Stress) options() Options {
	return Options{Seed: s.Seed, Services: s.Services, TracesPerStep: 0, Name: s.Name}
}

// traceStream receives one capture step at a time: its log records in
// time order and every recorded span, traces in ascending id order.
type traceStream struct {
	logs func([]brainplane.LogRecord) error
	span func(brainplane.Span) error
}

// streamTraces generates episode slot's traces step by step. Trace ids
// carry an increasing prefix so traces arrive in id order (arena's span
// order) without sorting the episode.
func streamTraces(w world, sim [][]load, s Stress, slot int, out traceStream) error {
	r := rand.New(rand.NewPCG(s.Seed+uint64(slot+1)*7919, 0x57E55))
	traceN, reqSeq := 0, 0
	var pending []brainplane.LogRecord
	flush := func(before float64) error {
		sort.SliceStable(pending, func(i, j int) bool { return pending[i].TS < pending[j].TS })
		cut := sort.Search(len(pending), func(i int) bool { return pending[i].TS >= before })
		if err := out.logs(pending[:cut]); err != nil {
			return err
		}
		pending = append([]brainplane.LogRecord{}, pending[cut:]...)

		return nil
	}
	for b := 0; b < len(sim)-1; b++ {
		for k := 0; k < s.TracesPerStep; k++ {
			start := float64(b)*stepS + r.Float64()*(stepS-2)
			traceN++
			trace := fmt.Sprintf("%08x", traceN) + hexID(r, 12)
			reqSeq++
			req := fmt.Sprintf("req-%x-%x", b+1, reqSeq)
			sampled := r.Float64() < s.SampleRatio
			var spans []brainplane.Span
			genTrace(w, sim, b, start, trace, req, r, traceSink{
				span: func(sp brainplane.Span) {
					if sampled {
						spans = append(spans, sp)
					}
				},
				log: func(l brainplane.LogRecord) { pending = append(pending, l) }})
			sort.Slice(spans, func(i, j int) bool {
				if spans[i].StartS != spans[j].StartS {
					return spans[i].StartS < spans[j].StartS
				}

				return spans[i].SpanID < spans[j].SpanID
			})
			for _, sp := range spans {
				if err := out.span(sp); err != nil {
					return err
				}
			}
		}
		// later steps only log at or after the next step's start
		if err := flush(float64(b+1) * stepS); err != nil {
			return err
		}
	}

	return flush(windowS + 1)
}

// WriteStressBundle writes the stress fixture as a sealed SYNTHETIC_TEST
// bundle, each episode streamed into the chunked format.
func WriteStressBundle(dir string, s Stress) (string, error) {
	eps, man, w, sims := generate(s.options())
	bw, err := bundle.NewWriter(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Clean(dir)), 0o755); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(filepath.Clean(dir)), "."+filepath.Base(dir)+".staging-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	ids := make([]string, 0, len(eps))
	for i, e := range eps {
		// the origin digest stands for the view this fixture was generated
		// from: the episode's identity and generator parameters
		e.Brain.Origin = brainplane.Origin{Kind: "SYNTHETIC_FIXTURE", BrainViewSchema: brainplane.BrainViewSchema,
			BrainViewSHA256: bundle.SHA256Hex([]byte(fmt.Sprintf("odys-stress/%s/%d/%+v", e.Brain.EpisodeID, i, s)))}
		err := addEpisode(bw, stage, e.Brain.EpisodeID, func(d string) ([]brainplane.WrittenFile, error) {
			ew, err := brainplane.NewEpisodeWriter(d, e.Brain.Window, e.Brain.Completeness)
			if err != nil {
				return nil, err
			}
			err = streamTraces(w, sims[i], s, i, traceStream{
				logs: func(ls []brainplane.LogRecord) error {
					for _, l := range ls {
						if err := ew.Log(l); err != nil {
							return err
						}
					}

					return nil
				},
				span: ew.Span})
			if err != nil {
				return nil, err
			}
			for _, m := range e.Brain.Metrics {
				if err := ew.Metric(m); err != nil {
					return nil, err
				}
			}
			for _, p := range e.Brain.Kubernetes.Pods {
				if err := ew.Pod(p); err != nil {
					return nil, err
				}
			}
			for _, d := range e.Brain.Kubernetes.Deployments {
				if err := ew.Deployment(d); err != nil {
					return nil, err
				}
			}
			for _, ev := range e.Brain.Kubernetes.Events {
				if err := ew.Event(ev); err != nil {
					return nil, err
				}
			}

			return ew.Finish(e.Brain.EpisodeID, e.Brain.Origin)
		})
		if err != nil {
			return "", err
		}
		if err := bw.AddJSON(bundle.PartitionEvaluator, "episodes/"+e.Eval.EpisodeID+".json", e.Eval); err != nil {
			return "", err
		}
		ids = append(ids, e.Brain.EpisodeID)
	}
	sort.Strings(ids)
	if err := bw.AddJSON(bundle.PartitionBrain, "BRAIN-MANIFEST.json", bundle.BrainManifest{Schema: bundle.BrainManifestSchema, Synthetic: true, Episodes: ids}); err != nil {
		return "", err
	}
	if err := bw.AddJSON(bundle.PartitionEvaluator, "EVAL-MANIFEST.json", man); err != nil {
		return "", err
	}

	return bw.Seal(bundle.KindSyntheticTest, "odys-synth "+s.Name)
}

// WriteStressEvidence writes a LABELLED SYNTHETIC Day 9-layout evidence
// tree whose archives carry the stress fixture's BrainViews, each streamed
// to disk in canonical arena order and compressed from there. It feeds the
// exporter memory measurements (testsrc/measure).
func WriteStressEvidence(dir string, s Stress) (Evidence, error) {
	o := s.options()
	eps, man, w, sims := generate(o)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Evidence{}, err
	}
	scratch, err := os.MkdirTemp(filepath.Dir(filepath.Clean(dir)), ".odys-stress-")
	if err != nil {
		return Evidence{}, err
	}
	defer os.RemoveAll(scratch)

	return writeEvidence(dir, o, eps, man, func(i int, e Episode, start time.Time) (string, error) {
		p := filepath.Join(scratch, fmt.Sprintf("brainview-%d.json", i))
		return p, writeStressView(p, scratch, e.Brain, w, sims[i], s, i, start)
	})
}

// writeStressView streams one arena.brainview.v1 view: logs as each step
// completes, metric series, then the spans (spilled meanwhile, since the
// view encodes every log before any span), then Kubernetes status.
func writeStressView(p, scratch string, ep brainplane.Episode, w world, sim [][]load, s Stress, slot int, start time.Time) (err error) {
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	bw := bufio.NewWriterSize(f, 1<<20)
	shape := arenaView(ep, start)
	metrics, kube := brainplane.CanonicalArenaParts(shape)
	aw := brainplane.NewArenaViewWriter(bw, brainplane.BrainViewSchema, shape.Window, shape.Completeness)

	spill, err := os.CreateTemp(scratch, ".spans-*")
	if err != nil {
		return err
	}
	defer os.Remove(spill.Name())
	defer spill.Close()
	sw := bufio.NewWriterSize(spill, 1<<20)
	senc := json.NewEncoder(sw)
	err = streamTraces(w, sim, s, slot, traceStream{
		logs: func(ls []brainplane.LogRecord) error {
			seg := make([]brainplane.ArenaLogRecord, len(ls))
			for i, l := range ls {
				seg[i] = arenaLog(l, start)
			}
			brainplane.SortArenaLogs(seg)
			for _, l := range seg {
				if err := aw.Log(l); err != nil {
					return err
				}
			}

			return nil
		},
		span: func(sp brainplane.Span) error { return senc.Encode(arenaSpan(sp, start)) }})
	if err != nil {
		return err
	}
	for _, m := range metrics {
		if err := aw.Metric(m); err != nil {
			return err
		}
	}
	if err := sw.Flush(); err != nil {
		return err
	}
	if _, err := spill.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dec := json.NewDecoder(bufio.NewReaderSize(spill, 1<<20))
	for {
		var sp brainplane.ArenaSpan
		if err := dec.Decode(&sp); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		if err := aw.Span(sp); err != nil {
			return err
		}
	}
	for _, x := range kube.Pods {
		if err := aw.Pod(x); err != nil {
			return err
		}
	}
	for _, x := range kube.Deployments {
		if err := aw.Deployment(x); err != nil {
			return err
		}
	}
	for _, x := range kube.Events {
		if err := aw.Event(x); err != nil {
			return err
		}
	}
	if err := aw.Close(); err != nil {
		return err
	}

	return bw.Flush()
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}
