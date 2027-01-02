package limacharlie

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testHMAC(secret []byte, msg string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}

// The signer matches the contract's shared webhook vectors byte for byte,
// and a delivery carries the vector's headers and signature.
func TestWorkflowWebhookV2Vectors(t *testing.T) {
	var v struct {
		Webhook struct {
			Secret string `json:"secret"`
			OID    string `json:"oid"`
			Cases  []struct {
				Request   wf.StartWebhookRunRequest `json:"request"`
				Signed    string                    `json:"signed"`
				Signature string                    `json:"signature"`
			} `json:"cases"`
		} `json:"webhook"`
	}
	require.NoError(t, json.Unmarshal(wf.VectorsJSON(), &v))
	require.NotEmpty(t, v.Webhook.Cases)
	secret := []byte(v.Webhook.Secret)
	for _, c := range v.Webhook.Cases {
		r := c.Request
		require.Equal(t, c.Signed, wf.WebhookSignedString(v.Webhook.OID, r))
		require.Equal(t, c.Signature, testHMAC(secret, c.Signed))
		ts, err := strconv.ParseInt(r.Timestamp, 10, 64)
		require.NoError(t, err)
		keyed := WorkflowWebhookKeyed{Key: r.Key, DelaySeconds: r.DelaySeconds, Flush: r.Flush}
		require.Equal(t, c.Signature, WorkflowWebhookSignature(secret, ts, v.Webhook.OID, r.Workflow, r.ID, keyed, []byte(r.Body)))
		if !strings.HasPrefix(strings.TrimSpace(r.Body), "{") {
			continue
		}
		sent := 0
		org := workflowTestOrg(v.Webhook.OID, func(req *http.Request) (*http.Response, error) {
			sent++
			raw, _ := io.ReadAll(req.Body)
			require.Equal(t, r.Body, string(raw))
			require.Equal(t, c.Signature, req.Header.Get("X-Workflow-Signature"))
			require.Equal(t, r.Timestamp, req.Header.Get("X-Workflow-Timestamp"))
			require.Equal(t, r.Key, req.Header.Get("X-Workflow-Key"))
			return workflowResponse(202, wf.Receipt{RunID: oldArtifact, State: "accepted", Revision: "1", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, Key: r.Key})
		})
		_, err = WorkflowSendWebhook(t.Context(), WorkflowWebhookRequest{OID: v.Webhook.OID, Workflow: r.Workflow, ID: r.ID, Timestamp: time.Unix(ts, 0), Secret: secret, Body: []byte(r.Body), Keyed: keyed, HTTPClient: org.client.httpClient, BaseURL: org.client.baseURL})
		require.NoError(t, err, c.Signed)
		require.Equal(t, 1, sent)
	}
}

func TestWorkflowWebhookKeyedDelivery(t *testing.T) {
	secret := bytes.Repeat([]byte("s"), 32)
	body := []byte(`{"host":"a"}`)
	for _, keyed := range []WorkflowWebhookKeyed{{}, {Key: "host-1"}, {Key: "host-1", DelaySeconds: 900}, {Key: "host-1", Flush: true}} {
		calls := 0
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			calls++
			raw, _ := io.ReadAll(r.Body)
			require.Equal(t, body, raw)
			require.Equal(t, keyed.Key, r.Header.Get("X-Workflow-Key"))
			_, hasKey := r.Header["X-Workflow-Key"]
			require.Equal(t, keyed.Key != "", hasKey)
			delay := ""
			if keyed.DelaySeconds != 0 {
				delay = fmt.Sprint(keyed.DelaySeconds)
			}
			require.Equal(t, delay, r.Header.Get("X-Workflow-Delay"))
			_, hasDelay := r.Header["X-Workflow-Delay"]
			require.Equal(t, delay != "", hasDelay)
			flush := ""
			if keyed.Flush {
				flush = "1"
			}
			require.Equal(t, flush, r.Header.Get("X-Workflow-Flush"))
			signedDelay, signedFlush := "0", "0"
			if delay != "" {
				signedDelay = delay
			}
			if flush != "" {
				signedFlush = flush
			}
			require.Equal(t, testHMAC(secret, fmt.Sprintf("v2.42.%s.6:triage.2:d1.%d:%s.%s.%s.%s", testOID, len(keyed.Key), keyed.Key, signedDelay, signedFlush, body)), r.Header.Get("X-Workflow-Signature"))
			outcome := "started"
			if keyed.DelaySeconds != 0 {
				outcome = "pending"
			}
			return workflowResponse(202, wf.Receipt{RunID: oldArtifact, State: "accepted", Revision: "1", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, Outcome: outcome, Key: keyed.Key})
		})
		receipt, e := WorkflowSendWebhook(t.Context(), WorkflowWebhookRequest{OID: testOID, Workflow: "triage", ID: "d1", Timestamp: time.Unix(42, 0), Secret: secret, Body: body, Keyed: keyed, HTTPClient: org.client.httpClient, BaseURL: org.client.baseURL})
		require.NoError(t, e, keyed)
		require.Equal(t, keyed.Key, receipt.Key)
		require.Equal(t, 1, calls)
	}
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		t.Fatalf("refused delivery was sent: %v", r.Header)
		return nil, nil
	})
	for _, keyed := range []WorkflowWebhookKeyed{{Key: "a\nb"}, {Key: strings.Repeat("k", 257)}, {Key: "k", DelaySeconds: 604801}, {Key: string([]byte{0xff})}, {Key: " k"}, {Key: "k\t"}} {
		_, e := WorkflowSendWebhook(t.Context(), WorkflowWebhookRequest{OID: testOID, Workflow: "triage", ID: "d1", Timestamp: time.Now(), Secret: secret, Body: body, Keyed: keyed, HTTPClient: org.client.httpClient, BaseURL: org.client.baseURL})
		require.ErrorIs(t, e, ErrWorkflowRequest, keyed)
	}
}

func TestWorkflowStartRunKeyed(t *testing.T) {
	var got map[string]any
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "/v1/workflows/"+testOID+"/runs", r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		return workflowResponse(202, wf.Receipt{RunID: oldArtifact, State: "accepted", Revision: "1", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, Outcome: "queued", Key: "host-1", Reason: "start_pace", NotBeforeMS: 1_900_000_000_000})
	})
	receipt, e := org.WorkflowStartRun(t.Context(), wf.StartRunRequest{Workflow: "triage", Inputs: wf.Object{}, Key: "host-1", DelaySeconds: 60, Flush: true, IdempotencyKey: "k1"})
	require.NoError(t, e)
	require.Equal(t, []string{"queued", "start_pace"}, []string{receipt.Outcome, receipt.Reason})
	require.Equal(t, uint64(1_900_000_000_000), receipt.NotBeforeMS)
	require.Equal(t, map[string]any{"workflow": "triage", "inputs": map[string]any{}, "key": "host-1", "delay_seconds": float64(60), "flush": true, "idempotency_key": "k1"}, got)
	got = nil
	_, e = org.WorkflowStartRun(t.Context(), wf.StartRunRequest{Workflow: "triage", Inputs: wf.Object{}, Key: "host-1", StartAtMS: 1_900_000_000_000, IdempotencyKey: "k2"})
	require.NoError(t, e)
	require.Equal(t, float64(1_900_000_000_000), got["start_at_ms"])
	got = nil
	for _, in := range []wf.StartRunRequest{
		{Workflow: "triage", Inputs: wf.Object{}, Key: "host-1", DelaySeconds: 60, StartAtMS: 1_900_000_000_000, IdempotencyKey: "k3"},
		{Workflow: "triage", Inputs: wf.Object{}, Key: "a\x00b", IdempotencyKey: "k4"},
		{Workflow: "triage", Inputs: wf.Object{}, Key: strings.Repeat("k", 257), IdempotencyKey: "k5"},
	} {
		_, e = org.WorkflowStartRun(t.Context(), in)
		require.ErrorIs(t, e, ErrWorkflowRequest, in)
		require.Nil(t, got)
	}
}

// Values are bounded as the service bounds them: a keyed start must fit one
// queue message, a signal's value 64 KiB, an unkeyed start the catalog limit.
func TestWorkflowValueLimits(t *testing.T) {
	sent := 0
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		sent++
		return workflowResponse(202, wf.Receipt{RunID: oldArtifact, State: "accepted", Revision: "1", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, Key: r.Header.Get("X-Workflow-Key")})
	})
	// text returns a string whose canonical JSON, with overhead more bytes, is n long.
	text := func(n, overhead int) string { return strings.Repeat("x", n-overhead-2) }
	inputs := func(n int) wf.Object { return wf.Object{"a": text(n, len(`{"a":}`))} }
	start := func(key string, n int) error {
		_, e := org.WorkflowStartRun(t.Context(), wf.StartRunRequest{Workflow: "triage", Inputs: inputs(n), Key: key, IdempotencyKey: "k1"})
		return e
	}
	webhook := func(key string, n int) error {
		body, e := wf.Canonical(inputs(n))
		require.NoError(t, e)
		require.Len(t, body, n)
		_, e = WorkflowSendWebhook(t.Context(), WorkflowWebhookRequest{OID: testOID, Workflow: "triage", ID: "d1", Secret: bytes.Repeat([]byte("s"), 32), Body: body, Keyed: WorkflowWebhookKeyed{Key: key}, HTTPClient: org.client.httpClient, BaseURL: org.client.baseURL})
		return e
	}
	signal := func(_ string, n int) error {
		_, e := org.WorkflowSignalRun(t.Context(), wf.SignalRunRequest{RunID: oldArtifact, JobID: newArtifact, At: &wf.Occurrence{StepID: "wait", Path: []wf.PathItem{}, Attempt: 1}, ExpectedRevision: "1",
			Name: "go", Value: json.RawMessage(strconv.Quote(text(n, 0))), IdempotencyKey: "k1"})
		return e
	}
	for name, tc := range map[string]struct {
		send  func(string, int) error
		key   string
		limit int
	}{
		"start":         {start, "", 512 << 10},
		"start_keyed":   {start, "host-1", WorkflowMaxKeyedInputBytes},
		"webhook":       {webhook, "", WorkflowWebhookMaxBodyBytes},
		"webhook_keyed": {webhook, "host-1", WorkflowMaxKeyedInputBytes},
		"signal":        {signal, "", WorkflowMaxValueBytes},
	} {
		t.Run(name, func(t *testing.T) {
			sent = 0
			err := tc.send(tc.key, tc.limit)
			require.False(t, errors.Is(err, ErrWorkflowRequest), err)
			require.Equal(t, 1, sent)
			require.ErrorIs(t, tc.send(tc.key, tc.limit+1), ErrWorkflowRequest)
			require.Equal(t, 1, sent)
		})
	}
	require.EqualValues(t, WorkflowMaxKeyedInputBytes, wf.DefaultCatalog().Limits["queue_message_bytes"])
}

func TestWorkflowChangeRecordsBatch(t *testing.T) {
	calls := 0
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "/v1/workflows/"+testOID+"/records/change", r.URL.Path)
		var in wf.ChangeRecordsRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		require.Len(t, in.Ops, 2)
		return workflowResponse(200, wf.RecordChanges{OK: true, Results: []wf.RecordResult{
			{Table: "flags", Key: "host-1", Etag: oldArtifact, Action: "put"}, {Table: "flags", Key: "host-2", Action: "delete"},
		}, Conflicts: []wf.RecordConflict{}})
	})
	out, e := org.WorkflowChangeRecords(t.Context(), wf.ChangeRecordsRequest{IdempotencyKey: "k1", Ops: []wf.RecordOp{
		{Table: "flags", Key: "host-1", Op: "put", Value: wf.Object{"seen": "yes", "count": float64(2)}},
		{Table: "flags", Key: "host-2", Op: "delete"},
	}})
	require.NoError(t, e)
	require.True(t, out.OK)
	require.Equal(t, 1, calls)
	// Table values are scalars only; a nested value never reaches the service.
	_, e = org.WorkflowChangeRecords(t.Context(), wf.ChangeRecordsRequest{IdempotencyKey: "k2", Ops: []wf.RecordOp{
		{Table: "flags", Key: "host-1", Op: "put", Value: wf.Object{"nested": wf.Object{"a": "b"}}},
	}})
	require.ErrorIs(t, e, ErrWorkflowRequest)
	require.Equal(t, 1, calls)
}

