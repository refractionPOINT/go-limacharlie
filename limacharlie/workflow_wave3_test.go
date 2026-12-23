package limacharlie

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func testReceipt(kept bool) wf.Receipt {
	return wf.Receipt{RunID: oldArtifact, State: "accepted", Revision: "1", ReleaseSHA256: oldArtifact, ArtifactSHA256: newArtifact, Kept: kept}
}

func TestWorkflowAnswer(t *testing.T) {
	calls := 0
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v1/workflows/"+testOID+"/answers", r.URL.Path)
		require.NotEmpty(t, r.Header.Get("Authorization"))
		body, _ := io.ReadAll(r.Body)
		require.JSONEq(t, `{"workflow":"ticket-watch","kind":"ticket","reference":"SEC-42","name":"ticket_update","value":{"status":"done"},"idempotency_key":"a1"}`, string(body))
		return workflowResponse(200, testReceipt(true))
	})
	in := wf.AnswerRequest{Workflow: "ticket-watch", Kind: "ticket", Reference: "SEC-42", Name: "ticket_update", Value: json.RawMessage(`{"status":"done"}`), IdempotencyKey: "a1"}
	receipt, err := org.WorkflowAnswer(t.Context(), in)
	require.NoError(t, err)
	require.True(t, receipt.Kept)
	require.Equal(t, oldArtifact, receipt.RunID)
	require.Equal(t, 1, calls)

	for name, change := range map[string]func(*wf.AnswerRequest){
		"no reference":       func(r *wf.AnswerRequest) { r.Reference = "" },
		"long reference":     func(r *wf.AnswerRequest) { r.Reference = strings.Repeat("r", 257) },
		"control byte":       func(r *wf.AnswerRequest) { r.Reference = "a\nb" },
		"no kind":            func(r *wf.AnswerRequest) { r.Kind = "" },
		"no name":            func(r *wf.AnswerRequest) { r.Name = "" },
		"no idempotency key": func(r *wf.AnswerRequest) { r.IdempotencyKey = "" },
		"value not JSON":     func(r *wf.AnswerRequest) { r.Value = json.RawMessage(`{`) },
	} {
		bad := in
		change(&bad)
		_, err := org.WorkflowAnswer(t.Context(), bad)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}
	require.Equal(t, 1, calls, "a request with an error is not sent")
}

func TestWorkflowSendAnswer(t *testing.T) {
	secret := []byte(strings.Repeat("s", 32))
	calls := 0
	h := &http.Client{Transport: workflowRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		body, _ := io.ReadAll(r.Body)
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v1/workflows/"+testOID+"/answers/webhook", r.URL.Path)
		require.Empty(t, r.Header.Values("Authorization"))
		for name, want := range map[string]string{
			"X-Workflow-Timestamp": "42", "X-Workflow-Id": "d1", "X-Workflow-Slug": "ticket-watch", "X-Workflow-Kind": "ticket",
			"X-Workflow-Reference": "SEC-42", "X-Workflow-Signal": "ticket_update",
			"X-Workflow-Signature": testHMAC(secret, "a1.42."+testOID+".12:ticket-watch.2:d1.6:ticket.6:SEC-42.13:ticket_update."+string(body)),
		} {
			require.Equal(t, want, r.Header.Get(name), name)
		}
		return workflowResponse(200, testReceipt(false))
	})}
	in := WorkflowSignedAnswer{BaseURL: "https://workflow.invalid", OID: testOID, Workflow: "ticket-watch", ID: "d1", Kind: "ticket", Reference: "SEC-42",
		Name: "ticket_update", Secret: secret, Body: []byte(`{"status": "done"}`), Timestamp: time.Unix(42, 0), HTTPClient: h}
	for _, body := range []string{`{"status": "done"}`, `"done"`, `[1, 2]`, `true`, `null`} {
		in.Body = []byte(body)
		receipt, err := WorkflowSendAnswer(t.Context(), in)
		require.NoError(t, err, body)
		require.False(t, receipt.Kept)
	}
	require.Equal(t, 5, calls)
	require.NotContains(t, fmt.Sprintf("%v %+v %#v", in, in, in), "ssss")

	for name, change := range map[string]func(*WorkflowSignedAnswer){
		"short secret":     func(a *WorkflowSignedAnswer) { a.Secret = secret[:31] },
		"padded reference": func(a *WorkflowSignedAnswer) { a.Reference = "SEC-42 " },
		"no reference":     func(a *WorkflowSignedAnswer) { a.Reference = "" },
		"header injection": func(a *WorkflowSignedAnswer) { a.Reference = "a\r\nX: y" },
		"bad id":           func(a *WorkflowSignedAnswer) { a.ID = "a.b" },
		"no signal":        func(a *WorkflowSignedAnswer) { a.Name = "" },
		"not JSON":         func(a *WorkflowSignedAnswer) { a.Body = []byte(`{`) },
		"no body":          func(a *WorkflowSignedAnswer) { a.Body = nil },
		"too large":        func(a *WorkflowSignedAnswer) { a.Body = []byte(`"` + strings.Repeat("x", WorkflowMaxValueBytes) + `"`) },
		"plain http":       func(a *WorkflowSignedAnswer) { a.BaseURL = "http://workflow.invalid" },
	} {
		bad := in
		change(&bad)
		_, err := WorkflowSendAnswer(t.Context(), bad)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}
	require.Equal(t, 5, calls, "a request with an error is not sent")
}

