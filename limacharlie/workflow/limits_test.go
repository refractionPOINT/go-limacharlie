package workflow

import (
	"encoding/json"
	"testing"
)

func TestLimitsCanonicalRange(t *testing.T) {
	for _, raw := range []string{`{"run_seconds":0}`, `{"max_parallel_jobs":0}`, `{"cost_micros":""}`,
		`{"cost_micros":"0"}`, `{"cpu_ms":"01"}`, `{"run_seconds":2592001}`, `{"max_activity_attempts":5}`,
		`{"ai_tokens":2147483648}`} {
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
	// The contract's pattern admits 19 digits; the SDKs hold decimal limits
	// to int64, as Hive does.
	for _, raw := range []string{`{"egress_bytes":"9223372036854775808"}`, `{"storage_bytes":"9999999999999999999"}`} {
		var l Limits
		if err := json.Unmarshal([]byte(raw), &l); err == nil {
			t.Fatalf("%s decoded", raw)
		}
	}
	for _, raw := range []string{`{"run_seconds":2592000}`, `{"ai_tokens":2147483647}`,
		`{"egress_bytes":"9223372036854775807"}`, `{"cpu_ms":"1"}`} {
		var l Limits
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatalf("%s refused: %v", raw, err)
		}
		if _, err := json.Marshal(l); err != nil {
			t.Fatalf("%s not encoded: %v", raw, err)
		}
	}
	// A limit set in code is checked on encoding too.
	if _, err := json.Marshal(Limits{CostMicros: "01", present: map[string]bool{"cost_micros": true}}); err == nil {
		t.Fatal("01 encoded")
	}
	// A Limits built in code without a presence map is checked as well.
	for _, l := range []Limits{{CostMicros: "01"}, {RunSeconds: 2592001}, {MaxActivityAttempts: 5}} {
		if _, err := json.Marshal(l); err == nil {
			t.Fatalf("%+v encoded", l)
		}
	}
	if b, err := json.Marshal(Limits{RunSeconds: 60}); err != nil || string(b) != `{"run_seconds":60}` {
		t.Fatal(string(b), err)
	}
	var l Limits
	if err := json.Unmarshal([]byte(`{"run_seconds":60,"cost_micros":"5"}`), &l); err != nil || l.RunSeconds != 60 {
		t.Fatal(l, err)
	}
	if b, err := json.Marshal(l); err != nil || string(b) != `{"cost_micros":"5","run_seconds":60}` && string(b) != `{"run_seconds":60,"cost_micros":"5"}` {
		t.Fatal(string(b), err)
	}
}
