package limacharlie

import (
	"io"
	"net/http"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func workflowChildRun(id, parent string) wf.Run {
	return wf.Run{
		RunID: id, Workflow: "notify", State: "completed", Revision: "3", Trigger: "subflow", ReleaseSHA256: oldArtifact,
		ArtifactSHA256: oldArtifact, BindingsSHA256: oldArtifact, CreatedMS: 1, DeadlineMS: 2, ParentRunID: parent,
	}
}

func TestWorkflowListChildRuns(t *testing.T) {
	parent, child := oldArtifact, workflowChildRun(newArtifact, oldArtifact)
	pages := []wf.RunPage{
		{Items: []wf.Run{}, Cursor: "c1", NotKept: 2},
		{Items: []wf.Run{child}, Cursor: "c2"},
		{Items: []wf.Run{}, Cursor: "c3"},
		{Items: []wf.Run{}, NotKept: 1},
	}
	var bodies []string
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		return workflowResponse(200, pages[len(bodies)-1])
	})
	var runs []wf.Run
	var notKept uint64
	err := org.WorkflowListRunsPages(t.Context(), wf.ListRunsRequest{ParentRunID: parent}, 10, func(p *wf.RunPage) error {
		runs = append(runs, p.Items...)
		notKept += p.NotKept
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, []wf.Run{child}, runs, "an empty page with a cursor is not the end")
	require.EqualValues(t, 3, notKept)
	require.Len(t, bodies, 4)
	require.JSONEq(t, `{"parent_run_id":"`+parent+`"}`, bodies[0])
	require.JSONEq(t, `{"parent_run_id":"`+parent+`","cursor":"c3"}`, bodies[3], "it goes with no other filter")

	org = workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		return workflowResponse(200, wf.RunPage{Items: []wf.Run{workflowChildRun(newArtifact, newArtifact)}})
	})
	_, err = org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{ParentRunID: parent})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err), "a run of another parent")
}

func TestWorkflowListRunsInTheOrderOfTheirWaits(t *testing.T) {
	run := workflowChildRun(newArtifact, "")
	run.State, run.WaitsFor, run.WaitingSinceMS = "waiting", &[]string{"approval"}, 5
	page := wf.RunPage{Items: []wf.Run{run}, Incomplete: true}
	var body []byte
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		body, _ = io.ReadAll(r.Body)
		return workflowResponse(200, page)
	})
	got, err := org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{State: "needs_person", TopLevel: true, Order: "wait_oldest"})
	require.NoError(t, err)
	require.Equal(t, page, *got)
	require.JSONEq(t, `{"state":"needs_person","top_level":true,"order":"wait_oldest"}`, string(body))
	body = nil
	_, err = org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{Order: "oldest"})
	require.ErrorIs(t, err, ErrWorkflowRequest)
	require.Nil(t, body, "a request with an error is not sent")
}

func TestWorkflowWhyAnApprovalOrAListIsClosed(t *testing.T) {
	approval := func(org *Organization) error {
		_, err := org.WorkflowGetApproval(t.Context(), wf.GetApprovalRequest{RunID: newArtifact, ApprovalID: oldArtifact})
		return err
	}
	children := func(org *Organization) error {
		_, err := org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{ParentRunID: oldArtifact})
		return err
	}
	for _, tc := range []struct {
		status                         int
		code, reason, field, says, all string
		call                           func(*Organization) error
	}{
		{403, "denied", "APPROVAL_DECIDED", "approval_id", "the approval was already decided", "workflow: denied APPROVAL_DECIDED (HTTP 403): the approval was already decided", approval},
		{403, "denied", "APPROVAL_EXPIRED", "approval_id", "", "workflow: denied APPROVAL_EXPIRED (HTTP 403): field approval_id", approval},
		{403, "denied", "RUN_CANCELLED", "run_id", "", "workflow: denied RUN_CANCELLED (HTTP 403): field run_id", approval},
		{403, "denied", "RUN_ENDED", "run_id", "", "workflow: denied RUN_ENDED (HTTP 403): field run_id", approval},
		{404, "not_found", "HISTORY_GONE", "parent_run_id", "", "workflow: not_found HISTORY_GONE (HTTP 404): field parent_run_id", children},
		// It may as well be a missing permission.
		{403, "denied", "", "", "", "workflow: denied (HTTP 403)", approval},
	} {
		body := map[string]any{"error_code": tc.code, "retryable": false}
		for k, v := range map[string]string{"reason_code": tc.reason, "field": tc.field, "message": tc.says} {
			if v != "" {
				body[k] = v
			}
		}
		err := tc.call(workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(tc.status, body) }))
		var refused *WorkflowError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, []string{tc.code, tc.reason, tc.field}, []string{refused.Code, refused.Reason, refused.Field})
		require.EqualError(t, err, tc.all)
	}
}

