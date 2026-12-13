package crashmatrix

import (
	"errors"
	"strings"
	"sync"
)

var errCrashed = errors.New("crashmatrix: process crashed")

// crashPlan numbers every externally visible effect of one process. The
// process dies immediately before effect `at` (0 = never), or immediately
// before the first effect that follows an effect whose description starts
// with afterPrefix. A dead process performs no further effect and no read.
//
// "Crash after effect k" is the same external state as "crash before effect
// k+1", so crashing before each of 1..N+1 covers every crash point of an
// N-effect run.
type crashPlan struct {
	mu          sync.Mutex
	at          int
	afterPrefix string
	armed       bool
	n           int
	dead        bool
	trace       []string
}

func newPlan(at int) *crashPlan { return &crashPlan{at: at} }

func crashAfter(prefix string) *crashPlan { return &crashPlan{afterPrefix: prefix} }

func (p *crashPlan) effect(desc string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.dead {
		return errCrashed
	}
	p.n++
	if p.n == p.at || p.armed {
		p.dead = true
		p.trace = append(p.trace, "CRASH before "+desc)

		return errCrashed
	}
	p.trace = append(p.trace, desc)
	if p.afterPrefix != "" && strings.HasPrefix(desc, p.afterPrefix) {
		p.armed = true
	}

	return nil
}

// kill ends the process now, outside the effect numbering.
func (p *crashPlan) kill(why string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.dead {
		p.dead = true
		p.n++
		p.trace = append(p.trace, "CRASH "+why)
	}
}

func (p *crashPlan) alive() error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.dead {
		return errCrashed
	}

	return nil
}

// effects is the number of effects the process actually performed.
func (p *crashPlan) effects() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.dead {
		return p.n - 1
	}

	return p.n
}

func (p *crashPlan) isDead() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.dead
}

func (p *crashPlan) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return strings.Join(p.trace, "\n  ")
}
