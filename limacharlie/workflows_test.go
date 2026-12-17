package limacharlie

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

// Synthetic decision starter built by the portable native tool.
//
//go:embed tests/workflow/decision.json
var decisionPackage []byte

func TestWorkflowWireParity(t *testing.T) {
	hashes := map[string]string{"schema": "e13e25af56a7c9d9fcc32540ae1ccde7dfa401284406650c3edb1c60d670fe61", "vectors": "0e4d22cc1cd98e45c3d7cae55974f45f9a2956b462b11907dcd35bdd9bf857ba"}
	require.Equal(t, hashes["schema"], wf.Hash(wf.SchemaJSON()))
	require.Equal(t, hashes["vectors"], wf.Hash(wf.VectorsJSON()))
	typ := reflect.TypeOf((*Organization)(nil))
	count := 0
	for _, r := range wf.Routes() {
		name := "Workflow" + strings.TrimSuffix(r.Request, "Request")
		m, ok := typ.MethodByName(name)
		if r.Path == "" {
			require.False(t, ok)
			continue
		}
		count++
		require.True(t, ok, name)
		require.Equal(t, r.Request, m.Type.In(2).Name())
		require.Equal(t, r.Response, m.Type.Out(0).Elem().Name())
	}
	require.Equal(t, 54, count)
	for _, s := range []string{`{"inputs":{},"workflow":"x","workflow":"y","idempotency_key":"k"}`, `{"Workflow":"x","inputs":{},"idempotency_key":"k"}`, `{"workflow":"x","inputs":{"n":-1e-999},"idempotency_key":"k"}`} {
		_, e := wf.Decode[wf.StartRunRequest]([]byte(s))
		require.Error(t, e)
	}
}

func TestWorkflowRefusalsPathsAndErrors(t *testing.T) {
	ctx := t.Context()
	var calls int
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		calls++
		return workflowResponse(429, `{"error_code":"budget_exceeded","retryable":true,"retry_after_ms":42}`)
	})
	for _, id := range []string{".", "..", "abc/def", "%2f", "a?b", "a#b", "a\n"} {
		_, e := org.WorkflowGetBuild(ctx, wf.GetBuildRequest{BuildID: id})
		require.ErrorIs(t, e, ErrWorkflowRequest)
	}
	_, e := org.WorkflowGetRunBudget(ctx, wf.GetRunBudgetRequest{Period: "2026-13"})
	require.ErrorIs(t, e, ErrWorkflowRequest)
	_, e = org.WorkflowCreateReadSession(ctx, wf.CreateReadSessionRequest{Workflow: "demo", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, IdempotencyKey: "k"})
	require.ErrorIs(t, e, ErrWorkflowRequest)
	_, e = org.WorkflowStartRun(ctx, wf.StartRunRequest{Workflow: "demo", Inputs: wf.Object{"a": strings.Repeat("a", 65536)}, IdempotencyKey: "k"})
	require.ErrorIs(t, e, ErrWorkflowRequest)
	require.Zero(t, calls)
	start := wf.StartRunRequest{Workflow: "demo", Inputs: wf.Object{}, IdempotencyKey: "k"}
	_, e = org.WorkflowStartRun(ctx, start)
	require.Equal(t, 1, calls)
	require.Equal(t, "budget_exceeded", WorkflowErrorCode(e))
	require.False(t, IsWorkflowOutcomeUnknown(e))
	for _, status := range []int{401, 307, 404, 500, 502, 504, 202} {
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			calls++
			return workflowResponse(status, `{"error":"untrusted-secret-value"}`)
		})
		before := calls
		_, e = org.WorkflowStartRun(ctx, start)
		require.Error(t, e)
		require.NotContains(t, e.Error(), "untrusted-secret-value")
		require.Equal(t, before+1, calls)
		require.Equal(t, status >= 500 || status < 400, IsWorkflowOutcomeUnknown(e))
	}
	org = workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		require.JSONEq(t, "{}", string(b))
		require.Equal(t, "/v1/workflows/"+testOID+"/runs/"+newArtifact+"/inspect", r.URL.Path)
		return workflowResponse(403, `{"error":"forbidden","reason_code":"inspection_expired"}`)
	})
	_, e = org.WorkflowInspectRun(ctx, wf.InspectRunRequest{RunID: newArtifact})
	var refusal *WorkflowError
	require.ErrorAs(t, e, &refusal)
	require.Equal(t, "inspection_expired", refusal.Reason)
	org = workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "period=2026-12&workflow=triage", r.URL.RawQuery)
		require.Empty(t, r.ContentLength)
		return workflowResponse(200, wf.Budget{Revision: "0", Used: "1", Limit: "0", Period: "2026-12"})
	})
	_, e = org.WorkflowGetRunBudget(ctx, wf.GetRunBudgetRequest{Period: "2026-12", Workflow: "triage"})
	require.Equal(t, "invalid_response", WorkflowErrorCode(e))
}

