package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// The optional permissions of an operation are offered when somebody builds a policy, with
// the text that says what is missing without each.
func TestOptionalPermissions(t *testing.T) {
	some := 0
	for name, op := range DefaultCatalog().Operations {
		if op.OptionalPermissions != nil && len(op.OptionalPermissions) == 0 {
			t.Error(name, "has an empty list, which is no list")
		}
		for permission, without := range op.OptionalPermissions {
			some++
			if slices.Contains(op.Permissions, permission) {
				t.Errorf("%s needs %s, and works without it", name, permission)
			}
			if !strings.HasPrefix(without, "Without it") || len(without) > 200 || strings.ContainsAny(without, "\r\n") {
				t.Errorf("%s: %s: %q", name, permission, without)
			}
		}
	}
	if some == 0 {
		t.Error("no operation has any")
	}
}

// The ID of an entity and text from outside are found by the names of their definitions.
func TestEntityMarks(t *testing.T) {
	var s struct {
		Defs map[string]struct {
			Properties map[string]json.RawMessage
		} `json:"$defs"`
	}
	mustJSON(schema, &s)
	outside := map[string]string{"EntityCandidate.name": "outside_name", "EntityCard.name": "outside_name", "EntityRelated.name": "outside_name",
		"EntityIdentifier.value": "outside_identifier", "EntityLogon.account": "outside_account", "EntityLogon.hostname": "outside_hostname",
		"EntityDetection.hostname": "outside_hostname", "EntitySensor.hostname": "outside_hostname"}
	found := 0
	for name, d := range s.Defs {
		if !strings.HasPrefix(name, "Entity") {
			continue
		}
		for member, raw := range d.Properties {
			at, want := name+"."+member, ""
			if member == "entity_id" {
				want = "entity_id"
			} else {
				want = outside[at]
			}
			if want != "" {
				found++
				if got := string(raw); strings.Join(strings.Fields(got), "") != `{"$ref":"#/$defs/`+want+`"}` {
					t.Errorf("%s: %s, want a reference to %s", at, got, want)
				}
			}
		}
	}
	if found < len(outside)+8 {
		t.Error("only", found, "marks")
	}
}
