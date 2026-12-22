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
	"2026-12-01T00:00:00Z", "00o" + strings.Repeat("a", 17), "00u" + strings.Repeat("a", 17), "abc"}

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
			add(fmt.Sprint(i), a, func(v any) any { return v })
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

// An answer passes on a later value of every list there is. What a caller
// sends has known values only, and so has what a reviewer approves.
func TestLaterValues(t *testing.T) {
	models := map[string]bool{}
	for _, r := range Routes() {
		models[r.Response] = true
	}
	count := 0
	for _, model := range slices.Sorted(maps.Keys(models)) {
		for _, r := range laterReplies(t, &shape{Ref: "#/$defs/" + model}, nil) {
			raw, err := json.Marshal(r.value)
			if err != nil {
				t.Fatal(err)
			}
			if Validate(model, raw) == nil {
				t.Errorf("%v: accepted where a caller sends it", r.at)
			}
			if _, _, err := Project(model, raw); err == nil {
				t.Errorf("%v: accepted by Project", r.at)
			}
			got, dropped, err := ProjectAnswer(model, raw)
			if slices.ContainsFunc(r.at, func(name string) bool { return unprojected[name] }) {
				if err == nil {
					t.Errorf("%v: shown to a reviewer", r.at)
				}
				continue
			}
			count++
			if err != nil || string(got) != string(raw) || dropped != nil {
				t.Errorf("%v: %v", r.at, err)
			}
			for _, bad := range []string{`"not a code"`, `""`, `7`, `null`} {
				if key := `"` + testLater + `":`; strings.Contains(string(raw), key) {
					bad = `"not a code":`
					raw = []byte(strings.Replace(string(raw), key, bad, 1))
				}
				wrong := strings.Replace(string(raw), `"`+testLater+`"`, bad, 1)
				if _, _, err := ProjectAnswer(model, []byte(wrong)); err == nil {
					t.Errorf("%v: accepted %s", r.at, bad)
				}
			}
		}
	}
	if count < 25 {
		t.Fatalf("only %d lists found", count)
	}
}

// Every value of the contract is one that a later list may have.
func TestKnownValuesOfAnswers(t *testing.T) {
	for name, d := range definitions {
		if strings.HasPrefix(name, laterPrefix) {
			continue
		}
		for _, v := range d.Enum {
			if err := definitions[answerName(name)].check(v, ""); err != nil {
				t.Errorf("%s: %s", name, v)
			}
		}
		for k, p := range d.Properties {
			for _, v := range p.Enum {
				if err := definitions[answerName(name)].Properties[k].check(v, ""); err != nil {
					t.Errorf("%s/%s: %s", name, k, v)
				}
			}
		}
	}
}
