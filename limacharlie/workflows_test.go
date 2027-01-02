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
	hashes := map[string]string{"schema": "6f3721d9efb4dcfbf3b7276ebb4ed7b8771da92e6f5b4a824959aafe75e7198d", "vectors": "84d1028c9521fb6fad2a66a7ec823a342a8341f9e825a9618d2279a4f372eb74"}
	require.Equal(t, hashes["schema"], wf.Hash(wf.SchemaJSON()))
	require.Equal(t, hashes["vectors"], wf.Hash(wf.VectorsJSON()))
	typ := reflect.TypeOf((*Organization)(nil))
	count := 0
	for _, r := range wf.Routes() {
		name := "Workflow" + strings.TrimSuffix(r.Request, "Request")
		m, ok := typ.MethodByName(name)
		if r.Path == "" {
			// The API asks every region these. The SDK has the call to the API.
			require.True(t, !ok || strings.HasPrefix(m.Type.In(2).Name(), "WorkflowFleet"), name)
			continue
		}
		count++
		require.True(t, ok, name)
		require.Equal(t, r.Request, m.Type.In(2).Name())
		require.Equal(t, r.Response, m.Type.Out(0).Elem().Name())
	}
	require.Equal(t, 76, count)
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
	_, e = org.WorkflowStartRun(ctx, wf.StartRunRequest{Workflow: "demo", Inputs: wf.Object{"a": strings.Repeat("a", int(wf.DefaultCatalog().Limits["input_bytes"]))}, IdempotencyKey: "k"})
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
	for _, reason := range []string{"inspection_expired", "inspection_disabled", "inspection_no_time", "authorization_revoked"} {
		org = workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(r.Body)
			require.JSONEq(t, "{}", string(b))
			require.Equal(t, "/v1/workflows/"+testOID+"/runs/"+newArtifact+"/inspect", r.URL.Path)
			return workflowResponse(403, `{"error":"forbidden","reason_code":"`+reason+`"}`)
		})
		_, e = org.WorkflowInspectRun(ctx, wf.InspectRunRequest{RunID: newArtifact})
		var refusal *WorkflowError
		require.ErrorAs(t, e, &refusal)
		require.Equal(t, reason, refusal.Reason)
	}
	org = workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "period=2026-12&workflow=triage", r.URL.RawQuery)
		require.Empty(t, r.ContentLength)
		return workflowResponse(200, wf.Budget{Revision: "0", Used: "1", Limit: "0", Period: "2026-12"})
	})
	_, e = org.WorkflowGetRunBudget(ctx, wf.GetRunBudgetRequest{Period: "2026-12", Workflow: "triage"})
	require.Equal(t, "invalid_response", WorkflowErrorCode(e))
}

// A reply that shows values may hold a whole step input.
func TestWorkflowValueReplyLimit(t *testing.T) {
	const bound = 1<<20 + 4<<10
	at := wf.Occurrence{StepID: "read", Path: []wf.PathItem{}, Attempt: 1}
	expires := uint64(time.Now().Add(time.Hour).UnixMilli())
	for name, x := range map[string]struct {
		reply func(wf.Object) any
		call  func(*Organization) (wf.Object, error)
	}{
		"inspection": {
			func(fields wf.Object) any {
				return wf.Inspection{RunID: newArtifact, Workflow: "demo", ArtifactSHA256: newArtifact, ExpiresAtMS: expires, Fields: fields}
			},
			func(org *Organization) (wf.Object, error) {
				out, e := org.WorkflowInspectRun(t.Context(), wf.InspectRunRequest{RunID: newArtifact})
				if e != nil {
					return nil, e
				}
				return out.Fields, nil
			},
		},
		"approval": {
			func(fields wf.Object) any {
				return wf.ApprovalDetail{ApprovalID: oldArtifact, IntentSHA256: oldArtifact, Operation: "cases.create@1", Binding: "cases", TargetRef: oldArtifact, ArgumentsSHA256: oldArtifact, Quorum: 1, ExpiresAtMS: expires, Fields: fields}
			},
			func(org *Organization) (wf.Object, error) {
				out, e := org.WorkflowGetApproval(t.Context(), wf.GetApprovalRequest{RunID: newArtifact, ApprovalID: oldArtifact})
				if e != nil {
					return nil, e
				}
				return out.Fields, nil
			},
		},
		"sample": {
			func(fields wf.Object) any {
				return wf.Sample{Workflow: "demo", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, At: at, Operation: "http.get@1", ObservedAtMS: 3, Fields: fields}
			},
			func(org *Organization) (wf.Object, error) {
				out, e := org.WorkflowPreviewRead(t.Context(), wf.PreviewReadRequest{Workflow: "demo", ReleaseSHA256: oldArtifact, At: at, Inputs: wf.Object{}, Consent: true, IdempotencyKey: "k"})
				if e != nil {
					return nil, e
				}
				return out.Fields, nil
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			empty, e := json.Marshal(x.reply(wf.Object{"text": ""}))
			require.NoError(t, e)
			for over := range 2 {
				text := strings.Repeat("x", bound-len(empty)+over)
				org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
					return workflowResponse(200, x.reply(wf.Object{"text": text}))
				})
				fields, e := x.call(org)
				if over > 0 {
					require.Equal(t, "invalid_response", WorkflowErrorCode(e))
					continue
				}
				require.NoError(t, e)
				require.Equal(t, text, fields["text"])
			}
		})
	}
}

