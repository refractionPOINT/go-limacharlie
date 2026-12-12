package limacharlie

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWorkflowCatalogConnectorsAndCapabilities(t *testing.T) {
	_, org := setupWorkflowsAPI(t, func(workflowCall) (int, string) {
		return 200, `{"schema":1,"inputs":["string"],"actions":[],"limits":{"steps":64},"example":"{}",` +
			`"connectors":[{"action":"slack.send_message","description":"Post a message","fields":["channel","text"],"write":true,"host":"slack.com"}],` +
			`"capabilities":["expressions","revisions","connectors"]}`
	})
	cat, err := org.WorkflowCatalog(context.Background())
	require.NoError(t, err)
	require.Equal(t, []WorkflowCatalogConnector{{Action: "slack.send_message", Description: "Post a message", Fields: []string{"channel", "text"}, Write: true, Host: "slack.com"}}, cat.Connectors)
	require.True(t, cat.HasCapability(WorkflowCapabilityRevisions))
	require.True(t, cat.HasCapability(WorkflowCapabilityConnectors))
	require.False(t, cat.HasCapability(WorkflowCapabilitySubflow), "an unannounced feature is not assumed")

	_, old := setupWorkflowsAPI(t, func(workflowCall) (int, string) {
		return 200, `{"schema":1,"inputs":[],"actions":[],"limits":{},"example":"{}"}`
	})
	cat, err = old.WorkflowCatalog(context.Background())
	require.NoError(t, err)
	require.False(t, cat.HasCapability(WorkflowCapabilityExpressions), "a service that predates capabilities announces none")
	require.Empty(t, cat.Connectors)
}

func TestWorkflowSearchFiltersAndTrace(t *testing.T) {
	digest := WorkflowSourceSHA256([]byte(tinyWorkflow))
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		if c.Method == http.MethodGet {
			return 200, `{"run_id":"r-1","workflow":"inventory","sha256":"` + digest + `","state":"completed","step":"","seq":4,"created":"2026-12-01T10:00:00Z","events":[],` +
				`"trace":[{"step":"lookup","use":"http.get","state":"completed","duration_ms":12,"fields":["items","count"]},{"step":"notify","use":"connector","state":"skipped","reason":"when was false"}]}`
		}
		return 200, `{"runs":[],"cursor":""}`
	})
	ctx := context.Background()
	_, err := org.WorkflowListRuns(ctx, WorkflowListRunsOptions{State: "failed", Workflow: "inventory", Step: "notify", Cursor: "c-1"})
	require.NoError(t, err)
	_, err = org.WorkflowListRuns(ctx, WorkflowListRunsOptions{})
	require.NoError(t, err)
	run, err := org.WorkflowGetRun(ctx, "r-1")
	require.NoError(t, err)
	ms := int64(12)
	require.Equal(t, []WorkflowTraceStep{
		{Step: "lookup", Use: "http.get", State: "completed", DurationMS: &ms, Fields: []string{"items", "count"}},
		{Step: "notify", Use: "connector", State: "skipped", Reason: "when was false"},
	}, run.Trace)

	calls := f.recorded()
	require.Len(t, calls, 3)
	require.JSONEq(t, `{"state":"failed","workflow":"inventory","step":"notify","cursor":"c-1"}`, calls[0].RawBody)
	require.JSONEq(t, `{}`, calls[1].RawBody, "no filter sends none")

	_, err = org.WorkflowListRuns(ctx, WorkflowListRunsOptions{Workflow: "Not A Slug"})
	require.ErrorIs(t, err, ErrWorkflowRequest)
	_, err = org.WorkflowListRuns(ctx, WorkflowListRunsOptions{Step: strings.Repeat("s", 129)})
	require.ErrorIs(t, err, ErrWorkflowRequest)
	require.Len(t, f.recorded(), 3, "refused filters send nothing")
}