func TestWorkflowConsoleFieldsOfAnswers(t *testing.T) {
	stale := &wf.StaleReference{Kind: "table", Name: "notes"}
	status := wf.ActivationStatus{Workflow: "demo", State: "blocked", Reason: "STALE_REFERENCES", StaleReference: stale}
	expired := wf.ActivationStatus{Workflow: "demo", State: "disabled", Reason: "POLICY_DISABLED", DisabledBecause: "expired", ExpiredAtMS: 5}
	stop := func(at uint64) wf.Stop {
		return wf.Stop{StopID: testStopID, Scope: "everything", By: "user:a", AtMS: at}
	}
	first := stop(9)
	stopped := wf.ActivationStatus{
		Workflow: "demo", State: "blocked", Reason: "STOPPED", Stop: &first, OtherStops: []wf.Stop{stop(8)}, OtherStopsMore: 3,
		EarlierStops: []wf.EarlierStop{{Stop: stop(7), Lifted: &wf.StopLift{By: "user:b", Reason: "fixed", AtMS: 8}}, {Stop: stop(6)}}, EarlierStopsMore: true,
	}
	for _, want := range []wf.ActivationStatus{status, expired, stopped} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, want) })
		got, err := org.WorkflowGetActivationStatus(t.Context(), wf.GetActivationStatusRequest{Workflow: "demo"})
		require.NoError(t, err)
		require.Equal(t, want, *got)
	}

	// A policy that expired while the answer was on its way.
	ended := wf.ActivationStatus{Workflow: "demo", State: "ready", ExpiresAtMS: 5}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, ended) })
	one, err := org.WorkflowGetActivationStatus(t.Context(), wf.GetActivationStatusRequest{Workflow: "demo"})
	require.NoError(t, err)
	require.Equal(t, ended, *one)
	page := wf.ActivationStatusPage{Items: []wf.ActivationStatus{ended}}
	org = workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, page) })
	all, err := org.WorkflowListActivationStatus(t.Context(), wf.ListActivationStatusRequest{Workflow: "demo"})
	require.NoError(t, err)
	require.Equal(t, page, *all)

	at := wf.Occurrence{StepID: "send", Path: []wf.PathItem{}, Attempt: 1}
	jobs := wf.JobPage{Items: []wf.Job{
		{JobID: oldArtifact, At: at, State: "needs_resolution", Revision: "3", EndedMS: 5, Address: []wf.AddressPart{
			{Text: "/tickets/"}, {Text: "7", Filled: true}, {Text: "?key="}, {Text: "[REDACTED]", Hidden: true},
		}},
		{JobID: newArtifact, At: at, State: "needs_resolution", Revision: "3", AddressWithheld: true},
	}}
	org = workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, jobs) })
	got, err := org.WorkflowListJobs(t.Context(), wf.ListJobsRequest{RunID: oldArtifact})
	require.NoError(t, err)
	require.Equal(t, jobs, *got)

	graph := wf.RunGraph{RunID: oldArtifact, Incomplete: true, Items: []wf.GraphNode{{
		StepID: "send", Scope: []string{}, Use: "lc/subflow", States: map[string]uint64{"completed": 7}, Attempts: 7,
		JobIds: []string{}, ChildRunIds: []string{newArtifact}, ChildRuns: 7,
	}}}
	org = workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, graph) })
	shown, err := org.WorkflowGetRunGraph(t.Context(), wf.GetRunGraphRequest{RunID: oldArtifact})
	require.NoError(t, err)
	require.Equal(t, graph, *shown)
}
