package workflow

import (
	"errors"
	"strings"
	"testing"
)

// The content of a library record is itself JSON, which the schema cannot say.
func TestWorkflowLibrary(t *testing.T) {
	hash := strings.Repeat("a", 64)
	suite := `{"version":2,"artifact_sha256":"` + hash + `","suite_sha256":"` + hash + `"}`
	for name, tc := range map[string]struct {
		in WorkflowLibrary
		ok bool
	}{
		"canvas":        {WorkflowLibrary{Kind: "canvas", Content: `{"nodes":[]}`}, true},
		"suite":         {WorkflowLibrary{Kind: "tests", Content: suite, Workflow: "notify"}, true},
		"not JSON":      {WorkflowLibrary{Kind: "canvas", Content: "nodes: []"}, false},
		"a list":        {WorkflowLibrary{Kind: "canvas", Content: "[]"}, false},
		"no suite":      {WorkflowLibrary{Kind: "tests", Content: `{"version":2}`}, false},
		"another kind":  {WorkflowLibrary{Kind: "test", Content: "{}"}, false},
		"duplicate key": {WorkflowLibrary{Kind: "canvas", Content: `{"a":1,"a":2}`}, false},
	} {
		raw, err := Canonical(tc.in)
		if err != nil {
			t.Fatal(name, err)
		}
		got, err := Decode[WorkflowLibrary](raw)
		if tc.ok != (err == nil) || !tc.ok && !errors.Is(err, Invalid) || tc.ok && got != tc.in {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}
