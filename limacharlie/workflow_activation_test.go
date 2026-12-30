package limacharlie

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowOfflineDigests(t *testing.T) {
	var vectors struct {
		Package struct {
			Shuffled []wf.SourceEntry
			Digest   string `json:"package_sha256"`
		}
		Profile []struct {
			Profile wf.Profile
			Digest  string `json:"profile_sha256"`
		}
	}
	require.NoError(t, json.Unmarshal(wf.VectorsJSON(), &vectors))
	got, err := PackageSHA256(vectors.Package.Shuffled)
	require.NoError(t, err)
	require.Equal(t, vectors.Package.Digest, got)
	require.NotEmpty(t, vectors.Profile)
	for _, tt := range vectors.Profile {
		got, err := ProfileSHA256(tt.Profile)
		require.NoError(t, err)
		require.Equal(t, tt.Digest, got)
	}
}

func TestWorkflowReviewWithoutASave(t *testing.T) {
	renewed := &wf.Renewed{Records: []wf.ChangedRecord{{Kind: "secret", Name: "crm-key"}, {Child: "enrich", Kind: "connection", Name: "crm"}}, More: 2}
	target := wf.ReviewTarget{Workflow: "demo", ReleaseSHA256: newArtifact, PackageSHA256: oldArtifact, ProofSHA256: oldArtifact, Revision: "1", Author: "apikey:writer", CanReview: true, Review: "awaiting_review", Renewed: renewed}
	expired := wf.ActivationStatus{Workflow: "old", State: "disabled", DisabledBecause: "expired", ExpiredAtMS: 7}
	waits := wf.ActivationStatus{Workflow: "demo", State: "awaiting_review", ReleaseSHA256: newArtifact, Renewed: renewed}
	rows := []wf.ActivationStatus{expired}
	var asked Dict
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/reviews/target") {
			return workflowResponse(200, target)
		}
		asked = Dict{}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&asked))
		return workflowResponse(200, wf.ActivationStatusPage{Items: rows})
	})
	review, err := org.WorkflowGetReviewTarget(t.Context(), wf.GetReviewTargetRequest{ReleaseSHA256: newArtifact})
	require.NoError(t, err)
	require.Equal(t, renewed, review.Renewed)

	page, err := org.WorkflowListActivationStatus(t.Context(), wf.ListActivationStatusRequest{Expired: true})
	require.NoError(t, err)
	require.Equal(t, rows, page.Items)
	require.Equal(t, Dict{"expired": true}, asked)
	rows = []wf.ActivationStatus{expired, waits}
	_, err = org.WorkflowListActivationStatus(t.Context(), wf.ListActivationStatusRequest{Expired: true})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err), "one whose policy didn't expire")
	page, err = org.WorkflowListActivationStatus(t.Context(), wf.ListActivationStatusRequest{})
	require.NoError(t, err)
	require.Equal(t, rows, page.Items)
}

// The queue of reviews and the history name the records too.
func TestWorkflowListsOfReleasesNameChangedRecords(t *testing.T) {
	renewed := &wf.Renewed{Records: []wf.ChangedRecord{{Kind: "ai_agent", Name: "triage"}}}
	queue := wf.ReleasePage{Items: []wf.ReleaseSummary{{Workflow: "demo", ReleaseSHA256: newArtifact, PackageSHA256: oldArtifact, ArtifactSHA256: oldArtifact, IntentSHA256: oldArtifact, BindingsSHA256: oldArtifact, ProofSHA256: oldArtifact, Revision: "1", Profile: "default", Author: "user:a", Review: "awaiting_review", Blockers: []string{}, FrozenMS: 1, Renewed: renewed}}}
	history := wf.ReleaseHistoryPage{Workflow: "demo", Items: []wf.ReleaseHistoryEntry{{ReleaseSHA256: oldArtifact, PackageSHA256: oldArtifact, Profile: "default", SelectedMS: 1, Author: "user:a", Policy: testRollbackPolicy(oldArtifact, newArtifact, ""), Renewed: renewed}}}
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/releases/history") {
			return workflowResponse(200, history)
		}
		return workflowResponse(200, queue)
	})
	waiting, err := org.WorkflowListReleases(t.Context(), wf.ListReleasesRequest{})
	require.NoError(t, err)
	require.Equal(t, queue, *waiting)
	past, err := org.WorkflowListReleaseHistory(t.Context(), wf.ListReleaseHistoryRequest{Workflow: "demo"})
	require.NoError(t, err)
	require.Equal(t, renewed, past.Items[0].Renewed)
}