// A signal names the job, its occurrence and its revision, or none of them.
func TestWorkflowSignalNextWait(t *testing.T) {
	var body []byte
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		body, _ = io.ReadAll(r.Body)
		return workflowResponse(202, testReceipt(true))
	})
	in := wf.SignalRunRequest{RunID: oldArtifact, Name: "go", Value: json.RawMessage(`1`), IdempotencyKey: "k"}
	receipt, err := org.WorkflowSignalRun(t.Context(), in)
	require.NoError(t, err)
	require.True(t, receipt.Kept)
	for _, field := range []string{"job_id", `"at"`, "expected_revision"} {
		require.NotContains(t, string(body), field)
	}
	body = nil
	at := &wf.Occurrence{StepID: "wait", Path: []wf.PathItem{}}
	for name, bad := range map[string]wf.SignalRunRequest{
		"only the job":      {JobID: newArtifact},
		"only the step":     {At: at},
		"only the revision": {ExpectedRevision: "1"},
		"no revision":       {JobID: newArtifact, At: at},
	} {
		bad.RunID, bad.Name, bad.Value, bad.IdempotencyKey = in.RunID, in.Name, in.Value, in.IdempotencyKey
		_, err := org.WorkflowSignalRun(t.Context(), bad)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}
	require.Nil(t, body, "a request with an error is not sent")
}

func TestWorkflowFleetLift(t *testing.T) {
	item := testFleetItem(workflowTestOID(1), "a", "blocked")
	item.BlockingChild, item.Lift = "child", "approve"
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		return workflowResponse(200, WorkflowFleetPage{Items: []WorkflowFleetActivation{item}})
	})
	page, err := org.WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
	require.NoError(t, err)
	require.Equal(t, []WorkflowFleetActivation{item}, page.Items)
}

// What a reviewer and an approver read about where an action goes. No calls at
// all is not the same as calls that were not recorded.
func TestWorkflowTargets(t *testing.T) {
	empty := ""
	target := wf.ReviewTarget{Workflow: "demo", ReleaseSHA256: newArtifact, PackageSHA256: oldArtifact, ProofSHA256: oldArtifact, Revision: "1", Author: "apikey:writer", Review: "awaiting_review"}
	step := wf.HttpEndpoint{Connection: "tracker", Host: "example.com", TokenHost: "id.example.com", Method: "GET", Path: "/v2/{id}", Headers: map[string]string{"X-Trace": "1"}, Query: []wf.HttpQuery{{Name: "empty", Value: &empty}, {Name: "filled"}}}
	code := wf.HttpEndpoint{Connection: "tracker", Host: "example.com", Method: "GET", Path: "/v2/{id}", Activity: "look", CodeChooses: []string{"headers", "query"}}
	for _, calls := range [][]wf.HttpEndpoint{nil, {}, {step, code}} {
		target.HttpCalls = calls
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, target) })
		got, err := org.WorkflowGetReviewTarget(t.Context(), wf.GetReviewTargetRequest{ReleaseSHA256: newArtifact})
		require.NoError(t, err)
		require.Equal(t, calls, got.HttpCalls)
	}

	sensor := &wf.TargetSensor{Sid: "11111111-2222-4333-8444-555555555555", Hostname: "ws1"}
	run := wf.Run{
		RunID: oldArtifact, Workflow: "demo", State: "awaiting_approval", Revision: "1", ArtifactSHA256: oldArtifact, ReleaseSHA256: newArtifact, BindingsSHA256: oldArtifact, CreatedMS: 1, DeadlineMS: 2, Trigger: "manual", MoreApprovals: true,
		PendingApprovals: []wf.PendingApproval{{ApprovalID: oldArtifact, RunID: newArtifact, Operation: "sensor.isolate@1", TargetSensor: sensor, ExpiresAtMS: 1<<53 - 1}},
	}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, run) })
	got, err := org.WorkflowGetRun(t.Context(), wf.GetRunRequest{RunID: oldArtifact})
	require.NoError(t, err)
	require.Equal(t, &run, got)
}

