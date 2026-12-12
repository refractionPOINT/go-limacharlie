package limacharlie

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

// workflowCall is one request the fake Workflows API received.
type workflowCall struct {
	Method, Path, ContentType string
	Body                      map[string]json.RawMessage
	RawBody                   string
}

// fakeWorkflowsAPI serves /v1/workflows/ with reply(path) and records calls.
type fakeWorkflowsAPI struct {
	mu    sync.Mutex
	calls []workflowCall
}

func (f *fakeWorkflowsAPI) recorded() []workflowCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workflowCall(nil), f.calls...)
}

func setupWorkflowsAPI(t *testing.T, reply func(c workflowCall) (int, string)) (*fakeWorkflowsAPI, *Organization) {
	t.Helper()
	ms, org := setupMock(t)
	f := &fakeWorkflowsAPI{}
	ms.CustomHandlers["/v1/workflows/"] = func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		c := workflowCall{Method: r.Method, Path: r.URL.EscapedPath(), ContentType: r.Header.Get("Content-Type"), RawBody: string(raw)}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &c.Body); err != nil {
				t.Errorf("decode workflow request: %v", err)
			}
		}
		f.mu.Lock()
		f.calls = append(f.calls, c)
		f.mu.Unlock()
		status, body := reply(c)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	return f, org
}

// A source with the details a digest depends on: no final newline would be
// as significant as this one, and the escapes, tabs and non-ASCII text must
// reach the service unchanged.
const tinyWorkflow = "{\"schema\": 1, \"inputs\": {\"sid\": \"string\"},\n\t\"steps\": [{\"id\": \"a\", \"use\": \"transform\", \"with\": {\"note\": \"<&> caf\u00e9 \\u00e9\"}}]}\n"

