package retrybudget

import (
	"context"
	"net/http/httptest"
	"testing"
)

func TestDBLV001RetrySubtreeMarking(t *testing.T) {
	ctx := context.Background()
	if InRetrySubtree(ctx) || Retries(ctx, 3) != 3 {
		t.Fatal("a plain context is a retry subtree")
	}
	sub := WithinRetrySubtree(ctx)
	if !InRetrySubtree(sub) || Retries(sub, 3) != 0 {
		t.Fatal("a retry subtree keeps its retries")
	}
	r := httptest.NewRequest("GET", "/work", nil)
	if InRetrySubtree(FromRequest(r)) {
		t.Fatal("an unmarked request is a retry subtree")
	}
	Mark(r)
	if r.Header.Get(Header) != "1" || !InRetrySubtree(FromRequest(r)) {
		t.Fatal("a marked request is not a retry subtree")
	}
	r2 := httptest.NewRequest("GET", "/work", nil)
	r2.Header.Set(Header, "true")
	if InRetrySubtree(FromRequest(r2)) {
		t.Fatal("only the exact marker is honoured")
	}
}