func TestWorkflowIdempotencyHeader(t *testing.T) {
	bearer := WorkflowConnection{Host: "example.test", Secret: "hive://secret/key", Kind: "bearer"}
	apiKey := WorkflowConnection{Host: "example.test", Secret: "hive://secret/key", Kind: "api_key", Header: "X-Api-Key"}
	for _, tc := range []struct {
		connection WorkflowConnection
		header     string
		ok         bool
	}{
		{bearer, "", true}, {bearer, "Idempotency-Key", true}, {bearer, "authorization", false}, {bearer, "Content-Length", false},
		{bearer, "a b", false}, {apiKey, "Idempotency-Key", true}, {apiKey, "x-api-key", false},
	} {
		err := ValidateWorkflowSharedConnection(WorkflowSharedConnection{WorkflowConnection: tc.connection, IdempotencyHeader: tc.header})
		require.Equal(t, tc.ok, err == nil, "%s %q: %v", tc.connection.Kind, tc.header, err)
	}
}

func TestCloudAdapterLease(t *testing.T) {
	want := wf.AdapterLease{Name: "a b/c", IsEnabled: true, Holder: "h1", IsHeld: true, HeldSince: 7}
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/v1/hive/cloud_sensor/"+testOID+"/a%20b%2Fc/lease", r.URL.EscapedPath())
		require.Empty(t, r.URL.RawQuery)
		return workflowResponse(200, want)
	})
	lease, err := org.GetCloudAdapterLease(t.Context(), "a b/c")
	require.NoError(t, err)
	require.Equal(t, want, *lease)

	for _, body := range []string{``, `{}`, `{"name":"other"}`} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, body) })
		_, err := org.GetCloudAdapterLease(t.Context(), "okta")
		require.Error(t, err, "%q", body)
	}
}

// A restart is sent once, and an error says whether it may have been taken.
func TestRestartCloudAdapter(t *testing.T) {
	const reply = `{"name":"okta","holder_before":"h1","requested_at":9}`
	for name, tc := range map[string]struct {
		status  int
		body    string
		fail    error
		unknown bool
	}{
		"asked":           {status: 200, body: reply},
		"refused":         {status: 400, body: `{"error":"the adapter is disabled"}`},
		"no permission":   {status: 403, body: `{"error":"denied"}`},
		"not found":       {status: 404, body: `{"error":"no record"}`},
		"no key":          {status: 401, body: `{"error":"unauthorized"}`},
		"not passed on":   {status: 503, body: `{"error":"the restart was not sent; retry","data":{},"retry":true}`},
		"503 of a proxy":  {status: 503, body: `<html>`, unknown: true},
		"503 without it":  {status: 503, body: `{"error":"unavailable"}`, unknown: true},
		"request timeout": {status: 408, body: `{}`, unknown: true},
		"internal":        {status: 500, body: `{}`, unknown: true},
		"bad gateway":     {status: 502, body: `<html>`, unknown: true},
		"gateway timeout": {status: 504, body: `{}`, unknown: true},
		"cut short":       {status: 200, body: `{"name":"ok`, unknown: true},
		"empty":           {status: 200, body: ``, unknown: true},
		"another adapter": {status: 200, body: `{"name":"other"}`, unknown: true},
		"connection lost": {fail: errors.New("connection reset"), unknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, r.Method)
				require.Equal(t, "/v1/hive/cloud_sensor/"+testOID+"/okta/restart", r.URL.Path)
				require.Empty(t, r.URL.RawQuery)
				if r.Body != nil {
					body, _ := io.ReadAll(r.Body)
					require.Empty(t, body, "the gateway refuses parameters")
				}
				if tc.fail != nil {
					return nil, tc.fail
				}
				return workflowResponse(tc.status, tc.body)
			})
			got, err := org.RestartCloudAdapter(t.Context(), "okta")
			require.Equal(t, 1, calls)
			require.Equal(t, tc.unknown, errors.Is(err, ErrRestartOutcomeUnknown), "%v", err)
			if tc.status == 200 && !tc.unknown {
				require.NoError(t, err)
				require.Equal(t, wf.AdapterRestartReply{Name: "okta", HolderBefore: "h1", RequestedAt: 9}, *got)
				return
			}
			require.Error(t, err)
			require.Nil(t, got)
		})
	}
}

