package resource

import (
	"errors"
	"testing"
)

func TestPreflight(t *testing.T) {
	defer WithPreflightBudget(16 << 20)()
	if err := Preflight("small", 1<<20); err != nil {
		t.Fatalf("1 MiB x %d within 16 MiB refused: %v", Amplification, err)
	}
	for _, size := range []int64{2 << 20, -1, 1 << 62} {
		err := Preflight("big", size)
		var e *Error
		if !errors.Is(err, ErrLimit) || !errors.As(err, &e) || e.Limit != "max_decode_memory" {
			t.Errorf("size %d: %v", size, err)
		}
	}
}

func TestAccountBoundsTheTotal(t *testing.T) {
	defer WithPreflightBudget(24 << 20)()
	var a Account
	if err := a.Reserve("first", 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := a.Reserve("second", 1<<20); err == nil {
		t.Fatal("two 1 MiB decodes (x16 each) admitted under a 24 MiB budget")
	}
	if a.Remaining() != 8<<20 {
		t.Fatalf("remaining %d", a.Remaining())
	}
}
