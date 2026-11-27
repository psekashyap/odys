package queue

import (
	"sync"
)

// FakeKafkaFetchClient is an in-memory stand-in for the existing *kgo.Client's
// pause surface, for tests. It mirrors franz-go's documented semantics: topic
// pauses and partition pauses are independent, a call with no arguments only
// reads, and every mutating call is recorded. Quirk reproduces the franz-go
// v1.18.1 behaviour where ResumeFetchTopics cannot lift a topic pause while
// individual partitions of that topic are paused; Stuck ignores every resume.
type FakeKafkaFetchClient struct {
	Quirk bool
	Stuck bool

	mu     sync.Mutex
	topics map[string]bool
	parts  map[string]map[int32]bool
	calls  []string
}

var _ KafkaFetchClient = (*FakeKafkaFetchClient)(nil)

func NewFakeKafkaFetchClient() *FakeKafkaFetchClient {
	return &FakeKafkaFetchClient{topics: map[string]bool{}, parts: map[string]map[int32]bool{}}
}

// Calls returns every recorded call name ("read-topics", "PauseFetchTopics", ...).
func (c *FakeKafkaFetchClient) Calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]string(nil), c.calls...)
}

// Count returns how many times the named call was made.
func (c *FakeKafkaFetchClient) Count(name string) int {
	n := 0
	for _, s := range c.Calls() {
		if s == name {
			n++
		}
	}

	return n
}

// Mutations counts every non-read call.
func (c *FakeKafkaFetchClient) Mutations() int {
	n := 0
	for _, s := range c.Calls() {
		if len(s) < 4 || s[:4] != "read" {
			n++
		}
	}

	return n
}

func (c *FakeKafkaFetchClient) PauseFetchTopics(topics ...string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(topics) == 0 {
		c.calls = append(c.calls, "read-topics")
	} else {
		c.calls = append(c.calls, "PauseFetchTopics")
		for _, t := range topics {
			c.topics[t] = true
		}
	}
	var out []string
	for t := range c.topics {
		out = append(out, t)
	}

	return out
}

func (c *FakeKafkaFetchClient) PauseFetchPartitions(tp map[string][]int32) map[string][]int32 {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(tp) == 0 {
		c.calls = append(c.calls, "read-partitions")
	} else {
		c.calls = append(c.calls, "PauseFetchPartitions")
		for t, ps := range tp {
			if c.parts[t] == nil {
				c.parts[t] = map[int32]bool{}
			}
			for _, p := range ps {
				c.parts[t][p] = true
			}
		}
	}
	out := map[string][]int32{}
	for t, m := range c.parts {
		for p := range m {
			out[t] = append(out[t], p)
		}
	}

	return out
}

func (c *FakeKafkaFetchClient) ResumeFetchTopics(topics ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.calls = append(c.calls, "ResumeFetchTopics")
	if c.Stuck {
		return
	}
	for _, t := range topics {
		if c.Quirk && len(c.parts[t]) > 0 {
			continue
		}
		delete(c.topics, t)
	}
}

func (c *FakeKafkaFetchClient) ResumeFetchPartitions(tp map[string][]int32) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.calls = append(c.calls, "ResumeFetchPartitions")
	if c.Stuck {
		return
	}
	for t, ps := range tp {
		for _, p := range ps {
			delete(c.parts[t], p)
		}
	}
}

func (c *FakeKafkaFetchClient) TopicPaused(t string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.topics[t]
}

func (c *FakeKafkaFetchClient) PartitionPaused(t string, p int32) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.parts[t][p]
}