func TestWorkflowWebhookAndGraph(t *testing.T) {
	secret := bytes.Repeat([]byte("s"), 32)
	body := []byte(" { \"key\":42 }\n")
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Empty(t, r.Header.Get("Authorization"))
		require.Equal(t, "/v1/workflows/"+testOID+"/webhooks/triage", r.URL.Path)
		raw, _ := io.ReadAll(r.Body)
		require.Equal(t, body, raw)
		require.Equal(t, WorkflowWebhookSignature(secret, 42, testOID, "triage", "delivery", WorkflowWebhookKeyed{}, body), r.Header.Get("X-Workflow-Signature"))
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

func testSourceInventory(t *testing.T, b wf.Bundle) ([]wf.UploadFile, map[string][]byte, wf.CompileProjectRequest, string) {
	t.Helper()
	files, blobs, build, err := workflowBundle(b.Manifest, true, func(f wf.Blob) ([]byte, error) { return b.Blobs[f.SHA256], nil })
	require.NoError(t, err)
	inputs, digest, err := workflowSourceInventory(b.Manifest.Source, files)
	require.NoError(t, err)
	return inputs, blobs, build, digest
}

func TestWorkflowPackageRoundTrip(t *testing.T) {
	ctx := t.Context()
	b, e := wf.Decode[wf.Bundle](decisionPackage)
	require.NoError(t, e)
	_, _, _, digest := testSourceInventory(t, b)
	id, e := wf.Digest(b.Manifest)
	require.NoError(t, e)
	require.Equal(t, "a2dba12cc8aaf654fccd135f50466bda980d71e40aa2599b4c8bfc503db6fd0a", id)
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
			require.Equal(t, []string{workflowTestOID(3), workflowTestOID(2)}, req.Targets)
			u := wf.Upload{Targets: []string{workflowTestOID(2), workflowTestOID(3)}, UploadID: "example", ExpiresAtMS: uint64(time.Now().Add(time.Minute).UnixMilli())}
			for i, f := range distinct {
				u.Slots = append(u.Slots, wf.Slot{Slot: fmt.Sprint(i), URL: objects.URL + "/" + f.SHA256 + "?private=capability", SHA256: f.SHA256, Size: f.Size})
			}
			return workflowResponse(int(workflowRoutes["create_upload"].SuccessStatus), u)
		case strings.HasSuffix(path, "/compile"):
			var req wf.CompileProjectRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			mu.Lock()
			defer mu.Unlock()
			for h, data := range b.Blobs {
				if h == b.Manifest.Plan.SHA256 || h == b.Manifest.SourceMap.SHA256 {
					require.NotContains(t, uploaded, h)
					continue
				}
				require.Equal(t, data, uploaded[h])
			}
			require.Equal(t, "example", req.UploadID)
			tree, _ := wf.Canonical(b.Manifest.Source)
			require.Equal(t, tree, uploaded[req.SourceTreeSHA256])
			return workflowResponse(202, wf.Build{BuildID: "build", State: "queued", Revision: "1", PackageSHA256: digest})
		case strings.HasSuffix(path, "/builds/build"):
			return workflowResponse(200, wf.Build{BuildID: "build", State: "completed", Revision: "2", PackageSHA256: digest, ArtifactSHA256: id})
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
	targets := []string{workflowTestOID(3), workflowTestOID(2)}
	result, e := org.Publish(ctx, b, nil, "build-key", targets...)
	require.Equal(t, []string{workflowTestOID(3), workflowTestOID(2)}, targets)
	require.NoError(t, e)
	require.Equal(t, "completed", result.State)
	fetched, e := org.WorkflowDownloadPackage(ctx, id)
	require.NoError(t, e)
	require.Equal(t, b, *fetched)
	for h, data := range b.Blobs {
		require.Equal(t, data, fetched.Blobs[h])
	}
	// The same package by the digest that a workflow record names.
	found, e := org.WorkflowFindPackage(ctx, wf.FindPackageRequest{PackageSHA256: digest})
	require.NoError(t, e)
	require.Equal(t, id, found.ArtifactSHA256)
	b.Blobs[b.Manifest.Plan.SHA256] = []byte("tampered")
	_, e = org.Publish(ctx, b, nil, "build-key", workflowTestOID(2))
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
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		reply := upload
		reply.Targets = []string{workflowTestOID(2), workflowTestOID(4)}
		return workflowResponse(200, reply)
	})
	_, mismatch := org.WorkflowCreateUpload(t.Context(), wf.CreateUploadRequest{
		Files: files, Targets: []string{workflowTestOID(3), workflowTestOID(2)}, IdempotencyKey: "upload",
	})
	require.Equal(t, "invalid_response", WorkflowErrorCode(mismatch))
	require.Zero(t, calls.Load())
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

