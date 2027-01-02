package workflow

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"unicode/utf16"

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

const testP = "68b6c3bac1c67dd3912529a45bff7f7b386e2db7109335113809777db9180969"

func TestPolicyInputs(t *testing.T) {
	ok := `{"version":3,"package_sha256":"` + testP + `","profile":"default","profile_sha256":"` + testP + `","allow_manual":true,"operations":["sensor.get@2"]}`
	if p, e := Decode[Policy]([]byte(ok)); e != nil || !p.AllowManual || p.Profile != "default" {
		t.Fatal(e)
	}
	// v2 pins, require_tests and a missing version are refused.
	for _, b := range []string{
		`{"version":2,"approved_artifact_sha256":"` + testP + `","bindings_sha256":"` + testP + `"}`,
		strings.Replace(ok, `"allow_manual":true`, `"require_tests":true`, 1),
		strings.Replace(ok, `"version":3,`, ``, 1),
		strings.Replace(ok, `"allow_manual":true`, `"allow_manual":null`, 1),
	} {
		if _, e := Decode[Policy]([]byte(b)); e == nil {
			t.Fatal(b)
		}
	}
	w := `{"version":3,"package_sha256":"` + testP + `","profiles":{"default":{"config":{"x":1},"connections":{"okta":"okta-prod"}}}}`
	if _, e := Decode[WorkflowRecord]([]byte(w)); e != nil {
		t.Fatal(e)
	}
	for _, b := range []string{`{"version":3,"package_sha256":"` + testP + `","profiles":{}}`, `{"version":2,"candidate_artifact_sha256":"` + testP + `","profiles":{"a":{}}}`} {
		if _, e := Decode[WorkflowRecord]([]byte(b)); e == nil {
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
func TestPolicyRoundTrip(t *testing.T) {
	b := []byte(`{"version":3,"package_sha256":"` + testP + `","profile":"p","profile_sha256":"` + testP + `","inspect_seconds":0,"dr_rules":[],"operations":[],"activity_classes":[],"connections":{},"targets":{},"limits":{},"monitor":{"failures":false,"slow_seconds":1},"capture":{"fields":["activity.log"],"retention_seconds":60,"required":false}}`)
	x, e := Decode[Policy](b)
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

func TestCurrentReleaseDiscoveryContract(t *testing.T) {
	r := Routes()["get_current_release"]
	if r.Request != "GetCurrentReleaseRequest" || r.Response != "Release" || r.SuccessStatus != 200 || r.Method != "GET" || r.Path != "/releases/current/{workflow}" || r.Mutation || len(r.Permission) != 1 || r.Permission[0] != "workflow_policy.get" {
		t.Fatal(r)
	}
	if v, err := Decode[GetCurrentReleaseRequest]([]byte(`{"workflow":"example"}`)); err != nil || v.Workflow != "example" {
		t.Fatal(v, err)
	}
	for _, invalid := range []string{`{}`, `{"workflow":"example","release_sha256":"guess"}`, `{"workflow":"example","idempotency_key":"unexpected"}`} {
		if _, err := Decode[GetCurrentReleaseRequest]([]byte(invalid)); err == nil {
			t.Fatal(invalid)
		}
	}
}

// What a person approves is fixed by the operation's version and by what
// intent_sha256 covers. A new member of the request never widens or changes it:
// a client that does not know the member shows an approval without it. So say
// here, for each new one, that it only adds information. Anything else needs a
// new version of the operation.
func TestApprovalMembersAreInformationOnly(t *testing.T) {
	decides := []string{"approval_id", "intent_sha256", "operation", "binding", "target_ref", "arguments_sha256", "fields", "quorum", "votes", "expires_at_ms"}
	information := []string{"target_label", "target_sensor", "fields_withheld", "inputs_checked", "failed_inputs", "approvers", "about", "may_decide", "cannot_decide", "cannot_send", "cannot_approve", "may_decide_from_ms", "deciders", "restored", "filled_headers"}
	// intent_sha256 covers it when it is there, and only then.
	boundWhenPresent := []string{"reason"}
	var schema struct {
		Defs map[string]struct {
			Properties map[string]json.RawMessage
			Required   []string
		} `json:"$defs"`
	}
	mustJSON(SchemaJSON(), &schema)
	detail := schema.Defs["ApprovalDetail"]
	if !reflect.DeepEqual(slices.Sorted(slices.Values(detail.Required)), slices.Sorted(slices.Values(decides))) {
		t.Error("required members changed", detail.Required)
	}
	for name := range detail.Properties {
		if !slices.Contains(decides, name) && !slices.Contains(information, name) && !slices.Contains(boundWhenPresent, name) {
			t.Errorf("%s: a member of an approval that nobody marked", name)
		}
	}
}

// A value that needs no conversion is written at once, and that gives the same bytes, or
// the same refusal, as writing it as JSON and reading it again.
func TestCanonicalOfAParsedValue(t *testing.T) {
	slow := func(v any) ([]byte, error) {
		if !stringsValid(reflect.ValueOf(v), 0) {
			return nil, Invalid
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		return CanonicalJSON(b)
	}
	names := []string{"", "a", "b", "aa", "A", "\"\\/", "<&>", "\x00\x1f\x7f\b\t\n\f\r", " ", "é", "ࠀ", "퟿", "", "￿", "\U00010000", "a", "a🦊", "a🦊b", "\xff", "a\xed\xa0\x80"}
	numbers := []float64{0, math.Copysign(0, -1), 1, -1.5, 0.1, 1e-7, 1e21, 123456789012, maxNumber, -maxNumber, maxNumber + 1, 5e-324, math.Inf(1), math.NaN()}
	r := rand.New(rand.NewPCG(1, 2))
	var value func(depth int) any
	value = func(depth int) any {
		switch n := r.IntN(12); {
		case n < 4:
			return names[r.IntN(len(names)-2+r.IntN(20)/19*2)] // seldom one that is no text
		case n < 6:
			return numbers[r.IntN(len(numbers)-3+r.IntN(20)/19*3)]
		case n == 6:
			return r.IntN(2) == 0
		case n == 7:
			return []any{nil, []any(nil), Object(nil), []any{}, Object{}, []string{"x"}, 7, json.Number("3")}[r.IntN(8)]
		case depth > 4:
			return nil
		case n < 10:
			out := []any{}
			for range r.IntN(5) {
				out = append(out, value(depth+1))
			}
			return out
		}
		out := Object{}
		for range r.IntN(7) {
			out[names[r.IntN(len(names)-2)]] = value(depth + 1)
		}
		return out
	}
	same := func(v any) bool {
		t.Helper()
		got, gotErr := Canonical(v)
		want, wantErr := slow(v)
		if string(got) != string(want) || (gotErr == nil) != (wantErr == nil) {
			t.Fatalf("%#v: %s %v, and not %s %v", v, got, gotErr, want, wantErr)
		}
		return gotErr == nil
	}
	good, direct := 0, 0
	for range 20_000 {
		v := value(0)
		if same(v) {
			good++
		}
		if parsed(v, 0) {
			direct++
		}
	}
	if good == 20_000 || direct < 10_000 || direct > good {
		t.Fatal(good, "good,", direct, "direct")
	}
	for _, name := range names {
		same(name)
		same(Object{name: name, "a": 1.0})
	}
	for _, n := range numbers {
		same(n)
	}
	for _, depth := range []int{maxDepth - 1, maxDepth, maxDepth + 1} {
		v, o := any("x"), any("x")
		for range depth {
			v, o = []any{v}, Object{"k": o}
		}
		if same(v) != (depth <= maxDepth) || same(o) != (depth <= maxDepth) {
			t.Fatal(depth)
		}
	}
	for _, a := range names[:len(names)-2] {
		for _, b := range names[:len(names)-2] {
			want := slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
			if got := compareUTF16(a, b); got < 0 != (want < 0) || got > 0 != (want > 0) {
				t.Errorf("%q and %q: %d, and not %d", a, b, got, want)
			}
		}
	}
}

// A run that waits for no person says so. One whose waits nobody could read says nothing.
func TestARunThatWaitsForNoPersonSaysSo(t *testing.T) {
	for want, v := range map[bool]Run{true: {WaitsFor: &[]string{}}, false: {}} {
		raw, err := Canonical(v)
		if err != nil || strings.Contains(string(raw), `"waits_for":[]`) != want || !want && strings.Contains(string(raw), "waits_for") {
			t.Error(string(raw), err)
		}
	}
}

func TestConnectionPresence(t *testing.T) {
	for _, optional := range []string{"", `,"header":""`, `,"token_url":""`, `,"header":"","token_url":""`} {
		raw := []byte(`{"version":3,"package_sha256":"` + testP + `","profile":"p","profile_sha256":"` + testP + `","connections":{"demo":{"host":"example.test","secret":"hive://secret/demo","kind":"bearer"` + optional + `}}}`)
		var p Policy
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		want, err := CanonicalJSON(raw)
		got, marshalErr := Canonical(p)
		if err != nil || marshalErr != nil || string(got) != string(want) {
			t.Fatalf("presence changed: %s -> %s (%v, %v)", want, got, err, marshalErr)
		}
	}
}

func TestAdapterEffects(t *testing.T) {
	for _, name := range []string{"adapter.disable@3", "adapter.enable@3"} {
		op := DefaultCatalog().Operations[name]
		op.Description = ""
		refusals := []string{"access_denied", "adapter_changed", "adapter_not_found", "destination_busy", "invalid_request", "unauthorized_acl_tag"}
		if !reflect.DeepEqual(op, AdapterOperation{Refusals: refusals, Adapter: "lc", Version: "1", Kind: "effect", Inputs: "AdapterSwitchInput", Outputs: "AdapterResult", Receipt: "none", Permissions: []string{"cloudsensor.get.mtd", "cloudsensor.set.mtd"}}) {
			t.Fatal("unexpected operation descriptor", name)
		}
	}
	for _, name := range []string{"a", "...", "a.", ".a", "..a", " /?#&+:%2F 🦊 ", strings.Repeat("é", 512)} {
		b, err := Canonical(AdapterInput{Name: name})
		if err != nil || Validate("AdapterInput", b) != nil {
			t.Fatal("rejected valid adapter name")
		}
	}
	for _, name := range []string{"", ".", "..", "\x00", "line\n", "x\x1fy", "\x7f", strings.Repeat("é", 512) + "a"} {
		b, err := Canonical(AdapterInput{Name: name})
		if err != nil || Validate("AdapterInput", b) == nil {
			t.Fatal("accepted invalid adapter name")
		}
	}
	if Validate("AdapterInput", []byte(`{"name":"x","enabled":true}`)) == nil ||
		Validate("AdapterResult", []byte(`{"name":"x","enabled":true}`)) == nil ||
		Validate("AdapterResult", []byte(`{"name":"x","enabled":true,"changed":false,"healthy":true}`)) == nil ||
		Validate("AdapterResult", []byte(`{"name":"x","enabled":false,"changed":false}`)) != nil {
		t.Fatal("open adapter contract")
	}
}

// check knows two keywords next to a $ref, and only for a string.
func TestRefSiblings(t *testing.T) {
	var doc any
	mustJSON(schema, &doc)
	bounded := 0
	var walk func(any, string)
	walk = func(v any, at string) {
		switch v := v.(type) {
		case Object:
			if ref, ok := v["$ref"].(string); ok && len(v) > 1 {
				bounded++
				for k := range v {
					if k != "$ref" && k != "minLength" && k != "maxLength" {
						t.Errorf("%s has %s next to a $ref", at, k)
					}
				}
				if definitions[strings.TrimPrefix(ref, "#/$defs/")].Type != "string" {
					t.Errorf("%s bounds what is not a string", at)
				}
			}
			// Without one, check takes no number above 0.
			if v["type"] == "integer" && v["maximum"] == nil {
				t.Errorf("%s is a number without a maximum", at)
			}
			for k, x := range v {
				walk(x, at+"/"+k)
			}
		case []any:
			for _, x := range v {
				walk(x, at+"/*")
			}
		}
	}
	walk(doc, "")
	if bounded == 0 {
		t.Fatal("nothing to check")
	}
	for n, ok := range map[int]bool{0: false, 1: true, 256: true, 257: false} {
		if err := Validate("JobFailure", []byte(`{"summary":"`+strings.Repeat("é", n)+`"}`)); (err == nil) != ok {
			t.Error(n, err)
		}
	}
}
