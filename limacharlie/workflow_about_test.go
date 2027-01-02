package limacharlie

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowFindRuns(t *testing.T) {
	run := workflowChildRun(newArtifact, "")
	run.About = &wf.RunAbout{
		Subject: "Isolate ws-14", SubjectFrom: "workflow",
		Sensor: &wf.RunSensor{Sid: testOID, Hostname: "ws-14", From: "event"}, Case: &wf.RunCase{Number: 4411, From: "workflow"},
	}
	pages := []wf.RunPage{{Items: []wf.Run{}, Cursor: "c1"}, {Items: []wf.Run{run}}}
	var bodies []string
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		return workflowResponse(200, pages[len(bodies)-1])
	})
	var got []wf.RunPage
	err := org.WorkflowListRunsPages(t.Context(), wf.ListRunsRequest{Find: "WS-14", FindIn: "sensor", Workflow: "notify"}, 5, func(p *wf.RunPage) error {
		got = append(got, *p)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, pages, got)
	require.JSONEq(t, `{"find":"WS-14","find_in":"sensor","workflow":"notify"}`, bodies[0])
	require.JSONEq(t, `{"find":"WS-14","find_in":"sensor","workflow":"notify","cursor":"c1"}`, bodies[1])

	bodies = nil
	for _, in := range []wf.ListRunsRequest{{Find: "a\nb"}, {Find: strings.Repeat("x", 257)}, {Find: "a", FindIn: "host"}} {
		_, err := org.WorkflowListRuns(t.Context(), in)
		require.ErrorIs(t, err, ErrWorkflowRequest)
	}
	require.Empty(t, bodies, "a text that no run can have is not sent")
}