func TestWorkflowEvidenceBinding(t *testing.T) {
	ctx := t.Context()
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

func TestWorkflowImmutableUploadRetryAndEmptySource(t *testing.T) {
	b, e := wf.Decode[wf.Bundle](decisionPackage)
	require.NoError(t, e)
	empty := wf.Hash(nil)
	b.Manifest.Source = append(b.Manifest.Source, wf.File{Path: "zz.py", Blob: wf.Blob{SHA256: empty, MediaType: "text/plain"}})
	b.Blobs[empty] = []byte{}
	_, _, _, digest := testSourceInventory(t, b)
	id, e := wf.Digest(b.Manifest)
	require.NoError(t, e)
	stored := map[string][]byte{}
	var mu sync.Mutex
	var puts, exists, builds int
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if r.Method != "PUT" || r.Header.Get("x-goog-if-generation-match") != "0" || r.ContentLength != int64(len(data)) || r.Header.Get("Content-Length") != fmt.Sprint(len(data)) {
			t.Errorf("unexpected create-only request: %d %d", r.ContentLength, len(data))
		}
		mu.Lock()
		defer mu.Unlock()
		puts++
		if puts == 2 {
			w.WriteHeader(503)
			return
		}
		if _, ok := stored[r.URL.Path]; ok {
			exists++
			w.WriteHeader(412)
			return
		}
		stored[r.URL.Path] = data
	}))
	defer objects.Close()
	t.Setenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN", objects.URL)
	upload := wf.Upload{UploadID: "upload", ExpiresAtMS: uint64(time.Now().Add(time.Hour).UnixMilli())}
	var firstBuild wf.CompileProjectRequest
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/uploads"):
			var req wf.CreateUploadRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			require.Equal(t, "same", req.IdempotencyKey)
			if len(upload.Slots) == 0 {
				slots, e := workflowInventory(req.Files)
				require.NoError(t, e)
				for i, f := range slots {
					upload.Slots = append(upload.Slots, wf.Slot{Slot: fmt.Sprint(i), URL: objects.URL + "/" + f.SHA256, Size: f.Size, SHA256: f.SHA256})
				}
			}
			return workflowResponse(int(workflowRoutes["create_upload"].SuccessStatus), upload)
		case strings.HasSuffix(path, "/compile"):
			var req wf.CompileProjectRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			builds++
			if builds == 1 {
				firstBuild = req
			} else {
				require.Equal(t, firstBuild, req)
			}
			// Synthetic authoritative seal. Existence alone never verifies bytes.
			for _, slot := range upload.Slots {
				data, ok := stored["/"+slot.SHA256]
				if !ok || len(data) != int(slot.Size) || wf.Hash(data) != slot.SHA256 {
					return workflowResponse(409, "{}")
				}
			}
			if builds == 1 {
				return nil, io.ErrUnexpectedEOF
			}
			return workflowResponse(202, wf.Build{BuildID: "build", State: "queued", Revision: "1", PackageSHA256: digest})
		case strings.HasSuffix(path, "/builds/build"):
			return workflowResponse(200, wf.Build{BuildID: "build", State: "completed", Revision: "2", PackageSHA256: digest, ArtifactSHA256: id})
		case strings.Contains(path, "/blobs/"):
			h := path[strings.LastIndex(path, "/")+1:]
			data := b.Blobs[h]
			return workflowResponse(200, wf.PackageChunk{ArtifactSHA256: id, SHA256: h, Size: uint64(len(data)), Data: data, Eof: true})
		}
		return workflowResponse(200, wf.Artifact{ArtifactSHA256: id, Manifest: b.Manifest, ProvenanceSHA256: oldArtifact})
	})
	for attempt := range 2 {
		_, e = org.Publish(t.Context(), b, nil, "same")
		require.True(t, IsWorkflowOutcomeUnknown(e))
		if attempt == 1 {
			var failure *WorkflowError
			require.ErrorAs(t, e, &failure)
			require.Equal(t, &firstBuild, failure.BuildRequest)
		}
	}
	_, e = org.Publish(t.Context(), b, nil, "same")
	require.NoError(t, e)
	require.Equal(t, 2, builds)
	require.Equal(t, 1+len(upload.Slots), exists)
	bundle, e := org.WorkflowDownloadPackage(t.Context(), id)
	require.NoError(t, e)
	require.NotNil(t, bundle.Blobs[empty])
	require.Equal(t, b, *bundle)
	raw, e := wf.Canonical(bundle)
	require.NoError(t, e)
	require.NoError(t, wf.Validate("Bundle", raw))
	mu.Lock()
	stored["/"+empty] = []byte("bad")
	mu.Unlock()
	_, e = org.Publish(t.Context(), b, nil, "same")
	require.Equal(t, "conflict", WorkflowErrorCode(e))
}

