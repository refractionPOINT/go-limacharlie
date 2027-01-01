package limacharlie

import (
	"io"
	"net/http"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowListRunsByWait(t *testing.T) {
	run := wf.Run{
		RunID: oldArtifact, Workflow: "triage", State: "waiting", Revision: "3", Trigger: "dr", ReleaseSHA256: oldArtifact,
		ArtifactSHA256: oldArtifact, BindingsSHA256: oldArtifact, CreatedMS: 1, DeadlineMS: 2, WaitsFor: &[]string{"approval", "unknown"},
	}
	counts := &wf.WaitCounts{
		Approval: wf.WaitCount{Runs: 3}, Signal: wf.WaitCount{Runs: 2, Incomplete: true}, Outcome: wf.WaitCount{Runs: 1},
		ApprovalOrOutcome: wf.WaitCount{Runs: 4}, Unknown: wf.WaitCount{Runs: 1},
	}
	var bodies []string
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		if len(bodies) == 1 {
			return workflowResponse(200, wf.RunPage{Items: []wf.Run{}, Cursor: "next", WaitCounts: counts})
		}
		return workflowResponse(200, wf.RunPage{Items: []wf.Run{run}})
	})
	in := wf.ListRunsRequest{State: "needs_person", TopLevel: true, WaitsFor: []string{"approval", "outcome"}, WaitCounts: true}
	var got []*wf.RunPage
	err := org.WorkflowListRunsPages(t.Context(), in, 5, func(p *wf.RunPage) error {
		got = append(got, p)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, counts, got[0].WaitCounts)
	require.Nil(t, got[1].WaitCounts)
	require.Equal(t, []wf.Run{run}, got[1].Items)
	require.JSONEq(t, `{"state":"needs_person","top_level":true,"waits_for":["approval","outcome"],"wait_counts":true}`, bodies[0])
	require.JSONEq(t, `{"state":"needs_person","top_level":true,"waits_for":["approval","outcome"],"cursor":"next"}`, bodies[1],
		"every page has the filter, and only the first one asks to count")

	// unknown is a kind of an answer, not a filter.
	for _, wrong := range [][]string{{"unknown"}, {"aproval"}, {"signal", "signal"}} {
		_, err = org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{State: "needs_person", TopLevel: true, WaitsFor: wrong})
		require.ErrorIs(t, err, ErrWorkflowRequest)
	}
	require.Len(t, bodies, 2, "a request with an error is not sent")
}

func TestWorkflowFieldOfALaterService(t *testing.T) {
	for _, tc := range []struct{ field, sentence, want string }{
		{"waits_for", "waits_for is not a known field; the known fields are state and workflow", "this region does not support waits_for yet"},
		{"waits_for", "waits_for needs state needs_person", "waits_for needs state needs_person"},
		{"waits_for", "another is not a known field", "another is not a known field"},
		{"", "a field whose name is not shown is not a known field", "a field whose name is not shown is not a known field"},
		{"input.hots", "input.hots is not a known field; did you mean host?", "input.hots is not a known field; did you mean host?"},
	} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
			body := map[string]any{"error_code": "invalid", "retryable": false, "reason_code": "REQUEST_INVALID", "message": tc.sentence}
			if tc.field != "" {
				body["field"] = tc.field
			}
			return workflowResponse(400, body)
		})
		_, err := org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{WaitsFor: []string{"signal"}})
		var refused *WorkflowError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, tc.want, refused.Message)
		require.Equal(t, []string{"invalid", "REQUEST_INVALID", tc.field}, []string{refused.Code, refused.Reason, refused.Field})
	}
}

func TestWorkflowHealthBlockingChild(t *testing.T) {
	health := wf.Health{
		Workflow: "parent", Active: "0", Waiting: "0", PendingKeys: "0", QueuedEvents: "0", StartsLastHour: "0", EventsLastHour: "0",
		FailuresLastHour: "0", RefusalsLastHour: map[string]string{}, State: "ok", Alerts: []string{},
		BlockingChild: "notify",
	}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, health) })
	got, err := org.WorkflowGetHealth(t.Context(), wf.GetHealthRequest{Workflow: "parent"})
	require.NoError(t, err)
	require.Equal(t, "notify", got.BlockingChild)
}