func TestWorkflowWebhookAndGraph(t *testing.T) {
	secret := bytes.Repeat([]byte("s"), 32)
	body := []byte(" { \"key\":42 }\n")
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Empty(t, r.Header.Get("Authorization"))
		require.Equal(t, "/v1/workflows/"+testOID+"/webhooks/triage", r.URL.Path)
		raw, _ := io.ReadAll(r.Body)
		require.Equal(t, body, raw)
		require.Equal(t, WorkflowWebhookSignature(secret, 42, testOID, "triage", "delivery", body), r.Header.Get("X-Workflow-Signature"))
		return workflowResponse(202, wf.Receipt{RunID: oldArtifact, State: "accepted", Revision: "1", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact})
	})
	_, e := WorkflowSendWebhook(t.Context(), WorkflowWebhookRequest{OID: testOID, Workflow: "triage", ID: "delivery", Timestamp: time.Unix(42, 0), Secret: secret, Body: body, HTTPClient: org.client.httpClient, BaseURL: org.client.baseURL})
	require.NoError(t, e)
	cursors := []string{"a", "b", "a"}
	calls := 0
	org = workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		cursor := cursors[calls]
		calls++
		return workflowResponse(200, wf.RunPage{Cursor: cursor, Items: []wf.Run{}})
	})
	e = org.WorkflowListRunsPages(t.Context(), wf.ListRunsRequest{}, 4, func(page *wf.RunPage) error { return nil })
	require.ErrorIs(t, e, ErrWorkflowIncomplete)
	require.Equal(t, 3, calls)
}

func TestWorkflowPackageRoundTrip(t *testing.T) {
	ctx := t.Context()
	b, e := wf.Decode[wf.Bundle](decisionPackage)
	require.NoError(t, e)
	id, e := wf.Digest(b.Manifest)
	require.NoError(t, e)
	require.Equal(t, "b812b9b42ed781b8e5e188d601da31a52b050429571431270de62cc083b08995", id)
	var mu sync.Mutex
	uploaded := map[string][]byte{}
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unsafe transfer")
		}
		raw, _ := io.ReadAll(r.Body)
		h := wf.Hash(raw)
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/"+h || uploaded[h] != nil {
			t.Error("unexpected object or duplicate write")
		}
		uploaded[h] = raw
	}))
	defer objects.Close()
	t.Setenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN", objects.URL)
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "Bearer "+testOID, r.Header.Get("Authorization"))
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/uploads"):
			var req wf.CreateUploadRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			distinct, e := workflowInventory(req.Files)
			require.NoError(t, e)
			require.Less(t, len(distinct), len(req.Files))
			u := wf.Upload{UploadID: "example", ExpiresAtMS: uint64(time.Now().Add(time.Minute).UnixMilli())}
			for i, f := range distinct {
				u.Slots = append(u.Slots, wf.Slot{Slot: fmt.Sprint(i), URL: objects.URL + "/" + f.SHA256 + "?private=capability", SHA256: f.SHA256, Size: f.Size})
			}
			return workflowResponse(int(workflowRoutes["create_upload"].SuccessStatus), u)
		case strings.HasSuffix(path, "/builds"):
			var req wf.CreateBuildRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			mu.Lock()
			defer mu.Unlock()
			for h, data := range b.Blobs {
				require.Equal(t, data, uploaded[h])
			}
			require.Equal(t, "example", req.UploadID)
			tree, _ := wf.Canonical(b.Manifest.Source)
			require.Equal(t, tree, uploaded[req.SourceTreeSHA256])
			return workflowResponse(202, wf.Build{BuildID: "build", State: "queued", Revision: "1"})
		case strings.Contains(path, "/blobs/"):
			h := path[strings.LastIndex(path, "/")+1:]
			data := b.Blobs[h]
			var req wf.Object
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			require.Len(t, req, 1)
			off := uint64(req["offset"].(float64))
			end := min(off+201, uint64(len(data)))
			return workflowResponse(200, wf.PackageChunk{ArtifactSHA256: id, SHA256: h, Offset: off, Size: uint64(len(data)), Data: data[off:end], Eof: int(end) == len(data)})
		default:
			return workflowResponse(200, wf.Artifact{ArtifactSHA256: id, Manifest: b.Manifest, ProvenanceSHA256: oldArtifact})
		}
	})
	result, e := org.WorkflowPublishPackage(ctx, b, nil, "build-key")
	require.NoError(t, e)
	require.Equal(t, "queued", result.State)
	fetched, e := org.WorkflowDownloadPackage(ctx, id)
	require.NoError(t, e)
	require.Equal(t, b, *fetched)
	for h, data := range b.Blobs {
		require.Equal(t, data, fetched.Blobs[h])
	}
	b.Blobs[b.Manifest.Plan.SHA256] = []byte("tampered")
	_, e = org.WorkflowPublishPackage(ctx, b, nil, "build-key")
	require.Error(t, e)
}

