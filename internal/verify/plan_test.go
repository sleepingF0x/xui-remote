package verify

import (
	"encoding/json"
	"testing"
)

func TestPlanPrioritizesNewIPMatchersAndPreservesConstraints(t *testing.T) {
	base := json.RawMessage(`{"routing":{"rules":[{"type":"field","ip":["192.0.2.1","192.0.2.2","192.0.2.3"],"user":["alice"],"port":80,"outboundTag":"B"}]}}`)
	draft := json.RawMessage(`{"routing":{"rules":[{"type":"field","ip":["192.0.2.1","192.0.2.2","192.0.2.3","192.0.2.4","192.0.2.5"],"user":["alice"],"port":80,"outboundTag":"B"}]}}`)
	got, err := Plan(base, draft, []int{0})
	if err != nil || len(got) != 3 {
		t.Fatalf("got %d probes, err %v", len(got), err)
	}
	for i, value := range []string{"192.0.2.4", "192.0.2.5", "192.0.2.1"} {
		c := got[i]
		if c.Value != value || c.Kind != "ip" || c.User != "alice" || c.Port != 80 || c.Expect != "B" {
			t.Fatalf("probe %d lost ordering or constraints: %+v", i, c)
		}
	}
}
