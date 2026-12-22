package limacharlie

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowListRunsWithHandledFailures(t *testing.T) {
	run := wf.Run{
		RunID: oldArtifact, Workflow: "demo", State: "completed", Revision: "1", Trigger: "manual", ReleaseSHA256: oldArtifact,
		ArtifactSHA256: newArtifact, BindingsSHA256: oldArtifact, CreatedMS: 1, DeadlineMS: 2,
		HandledFailures: &wf.HandledFailures{Count: 2, StepID: "open_ticket", Reason: "http_refused"},
	}
	var bodies []string
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		page := wf.RunPage{Items: []wf.Run{run}}
		if len(bodies) == 1 {
			page.Cursor = "next"
		}
		return workflowResponse(200, page)
	})
	var got []wf.Run
	err := org.WorkflowListRunsPages(t.Context(), wf.ListRunsRequest{HandledFailures: true}, 2, func(p *wf.RunPage) error {
		got = append(got, p.Items...)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, []wf.Run{run, run}, got)
	require.Len(t, bodies, 2)
	require.JSONEq(t, `{"handled_failures":true}`, bodies[0])
	require.JSONEq(t, `{"handled_failures":true,"cursor":"next"}`, bodies[1], "each page keeps the filter")

	_, err = org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{})
	require.NoError(t, err)
	require.JSONEq(t, `{}`, bodies[2], "an older service gets no field that it does not know")
}

func TestCaughtFailure(t *testing.T) {
	raw := []byte(`{"step":"open_ticket","reason":"http_refused","status":422,"detail":"The service refused it.","attempts":1,"response":{"status":422}}`)
	failure, err := wf.Decode[wf.CaughtFailure](raw)
	require.NoError(t, err)
	require.EqualValues(t, 422, failure.Status)
	again, err := json.Marshal(failure)
	require.NoError(t, err)
	require.JSONEq(t, string(raw), string(again))
	_, err = wf.Decode[wf.CaughtFailure]([]byte(`{"step":"open_ticket","reason":"not_sent"}`))
	require.Error(t, err)
}
