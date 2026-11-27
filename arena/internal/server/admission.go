package server

import (
	"fmt"
	"sync"
	"sync/atomic"
)

type AdmissionMode uint8

const (
	AdmissionNormal AdmissionMode = iota
	AdmissionDegraded
	AdmissionShed
)

type AdmissionController struct {
	maxConcurrent int64
	shedLoadAbove float64
	graceful      bool
	inflight      atomic.Int64
}

type Admission struct {
	controller  *AdmissionController
	mode        AdmissionMode
	inflight    int64
	utilisation float64
	once        sync.Once
}

func NewAdmissionController(
	maxConcurrent int,
	shedLoadAbove float64,
	graceful bool,
) (*AdmissionController, error) {
	if maxConcurrent <= 0 {
		return nil, fmt.Errorf("max concurrent must be > 0")
	}
	if shedLoadAbove <= 0 || shedLoadAbove > 1 {
		return nil, fmt.Errorf("shed load threshold must be > 0 and <= 1")
	}

	return &AdmissionController{
		maxConcurrent: int64(maxConcurrent),
		shedLoadAbove: shedLoadAbove,
		graceful:      graceful,
	}, nil
}

// Admit intentionally increments inflight before applying policy because the
// frozen Day 3 request order is:
//
//	increment inflight
//	-> apply load policy
//
// Therefore inflight >= max_concurrent is always shed, including the request
// that raises inflight exactly to max_concurrent.
func (c *AdmissionController) Admit() *Admission {
	current := c.inflight.Add(1)
	utilisation := float64(current) / float64(c.maxConcurrent)

	mode := AdmissionNormal

	switch {
	case current >= c.maxConcurrent:
		mode = AdmissionShed
	case utilisation >= c.shedLoadAbove && c.graceful:
		mode = AdmissionDegraded
	case utilisation >= c.shedLoadAbove:
		mode = AdmissionShed
	}

	return &Admission{
		controller:  c,
		mode:        mode,
		inflight:    current,
		utilisation: utilisation,
	}
}

func (a *Admission) Mode() AdmissionMode {
	return a.mode
}

func (a *Admission) Inflight() int64 {
	return a.inflight
}

func (a *Admission) Utilisation() float64 {
	return a.utilisation
}

func (a *Admission) SkipOptional() bool {
	return a.mode == AdmissionDegraded
}

func (a *Admission) Release() {
	if a == nil || a.controller == nil {
		return
	}

	a.once.Do(func() {
		a.controller.inflight.Add(-1)
	})
}

func (c *AdmissionController) Inflight() int64 {
	return c.inflight.Load()
}