func TestWorkflowStepIOProjection(t *testing.T) {
	for name, tc := range map[string]struct {
		reply wf.StepIO
		valid bool
	}{
		"available":            {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Available: true, Input: json.RawMessage(`{"a":1}`), Output: json.RawMessage(`"x"`), OutputTruncated: true}, true},
		"expired":              {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Reason: "inspection_expired"}, true},
		"unavailable_input":    {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Reason: "inspection_expired", Input: json.RawMessage(`{"a":1}`)}, false},
		"unavailable_output":   {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Output: json.RawMessage(`1`)}, false},
		"unavailable_truncate": {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, InputTruncated: true}, false},
		"refused":              {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Available: true, Response: json.RawMessage(`{"status":409}`)}, true},
		"refused_too_large":    {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Available: true, ResponseTruncated: true}, true},
		"refused_and_returned": {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Available: true, Output: json.RawMessage(`1`), Response: json.RawMessage(`{"status":409}`)}, false},
		"refused_and_cut":      {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Available: true, OutputTruncated: true, Response: json.RawMessage(`{"status":409}`)}, false},
		"returned_and_cut":     {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Available: true, Output: json.RawMessage(`1`), ResponseTruncated: true}, false},
		"neither":              {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Available: true}, true},
		"unavailable_response": {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, Response: json.RawMessage(`{"status":409}`)}, false},
		"unavailable_cut":      {wf.StepIO{RunID: oldArtifact, JobID: newArtifact, ResponseTruncated: true}, false},
	} {
		t.Run(name, func(t *testing.T) {
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "/v1/workflows/"+testOID+"/runs/"+oldArtifact+"/jobs/"+newArtifact+"/io", r.URL.Path)
				return workflowResponse(200, tc.reply)
			})
			got, e := org.WorkflowGetStepIo(t.Context(), wf.GetStepIoRequest{RunID: oldArtifact, JobID: newArtifact})
			if tc.valid {
				require.NoError(t, e)
				require.Equal(t, tc.reply.Available, got.Available)
				require.Equal(t, tc.reply.Response, got.Response)
				return
			}
			require.Equal(t, "invalid_response", WorkflowErrorCode(e))
		})
	}
}

func TestWorkflowRunGraphPageSize(t *testing.T) {
	for _, n := range []int{512, 513} {
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			items := make([]wf.GraphNode, n)
			for i := range items {
				items[i] = wf.GraphNode{StepID: fmt.Sprintf("s%d", i), Scope: []string{}, Use: "lc/http", States: map[string]uint64{"succeeded": 1}, Attempts: 1, JobIds: []string{}, ChildRunIds: []string{newArtifact}}
			}
			return workflowResponse(200, wf.RunGraph{RunID: oldArtifact, Items: items})
		})
		page, e := org.WorkflowGetRunGraph(t.Context(), wf.GetRunGraphRequest{RunID: oldArtifact})
		if n == 512 {
			require.NoError(t, e)
			require.Len(t, page.Items, n)
			require.Equal(t, []string{newArtifact}, page.Items[0].ChildRunIds)
		} else {
			require.Equal(t, "invalid_response", WorkflowErrorCode(e))
		}
	}
}

func TestWorkflowListJobsState(t *testing.T) {
	job := wf.Job{JobID: newArtifact, At: wf.Occurrence{StepID: "enrich", Path: []wf.PathItem{}, Attempt: 1}, State: "failed", Reason: "child_outcome", Revision: "3", ChildRunID: oldArtifact, CanRecover: true}
	other := job
	other.State = "completed"
	pages := map[string]wf.JobPage{
		"":   {Items: []wf.Job{job}, Cursor: "c1"},
		"c1": {Items: []wf.Job{}, Cursor: "c2"},
		"c2": {Items: []wf.Job{job}},
		"c3": {Items: []wf.Job{other}},
	}
	calls := 0
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		calls++
		var in wf.Object
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		require.Equal(t, "failed", in["state"])
		cursor, _ := in["cursor"].(string)
		return workflowResponse(200, pages[cursor])
	})
	in := wf.ListJobsRequest{RunID: oldArtifact, State: "failed"}
	var children []string
	// An empty page with a cursor is not the end.
	require.NoError(t, org.WorkflowListJobsPages(t.Context(), in, 10, func(page *wf.JobPage) error {
		for _, j := range page.Items {
			children = append(children, j.ChildRunID)
		}
		return nil
	}))
	require.Equal(t, []string{oldArtifact, oldArtifact}, children)
	require.Equal(t, 3, calls)
	// A service that ignores the filter is not an answer to it.
	in.Cursor = "c3"
	_, e := org.WorkflowListJobs(t.Context(), in)
	require.Equal(t, "invalid_response", WorkflowErrorCode(e))
	in.State = "succeeded"
	_, e = org.WorkflowListJobs(t.Context(), in)
	require.ErrorIs(t, e, ErrWorkflowRequest)
	require.Equal(t, 4, calls)
}

func testRollbackPolicy(pkg, profileSHA string, extra string) wf.Object {
	raw := fmt.Sprintf(`{"version":3,"package_sha256":%q,"profile":"default","profile_sha256":%q,"allow_manual":true%s}`, pkg, profileSHA, extra)
	v, err := wf.Parse([]byte(raw))
	if err != nil {
		panic(err)
	}
	return v.(wf.Object)
}

func TestWorkflowReleaseHistoryProjection(t *testing.T) {
	entry := wf.ReleaseHistoryEntry{ReleaseSHA256: oldArtifact, PackageSHA256: oldArtifact, Profile: "default", SelectedMS: 1, Author: "user:a", Policy: testRollbackPolicy(oldArtifact, newArtifact, "")}
	for name, mutate := range map[string]func(*wf.ReleaseHistoryEntry){
		"valid":            func(*wf.ReleaseHistoryEntry) {},
		"package_mismatch": func(e *wf.ReleaseHistoryEntry) { e.PackageSHA256 = newArtifact },
		"profile_mismatch": func(e *wf.ReleaseHistoryEntry) { e.Profile = "other" },
		"foreign_target": func(e *wf.ReleaseHistoryEntry) {
			e.Policy = testRollbackPolicy(oldArtifact, newArtifact, fmt.Sprintf(`,"targets":{"there":%q}`, workflowTestOID(9)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			item := entry
			mutate(&item)
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "/v1/workflows/"+testOID+"/releases/history", r.URL.Path)
				return workflowResponse(200, wf.ReleaseHistoryPage{Workflow: "triage", Items: []wf.ReleaseHistoryEntry{item}})
			})
			page, e := org.WorkflowListReleaseHistory(t.Context(), wf.ListReleaseHistoryRequest{Workflow: "triage"})
			if name == "valid" {
				require.NoError(t, e)
				require.Len(t, page.Items, 1)
				return
			}
			require.Equal(t, "invalid_response", WorkflowErrorCode(e))
		})
	}
}

// rollbackServer serves the policy record, a newest-first history and the
// Hive write, recording what was written.
type rollbackServer struct {
	t        *testing.T
	current  wf.Object
	history  []wf.ReleaseHistoryEntry
	written  url.Values
	writes   int
	pageSize int
	// refusal answers the write instead of a receipt.
	refusal *http.Response
}

func (s *rollbackServer) org() *Organization {
	return workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		hivePath := "/v1/hive/" + WorkflowPolicyHive + "/" + testOID + "/triage/data"
		switch r.Method + " " + r.URL.Path {
		case "GET " + hivePath:
			return workflowResponse(200, Dict{"data": s.current, "sys_mtd": readSysMtd("etag-1", "wv-1"), "usr_mtd": Dict{"enabled": true, "tags": []string{"prod"}, "comment": "c"}})
		case "POST /v1/workflows/" + testOID + "/releases/history":
			var in wf.ListReleaseHistoryRequest
			require.NoError(s.t, json.NewDecoder(r.Body).Decode(&in))
			require.Equal(s.t, "triage", in.Workflow)
			start := 0
			if in.Cursor != "" {
				fmt.Sscan(in.Cursor, &start)
			}
			end := min(start+s.pageSize, len(s.history))
			page := wf.ReleaseHistoryPage{Workflow: "triage", Items: s.history[start:end]}
			if end < len(s.history) {
				page.Cursor = fmt.Sprint(end)
			}
			return workflowResponse(200, page)
		case "POST " + hivePath:
			s.writes++
			raw, _ := io.ReadAll(r.Body)
			form, err := url.ParseQuery(string(raw))
			require.NoError(s.t, err)
			requireOnlyPreconditions(s.t, string(raw))
			s.written = form
			if s.refusal != nil {
				return s.refusal, nil
			}
			return workflowResponse(200, WorkflowWriteReceipt{RecordID: RecordID{GUID: GlobalID(workflowTestOID(1)), Hive: HiveID{Name: WorkflowPolicyHive, Partition: PartitionID(testOID)}, Name: "triage"}, ETag: "etag-2", WriteVersion: "wv-2"})
		}
		s.t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		return nil, nil
	})
}