func TestWorkflowReplayResponses(t *testing.T) {
	const revision = "9007199254740993"
	for _, state := range []string{"evaluating", "failed", "timed_out", "matched", "different", "incomplete", "nondeterministic", "a_later_state"} {
		for _, comparison := range []string{"", "matched", "different", "incomplete", "nondeterministic", "evaluating", "failed", "timed_out", "a_later_state"} {
			var want bool
			switch state {
			case "evaluating", "failed", "timed_out":
				want = comparison == ""
			case "matched", "different", "incomplete", "nondeterministic":
				want = comparison == state
			default:
				want = comparison == "" || comparison == state
			}
			reply := wf.Replay{ReplayID: newArtifact, Revision: revision, State: state}
			if comparison != "" {
				reply.Comparison = &wf.Comparison{State: comparison, Added: []string{}, Removed: []string{}, Changed: []string{}}
			}
			t.Run(state+"/"+comparison, func(t *testing.T) {
				testWorkflowReplayResponse(t, reply, want)
			})
		}
	}
	for _, suffix := range []string{`"revision":1`, `"revision":"01"`, `"revision":"1","comparison":null`} {
		testWorkflowReplayResponse(t, fmt.Sprintf(`{"replay_id":%q,"state":"evaluating",%s}`, newArtifact, suffix), false)
	}
}

func testWorkflowReplayResponse(t *testing.T, reply any, valid bool) {
	t.Helper()
	calls := 0
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method == http.MethodPost {
			return workflowResponse(http.StatusAccepted, reply)
		}
		return workflowResponse(http.StatusOK, reply)
	})
	check := func(got *wf.Replay, err error, create bool) {
		t.Helper()
		if valid {
			require.NoError(t, err)
			require.Equal(t, reply, *got)
		} else {
			require.Nil(t, got)
			require.Equal(t, "invalid_response", WorkflowErrorCode(err))
			require.Equal(t, create, IsWorkflowOutcomeUnknown(err))
		}
	}
	got, err := org.WorkflowCreateReplay(t.Context(), wf.CreateReplayRequest{RunID: oldArtifact, IdempotencyKey: "replay"})
	check(got, err, true)
	require.Equal(t, 1, calls)
	got, err = org.WorkflowGetReplay(t.Context(), wf.GetReplayRequest{ReplayID: newArtifact})
	check(got, err, false)
	require.Equal(t, 2, calls)
}

func TestUploadWorkflowBlobsExistingSlot(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			// Lose the first response after receiving the object.
			_, _ = io.Copy(io.Discard, r.Body)
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusPreconditionFailed)
	}))
	defer server.Close()
	t.Setenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN", server.URL)
	file := wf.UploadFile{SHA256: wf.Hash([]byte("x")), Kind: "project", Size: 1}
	upload := wf.Upload{UploadID: "upload", ExpiresAtMS: uint64(time.Now().Add(time.Minute).UnixMilli()), Slots: []wf.Slot{
		{Slot: "slot", SHA256: file.SHA256, Size: 1, URL: server.URL + "/object"},
	}}
	put := func() error {
		return UploadWorkflowBlobs(t.Context(), []wf.UploadFile{file}, upload, map[string][]byte{file.SHA256: []byte("x")})
	}
	require.True(t, IsWorkflowOutcomeUnknown(put()))
	require.Equal(t, int32(1), calls.Load())
	var failure *WorkflowError
	require.ErrorAs(t, put(), &failure)
	require.Equal(t, "slot_exists", failure.Code)
	require.Equal(t, http.StatusPreconditionFailed, failure.Status)
	require.False(t, failure.Unknown)
	require.Equal(t, int32(2), calls.Load())
}
