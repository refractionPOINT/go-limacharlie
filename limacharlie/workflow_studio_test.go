package limacharlie

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Each studio operation is one POST to its route with exactly the documented
// body, and its answer decodes into the typed result.
func TestWorkflowStudioRoutes(t *testing.T) {
	digest := WorkflowSourceSHA256([]byte(tinyWorkflow))
	receipt := `{"run_id":"r-1","state":"running","sha256":"` + digest + `"}`
	reviews := `{"events":[{"id":"e-1","at":"2026-12-01T10:00:00Z","actor":"user:u","action":"request","message":"please look","thread":"e-0"}],"partial":false}`
	replies := map[string]string{
		"runs/r-1/recover":  receipt,
		"runs/r-1/signal":   receipt,
		"impact":            `{"sha256":"` + digest + `","total":2,"states":{"completed":1,"blocked":1},"steps":[{"step":"a","use":"branch","visited":2,"skipped":0,"blocked":0,"branches":{"yes":1,"no":1}},{"step":"b","use":"http.post","visited":1,"skipped":1,"blocked":1}],"results":[{"id":"0","state":"completed"},{"id":"1","state":"blocked","reason":"missing_mock","step":"b"}]}`,
		"operations":        `{"window":"7d","as_of":"2026-12-02T00:00:00Z","partial":true,"total":7,"workflows":[{"workflow":"inventory","total":7,"states":{"completed":6,"failed":1},"last_run":"2026-12-01T23:00:00Z","p50_ms":120,"p95_ms":900}],"states":{"completed":6,"failed":1}}`,
		"reviews/search":    reviews,
		"reviews":           reviews,
		"reviews/decide":    reviews,
		"connections/check": `{"status":"denied"}`,
	}
	prefix := "/v1/workflows/" + testOID + "/"
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		if c.Method != "POST" {
			return 405, `{"error":"bad_request"}`
		}
		body, ok := replies[strings.TrimPrefix(c.Path, prefix)]
		if !ok {
			return 404, `{"error":"not_found"}`
		}
		return 200, body
	})
	ctx := context.Background()
	r := require.New(t)

	rc, err := org.WorkflowRecoverRun(ctx, "r-1", WorkflowRecoverRequest{Step: "lookup", ExpectedSeq: 42})
	r.NoError(err)
	r.Equal("running", rc.State)

	rc, err = org.WorkflowSignalRun(ctx, "r-1", WorkflowSignalRequest{Step: "wait", SignalID: "sig-1", Data: map[string]any{"ok": true}})
	r.NoError(err)
	r.Equal("r-1", rc.RunID)

	imp, err := org.WorkflowImpact(ctx, WorkflowImpactRequest{
		Source:  tinyWorkflow,
		Mocks:   map[string]any{"b": map[string]any{}},
		Samples: []map[string]any{{"sid": "s-1"}, {"sid": "s-2"}},
	})
	r.NoError(err)
	r.Equal(2, imp.Total)
	r.Equal(map[string]int{"completed": 1, "blocked": 1}, imp.States)
	r.Equal(&WorkflowImpactBranches{Yes: 1, No: 1}, imp.Steps[0].Branches)
	r.Nil(imp.Steps[1].Branches)
	r.Equal(1, imp.Results[1].SampleIndex())
	r.Equal("missing_mock", imp.Results[1].Reason)

	ops, err := org.WorkflowOperations(ctx, WorkflowOperationsRequest{Workflow: "inventory", Window: WorkflowWindow7d})
	r.NoError(err)
	r.True(ops.Partial)
	r.Equal(1, ops.Workflow("inventory").States["failed"])
	r.Equal(900.0, *ops.Workflow("inventory").P95MS)
	r.Nil(ops.Workflow("other"))

	ref := WorkflowReviewRef{Workflow: "inventory", SHA256: digest}
	rv, err := org.WorkflowListReviews(ctx, ref)
	r.NoError(err)
	r.Equal("please look", rv.Events[0].Message)
	_, err = org.WorkflowAddReview(ctx, WorkflowAddReviewRequest{WorkflowReviewRef: ref, Action: WorkflowReviewComment, Message: "line one\n\tline two", Thread: "e-1"})
	r.NoError(err)
	_, err = org.WorkflowDecideReview(ctx, WorkflowDecideReviewRequest{WorkflowReviewRef: ref, Decision: WorkflowReviewApprove})
	r.NoError(err)

	st, err := org.WorkflowCheckConnection(ctx, WorkflowCheckConnectionRequest{Workflow: "inventory", Connection: "slack", Action: "slack.send_message"})
	r.NoError(err)
	r.Equal(WorkflowConnectionDenied, st)

	calls := f.recorded()
	r.Len(calls, 8)
	want := []struct {
		path string
		body string
	}{
		{"runs/r-1/recover", `{"expected_seq":"42","step":"lookup"}`},
		{"runs/r-1/signal", `{"data":{"ok":true},"signal_id":"sig-1","step":"wait"}`},
		{"impact", `{"mocks":{"b":{}},"samples":{"0":{"sid":"s-1"},"1":{"sid":"s-2"}},"source":` + mustJSON(t, tinyWorkflow) + `}`},
		{"operations", `{"window":"7d","workflow":"inventory"}`},
		{"reviews/search", `{"sha256":"` + digest + `","workflow":"inventory"}`},
		{"reviews", `{"action":"comment","message":"line one\n\tline two","sha256":"` + digest + `","thread":"e-1","workflow":"inventory"}`},
		{"reviews/decide", `{"decision":"approve","sha256":"` + digest + `","workflow":"inventory"}`},
		{"connections/check", `{"action":"slack.send_message","connection":"slack","workflow":"inventory"}`},
	}
	for i, w := range want {
		r.Equal(prefix+w.path, calls[i].Path)
		r.Equal("application/json", calls[i].ContentType)
		r.JSONEq(w.body, calls[i].RawBody, w.path)
	}
	r.NotContains(calls[0].RawBody, `"expected_seq":42`, "expected_seq is a decimal string")
}

