package limacharlie

import (
	"net/http"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

// A policy can end while the answer about it is on its way, and the answer
// still holds. An upload or an export that has ended is of no use any more.
func TestWorkflowAnswersThatHaveExpired(t *testing.T) {
	policy, err := wf.Decode[wf.Policy]([]byte(`{"version":3,"package_sha256":"` + oldArtifact + `","profile":"default","profile_sha256":"` + newArtifact + `","allow_manual":true}`))
	require.NoError(t, err)
	health := wf.Health{
		Workflow: "triage", Active: "0", Waiting: "0", PendingKeys: "0", QueuedEvents: "0", CountedSinceMS: 1, ExpiresAtMS: 5,
		StartsLastHour: "0", EventsLastHour: "0", FailuresLastHour: "0", RefusalsLastHour: map[string]string{}, State: "ok", Alerts: []string{},
	}
	release := wf.Release{
		Policy: policy, PolicyEtag: "e", ProofSHA256: oldArtifact, Workflow: "triage", PackageSHA256: oldArtifact, ArtifactSHA256: newArtifact,
		IntentSHA256: oldArtifact, BindingsSHA256: newArtifact, ReleaseSHA256: newArtifact, Profile: "default", Revision: "1", State: "ready",
		Author: "user:u", Blockers: []string{}, ExpiresAtMS: 5,
	}
	target := wf.ReviewTarget{
		Workflow: "triage", ReleaseSHA256: newArtifact, PackageSHA256: oldArtifact, ProofSHA256: oldArtifact, Revision: "1",
		Author: "apikey:writer", Review: "awaiting_review", ExpiresAtMS: 5,
	}
	file := wf.UploadFile{Kind: "source", SHA256: oldArtifact, Size: 3}
	later := uint64(time.Now().Add(time.Hour).UnixMilli())
	upload := func(expires uint64) wf.Upload {
		return wf.Upload{Targets: []string{workflowTestOID(2)}, UploadID: "u", ExpiresAtMS: expires, Slots: []wf.Slot{
			{Slot: "slot", SHA256: oldArtifact, Size: 3, URL: "https://storage.googleapis.com/bucket/object?signature=x"},
		}}
	}
	export := func(expires uint64) wf.Export {
		return wf.Export{ExportID: oldArtifact, EvidenceID: newArtifact, State: "ready", ExpiresAtMS: expires}
	}
	createUpload := func(o *Organization) (any, error) {
		return o.WorkflowCreateUpload(t.Context(), wf.CreateUploadRequest{Files: []wf.UploadFile{file}, Targets: []string{workflowTestOID(2)}, IdempotencyKey: "k"})
	}
	getExport := func(o *Organization) (any, error) {
		return o.WorkflowGetExport(t.Context(), wf.GetExportRequest{ExportID: oldArtifact})
	}
	for name, tc := range map[string]struct {
		answer any
		call   func(*Organization) (any, error)
		code   string
	}{
		"health": {health, func(o *Organization) (any, error) {
			return o.WorkflowGetHealth(t.Context(), wf.GetHealthRequest{Workflow: "triage"})
		}, ""},
		"health of all": {wf.HealthPage{Items: []wf.Health{health}}, func(o *Organization) (any, error) {
			return o.WorkflowListHealth(t.Context(), wf.ListHealthRequest{})
		}, ""},
		"release": {release, func(o *Organization) (any, error) {
			return o.WorkflowGetRelease(t.Context(), wf.GetReleaseRequest{ReleaseSHA256: newArtifact})
		}, ""},
		"review": {target, func(o *Organization) (any, error) {
			return o.WorkflowGetReviewTarget(t.Context(), wf.GetReviewTargetRequest{ReleaseSHA256: newArtifact})
		}, ""},
		"upload":              {upload(later), createUpload, ""},
		"upload that expired": {upload(5), createUpload, "invalid_response"},
		"export":              {export(later), getExport, ""},
		"export that expired": {export(5), getExport, "invalid_response"},
	} {
		t.Run(name, func(t *testing.T) {
			org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, tc.answer) })
			_, err := tc.call(org)
			require.Equal(t, tc.code, WorkflowErrorCode(err), "%v", err)
		})
	}
}
