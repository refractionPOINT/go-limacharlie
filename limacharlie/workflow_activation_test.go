package limacharlie

import (
	"context"
	"encoding/json"
	"net/http"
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