func TestWorkflowRollback(t *testing.T) {
	pkgs := []string{wf.Hash([]byte("p3")), wf.Hash([]byte("p2")), wf.Hash([]byte("p1"))}
	history := make([]wf.ReleaseHistoryEntry, len(pkgs))
	for i, pkg := range pkgs {
		// Each retained policy carries the live controls it had then; a
		// rollback must not bring them back.
		history[i] = wf.ReleaseHistoryEntry{ReleaseSHA256: wf.Hash([]byte("r" + pkg)), PackageSHA256: pkg, Profile: "default", SelectedMS: uint64(30 - i), Author: "user:a",
			Policy: testRollbackPolicy(pkg, newArtifact, `,"max_active":2,"paused":true`), Live: i == 0}
	}
	current := testRollbackPolicy(pkgs[0], newArtifact, `,"max_active":7,"keep_releases":5`)
	for name, to := range map[string]WorkflowRollbackTarget{"back_1": {Back: 1}, "back_2": {Back: 2}, "by_sha": {ReleaseSHA256: history[2].ReleaseSHA256}} {
		t.Run(name, func(t *testing.T) {
			s := &rollbackServer{t: t, current: current, history: history, pageSize: 1}
			want := history[2]
			if name == "back_1" {
				want = history[1]
			}
			result, e := s.org().WorkflowRollback(t.Context(), "triage", to)
			require.NoError(t, e)
			require.Equal(t, "etag-2", result.Write.ETag)
			require.Equal(t, want.ReleaseSHA256, result.Release.ReleaseSHA256)
			require.Equal(t, 1, s.writes)
			require.Equal(t, "etag-1", s.written.Get("etag"))
			require.Equal(t, "wv-1", s.written.Get("expected_version"))
			require.False(t, s.written.Has("usr_mtd"), "the service keeps the metadata, also what this version does not know")
			var data map[string]any
			require.NoError(t, json.Unmarshal([]byte(s.written.Get("data")), &data))
			require.Equal(t, want.PackageSHA256, data["package_sha256"])
			require.Equal(t, float64(7), data["max_active"])
			require.Equal(t, float64(5), data["keep_releases"])
			require.NotContains(t, data, "paused")
			require.Equal(t, want.PackageSHA256, result.Policy["package_sha256"])
			_, e = ParseWorkflowPolicy([]byte(s.written.Get("data")), testOID)
			require.NoError(t, e)
		})
	}
	for name, tc := range map[string]struct {
		to     WorkflowRollbackTarget
		reason string
	}{
		"not_retained": {WorkflowRollbackTarget{Back: 3}, "RELEASE_NOT_RETAINED"},
		"unknown_sha":  {WorkflowRollbackTarget{ReleaseSHA256: oldArtifact}, "RELEASE_NOT_RETAINED"},
		"no_live_back": {WorkflowRollbackTarget{Back: 1}, "RELEASE_NOT_RETAINED"},
		"is_live":      {WorkflowRollbackTarget{ReleaseSHA256: history[0].ReleaseSHA256}, "RELEASE_IS_LIVE"},
	} {
		t.Run(name, func(t *testing.T) {
			history := slices.Clone(history)
			history[0].Live = name != "no_live_back"
			s := &rollbackServer{t: t, current: current, history: history, pageSize: 2}
			result, e := s.org().WorkflowRollback(t.Context(), "triage", tc.to)
			require.Nil(t, result)
			var we *WorkflowError
			require.ErrorAs(t, e, &we)
			require.Equal(t, tc.reason, we.Reason)
			require.Zero(t, s.writes)
		})
	}
	// The service's own bodies for a write that did not happen or may have.
	for name, tc := range map[string]struct {
		status int
		body   string
		want   WorkflowError
	}{
		"refused": {422, `{"error_code":"unprocessable","reason_code":"PACKAGE_MISMATCH","field":"package_sha256","retryable":false,"http_status":422,"error":"PACKAGE_MISMATCH"}`,
			WorkflowError{Code: "unprocessable", Reason: "PACKAGE_MISMATCH", Field: "package_sha256"}},
		"pending": {409, `{"error_code":"conflict","reason_code":"PACKAGE_PENDING","field":"package_sha256","retryable":true,"http_status":409,"error":"PACKAGE_PENDING"}`,
			WorkflowError{Code: "conflict", Reason: "PACKAGE_PENDING", Field: "package_sha256", Retryable: true}},
		"not_checked": {503, `{"error_code":"unavailable","retryable":true,"http_status":503,"error":"unavailable"}`,
			WorkflowError{Code: "unavailable", Retryable: true}},
		"unknown":      {502, `{"error":"write outcome unknown","error_code":"WRITE_OUTCOME_UNKNOWN","retryable":false}`, WorkflowError{Code: "outcome_unknown", Unknown: true}},
		"no_answer":    {503, `{"error":"unavailable"}`, WorkflowError{Code: "invalid_response", Unknown: true}},
		"record_moved": {409, `{"error":"WRITE_VERSION_MISMATCH","error_code":"WRITE_VERSION_MISMATCH","retryable":false}`, WorkflowError{Code: "conflict"}},
	} {
		t.Run(name, func(t *testing.T) {
			refusal, _ := workflowResponse(tc.status, tc.body)
			s := &rollbackServer{t: t, current: current, history: history, pageSize: 2, refusal: refusal}
			result, e := s.org().WorkflowRollback(t.Context(), "triage", WorkflowRollbackTarget{Back: 1})
			if name == "record_moved" {
				require.ErrorIs(t, e, ErrWorkflowRecordChanged)
			} else {
				var we *WorkflowError
				require.ErrorAs(t, e, &we)
				tc.want.Status = tc.status
				require.Equal(t, tc.want, *we)
			}
			// The caller can retry with the exact release.
			require.Equal(t, history[1].ReleaseSHA256, result.Release.ReleaseSHA256)
			require.Equal(t, pkgs[1], result.Policy["package_sha256"])
			require.Nil(t, result.Write)
			require.Equal(t, 1, s.writes)
		})
	}
	s := &rollbackServer{t: t, current: current, history: history, pageSize: 2}
	for _, to := range []WorkflowRollbackTarget{{}, {Back: -1}, {Back: 1, ReleaseSHA256: oldArtifact}, {ReleaseSHA256: "nothex"}} {
		_, e := s.org().WorkflowRollback(t.Context(), "triage", to)
		require.ErrorIs(t, e, ErrWorkflowRequest, to)
	}
	require.Zero(t, s.writes)
}

func TestWorkflowRollbackPolicyMismatch(t *testing.T) {
	entry := wf.ReleaseHistoryEntry{ReleaseSHA256: oldArtifact, PackageSHA256: newArtifact, Profile: "default", Policy: testRollbackPolicy(oldArtifact, newArtifact, "")}
	_, e := WorkflowRollbackPolicy(entry, wf.Object{}, testOID)
	require.ErrorIs(t, e, ErrWorkflowRequest)
}

func testFleetItem(oid, workflow, state string) WorkflowFleetActivation {
	item := WorkflowFleetActivation{OID: oid, Workflow: workflow, State: state}
	if state == "unknown" {
		item.Reason = "SITE_UNAVAILABLE"
	} else {
		item.PackageSHA256, item.ReleaseSHA256 = oldArtifact, newArtifact
	}
	return item
}

func TestWorkflowFleetActivations(t *testing.T) {
	// A page may end inside an org (org 1 continues on page 2) and may be
	// empty with a cursor (page 3): only a page without a cursor ends.
	pages := []WorkflowFleetPage{
		{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(1), "a", "ready")}, Cursor: "p1"},
		{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(1), "b", "paused"), testFleetItem(workflowTestOID(2), "", "unknown")}, Cursor: "p2"},
		{Items: []WorkflowFleetActivation{}, Cursor: "p3"},
		{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(3), "a", "blocked")}},
	}
	var requests []WorkflowFleetRequest
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "/v1/workflows-fleet/activations", r.URL.Path)
		var in WorkflowFleetRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		requests = append(requests, in)
		return workflowResponse(200, pages[len(requests)-1])
	})
	var items []WorkflowFleetActivation
	e := org.WorkflowFleetActivationsPages(t.Context(), WorkflowFleetRequest{Limit: 2}, 4, func(p *WorkflowFleetPage) error {
		items = append(items, p.Items...)
		return nil
	})
	require.NoError(t, e)
	require.Len(t, items, 4)
	require.Equal(t, []WorkflowFleetRequest{{Limit: 2}, {Limit: 2, Cursor: "p1"}, {Limit: 2, Cursor: "p2"}, {Limit: 2, Cursor: "p3"}}, requests)

	in := WorkflowFleetRequest{Workflow: "a", Cursor: "c1", OIDs: []string{workflowTestOID(2), workflowTestOID(3)}}
	for name, tc := range map[string]struct {
		page  WorkflowFleetPage
		valid bool
	}{
		"valid":            {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "unknown"), testFleetItem(workflowTestOID(3), "a", "ready")}, Cursor: "c2"}, true},
		"empty_with_next":  {WorkflowFleetPage{Items: []WorkflowFleetActivation{}, Cursor: "c2"}, true},
		"last_page":        {WorkflowFleetPage{Items: []WorkflowFleetActivation{}}, true},
		"same_cursor":      {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "unknown")}, Cursor: "c1"}, false},
		"cursor_charset":   {WorkflowFleetPage{Items: []WorkflowFleetActivation{}, Cursor: "c.2"}, false},
		"cursor_too_long":  {WorkflowFleetPage{Items: []WorkflowFleetActivation{}, Cursor: strings.Repeat("c", 4097)}, false},
		"not_requested":    {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(4), "a", "ready")}}, false},
		"other_workflow":   {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "b", "ready")}}, false},
		"unsorted":         {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(3), "a", "ready"), testFleetItem(workflowTestOID(2), "a", "ready")}}, false},
		"duplicate":        {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "ready"), testFleetItem(workflowTestOID(2), "a", "ready")}}, false},
		"later_state":      {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "a_later_state")}}, true},
		"not_a_state":      {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "not a state")}}, false},
		"unknown_with_pkg": {WorkflowFleetPage{Items: []WorkflowFleetActivation{{OID: workflowTestOID(2), Workflow: "a", State: "unknown", PackageSHA256: oldArtifact}}}, false},
		"label":            {WorkflowFleetPage{Items: []WorkflowFleetActivation{{OID: workflowTestOID(2), Workflow: "a", State: "ready", AuthorLabel: "Ada Löwe"}}}, true},
		"not_a_label":      {WorkflowFleetPage{Items: []WorkflowFleetActivation{{OID: workflowTestOID(2), Workflow: "a", State: "ready", AuthorLabel: "\x1b[2J"}}}, false},
		"label_too_long":   {WorkflowFleetPage{Items: []WorkflowFleetActivation{{OID: workflowTestOID(2), Workflow: "a", State: "ready", AuthorLabel: strings.Repeat("é", 129)}}}, false},
		"omitted_workflow": {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "", "unknown")}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) { return workflowResponse(200, tc.page) })
			page, e := org.WorkflowFleetActivations(t.Context(), in)
			if tc.valid {
				require.NoError(t, e)
				require.Equal(t, tc.page, *page)
				return
			}
			require.Equal(t, "invalid_response", WorkflowErrorCode(e))
		})
	}
	org = workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		t.Fatal("refused request was sent")
		return nil, nil
	})
	tooMany := make([]string, WorkflowFleetMaxOIDs+1)
	for i := range tooMany {
		tooMany[i] = workflowTestOID(i)
	}
	for _, bad := range []WorkflowFleetRequest{
		{Limit: WorkflowFleetMaxLimit + 1}, {Limit: -1}, {Cursor: "no/pe"}, {Cursor: strings.Repeat("c", 4097)}, {Workflow: "Bad Name"}, {PackageSHA256: "x"},
		{GroupID: "group"}, {OIDs: []string{workflowTestOID(1), workflowTestOID(1)}}, {OIDs: tooMany},
	} {
		_, e := org.WorkflowFleetActivations(t.Context(), bad)
		require.ErrorIs(t, e, ErrWorkflowRequest)
	}
}

