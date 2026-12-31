package workflow

import (
	"encoding/json"
	"maps"
	"testing"
)

// The digest that a fleet view compares: one per group of equal policies, and
// the same as the independent vectors.
func TestPolicyComparisonVectors(t *testing.T) {
	var v struct {
		Cases []struct {
			Group        int
			Policy       json.RawMessage
			PolicySHA256 string `json:"policy_sha256"`
		} `json:"policy_comparison"`
	}
	mustJSON(VectorsJSON(), &v)
	groups := map[int]string{}
	for i, x := range v.Cases {
		got, err := PolicyComparison(x.Policy)
		if err != nil || got != x.PolicySHA256 {
			t.Fatal(i, string(x.Policy), got, err)
		}
		if want, ok := groups[x.Group]; ok && got != want {
			t.Fatal("one group, two digests", i)
		}
		groups[x.Group] = got
	}
	seen := map[string]bool{}
	for _, id := range groups {
		seen[id] = true
	}
	if len(groups) < 5 || len(seen) != len(groups) {
		t.Fatal(groups)
	}
	if _, err := PolicyComparison([]byte(`{"version":3}`)); err != Invalid {
		t.Fatal(err)
	}
}

// Every field of a policy is either left out of the digest or counts. A field
// added to the contract must be put in one of the two.
func TestPolicyComparisonFields(t *testing.T) {
	const oid = "00000000-0000-4000-8000-000000000001"
	sha := Hash([]byte("x"))
	base := Object{"version": 3, "package_sha256": sha, "profile": "standard", "profile_sha256": sha}
	digest := func(p Object) string {
		raw, err := Canonical(p)
		if err != nil {
			t.Fatal(err)
		}
		id, err := PolicyComparison(raw)
		if err != nil {
			t.Fatal(string(raw), err)
		}
		return id
	}
	want := digest(base)
	local := Object{"paused": true, "max_active": 3, "max_starts_per_hour": 4, "max_events_per_hour": 5, "max_events_per_source_hour": 6,
		"queue": Object{"max_total": 10}, "source_orgs": []any{oid}, "keep_releases": 4, "max_start_delay_seconds": 60, "owner": "team", "monitor": Object{"failures": true},
		"approvers":      []any{"ana@provider.example"},
		"package_sha256": Hash([]byte("y")), "profile": "other", "profile_sha256": Hash([]byte("z"))}
	counts := Object{"allow_manual": true, "dr_rules": []any{"general.a"}, "identity": "hive://secret/a", "http_hosts": []any{"a.example.com"},
		"extensions": []any{"ext-a/create"}, "allow_schedule": true, "allow_subflow": true, "webhook_secret": "hive://secret/a",
		"connections":     Object{"a": Object{"host": "a.example.com", "secret": "hive://secret/a", "kind": "bearer"}},
		"inspect_seconds": 60, "inspect_fields": []any{"input.a"}, "shared_connections": Object{"a": "b"}, "require_review": true,
		"tables": Object{"a": "read"}, "ai_agents": []any{"a"}, "ai_max_budget_usd": 1.5, "ai_max_steps": 3, "private_actions": []any{"a"},
		"operations": []any{"sensor.get@2"}, "activity_classes": []any{"small"}, "targets": Object{"a": Object{"oid": oid, "api_key": "hive://secret/a"}},
		"limits": Object{"run_seconds": 60}, "capture": Object{"fields": []any{"input.a"}, "retention_seconds": 60, "required": false},
		"inspect_step_values": true}
	var schema struct {
		Defs map[string]struct{ Properties map[string]any } `json:"$defs"`
	}
	mustJSON(SchemaJSON(), &schema)
	for k := range schema.Defs["Policy"].Properties {
		changed := maps.Clone(base)
		if v, ok := local[k]; ok {
			changed[k] = v
			if digest(changed) != want {
				t.Error(k, "changes the digest")
			}
		} else if v, ok := counts[k]; ok {
			changed[k] = v
			if digest(changed) == want {
				t.Error(k, "does not change the digest")
			}
		} else if k != "version" {
			t.Error(k, "is not in this test")
		}
	}
}
