package limacharlie

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowListRunsWithHandledFailures(t *testing.T) {
	run := wf.Run{
		RunID: oldArtifact, Workflow: "demo", State: "completed", Revision: "1", Trigger: "manual", ReleaseSHA256: oldArtifact,
		ArtifactSHA256: newArtifact, BindingsSHA256: oldArtifact, CreatedMS: 1, DeadlineMS: 2,
		HandledFailures: &wf.HandledFailures{Count: 2, StepID: "open_ticket", Use: "http.send@1", Reason: "http_refused"},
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

// The step that a person denied can be in a child run, and then it has another workflow.
func TestWorkflowDeniedStep(t *testing.T) {
	run := wf.Run{
		RunID: oldArtifact, Workflow: "demo", State: "blocked", Reason: "denied", Revision: "1", Trigger: "manual", ReleaseSHA256: oldArtifact,
		ArtifactSHA256: newArtifact, BindingsSHA256: oldArtifact, CreatedMS: 1, DeadlineMS: 2,
		FailedAt:   &wf.FailedAt{StepID: "contain", Use: "lc/subflow"},
		DeniedStep: &wf.DeniedStep{StepID: "isolate", Use: "sensor.isolate@1", Workflow: "contain"},
	}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, run) })
	got, err := org.WorkflowGetRun(t.Context(), wf.GetRunRequest{RunID: oldArtifact})
	require.NoError(t, err)
	require.Equal(t, run, *got)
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

func TestWorkflowReconcileRunWithAnswer(t *testing.T) {
	var bodies []string
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		return workflowResponse(200, testReceipt(false))
	})
	in := wf.ReconcileRunRequest{
		RunID: oldArtifact, JobID: oldArtifact, At: wf.Occurrence{StepID: "open_ticket", Path: []wf.PathItem{}, Attempt: 1},
		ExpectedRevision: "3", EffectID: newArtifact, Outcome: "applied", EvidenceRef: "SEC-42", IdempotencyKey: "r1",
		Answer: json.RawMessage(`{"id":"SEC-42"}`), Note: "Seen in the ticket system.",
	}
	_, err := org.WorkflowReconcileRun(t.Context(), in)
	require.NoError(t, err)
	require.Contains(t, bodies[0], `"answer":{"id":"SEC-42"}`)
	require.Contains(t, bodies[0], `"note":"Seen in the ticket system."`)

	in.Outcome, in.Answer, in.Note = "not_applied", nil, ""
	_, err = org.WorkflowReconcileRun(t.Context(), in)
	require.NoError(t, err)
	require.NotContains(t, bodies[1], `"answer"`, "an older service gets no field that it does not know")
	require.NotContains(t, bodies[1], `"note"`)

	for name, note := range map[string]string{"long": strings.Repeat("n", 513), "control byte": "a\nb"} {
		bad := in
		bad.Note = note
		_, err = org.WorkflowReconcileRun(t.Context(), bad)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}
	require.Len(t, bodies, 2, "a request with an error is not sent")
}

func TestJobAnswerFields(t *testing.T) {
	raw := `{"job_id":"` + oldArtifact + `","at":{"step_id":"open_ticket","path":[],"attempt":1},"state":"needs_resolution","revision":"3",
		"answer_fields":[{"pointer":"/id","required":true,"schema":{"type":"string"}}],
		"finding":{"outcome":"applied","by":"u1","at_ms":5,"evidence_ref":"SEC-42","fields":["/id"],"contradicted":true}}`
	job, err := wf.Decode[wf.Job]([]byte(raw))
	require.NoError(t, err)
	require.Equal(t, []wf.AnswerField{{Pointer: "/id", Required: true, Schema: json.RawMessage(`{"type":"string"}`)}}, job.AnswerFields)
	require.Equal(t, &wf.Finding{Outcome: "applied", By: "u1", AtMS: 5, EvidenceRef: "SEC-42", Fields: []string{"/id"}, Contradicted: true}, job.Finding)
}

func TestWorkflowListRunsByFilter(t *testing.T) {
	page := wf.RunPage{Items: []wf.Run{{RunID: oldArtifact, Workflow: "triage", State: "needs_resolution", Revision: "3", ArtifactSHA256: oldArtifact,
		ReleaseSHA256: oldArtifact, BindingsSHA256: oldArtifact, CreatedMS: 1, DeadlineMS: 2, Trigger: "dr"}}}
	var body []byte
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		body, _ = io.ReadAll(r.Body)
		return workflowResponse(200, page)
	})
	// The runs of a filter are in states of their own.
	for want, in := range map[string]wf.ListRunsRequest{
		`{"state":"failed_any","top_level":true,"failed_from_ms":5,"failed_until_ms":9}`: {State: "failed_any", TopLevel: true, FailedFromMS: 5, FailedUntilMS: 9},
		`{"state":"needs_person","top_level":true,"workflow":"triage"}`:                  {State: "needs_person", TopLevel: true, Workflow: "triage"},
	} {
		got, err := org.WorkflowListRuns(t.Context(), in)
		require.NoError(t, err)
		require.JSONEq(t, want, string(body))
		require.Len(t, got.Items, 1)
	}
	_, err := org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{State: "failed"})
	require.Error(t, err, "a run in another state than the one asked for")
}

func TestWorkflowVoted(t *testing.T) {
	yes, no := true, false
	for more, want := range map[string]*bool{``: nil, `,"voted":true`: &yes, `,"voted":false`: &no} {
		job, err := wf.Decode[wf.Job]([]byte(`{"job_id":"` + oldArtifact + `","at":{"step_id":"ask","path":[],"attempt":1},"state":"approval","revision":"3"` + more + `}`))
		require.NoError(t, err)
		require.Equal(t, want, job.Voted)
	}
}

// The service computes the same digest from the same call: the wanted value is the SHA-256 of the canonical JSON
// ["lc.observation.subflow.v1",artifact,config,inputs], computed without this package.
func TestSubflowRequestDigest(t *testing.T) {
	artifact := strings.Repeat("a", 64)
	config, inputs := map[string]any{"limit": 5}, map[string]any{"ids": []any{1, 2}, "host": "ws1"}
	require.Equal(t, "47b6ed9190a4d523bdca5d01f422d445ddd00b703578b7160b5f21df8ff9e617", wf.SubflowRequestDigest(artifact, config, inputs))
	require.NotEqual(t, wf.SubflowRequestDigest(artifact, config, inputs), wf.SubflowRequestDigest(artifact, inputs, config))
}
