package workflow

import (
	"strings"
	"testing"
)

func TestStartRequestShape(t *testing.T) {
	base := `{"workflow":"w","inputs":{},"idempotency_key":"k"`
	for _, name := range []string{"StartRunRequest", "StartDrRunRequest"} {
		for b, ok := range map[string]bool{
			base + `}`: true,
			base + `,"key":"host-1","delay_seconds":604800,"flush":true}`: true,
			base + `,"start_at_ms":1767225600000}`:                        true,
			base + `,"delay_seconds":604801}`:                             false,
			base + `,"delay_seconds":1,"start_at_ms":1767225600000}`:      false,
			base + `,"key":""}`:                                           false,
			base + `,"key":"a\u0007b"}`:                                   false,
			base + `,"key":"` + strings.Repeat("é", 129) + `"}`:           false,
		} {
			if e := Validate(name, []byte(b)); (e == nil) != ok {
				t.Fatal(name, b, e)
			}
		}
	}
	// A pending receipt has no run.
	if e := Validate("Receipt", []byte(`{"state":"pending","outcome":"pending","key":"host-1","source_oid":"00000000-0000-4000-8000-000000000001"}`)); e != nil {
		t.Fatal(e)
	}
}

func TestRecordOpRules(t *testing.T) {
	op := func(s string) string { return `{"table":"t","key":"k",` + s + `}` }
	batch := func(ops ...string) []byte {
		return []byte(`{"idempotency_key":"i","ops":[` + strings.Join(ops, ",") + `]}`)
	}
	etag := `"if_etag":"` + strings.Repeat("a", 64) + `"`
	good := [][]byte{
		batch(op(`"op":"put","value":{"a":1}`)),
		batch(op(`"op":"merge","value":{"a":1},"if_absent":true`)),
		batch(op(`"op":"incr","column":"n","by":-2.5,` + etag)),
		batch(op(`"op":"delete",` + etag)),
		batch(op(`"op":"put","value":{},"ttl_seconds":60`)),
	}
	bad := [][]byte{
		batch(),
		batch(op(`"op":"put"`)),
		batch(op(`"op":"put","value":{},"column":"n"`)),
		batch(op(`"op":"incr","column":"n"`)),
		batch(op(`"op":"incr","value":{},"column":"n","by":1`)),
		batch(op(`"op":"delete","value":{}`)),
		batch(op(`"op":"delete","ttl_seconds":60`)),
		batch(op(`"op":"put","value":{},"if_absent":true,` + etag)),
		batch(op(`"op":"put","value":{},"ttl_seconds":59`)),
		batch(op(`"op":"put","value":{}`), op(`"op":"delete"`)),
	}
	var five []string
	for _, table := range []string{"a", "b", "c", "d", "e"} {
		five = append(five, `{"table":"`+table+`","key":"k","op":"delete"}`)
	}
	bad = append(bad, batch(five...))
	good = append(good, batch(five[:4]...))
	var many []string
	for i := range 33 {
		many = append(many, `{"table":"t","key":"k`+strings.Repeat("x", i)+`","op":"delete"}`)
	}
	good = append(good, batch(many[:32]...))
	bad = append(bad, batch(many...))
	for _, b := range good {
		if _, e := Decode[ChangeRecordsRequest](b); e != nil {
			t.Fatal(string(b), e)
		}
	}
	for _, b := range bad {
		if e := Validate("ChangeRecordsRequest", b); e == nil {
			t.Fatal(string(b))
		}
	}
}

func TestWorkflowTableBounds(t *testing.T) {
	cols := `"columns":{"n":"number","flag":"boolean"}`
	for b, ok := range map[string]bool{
		`{` + cols + `}`: true,
		`{` + cols + `,"ttl_seconds":60,"ttl_from":"create"}`: true,
		`{` + cols + `,"ttl_seconds":31536000}`:               true,
		`{` + cols + `,"ttl_seconds":0,"max_records":10000}`:  true,
		`{` + cols + `,"ttl_seconds":0}`:                      false,
		`{` + cols + `,"max_records":10}`:                     false,
		`{` + cols + `,"ttl_seconds":600,"max_records":10}`:   false,
		`{` + cols + `,"ttl_seconds":0,"max_records":10001}`:  false,
		`{` + cols + `,"ttl_seconds":59}`:                     false,
		`{` + cols + `,"ttl_seconds":31536001}`:               false,
		`{` + cols + `,"ttl_from":"read"}`:                    false,
		`{"columns":{}}`:                                      false,
		`{"columns":{"x":"blob"}}`:                            false,
	} {
		if e := Validate("WorkflowTable", []byte(b)); (e == nil) != ok {
			t.Fatal(b, e)
		}
	}
}