// When the region of an org a page ended inside does not answer, the service
// returns only that org, as unknown, with a new cursor each time. The walk
// waits, and a try that worked leaves no trace of the unknown.
func TestWorkflowFleetActivationsPagesRetry(t *testing.T) {
	defer func(w []time.Duration) { workflowFleetRetryWaits = w }(workflowFleetRetryWaits)
	workflowFleetRetryWaits = []time.Duration{0, 0, 0, 0}
	page := func(cursor string, items ...WorkflowFleetActivation) WorkflowFleetPage {
		return WorkflowFleetPage{Items: append([]WorkflowFleetActivation{}, items...), Cursor: cursor}
	}
	ready := func(n int, name string) WorkflowFleetActivation {
		return testFleetItem(workflowTestOID(n), name, "ready")
	}
	unknown := func(n int) WorkflowFleetActivation { return testFleetItem(workflowTestOID(n), "", "unknown") }
	first := page("c0", ready(1, "a"))
	for name, tc := range map[string]struct {
		replies, visited []WorkflowFleetPage
		again            int // the request that asks again from "c0", if any
		maxPages         int
		fails            string
	}{
		"recovers": {
			replies:  []WorkflowFleetPage{first, page("c1", unknown(1)), page("c2", unknown(1)), page("", ready(1, "b"))},
			visited:  []WorkflowFleetPage{first, page("", ready(1, "b"))},
			maxPages: 2,
		},
		"stays_down": {
			replies: []WorkflowFleetPage{first, page("c1", unknown(1)), page("c2", unknown(1)), page("c3", unknown(1)),
				page("c4", unknown(1)), page("c5", unknown(1))},
			visited:  []WorkflowFleetPage{first, page("c0", unknown(1))},
			maxPages: 9, fails: "unavailable",
		},
		"resumed_page_moves_on_with_the_org": {
			replies:  []WorkflowFleetPage{first, page("c1", unknown(1)), page("c2", unknown(1), ready(2, "a")), page("", ready(3, "a"))},
			visited:  []WorkflowFleetPage{first, page("c2", unknown(1), ready(2, "a")), page("", ready(3, "a"))},
			maxPages: 3,
		},
		// The service gives up on the org in a page that lists only it.
		"service_moves_on_after_its_last_retry": {
			replies: []WorkflowFleetPage{first, page("c1", unknown(1)), page("c2", unknown(1)), page("c3", unknown(1)),
				page("c4", unknown(1)), page("", ready(2, "a")), page("d1", unknown(1))},
			visited:  []WorkflowFleetPage{first, page("c4", unknown(1)), page("", ready(2, "a"))},
			again:    6,
			maxPages: 3,
		},
		// An empty page is an answer: the service then retries three times again.
		"stops_answering_twice": {
			replies: []WorkflowFleetPage{first, page("c1", unknown(1)), page("c2", unknown(1)), page("c3"), page("c4", unknown(1)),
				page("c5", unknown(1)), page("c6", unknown(1)), page("c7", unknown(1), ready(2, "a")), page("", ready(3, "a"))},
			visited:  []WorkflowFleetPage{first, page("c7", unknown(1), ready(2, "a")), page("", ready(3, "a"))},
			maxPages: 9,
		},
		"another_org_follows": {
			replies:  []WorkflowFleetPage{first, page("c1", unknown(2)), page("", ready(3, "a")), page("d1", unknown(2))},
			visited:  []WorkflowFleetPage{first, page("c1", unknown(2)), page("", ready(3, "a"))},
			again:    3,
			maxPages: 3,
		},
		"the_org_had_nothing_more": {
			replies:  []WorkflowFleetPage{first, page("c1", unknown(2)), page("", ready(3, "a")), page("", ready(3, "a"))},
			visited:  []WorkflowFleetPage{first, page("", ready(3, "a"))},
			again:    3,
			maxPages: 2,
		},
		"the_org_had_more": {
			replies:  []WorkflowFleetPage{first, page("c1", unknown(2)), page("", ready(3, "a")), page("c1", ready(2, "b")), page("", ready(3, "a"))},
			visited:  []WorkflowFleetPage{first, page("c1", ready(2, "b")), page("", ready(3, "a"))},
			again:    3,
			maxPages: 3,
		},
		"nothing_follows": {
			replies:  []WorkflowFleetPage{first, page("c1", unknown(2)), page(""), page("d1", unknown(2))},
			visited:  []WorkflowFleetPage{first, page("c1", unknown(2)), page("")},
			again:    3,
			maxPages: 3,
		},
		"empty_page_between": {
			replies:  []WorkflowFleetPage{first, page("c1", unknown(1)), page("c2"), page("", ready(1, "b"))},
			visited:  []WorkflowFleetPage{first, page("", ready(1, "b"))},
			maxPages: 3,
		},
		"several_unreachable_orgs": {
			replies: []WorkflowFleetPage{first, page("c1", unknown(2)), page("c2", unknown(3)), page("d1", unknown(2)),
				page("c3", unknown(3)), page("c4", unknown(3)), page("c5", unknown(3)), page("c6", unknown(3))},
			visited:  []WorkflowFleetPage{first, page("c1", unknown(2)), page("c1", unknown(3))},
			again:    3,
			maxPages: 9, fails: "unavailable",
		},
		"another_org_stops_answering": {
			replies: []WorkflowFleetPage{first, page("c1", unknown(2)), page("c2", unknown(3)), page("d1", unknown(3)),
				page("", ready(3, "a"))},
			visited:  []WorkflowFleetPage{first, page("", ready(3, "a"))},
			again:    3,
			maxPages: 2,
		},
		// The first page ended inside org 1, which had nothing more. Asked
		// again from there, org 1 is the one that does not answer, so nothing
		// says that org 2 did.
		"an_earlier_org_stops_answering": {
			replies: []WorkflowFleetPage{first, page("c1", unknown(2)), page("", ready(3, "a")), page("d1", unknown(1))},
			visited: []WorkflowFleetPage{first, page("c1", unknown(2)), page("", ready(3, "a"))},
			again:   3, maxPages: 3,
		},
		// The answer leads through the cursors that the walk already used.
		"recovers_through_the_same_cursors": {
			replies: []WorkflowFleetPage{first, page("c1", unknown(2)), page("c2"), page("", ready(3, "a")),
				page("c1", ready(2, "a")), page("c2"), page("", ready(3, "a"))},
			visited:  []WorkflowFleetPage{first, page("c1", ready(2, "a")), page("c2"), page("", ready(3, "a"))},
			again:    4,
			maxPages: 9,
		},
		"budget_ends_on_the_org_that_did_not_answer": {
			replies:  []WorkflowFleetPage{first, page("c1", unknown(2)), page("", ready(3, "a")), page("d1", unknown(2))},
			visited:  []WorkflowFleetPage{first, page("c1", unknown(2))},
			again:    3,
			maxPages: 2, fails: "incomplete",
		},
		"budget_ends_on_a_held_org": {
			replies:  []WorkflowFleetPage{first, page("c1", unknown(1)), page("c2")},
			visited:  []WorkflowFleetPage{first, page("c2", unknown(1))},
			maxPages: 2, fails: "incomplete",
		},
		"same_cursor": {
			replies:  []WorkflowFleetPage{first, page("c0", unknown(1))},
			visited:  []WorkflowFleetPage{first},
			maxPages: 9, fails: "invalid_response",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var cursors []string
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				var in WorkflowFleetRequest
				require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
				cursors = append(cursors, in.Cursor)
				return workflowResponse(200, tc.replies[len(cursors)-1])
			})
			var visited []WorkflowFleetPage
			e := org.WorkflowFleetActivationsPages(t.Context(), WorkflowFleetRequest{}, tc.maxPages, func(p *WorkflowFleetPage) error {
				visited = append(visited, *p)
				return nil
			})
			require.Equal(t, tc.visited, visited)
			require.Len(t, cursors, len(tc.replies))
			for i, c := range cursors[1:] {
				want := tc.replies[i].Cursor
				if i+1 == tc.again {
					want = "c0"
				} else if tc.again > 0 && i == tc.again && tc.replies[i].Items[0].State == "unknown" {
					want = tc.replies[i-1].Cursor // the page before the repeat goes on
				}
				require.Equal(t, want, c, "request %d", i+1)
			}
			require.LessOrEqual(t, len(visited), tc.maxPages)
			switch tc.fails {
			case "":
				require.NoError(t, e)
			case "incomplete":
				require.ErrorIs(t, e, ErrWorkflowIncomplete)
			default:
				var we *WorkflowError
				require.ErrorAs(t, e, &we)
				require.Equal(t, tc.fails, we.Code)
				if tc.fails == "unavailable" {
					require.Equal(t, "SITE_UNAVAILABLE", we.Reason)
					require.True(t, we.Retryable)
				}
			}
		})
	}
	// Resuming a walk that stopped always makes progress, also when an org
	// never answers and as many empty pages follow it as the budget allows.
	// Positions are p<n>: org 1 is unreachable, org 6 is the only one with a policy.
	resumed := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		var in WorkflowFleetRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		n, _ := strconv.Atoi(strings.TrimPrefix(in.Cursor, "p"))
		next := fmt.Sprint("p", n+1)
		switch n {
		case 1:
			return workflowResponse(200, page(next, unknown(1)))
		case 6:
			return workflowResponse(200, page("", ready(6, "a")))
		}
		return workflowResponse(200, page(next))
	})
	for budget := 1; budget <= 8; budget++ {
		in, items := WorkflowFleetRequest{Cursor: "p1"}, []WorkflowFleetActivation{}
		for calls := 0; ; calls++ {
			require.Less(t, calls, 10, "budget %d", budget)
			err := resumed.WorkflowFleetActivationsPages(t.Context(), in, budget, func(p *WorkflowFleetPage) error {
				items = append(items, p.Items...)
				in.Cursor = p.Cursor
				return nil
			})
			if err == nil {
				break
			}
			require.ErrorIs(t, err, ErrWorkflowIncomplete)
		}
		require.Equal(t, []WorkflowFleetActivation{unknown(1), ready(6, "a")}, items, "budget %d", budget)
	}
	// A failed request does not lose the position of the walk either, whether
	// it reads the next page or asks again for the unreachable org.
	for _, replies := range [][]WorkflowFleetPage{
		{page("c1", unknown(1)), page("c2")},
		{page("c1", unknown(1)), page("c2"), page("", ready(3, "a"))},
	} {
		sent := 0
		failing := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			sent++
			if sent > len(replies) {
				return workflowResponse(429, Dict{"error": "quota exceeded"})
			}
			return workflowResponse(200, replies[sent-1])
		})
		var visited []WorkflowFleetPage
		err := failing.WorkflowFleetActivationsPages(t.Context(), WorkflowFleetRequest{Cursor: "c0"}, 9, func(p *WorkflowFleetPage) error {
			visited = append(visited, *p)
			return nil
		})
		require.Equal(t, "rate_limited", WorkflowErrorCode(err))
		require.Equal(t, []WorkflowFleetPage{page("c2", unknown(1))}, visited)
	}
	// A service that never moves on does not hold the caller for ever.
	requests, visits := 0, 0
	endless := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		requests++
		return workflowResponse(200, page(fmt.Sprint("e", requests), unknown(requests)))
	})
	e := endless.WorkflowFleetActivationsPages(t.Context(), WorkflowFleetRequest{Cursor: "c0"}, 2, func(p *WorkflowFleetPage) error {
		visits++
		require.NotEmpty(t, p.Cursor, "the last page resumes the walk")
		return nil
	})
	require.Equal(t, 1, visits)
	require.ErrorIs(t, e, ErrWorkflowIncomplete)
	require.LessOrEqual(t, requests, 60)
	// A cancelled context ends the wait, and keeps the position too.
	workflowFleetRetryWaits = []time.Duration{time.Hour}
	ctx, cancel := context.WithCancel(t.Context())
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		defer cancel()
		return workflowResponse(200, page("c1", unknown(1)))
	})
	var visited []WorkflowFleetPage
	e = org.WorkflowFleetActivationsPages(ctx, WorkflowFleetRequest{Cursor: "c0"}, 2, func(p *WorkflowFleetPage) error {
		visited = append(visited, *p)
		return nil
	})
	require.ErrorIs(t, e, context.Canceled)
	require.Equal(t, []WorkflowFleetPage{page("c1", unknown(1))}, visited)
}

// The fleet spans the user's orgs, so a user API key's token must not name
// the client's org. The other calls keep the token of the client's org.
func TestWorkflowFleetToken(t *testing.T) {
	for name, tc := range map[string]struct {
		uid   string
		perms []string
		scope url.Values
	}{
		"user_key": {uid: "user", scope: url.Values{"uid": {"user"}, "oid": {"-"}}},
		// An empty list is no limit, for the fleet as for every other call.
		"user_key_empty_perms": {uid: "user", perms: []string{}, scope: url.Values{"uid": {"user"}, "oid": {"-"}}},
		"user_key_limited":     {uid: "user", perms: []string{"workflow_policy.get"}, scope: url.Values{"uid": {"user"}, "oid": {"-"}, "perms": {"workflow_policy.get"}}},
		"org_key":              {scope: url.Values{"oid": {testOID}}},
	} {
		t.Run(name, func(t *testing.T) {
			var exchanged []url.Values
			used := map[string]string{}
			refuse := true
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "jwt.invalid" {
					raw, _ := io.ReadAll(r.Body)
					form, err := url.ParseQuery(string(raw))
					require.NoError(t, err)
					form.Del("secret")
					exchanged = append(exchanged, form)
					return workflowResponse(200, Dict{"jwt": fmt.Sprint("token-", len(exchanged))})
				}
				fleet := strings.HasSuffix(r.URL.Path, "/workflows-fleet/activations")
				used[r.URL.Path] = r.Header.Get("Authorization")
				if fleet && refuse {
					refuse = false
					return workflowResponse(401, "{}")
				}
				return workflowResponse(200, Dict{"items": []any{}})
			})
			org.client.options.APIKey, org.client.options.UID, org.client.options.Permissions = "key", tc.uid, tc.perms
			org.client.jwtURL = "https://jwt.invalid"
			_, e := org.WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
			require.Equal(t, "denied", WorkflowErrorCode(e))
			for range 2 {
				_, e = org.WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
				require.NoError(t, e)
				_, e = org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{})
				require.NoError(t, e)
			}
			// The refused token is dropped, and the next one is reused.
			require.Equal(t, tc.scope, exchanged[0])
			require.Equal(t, tc.scope, exchanged[1])
			if tc.uid == "" {
				require.Len(t, exchanged, 2)
				return
			}
			require.Len(t, exchanged, 3)
			require.Equal(t, testOID, exchanged[2].Get("oid"))
			require.Equal(t, "Bearer token-2", used["/v1/workflows-fleet/activations"])
			require.Equal(t, "Bearer token-3", used["/v1/workflows/"+testOID+"/runs/search"])
		})
	}
}