func TestWorkflowReplayRun(t *testing.T) {
	stored := strings.Repeat("a", 64)
	draft := tinyWorkflow
	var answerDigest atomic.Value
	answerDigest.Store(stored)
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		return 200, `{"state":"completed","sha256":"` + answerDigest.Load().(string) + `","steps":[{"step":"a","use":"transform","state":"completed","output":{"sid":"s-1"}}],"issues":[]}`
	})
	ctx := context.Background()
	prefix := "/v1/workflows/" + testOID + "/"

	sim, err := org.WorkflowReplayRun(ctx, "r-1", WorkflowReplayRequest{Mocks: map[string]any{"lookup.0": map[string]any{"ok": true}}})
	require.NoError(t, err)
	require.Equal(t, "completed", sim.State)
	require.Nil(t, sim.WithoutOutputs().Steps[0].Output)

	answerDigest.Store(WorkflowSourceSHA256([]byte(draft)))
	_, err = org.WorkflowReplayRun(ctx, "r-1", WorkflowReplayRequest{Source: &draft})
	require.NoError(t, err)

	calls := f.recorded()
	require.Len(t, calls, 2)
	for _, c := range calls {
		require.Equal(t, http.MethodPost, c.Method)
		require.Equal(t, prefix+"runs/r-1/replay", c.Path)
	}
	require.JSONEq(t, `{"mocks":{"lookup.0":{"ok":true}}}`, calls[0].RawBody, "no source replays the run's own plan")
	var sent string
	require.NoError(t, json.Unmarshal(calls[1].Body["source"], &sent))
	require.Equal(t, draft, sent, "the draft reaches the service byte for byte")
	_, hasMocks := calls[1].Body["mocks"]
	require.False(t, hasMocks)

	// What was replayed must be what was asked for.
	answerDigest.Store(stored)
	_, err = org.WorkflowReplayRun(ctx, "r-1", WorkflowReplayRequest{Source: &draft})
	require.Error(t, err)
	answerDigest.Store("")
	_, err = org.WorkflowReplayRun(ctx, "r-1", WorkflowReplayRequest{})
	require.Error(t, err)

	before := len(f.recorded())
	empty := " "
	_, err = org.WorkflowReplayRun(ctx, "r-1", WorkflowReplayRequest{Source: &empty})
	require.ErrorIs(t, err, ErrWorkflowRequest)
	_, err = org.WorkflowReplayRun(ctx, "../x", WorkflowReplayRequest{})
	require.ErrorIs(t, err, ErrWorkflowRequest)
	require.Len(t, f.recorded(), before, "refused replays send nothing")
}

// A replay has no effect, so it is re-sent after a gateway failure like any
// other read.
func TestWorkflowReplayIsARead(t *testing.T) {
	var n atomic.Int32
	_, org := setupWorkflowsAPI(t, func(workflowCall) (int, string) {
		if n.Add(1) == 1 {
			return http.StatusBadGateway, `{"error":"proxy"}`
		}
		return 200, `{"state":"completed","sha256":"` + strings.Repeat("b", 64) + `","steps":[],"issues":[]}`
	})
	org.client.gatewayTimeoutRetryDelay = 1
	_, err := org.WorkflowReplayRun(context.Background(), "r-1", WorkflowReplayRequest{})
	require.NoError(t, err)
	require.Equal(t, int32(2), n.Load())
}

const (
	webhookTestOID    = "11111111-2222-3333-4444-555555555555"
	webhookTestSecret = "whsec-test"
)

// The signature is HMAC-SHA256(secret, ts.oid.workflow.id.body) in lowercase
// hex. The expected value was computed independently (Python hmac).
func TestWorkflowWebhookSignatureVector(t *testing.T) {
	require.Equal(t, "c67e641e1347e75e88c18081ce9bbd0552d21061ecdf28f6f2b0add08b6c5063",
		WorkflowWebhookSignature([]byte(webhookTestSecret), 1765569600, webhookTestOID, "inventory", "d-1", []byte(`{"sid":"s-1"}`)))
}

type webhookHit struct {
	path    string
	headers http.Header
	body    []byte
}