func TestWorkflowNoRedirectOrPartialUpload(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/again", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	t.Setenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN", server.URL)
	file := wf.UploadFile{SHA256: wf.Hash([]byte("x")), Kind: "project", Size: 1}
	other := file
	other.Kind = "source"
	files := []wf.UploadFile{file, other}
	upload := wf.Upload{UploadID: "upload", ExpiresAtMS: uint64(time.Now().Add(time.Minute).UnixMilli()), Slots: []wf.Slot{{Slot: "slot", SHA256: file.SHA256, Size: 1, URL: server.URL + "/object?secret=private"}}}
	blobs := map[string][]byte{file.SHA256: []byte("x")}
	err := UploadWorkflowBlobs(t.Context(), files, upload, blobs)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "private")
	require.Equal(t, int32(1), calls.Load())
	require.NotContains(t, fmt.Sprintf("%#v", upload), "private")
	for _, url := range []string{"http://127.0.0.1:2/object", server.URL + "/../object", server.URL + "/%2e%2e/object", server.URL + "/a#x", server.URL + "/%252f"} {
		upload.Slots[0].URL = url
		require.Error(t, UploadWorkflowBlobs(t.Context(), files, upload, blobs))
	}
	upload.Slots[0].URL = server.URL + "/object"
	files[1].Size++
	require.Error(t, UploadWorkflowBlobs(t.Context(), files, upload, blobs))
	files[1].Size--
	upload.ExpiresAtMS = 1
	require.Error(t, UploadWorkflowBlobs(t.Context(), files, upload, blobs))
	require.Equal(t, int32(1), calls.Load())
}

func TestWorkflowTransferAndEvidenceBinding(t *testing.T) {
	ctx := t.Context()
	targetID := workflowTestOID(2)
	offer := wf.Transfer{SourceOID: testOID, TargetOID: targetID, ArtifactSHA256: newArtifact, TransferID: oldArtifact, State: "offered", ExpiresAtMS: uint64(time.Now().Add(time.Minute).UnixMilli())}
	source := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "Bearer "+testOID, r.Header.Get("Authorization"))
		require.True(t, strings.HasSuffix(r.URL.Path, newArtifact+"/export"))
		return workflowResponse(int(workflowRoutes["export_package"].SuccessStatus), offer)
	})
	calls := 0
	target := workflowTestOrg(targetID, func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "Bearer "+targetID, r.Header.Get("Authorization"))
		var req wf.ImportPackageRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		require.Equal(t, offer.TransferID, req.TransferID)
		require.Equal(t, testOID, req.SourceOID)
		queued := offer
		queued.State = "queued"
		return workflowResponse(202, queued)
	})
	x, e := target.WorkflowInstallPackage(ctx, source, newArtifact, "x")
	require.NoError(t, e)
	require.Equal(t, "queued", x.State)
	offer.TargetOID = workflowTestOID(3)
	_, e = target.WorkflowInstallPackage(ctx, source, newArtifact, "x")
	require.Error(t, e)
	offer.TargetOID = targetID
	offer.ExpiresAtMS = 1
	_, e = target.WorkflowInstallPackage(ctx, source, newArtifact, "x")
	require.Error(t, e)
	require.Equal(t, 1, calls)
	exp := wf.Export{ExportID: oldArtifact, EvidenceID: newArtifact, State: "ready", ExpiresAtMS: uint64(time.Now().Add(time.Hour).UnixMilli())}
	for _, bad := range []string{"", "evidence", "digest", "expiry", "length"} {
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			var req wf.ReadExportRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			c := wf.ExportChunk{ExportID: exp.ExportID, EvidenceID: exp.EvidenceID, ExpiresAtMS: exp.ExpiresAtMS, Size: 2, Offset: req.Offset, SHA256: wf.Hash([]byte("ab")), Data: []byte("a")}
			if req.Offset == 1 {
				c.Eof = true
				c.Data = []byte("b")
				switch bad {
				case "evidence":
					c.EvidenceID = oldArtifact
				case "digest":
					c.Data = []byte("x")
				case "expiry":
					c.ExpiresAtMS++
				case "length":
					c.Size++
				}
			}
			return workflowResponse(200, c)
		})
		raw, e := org.WorkflowDownloadEvidence(ctx, exp, 2)
		if bad == "" {
			require.NoError(t, e)
			require.Equal(t, "ab", string(raw))
		} else {
			require.Error(t, e)
			require.Nil(t, raw)
		}
	}
}

func TestWorkflowExchangeIsolatedAndNeverReplays(t *testing.T) {
	var exchanges, requests atomic.Int32
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "jwt.invalid" {
			n := exchanges.Add(1)
			return workflowResponse(200, map[string]string{"jwt": fmt.Sprint(n)})
		}
		requests.Add(1)
		return workflowResponse(401, `{}`)
	})
	org.client.options.JWT = ""
	org.client.options.APIKey = "fixture"
	org.client.jwtURL = "https://jwt.invalid"
	in := wf.StartRunRequest{Workflow: "triage", Inputs: wf.Object{}, IdempotencyKey: "action"}
	for i := int32(1); i <= 2; i++ {
		_, err := org.WorkflowStartRun(t.Context(), in)
		require.Error(t, err)
		require.Equal(t, i, exchanges.Load())
		require.Equal(t, i, requests.Load())
		require.Empty(t, org.client.GetCurrentJWT())
	}
}