// Optional fields stay out of the body when unset, and operations defaults
// to the service's window.
func TestWorkflowStudioOptionalFields(t *testing.T) {
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		if strings.HasSuffix(c.Path, "/operations") {
			return 200, `{"window":"24h","as_of":"2026-12-02T00:00:00Z","partial":false,"total":0,"workflows":[],"states":{}}`
		}
		return 200, `{"events":[],"partial":false}`
	})
	ctx := context.Background()
	_, err := org.WorkflowOperations(ctx, WorkflowOperationsRequest{})
	require.NoError(t, err)
	_, err = org.WorkflowAddReview(ctx, WorkflowAddReviewRequest{WorkflowReviewRef: WorkflowReviewRef{Workflow: "inv", SHA256: strings.Repeat("a", 64)}, Action: WorkflowReviewRequest})
	require.NoError(t, err)
	calls := f.recorded()
	require.JSONEq(t, `{}`, calls[0].RawBody)
	require.JSONEq(t, `{"action":"request","sha256":"`+strings.Repeat("a", 64)+`","workflow":"inv"}`, calls[1].RawBody)
}

// Requests the gateway would refuse are refused before anything is sent, and
// the errors never quote the values.
func TestWorkflowStudioClientChecks(t *testing.T) {
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		t.Errorf("unexpected request %s", c.Path)
		return 500, `{}`
	})
	ctx := context.Background()
	sha := strings.Repeat("b", 64)
	ref := WorkflowReviewRef{Workflow: "inv", SHA256: sha}
	tooMany := make([]map[string]any, WorkflowMaxImpactSamples+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{}
	}
	cases := map[string]func() error{
		"recover bad run": func() error {
			_, err := org.WorkflowRecoverRun(ctx, "..", WorkflowRecoverRequest{Step: "a", ExpectedSeq: 1})
			return err
		},
		"recover no seq": func() error {
			_, err := org.WorkflowRecoverRun(ctx, "r-1", WorkflowRecoverRequest{Step: "a"})
			return err
		},
		"recover no step": func() error {
			_, err := org.WorkflowRecoverRun(ctx, "r-1", WorkflowRecoverRequest{ExpectedSeq: 3})
			return err
		},
		"signal no data": func() error {
			_, err := org.WorkflowSignalRun(ctx, "r-1", WorkflowSignalRequest{Step: "a", SignalID: "s"})
			return err
		},
		"signal bad id": func() error {
			_, err := org.WorkflowSignalRun(ctx, "r-1", WorkflowSignalRequest{Step: "a", SignalID: "s/1", Data: map[string]any{}})
			return err
		},
		"signal huge data": func() error {
			_, err := org.WorkflowSignalRun(ctx, "r-1", WorkflowSignalRequest{Step: "a", SignalID: "s", Data: map[string]any{"x": strings.Repeat("y", WorkflowMaxInputsBytes)}})
			return err
		},
		"impact no source": func() error {
			_, err := org.WorkflowImpact(ctx, WorkflowImpactRequest{Samples: tooMany[:1]})
			return err
		},
		"impact no samples": func() error {
			_, err := org.WorkflowImpact(ctx, WorkflowImpactRequest{Source: tinyWorkflow})
			return err
		},
		"impact 33 samples": func() error {
			_, err := org.WorkflowImpact(ctx, WorkflowImpactRequest{Source: tinyWorkflow, Samples: tooMany})
			return err
		},
		"impact nil sample": func() error {
			_, err := org.WorkflowImpact(ctx, WorkflowImpactRequest{Source: tinyWorkflow, Samples: []map[string]any{nil}})
			return err
		},
		"operations window": func() error {
			_, err := org.WorkflowOperations(ctx, WorkflowOperationsRequest{Window: "2h"})
			return err
		},
		"operations name": func() error {
			_, err := org.WorkflowOperations(ctx, WorkflowOperationsRequest{Workflow: "Bad"})
			return err
		},
		"reviews bad sha": func() error {
			_, err := org.WorkflowListReviews(ctx, WorkflowReviewRef{Workflow: "inv", SHA256: "abc"})
			return err
		},
		"review action": func() error {
			_, err := org.WorkflowAddReview(ctx, WorkflowAddReviewRequest{WorkflowReviewRef: ref, Action: "approve"})
			return err
		},
		"review long msg": func() error {
			_, err := org.WorkflowAddReview(ctx, WorkflowAddReviewRequest{WorkflowReviewRef: ref, Action: "comment", Message: strings.Repeat("m", WorkflowMaxReviewMessage+1)})
			return err
		},
		"review control": func() error {
			_, err := org.WorkflowAddReview(ctx, WorkflowAddReviewRequest{WorkflowReviewRef: ref, Action: "comment", Message: "secret-token\x00"})
			return err
		},
		"review blank": func() error {
			_, err := org.WorkflowAddReview(ctx, WorkflowAddReviewRequest{WorkflowReviewRef: ref, Action: "comment", Message: " \n"})
			return err
		},
		"review thread": func() error {
			_, err := org.WorkflowAddReview(ctx, WorkflowAddReviewRequest{WorkflowReviewRef: ref, Action: "comment", Thread: "a b"})
			return err
		},
		"decide deny": func() error {
			_, err := org.WorkflowDecideReview(ctx, WorkflowDecideReviewRequest{WorkflowReviewRef: ref, Decision: "deny"})
			return err
		},
		"check connection": func() error {
			_, err := org.WorkflowCheckConnection(ctx, WorkflowCheckConnectionRequest{Workflow: "inv", Action: "x"})
			return err
		},
	}
	for name, call := range cases {
		err := call()
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
		require.NotContains(t, err.Error(), "secret-token", name)
		require.False(t, IsWorkflowOutcomeUnknown(err), name)
	}
	require.Empty(t, f.recorded())
}