func TestWorkflowRuntimeRoutes(t *testing.T) {
	r := require.New(t)
	digest := WorkflowSourceSHA256([]byte(tinyWorkflow))
	replies := map[string]string{
		"GET catalog":            `{"schema":1,"inputs":["string","number","boolean","object"],"actions":[{"use":"http.post","kind":"write","description":"POST","fields":["url","with"]}],"limits":{"steps":64,"source_bytes":131072,"inputs_bytes":65536},"example":"{\"schema\":1}"}`,
		"POST validate":          `{"sha256":"` + digest + `","steps":1}`,
		"POST simulate":          `{"state":"blocked","sha256":"` + digest + `","steps":[{"step":"a","use":"transform","state":"completed","output":{"note":"x"}},{"step":"b","use":"http.post","state":"blocked","reason":"no mock"}],"issues":[]}`,
		"POST import/tines":      `{"compatible":true,"source":` + mustJSON(t, tinyWorkflow) + `,"sha256":"` + digest + `","issues":[]}`,
		"POST runs":              `{"run_id":"r-1","state":"ready","sha256":"` + digest + `"}`,
		"POST runs/search":       `{"runs":[{"run_id":"r-1","state":"approval","workflow":"inventory","created":"2026-12-01T10:00:00Z"}],"cursor":"2026-12-01T10:00:00Z/r-1"}`,
		"GET runs/r-1":           `{"run_id":"r-1","workflow":"inventory","sha256":"` + digest + `","state":"approval","step":"review","seq":3,"reason":"","created":"2026-12-01T10:00:00Z","due":"2026-12-01T11:00:00Z","approval_id":"ap-1","next_action":"sensor.isolate","sid":"s-1","events":[{"seq":1,"state":"ready","actor":"apikey:k","reason":"accepted","at":"2026-12-01T10:00:00Z"}],"future":"ignored"}`,
		"POST runs/r-1/decision": `{"run_id":"r-1","state":"ready","sha256":"` + digest + `"}`,
		"POST runs/r-1/cancel":   `{"run_id":"r-1","state":"cancelled","sha256":"` + digest + `"}`,
	}
	prefix := "/v1/workflows/" + testOID + "/"
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		body, ok := replies[c.Method+" "+strings.TrimPrefix(c.Path, prefix)]
		if !ok {
			return 404, `{"error":"not_found"}`
		}
		return 200, body
	})
	ctx := context.Background()

	cat, err := org.WorkflowCatalog(ctx)
	r.NoError(err)
	r.Equal(64, cat.Limits.Steps)
	r.Equal("write", cat.Actions[0].Kind)
	r.Equal(`{"schema":1}`, cat.Example)

	v, err := org.WorkflowValidate(ctx, tinyWorkflow)
	r.NoError(err)
	r.Equal(1, v.Steps)

	sim, err := org.WorkflowSimulate(ctx, WorkflowSimulateRequest{Source: tinyWorkflow, Mocks: map[string]any{"b": map[string]any{"decision": "approve"}}})
	r.NoError(err)
	r.Equal("blocked", sim.State)
	r.JSONEq(`{"note":"x"}`, string(sim.Steps[0].Output))
	r.Nil(sim.WithoutOutputs().Steps[0].Output)
	r.NotNil(sim.Steps[0].Output, "WithoutOutputs leaves the original alone")

	imp, err := org.WorkflowImportStory(ctx, []byte(`{"name":"story"}`))
	r.NoError(err)
	r.True(imp.Compatible)
	r.Equal(tinyWorkflow, imp.Source)

	rec, err := org.WorkflowStartRun(ctx, WorkflowStartRunRequest{Workflow: "inventory", Inputs: map[string]any{"sid": "s-1", "register": true}, IdempotencyKey: "enrollment-42"})
	r.NoError(err)
	r.Equal(WorkflowRunReceipt{RunID: "r-1", State: "ready", SHA256: digest}, *rec)

	list, err := org.WorkflowListRuns(ctx, WorkflowListRunsOptions{State: "approval"})
	r.NoError(err)
	r.Len(list.Runs, 1)
	r.Equal("2026-12-01T10:00:00Z/r-1", list.Cursor)

	run, err := org.WorkflowGetRun(ctx, "r-1")
	r.NoError(err)
	r.Equal("ap-1", run.ApprovalID)
	r.Equal("sensor.isolate", run.NextAction)
	r.NotNil(run.Due)
	r.Len(run.Events, 1)

	_, err = org.WorkflowDecide(ctx, "r-1", WorkflowDecisionRequest{Step: "review", ApprovalID: "ap-1", Decision: "approve"})
	r.NoError(err)
	c, err := org.WorkflowCancelRun(ctx, "r-1")
	r.NoError(err)
	r.Equal("cancelled", c.State)

	calls := f.recorded()
	r.Len(calls, 9, "one request per call, none retried")
	byRoute := map[string]workflowCall{}
	for _, c := range calls {
		byRoute[c.Method+" "+strings.TrimPrefix(c.Path, prefix)] = c
		if c.Method == http.MethodPost {
			r.Equal("application/json", c.ContentType)
		} else {
			r.Empty(c.RawBody)
		}
	}
	// The source reaches the service as the exact text given.
	for _, route := range []string{"POST validate", "POST simulate"} {
		var got string
		r.NoError(json.Unmarshal(byRoute[route].Body["source"], &got))
		r.Equal(tinyWorkflow, got, route)
	}
	r.JSONEq(`{}`, string(byRoute["POST simulate"].Body["inputs"]), "absent inputs are sent as {}")
	r.JSONEq(`{"b":{"decision":"approve"}}`, string(byRoute["POST simulate"].Body["mocks"]))
	r.JSONEq(`{"story":"{\"name\":\"story\"}"}`, byRoute["POST import/tines"].RawBody)
	r.JSONEq(`{"workflow":"inventory","inputs":{"sid":"s-1","register":true},"idempotency_key":"enrollment-42"}`, byRoute["POST runs"].RawBody)
	r.JSONEq(`{"state":"approval"}`, byRoute["POST runs/search"].RawBody)
	r.JSONEq(`{"step":"review","approval_id":"ap-1","decision":"approve"}`, byRoute["POST runs/r-1/decision"].RawBody)
	r.JSONEq(`{}`, byRoute["POST runs/r-1/cancel"].RawBody)
}

