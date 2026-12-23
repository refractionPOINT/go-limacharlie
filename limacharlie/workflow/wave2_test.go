package workflow

import (
	"encoding/json"
	"fmt"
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
		`"max_start_delay_seconds":0`:             true,
		`"max_start_delay_seconds":21600`:         true,
		`"max_start_delay_seconds":21601`:         false,
		`"max_start_delay_seconds":-1`:            false,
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

// Typed Go clients must be able to write an explicit zero where it differs
// from absent: a never-expiring table and an increment by 0.
func TestExplicitZeroRoundTrip(t *testing.T) {
	zero := uint64(0)
	b, e := Canonical(WorkflowTable{Columns: map[string]string{"n": "number"}, TtlSeconds: &zero, MaxRecords: 10})
	if e != nil || !strings.Contains(string(b), `"ttl_seconds":0`) {
		t.Fatal(string(b), e)
	}
	table, e := Decode[WorkflowTable](b)
	if e != nil || table.TtlSeconds == nil || *table.TtlSeconds != 0 {
		t.Fatal("never-expiring table lost its ttl", e)
	}
	// Absent stays absent: the table takes the default TTL.
	b, e = Canonical(WorkflowTable{Columns: map[string]string{"n": "number"}})
	if e != nil || strings.Contains(string(b), "ttl_seconds") {
		t.Fatal(string(b), e)
	}
	if table, e = Decode[WorkflowTable](b); e != nil || table.TtlSeconds != nil {
		t.Fatal("absent ttl decoded as set", e)
	}
	by := 0.0
	b, e = Canonical(ChangeRecordsRequest{IdempotencyKey: "i", Ops: []RecordOp{{Table: "t", Key: "k", Op: "incr", Column: "n", By: &by}}})
	if e != nil {
		t.Fatal(e)
	}
	in, e := Decode[ChangeRecordsRequest](b)
	if e != nil || in.Ops[0].By == nil || *in.Ops[0].By != 0 {
		t.Fatal("incr by 0 lost its by", string(b), e)
	}
}

// The vectors are produced by an independent Python implementation.
func TestWebhookSignatureVectors(t *testing.T) {
	var v struct {
		Webhook struct {
			Secret, OID string
			Cases       []struct {
				Request           StartWebhookRunRequest
				Signed, Signature string
			}
		}
	}
	mustJSON(VectorsJSON(), &v)
	if len(v.Webhook.Cases) < 6 {
		t.Fatal("missing webhook vectors")
	}
	for _, x := range v.Webhook.Cases {
		if got := WebhookSignedString(v.Webhook.OID, x.Request); got != x.Signed {
			t.Fatalf("signed string %q, want %q", got, x.Signed)
		}
		if got := WebhookSignature([]byte(v.Webhook.Secret), v.Webhook.OID, x.Request); got != x.Signature {
			t.Fatal(x.Signed, got)
		}
	}
	// Vectors 1 and 2 are the v1-era ambiguity: key "a.1" with no delay
	// against key "a" with delay 1.
	if v.Webhook.Cases[1].Request.Key != "a.1" || v.Webhook.Cases[2].Request.Key != "a" || v.Webhook.Cases[2].Request.DelaySeconds != 1 ||
		v.Webhook.Cases[1].Signature == v.Webhook.Cases[2].Signature {
		t.Fatal("ambiguity vectors")
	}
}

// No two distinct requests sign the same text, even when the workflow, id
// and key carry periods and digits that could shift field boundaries.
func TestWebhookSignedStringUnambiguous(t *testing.T) {
	parts := []string{"", "a", "1", "a.1", "1.a", ".", "0:", "1:a", "a.1.0"}
	seen := map[string]StartWebhookRunRequest{}
	for _, wf := range parts[1:] {
		for _, id := range parts[1:] {
			for _, key := range parts {
				for _, delay := range []uint64{0, 1, 10} {
					for _, flush := range []bool{false, true} {
						for _, body := range []string{"", "1", "0.1", ".x"} {
							r := StartWebhookRunRequest{Timestamp: "1", Workflow: wf, ID: id, Key: key, DelaySeconds: delay, Flush: flush, Body: body}
							s := WebhookSignedString("00000000-0000-4000-8000-000000000001", r)
							if prev, ok := seen[s]; ok {
								t.Fatalf("%+v and %+v both sign %q", prev, r, s)
							}
							seen[s] = r
						}
					}
				}
			}
		}
	}
}

func TestFleetRequestCursor(t *testing.T) {
	oid := `"00000000-0000-4000-8000-000000000001"`
	for b, ok := range map[string]bool{
		`{"oids":[` + oid + `]}`:                                  true,
		`{"oids":[` + oid + `],"workflow":"w","cursor":"opaque"}`: true,
		`{"oids":[]}`:                        false,
		`{"oids":[` + oid + `,` + oid + `]}`: false,
	} {
		if e := Validate("FleetActivationStatusRequest", []byte(b)); (e == nil) != ok {
			t.Fatal(b, e)
		}
	}
}

func TestRefreshPoliciesRequest(t *testing.T) {
	names := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("w%d", i))
		}
		b, _ := json.Marshal(Object{"workflows": out})
		return string(b)
	}
	for b, ok := range map[string]bool{
		names(1): true, names(100): true, names(101): false,
		`{"workflows":[]}`: false, `{"workflows":["a","a"]}`: false, `{"workflows":["A b"]}`: false, `{}`: false,
	} {
		if e := Validate("RefreshPoliciesRequest", []byte(b)); (e == nil) != ok {
			t.Fatal(b, e)
		}
	}
	if r := Routes()["refresh_policies"]; r.Path != "" || r.Mutation {
		t.Fatal("not a private hint", r)
	}
}

// Recorded table observations: the request digest matches the independent
// Python implementation, the observation validates, and the result is the
// step's exact read items or RecordChanges.
func TestTableObservationVectors(t *testing.T) {
	var v struct {
		TableObservation []struct {
			Request     json.RawMessage
			Observation json.RawMessage
		} `json:"table_observation"`
	}
	mustJSON(VectorsJSON(), &v)
	if len(v.TableObservation) != 3 {
		t.Fatal("missing table observation vectors")
	}
	for _, x := range v.TableObservation {
		if e := Validate("Observation", x.Observation); e != nil {
			t.Fatal(e, string(x.Observation))
		}
		o, e := Decode[Observation](x.Observation)
		if e != nil || o.Kind != "table" {
			t.Fatal(e, o.Kind)
		}
		request, e := Parse(x.Request)
		if e != nil {
			t.Fatal(e)
		}
		var bound struct {
			Version       int    `json:"version"`
			RequestSHA256 string `json:"request_sha256"`
		}
		mustJSON(o.Request, &bound)
		if bound.Version != 1 || bound.RequestSHA256 != TableRequestDigest(o.Op, request) {
			t.Fatal(o.Op, bound, TableRequestDigest(o.Op, request))
		}
		if o.Op == "table_write" {
			if _, e := Decode[RecordChanges](o.Result.Value); e != nil {
				t.Fatal(e)
			}
		}
	}
	if TableRequestDigest("table_read", []any{}) == TableRequestDigest("table_write", []any{}) {
		t.Fatal("op is not part of the digest")
	}
}