// Mutations and costly calls are sent once, even on a failure that may have
// taken effect; reads are re-sent. No error quotes what the proxy echoed.
func TestWorkflowStudioRetrySafety(t *testing.T) {
	digest := WorkflowSourceSHA256([]byte(tinyWorkflow))
	attempts := map[string]int{}
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		attempts[c.Path]++
		if attempts[c.Path] == 1 {
			return 502, `{"echo":"secret-token"}`
		}
		if strings.HasSuffix(c.Path, "/operations") {
			return 200, `{"window":"24h","as_of":"2026-12-02T00:00:00Z","partial":false,"total":0,"workflows":[],"states":{}}`
		}
		return 200, `{"events":[],"partial":false}`
	})
	ctx := context.Background()
	ref := WorkflowReviewRef{Workflow: "inv", SHA256: digest}
	writes := map[string]func() error{
		"recover": func() error {
			_, err := org.WorkflowRecoverRun(ctx, "r-1", WorkflowRecoverRequest{Step: "a", ExpectedSeq: 2})
			return err
		},
		"signal": func() error {
			_, err := org.WorkflowSignalRun(ctx, "r-2", WorkflowSignalRequest{Step: "a", SignalID: "s", Data: map[string]any{"v": "secret-token"}})
			return err
		},
		"impact": func() error {
			_, err := org.WorkflowImpact(ctx, WorkflowImpactRequest{Source: tinyWorkflow, Samples: []map[string]any{{"v": "secret-token"}}})
			return err
		},
		"add review": func() error {
			_, err := org.WorkflowAddReview(ctx, WorkflowAddReviewRequest{WorkflowReviewRef: ref, Action: "comment"})
			return err
		},
		"decide review": func() error {
			_, err := org.WorkflowDecideReview(ctx, WorkflowDecideReviewRequest{WorkflowReviewRef: ref, Decision: "changes"})
			return err
		},
		"check": func() error {
			_, err := org.WorkflowCheckConnection(ctx, WorkflowCheckConnectionRequest{Workflow: "inv", Connection: "c", Action: "a.b"})
			return err
		},
	}
	for name, call := range writes {
		err := call()
		require.Error(t, err, name)
		require.True(t, IsWorkflowOutcomeUnknown(err), name)
		require.NotContains(t, err.Error(), "secret-token", name)
	}
	for path, n := range attempts {
		require.Equal(t, 1, n, "%s was re-sent", path)
	}

	_, err := org.WorkflowOperations(ctx, WorkflowOperationsRequest{})
	require.NoError(t, err)
	_, err = org.WorkflowListReviews(ctx, ref)
	require.NoError(t, err)
	reads := 0
	for _, c := range f.recorded() {
		if strings.HasSuffix(c.Path, "/operations") || strings.HasSuffix(c.Path, "/reviews/search") {
			reads++
		}
	}
	require.Equal(t, 4, reads, "each read is re-sent once after the 502")
}

