package intervention

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPrivateInventoryFindsUnknownActiveKeyAndCannotAlterParams(t *testing.T) {
	now := time.Now().UTC()
	r := NewRegistry(func() time.Time { return now })
	spec := Spec{Key: "prior-unknown-attempt", Operation: ServiceErrorRate, Params: map[string]int64{"error_ppm": 50000}, ExpiresAt: now.Add(time.Minute)}
	if _, _, err := r.Apply(spec); err != nil {
		t.Fatal(err)
	}
	entries := r.Inventory()
	if len(entries) != 1 || entries[0].Spec.Key != spec.Key || !entries[0].Status.Active {
		t.Fatal("unknown fault invisible")
	}
	entries[0].Spec.Params["error_ppm"] = 999999
	if got := r.Inventory()[0].Spec.Params["error_ppm"]; got != 50000 {
		t.Fatal("read-only inventory changed live params")
	}
	server := httptest.NewServer(Handler(r))
	defer server.Close()
	client := Client{Addr: server.Listener.Addr().String(), HTTP: server.Client()}
	response, err := client.Do(context.Background(), ActionInventory, []byte(`{}`))
	if err != nil || response.Inventory == nil || len(*response.Inventory) != 1 {
		t.Fatalf("private inventory wire: %v %+v", err, response)
	}
	if !r.Inspect(spec.Key, time.Time{}, time.Time{}).Active {
		t.Fatal("inventory removed fault")
	}
	r.Remove(spec.Key)
	response, err = client.Do(context.Background(), ActionInventory, []byte(`{}`))
	if err != nil || (*response.Inventory)[0].Status.Active {
		t.Fatal("removed state not visible")
	}
	encoded, _ := json.Marshal(response)
	if len(encoded) == 0 {
		t.Fatal("inventory not serializable")
	}
}

func TestPrivateInventoryRefusesSaturatedHistory(t *testing.T) {
	now := time.Now().UTC()
	r := NewRegistry(func() time.Time { return now })
	for i := 0; i <= maxRecords; i++ {
		key := fmt.Sprintf("prior-attempt-%d", i)
		if _, _, err := r.Apply(Spec{Key: key, Operation: ServiceLatency, Params: map[string]int64{"latency_ms": 1}, ExpiresAt: now.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		r.Remove(key)
	}
	server := httptest.NewServer(Handler(r))
	defer server.Close()
	client := Client{Addr: server.Listener.Addr().String(), HTTP: server.Client()}
	response, err := client.Do(context.Background(), ActionInventory, []byte(`{}`))
	if err == nil || response.Inventory != nil {
		t.Fatal("pruned history presented as complete fault absence proof")
	}
}
