package workflow

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

const testLater = "a_later_value2"

var testTexts = []string{"x", strings.Repeat("a", 64), "1", "YQ==", strings.Repeat("a", 32), "00000000-0000-4000-8000-000000000000",
	"2026-12-01T00:00:00Z", "00o" + strings.Repeat("a", 17), "00u" + strings.Repeat("a", 17), "abc", "/v1", "a.example"}

// least returns the smallest value of a schema.
func least(t *testing.T, d *shape) any {
	switch {
	case d.Ref != "":
		return least(t, definitions[strings.TrimPrefix(d.Ref, "#/$defs/")])
	case d.OneOf != nil:
		return least(t, d.OneOf[0])
	case d.Const != nil:
		return d.Const
	case d.Enum != nil:
		return d.Enum[0]
	}
	switch d.Type {
	case "object":
		out := Object{}
		for _, k := range d.Required {
			out[k] = least(t, d.Properties[k])
		}
		return out
	case "array":
		out := []any{}
		for range d.MinItems {
			out = append(out, least(t, d.Items))
		}
		return out
	case "string":
		for _, s := range testTexts {
			if d.check(s, "") == nil {
				return s
			}
		}
		t.Fatalf("no text for %+v", d)
	case "integer":
		return float64(d.Minimum)
	case "number":
		return 0.0
	case "boolean":
		return true
	}
	return nil
}

// oneOf is before the number of an alternative in a laterReply.
const oneOf = "one of "

type laterReply struct {
	at    []string // the models and fields on the way
	value any      // the smallest value with testLater at that place
}

// laterReplies returns one value per list of values below a schema.
func laterReplies(t *testing.T, d *shape, inside []string) (out []laterReply) {
	add := func(name string, sub *shape, wrap func(any) any) {
		for _, r := range laterReplies(t, sub, inside) {
			out = append(out, laterReply{append([]string{name}, r.at...), wrap(r.value)})
		}
	}
	with := func(k string, v any) any {
		m := maps.Clone(least(t, d).(Object))
		m[k] = v
		return m
	}
	switch {
	case d.Ref != "":
		name := strings.TrimPrefix(d.Ref, "#/$defs/")
		if slices.Contains(inside, name) {
			return nil
		}
		inside = append(slices.Clone(inside), name)
		add(name, definitions[name], func(v any) any { return v })
	case d.OneOf != nil:
		for i, a := range d.OneOf {
			add(oneOf+fmt.Sprint(i), a, func(v any) any { return v })
		}
	case d.Enum != nil:
		return []laterReply{{nil, testLater}}
	case d.Type == "array":
		add("[]", d.Items, func(v any) any { return []any{v} })
	case d.Type == "object":
		for _, k := range slices.Sorted(maps.Keys(d.Properties)) {
			add(k, d.Properties[k], func(v any) any { return with(k, v) })
		}
		if d.extra != nil {
			key := "x"
			if d.PropertyNames != nil {
				key = least(t, d.PropertyNames).(string)
				if d.PropertyNames.Enum != nil {
					out = append(out, laterReply{[]string{"<key>"}, with(testLater, least(t, d.extra))})
				}
			}
			add("*", d.extra, func(v any) any { return with(key, v) })
		}
	}
	return out
}