// Answers that do not match the request are refused.
func TestWorkflowStudioAnswerChecks(t *testing.T) {
	digest := WorkflowSourceSHA256([]byte(tinyWorkflow))
	reply := ""
	_, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) { return 200, reply })
	ctx := context.Background()
	samples := []map[string]any{{"sid": "a"}}

	reply = `{"sha256":"` + strings.Repeat("0", 64) + `","total":1,"states":{},"steps":[],"results":[]}`
	_, err := org.WorkflowImpact(ctx, WorkflowImpactRequest{Source: tinyWorkflow, Samples: samples})
	require.ErrorContains(t, err, "digest")

	for _, id := range []string{"1", "01", "x", "-1"} {
		reply = `{"sha256":"` + digest + `","total":1,"states":{},"steps":[],"results":[{"id":"` + id + `","state":"completed"}]}`
		_, err = org.WorkflowImpact(ctx, WorkflowImpactRequest{Source: tinyWorkflow, Samples: samples})
		require.ErrorContains(t, err, "sample that was not sent", id)
	}

	reply = `{"status":"maybe"}`
	_, err = org.WorkflowCheckConnection(ctx, WorkflowCheckConnectionRequest{Workflow: "inv", Connection: "c", Action: "a.b"})
	require.Error(t, err)

	reply = `{"run_id":"r-9","state":"running","sha256":"` + digest + `"}`
	_, err = org.WorkflowRecoverRun(ctx, "r-1", WorkflowRecoverRequest{Step: "a", ExpectedSeq: 1})
	require.ErrorContains(t, err, "different workflow run")
	_, err = org.WorkflowSignalRun(ctx, "r-1", WorkflowSignalRequest{Step: "a", SignalID: "s", Data: map[string]any{}})
	require.ErrorContains(t, err, "different workflow run")

	reply = `{"window":"2h","as_of":"2026-12-02T00:00:00Z","partial":false,"total":0,"workflows":[],"states":{}}`
	_, err = org.WorkflowOperations(ctx, WorkflowOperationsRequest{})
	require.Error(t, err)
}

