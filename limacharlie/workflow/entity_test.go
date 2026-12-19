package workflow

import "testing"

func TestEntityReadOutcomes(t *testing.T) {
	input := EntityInput{Type: "hostname", Value: "desk"}
	for _, v := range []EntityResult{
		{Input: input, IndexReady: true, MatchCount: 1, EntityID: "eh_abc234", Confidence: "direct", ObservedAtMS: 1700000000000},
		{Input: input, IndexReady: true, MatchCount: 1, EntityID: "eh_abc234", Confidence: "corroborated", Approximate: true, ObservedAtMS: 1700000000000},
		{Input: input, IndexReady: true, MatchCount: 2, Ambiguous: true, Confidence: "none", ObservedAtMS: 1700000000000},
	} {
		b, err := Canonical(v)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Decode[EntityResult](b); err != nil || got != v {
			t.Fatalf("round trip %#v: %v", v, err)
		}
	}
	input.Value = "host\n"
	b, err := Canonical(input)
	if err != nil || Validate("EntityInput", b) == nil {
		t.Fatal("control character accepted", err)
	}
}

func TestEntityResultConsistency(t *testing.T) {
	complete := EntityResult{Input: EntityInput{Type: "hostname", Value: "host"}, IndexReady: true, MatchCount: 1, EntityID: "eh_real", Confidence: "direct", ObservedAtMS: 1}
	for _, alter := range []func(*EntityResult){
		func(v *EntityResult) { v.Ambiguous = true },
		func(v *EntityResult) { v.StaleSourceCount = 1 },
		func(v *EntityResult) { v.Confidence = "none" },
		func(v *EntityResult) { v.EntityID = "" },
		func(v *EntityResult) { v.IndexReady = false },
		func(v *EntityResult) { v.MatchCount = 2; v.Ambiguous = true },
		func(v *EntityResult) { v.MatchCount = 0; v.EntityID = ""; v.Confidence = "none"; v.Approximate = true },
	} {
		v := complete
		alter(&v)
		b, err := Canonical(v)
		if err != nil {
			t.Fatal(err)
		}
		if Validate("EntityResult", b) == nil {
			t.Fatalf("inconsistent result accepted %+v", v)
		}
		if _, e := Decode[EntityResult](b); e == nil {
			t.Fatalf("inconsistent result decoded %+v", v)
		}
	}
}