// A package for other orgs takes the token of a fleet call. An upload says whom
// it is for. For a build the service has to say it, once.
func TestWorkflowTargetsToken(t *testing.T) {
	const org, wide = testOID, "-"
	denied := Dict{"error_code": "denied", "reason_code": "NOT_ALLOWED", "field": "targets", "retryable": false}
	other := Dict{"error_code": "denied", "reason_code": "NOT_ALLOWED", "retryable": false}
	later := Dict{"error_code": "a_later_code", "reason_code": "NOT_ALLOWED", "field": "targets", "retryable": false}
	both, limit := []string{"workflow.get", "workflow.set"}, "workflow.get,workflow.set"
	build := wf.CompileProjectRequest{ProjectSHA256: oldArtifact, LockSHA256: oldArtifact, SourceTreeSHA256: oldArtifact, SuiteSHA256: oldArtifact, RuntimeID: "python", UploadID: "up", IdempotencyKey: "k"}
	file := []wf.UploadFile{{Kind: "source", SHA256: oldArtifact, Size: 3}}
	compile := func(o *Organization) error {
		_, err := o.WorkflowCompileProject(t.Context(), build)
		return err
	}
	upload := func(targets ...string) func(*Organization) error {
		return func(o *Organization) error {
			_, err := o.WorkflowCreateUpload(t.Context(), wf.CreateUploadRequest{Files: file, Targets: targets, IdempotencyKey: "k"})
			return err
		}
	}
	for name, tc := range map[string]struct {
		uid     string
		perms   []string
		call    func(*Organization) error
		refusal Dict // of the token of the client's org
		status  int  // of the refusal, 403 when 0
		again   bool // the other token is refused too
		used    []string
		ok      bool
		unknown bool
	}{
		"upload":                    {uid: "user", call: upload(), used: []string{org}, ok: true},
		"upload with targets":       {uid: "user", call: upload(workflowTestOID(2)), used: []string{wide}, ok: true},
		"upload for its own org":    {uid: "user", call: upload(testOID), used: []string{org}, ok: true},
		"upload for both":           {uid: "user", call: upload(testOID, workflowTestOID(2)), used: []string{wide}, ok: true},
		"upload with an org key":    {call: upload(workflowTestOID(2)), refusal: denied, used: []string{org}},
		"upload with a limited key": {uid: "user", perms: both, call: upload(workflowTestOID(2)), used: []string{wide + limit}, ok: true},
		"upload, not permitted":     {uid: "user", perms: []string{"workflow.get"}, call: upload(workflowTestOID(2))},
		"build":                     {uid: "user", call: compile, used: []string{org}, ok: true},
		"build for others":          {uid: "user", call: compile, refusal: denied, used: []string{org, wide}, ok: true},
		// The repeat begins with the token that the build needs.
		"build for others, repeated": {uid: "user", call: func(o *Organization) error { return cmp.Or(compile(o), compile(o)) }, refusal: denied, used: []string{org, wide, wide}, ok: true},
		"build with a limited key":   {uid: "user", perms: both, call: compile, refusal: denied, used: []string{org + limit, wide + limit}, ok: true},
		"build, refused twice":       {uid: "user", call: compile, refusal: denied, again: true, used: []string{org, wide}},
		"build, other refusal":       {uid: "user", call: compile, refusal: other, used: []string{org}},
		"build, other status":        {uid: "user", call: compile, refusal: denied, status: 408, used: []string{org}, unknown: true},
		"build, later refusal":       {uid: "user", call: compile, refusal: later, status: 409, used: []string{org}},
		"build with an org key":      {call: compile, refusal: denied, used: []string{org}},
		"build, not permitted":       {uid: "user", perms: []string{"workflow.set"}, call: compile, refusal: denied, used: []string{org + "workflow.set"}},
	} {
		t.Run(name, func(t *testing.T) {
			var used, bodies []string
			o := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				if r.URL.Host == "jwt.invalid" {
					form, err := url.ParseQuery(string(raw))
					require.NoError(t, err)
					return workflowResponse(200, Dict{"jwt": form.Get("oid") + form.Get("perms")})
				}
				token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				used, bodies = append(used, token), append(bodies, string(raw))
				switch {
				case tc.refusal != nil && (tc.again || strings.HasPrefix(token, org)):
					return workflowResponse(cmp.Or(tc.status, 403), tc.refusal)
				case strings.HasSuffix(r.URL.Path, "/uploads"):
					var asked wf.CreateUploadRequest
					require.NoError(t, json.Unmarshal(raw, &asked))
					return workflowResponse(int(workflowRoutes["create_upload"].SuccessStatus), wf.Upload{
						UploadID: "up", ExpiresAtMS: uint64(time.Now().Add(time.Minute).UnixMilli()), Targets: asked.Targets,
						Slots: []wf.Slot{{Slot: "slot", SHA256: oldArtifact, Size: 3, URL: "https://storage.googleapis.com/bucket/object?signature=x"}},
					})
				}
				return workflowResponse(202, wf.Build{BuildID: "build", State: "queued", Revision: "1"})
			})
			o.client.options.APIKey, o.client.options.UID, o.client.options.Permissions = "key", tc.uid, tc.perms
			o.client.jwtURL = "https://jwt.invalid"
			err := tc.call(o)
			require.Equal(t, tc.used, used)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.Equal(t, tc.unknown, IsWorkflowOutcomeUnknown(err))
			}
			if len(bodies) == 2 {
				require.Equal(t, bodies[0], bodies[1])
			}
		})
	}
}

// A caller's JWT is the identity. A key that a loader finds may be another person's.
func TestWorkflowKeepsAGivenJWT(t *testing.T) {
	denied := Dict{"error_code": "denied", "reason_code": "NOT_ALLOWED", "field": "targets", "retryable": false}
	build := wf.CompileProjectRequest{ProjectSHA256: oldArtifact, LockSHA256: oldArtifact, SourceTreeSHA256: oldArtifact, SuiteSHA256: oldArtifact, RuntimeID: "python", UploadID: "up", IdempotencyKey: "k"}
	config := filepath.Join(t.TempDir(), "credentials")
	require.NoError(t, os.WriteFile(config, []byte("oid: "+testOID+"\nuid: ambient\napi_key: "+workflowTestOID(8)+"\n"), 0o600))
	t.Setenv("LC_CURRENT_ENV", "")
	t.Setenv("LC_OID", testOID)
	t.Setenv("LC_UID", "ambient")
	t.Setenv("LC_API_KEY", workflowTestOID(8))
	for name, tc := range map[string]struct {
		in     ClientOptions
		loader ClientOptionLoader
		token  string
	}{
		"key from the environment": {ClientOptions{JWT: "given"}, &EnvironmentClientOptionLoader{}, "given"},
		"key from a file":          {ClientOptions{JWT: "given"}, NewFileClientOptionLoader(config), "given"},
		"no key":                   {ClientOptions{JWT: "given", OID: testOID}, &EnvironmentClientOptionLoader{}, "given"},
		// Without an OID or a UID the key of the caller is not used, and the file has another one.
		"unused key of the caller": {ClientOptions{JWT: "given", APIKey: workflowTestOID(9)}, NewFileClientOptionLoader(config), "given"},
		"key of the caller":        {ClientOptions{JWT: "given", OID: testOID, UID: "own", APIKey: workflowTestOID(9)}, &EnvironmentClientOptionLoader{}, "of own"},
	} {
		t.Run(name, func(t *testing.T) {
			client, err := NewClientFromLoader(tc.in, &LCLoggerEmpty{}, tc.loader)
			require.NoError(t, err)
			used := map[string]bool{}
			client.jwtURL, client.baseURL = "https://jwt.invalid", "https://workflow.invalid"
			client.httpClient = &http.Client{Transport: workflowRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "jwt.invalid" {
					raw, _ := io.ReadAll(r.Body)
					form, err := url.ParseQuery(string(raw))
					require.NoError(t, err)
					return workflowResponse(200, Dict{"jwt": "of " + form.Get("uid")})
				}
				used[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] = true
				return workflowResponse(403, denied)
			})}
			org := &Organization{client: client}
			// The generic client may replace its own JWT meanwhile.
			client.options.JWT = "replaced"
			_, err = org.WorkflowCreateUpload(t.Context(), wf.CreateUploadRequest{Files: []wf.UploadFile{{Kind: "source", SHA256: oldArtifact, Size: 3}}, Targets: []string{workflowTestOID(2)}, IdempotencyKey: "k"})
			require.Equal(t, "denied", WorkflowErrorCode(err))
			_, err = org.WorkflowCompileProject(t.Context(), build)
			require.Equal(t, "denied", WorkflowErrorCode(err))
			_, err = org.WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
			require.Equal(t, "denied", WorkflowErrorCode(err))
			require.Equal(t, map[string]bool{tc.token: true}, used)
		})
	}
}

// A client without the permission is refused before it gets a fleet token.
func TestWorkflowFleetTokenKeepsPermissionLimit(t *testing.T) {
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request to %s", r.URL)
		return workflowResponse(500, "{}")
	})
	org.client.options.APIKey, org.client.options.UID, org.client.options.Permissions = "key", "user", []string{"workflow.get"}
	_, e := org.WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
	require.Equal(t, "denied", WorkflowErrorCode(e))
}

// The generic client replaces its JWT while Workflows calls run. The race
// detector fails this test if a Workflows call reads that JWT.
func TestWorkflowCallsDoNotReadTheGenericJWT(t *testing.T) {
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "jwt.invalid" {
			return workflowResponse(200, Dict{"jwt": "token"})
		}
		return workflowResponse(200, Dict{"items": []any{}})
	})
	org.client.options.APIKey, org.client.options.UID = "key", "user"
	org.client.jwtURL = "https://jwt.invalid"
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 50 {
			_, e := org.client.RefreshJWT(time.Hour)
			assert.NoError(t, e)
		}
	}()
	for range 50 {
		_, e := org.WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
		require.NoError(t, e)
		_, e = org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{})
		require.NoError(t, e)
	}
}

// A write without a version relays a backend failure as a 400, also when the
// record may have been stored.
func TestWorkflowUnversionedWriteOutcome(t *testing.T) {
	for body, unknown := range map[string]bool{
		`{"error":"deadline exceeded","retry":true}`:                 true,
		`{"error":"deadline exceeded","retry":false}`:                true,
		`{"error":"lc_error_code:INVALID_RECORD - x","retry":false}`: false,
		`{"error":"invalid workflow record"}`:                        false,
	} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(400, body) })
		e := org.workflowCAS(t.Context(), WorkflowTableHive, "scores", wf.Object{}, oldArtifact, &UsrMtd{Enabled: true})
		require.Error(t, e)
		require.Equal(t, unknown, IsWorkflowOutcomeUnknown(e), body)
	}
}

// A refusal decided before the write is never an unknown outcome, whatever
// its code.
func TestWorkflowRefusedWriteIsNotUnknown(t *testing.T) {
	for _, code := range []string{"incomplete", "outcome_unknown"} {
		body := fmt.Sprintf(`{"error_code":%q,"retryable":false`, code)
		require.True(t, IsWorkflowOutcomeUnknown(workflowFailure("hive", 409, []byte(body+"}"), true)))
		e := workflowFailure("hive", 409, []byte(body+`,"http_status":409,"error":"x"}`), true)
		require.Equal(t, code, WorkflowErrorCode(e))
		require.False(t, IsWorkflowOutcomeUnknown(e))
	}
}