// The run, catalog and connector fields the studio adds decode, and are
// absent from an older service's answers.
func TestWorkflowStudioRunAndCatalogFields(t *testing.T) {
	digest := WorkflowSourceSHA256([]byte(tinyWorkflow))
	reply := ""
	_, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) { return 200, reply })
	ctx := context.Background()

	reply = `{"run_id":"r-1","workflow":"inv","sha256":"` + digest + `","state":"approval","step":"review","seq":4,"reason":"","created":"2026-12-01T10:00:00Z","approval_id":"ap-1","approvals_required":2,"approvals_received":1,"events":[]}`
	run, err := org.WorkflowGetRun(ctx, "r-1")
	require.NoError(t, err)
	require.Equal(t, 2, *run.ApprovalsRequired)
	require.Equal(t, 1, *run.ApprovalsReceived)
	require.Empty(t, run.SignalID)

	reply = `{"run_id":"r-1","workflow":"inv","sha256":"` + digest + `","state":"waiting","step":"wait","seq":5,"reason":"","created":"2026-12-01T10:00:00Z","signal_id":"sig-1","events":[]}`
	run, err = org.WorkflowGetRun(ctx, "r-1")
	require.NoError(t, err)
	require.Equal(t, "sig-1", run.SignalID)
	require.Nil(t, run.ApprovalsRequired)

	reply = `{"schema":1,"inputs":[],"actions":[],"limits":{"steps":64,"source_bytes":131072,"inputs_bytes":65536},"example":"{}","connectors":[{"action":"slack.send_message","description":"d","fields":["text"],"write":true,"host":"slack.com","provider":"slack","required":["token"],"kinds":["bearer"],"example":{"channel":"#soc"},"setup":"Create a bot token."}],"capabilities":["impact","signals","connection_check"]}`
	cat, err := org.WorkflowCatalog(ctx)
	require.NoError(t, err)
	c := cat.Connectors[0]
	require.Equal(t, "slack", c.Provider)
	require.Equal(t, []string{"token"}, c.Required)
	require.Equal(t, []string{"bearer"}, c.Kinds)
	require.Equal(t, map[string]any{"channel": "#soc"}, c.Example)
	require.Equal(t, "Create a bot token.", c.Setup)
	require.True(t, cat.HasCapability(WorkflowCapabilityImpact))
	require.True(t, cat.HasCapability(WorkflowCapabilityConnectionCheck))
	require.False(t, cat.HasCapability(WorkflowCapabilityReviews))
	raw, err := json.Marshal(WorkflowCatalogConnector{Action: "a"})
	require.NoError(t, err)
	require.NotContains(t, string(raw), "provider", "absent setup fields stay absent")
}
