package workflow

import (
	"encoding/json"

	"testing"
)

func TestVectors(t *testing.T) {
	b := VectorsJSON()
	var v struct {
		Canonical   []struct{ Input, Canonical, SHA256 string }
		Invalid     []string `json:"invalid_json"`
		Plan, Suite json.RawMessage
		Refused     []json.RawMessage `json:"invalid_plan"`
	}
	mustJSON(b, &v)
	for _, g := range v.Canonical {
		x, e := CanonicalJSON([]byte(g.Input))
		if e != nil || string(x) != g.Canonical || Hash(x) != g.SHA256 {
			t.Fatal(g, e, string(x))
		}
	}
	for _, s := range v.Invalid {
		if _, e := Parse([]byte(s)); e == nil {
			t.Fatal(s)
		}
	}
	for _, p := range v.Refused {
		if _, e := Decode[Plan](p); e == nil {
			t.Fatal(string(p))
		}
	}
	if _, e := Decode[Plan](v.Plan); e != nil {
		t.Fatal(e)
	}
	if _, e := Decode[Suite](v.Suite); e != nil {
		t.Fatal(e)
	}
	if _, e := Decode[Catalog](catalog); e != nil {
		t.Fatal(e)
	}
	for op, r := range Routes() {
		if definitions[r.Request] == nil || definitions[r.Response] == nil {
			t.Fatal(op)
		}
	}
}
func TestPolicyInputs(t *testing.T) {
	for _, etag := range []string{"0", "existing"} {
		b, _ := json.Marshal(Object{"workflow": "example", "profile": "default", "artifact_sha256": Hash(nil), "policy_etag": etag, "proposed_policy": Object{"allow_manual": true, "operations": []string{"sensor.get@1"}}, "idempotency_key": "prepare"})
		r, e := Decode[PrepareReleaseRequest](b)
		if e != nil || !r.ProposedPolicy.AllowManual {
			t.Fatal(e)
		}
	}
	for _, b := range []string{`{"version":2}`, `{"approved_artifact_sha256":"pin"}`, `{"allow_manual":null}`, `{"sha256":""}`} {
		if _, e := Decode[ProposedPolicy]([]byte(b)); e == nil {
			t.Fatal(b)
		}
	}
}
func TestStrictEncoding(t *testing.T) {
	if _, e := Canonical(Object{"key": string([]byte{255})}); e == nil {
		t.Fatal("replaced invalid UTF-8")
	}
	if v, e := Decode[Occurrence]([]byte(`{"step_id":"x","path":[],"attempt":1e0}`)); e != nil || v.Attempt != 1 {
		t.Fatal(e)
	}
	if Validate("data", []byte(`"%%"`)) == nil {
		t.Fatal("base64")
	}
}
func TestProposedPolicyRoundTrip(t *testing.T) {
	b := []byte(`{"inspect_seconds":0,"dr_rules":[],"operations":[],"activity_classes":[],"connections":{},"targets":{},"limits":{},"monitor":{"failures":false,"slow_seconds":1},"capture":{"fields":["activity.log"],"retention_seconds":60,"required":false}}`)
	x, e := Decode[ProposedPolicy](b)
	if e != nil {
		t.Fatal(e)
	}
	a, _ := Canonical(x)
	expected, _ := CanonicalJSON(b)
	if string(a) != string(expected) {
		t.Fatal(string(a))
	}
}
func TestProjection(t *testing.T) {
	for _, get := range []func() []byte{SchemaJSON, VectorsJSON} {
		first := get()
		first[0] = 'x'
		if get()[0] == 'x' {
			t.Fatal("mutable embedded contract")
		}
	}
	body, _ := Canonical(Success{OID: "a", Operation: "catalog", Response: catalog})
	if _, e := DecodeSuccess(body, "a", "catalog"); e != nil {
		t.Fatal(e)
	}
	for _, v := range [][2]string{{"b", "catalog"}, {"a", "start_run"}} {
		if _, e := DecodeSuccess(body, v[0], v[1]); e == nil {
			t.Fatal(v)
		}
	}
}

func TestNumericUnderflow(t *testing.T) {
	for _, input := range []string{"1e-999", "-1E-999", "0.0001e-320", "-1e-324"} {
		if _, e := Parse([]byte(`{"n":` + input + `}`)); e == nil {
			t.Fatal(input)
		}
	}
	for input, want := range map[string]float64{"0e-999": 0, "-0.000E-999": 0, "1e-7": 1e-7, "-1.2e-7": -1.2e-7, "5e-324": 5e-324} {
		if got, e := Parse([]byte(input)); e != nil || got != want {
			t.Fatal(input, got, e)
		}
	}
}

func BenchmarkDecodeSuccess(b *testing.B) {
	raw := []byte(`{"oid":"00000000-0000-4000-8000-000000000001","operation":"callback","response":{"delivery_id":"d","disposition":"accepted"}}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, e := DecodeSuccess(raw, "00000000-0000-4000-8000-000000000001", "callback"); e != nil {
			b.Fatal(e)
		}
	}
}