// A refused record says which field is wrong, whichever part of the service
// refused it.
func TestWorkflowRefusalMessage(t *testing.T) {
	long := strings.Repeat("x", 2000)
	for name, tc := range map[string]struct {
		op, body, want string
		status         int
		field, message string
	}{
		"the gateway": {"hive", `{"error_code":"invalid","field":"queue.ttl_seconds","retryable":false,"http_status":400,"error":"queue.ttl_seconds must be a whole number from 300 to 604800"}`,
			"workflow: invalid (HTTP 400): queue.ttl_seconds must be a whole number from 300 to 604800", 400, "queue.ttl_seconds", "queue.ttl_seconds must be a whole number from 300 to 604800"},
		"a list entry": {"hive", `{"error_code":"invalid","field":"dr_rules[1]","retryable":false,"http_status":400,"error":"dr_rules[1] must be a string"}`,
			"workflow: invalid (HTTP 400): dr_rules[1] must be a string", 400, "dr_rules[1]", "dr_rules[1] must be a string"},
		"no sentence":     {"hive", `{"error_code":"conflict","reason_code":"PACKAGE_PENDING","retryable":true,"http_status":409,"error":"PACKAGE_PENDING"}`, "workflow: conflict PACKAGE_PENDING (HTTP 409)", 409, "", ""},
		"control bytes":   {"hive", `{"error_code":"invalid","retryable":false,"http_status":400,"error":"a\u001b[31m\nb"}`, "workflow: invalid (HTTP 400): a [31m b", 400, "", "a [31m b"},
		"too long":        {"hive", `{"error_code":"invalid","retryable":false,"http_status":400,"error":"` + long + `"}`, "workflow: invalid (HTTP 400): " + long[:1024] + "...", 400, "", long[:1024] + "..."},
		"another status":  {"hive", `{"error_code":"unavailable","retryable":true,"http_status":400,"error":"proxy text"}`, "workflow: invalid_response (HTTP 502)", 502, "", ""},
		"not a refusal":   {"hive", `{"error":"proxy text"}`, "workflow: invalid_response (HTTP 400)", 400, "", ""},
		"another request": {"start_run", `{"error_code":"invalid","retryable":false,"http_status":400,"error":"text"}`, "workflow: invalid (HTTP 400)", 400, "", ""},
	} {
		var we *WorkflowError
		require.ErrorAs(t, workflowFailure(tc.op, tc.status, []byte(tc.body), true), &we, name)
		require.Equal(t, tc.want, we.Error(), name)
		require.Equal(t, tc.field, we.Field, name)
		require.Equal(t, tc.message, we.Message, name)
	}
	// The record store has rules of its own and answers with its error code.
	for body, want := range map[string]WorkflowError{
		`{"error":"lc_error_code:INVALID - workflow_policy/triage: http_hosts[0] must not be an IP address","retry":false}`:                  {Code: "invalid", Status: 400, Message: "workflow_policy/triage: http_hosts[0] must not be an IP address"},
		`{"error":"lc_error_code:INVALID - workflow_policy/triage: a table could not be read now","retry":true}`:                             {Code: "invalid", Status: 400, Message: "workflow_policy/triage: a table could not be read now", Retryable: true},
		`{"error":"lc_error_code:INVALID - workflow_policy/triage: identity must be hive://secret/<name>","retry":false}`:                    {Code: "invalid", Status: 400, Message: "workflow_policy/triage: identity must be hive://secret/<name>"},
		`{"error":"lc_error_code:INVALID - workflow_policy/triage: inspect_fields[0] must start with a step id or \"input\"","retry":false}`: {Code: "invalid", Status: 400, Message: `workflow_policy/triage: inspect_fields[0] must start with a step id or "input"`},
		`{"error":"lc_error_code:INVALID_EXPIRY_TIME","retry":true}`:                                                                         {Code: "invalid", Status: 400, Message: hivePastExpiry},
		`{"error":"lc_error_code:INVALID - lc_error_code:INVALID_EXPIRY_TIME","retry":false}`:                                                {Code: "invalid", Status: 400, Message: hivePastExpiry},
		`{"error":"lc_error_code:INVALID - lc_error_code:INVALID_EXPIRY_TIME","retry":true}`:                                                 {Code: "invalid", Status: 400, Message: hivePastExpiry},
		// An earlier record store showed values of the record.
		`{"error":"lc_error_code:INVALID - workflow_connection/slack: secret hive://secret/canary: this write binds the connection's secrets, so the workflow would use that secret","retry":false}`: {Code: "invalid", Status: 400},
		`{"error":"lc_error_code:INVALID - workflow_policy/triage: workflow_policy: http_hosts[0]: host \"canary\" must be lowercase","retry":false}`:                                                {Code: "invalid", Status: 400},
		`{"error":"lc_error_code:INVALID - workflow_policy/triage: owner \"canary\" is wrong","retry":false}`:                                                                                        {Code: "invalid", Status: 400},
		`{"error":"lc_error_code:INVALID - workflow_policy/triage: letters, \"_\" or \"-\"","retry":false}`:                                                                                          {Code: "invalid", Status: 400, Message: `workflow_policy/triage: letters, "_" or "-"`},
		`{"error":"lc_error_code:QUOTA - private text"}`: {Code: "invalid_response", Status: 400},
	} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(400, body) })
		err := org.workflowCAS(t.Context(), WorkflowTableHive, "scores", wf.Object{}, oldArtifact, &UsrMtd{Enabled: true})
		var we *WorkflowError
		require.ErrorAs(t, err, &we)
		require.Equal(t, want, *we)
	}
}

// Every refused operation says why, also with a reason that is newer than the
// contract of this version.
func TestWorkflowRefusalReason(t *testing.T) {
	limit := WorkflowError{Status: 429, Code: "budget_exceeded", Reason: "LIMIT_REACHED", Field: "max_starts_per_hour", RetryAfterMS: 9,
		Message: "max_starts_per_hour is reached: the policy allows 100 runs an hour"}
	for name, tc := range map[string]struct {
		status int
		body   string
		want   WorkflowError
		text   string
	}{
		"a later reason": {429, `{"error_code":"budget_exceeded","reason_code":"LIMIT_REACHED","field":"max_starts_per_hour","message":"max_starts_per_hour is reached: the policy allows 100 runs an hour","retryable":false,"retry_after_ms":9}`,
			limit, "workflow: budget_exceeded LIMIT_REACHED (HTTP 429): max_starts_per_hour is reached: the policy allows 100 runs an hour"},
		"no sentence": {403, `{"error_code":"denied","reason_code":"POLICY_PAUSED","field":"paused","retryable":false}`,
			WorkflowError{Status: 403, Code: "denied", Reason: "POLICY_PAUSED", Field: "paused"}, "workflow: denied POLICY_PAUSED (HTTP 403): field paused"},
		"control bytes": {400, `{"error_code":"invalid","message":"a\u001b[31m\n\u202eb","retryable":false}`,
			WorkflowError{Status: 400, Code: "invalid", Message: "a [31m b"}, "workflow: invalid (HTTP 400): a [31m b"},
		"too large": {413, `{"error_code":"invalid","reason_code":"REQUEST_INVALID","message":"the request body must be at most 1 MiB","retryable":false}`,
			WorkflowError{Status: 413, Code: "invalid", Reason: "REQUEST_INVALID", Message: "the request body must be at most 1 MiB"}, "workflow: invalid REQUEST_INVALID (HTTP 413): the request body must be at most 1 MiB"},
		"a missing permission": {401, `{"error":"unauthorized: missing permission workflow.exec"}`,
			WorkflowError{Status: 401, Code: "denied", Message: "the caller needs the permission workflow.exec"}, "workflow: denied (HTTP 401): the caller needs the permission workflow.exec"},
		"a later member": {403, `{"error_code":"denied","debug":"private","message":"a sentence","retryable":false}`,
			WorkflowError{Status: 403, Code: "denied", Message: "a sentence", UnknownFields: []string{"debug"}}, "workflow: denied (HTTP 403): a sentence"},
		// Not an error of the contract: the code of the status, none of the text.
		"another 401":    {401, `{"error":"unauthorized: org proxy text"}`, WorkflowError{Status: 401, Code: "denied"}, "workflow: denied (HTTP 401)"},
		"no reason":      {403, `{"error_code":"denied","reason_code":"proxy text!","message":"proxy text","retryable":false}`, WorkflowError{Status: 403, Code: "denied"}, "workflow: denied (HTTP 403)"},
		"another status": {409, `{"error_code":"denied","message":"proxy text","retryable":false}`, WorkflowError{Status: 409, Code: "conflict"}, "workflow: conflict (HTTP 409)"},
	} {
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			// The service says all of it without being asked.
			require.Empty(t, r.Header.Values("Accept"), name)
			return workflowResponse(tc.status, tc.body)
		})
		_, err := org.WorkflowStartRun(t.Context(), wf.StartRunRequest{Workflow: "triage", Inputs: wf.Object{}, IdempotencyKey: "k"})
		var we *WorkflowError
		require.ErrorAs(t, err, &we, name)
		got := *we
		got.Operation, got.IdempotencyKey = "", ""
		require.Equal(t, tc.want, got, name)
		require.Equal(t, tc.text, err.Error(), name)
	}
}

// Without a deadline of its own, the wait for a build still ends.
func TestWorkflowPublicationTimeout(t *testing.T) {
	defer func(d time.Duration) { workflowPublicationTimeout = d }(workflowPublicationTimeout)
	workflowPublicationTimeout = time.Millisecond
	building := &wf.Build{BuildID: "job", Revision: "1", State: "building", PackageSHA256: oldArtifact}
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if r.Context().Err() != nil {
			return nil, r.Context().Err()
		}
		return workflowResponse(200, building)
	})
	last, err := org.waitForPublication(context.Background(), building, oldArtifact)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, "building", last.State)
}

type cutBody struct{}

func (cutBody) Read([]byte) (int, error) {
	return 0, errors.New("read tcp 10.0.0.1:443: connection reset by peer")
}
func (cutBody) Close() error { return nil }

// stalledBody sends nothing until the request ends.
type stalledBody struct{ ctx context.Context }

func (b stalledBody) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }
func (stalledBody) Close() error               { return nil }

// The error of a cut answer never holds the transport's own.
func TestWorkflowCutAnswer(t *testing.T) {
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: cutBody{}}, nil
	})
	_, err := org.WorkflowGetBuild(t.Context(), wf.GetBuildRequest{BuildID: "job"})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))
	require.Equal(t, io.ErrUnexpectedEOF, errors.Unwrap(err))
}

