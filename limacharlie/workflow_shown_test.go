package limacharlie

import (
	"net/http"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

// The service shows lists and objects of an action to somebody who may decide it.
func TestWorkflowApprovalShowsTheWholeAction(t *testing.T) {
	for operation, fields := range map[string]wf.Object{
		"http.send@1": {
			"host": "api.example.com", "method": "POST", "path": "/v1/tickets/{id}/notes",
			"params": wf.Object{"id": "SEC-42"}, "query": wf.Object{"notify": "yes"}, "headers": wf.Object{"X-Team": "SOC"},
			"json": `{"labels":["edr"]}`,
			"address": []any{
				wf.Object{"text": "/v1/tickets/"}, wf.Object{"text": "SEC-42", "filled": true},
				wf.Object{"text": "?notify="}, wf.Object{"text": "[redacted]", "filled": true, "hidden": true},
			},
		},
		"sensor.tag@1": {"sid": testOID, "add": []any{"triaged", "vip"}, "remove": []any{"new"}, "ttl_s": float64(3600)},
		"cases.update@2": {
			"case_number": float64(7), "expected_last_updated_at": "2026-12-01T00:00:00Z", "status": "resolved",
			"tags": []any{"phishing", "vip"}, "assignees": []any{},
		},
	} {
		t.Run(operation, func(t *testing.T) {
			detail := wf.ApprovalDetail{
				ApprovalID: oldArtifact, IntentSHA256: oldArtifact, Operation: operation, Binding: "demo", TargetRef: oldArtifact,
				ArgumentsSHA256: oldArtifact, Quorum: 1, ExpiresAtMS: uint64(time.Now().Add(time.Hour).UnixMilli()), Fields: fields,
			}
			org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, detail) })
			got, err := org.WorkflowGetApproval(t.Context(), wf.GetApprovalRequest{RunID: newArtifact, ApprovalID: oldArtifact})
			require.NoError(t, err)
			require.Equal(t, fields, got.Fields)
		})
	}
}

func TestWorkflowSampleAndInspectionValues(t *testing.T) {
	fields := wf.Object{"hostname": "ws1", "tags": []any{"vip", "emea"}}
	at := wf.Occurrence{StepID: "read", Path: []wf.PathItem{}, Attempt: 1}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		return workflowResponse(200, wf.Sample{
			Workflow: "demo", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, At: at, Operation: "sensor.get@2", ObservedAtMS: 3, Fields: fields,
		})
	})
	sample, err := org.WorkflowPreviewRead(t.Context(), wf.PreviewReadRequest{
		Workflow: "demo", ReleaseSHA256: oldArtifact, At: at, Inputs: wf.Object{}, Consent: true, IdempotencyKey: "k",
	})
	require.NoError(t, err)
	require.Equal(t, fields, sample.Fields)

	// An inspection shows single values only.
	org = workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		return workflowResponse(200, wf.Inspection{
			RunID: newArtifact, Workflow: "demo", ArtifactSHA256: newArtifact, ExpiresAtMS: uint64(time.Now().Add(time.Hour).UnixMilli()), Fields: fields,
		})
	})
	_, err = org.WorkflowInspectRun(t.Context(), wf.InspectRunRequest{RunID: newArtifact})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))
}