func TestWorkflowActivationAndReview(t *testing.T) {
	for _, reviewer := range []string{"user:reviewer", "apikey:reviewer"} {
		t.Run(reviewer, func(t *testing.T) {
			status := wf.ActivationStatus{Workflow: "demo", ReleaseSHA256: newArtifact, State: "awaiting_review"}
			target := wf.ReviewTarget{Workflow: "demo", ReleaseSHA256: newArtifact, PackageSHA256: oldArtifact, ProofSHA256: oldArtifact, Revision: "1", Author: "apikey:writer", CanReview: true, Review: "awaiting_review"}
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "jwt.invalid" {
					return workflowResponse(200, Dict{"jwt": "mock-token"})
				}
				if reviewer == "apikey:reviewer" {
					require.Equal(t, "Bearer mock-token", r.Header.Get("Authorization"))
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/workflows/" + testOID + "/activations/demo":
					return workflowResponse(200, status)
				case "POST /v1/workflows/" + testOID + "/activations/search":
					var req wf.ListActivationStatusRequest
					require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					if req.Cursor == "" {
						return workflowResponse(200, wf.ActivationStatusPage{Items: []wf.ActivationStatus{}, Cursor: "next"})
					}
					require.Equal(t, "next", req.Cursor)
					return workflowResponse(200, wf.ActivationStatusPage{Items: []wf.ActivationStatus{status}})
				case "POST /v1/workflows/" + testOID + "/reviews/target":
					return workflowResponse(200, target)
				case "POST /v1/workflows/" + testOID + "/reviews":
					target.Reviewer = reviewer
					target.CanReview = false
					target.Review = "approved"
					target.Revision = "2"
					return workflowResponse(200, target)
				}
				t.Fatalf("unexpected request path %s", r.URL.Path)
				return nil, nil
			})
			if reviewer == "apikey:reviewer" {
				org.client.options.JWT = ""
				org.client.options.APIKey = "fixture"
				org.client.jwtURL = "https://jwt.invalid"
			}
			ctx := t.Context()
			got, err := org.WorkflowGetActivationStatus(ctx, wf.GetActivationStatusRequest{Workflow: "demo"})
			require.NoError(t, err)
			require.Equal(t, status, *got)
			var items []wf.ActivationStatus
			err = org.WorkflowListActivationStatusPages(ctx, wf.ListActivationStatusRequest{Workflow: "demo"}, 2, func(page *wf.ActivationStatusPage) error {
				items = append(items, page.Items...)
				return nil
			})
			require.NoError(t, err)
			require.Equal(t, []wf.ActivationStatus{status}, items)
			review, err := org.WorkflowGetReviewTarget(ctx, wf.GetReviewTargetRequest{ReleaseSHA256: got.ReleaseSHA256})
			require.NoError(t, err)
			require.True(t, review.CanReview)
			result, err := org.WorkflowAddReview(ctx, wf.AddReviewRequest{ReleaseSHA256: review.ReleaseSHA256, ProofSHA256: review.ProofSHA256, ExpectedRevision: review.Revision, Decision: "approve", IdempotencyKey: "key"})
			require.NoError(t, err)
			require.Equal(t, reviewer, result.Reviewer)
		})
	}
}

func TestWorkflowPublicationFailure(t *testing.T) {
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, r.Method)
		return workflowResponse(200, wf.Build{BuildID: "job", Revision: "2", State: "failed", PackageSHA256: oldArtifact})
	})
	job := &wf.Build{BuildID: "job", Revision: "1", State: "queued", PackageSHA256: oldArtifact}
	last, err := org.waitForPublication(t.Context(), job, oldArtifact)
	require.Equal(t, "build_failed", WorkflowErrorCode(err))
	require.Equal(t, "failed", last.State)
	_, err = org.waitForPublication(t.Context(), job, newArtifact)
	require.Equal(t, "package_mismatch", WorkflowErrorCode(err))
	// A state of a later service neither completes nor fails the build: the next poll says more.
	last, err = org.waitForPublication(t.Context(), &wf.Build{BuildID: "job", State: "a_later_state", PackageSHA256: oldArtifact, ArtifactSHA256: newArtifact}, oldArtifact)
	require.Equal(t, "build_failed", WorkflowErrorCode(err))
	require.Equal(t, "failed", last.State)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = org.waitForPublication(ctx, job, oldArtifact)
	require.ErrorIs(t, err, context.Canceled)
}