// An answer passes on a later value of every list there is, also of those that
// are closed at the gateway. What a caller sends has known values only, and so
// have what a reviewer approves and what tells alternatives apart.
func TestLaterValues(t *testing.T) {
	models := map[string]bool{}
	for _, r := range Routes() {
		models[r.Response] = true
	}
	count, closed := 0, 0
	for _, model := range slices.Sorted(maps.Keys(models)) {
		for _, r := range laterReplies(t, &shape{Ref: "#/$defs/" + model}, nil) {
			raw, err := json.Marshal(r.value)
			if err != nil {
				t.Fatal(err)
			}
			if Validate(model, raw) == nil {
				t.Errorf("%v: accepted where a caller sends it", r.at)
			}
			never := slices.ContainsFunc(r.at, func(name string) bool { return unprojected[name] || strings.HasPrefix(name, oneOf) })
			atGateway := never
			for i := range r.at[1:] {
				if slices.Contains(closedLists, r.at[i]+"."+r.at[i+1]) {
					atGateway = true
					closed++
				}
			}
			if _, _, err := Project(model, raw); (err != nil) != atGateway {
				t.Errorf("%v: Project says %v", r.at, err)
			}
			got, dropped, err := ProjectAnswer(model, raw)
			if never {
				if err == nil {
					t.Errorf("%v: accepted", r.at)
				}
				continue
			}
			count++
			if err != nil || string(got) != string(raw) || dropped != nil {
				t.Errorf("%v: %v", r.at, err)
			}
			bads := []string{`"not a code"`, `""`, `7`, `null`}
			if strings.Contains(string(raw), `"`+testLater+`":`) {
				bads = bads[:2] // a key is always a text
			}
			for _, bad := range bads {
				wrong := strings.Replace(string(raw), `"`+testLater+`"`, bad, 1)
				if _, _, err := ProjectAnswer(model, []byte(wrong)); err == nil {
					t.Errorf("%v: accepted %s", r.at, bad)
				}
			}
		}
	}
	if count < 25 || closed < 5 {
		t.Fatalf("only %d lists found, %d of them closed at the gateway", count, closed)
	}
}

// The vectors of the contract: an answer passes on what only the gateway refuses.
func TestAnswerVectors(t *testing.T) {
	var v struct {
		Reply []struct {
			Name, Model, Text string
			Dropped           []string
			Projected         json.RawMessage
			Gateway           bool
		}
	}
	mustJSON(VectorsJSON(), &v)
	gateway := 0
	for _, x := range v.Reply {
		want := x.Projected
		if x.Gateway {
			gateway++
			want = json.RawMessage(x.Text)
		}
		got, dropped, err := ProjectAnswer(x.Model, []byte(x.Text))
		if want == nil {
			if err == nil {
				t.Errorf("%s: accepted", x.Name)
			}
			continue
		}
		want, _ = CanonicalJSON(want)
		if err != nil || string(got) != string(want) || !slices.Equal(dropped, x.Dropped) {
			t.Errorf("%s: %s %v %v", x.Name, got, dropped, err)
		}
	}
	if gateway == 0 {
		t.Fatal("no vector is for the gateway only")
	}
}

// Two models that no route answers with, but that the service writes: a health
// event and what a suite expects. Read as an answer, a later value stays. In a
// file that a person writes it is a mistake.
func TestLaterValuesOfOtherDocuments(t *testing.T) {
	event := least(t, &shape{Ref: "#/$defs/HealthEvent"}).(Object)
	event["routing"].(Object)["event_type"] = "workflow_a_later_event"
	for model, v := range map[string]any{
		"HealthEvent": event,
		"Expect":      Object{"state": "completed", "assertions": []any{Object{"kind": "a_later_kind", "equals": 1.0}}},
	} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if got, dropped, err := ProjectAnswer(model, raw); err != nil || string(got) != string(raw) || dropped != nil {
			t.Errorf("%s: %v", model, err)
		}
		if Validate(model, raw) == nil {
			t.Errorf("%s: accepted where a person writes it", model)
		}
	}
}

// The rules between the fields of a model hold for an answer too.
func TestAnswerRelations(t *testing.T) {
	v := EntityResult{Input: EntityInput{Type: "hostname", Value: "web"}, IndexReady: true, PossibleCount: 1, Confidence: "none", ObservedAtMS: 1700000000000}
	for ambiguous, ok := range map[bool]bool{false: true, true: false} {
		v.Ambiguous = ambiguous
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := ProjectAnswer("EntityResult", raw); (err == nil) != ok {
			t.Errorf("ambiguous %v without a match: %v", ambiguous, err)
		}
	}
}

func TestMembers(t *testing.T) {
	for _, x := range []struct {
		model, path              string
		member, optional, scalar bool
	}{
		{"CaseView", "found", true, false, true},
		{"CaseView", "merged_into", true, true, true},
		{"CaseView", "status", true, true, true}, // a list of values without a type
		{"CaseView", "tags", true, false, false},
		{"CaseView", "nothing", false, false, false},
		{"CaseView", "merged_into/x", false, false, false},
		{"EntityResult", "input", true, false, false},
		{"EntityResult", "input/type", true, false, true},
		{"CaseNoteItem", "workflow/run_id", true, true, true}, // required in an object that may be absent
	} {
		parts := strings.Split(x.path, "/")
		if m, o, s := ResultMember(x.model, parts), OptionalMember(x.model, parts), ScalarLeaf(x.model, parts); m != x.member || o != x.optional || s != x.scalar {
			t.Errorf("%s/%s: member %v, optional %v, scalar %v", x.model, x.path, m, o, s)
		}
	}
}