// A rate limit comes before anything is done, so the restart is sent once more.
func TestRestartCloudAdapterRateLimit(t *testing.T) {
	for _, second := range []int{200, 500} {
		calls := 0
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return workflowResponse(429, `{"error":"rate limit"}`)
			}
			return workflowResponse(second, `{"name":"okta","holder_before":"h1","requested_at":9}`)
		})
		org.client.rateLimitRetryDelay = time.Millisecond
		_, err := org.RestartCloudAdapter(t.Context(), "okta")
		require.Equal(t, 2, calls)
		require.Equal(t, second == 200, err == nil)
		require.Equal(t, second != 200, errors.Is(err, ErrRestartOutcomeUnknown))
	}
}

// An expired token is replaced, because a 401 comes before anything is done.
// Without a token nothing is sent, and that is not an unknown outcome.
func TestRestartCloudAdapterToken(t *testing.T) {
	for name, tc := range map[string]struct {
		jwt        string
		issue      int
		tokens     []string
		restarted  bool
		wantIssued int
	}{
		"expired":           {jwt: "old", issue: 200, tokens: []string{"Bearer old", "Bearer new"}, restarted: true, wantIssued: 1},
		"none yet":          {issue: 200, tokens: []string{"Bearer new"}, restarted: true, wantIssued: 1},
		"none to be had":    {issue: 403, wantIssued: 1},
		"expired, no other": {jwt: "old", issue: 403, tokens: []string{"Bearer old"}, wantIssued: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var tokens []string
			issued := 0
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "jwt.invalid" {
					issued++
					return workflowResponse(tc.issue, `{"jwt":"new"}`)
				}
				tokens = append(tokens, r.Header.Get("Authorization"))
				if r.Header.Get("Authorization") == "Bearer old" {
					return workflowResponse(401, `{"error":"expired"}`)
				}
				return workflowResponse(200, `{"name":"okta","holder_before":"","requested_at":9}`)
			})
			org.client.options.JWT, org.client.options.APIKey, org.client.jwtURL = tc.jwt, "key", "https://jwt.invalid"
			_, err := org.RestartCloudAdapter(t.Context(), "okta")
			require.Equal(t, tc.restarted, err == nil, "%v", err)
			require.NotErrorIs(t, err, ErrRestartOutcomeUnknown)
			require.Equal(t, tc.tokens, tokens)
			require.Equal(t, tc.wantIssued, issued)
		})
	}
}

func TestFeedbackWorkflowText(t *testing.T) {
	ms, org := newFeedbackTestOrg(t)
	defer ms.Close()
	seedFeedbackConfig(ms, []interface{}{map[string]interface{}{"name": "web-default", "channel_type": "web", "later": "kept"}})
	stored := func(i int) map[string]interface{} {
		return ms.HiveStore[feedbackConfigHiveName+"/"+ms.OID][feedbackExtensionName].Data["channels"].([]interface{})[i].(map[string]interface{})
	}
	want := FeedbackChannel{Name: "ops-slack", ChannelType: "slack", OutputName: "slack-soc", AllowWorkflowText: true}
	_, err := org.Feedback().CreateChannel(want)
	require.NoError(t, err)
	channels, err := org.Feedback().ListChannels()
	require.NoError(t, err)
	require.Equal(t, []FeedbackChannel{{Name: "web-default", ChannelType: "web"}, want}, channels)

	on, off, output := true, false, "slack-2"
	_, err = org.Feedback().UpdateChannel("web-default", FeedbackChannelUpdate{AllowWorkflowText: &on})
	require.NoError(t, err)
	require.Equal(t, map[string]interface{}{"name": "web-default", "channel_type": "web", "later": "kept", "allow_workflow_text": true}, stored(0))
	_, err = org.Feedback().UpdateChannel("ops-slack", FeedbackChannelUpdate{OutputName: &output, AllowWorkflowText: &off})
	require.NoError(t, err)
	require.Equal(t, map[string]interface{}{"name": "ops-slack", "channel_type": "slack", "output_name": "slack-2", "allow_workflow_text": false}, stored(1))

	none := ""
	_, err = org.Feedback().UpdateChannel("ops-slack", FeedbackChannelUpdate{OutputName: &none})
	require.ErrorContains(t, err, "needs an output")
	require.Equal(t, "slack-2", stored(1)["output_name"])
	_, err = org.Feedback().UpdateChannel("web-default", FeedbackChannelUpdate{OutputName: &output})
	require.NoError(t, err)
	_, err = org.Feedback().UpdateChannel("web-default", FeedbackChannelUpdate{OutputName: &none})
	require.NoError(t, err)
	require.NotContains(t, stored(0), "output_name")

	_, err = org.Feedback().UpdateChannel("ops-slack", FeedbackChannelUpdate{})
	require.ErrorContains(t, err, "nothing to change")
	_, err = org.Feedback().UpdateChannel("nope", FeedbackChannelUpdate{AllowWorkflowText: &on})
	require.ErrorContains(t, err, "not found")
}