func mustJSON(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// Nothing is sent for a request the API would refuse, and the refusal never
// quotes the value: idempotency keys and inputs may be sensitive.
func TestWorkflowRequestsRefusedLocally(t *testing.T) {
	f, org := setupWorkflowsAPI(t, func(workflowCall) (int, string) { return 200, `{}` })
	ctx := context.Background()
	secretish := "key-\x00-sekrit"
	cases := map[string]error{}
	_, cases["missing key"] = org.WorkflowStartRun(ctx, WorkflowStartRunRequest{Workflow: "inventory"})
	_, cases["control char key"] = org.WorkflowStartRun(ctx, WorkflowStartRunRequest{Workflow: "inventory", IdempotencyKey: secretish})
	_, cases["long key"] = org.WorkflowStartRun(ctx, WorkflowStartRunRequest{Workflow: "inventory", IdempotencyKey: strings.Repeat("k", 129)})
	_, cases["bad name"] = org.WorkflowStartRun(ctx, WorkflowStartRunRequest{Workflow: "Inventory", IdempotencyKey: "k"})
	_, cases["big inputs"] = org.WorkflowStartRun(ctx, WorkflowStartRunRequest{Workflow: "inventory", IdempotencyKey: "k", Inputs: map[string]any{"x": strings.Repeat("a", WorkflowMaxInputsBytes)}})
	_, cases["run id traversal"] = org.WorkflowGetRun(ctx, "../runs")
	_, cases["run id slash"] = org.WorkflowCancelRun(ctx, "a/b")
	_, cases["decision"] = org.WorkflowDecide(ctx, "r-1", WorkflowDecisionRequest{Step: "s", ApprovalID: "a", Decision: "yes"})
	_, cases["approval id"] = org.WorkflowDecide(ctx, "r-1", WorkflowDecisionRequest{Step: "s", ApprovalID: "a b", Decision: "deny"})
	_, cases["empty source"] = org.WorkflowValidate(ctx, "  \n")
	_, cases["invalid utf8"] = org.WorkflowSimulate(ctx, WorkflowSimulateRequest{Source: "{\xff}"})
	_, cases["oversized body"] = org.WorkflowImportStory(ctx, []byte(strings.Repeat("a", WorkflowMaxRequestBytes)))
	_, cases["bad state"] = org.WorkflowListRuns(ctx, WorkflowListRunsOptions{State: "a\nb"})
	for name, err := range cases {
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
		require.False(t, IsWorkflowOutcomeUnknown(err), name)
		require.NotContains(t, err.Error(), "sekrit", name)
	}
	require.Empty(t, f.recorded())
}

// A write is sent once: after an ambiguous failure the caller decides, with
// the same idempotency key or by reading the run. A read may be re-sent.
func TestWorkflowWritesNeverReplayed(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		f, org := setupWorkflowsAPI(t, func(workflowCall) (int, string) { return status, `{"error":"workflows service timed out"}` })
		org.client.gatewayTimeoutRetryDelay = 1
		ctx := context.Background()
		_, errStart := org.WorkflowStartRun(ctx, WorkflowStartRunRequest{Workflow: "inventory", IdempotencyKey: "k"})
		_, errDecide := org.WorkflowDecide(ctx, "r-1", WorkflowDecisionRequest{Step: "s", ApprovalID: "a", Decision: "approve"})
		_, errCancel := org.WorkflowCancelRun(ctx, "r-1")
		for _, err := range []error{errStart, errDecide, errCancel} {
			require.Error(t, err)
			require.True(t, IsWorkflowOutcomeUnknown(err), "status %d", status)
			require.Equal(t, "", WorkflowErrorCode(err), "a gateway message is not an API code")
		}
		require.Len(t, f.recorded(), 3, "status %d: each write sent exactly once", status)

		_, err := org.WorkflowGetRun(ctx, "r-1")
		require.Error(t, err)
		require.Greater(t, len(f.recorded()), 4, "status %d: a read is retried", status)
	}
}

func TestWorkflowErrorCodes(t *testing.T) {
	for code, status := range map[string]int{
		WorkflowErrBadRequest: 400, WorkflowErrForbidden: 403, WorkflowErrNotFound: 404, WorkflowErrConflict: 409, WorkflowErrUnavailable: 503,
	} {
		_, org := setupWorkflowsAPI(t, func(workflowCall) (int, string) { return status, `{"error":"` + code + `"}` })
		_, err := org.WorkflowStartRun(context.Background(), WorkflowStartRunRequest{Workflow: "inventory", IdempotencyKey: "k"})
		require.Equal(t, code, WorkflowErrorCode(err))
		require.Equal(t, status >= 500, IsWorkflowOutcomeUnknown(err), code)
	}
	require.Equal(t, "", WorkflowErrorCode(errors.New("not_found")))
}

// An answer is only trusted for the exact source it describes, and an
// incompatible import never hands back a partial draft.
func TestWorkflowAnswersCheckedAgainstSource(t *testing.T) {
	other := strings.Repeat("0", 64)
	_, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		switch {
		case strings.HasSuffix(c.Path, "/validate"):
			return 200, `{"sha256":"` + other + `","steps":1}`
		case strings.HasSuffix(c.Path, "/simulate"):
			return 200, `{"state":"completed","sha256":"` + other + `","steps":[],"issues":[]}`
		case strings.Contains(c.Path, "/import/"):
			if strings.Contains(c.RawBody, "partial") {
				return 200, `{"compatible":false,"source":"{}","sha256":"` + other + `","issues":[{"path":"agents[1]","code":"unsupported_agent","message":"no equivalent"}]}`
			}
			return 200, `{"compatible":true,"source":"{}","sha256":"` + other + `","issues":[]}`
		}
		return 404, `{"error":"not_found"}`
	})
	ctx := context.Background()
	_, err := org.WorkflowValidate(ctx, tinyWorkflow)
	require.ErrorContains(t, err, "digest")
	_, err = org.WorkflowSimulate(ctx, WorkflowSimulateRequest{Source: tinyWorkflow})
	require.ErrorContains(t, err, "digest")
	_, err = org.WorkflowImportStory(ctx, []byte(`{}`))
	require.ErrorContains(t, err, "digest")
	imp, err := org.WorkflowImportStory(ctx, []byte(`{"partial":true}`))
	require.NoError(t, err)
	require.False(t, imp.Compatible)
	require.Empty(t, imp.Source)
	require.Empty(t, imp.SHA256)
	require.Equal(t, "unsupported_agent", imp.Issues[0].Code)
}