func TestBoundedMembers(t *testing.T) {
	for _, x := range []struct {
		model, path string
		bounded     bool
	}{
		{"CaseView", "tags", true},
		{"CaseView", "status", true},
		{"CaseNoteItem", "workflow", true},
		{"CaseView", "assignees", false}, // a list without a maximum
		{"Detection", "detect", false},   // an event may have any field
		{"CaseView", "nothing", false},
	} {
		if got := BoundedMember(x.model, strings.Split(x.path, "/")); got != x.bounded {
			t.Errorf("%s/%s: bounded %v", x.model, x.path, got)
		}
	}
}

// ValidPrincipal and the schema's rule are the same.
func TestPrincipal(t *testing.T) {
	long := strings.Repeat("k", 1024-len("apikey:"))
	for who, valid := range map[string]bool{
		"user:x": true, "apikey:k": true, "user:é:b c": true, "apikey:" + long: true, "apikey:" + long + "k": false,
		"": false, "user:": false, "apikey:": false, "svc:x": false, "User:x": false, " user:x": false, "x": false,
		"user:a\nb": false, "user:\x7f": false, "user:\x00": false,
	} {
		raw, err := Canonical(Result{Status: "ok", By: []string{who}})
		if err != nil {
			t.Fatal(err)
		}
		if got := ValidPrincipal(who); got != valid {
			t.Errorf("%.40q: %v", who, got)
		}
		if got := Validate("Result", raw) == nil; got != valid {
			t.Errorf("%.40q in a Result: %v", who, got)
		}
	}
	if ValidPrincipal("user:\xff") {
		t.Error("accepted text that is not UTF-8")
	}
}

// The detection of a new case has named fields, and an alert that a rule could not hand
// over has a known form.
func TestInputsAndAnswersOfTheNewEnvironment(t *testing.T) {
	for _, x := range []struct {
		model, raw string
		valid      bool
	}{
		{"CaseInput", `{"summary":"s","severity":"high","detection":{"detection_id":"d","cat":"c","sid":"s","hostname":"h","source":"o","priority":5}}`, true},
		{"CaseInput", `{"summary":"s","detection":{"detection_id":"d"}}`, false},
		{"CaseInput", `{"summary":"s","detection":{"detection_id":"d","cat":"c","detect":{}}}`, false},
		{"CaseInput", `{"summary":"s","detection":{"detection_id":"d","cat":"c","priority":"5"}}`, false},
		{"CaseInput", `{"summary":"s","severity":"urgent"}`, false},
		{"RuleFault", `{"reason":"key_empty","last_hour":"12","last_ms":5}`, true},
		{"RuleFault", `{"reason":"key_empty","last_hour":12,"last_ms":5}`, false},
		{"RuleFault", `{"reason":"Not a reason","last_hour":"12","last_ms":5}`, false},
		{"ReportLostStartsRequest", `{"workflow":"w","count":1,"first_ms":1,"last_ms":2,"reason":"Not a reason","idempotency_key":"k"}`, false},
	} {
		if err := Validate(x.model, []byte(x.raw)); (err == nil) != x.valid {
			t.Errorf("%s %s: %v", x.model, x.raw, err)
		}
	}
}

// Every value of the contract is one that a later list may have.
func TestKnownValuesOfAnswers(t *testing.T) {
	for name, d := range definitions {
		if strings.HasPrefix(name, answerPrefix) {
			continue
		}
		for _, v := range d.Enum {
			if !laterValue.MatchString(v) {
				t.Errorf("%s: %s", name, v)
			}
		}
		for k, p := range d.Properties {
			for _, v := range p.Enum {
				if !laterValue.MatchString(v) {
					t.Errorf("%s/%s: %s", name, k, v)
				}
			}
		}
	}
}