func TestPolicyWave2Bounds(t *testing.T) {
	base := `{"version":3,"package_sha256":"` + testP + `","profile":"default","profile_sha256":"` + testP + `"`
	oid := `"00000000-0000-4000-8000-000000000001"`
	for field, ok := range map[string]bool{
		`"max_active":50000`:                      true,
		`"max_active":50001`:                      false,
		`"max_active":0`:                          false,
		`"max_starts_per_hour":1000000`:           true,
		`"max_starts_per_hour":1000001`:           false,
		`"max_events_per_hour":5000000`:           true,
		`"max_events_per_hour":5000001`:           false,
		`"max_events_per_source_hour":1000000`:    true,
		`"max_events_per_source_hour":1000001`:    false,
		`"keep_releases":100`:                     true,
		`"keep_releases":101`:                     false,
		`"inspect_step_values":true`:              true,
		`"source_orgs":[` + oid + `]`:             true,
		`"source_orgs":[` + oid + `,` + oid + `]`: false,
		`"source_orgs":["not-an-oid"]`:            false,
		`"queue":{"max_per_key":10000,"max_total":1000000,"ttl_seconds":604800}`: true,
		`"queue":{"max_per_key":10001}`:                                          false,
		`"queue":{"ttl_seconds":299}`:                                            false,
		`"monitor":{"volume_per_hour":1000000,"backlog_runs":1000000,"queue_depth":1000000,"lag_seconds":86400}`: true,
		`"monitor":{"lag_seconds":9}`:       false,
		`"monitor":{"queue_depth":1000001}`: false,
		`"limits":{"run_seconds":1,"max_logical_operations":4096,"max_parallel_jobs":16,"max_activity_attempts":4,"provider_calls":1,"ai_tokens":1,"cpu_ms":"1","memory_mib_ms":"1","storage_bytes":"1","egress_bytes":"1","cost_micros":"1"}`: true,
		`"limits":{"run_seconds":0}`:            false,
		`"limits":{"run_seconds":2592001}`:      false,
		`"limits":{"max_logical_operations":0}`: false,
		`"limits":{"max_parallel_jobs":17}`:     false,
		`"limits":{"max_activity_attempts":0}`:  false,
		`"limits":{"provider_calls":0}`:         false,
		`"limits":{"ai_tokens":0}`:              false,
		`"limits":{"cpu_ms":"0"}`:               false,
		`"limits":{"cost_micros":"0"}`:          false,
	} {
		b := []byte(base + `,` + field + `}`)
		p, e := Decode[Policy](b)
		if (e == nil) != ok {
			t.Fatal(field, e)
		}
		if ok {
			// Explicit settings round-trip byte for byte.
			if out, e := Canonical(p); e != nil || string(out) != string(mustCanonical(t, b)) {
				t.Fatal(field, string(out), e)
			}
		}
	}
}

func mustCanonical(t *testing.T, b []byte) []byte {
	out, e := CanonicalJSON(b)
	if e != nil {
		t.Fatal(e)
	}
	return out
}

func TestWave2Routes(t *testing.T) {
	r := Routes()
	if _, ok := r["change_record"]; ok {
		t.Fatal("change_record must be replaced by change_records")
	}
	for op, path := range map[string]string{
		"change_records": "/records/change", "get_health": "/health/{workflow}", "list_health": "/health/search",
		"list_release_history": "/releases/history", "get_plan_view": "/packages/{artifact_sha256}/plan",
		"get_run_graph": "/runs/{run_id}/graph", "get_step_io": "/runs/{run_id}/jobs/{job_id}/io",
		"list_queue": "/queues/search", "fleet_activation_status": "",
	} {
		if got, ok := r[op]; !ok || got.Path != path {
			t.Fatal(op, got)
		}
	}
	for _, n := range []string{"collect", "table_read", "table_write"} {
		if !DefaultCatalog().Nodes[n].Timeout {
			t.Fatal(n)
		}
	}
	if e := Validate("HealthEvent", []byte(`{"routing":{"oid":"00000000-0000-4000-8000-000000000001","event_type":"workflow_limit_reached","event_time":1},`+
		`"event":{"event_id":"`+testP+`","workflow":"w","limit":"max_events_per_source_hour","source_oid":"00000000-0000-4000-8000-000000000002","value":10,"threshold":10,"window_s":3600}}`)); e != nil {
		t.Fatal(e)
	}
}