func TestWorkflowRefusesIncompleteReplies(t *testing.T) {
	ctx := context.Background()
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		if strings.HasSuffix(c.Path, "/import/tines") {
			return 200, `{"compatible":true,"source":"{}"}`
		}
		return 200, `{}`
	})
	_, err := org.WorkflowValidate(ctx, tinyWorkflow)
	require.ErrorContains(t, err, "digest")
	_, err = org.WorkflowSimulate(ctx, WorkflowSimulateRequest{Source: tinyWorkflow})
	require.ErrorContains(t, err, "digest")
	_, err = org.WorkflowImportStory(ctx, []byte("{}"))
	require.ErrorContains(t, err, "digest")
	_, err = org.WorkflowStartRun(ctx, WorkflowStartRunRequest{Workflow: "sample", IdempotencyKey: "same"})
	require.True(t, IsWorkflowOutcomeUnknown(err))
	require.Len(t, f.recorded(), 4)
	_, err = org.WorkflowCancelRun(ctx, "..")
	require.ErrorIs(t, err, ErrWorkflowRequest)
	require.Len(t, f.recorded(), 4)
}

func TestWorkflowErrorRedactsProxyResponse(t *testing.T) {
	_, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) { return 502, `{"error":"echoed-sensitive-value"}` })
	_, err := org.WorkflowCancelRun(context.Background(), "example")
	require.True(t, IsWorkflowOutcomeUnknown(err))
	require.NotContains(t, err.Error(), "echoed-sensitive-value")
}

func TestWorkflowStorySizeBeforeHTMLEscaping(t *testing.T) {
	_, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) { return 200, `{"compatible":false,"issues":[]}` })
	_, err := org.WorkflowImportStory(context.Background(), []byte(strings.Repeat("<<x>>", 100000)))
	require.NoError(t, err)
}

func TestWorkflowUnconfirmedStatuses(t *testing.T) {
	for _, status := range []int{http.StatusCreated, http.StatusAccepted, http.StatusNoContent, http.StatusRequestTimeout} {
		f, org := setupWorkflowsAPI(t, func(workflowCall) (int, string) { return status, "" })
		_, err := org.WorkflowStartRun(t.Context(), WorkflowStartRunRequest{Workflow: "inventory", IdempotencyKey: "k"})
		require.Error(t, err)
		require.True(t, IsWorkflowOutcomeUnknown(err), "status %d", status)
		require.Len(t, f.recorded(), 1)
	}
}

func TestWorkflowLostResponse(t *testing.T) {
	ms, org := setupMock(t)
	ms.CustomHandlers["/v1/workflows/"] = func(w http.ResponseWriter, r *http.Request) {
		ms.recordCall(r, readBody(r))
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		conn.Close()
	}
	ms.ResetCalls()
	_, err := org.WorkflowStartRun(t.Context(), WorkflowStartRunRequest{Workflow: "inventory", IdempotencyKey: "k"})
	require.Error(t, err)
	require.True(t, IsWorkflowOutcomeUnknown(err))
	require.Len(t, ms.Calls(), 1)
}

type workflowThrottle struct{ bodies []string }

func (tr *workflowThrottle) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	tr.bodies = append(tr.bodies, string(b))
	status, body := http.StatusTooManyRequests, `{"error":"quota"}`
	if len(tr.bodies) > 1 {
		status = http.StatusOK
		body = `{"run_id":"r-1","state":"ready","sha256":"` + WorkflowSourceSHA256([]byte(tinyWorkflow)) + `"}`
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestWorkflowRetryAfterExplicitThrottle(t *testing.T) {
	_, org := setupMock(t)
	tr := &workflowThrottle{}
	org.client.httpClient = &http.Client{Transport: tr}
	// The request stays in memory so the retry timer runs on virtual time.
	synctest.Test(t, func(t *testing.T) {
		got, err := org.WorkflowStartRun(t.Context(), WorkflowStartRunRequest{Workflow: "inventory", IdempotencyKey: "k"})
		require.NoError(t, err)
		require.Equal(t, "r-1", got.RunID)
		require.Len(t, tr.bodies, 2)
		require.Equal(t, tr.bodies[0], tr.bodies[1])
	})
}
