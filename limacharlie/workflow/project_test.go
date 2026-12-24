package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// The rules of a reply with unknown fields, from the vectors that every
// reader of replies shares.
func TestProject(t *testing.T) {
	var v struct {
		Reply []struct {
			Name, Model, Text string
			Dropped           []string
			Projected         json.RawMessage
			// Later: the reply has a value that this version does not know.
			Later bool
		}
	}
	mustJSON(VectorsJSON(), &v)
	if len(v.Reply) < 20 {
		t.Fatal(len(v.Reply))
	}
	for _, x := range v.Reply {
		t.Run(x.Name, func(t *testing.T) {
			got, dropped, err := Project(x.Model, []byte(x.Text))
			if x.Projected == nil {
				if err == nil || got != nil || dropped != nil {
					t.Fatal(string(got), dropped, err)
				}
				return
			}
			want, _ := CanonicalJSON(x.Projected)
			if err != nil || string(got) != string(want) || !slices.Equal(dropped, x.Dropped) {
				t.Fatalf("%s\n%s\n%v %v", got, want, dropped, err)
			}
			if (Validate(x.Model, got) != nil) != x.Later || len(dropped) > 0 && Validate(x.Model, []byte(x.Text)) == nil {
				t.Fatal("not strict")
			}
			if again, more, err := Project(x.Model, got); err != nil || more != nil || string(again) != string(got) {
				t.Fatal(string(again), more, err)
			}
		})
	}
}

// An accepted reply is not re-encoded: a reader sends on what it received.
func TestProjectKeepsTheBytes(t *testing.T) {
	const raw = `{ "retryable":false, "error_code":"denied" }`
	got, dropped, err := Project("Error", []byte(raw))
	if err != nil || string(got) != raw || dropped != nil {
		t.Fatal(string(got), dropped, err)
	}
	if _, _, err := Project("NoSuchModel", []byte(`{}`)); err == nil {
		t.Fatal("unknown model")
	}
}

func TestDecodeReply(t *testing.T) {
	got, dropped, err := DecodeReply[Error]([]byte(`{"error_code":"denied","retryable":true,"debug":"private"}`))
	if err != nil || got != (Error{ErrorCode: "denied", Retryable: true}) || !slices.Equal(dropped, []string{"/debug"}) {
		t.Fatal(got, dropped, err)
	}
	if got, _, err := DecodeReply[Error]([]byte(`{"error_code":"denied","debug":1}`)); err == nil || got != (Error{}) {
		t.Fatal(got, err)
	}
	// Requests and evidence keep the strict readers.
	if _, err := Decode[Error]([]byte(`{"error_code":"denied","retryable":true,"debug":1}`)); err == nil {
		t.Fatal("Decode is strict")
	}
}

// Every reply of the contract tolerates a field that this version does not
// know, except inside what a person approves.
func TestProjectCoversEveryReply(t *testing.T) {
	for op, r := range Routes() {
		if d := definitions[r.Response]; d.Type == "object" && d.extra == nil && len(d.Additional) == 0 {
			t.Error(op, "has an open reply: an unknown field would reach the caller")
		}
	}
	for name := range unprojected {
		if d := definitions[name]; d == nil || string(d.Additional) != "false" {
			t.Fatal(name)
		}
	}
}

// Nested alternatives must not multiply the work: each level decides on the
// keys that tell them apart.
func TestProjectNestedAlternatives(t *testing.T) {
	inner := `{"literal":1,"note":1}`
	for range 25 {
		inner = `{"op":"not","args":[` + inner + `],"note":1}`
	}
	got, dropped, err := Project("Value", []byte(inner))
	if err != nil || strings.Contains(string(got), "note") || len(dropped) != 26 {
		t.Fatal(len(dropped), err)
	}
}
