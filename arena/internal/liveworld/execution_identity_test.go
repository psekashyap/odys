package liveworld

import "testing"

func TestD4Found001ExecutionIdentityBindsExactAppliedPhases(
	t *testing.T,
) {
	t.Parallel()

	baseline := []byte("baseline-manifest")
	traffic := []byte("traffic-manifest")

	first := executionBundleSHA256(
		baseline,
		traffic,
	)

	repeated := executionBundleSHA256(
		baseline,
		traffic,
	)

	if first != repeated {
		t.Fatalf(
			"execution hash is not deterministic: first=%s repeated=%s",
			first,
			repeated,
		)
	}

	changedTraffic := executionBundleSHA256(
		baseline,
		[]byte("different-traffic-manifest"),
	)

	if first == changedTraffic {
		t.Fatal(
			"traffic-byte mutation did not change execution identity",
		)
	}

	changedBaseline := executionBundleSHA256(
		[]byte("different-baseline-manifest"),
		traffic,
	)

	if first == changedBaseline {
		t.Fatal(
			"baseline-byte mutation did not change execution identity",
		)
	}

	swapped := executionBundleSHA256(
		traffic,
		baseline,
	)

	if first == swapped {
		t.Fatal(
			"execution identity does not bind deployment phase ordering",
		)
	}
}

func TestD4Found001ExecutionIdentityUsesFraming(
	t *testing.T,
) {
	t.Parallel()

	left := executionBundleSHA256(
		[]byte("ab"),
		[]byte("c"),
	)

	right := executionBundleSHA256(
		[]byte("a"),
		[]byte("bc"),
	)

	if left == right {
		t.Fatal(
			"execution identity is ambiguous across phase boundaries",
		)
	}
}