// A poll without an answer says nothing about the build: it is repeated until
// the deadline. A refusal ends the wait. The time is the bubble's own.
func TestWorkflowPublicationSurvivesLostPolls(t *testing.T) {
	building := &wf.Build{BuildID: "job", Revision: "1", State: "building", PackageSHA256: oldArtifact}
	completed := &wf.Build{BuildID: "job", Revision: "2", State: "completed", PackageSHA256: oldArtifact, ArtifactSHA256: newArtifact}
	type reply func(*http.Request) (*http.Response, error)
	status := func(code int, body any) reply {
		return func(*http.Request) (*http.Response, error) { return workflowResponse(code, body) }
	}
	hangs := func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	busy := wf.Error{ErrorCode: "unavailable", Retryable: true, RetryAfterMS: 60_000}
	// The shortest of the pauses that chance allows: the most requests.
	defer func(spread func(time.Duration) time.Duration) { workflowPollSpread = spread }(workflowPollSpread)
	workflowPollSpread = func(pause time.Duration) time.Duration { return pause }
	limit := 10 * time.Minute
	var prepare func(*Organization, context.CancelFunc)
	wait := func(replies []reply, last reply) (build *wf.Build, err error, polls int, took time.Duration) {
		synctest.Test(t, func(t *testing.T) {
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				require.Equal(t, http.MethodGet, r.Method)
				polls++
				if polls <= len(replies) {
					return replies[polls-1](r)
				}
				return last(r)
			})
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()
			if prepare != nil {
				prepare(org, cancel)
			}
			start := time.Now()
			build, err = org.waitForPublication(ctx, building, oldArtifact)
			took = time.Since(start)
		})
		return
	}

	lost := []reply{
		status(504, "upstream request timeout"),
		func(*http.Request) (*http.Response, error) { return nil, io.EOF },
		hangs,
		status(429, "{}"),
		status(408, ""),
		func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: cutBody{}}, nil
		},
		status(200, building),
		status(503, busy),
	}
	build, err, polls, took := wait(lost, status(200, completed))
	require.NoError(t, err)
	require.Equal(t, completed, build)
	require.Equal(t, len(lost)+1, polls)
	// 1+2+4+8+15+15 s of backoff and 15 s for the poll that hangs, a tenth of these
	// 60 s after an answer, and the 60 s the service asks for.
	require.Equal(t, 126*time.Second, took)

	// The service allows a caller 7200 reads an hour in one organization, for all its
	// tools: 21 publications that wait together for 25 minutes need less than half.
	limit = 25 * time.Minute
	_, err, polls, _ = wait(nil, status(200, building))
	require.Equal(t, context.DeadlineExceeded, err)
	require.Less(t, 21*polls, 7200/2)
	limit = 10 * time.Minute

	// A build that ends during the last long pause is seen.
	start := time.Time{}
	build, err, _, took = wait(nil, func(*http.Request) (*http.Response, error) {
		if start.IsZero() {
			start = time.Now()
		}
		if time.Since(start) >= limit-5*time.Second {
			return workflowResponse(200, completed)
		}
		return workflowResponse(200, building)
	})
	require.NoError(t, err)
	require.Equal(t, completed, build)
	require.Equal(t, limit-workflowLastPoll, took)

	// A limit of requests does not end the wait. When the time is up all the same,
	// the error names it.
	limited := status(429, Dict{"error_code": "budget_exceeded", "reason_code": "LIMIT_REACHED", "retryable": true, "retry_after_ms": 60_000, "message": "the limit of 7200 requests is reached"})
	build, err, _, took = wait([]reply{limited, limited}, status(200, completed))
	require.NoError(t, err)
	require.Equal(t, completed, build)
	require.Equal(t, 2*time.Minute, took)
	limit = 570 * time.Second // between two polls
	build, err, polls, took = wait(nil, limited)
	require.Equal(t, building, build)
	require.Equal(t, 10, polls)
	require.Equal(t, limit, took)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	var refused *WorkflowError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, []any{"unavailable", "LIMIT_REACHED", 429, uint64(60_000)}, []any{refused.Code, refused.Reason, refused.Status, refused.RetryAfterMS})
	require.Equal(t, "the last polls of build job were refused because of too many requests (the limit of 7200 requests is reached). The service accepted the build, and it may still be running: do not publish it again, go on with WorkflowGetBuild", refused.Message)
	limit = 10 * time.Minute

	for name, last := range map[string]reply{"504": status(504, ""), "no answer": hangs} {
		build, err, _, took = wait(nil, last)
		require.Equal(t, building, build, name)
		require.Equal(t, "unavailable", WorkflowErrorCode(err), name)
		require.ErrorIs(t, err, context.DeadlineExceeded, name)
		require.ErrorContains(t, err, "build job", name)
		require.Equal(t, 10*time.Minute, took, name)
	}
	// The last poll was answered: only the time is up.
	_, err, _, _ = wait([]reply{status(504, "")}, status(200, building))
	require.Equal(t, context.DeadlineExceeded, err)

	for code, want := range map[int]string{401: "denied", 403: "denied", 404: "not_found", 400: "invalid_response", 200: "invalid_response"} {
		build, err, polls, _ = wait(nil, status(code, "{}"))
		require.Equal(t, building, build, code)
		require.Equal(t, want, WorkflowErrorCode(err), code)
		require.Equal(t, 1, polls, code)
	}
	// The status of a refusal settles it, also when its body is cut.
	for name, body := range map[string]func(*http.Request) io.ReadCloser{
		"cut":     func(*http.Request) io.ReadCloser { return cutBody{} },
		"stalled": func(r *http.Request) io.ReadCloser { return stalledBody{r.Context()} },
	} {
		_, err, polls, _ = wait(nil, func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 403, Header: http.Header{}, Body: body(r)}, nil
		})
		require.Equal(t, "denied", WorkflowErrorCode(err), name)
		require.Equal(t, 1, polls, name)
	}

	// The service cannot hold a wait past the deadline, nor a poll back for more
	// than an hour.
	asks := status(503, wf.Error{ErrorCode: "unavailable", Retryable: true, RetryAfterMS: 1<<53 - 1})
	_, err, polls, took = wait(nil, asks)
	require.Equal(t, "unavailable", WorkflowErrorCode(err))
	require.Equal(t, 1, polls)
	require.Equal(t, 10*time.Minute, took)
	limit = 2 * time.Hour
	_, err, _, took = wait([]reply{asks}, status(200, completed))
	require.NoError(t, err)
	require.Equal(t, time.Hour, took)

	// A poll that the deadline cuts short says nothing about the service.
	limit = 10 * time.Second
	build, err, polls, took = wait(nil, hangs)
	require.Equal(t, building, build)
	require.Equal(t, context.DeadlineExceeded, err)
	require.Equal(t, 1, polls)
	require.Equal(t, limit, took)
	limit = 10 * time.Minute

	// Cancelling ends the wait with the caller's own error, also after a lost poll.
	prepare = func(_ *Organization, cancel context.CancelFunc) { time.AfterFunc(20*time.Second, cancel) }
	for name, last := range map[string]reply{"between polls": status(504, ""), "during a poll": hangs} {
		build, err, _, took = wait(nil, last)
		require.Equal(t, building, build, name)
		require.Equal(t, context.Canceled, err, name)
		require.Equal(t, 20*time.Second, took, name)
	}

	// A hook that waits for its turn past the end of a poll does not end the wait.
	turns := 0
	prepare = func(org *Organization, _ context.CancelFunc) {
		org.client.options.BeforeDecode = func(ctx context.Context, _ int) (func(), error) {
			if turns++; turns == 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return nil, nil
		}
	}
	build, err, polls, _ = wait(nil, status(200, completed))
	require.NoError(t, err)
	require.Equal(t, completed, build)
	require.Equal(t, 2, polls)

	// The token service can fail during a wait too.
	tokens := 0
	prepare = func(org *Organization, _ context.CancelFunc) {
		org.client.options.JWT, org.client.options.APIKey, org.client.jwtURL = "", "fixture", "https://jwt.invalid"
		poll := org.client.httpClient.Transport
		org.client.httpClient.Transport = workflowRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != "jwt.invalid" {
				return poll.RoundTrip(r)
			}
			if tokens++; tokens == 1 {
				return workflowResponse(503, "")
			}
			return workflowResponse(200, map[string]string{"jwt": "token"})
		})
	}
	build, err, polls, _ = wait(nil, status(200, completed))
	require.NoError(t, err)
	require.Equal(t, completed, build)
	require.Equal(t, []int{1, 2}, []int{polls, tokens})

	// A hook that is only slow, or an answer that is wrong, ends the wait.
	prepare = func(org *Organization, _ context.CancelFunc) {
		org.client.options.BeforeDecode = func(context.Context, int) (func(), error) {
			time.Sleep(20 * time.Second)
			return nil, nil
		}
	}
	_, err, polls, _ = wait(nil, status(200, "{}"))
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))
	require.Equal(t, 1, polls)
}

// Without an answer from the token service nothing is known about the credentials.
func TestWorkflowTokenServiceUnavailable(t *testing.T) {
	for status, want := range map[int]string{0: "unavailable", 503: "unavailable", 429: "unavailable", 408: "unavailable", 401: "authentication_failed", 400: "authentication_failed"} {
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			require.Equal(t, "jwt.invalid", r.URL.Host)
			if status == 0 {
				return nil, errors.New("proxy http://user:password@proxy.invalid")
			}
			return workflowResponse(status, "")
		})
		org.client.options.JWT, org.client.options.APIKey, org.client.jwtURL = "", "fixture", "https://jwt.invalid"
		_, err := org.WorkflowGetBuild(t.Context(), wf.GetBuildRequest{BuildID: "job"})
		require.Equal(t, want, WorkflowErrorCode(err), status)
		require.False(t, IsWorkflowOutcomeUnknown(err))
		require.NoError(t, errors.Unwrap(err))
	}
}

func TestWorkflowReviewQueue(t *testing.T) {
	calls := 0
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "/v1/workflows/"+testOID+"/releases/search", r.URL.Path)
		var in wf.ListReleasesRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		require.Equal(t, wf.ListReleasesRequest{State: "awaiting_review", Workflow: "triage"}, in)
		return workflowResponse(200, wf.ReleasePage{Items: []wf.ReleaseSummary{}})
	})
	require.NoError(t, org.WorkflowListReviewQueuePages(t.Context(), "triage", 1, func(*wf.ReleasePage) error { return nil }))
	require.Equal(t, 1, calls)
}

