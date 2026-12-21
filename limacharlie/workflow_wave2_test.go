package limacharlie

import (
	"bytes"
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
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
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
		return workflowResponse(202, wf.Receipt{RunID: oldArtifact, State: "accepted", Revision: "1", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, Outcome: "queued", Key: "host-1"})
	})
	receipt, e := org.WorkflowStartRun(t.Context(), wf.StartRunRequest{Workflow: "triage", Inputs: wf.Object{}, Key: "host-1", DelaySeconds: 60, Flush: true, IdempotencyKey: "k1"})
	require.NoError(t, e)
	require.Equal(t, "queued", receipt.Outcome)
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
		_, e := org.WorkflowSignalRun(t.Context(), wf.SignalRunRequest{RunID: oldArtifact, JobID: newArtifact, At: wf.Occurrence{StepID: "wait", Path: []wf.PathItem{}, Attempt: 1}, ExpectedRevision: "1",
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
				items[i] = wf.GraphNode{StepID: fmt.Sprintf("s%d", i), Scope: []string{}, Use: "lc/http", States: map[string]uint64{"succeeded": 1}, Attempts: 1, JobIds: []string{}}
			}
			return workflowResponse(200, wf.RunGraph{RunID: oldArtifact, Items: items})
		})
		page, e := org.WorkflowGetRunGraph(t.Context(), wf.GetRunGraphRequest{RunID: oldArtifact})
		if n == 512 {
			require.NoError(t, e)
			require.Len(t, page.Items, n)
		} else {
			require.Equal(t, "invalid_response", WorkflowErrorCode(e))
		}
	}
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
			receipt, policy, e := s.org().WorkflowRollback(t.Context(), "triage", to)
			require.NoError(t, e)
			require.Equal(t, "etag-2", receipt.ETag)
			require.Equal(t, 1, s.writes)
			require.Equal(t, "etag-1", s.written.Get("etag"))
			require.Equal(t, "wv-1", s.written.Get("expected_version"))
			var mtd map[string]any
			require.NoError(t, json.Unmarshal([]byte(s.written.Get("usr_mtd")), &mtd))
			require.Equal(t, true, mtd["enabled"])
			require.Equal(t, []any{"prod"}, mtd["tags"])
			var data map[string]any
			require.NoError(t, json.Unmarshal([]byte(s.written.Get("data")), &data))
			require.Equal(t, want.PackageSHA256, data["package_sha256"])
			require.Equal(t, float64(7), data["max_active"])
			require.Equal(t, float64(5), data["keep_releases"])
			require.NotContains(t, data, "paused")
			require.Equal(t, want.PackageSHA256, policy["package_sha256"])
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
			_, _, e := s.org().WorkflowRollback(t.Context(), "triage", tc.to)
			var we *WorkflowError
			require.ErrorAs(t, e, &we)
			require.Equal(t, tc.reason, we.Reason)
			require.Zero(t, s.writes)
		})
	}
	s := &rollbackServer{t: t, current: current, history: history, pageSize: 2}
	for _, to := range []WorkflowRollbackTarget{{}, {Back: -1}, {Back: 1, ReleaseSHA256: oldArtifact}, {ReleaseSHA256: "nothex"}} {
		_, _, e := s.org().WorkflowRollback(t.Context(), "triage", to)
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
		"retry":            {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "unknown")}, Cursor: "c1"}, true},
		"repeats_empty":    {WorkflowFleetPage{Items: []WorkflowFleetActivation{}, Cursor: "c1"}, false},
		"repeats_known":    {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "ready")}, Cursor: "c1"}, false},
		"cursor_charset":   {WorkflowFleetPage{Items: []WorkflowFleetActivation{}, Cursor: "c.2"}, false},
		"cursor_too_long":  {WorkflowFleetPage{Items: []WorkflowFleetActivation{}, Cursor: strings.Repeat("c", 4097)}, false},
		"not_requested":    {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(4), "a", "ready")}}, false},
		"other_workflow":   {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "b", "ready")}}, false},
		"unsorted":         {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(3), "a", "ready"), testFleetItem(workflowTestOID(2), "a", "ready")}}, false},
		"duplicate":        {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "ready"), testFleetItem(workflowTestOID(2), "a", "ready")}}, false},
		"unknown_state":    {WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "running")}}, false},
		"unknown_with_pkg": {WorkflowFleetPage{Items: []WorkflowFleetActivation{{OID: workflowTestOID(2), Workflow: "a", State: "unknown", PackageSHA256: oldArtifact}}}, false},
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

