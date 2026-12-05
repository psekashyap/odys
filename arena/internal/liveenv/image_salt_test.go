package liveenv

import (
	"bytes"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// Each environment (one episode) draws its own image salt, and every
// Kubernetes plane it hands to brainview carries that salt.
func TestEachEpisodeHasItsOwnImageSalt(t *testing.T) {
	a, err := New(Options{Session: healthySession(), Resolver: stubResolver{}, Clock: fastClock{}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(Options{Session: healthySession(), Resolver: stubResolver{}, Clock: fastClock{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.imageSalt) != imageSaltBytes || bytes.Equal(a.imageSalt, b.imageSalt) {
		t.Fatalf("salts %x and %x: want two distinct %d-byte salts", a.imageSalt, b.imageSalt, imageSaltBytes)
	}

	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	w := brainview.Window{Start: t0, End: t0.Add(time.Minute)}
	objs := []liveworld.EpisodeKubernetesObject{{ObservedAt: t0.Add(30 * time.Second), JSON: []byte(`{"kind":"Pod"}`)}}
	if in := kubernetesPlane(objs, w, nil, a.imageSalt); !bytes.Equal(in.ImageSalt, a.imageSalt) {
		t.Fatal("the Kubernetes plane lost the episode's image salt")
	}
}
