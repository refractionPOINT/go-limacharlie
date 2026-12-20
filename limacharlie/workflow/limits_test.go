package workflow

import (
	"encoding/json"
	"testing"
)

func TestLimitsRejectZero(t *testing.T) {
	for _, raw := range []string{`{"run_seconds":0}`, `{"max_parallel_jobs":0}`, `{"cost_micros":""}`} {
		var l Limits
		if err := json.Unmarshal([]byte(raw), &l); err == nil {
			t.Fatalf("%s decoded", raw)
		}
		if Validate("Limits", []byte(raw)) == nil {
			t.Fatalf("%s validated", raw)
		}
	}
	for _, raw := range []string{`{"cost_micros":"0"}`, `{"cpu_ms":"01"}`, `{"run_seconds":2592001}`} {
		if Validate("Limits", []byte(raw)) == nil {
			t.Fatalf("%s validated", raw)
		}
	}
	var l Limits
	if err := json.Unmarshal([]byte(`{"run_seconds":60,"cost_micros":"5"}`), &l); err != nil || l.RunSeconds != 60 {
		t.Fatal(l, err)
	}
	if b, err := json.Marshal(l); err != nil || string(b) != `{"cost_micros":"5","run_seconds":60}` && string(b) != `{"run_seconds":60,"cost_micros":"5"}` {
		t.Fatal(string(b), err)
	}
}