// Every row of the shared table vectors goes through the validator callers
// use, so it cannot drift from the rules the service applies.
func TestWorkflowTableRowVectors(t *testing.T) {
	type record struct {
		Value map[string]any `json:"value"`
	}
	var vectors struct {
		Tables  map[string]WorkflowTable `json:"tables"`
		Columns struct {
			Accept []string `json:"accept"`
			Refuse []string `json:"refuse"`
		} `json:"columns"`
		Cases []struct {
			ID      string                       `json:"id"`
			Initial map[string]map[string]record `json:"initial"`
			Steps   []struct {
				Error string `json:"error"`
				Ops   []struct {
					Table string         `json:"table"`
					Op    string         `json:"op"`
					Value map[string]any `json:"value"`
				} `json:"ops"`
			} `json:"steps"`
			Final struct {
				Records map[string]map[string]record `json:"records"`
			} `json:"final"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(wf.TableVectorsJSON(), &vectors))
	require.NotEmpty(t, vectors.Columns.Accept)
	require.NotEmpty(t, vectors.Columns.Refuse)
	for _, name := range vectors.Columns.Accept {
		require.NoError(t, ValidateWorkflowTable(WorkflowTable{Columns: map[string]string{name: "string"}}), name)
	}
	for _, name := range vectors.Columns.Refuse {
		require.Error(t, ValidateWorkflowTable(WorkflowTable{Columns: map[string]string{name: "string"}}), name)
	}
	accepted, refused := 0, 0
	for _, tc := range vectors.Cases {
		for _, tables := range []map[string]map[string]record{tc.Initial, tc.Final.Records} {
			for alias, rows := range tables {
				for key, r := range rows {
					require.NoError(t, ValidateWorkflowTableRow(vectors.Tables[alias], r.Value), "%s %s/%s", tc.ID, alias, key)
				}
			}
		}
		for i, step := range tc.Steps {
			rows, bad := 0, 0
			for _, op := range step.Ops {
				if op.Op != "put" && op.Op != "merge" {
					continue
				}
				rows++
				if ValidateWorkflowTableRow(vectors.Tables[op.Table], op.Value) != nil {
					bad++
				}
			}
			// The other refused steps have valid rows and break another rule.
			badRow := slices.Contains([]string{"schema_errors", "real_text_values", "typed_columns"}, tc.ID)
			if badRow && step.Error != "" && rows > 0 {
				require.Equal(t, 1, bad, "%s/%d", tc.ID, i)
				refused++
			} else {
				require.Zero(t, bad, "%s/%d", tc.ID, i)
				accepted += rows
			}
		}
	}
	require.Positive(t, accepted)
	require.GreaterOrEqual(t, refused, 14)
}

// readSysMtd is the system metadata of a record as the service returns it,
// with a key this SDK does not know.
func readSysMtd(etag, version string) Dict {
	return Dict{
		"etag": etag, "write_version": version, "guid": workflowTestOID(1), "created_by": "read-creator", "created_at": 111222333,
		"last_author": "read-author", "last_mod": 444555666, "last_content_author_person": "read-person",
	}
}

// requireOnlyPreconditions checks that a write returns none of readSysMtd to
// the service but the etag and write version.
func requireOnlyPreconditions(t *testing.T, body string) {
	t.Helper()
	sent, err := url.QueryUnescape(body)
	require.NoError(t, err)
	for _, read := range []string{"read-creator", "read-author", "read-person", "last_content_author_person", "111222333", "444555666"} {
		require.NotContains(t, sent, read)
	}
}

func TestHiveReadModifyWriteSendsOnlyTheEtag(t *testing.T) {
	var written []string
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			record := Dict{"data": Dict{"v": "1"}, "sys_mtd": readSysMtd("etag-1", "wv-1"), "usr_mtd": Dict{"enabled": true}}
			return workflowResponse(200, record)
		}
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		requireOnlyPreconditions(t, string(raw))
		// The service refuses a batch entry that carries a write version.
		if r.URL.Path == "/v1/hive" && strings.Contains(string(raw), "write_version") {
			return workflowResponse(400, Dict{"error": "invalid workflow record"})
		}
		written = append(written, string(raw))
		return workflowResponse(200, Dict{"guid": workflowTestOID(1), "name": "r", "hive": Dict{"name": WorkflowPolicyHive, "partition": testOID}})
	})
	hc := NewHiveClient(org)
	args := HiveArgs{HiveName: WorkflowPolicyHive, PartitionKey: testOID, Key: "r"}
	enabled := true

	withData := args
	withData.Data, withData.Enabled = Dict{"v": "2"}, &enabled
	_, err := hc.Update(withData)
	require.NoError(t, err)
	onlyMtd := args
	onlyMtd.Enabled = &enabled
	_, err = hc.Update(onlyMtd)
	require.NoError(t, err)
	_, err = hc.UpdateTx(args, func(rec *HiveData) (*HiveData, error) {
		rec.Data["v"] = "2"
		return rec, nil
	})
	require.NoError(t, err)

	rec, err := hc.Get(args)
	require.NoError(t, err)
	id := RecordID{Hive: HiveID{Name: WorkflowPolicyHive, Partition: PartitionID(testOID)}, Name: "r"}
	batch := hc.NewBatchOperations()
	batch.SetRecord(id, ConfigRecordMutation{Data: rec.Data, UsrMtd: &rec.UsrMtd, SysMtd: &rec.SysMtd})
	batch.SetRecordMtd(id, rec.UsrMtd, rec.SysMtd)
	_, err = batch.Execute()
	require.NoError(t, err)
	require.Equal(t, "read-author", rec.SysMtd.LastAuthor, "the caller's record is not changed")

	require.Len(t, written, 4)
	for i, body := range written[:3] {
		form, err := url.ParseQuery(body)
		require.NoError(t, err)
		require.Contains(t, form.Get("etag"), "etag-1", "write %d", i)
		require.False(t, form.Has("sys_mtd"), "write %d", i)
	}
	sent, err := url.QueryUnescape(written[3])
	require.NoError(t, err)
	require.Equal(t, 2, strings.Count(sent, `"etag":"etag-1"`))
}

func usagePage(cursor string, first, n int) wf.Usage {
	u := wf.Usage{RunCount: "7", ProviderCalls: "0", CPUMS: "0", MemoryMibMS: "0", StorageBytes: "0", EgressBytes: "0", AITokens: "0", CostMicros: "0", Cursor: cursor}
	for i := range n {
		u.Sources = append(u.Sources, wf.SourceUsage{SourceOID: workflowTestOID(first + i), RunCount: "1", EventCount: "2"})
	}
	return u
}

func TestWorkflowUsageBySource(t *testing.T) {
	pages := map[string]wf.Usage{"": usagePage("c1", 1, 100), "c1": usagePage("c2", 101, 100), "c2": usagePage("", 201, 1)}
	var sent []wf.RunUsageRequest
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		var in wf.RunUsageRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		sent = append(sent, in)
		return workflowResponse(200, pages[in.Cursor])
	})
	usage, err := org.WorkflowUsageBySource(t.Context(), "2026-12", "score")
	require.NoError(t, err)
	require.Len(t, usage.Sources, 201)
	require.Equal(t, workflowTestOID(201), usage.Sources[200].SourceOID)
	require.Equal(t, "7", usage.RunCount, "the totals are the month's, not summed over pages")
	require.Empty(t, usage.Cursor)
	want := wf.RunUsageRequest{Period: "2026-12", Workflow: "score", By: "source", Limit: 100}
	require.Len(t, sent, 3)
	for i, cursor := range []string{"", "c1", "c2"} {
		want.Cursor = cursor
		require.Equal(t, want, sent[i])
	}
}

// Pages that do not add up to one month give an error, never a partial list.
func TestWorkflowUsageBySourceRefusesPagesThatDisagree(t *testing.T) {
	otherTotal := usagePage("", 3, 1)
	otherTotal.RunCount = "8"
	otherCPU := usagePage("", 3, 1)
	otherCPU.CPUMS = "1"
	for name, last := range map[string]wf.Usage{
		"other totals":    otherTotal,
		"other CPU time":  otherCPU,
		"repeated source": usagePage("", 2, 1),
		"same cursor":     usagePage("c1", 3, 1),
		"cursor, no rows": usagePage("c2", 3, 0),
	} {
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			if bytes.Contains(raw, []byte(`"cursor":"c1"`)) {
				return workflowResponse(200, last)
			}
			if bytes.Contains(raw, []byte("cursor")) {
				return workflowResponse(200, usagePage("", 3, 1))
			}
			return workflowResponse(200, usagePage("c1", 1, 2))
		})
		usage, err := org.WorkflowUsageBySource(t.Context(), "2026-12", "")
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
		require.Nil(t, usage, name)
	}
}

// The numbers that are counted by day must agree between the pages as well.
func TestWorkflowUsageBySourceWithTheNumbersByDay(t *testing.T) {
	byDay := func(cursor string, first int, python string) wf.Usage {
		u := usagePage(cursor, first, 2)
		u.RunsStarted, u.StepsByKind = "3", map[string]string{"python": python, "later_kind": "1"}
		return u
	}
	for python, code := range map[string]string{"4": "", "5": "invalid_response"} {
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			if bytes.Contains(raw, []byte("cursor")) {
				return workflowResponse(200, byDay("", 3, python))
			}
			return workflowResponse(200, byDay("c1", 1, "4"))
		})
		usage, err := org.WorkflowUsageBySource(t.Context(), "2026-12", "")
		require.Equal(t, code, WorkflowErrorCode(err))
		if code == "" {
			require.Len(t, usage.Sources, 4)
			require.Equal(t, map[string]string{"python": "4", "later_kind": "1"}, usage.StepsByKind)
		}
	}
}

func TestWorkflowUsageOfAMonthOrADay(t *testing.T) {
	var sent []string
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		sent = append(sent, string(raw))
		return workflowResponse(200, usagePage("", 1, 0))
	})
	for _, period := range []string{"2026-12", "2026-12-25", "2028-02-29"} {
		_, err := org.WorkflowRunUsage(t.Context(), wf.RunUsageRequest{Period: period})
		require.NoError(t, err)
		require.JSONEq(t, `{"period":"`+period+`"}`, sent[len(sent)-1])
	}
	require.Len(t, sent, 3)
	for _, period := range []string{"2026-13", "2026-12-32", "2026-02-29", "2026-12-5", "2026", "20261225", "2026-12-25T00"} {
		_, err := org.WorkflowRunUsage(t.Context(), wf.RunUsageRequest{Period: period})
		require.ErrorIs(t, err, ErrWorkflowRequest, period)
	}
	_, err := org.WorkflowUsageBySource(t.Context(), "2026-12-25", "")
	require.ErrorIs(t, err, ErrWorkflowRequest)
	_, err = org.WorkflowGetRunBudget(t.Context(), wf.GetRunBudgetRequest{Period: "2026-12-25"})
	require.ErrorIs(t, err, ErrWorkflowRequest)
	require.Len(t, sent, 3)
}

func TestWorkflowUsageRequestAndPage(t *testing.T) {
	sent := 0
	var answer wf.Usage
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		sent++
		return workflowResponse(200, answer)
	})
	for _, in := range []wf.RunUsageRequest{{Period: "2026-12", Cursor: "c1"}, {Period: "2026-12", Limit: 5}, {Period: "2026-12", By: "source", Limit: 101}} {
		_, err := org.WorkflowRunUsage(t.Context(), in)
		require.ErrorIs(t, err, ErrWorkflowRequest)
	}
	require.Zero(t, sent)

	unordered := usagePage("", 1, 2)
	slices.Reverse(unordered.Sources)
	bySource := wf.RunUsageRequest{Period: "2026-12", By: "source", Limit: 2}
	for _, c := range []struct {
		in   wf.RunUsageRequest
		page wf.Usage
		ok   bool
	}{
		{wf.RunUsageRequest{Period: "2026-12"}, usagePage("", 1, 0), true},
		{wf.RunUsageRequest{Period: "2026-12"}, usagePage("", 1, 1), false},
		{bySource, usagePage("c1", 1, 2), true},
		{bySource, usagePage("", 1, 0), true},
		{bySource, usagePage("", 1, 3), false},
		{bySource, unordered, false},
		{bySource, usagePage("c1", 1, 0), false},
		{wf.RunUsageRequest{Period: "2026-12", By: "source"}, usagePage("c1", 1, 100), true},
		{wf.RunUsageRequest{Period: "2026-12", By: "source"}, usagePage("", 1, 101), false},
	} {
		answer = c.page
		_, err := org.WorkflowRunUsage(t.Context(), c.in)
		require.Equal(t, c.ok, err == nil, "%+v %+v: %v", c.in, c.page, err)
	}
}

// Run keys and record keys follow the contract's one rule: any text without
// control characters, up to 256 bytes.
func TestWorkflowKeys(t *testing.T) {
	var sent []string
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if key := r.Header.Get("X-Workflow-Key"); key != "" {
			sent = append(sent, key)
			return workflowResponse(202, wf.Receipt{RunID: oldArtifact, State: "accepted", Revision: "1", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, Key: key})
		}
		var in struct{ Key string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		sent = append(sent, in.Key)
		if strings.HasSuffix(r.URL.Path, "/search") {
			return workflowResponse(200, Dict{"table": "scores", "items": []any{}})
		}
		return workflowResponse(202, wf.Receipt{RunID: oldArtifact, State: "accepted", Revision: "1", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, Key: in.Key})
	})
	uses := map[string]func(key string) error{
		"search": func(key string) error {
			_, err := org.WorkflowSearchRecords(t.Context(), wf.SearchRecordsRequest{Table: "scores", Key: key})
			return err
		},
		"start": func(key string) error {
			_, err := org.WorkflowStartRun(t.Context(), wf.StartRunRequest{Workflow: "triage", Inputs: wf.Object{}, Key: key, IdempotencyKey: "k1"})
			return err
		},
		"webhook": func(key string) error {
			_, err := WorkflowSendWebhook(t.Context(), WorkflowWebhookRequest{OID: testOID, Workflow: "triage", ID: "d1", Secret: bytes.Repeat([]byte("s"), 32), Body: []byte("{}"),
				Keyed: WorkflowWebhookKeyed{Key: key}, HTTPClient: org.client.httpClient, BaseURL: org.client.baseURL})
			return err
		},
	}
	for name, use := range uses {
		for _, key := range []string{"a\u0085\u202eb", "invoice\u202egnp.exe", "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645", strings.Repeat("k", 256)} {
			sent = nil
			require.NoError(t, use(key), "%s %q", name, key)
			require.Equal(t, []string{key}, sent, name)
		}
		sent = nil
		for _, key := range []string{strings.Repeat("k", 257), "a\nb", "a\x7fb"} {
			require.ErrorIs(t, use(key), ErrWorkflowRequest, "%s %q", name, key)
		}
		require.Empty(t, sent, name)
	}
}

// A record that expired between the service's answer and its reading is
// absent; the rest of the page is still good.
func TestWorkflowSearchRecordsDropsExpiredRows(t *testing.T) {
	row := func(key string, expires time.Time) Dict {
		return Dict{"key": key, "etag": oldArtifact, "value": Dict{"n": 1}, "expires_at_ms": expires.UnixMilli()}
	}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		return workflowResponse(200, Dict{"table": "scores", "cursor": "next", "items": []Dict{row("gone", time.Now().Add(-time.Minute)), row("live", time.Now().Add(time.Hour))}})
	})
	page, err := org.WorkflowSearchRecords(t.Context(), wf.SearchRecordsRequest{Table: "scores"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, "live", page.Items[0].Key)
	require.Equal(t, "next", page.Cursor)
}