// While an update waits for its review, the status says since when, and which release goes on.
func TestWorkflowStandingRelease(t *testing.T) {
	standing := &wf.StandingRelease{ReleaseSHA256: oldArtifact, PackageSHA256: oldArtifact, SinceMS: 5, State: "blocked", Reason: "GRANT_EXCEEDED", LostTriggers: []string{"dr_rules", "webhook_secret"}}
	want := wf.ActivationStatus{Workflow: "demo", State: "awaiting_review", ReleaseSHA256: newArtifact, PackageSHA256: newArtifact, WaitingSinceMS: 7, Standing: standing}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, want) })
	got, err := org.WorkflowGetActivationStatus(t.Context(), wf.GetActivationStatusRequest{Workflow: "demo"})
	require.NoError(t, err)
	require.Equal(t, want, *got)

	item := testFleetItem(workflowTestOID(1), "demo", "awaiting_review")
	item.WaitingSinceMS, item.Standing = 7, standing
	item.Renewed = &wf.Renewed{Records: []wf.ChangedRecord{{Kind: "secret", Name: "crm-key"}}, More: 3}
	fleet := func(item WorkflowFleetActivation) (*WorkflowFleetPage, error) {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
			return workflowResponse(200, WorkflowFleetPage{Items: []WorkflowFleetActivation{item}})
		})
		return org.WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
	}
	page, err := fleet(item)
	require.NoError(t, err)
	require.Equal(t, []WorkflowFleetActivation{item}, page.Items)
	_, err = fleet(WorkflowFleetActivation{OID: item.OID, State: "unknown", Reason: "SITE_UNAVAILABLE"})
	require.NoError(t, err)
	for name, bad := range map[string]WorkflowFleetActivation{
		"unknown, but waits":     {OID: item.OID, State: "unknown", WaitingSinceMS: 7},
		"unknown, but runs":      {OID: item.OID, State: "unknown", Standing: standing},
		"unknown, but renewed":   {OID: item.OID, State: "unknown", Renewed: &wf.Renewed{More: 1}},
		"a record without name":  {OID: item.OID, Workflow: "demo", State: "awaiting_review", Renewed: &wf.Renewed{Records: []wf.ChangedRecord{{Kind: "secret"}}}},
		"a release without a ID": {OID: item.OID, Workflow: "demo", State: "awaiting_review", Standing: &wf.StandingRelease{State: "ready", SinceMS: 5}},
	} {
		_, err = fleet(bad)
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
	}
}

// A run and a build can be cancelled without a revision, which the engine does not compare.
func TestWorkflowCancelWithoutARevision(t *testing.T) {
	var sent []string
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		sent = append(sent, string(raw))
		if strings.Contains(r.URL.Path, "/builds/") {
			return workflowResponse(200, wf.Build{BuildID: "job", Revision: "9", State: "cancelled", PackageSHA256: oldArtifact})
		}
		return workflowResponse(202, wf.Receipt{RunID: oldArtifact, State: "cancelling", Revision: "9"})
	})
	_, err := org.WorkflowCancelBuild(t.Context(), wf.CancelBuildRequest{BuildID: "job", IdempotencyKey: "a"})
	require.NoError(t, err)
	_, err = org.WorkflowCancelRun(t.Context(), wf.CancelRunRequest{RunID: oldArtifact, IdempotencyKey: "b"})
	require.NoError(t, err)
	require.Len(t, sent, 2)
	for _, body := range sent {
		require.NotContains(t, body, "expected_revision")
	}
}

// A region that cannot find a package by its digest yet says so.
func TestWorkflowFindPackageNotSupported(t *testing.T) {
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "POST /v1/workflows/"+testOID+"/packages/find", r.Method+" "+r.URL.Path)
		return workflowResponse(503, map[string]any{"error_code": "unavailable", "reason_code": "NOT_SUPPORTED", "message": "this region does not support find_package yet", "retryable": false})
	})
	_, err := org.WorkflowFindPackage(t.Context(), wf.FindPackageRequest{PackageSHA256: oldArtifact})
	var refused *WorkflowError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "NOT_SUPPORTED", refused.Reason)
	require.False(t, IsWorkflowOutcomeUnknown(err))
}