func TestWorkflowListRunChanges(t *testing.T) {
	change := wf.RunChange{
		ChangeID: "c1", RunID: oldArtifact, Workflow: "contain", At: wf.Occurrence{StepID: "isolate", Path: []wf.PathItem{}, Attempt: 1},
		Operation: "sensor.isolate@1", State: "applied", SentMS: 5, TargetSensor: &wf.TargetSensor{Sid: testOID, Hostname: "ws-14"},
		Undo: &wf.ChangeUndo{State: "owed", DueMS: 9, ObligationID: "o1"}, AIAsks: []string{"verdict"},
	}
	below := change
	below.ChangeID, below.RunID, below.Workflow, below.State = "c2", newArtifact, "tell", "unclear"
	change.HostIsolated = true
	counts := wf.ChangeCounts{Applied: 1, Unclear: 1, HostsIsolated: 1}
	pages := []wf.RunChanges{
		{Complete: true, Counts: counts, Items: []wf.RunChange{change}, Cursor: "c1"},
		{Complete: true, Counts: counts, Items: []wf.RunChange{below}},
	}
	calls := 0
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.True(t, strings.HasSuffix(r.URL.Path, "/runs/"+oldArtifact+"/changes"), r.URL.Path)
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"hosts_isolated":true`)
		calls++
		return workflowResponse(200, pages[calls-1])
	})
	var got []wf.RunChanges
	err := org.WorkflowListRunChangesPages(t.Context(), wf.ListRunChangesRequest{RunID: oldArtifact, HostsIsolated: true}, 5, func(p *wf.RunChanges) error {
		got = append(got, *p)
		return nil
	})
	require.NoError(t, err, "a run that this one started has an ID of its own")
	require.Equal(t, pages, got)

	// A row without a usable run is not shown.
	change.RunID = "r1"
	org = workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		return workflowResponse(200, wf.RunChanges{Complete: true, Counts: counts, Items: []wf.RunChange{change}})
	})
	_, err = org.WorkflowListRunChanges(t.Context(), wf.ListRunChangesRequest{RunID: oldArtifact})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))

	// Only this list has rows of other runs.
	org = workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		return workflowResponse(200, wf.RunGraph{RunID: newArtifact, Items: []wf.GraphNode{}})
	})
	_, err = org.WorkflowGetRunGraph(t.Context(), wf.GetRunGraphRequest{RunID: oldArtifact})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))
}

func TestWorkflowWhyAnApprovalIsAsked(t *testing.T) {
	no := false
	detail := wf.ApprovalDetail{
		ApprovalID: oldArtifact, IntentSHA256: oldArtifact, Operation: "sensor.isolate@1", Binding: "demo", TargetRef: oldArtifact,
		ArgumentsSHA256: oldArtifact, Quorum: 1, ExpiresAtMS: uint64(time.Now().Add(time.Hour).UnixMilli()), Fields: wf.Object{"sid": testOID},
		About: &wf.RunAbout{Subject: "Isolate ws-14", SubjectFrom: "workflow"},
		Reason: &wf.ApprovalReason{
			Text: `The AI says "malicious"`, Parts: []wf.ReasonPart{{Text: "The AI says "}, {Text: "malicious", Name: "verdict"}},
		},
		Deciders: &wf.Deciders{Entries: []string{"ana@provider.example"}}, MayDecide: &no, CannotApprove: "connection_changed",
	}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, detail) })
	got, err := org.WorkflowGetApproval(t.Context(), wf.GetApprovalRequest{RunID: newArtifact, ApprovalID: oldArtifact})
	require.NoError(t, err)
	require.Equal(t, detail, *got)
}

func TestWorkflowStoppedStatus(t *testing.T) {
	stopped := wf.ActivationStatus{
		Workflow: "demo", State: "revoked", Reason: "RELEASE_REVOKED",
		Stop: &wf.Stop{StopID: testOID, Scope: "workflow", By: "user:a", Reason: "It tags the wrong hosts.", AtMS: 5},
	}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, stopped) })
	got, err := org.WorkflowGetActivationStatus(t.Context(), wf.GetActivationStatusRequest{Workflow: "demo"})
	require.NoError(t, err)
	require.Equal(t, stopped, *got)
}

// A rollback keeps who may decide now, not who might at the time of the release.
func TestWorkflowRollbackKeepsTheApprovers(t *testing.T) {
	entry := wf.ReleaseHistoryEntry{
		ReleaseSHA256: oldArtifact, PackageSHA256: oldArtifact, Profile: "default",
		Policy: testRollbackPolicy(oldArtifact, newArtifact, `,"approvers":["gone@provider.example"]`),
	}
	policy, err := WorkflowRollbackPolicy(entry, testRollbackPolicy(newArtifact, newArtifact, `,"approvers":["ana@provider.example"]`), testOID)
	require.NoError(t, err)
	require.Equal(t, []any{"ana@provider.example"}, policy["approvers"])
	policy, err = WorkflowRollbackPolicy(entry, testRollbackPolicy(newArtifact, newArtifact, ""), testOID)
	require.NoError(t, err)
	require.NotContains(t, policy, "approvers")

	// A control of a later service is not dropped without a word.
	for _, extra := range []string{`,"new_field":["ana@provider.example"]`, `,"monitor":{"approvals":true,"new_field":1}`} {
		_, err = WorkflowRollbackPolicy(entry, testRollbackPolicy(newArtifact, newArtifact, extra), testOID)
		require.ErrorIs(t, err, ErrWorkflowRequest, extra)
	}
	_, err = WorkflowRollbackPolicy(entry, testRollbackPolicy(newArtifact, newArtifact, `,"new_field":1,"monitor":{"approvals":true,"later":1}`), testOID)
	require.ErrorContains(t, err, "monitor.later, new_field. Update go-limacharlie")
	// What the release brings anyway is no loss.
	_, err = WorkflowRollbackPolicy(entry, testRollbackPolicy(newArtifact, newArtifact, `,"limits":{"new_field":1}`), testOID)
	require.NoError(t, err)
}

func TestWorkflowProfileAgents(t *testing.T) {
	for agents, ok := range map[string]bool{
		`{"triage":"Triage 1"}`: true,
		`{"triage":"a/b"}`:      false,
		`{"triage":""}`:         false,
		`{"Triage":"triage"}`:   false,
		`{"triage":1}`:          false,
	} {
		raw := fmt.Sprintf(`{"version":3,"package_sha256":%q,"profiles":{"default":{"agents":%s}}}`, newArtifact, agents)
		record, err := ParseWorkflowCandidate([]byte(raw), testOID)
		require.Equal(t, ok, err == nil, agents)
		if ok {
			require.Equal(t, map[string]string{"triage": "Triage 1"}, record.Profiles["default"].Agents)
		}
	}
}

func TestWorkflowEventsKeepTheQuestionsToAnAI(t *testing.T) {
	at := wf.Occurrence{StepID: "judge", Path: []wf.PathItem{}, Attempt: 1}
	page := wf.EventPage{Items: []wf.Event{
		{JobID: oldArtifact, Seq: "1", At: at, State: "ready", Reason: "ai_unavailable", CommittedAt: "2026-12-23T18:04:05Z",
			Ask: &wf.JobAsk{Alias: "verdict", Agent: "soc-analyst", InputTokens: 3248, OutputTokens: 400, Estimated: true}},
		{JobID: oldArtifact, Seq: "2", At: at, Use: "lc/ask", State: "completed", CommittedAt: "2026-12-23T18:04:06Z",
			Ask: &wf.JobAsk{Alias: "verdict", Agent: "soc-analyst", Model: "a-model"}},
	}}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, page) })
	got, err := org.WorkflowListEvents(t.Context(), wf.ListEventsRequest{RunID: oldArtifact})
	require.NoError(t, err)
	require.Equal(t, page, *got)
}

// A change whose reply was lost is there, and nobody knows who made it.
func TestWorkflowRunChangesSayThatTheMakerIsNotKnown(t *testing.T) {
	page := wf.RunChanges{Complete: true, Items: []wf.RunChange{
		{ChangeID: "c1", RunID: oldArtifact, Workflow: "tidy", At: wf.Occurrence{StepID: "merge", Path: []wf.PathItem{}, Attempt: 1},
			Operation: "cases.merge@2", State: "applied", SentMS: 1, MakerUnknown: true},
	}}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, page) })
	got, err := org.WorkflowListRunChanges(t.Context(), wf.ListRunChangesRequest{RunID: oldArtifact})
	require.NoError(t, err)
	require.Equal(t, page, *got)

	merged, err := wf.Decode[wf.CaseMergeResult]([]byte(`{"case_number":7,"merged":[8],"last_updated_at":"2026-12-23T18:04:05Z"}`))
	require.NoError(t, err)
	require.Nil(t, merged.Changed)
}