// A page that repeats its cursor is asked for again. When the region answers
// the walk goes on; when it never does, the caller gets the unknown org and a
// retryable error.
func TestWorkflowFleetActivationsPagesRetry(t *testing.T) {
	defer func(w []time.Duration) { workflowFleetRetryWaits = w }(workflowFleetRetryWaits)
	workflowFleetRetryWaits = []time.Duration{0, 0}
	first := WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(1), "a", "ready")}, Cursor: "p1"}
	repeat := WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(1), "", "unknown")}, Cursor: "p1"}
	last := WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(1), "b", "ready")}}
	for name, tc := range map[string]struct {
		replies []WorkflowFleetPage
		visited []WorkflowFleetPage
		fails   bool
	}{
		"recovers":     {[]WorkflowFleetPage{first, repeat, repeat, last}, []WorkflowFleetPage{first, last}, false},
		"stays_down":   {[]WorkflowFleetPage{first, repeat, repeat, repeat}, []WorkflowFleetPage{first, repeat}, true},
		"never_needed": {[]WorkflowFleetPage{first, last}, []WorkflowFleetPage{first, last}, false},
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
			// Tries of one page do not use up the page budget.
			e := org.WorkflowFleetActivationsPages(t.Context(), WorkflowFleetRequest{}, 2, func(p *WorkflowFleetPage) error {
				visited = append(visited, *p)
				return nil
			})
			require.Equal(t, tc.visited, visited)
			require.Len(t, cursors, len(tc.replies))
			for _, c := range cursors[1:] {
				require.Equal(t, "p1", c)
			}
			if !tc.fails {
				require.NoError(t, e)
				return
			}
			var we *WorkflowError
			require.ErrorAs(t, e, &we)
			require.Equal(t, "SITE_UNAVAILABLE", we.Reason)
			require.True(t, we.Retryable)
		})
	}
	// A cancelled context ends the wait.
	workflowFleetRetryWaits = []time.Duration{time.Hour}
	ctx, cancel := context.WithCancel(t.Context())
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		defer cancel()
		return workflowResponse(200, repeat)
	})
	e := org.WorkflowFleetActivationsPages(ctx, WorkflowFleetRequest{Cursor: "p1"}, 2, func(*WorkflowFleetPage) error { return nil })
	require.Error(t, e)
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
		Tables map[string]WorkflowTable `json:"tables"`
		Cases  []struct {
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
			if tc.ID == "schema_errors" && rows > 0 {
				require.Equal(t, 1, bad, "%s/%d", tc.ID, i)
				refused++
			} else {
				require.Zero(t, bad, "%s/%d", tc.ID, i)
				accepted += rows
			}
		}
	}
	require.Positive(t, accepted)
	require.GreaterOrEqual(t, refused, 3)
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
	// The first page is a full one, far past 16 KiB.
	pages := map[string]wf.Usage{"": usagePage("c1", 1, 5000), "c1": usagePage("c2", 5001, 5000), "c2": usagePage("", 10001, 1)}
	var sent []wf.RunUsageRequest
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		var in wf.RunUsageRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&in))
		sent = append(sent, in)
		return workflowResponse(200, pages[in.Cursor])
	})
	usage, err := org.WorkflowUsageBySource(t.Context(), "2026-12", "score")
	require.NoError(t, err)
	require.Len(t, usage.Sources, 10001)
	require.Equal(t, workflowTestOID(10001), usage.Sources[10000].SourceOID)
	require.Equal(t, "7", usage.RunCount, "the totals are the month's, not summed over pages")
	require.Empty(t, usage.Cursor)
	want := wf.RunUsageRequest{Period: "2026-12", Workflow: "score", By: "source"}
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
	for name, last := range map[string]wf.Usage{
		"other totals":    otherTotal,
		"repeated source": usagePage("", 2, 1),
		"same cursor":     usagePage("c1", 3, 1),
		"cursor, no rows": usagePage("c2", 3, 0),
	} {
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			if bytes.Contains(raw, []byte("cursor")) {
				return workflowResponse(200, last)
			}
			return workflowResponse(200, usagePage("c1", 1, 2))
		})
		usage, err := org.WorkflowUsageBySource(t.Context(), "2026-12", "")
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
		require.Nil(t, usage, name)
	}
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
	} {
		answer = c.page
		_, err := org.WorkflowRunUsage(t.Context(), c.in)
		require.Equal(t, c.ok, err == nil, "%+v %+v: %v", c.in, c.page, err)
	}
}
