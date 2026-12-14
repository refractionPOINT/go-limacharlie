package limacharlie

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func usageRow(name string) WorkflowUsage {
	return WorkflowUsage{Workflow: name, Started: 10, Credited: 1, Units: 9, Manual: 1, DR: 2, Schedule: 3, Webhook: 4, Limit: WorkflowUnlimitedRuns, Version: "0"}
}

func usageReply(t *testing.T, next string, rows ...WorkflowUsage) string {
	t.Helper()
	if rows == nil {
		rows = []WorkflowUsage{}
	}
	return mustJSON(t, WorkflowUsageReport{
		Month: "2026-12", ResetsAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		Organization: usageRow(""), Workflows: rows, Next: next,
	})
}

func TestWorkflowUsagePagesAndSingle(t *testing.T) {
	r := require.New(t)
	version := strings.Repeat("b", 64)
	limited := WorkflowUsage{Workflow: "zeta", Limit: 0, Version: version}
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		switch {
		case c.Body["workflow"] != nil:
			return 200, usageReply(t, "", WorkflowUsage{Workflow: "unknown", Limit: WorkflowMaxRunLimit, Version: version})
		case c.Body["after"] != nil:
			return 200, usageReply(t, "", limited)
		}
		return 200, usageReply(t, "beta", usageRow("alpha"), usageRow("beta"))
	})
	ctx := context.Background()

	var names []string
	opts := WorkflowUsageOptions{Month: "2026-12"}
	for {
		page, err := org.WorkflowGetUsage(ctx, opts)
		r.NoError(err)
		r.Equal(usageRow(""), page.Organization)
		r.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), page.ResetsAt)
		for _, w := range page.Workflows {
			names = append(names, w.Workflow)
		}
		if page.Next == "" {
			r.Equal(limited, page.Workflows[0])
			break
		}
		opts.After = page.Next
	}
	r.Equal([]string{"alpha", "beta", "zeta"}, names)

	one, err := org.WorkflowGetUsage(ctx, WorkflowUsageOptions{Workflow: "unknown"})
	r.NoError(err)
	r.Len(one.Workflows, 1)
	r.Equal(WorkflowMaxRunLimit, one.Workflows[0].Limit)

	calls := f.recorded()
	r.Len(calls, 3)
	for _, c := range calls {
		r.Equal(http.MethodPost, c.Method)
		r.Equal("/v1/workflows/"+testOID+"/usage", c.Path)
	}
	r.JSONEq(`{"month":"2026-12"}`, calls[0].RawBody)
	r.JSONEq(`{"month":"2026-12","after":"beta"}`, calls[1].RawBody)
	r.JSONEq(`{"workflow":"unknown"}`, calls[2].RawBody)
}

func TestWorkflowUsageRefusesBadRequestsAndAnswers(t *testing.T) {
	reply := ""
	f, org := setupWorkflowsAPI(t, func(workflowCall) (int, string) { return 200, reply })
	ctx := context.Background()

	for name, opts := range map[string]WorkflowUsageOptions{
		"month":              {Month: "2026-13"},
		"month with day":     {Month: "2026-12-01"},
		"workflow":           {Workflow: "Bad"},
		"after":              {After: "a/b"},
		"workflow and after": {Workflow: "a", After: "b"},
	} {
		_, err := org.WorkflowGetUsage(ctx, opts)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}
	require.Empty(t, f.recorded())

	good := usageReply(t, "", usageRow("alpha"))
	edit := func(change func(m, row map[string]any)) string {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(good), &m))
		change(m, m["workflows"].([]any)[0].(map[string]any))
		return mustJSON(t, m)
	}
	many := make([]WorkflowUsage, 101)
	for i := range many {
		many[i] = usageRow(fmt.Sprintf("w%03d", i))
	}
	bad := map[string]string{
		"no month":          edit(func(m, _ map[string]any) { delete(m, "month") }),
		"no reset":          edit(func(m, _ map[string]any) { delete(m, "resets_at") }),
		"wrong reset":       edit(func(m, _ map[string]any) { m["resets_at"] = "2026-12-01T00:00:00Z" }),
		"no organization":   edit(func(m, _ map[string]any) { delete(m, "organization") }),
		"named org":         edit(func(m, _ map[string]any) { m["organization"].(map[string]any)["workflow"] = "x" }),
		"no workflows":      edit(func(m, _ map[string]any) { delete(m, "workflows") }),
		"null row":          edit(func(m, _ map[string]any) { m["workflows"] = []any{nil} }),
		"units":             edit(func(_, w map[string]any) { w["units"] = 10 }),
		"sources":           edit(func(_, w map[string]any) { w["manual"] = 2 }),
		"negative":          edit(func(_, w map[string]any) { w["credited"], w["units"] = -1, 11 }),
		"over 2^53-1":       edit(func(_, w map[string]any) { w["started"], w["manual"], w["units"] = 1<<53+8, 1<<53-1, 1<<53+7 }),
		"limit":             edit(func(_, w map[string]any) { w["limit"] = -2 }),
		"version":           edit(func(_, w map[string]any) { w["version"] = "1" }),
		"row name":          edit(func(_, w map[string]any) { w["workflow"] = "" }),
		"next mismatch":     edit(func(m, _ map[string]any) { m["next"] = "beta" }),
		"next empty":        edit(func(m, _ map[string]any) { m["next"] = "" }),
		"next without rows": usageReply(t, "alpha"),
		"unsorted":          usageReply(t, "", usageRow("beta"), usageRow("alpha")),
		"over a page":       usageReply(t, "", many...),
	}
	for _, field := range []string{"workflow", "started", "credited", "units", "manual", "dr", "schedule", "webhook", "limit", "version"} {
		bad["no "+field] = edit(func(_, w map[string]any) { delete(w, field) })
	}
	for name, body := range bad {
		reply = body
		got, err := org.WorkflowGetUsage(ctx, WorkflowUsageOptions{})
		require.Error(t, err, name)
		require.Nil(t, got, name)
	}

	reply = good
	_, err := org.WorkflowGetUsage(ctx, WorkflowUsageOptions{})
	require.NoError(t, err)
	for name, opts := range map[string]WorkflowUsageOptions{
		"another month":    {Month: "2026-11"},
		"another workflow": {Workflow: "beta"},
		"not past after":   {After: "alpha"},
	} {
		_, err := org.WorkflowGetUsage(ctx, opts)
		require.Error(t, err, name)
	}
}

