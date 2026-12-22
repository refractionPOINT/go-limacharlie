package limacharlie

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

// Requests that carry caller values never print them when formatted.
func TestWorkflowRequestValuesRedacted(t *testing.T) {
	const secretValue = "do-not-log-me"
	preview := wf.PreviewReadRequest{Workflow: "inv", Inputs: map[string]any{"sid": secretValue}}
	change := wf.ChangeRecordsRequest{Ops: []wf.RecordOp{{Table: "t", Key: "k", Op: "put", Value: map[string]any{"h": secretValue}}}}
	changed := wf.RecordChanges{OK: true, Results: []wf.RecordResult{{Table: "t", Key: "k", Action: "put", Value: map[string]any{"h": secretValue}}}}
	io := wf.StepIO{Available: true, Input: []byte(`"` + secretValue + `"`)}
	side := wf.StepSide{State: "completed", Output: []byte(`"` + secretValue + `"`)}
	divergence := wf.Divergence{Recorded: &side, Candidate: &side}
	answer := WorkflowAnswer{Operation: "get_replay", Body: []byte(`"` + secretValue + `"`)}
	for _, v := range []interface{}{preview, &preview, change, &change, changed, &changed, io, &io, side, &side, divergence, answer, &answer} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			require.NotContains(t, fmt.Sprintf(verb, v), secretValue, verb)
		}
	}
}

type rowCount int16

func TestValidateWorkflowTableRowNumbers(t *testing.T) {
	ttl := uint64(60)
	table := WorkflowTable{Columns: map[string]string{"n": "number"}, TtlSeconds: &ttl}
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
