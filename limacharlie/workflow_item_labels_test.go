package limacharlie

import (
	"io"
	"net/http"
	"strings"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowGetItemLabels(t *testing.T) {
	label := func(job string, labels ...string) wf.JobLabels { return wf.JobLabels{JobID: job, Labels: labels} }
	for name, tc := range map[string]struct {
		reply wf.ItemLabels
		ok    bool
	}{
		"both":            {wf.ItemLabels{Available: true, Items: []wf.JobLabels{label(oldArtifact, "ws-14", ""), label(newArtifact, "b")}}, true},
		"one is left out": {wf.ItemLabels{Available: true, Items: []wf.JobLabels{label(newArtifact, "b")}}, true},
		"no values":       {wf.ItemLabels{Reason: "inspection_no_time", Items: []wf.JobLabels{}}, true},
		"twice":           {wf.ItemLabels{Available: true, Items: []wf.JobLabels{label(newArtifact, "a"), label(newArtifact, "b")}}, false},
		"another job":     {wf.ItemLabels{Available: true, Items: []wf.JobLabels{label(strings.Repeat("e", 64), "a")}}, false},
		"not available":   {wf.ItemLabels{Reason: "inspection_disabled", Items: []wf.JobLabels{label(newArtifact, "a")}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			tc.reply.RunID = oldArtifact
			var body []byte
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				require.True(t, strings.HasSuffix(r.URL.Path, "/runs/"+oldArtifact+"/item-labels"))
				body, _ = io.ReadAll(r.Body)
				return workflowResponse(200, tc.reply)
			})
			got, err := org.WorkflowGetItemLabels(t.Context(), wf.GetItemLabelsRequest{RunID: oldArtifact, JobIds: []string{oldArtifact, newArtifact}})
			require.JSONEq(t, `{"job_ids":["`+oldArtifact+`","`+newArtifact+`"]}`, string(body))
			if !tc.ok {
				require.Equal(t, "invalid_response", WorkflowErrorCode(err))
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.reply, *got)
		})
	}
}

// A run that waits for no person is not one of which nobody could tell.
func TestWorkflowRunThatWaitsForNobody(t *testing.T) {
	for _, waits := range []*[]string{{}, {"approval", "outcome"}, nil} {
		run := workflowChildRun(newArtifact, "")
		run.State, run.WaitsFor = "waiting", waits
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, run) })
		got, err := org.WorkflowGetRun(t.Context(), wf.GetRunRequest{RunID: newArtifact})
		require.NoError(t, err)
		require.Equal(t, waits, got.WaitsFor)
	}
}

func TestWorkflowErrorNamesTheVersion(t *testing.T) {
	// Also with a code that only a later service has.
	for _, code := range []string{"unprocessable", "a_later_code"} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
			return workflowResponse(422, Dict{
				"error_code": code, "reason_code": "CANDIDATE_NOT_FOUND", "retryable": false,
				"version_because": "expired", "version_expired_at_ms": 7,
			})
		})
		_, err := org.WorkflowGetActivationStatus(t.Context(), wf.GetActivationStatusRequest{Workflow: "triage"})
		var e *WorkflowError
		require.ErrorAs(t, err, &e)
		require.Equal(t, "expired", e.VersionBecause, code)
		require.EqualValues(t, 7, e.VersionExpiredAtMS, code)
	}
}