func webhookServer(t *testing.T, status int, reply string) (*httptest.Server, *[]webhookHit) {
	t.Helper()
	hits := &[]webhookHit{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		*hits = append(*hits, webhookHit{path: r.URL.EscapedPath(), headers: r.Header.Clone(), body: raw})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv, hits
}

func TestWorkflowSendWebhook(t *testing.T) {
	digest := strings.Repeat("c", 64)
	srv, hits := webhookServer(t, 200, `{"run_id":"r-9","state":"ready","sha256":"`+digest+`"}`)
	body := []byte(`{"sid":"s-1"}`)
	ts := time.Unix(1765569600, 0)
	rec, err := WorkflowSendWebhook(context.Background(), WorkflowWebhookRequest{
		BaseURL: srv.URL, OID: webhookTestOID, Workflow: "inventory", ID: "d-1",
		Secret: []byte(webhookTestSecret), Body: body, Timestamp: ts,
	})
	require.NoError(t, err)
	require.Equal(t, WorkflowRunReceipt{RunID: "r-9", State: "ready", SHA256: digest}, *rec)
	require.Len(t, *hits, 1)
	h := (*hits)[0]
	require.Equal(t, "/v1/workflows/"+webhookTestOID+"/hooks/inventory", h.path)
	require.Equal(t, body, h.body, "the body is sent byte for byte")
	require.Equal(t, "1765569600", h.headers.Get("X-Workflow-Timestamp"))
	require.Equal(t, "d-1", h.headers.Get("X-Workflow-Id"))
	require.Equal(t, "c67e641e1347e75e88c18081ce9bbd0552d21061ecdf28f6f2b0add08b6c5063", h.headers.Get("X-Workflow-Signature"))
	require.Equal(t, "application/json", h.headers.Get("Content-Type"))
	require.Empty(t, h.headers.Get("Authorization"), "the signature is the only credential")
	require.NotContains(t, strings.Join(headerValues(h.headers), "\n"), webhookTestSecret, "the secret is never sent")
}

func headerValues(h http.Header) []string {
	var out []string
	for k, vs := range h {
		out = append(out, k)
		out = append(out, vs...)
	}
	return out
}

// A delivery is sent once; a refusal carries only the status and code, never
// what the server echoed.
func TestWorkflowSendWebhookFailures(t *testing.T) {
	base := WorkflowWebhookRequest{OID: webhookTestOID, Workflow: "inventory", ID: "d-1", Secret: []byte(webhookTestSecret), Body: []byte(`{"token":"sekrit"}`)}

	srv, hits := webhookServer(t, http.StatusServiceUnavailable, `{"error":"unavailable","echo":"sekrit"}`)
	in := base
	in.BaseURL = srv.URL
	_, err := WorkflowSendWebhook(context.Background(), in)
	require.Error(t, err)
	require.Equal(t, WorkflowErrUnavailable, WorkflowErrorCode(err))
	require.True(t, IsWorkflowOutcomeUnknown(err))
	require.NotContains(t, err.Error(), "sekrit")
	require.Len(t, *hits, 1, "never retried")

	srv, _ = webhookServer(t, http.StatusForbidden, `{"error":"forbidden"}`)
	in.BaseURL = srv.URL
	_, err = WorkflowSendWebhook(context.Background(), in)
	require.Equal(t, WorkflowErrForbidden, WorkflowErrorCode(err))
	require.False(t, IsWorkflowOutcomeUnknown(err), "a refusal is definitive")

	srv, _ = webhookServer(t, http.StatusBadRequest, `bad sekrit`)
	in.BaseURL = srv.URL
	_, err = WorkflowSendWebhook(context.Background(), in)
	require.Equal(t, "", WorkflowErrorCode(err))
	require.NotContains(t, err.Error(), "sekrit")

	srv, _ = webhookServer(t, 200, `{"run_id":"r-1"}`)
	in.BaseURL = srv.URL
	_, err = WorkflowSendWebhook(context.Background(), in)
	require.Error(t, err, "an incomplete receipt is not a start")
	require.True(t, IsWorkflowOutcomeUnknown(err))

	srv, hits = webhookServer(t, 200, `{}`)
	refused := map[string]WorkflowWebhookRequest{}
	add := func(name string, mut func(*WorkflowWebhookRequest)) {
		r := base
		r.BaseURL = srv.URL
		mut(&r)
		refused[name] = r
	}
	add("bad oid", func(r *WorkflowWebhookRequest) { r.OID = "org" })
	add("bad workflow", func(r *WorkflowWebhookRequest) { r.Workflow = "../x" })
	add("bad id", func(r *WorkflowWebhookRequest) { r.ID = "a b" })
	add("long id", func(r *WorkflowWebhookRequest) { r.ID = strings.Repeat("i", 129) })
	add("no secret", func(r *WorkflowWebhookRequest) { r.Secret = nil })
	add("array body", func(r *WorkflowWebhookRequest) { r.Body = []byte(`["sekrit"]`) })
	add("broken body", func(r *WorkflowWebhookRequest) { r.Body = []byte(`{"a":"sekrit"`) })
	add("big body", func(r *WorkflowWebhookRequest) {
		r.Body = []byte(`{"a":"` + strings.Repeat("x", WorkflowWebhookMaxBodyBytes) + `"}`)
	})
	add("bad base", func(r *WorkflowWebhookRequest) { r.BaseURL = "ftp://x" })
	for name, r := range refused {
		_, err := WorkflowSendWebhook(context.Background(), r)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
		require.NotContains(t, err.Error(), "sekrit", name)
	}
	require.Empty(t, *hits, "nothing is sent for a refused delivery")
}

func TestWorkflowWebhookDestination(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	in := WorkflowWebhookRequest{OID: webhookTestOID, Workflow: "inventory", ID: "_d", Secret: []byte(webhookTestSecret), Body: []byte("{}"), HTTPClient: server.Client()}
	for _, bad := range []string{"http://localhost.example.org", "http://127.0.0.1@elsewhere.com", "https://test.example.org?q=a", "https://user@host.example.org", "https://test.example.org#no"} {
		in.BaseURL = bad
		_, err := WorkflowSendWebhook(context.Background(), in)
		require.Error(t, err)
	}
	in.BaseURL = server.URL
	_, err := WorkflowSendWebhook(context.Background(), in)
	require.Error(t, err)
	require.Equal(t, int32(1), calls.Load())
	require.Nil(t, in.HTTPClient.CheckRedirect)
}
