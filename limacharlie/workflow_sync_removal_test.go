package limacharlie

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowPolicyRecordReferences(t *testing.T) {
	for name, data := range map[string]map[string]interface{}{
		"json": {
			"shared_connections": map[string]interface{}{"a": "c1", "b": "c2"},
			"tables":             map[string]interface{}{"t1": "read"},
			"require_tests":      true,
			"ai_agents":          []interface{}{"ag"},
			"identity":           "hive://secret/id",
		},
		"yaml": {
			"shared_connections": map[interface{}]interface{}{"a": "c1", "b": "c2"},
			"tables":             map[interface{}]interface{}{"t1": "read"},
			"require_tests":      true,
			"ai_agents":          []string{"ag"},
			"identity":           "hive://secret/id",
		},
	} {
		require.Equal(t, []string{
			"ai_agent/ag", "secret/id",
			WorkflowHive + "/inv", WorkflowConnectionHive + "/c1", WorkflowConnectionHive + "/c2",
			WorkflowLibraryHive + "/inv", WorkflowTableHive + "/t1",
		}, recordReferences(WorkflowPolicyHive, "inv", data), name)
	}
	// Without require_tests the tests record is not used; malformed fields
	// name nothing.
	require.Equal(t, []string{WorkflowHive + "/inv"}, recordReferences(WorkflowPolicyHive, "inv", map[string]interface{}{
		"require_tests": false, "shared_connections": []interface{}{"x"}, "tables": "t", "ai_agents": map[string]interface{}{"a": "b"},
	}))
	// Only a policy names records by plain slug.
	require.Empty(t, recordReferences(WorkflowHive, "inv", map[string]interface{}{"shared_connections": map[string]interface{}{"a": "c"}}))
}

// Requests that carry caller values never print them when formatted.
func TestWorkflowRequestValuesRedacted(t *testing.T) {
	const secretValue = "do-not-log-me"
	preview := wf.PreviewReadRequest{Workflow: "inv", Inputs: map[string]any{"sid": secretValue}}
	change := wf.ChangeRecordRequest{Table: "t", Key: "k", Value: map[string]any{"h": secretValue}}
	for _, v := range []interface{}{preview, &preview, change, &change} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			require.NotContains(t, fmt.Sprintf(verb, v), secretValue, verb)
		}
	}
}

type rowCount int16

func TestValidateWorkflowTableRowNumbers(t *testing.T) {
	table := WorkflowTable{Columns: map[string]string{"n": "number"}, TTLSeconds: 60}
	for _, v := range []any{int8(-1), int16(2), int32(3), int64(4), int(5), uint(6), uint8(7), uint16(8), uint32(9), uint64(10),
		float32(1.5), 2.5, rowCount(3), json.Number("12"), json.Number("-1.5e3"), json.Number("0")} {
		require.NoError(t, ValidateWorkflowTableRow(table, map[string]any{"n": v}), "%T %v", v, v)
	}
	for _, v := range []any{json.Number("abc"), json.Number(""), json.Number("NaN"), json.Number("Inf"), json.Number("0x10"),
		json.Number("1e400"), json.Number(`"1"`), json.Number("01"), json.Number("1 "), json.Number("true"),
		math.NaN(), math.Inf(1), float32(math.Inf(-1)), "1", true, []any{1}} {
		require.Error(t, ValidateWorkflowTableRow(table, map[string]any{"n": v}), "%T %v", v, v)
	}
}