func TestWorkflowSetRunBudget(t *testing.T) {
	r := require.New(t)
	previous, version := strings.Repeat("a", 64), strings.Repeat("b", 64)
	status, reply := 200, ""
	f, org := setupWorkflowsAPI(t, func(workflowCall) (int, string) { return status, reply })
	ctx := context.Background()
	limit := func(n int64) *int64 { return &n }

	reply = `{"workflow":"","limit":0,"version":"` + version + `"}`
	got, err := org.WorkflowSetRunBudget(ctx, WorkflowSetRunBudgetRequest{Limit: limit(0), ExpectedVersion: WorkflowUnsetRunBudgetVersion})
	r.NoError(err)
	r.Equal(WorkflowRunBudget{Limit: 0, Version: version}, *got)

	reply = `{"workflow":"inventory","limit":-1,"version":"` + version + `"}`
	in := WorkflowSetRunBudgetRequest{Workflow: "inventory", Limit: limit(WorkflowUnlimitedRuns), ExpectedVersion: previous}
	got, err = org.WorkflowSetRunBudget(ctx, in)
	r.NoError(err)
	r.Equal(WorkflowRunBudget{Workflow: "inventory", Limit: -1, Version: version}, *got)

	calls := f.recorded()
	r.Len(calls, 2)
	r.Equal("/v1/workflows/"+testOID+"/budgets/set", calls[0].Path)
	r.JSONEq(`{"limit":"0","expected_version":"0"}`, calls[0].RawBody)
	r.JSONEq(`{"workflow":"inventory","limit":"-1","expected_version":"`+previous+`"}`, calls[1].RawBody)

	for name, bad := range map[string]WorkflowSetRunBudgetRequest{
		"no limit":      {ExpectedVersion: "0"},
		"below":         {Limit: limit(-2), ExpectedVersion: "0"},
		"above":         {Limit: limit(WorkflowMaxRunLimit + 1), ExpectedVersion: "0"},
		"no version":    {Limit: limit(1)},
		"short version": {Limit: limit(1), ExpectedVersion: "ab"},
		"workflow":      {Workflow: "Bad", Limit: limit(1), ExpectedVersion: "0"},
	} {
		_, err := org.WorkflowSetRunBudget(ctx, bad)
		r.ErrorIs(err, ErrWorkflowRequest, name)
	}
	r.Len(f.recorded(), 2, "nothing invalid is sent")

	sent := 2
	for name, c := range map[string]struct {
		status  int
		body    string
		code    string
		unknown bool
	}{
		"stale":            {409, `{"error":"conflict"}`, WorkflowErrConflict, false},
		"forbidden":        {403, `{"error":"forbidden"}`, WorkflowErrForbidden, false},
		"server error":     {500, `{"error":"unavailable"}`, WorkflowErrUnavailable, true},
		"gateway timeout":  {504, `timeout`, "", true},
		"other limit":      {200, `{"workflow":"inventory","limit":5,"version":"` + version + `"}`, "", true},
		"other workflow":   {200, `{"workflow":"","limit":-1,"version":"` + version + `"}`, "", true},
		"no version":       {200, `{"workflow":"inventory","limit":-1}`, "", true},
		"unset version":    {200, `{"workflow":"inventory","limit":-1,"version":"0"}`, "", true},
		"unreadable reply": {200, `{`, "", true},
	} {
		status, reply = c.status, c.body
		_, err := org.WorkflowSetRunBudget(ctx, in)
		r.Error(err, name)
		r.Equal(c.code, WorkflowErrorCode(err), name)
		r.Equal(c.unknown, IsWorkflowOutcomeUnknown(err), name)
		sent++
		r.Len(f.recorded(), sent, "%s: sent once", name)
	}
}

func TestWorkflowStartOverRunBudget(t *testing.T) {
	r := require.New(t)
	refusal := func(workflowCall) (int, string) { return http.StatusConflict, `{"error":"run_budget_exceeded"}` }
	f, org := setupWorkflowsAPI(t, refusal)
	receipt, err := org.WorkflowStartRun(context.Background(), WorkflowStartRunRequest{Workflow: "inventory", IdempotencyKey: "k-1"})
	r.Nil(receipt)
	r.Equal(WorkflowErrRunBudgetExceeded, WorkflowErrorCode(err))
	r.ErrorContains(err, "HTTP 409")
	r.False(IsWorkflowOutcomeUnknown(err))
	r.Len(f.recorded(), 1, "a refused start is not retried")

	srv, hits := webhookServer(t, http.StatusConflict, `{"error":"run_budget_exceeded"}`)
	_, err = WorkflowSendWebhook(context.Background(), WorkflowWebhookRequest{
		BaseURL: srv.URL, OID: testOID, Workflow: "inventory", ID: "d-1", Secret: []byte(strings.Repeat("s", 32)), Body: []byte(`{}`),
	})
	r.Equal(WorkflowErrRunBudgetExceeded, WorkflowErrorCode(err))
	r.False(IsWorkflowOutcomeUnknown(err))
	r.Len(*hits, 1)
}
