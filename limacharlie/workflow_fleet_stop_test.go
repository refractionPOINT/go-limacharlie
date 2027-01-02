package limacharlie

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

const (
	testStopID  = "00000000-0000-4000-8000-0000000000bb"
	testGroupID = "00000000-0000-4000-8000-0000000000aa"
)

// testFleetGateway answers with one reply after the other, and keeps the paths
// and bodies it was sent.
type testFleetGateway struct {
	replies []any // a status or a body
	paths   []string
	sent    []Dict
}

func (g *testFleetGateway) org(t *testing.T) *Organization {
	return workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var body map[string]any
		require.NoError(t, json.Unmarshal(raw, &body))
		g.paths, g.sent = append(g.paths, r.URL.Path), append(g.sent, body)
		require.NotEmpty(t, g.replies, "one request too many")
		reply := g.replies[0]
		g.replies = g.replies[1:]
		if status, ok := reply.(int); ok {
			return workflowResponse(status, Dict{"error_code": "x", "retryable": false})
		}
		return workflowResponse(200, reply)
	})
}

func testAttention(kind string, n int, at uint64) WorkflowFleetAttentionItem {
	return WorkflowFleetAttentionItem{Name: "Tenant", AttentionItem: wf.AttentionItem{
		OID: workflowTestOID(n), Kind: kind, Workflow: "contain", RunID: oldArtifact, ReleaseSHA256: newArtifact, State: "failed", AtMS: at,
	}}
}

func testAttentionPage(first bool, cursor string, items ...WorkflowFleetAttentionItem) WorkflowFleetAttentionPage {
	p := WorkflowFleetAttentionPage{Items: append([]WorkflowFleetAttentionItem{}, items...), Unknown: []WorkflowFleetUnknownOrg{}, SinceMS: 1000, AsOfMS: 2000, Cursor: cursor}
	if first {
		failed, none := uint64(3), uint64(0)
		p.Totals = &WorkflowFleetAttentionTotals{Failed: &failed, Waiting: &none, Unclear: &none, AtLeast: true}
		p.Orgs = []WorkflowFleetAttentionOrg{{Name: "Tenant", AttentionCounts: wf.AttentionCounts{OID: workflowTestOID(1), Failed: &failed, Waiting: &none, Unclear: &none, AtLeast: true}}}
	}
	return p
}

// testReach is what a first page says of the orgs that it is about.
func testReach(asked, count uint64, refused ...string) WorkflowFleetReach {
	return WorkflowFleetReach{Asked: &asked, NotAllowed: refused, NotAllowedCount: count}
}

func testStopChange(n int, isolated bool) WorkflowFleetStopChange {
	return WorkflowFleetStopChange{OID: workflowTestOID(n), Name: "Tenant", TopRunID: newArtifact, Change: wf.RunChange{
		ChangeID: "c1", RunID: oldArtifact, Workflow: "contain", At: wf.Occurrence{StepID: "act", Path: []wf.PathItem{}, Attempt: 1},
		Operation: "sensor.isolate@1", State: "applied", SentMS: 5, HostIsolated: isolated,
	}}
}

func testStopChanges(first bool, cursor string, items ...WorkflowFleetStopChange) WorkflowFleetStopChangesPage {
	p := WorkflowFleetStopChangesPage{Items: append([]WorkflowFleetStopChange{}, items...), Unknown: []WorkflowFleetUnknownOrg{}, Cursor: cursor}
	if first {
		p.Totals = &WorkflowFleetStopChangeTotals{Runs: 1, HostsIsolated: 1, Changes: 2, Ending: true}
		p.Orgs = []WorkflowFleetStopChangeOrg{{Name: "Tenant", StopChangeCounts: wf.StopChangeCounts{OID: workflowTestOID(1), Runs: 1, HostsIsolated: 1, Changes: 2, Ending: true}}}
		p.WorkflowFleetReach = testReach(2, 1, workflowTestOID(9))
	}
	return p
}

// asDict is v as the service writes it: a first page always has its lists.
func asDict(t *testing.T, v any) Dict {
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	var out Dict
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func TestWorkflowFleetAttention(t *testing.T) {
	first := testAttentionPage(true, "c1", testAttention("failed", 2, 1500), testAttention("failed", 1, 1400), testAttention("waiting", 1, 9000))
	first.Items[0].About = &wf.RunAbout{Subject: "Isolate ws-14", SubjectFrom: "workflow", Sensor: &wf.RunSensor{Sid: testOID, Hostname: "ws-14", From: "event"}}
	second := testAttentionPage(false, "")
	g := &testFleetGateway{replies: []any{later(t, first, "", "items"), second}}
	var got []WorkflowFleetAttentionPage
	in := WorkflowFleetAttentionRequest{Workflow: "contain", GroupID: testGroupID, Limit: 10}
	require.NoError(t, g.org(t).WorkflowFleetAttentionPages(t.Context(), in, 5, func(p *WorkflowFleetAttentionPage) error {
		got = append(got, *p)
		return nil
	}))
	require.Equal(t, []WorkflowFleetAttentionPage{first, second}, got)
	// The cursor belongs to the fields as they were sent.
	sent := Dict{"workflow": "contain", "group_id": testGroupID, "limit": 10.}
	next := maps.Clone(sent)
	next["cursor"] = "c1"
	require.Equal(t, []Dict{sent, next}, g.sent)
	require.True(t, strings.HasSuffix(g.paths[0], "/workflows-fleet/attention"))

	for name, in := range map[string]WorkflowFleetAttentionRequest{
		"kind": {Kinds: []string{"slow"}}, "kind twice": {Kinds: []string{"failed", "failed"}}, "workflow": {Workflow: "A"},
		"limit": {Limit: 501}, "org": {OIDs: []string{"x"}}, "cursor": {Cursor: "a b"}, "time": {SinceMS: 1 << 60},
		"order": {Order: "oldest"}, "order of all": {Order: WorkflowFleetEndsFirst}, "counted": {CountKinds: []string{"slow"}},
		"order of two":   {Order: WorkflowFleetEndsFirst, Kinds: []string{"waiting", "failed"}},
		"longest of all": {Order: WorkflowFleetLongestWait}, "longest of others": {Order: WorkflowFleetLongestWait, Kinds: []string{"waiting"}},
		"by workflow": {ByWorkflow: true, Kinds: []string{"waiting"}},
	} {
		_, err := g.org(t).WorkflowFleetAttention(t.Context(), in)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}
	oid := workflowTestOID(1)
	for name, change := range map[string]func(Dict){
		"order":        func(d Dict) { d["items"] = []any{d["items"].([]any)[1], d["items"].([]any)[0]} },
		"another org":  func(d Dict) { d["items"].([]any)[0].(map[string]any)["oid"] = workflowTestOID(3) },
		"kind":         func(d Dict) { d["items"].([]any)[1].(map[string]any)["kind"] = "slow" },
		"a run":        func(d Dict) { d["items"].([]any)[0].(map[string]any)["run_id"] = "r" },
		"no totals":    func(d Dict) { delete(d, "totals") },
		"half totals":  func(d Dict) { delete(d["totals"].(map[string]any), "unclear") },
		"no orgs":      func(d Dict) { delete(d, "orgs") },
		"nameless org": func(d Dict) { delete(d["orgs"].([]any)[0].(map[string]any), "oid") },
		"half an org":  func(d Dict) { delete(d["orgs"].([]any)[0].(map[string]any), "unclear") },
		"no unknown":   func(d Dict) { delete(d, "unknown") },
		"no items":     func(d Dict) { delete(d, "items") },
		"unknown org":  func(d Dict) { d["unknown"] = []Dict{{"oid": workflowTestOID(3), "reason": "SITE_UNAVAILABLE"}} },
		"bad reason":   func(d Dict) { d["unknown"] = []Dict{{"oid": oid, "reason": "a b"}} },
		"no time":      func(d Dict) { delete(d, "since_ms") },
		"a bad cursor": func(d Dict) { d["cursor"] = "a b" },
	} {
		page := asDict(t, testAttentionPage(true, "c1", testAttention("failed", 1, 1500), testAttention("waiting", 1, 1400)))
		in := WorkflowFleetAttentionRequest{OIDs: []string{oid}}
		_, err := (&testFleetGateway{replies: []any{page}}).org(t).WorkflowFleetAttention(t.Context(), in)
		require.NoError(t, err)
		change(page)
		_, err = (&testFleetGateway{replies: []any{page}}).org(t).WorkflowFleetAttention(t.Context(), in)
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
	}
}

// The options put the most urgent rows first, and a kind that nobody counted
// has no number.
func TestWorkflowFleetAttentionOptions(t *testing.T) {
	ask := func(in WorkflowFleetAttentionRequest, page any) (*WorkflowFleetAttentionPage, Dict, error) {
		g := &testFleetGateway{replies: []any{page}}
		out, err := g.org(t).WorkflowFleetAttention(t.Context(), in)
		require.Len(t, g.sent, 1)
		return out, g.sent[0], err
	}
	wait := func(n int, at, ends uint64) WorkflowFleetAttentionItem {
		row := testAttention("waiting", n, at)
		row.ExpiresAtMS = ends
		return row
	}
	waits := testAttentionPage(true, "", wait(2, 10, 100), wait(1, 20, 200))
	waits.Unknown = []WorkflowFleetUnknownOrg{{OID: workflowTestOID(3), Reason: "NOT_SUPPORTED"}}
	waits.Incomplete = []WorkflowFleetNamedOrg{{OID: workflowTestOID(1), Name: "Tenant"}}
	in := WorkflowFleetAttentionRequest{Order: WorkflowFleetEndsFirst, Kinds: []string{"waiting"}}
	page, sent, err := ask(in, waits)
	require.NoError(t, err)
	require.Equal(t, &waits, page)
	require.Equal(t, Dict{"order": "ends_first", "kinds": []any{"waiting"}}, sent)
	waits.Items[0], waits.Items[1] = waits.Items[1], waits.Items[0]
	_, _, err = ask(in, waits)
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))
	// A wait without an end has no place in this order.
	waits.Items = []WorkflowFleetAttentionItem{wait(2, 10, 0)}
	_, _, err = ask(in, waits)
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))
	in.OIDs = []string{workflowTestOID(2), workflowTestOID(3)}
	alone := testAttentionPage(false, "", wait(2, 10, 100))
	in.Cursor = "c1"
	_, _, err = ask(in, alone)
	require.NoError(t, err)
	alone.Incomplete = []WorkflowFleetNamedOrg{{OID: workflowTestOID(1)}}
	_, _, err = ask(in, alone)
	require.Equal(t, "invalid_response", WorkflowErrorCode(err), "an org that nobody asked for")

	group := func(n int, at, runs uint64) WorkflowFleetAttentionItem {
		row := testAttention("failed", n, at)
		row.Runs = runs
		return row
	}
	rows := uint64(2)
	in = WorkflowFleetAttentionRequest{ByWorkflow: true, Kinds: []string{"failed"}}
	groups := testAttentionPage(true, "", group(2, 20, 100), group(1, 10, 1))
	groups.Items[0].RunsAtLeast, groups.Totals.Workflows = true, &rows
	groups.Items[0].Reason, groups.Items[0].FailedAt = "http_refused", &wf.FailedAt{StepID: "isolate", Use: "http.send@1"}
	// What the runs wait for, of an org and of all.
	groups.Totals.WaitingFor = &wf.AttentionWaits{Approval: 2, ApprovalOnCaller: 1, ApprovalOnOthers: 1}
	groups.Totals.UnclearWaitingFor = &wf.AttentionWaits{Approval: 1, ApprovalOnCaller: 1, Answer: 1}
	groups.Orgs[0].WaitingFor, groups.Orgs[0].UnclearWaitingFor = groups.Totals.WaitingFor, groups.Totals.UnclearWaitingFor
	page, _, err = ask(in, groups)
	require.NoError(t, err)
	require.Equal(t, &groups, page)
	for name, items := range map[string][]WorkflowFleetAttentionItem{
		"no number": {group(2, 20, 0)}, "one workflow twice": {group(2, 20, 1), group(2, 10, 1)},
	} {
		_, _, err = ask(in, testAttentionPage(true, "", items...))
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
	}

	// Runs that wait for a sandbox come only when they are asked for, after the others.
	in = WorkflowFleetAttentionRequest{Kinds: []string{"waiting", "waiting_for_sandbox"}, CountKinds: []string{"waiting_for_sandbox"}}
	sandbox := testAttentionPage(true, "", testAttention("waiting", 2, 10), testAttention("waiting_for_sandbox", 1, 20), testAttention("waiting_for_sandbox", 2, 10))
	sandbox.Totals = &WorkflowFleetAttentionTotals{WaitingForSandbox: &rows}
	sandbox.Orgs = []WorkflowFleetAttentionOrg{{AttentionCounts: wf.AttentionCounts{OID: workflowTestOID(1), WaitingForSandbox: &rows}}}
	sandbox.Incomplete = []WorkflowFleetNamedOrg{{OID: workflowTestOID(1)}}
	page, sent, err = ask(in, sandbox)
	require.NoError(t, err)
	require.Equal(t, &sandbox, page)
	require.Equal(t, Dict{"kinds": []any{"waiting", "waiting_for_sandbox"}, "count_kinds": []any{"waiting_for_sandbox"}}, sent)
	for name, change := range map[string]func(Dict){
		"totals": func(d Dict) { delete(d["totals"].(map[string]any), "waiting_for_sandbox") },
		"an org": func(d Dict) { delete(d["orgs"].([]any)[0].(map[string]any), "waiting_for_sandbox") },
	} {
		half := asDict(t, sandbox)
		change(half)
		_, _, err = ask(in, half)
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), "no number in %s", name)
	}
	sandbox.Items[0], sandbox.Items[1] = sandbox.Items[1], sandbox.Items[0]
	_, _, err = ask(in, sandbox)
	require.Equal(t, "invalid_response", WorkflowErrorCode(err), "the order of the kinds")
	in = WorkflowFleetAttentionRequest{Order: WorkflowFleetLongestWait, Kinds: []string{"waiting_for_sandbox"}, CountKinds: []string{}}
	longest := testAttentionPage(true, "", testAttention("waiting_for_sandbox", 2, 10), testAttention("waiting_for_sandbox", 1, 20))
	page, sent, err = ask(in, longest)
	require.NoError(t, err)
	require.Equal(t, &longest, page)
	require.Equal(t, Dict{"order": "longest_wait", "kinds": []any{"waiting_for_sandbox"}, "count_kinds": []any{}}, sent)
	longest.Items[0], longest.Items[1] = longest.Items[1], longest.Items[0]
	_, _, err = ask(in, longest)
	require.Equal(t, "invalid_response", WorkflowErrorCode(err), "the longest wait is not first")
	_, _, err = ask(WorkflowFleetAttentionRequest{}, testAttentionPage(true, "", testAttention("waiting_for_sandbox", 1, 20)))
	require.Equal(t, "invalid_response", WorkflowErrorCode(err), "a kind that nobody asked for")

	// Workflows whose alerts wait to start a run have none. Their order is by the hash of the name.
	over := func(n int, workflow string) WorkflowFleetAttentionItem {
		return WorkflowFleetAttentionItem{Name: "Tenant", AttentionItem: wf.AttentionItem{
			OID: workflowTestOID(n), Kind: "start_limit", Workflow: workflow, AtMS: 10,
			Limits: []wf.StartsWaitingForLimit{{Limit: "max_starts_per_hour", Waiting: 7, SinceMS: 10, ExpiredLastHour: 2}},
		}}
	}
	in = WorkflowFleetAttentionRequest{Kinds: []string{"start_limit"}, CountKinds: []string{"start_limit"}}
	// The SHA-256 begins with 0f916789 of triage, 310ff200 of close, dd9245cc of contain.
	limits := testAttentionPage(true, "", over(1, "triage"), over(1, "close"), over(1, "contain"))
	// Every cause at once, and the two that the organization can have too.
	limits.Items[1].Limits = []wf.StartsWaitingForLimit{
		{Limit: "max_starts_per_hour", Scope: "workflow", Waiting: 1, SinceMS: 10},
		{Limit: "max_starts_per_hour", Scope: "organization", Waiting: 1, SinceMS: 10},
		{Limit: "max_events_per_hour", Waiting: 1, SinceMS: 10}, {Limit: "max_events_per_source_hour", Waiting: 1, SinceMS: 10, Sources: 2},
		{Limit: "start_pace", Waiting: 1, SinceMS: 10}, {Limit: "max_active", ExpiredLastHour: 1}, {Limit: "queue_full", ExpiredLastHour: 1},
		{Limit: "run_budget", Scope: "workflow", ExpiredLastHour: 1}, {Limit: "run_budget", Scope: "organization", ExpiredLastHour: 1},
		{Limit: "platform_delay", ExpiredLastHour: 1},
		{Limit: "stopped", ExpiredLastHour: 1, LastLostMS: 9}, {Limit: "paused", ExpiredLastHour: 1, LastLostMS: 9},
		{Limit: "review", Waiting: 10_000, SinceMS: 10},
	}
	lost := uint64(1)
	limits.Totals = &WorkflowFleetAttentionTotals{StartLimit: &rows, StartLimitLost: &lost}
	limits.Orgs = []WorkflowFleetAttentionOrg{{AttentionCounts: wf.AttentionCounts{OID: workflowTestOID(1), StartLimit: &rows, StartLimitLost: &lost}}}
	page, sent, err = ask(in, limits)
	require.NoError(t, err)
	require.Equal(t, &limits, page)
	require.Equal(t, Dict{"kinds": []any{"start_limit"}, "count_kinds": []any{"start_limit"}}, sent)
	for name, change := range map[string]func(Dict){
		"no limits":     func(d Dict) { delete(d["items"].([]any)[0].(map[string]any), "limits") },
		"a run":         func(d Dict) { d["items"].([]any)[0].(map[string]any)["run_id"] = oldArtifact },
		"a release":     func(d Dict) { d["items"].([]any)[0].(map[string]any)["release_sha256"] = oldArtifact },
		"a state":       func(d Dict) { d["items"].([]any)[0].(map[string]any)["state"] = "running" },
		"another order": func(d Dict) { i := d["items"].([]any); i[0], i[1] = i[1], i[0] },
	} {
		wrong := asDict(t, limits)
		change(wrong)
		_, _, err = ask(in, wrong)
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
	}
	_, _, err = ask(WorkflowFleetAttentionRequest{}, testAttentionPage(true, "", over(1, "triage")))
	require.Equal(t, "invalid_response", WorkflowErrorCode(err), "a waiting limit that nobody asked for")

	// So have workflows that a rule could not start. They come after those that wait.
	fault := func(n int, workflow string) WorkflowFleetAttentionItem {
		row := over(n, workflow)
		row.Kind, row.Limits = "rule_fault", nil
		row.RuleFaults = []wf.RuleFault{{Reason: "input_missing", LastHour: "12", LastMS: 20, Rule: "general.to-triage", Inputs: []string{"host"}}, {Reason: "a_later_reason", LastHour: "1", LastMS: 10}}
		return row
	}
	in = WorkflowFleetAttentionRequest{Kinds: []string{"rule_fault", "start_limit"}, CountKinds: []string{"rule_fault"}}
	faults := testAttentionPage(true, "", over(1, "contain"), fault(1, "triage"), fault(1, "contain"))
	faults.Totals = &WorkflowFleetAttentionTotals{RuleFault: &rows}
	faults.Orgs = []WorkflowFleetAttentionOrg{{AttentionCounts: wf.AttentionCounts{OID: workflowTestOID(1), RuleFault: &rows}}}
	page, sent, err = ask(in, faults)
	require.NoError(t, err)
	require.Equal(t, &faults, page)
	require.Equal(t, Dict{"kinds": []any{"rule_fault", "start_limit"}, "count_kinds": []any{"rule_fault"}}, sent)
	for name, change := range map[string]func(Dict){
		"no reasons":    func(d Dict) { delete(d["items"].([]any)[1].(map[string]any), "rule_faults") },
		"a run":         func(d Dict) { d["items"].([]any)[1].(map[string]any)["run_id"] = oldArtifact },
		"another order": func(d Dict) { i := d["items"].([]any); i[0], i[1] = i[1], i[0] },
		"by the name":   func(d Dict) { i := d["items"].([]any); i[1], i[2] = i[2], i[1] },
		"no number":     func(d Dict) { delete(d["totals"].(map[string]any), "rule_fault") },
	} {
		wrong := asDict(t, faults)
		change(wrong)
		_, _, err = ask(in, wrong)
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
	}
	for _, field := range []string{"run_id", "release_sha256", "state"} {
		noRun := asDict(t, testAttentionPage(true, "", testAttention("failed", 1, 20)))
		delete(noRun["items"].([]any)[0].(map[string]any), field)
		_, _, err = ask(WorkflowFleetAttentionRequest{}, noRun)
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), "a failed run without its %s", field)
	}

	// Nil counts the first three kinds, and an empty list none.
	in = WorkflowFleetAttentionRequest{CountKinds: []string{"waiting"}}
	some := testAttentionPage(true, "")
	some.Totals.Failed, some.Totals.Unclear, some.Orgs[0].Failed, some.Orgs[0].Unclear = nil, nil, nil, nil
	page, sent, err = ask(in, some)
	require.NoError(t, err)
	require.Nil(t, page.Totals.Failed)
	require.Equal(t, Dict{"count_kinds": []any{"waiting"}}, sent)
	_, sent, err = ask(WorkflowFleetAttentionRequest{}, some)
	require.Equal(t, "invalid_response", WorkflowErrorCode(err), "a kind that was asked for has no number")
	require.Empty(t, sent)
	page, sent, err = ask(WorkflowFleetAttentionRequest{CountKinds: []string{}}, testAttentionPage(false, ""))
	require.NoError(t, err)
	require.Nil(t, page.Totals)
	require.Equal(t, Dict{"count_kinds": []any{}}, sent)
}

// The next page starts after the rows of an org that did not answer, so the
// same page is asked for again first.
func TestWorkflowFleetPagesAskAgain(t *testing.T) {
	defer func(w []time.Duration) { workflowFleetPageWaits = w }(workflowFleetPageWaits)
	workflowFleetPageWaits = []time.Duration{0, 0, 0}
	silent := func(p WorkflowFleetAttentionPage, orgs ...int) WorkflowFleetAttentionPage {
		for _, n := range orgs {
			p.Unknown = append(p.Unknown, WorkflowFleetUnknownOrg{OID: workflowTestOID(n), Reason: "SITE_UNAVAILABLE"})
		}
		return p
	}
	walk := func(ctx context.Context, max int, replies ...any) (pages []WorkflowFleetAttentionPage, cursors []any, err error) {
		g := &testFleetGateway{replies: replies}
		err = g.org(t).WorkflowFleetAttentionPages(ctx, WorkflowFleetAttentionRequest{}, max, func(p *WorkflowFleetAttentionPage) error {
			pages = append(pages, *p)
			return nil
		})
		for _, body := range g.sent {
			cursors = append(cursors, body["cursor"])
		}
		return pages, cursors, err
	}
	one, last := testAttentionPage(true, "c1"), testAttentionPage(false, "")
	pages, cursors, err := walk(t.Context(), 5, one, silent(testAttentionPage(false, "c2"), 2), testAttentionPage(false, "c3", testAttention("waiting", 2, 5)), last)
	require.NoError(t, err)
	require.Equal(t, []any{nil, "c1", "c1", "c3"}, cursors)
	require.Len(t, pages[1].Items, 1)

	// One that stays silent is waited for once in the walk, and is in Unknown.
	pages, cursors, err = walk(t.Context(), 5, silent(one, 2), silent(one, 2), silent(one, 2), silent(one, 2), silent(last, 2))
	require.NoError(t, err)
	require.Equal(t, []any{nil, nil, nil, nil, "c1"}, cursors)
	require.Len(t, pages[0].Unknown, 1)

	// A region that cannot answer is not asked again.
	closed := testAttentionPage(true, "")
	closed.Unknown = []WorkflowFleetUnknownOrg{{OID: workflowTestOID(2), Reason: "NOT_OPEN"}, {OID: workflowTestOID(3), Reason: "NOT_SUPPORTED"}}
	pages, cursors, err = walk(t.Context(), 5, closed)
	require.NoError(t, err)
	require.Equal(t, []any{nil}, cursors)
	require.Equal(t, closed.Unknown, pages[0].Unknown)

	// The page that is there stays when the next request fails, or ctx ends.
	pages, _, err = walk(t.Context(), 1, silent(one, 2), 500)
	require.ErrorIs(t, err, ErrWorkflowIncomplete)
	require.Len(t, pages, 1)
	workflowFleetPageWaits = []time.Duration{time.Hour}
	ctx, cancel := context.WithCancel(t.Context())
	g := &testFleetGateway{replies: []any{silent(testAttentionPage(true, ""), 2)}}
	org := g.org(t)
	reply := org.client.httpClient.Transport
	org.client.httpClient.Transport = workflowRoundTrip(func(r *http.Request) (*http.Response, error) {
		defer time.AfterFunc(0, cancel)
		return reply.RoundTrip(r)
	})
	visited := 0
	require.NoError(t, org.WorkflowFleetAttentionPages(ctx, WorkflowFleetAttentionRequest{}, 1, func(*WorkflowFleetAttentionPage) error { visited++; return nil }))
	require.Equal(t, 1, visited)
}

func TestWorkflowFleetStopAndLift(t *testing.T) {
	result := func(n int, result, reason string) WorkflowFleetStopResult {
		return WorkflowFleetStopResult{Name: "Tenant", FleetStopResult: wf.FleetStopResult{OID: workflowTestOID(n), Result: result, Reason: reason}}
	}
	held := result(2, "already_stopped", "")
	held.Stop = &wf.Stop{StopID: testOID, Scope: "everything", By: "user:a", Reason: "audit", AtMS: 5}
	ends := result(1, "stopped", "")
	runs := uint64(3)
	ends.Runs, ends.RunsAtLeast = &runs, true
	page := WorkflowFleetStopPage{StopID: testStopID, Results: []WorkflowFleetStopResult{ends, held, result(3, "unknown", ""), result(4, "unknown", "KEY_REUSED"), result(5, "not_allowed", ""), result(6, "unknown", "NOT_OPEN"), result(7, "unknown", "NOT_SUPPORTED"), result(8, "unknown", "SITE_UNAVAILABLE"), result(9, "unknown", "SOMETHING_NEW"), result(10, "unknown", "CAPACITY_BUSY")}, Cursor: "c1"}
	lifted := WorkflowFleetStopPage{StopID: testStopID, Results: []WorkflowFleetStopResult{result(1, "lifted", ""), result(2, "not_stopped", ""), result(3, "other_stop", "")}}
	g := &testFleetGateway{replies: []any{page, lifted}}
	in := WorkflowFleetStopRequest{StopID: testStopID, Target: WorkflowFleetTarget{Workflow: "contain"}, Reason: "It tags the wrong hosts.", GroupID: testGroupID, DryRun: true, Limit: 10}
	got, err := g.org(t).WorkflowFleetStop(t.Context(), in)
	require.NoError(t, err)
	require.Equal(t, page, *got)
	require.Equal(t, Dict{"action": "stop", "stop_id": testStopID, "workflow": "contain", "reason": in.Reason, "group_id": testGroupID, "dry_run": true, "limit": 10.}, g.sent[0])
	var maybe []bool
	for _, row := range got.Results {
		maybe = append(maybe, row.MaybeDone())
	}
	require.Equal(t, []bool{false, false, true, false, false, false, false, true, true, false}, maybe)

	_, err = g.org(t).WorkflowFleetLift(t.Context(), WorkflowFleetLiftRequest{StopID: testStopID, Reason: "Fixed.", GroupID: testGroupID, Cursor: "c0"})
	require.NoError(t, err)
	require.Equal(t, "lift", g.sent[1]["action"])
	// What a lift answers says nothing about a stop, and the other way round. A
	// result of a later service is there, as one that maybe worked.
	for _, row := range []struct{ stop, lift string }{{"not_stopped", "stopped"}, {"other_stop", "already_stopped"}, {"later", "later"}} {
		reply := func(answer string) *Organization {
			return (&testFleetGateway{replies: []any{WorkflowFleetStopPage{StopID: testStopID, Results: []WorkflowFleetStopResult{result(1, answer, "")}}}}).org(t)
		}
		ask := in
		ask.DryRun = false
		stopped, err := reply(row.stop).WorkflowFleetStop(t.Context(), ask)
		ended, liftErr := reply(row.lift).WorkflowFleetLift(t.Context(), WorkflowFleetLiftRequest{StopID: testStopID, Reason: "Fixed.", GroupID: testGroupID})
		if row.stop == "later" {
			require.NoError(t, err)
			require.NoError(t, liftErr)
			require.True(t, stopped.Results[0].MaybeDone() && ended.Results[0].MaybeDone())
			continue
		}
		for _, err := range []error{err, liftErr} {
			var refusal *WorkflowError
			require.ErrorAs(t, err, &refusal, row)
			require.True(t, refusal.Unknown, row)
		}
	}
	require.NotContains(t, g.sent[1], "scope")
	require.True(t, strings.HasSuffix(g.paths[1], "/workflows-fleet/stops"))

	for name, change := range map[string]func(*WorkflowFleetStopRequest){
		"no target":    func(r *WorkflowFleetStopRequest) { r.Target = WorkflowFleetTarget{} },
		"two targets":  func(r *WorkflowFleetStopRequest) { r.Target.Everything = true },
		"a version":    func(r *WorkflowFleetStopRequest) { r.Target = WorkflowFleetTarget{PackageSHA256: "x"} },
		"no stop ID":   func(r *WorkflowFleetStopRequest) { r.StopID = "" },
		"no reason":    func(r *WorkflowFleetStopRequest) { r.Reason = "" },
		"two lines":    func(r *WorkflowFleetStopRequest) { r.Reason = "a\nb" },
		"a long one":   func(r *WorkflowFleetStopRequest) { r.Reason = strings.Repeat("é", 501) },
		"no orgs":      func(r *WorkflowFleetStopRequest) { r.GroupID = "" },
		"limit":        func(r *WorkflowFleetStopRequest) { r.Limit = 2049 },
		"an org twice": func(r *WorkflowFleetStopRequest) { r.OIDs = []string{testOID, testOID} },
	} {
		bad := in
		change(&bad)
		_, err := g.org(t).WorkflowFleetStop(t.Context(), bad)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}

	// An answer that cannot be read leaves open whether the stop was made.
	for name, change := range map[string]func(Dict){
		"another stop": func(d Dict) { d["stop_id"] = testOID },
		"order":        func(d Dict) { d["results"].([]any)[0].(map[string]any)["oid"] = workflowTestOID(3) },
		"no results":   func(d Dict) { delete(d, "results") },
		"no result":    func(d Dict) { delete(d["results"].([]any)[0].(map[string]any), "result") },
		"an org twice": func(d Dict) { d["results"].([]any)[4].(map[string]any)["oid"] = workflowTestOID(6) },
		"another org":  func(d Dict) { d["results"].([]any)[9].(map[string]any)["oid"] = workflowTestOID(12) },
	} {
		for _, dry := range []bool{true, false} {
			reply := asDict(t, page)
			change(reply)
			ask := in
			ask.GroupID, ask.DryRun = "", dry
			for n := 1; n <= 11; n++ {
				ask.OIDs = append(ask.OIDs, workflowTestOID(n))
			}
			_, err := (&testFleetGateway{replies: []any{reply}}).org(t).WorkflowFleetStop(t.Context(), ask)
			var refusal *WorkflowError
			require.ErrorAs(t, err, &refusal, name)
			require.Equal(t, "invalid_response", refusal.Code, name)
			require.Equal(t, !dry, refusal.Unknown, name)
		}
	}
}

func TestWorkflowFleetStopChanges(t *testing.T) {
	first := testStopChanges(true, "c1", testStopChange(1, true), testStopChange(3, true), testStopChange(1, false))
	second := testStopChanges(false, "", testStopChange(1, false), testStopChange(2, false))
	g := &testFleetGateway{replies: []any{later(t, first, "", "items"), second, first, first}}
	var got []WorkflowFleetStopChangesPage
	in := WorkflowFleetStopChangesRequest{StopID: testStopID, GroupID: testGroupID}
	require.NoError(t, g.org(t).WorkflowFleetStopChangesPages(t.Context(), in, 5, func(p *WorkflowFleetStopChangesPage) error {
		got = append(got, *p)
		return nil
	}))
	require.Equal(t, []WorkflowFleetStopChangesPage{first, second}, got)
	require.Equal(t, []Dict{{"stop_id": testStopID, "group_id": testGroupID}, {"stop_id": testStopID, "group_id": testGroupID, "cursor": "c1"}}, g.sent)
	require.True(t, strings.HasSuffix(g.paths[0], "/workflows-fleet/stop-changes"))
	for _, target := range []WorkflowFleetTarget{{Everything: true}, {PackageSHA256: oldArtifact}} {
		_, err := g.org(t).WorkflowFleetStopChanges(t.Context(), WorkflowFleetStopChangesRequest{Target: target, GroupID: testGroupID})
		require.NoError(t, err)
	}
	require.Equal(t, "everything", g.sent[2]["scope"])
	require.Equal(t, oldArtifact, g.sent[3]["package_sha256"])

	for name, in := range map[string]WorkflowFleetStopChangesRequest{
		"nothing": {GroupID: testGroupID}, "both": {StopID: testStopID, Target: WorkflowFleetTarget{Everything: true}, GroupID: testGroupID},
		"no orgs": {StopID: testStopID}, "a stop": {StopID: "x", GroupID: testGroupID}, "limit": {StopID: testStopID, GroupID: testGroupID, Limit: 501},
	} {
		_, err := g.org(t).WorkflowFleetStopChanges(t.Context(), in)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}
	for name, change := range map[string]func(Dict){
		"isolated last":  func(d Dict) { d["items"] = []any{d["items"].([]any)[2], d["items"].([]any)[0]} },
		"no not_allowed": func(d Dict) { delete(d, "not_allowed") },
		"no ending":      func(d Dict) { delete(d["totals"].(map[string]any), "ending") },
		"no change":      func(d Dict) { delete(d["items"].([]any)[0].(map[string]any), "change") },
		"half a change":  func(d Dict) { delete(d["items"].([]any)[0].(map[string]any)["change"].(map[string]any), "operation") },
		"no run":         func(d Dict) { delete(d["items"].([]any)[0].(map[string]any), "top_run_id") },
		"half an org":    func(d Dict) { delete(d["orgs"].([]any)[0].(map[string]any), "hosts_isolated") },
		"a refused org":  func(d Dict) { d["not_allowed"] = []string{workflowTestOID(8)} },
	} {
		ask := WorkflowFleetStopChangesRequest{StopID: testStopID, OIDs: []string{workflowTestOID(1), workflowTestOID(3), workflowTestOID(9)}}
		page := asDict(t, first)
		_, err := (&testFleetGateway{replies: []any{page}}).org(t).WorkflowFleetStopChanges(t.Context(), ask)
		require.NoError(t, err)
		change(page)
		_, err = (&testFleetGateway{replies: []any{page}}).org(t).WorkflowFleetStopChanges(t.Context(), ask)
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
	}
}

func TestWorkflowFleetStopStatus(t *testing.T) {
	stop := wf.Stop{StopID: testStopID, Scope: "workflow", Workflow: "contain", By: "u1", ByLabel: "ana@provider.example", Reason: "wrong hosts", AtMS: 1000}
	old := wf.Stop{StopID: testGroupID, Scope: "package", AtMS: 1000}
	first := WorkflowFleetStopStatusPage{WorkflowFleetReach: testReach(4, 1, workflowTestOID(9)), NotStopped: 1, Unknown: []WorkflowFleetUnknownOrg{}, Cursor: "c1", Items: []WorkflowFleetStopStatus{
		{Name: "Tenant", StopStatus: wf.StopStatus{OID: workflowTestOID(1), State: "stopped", Stop: &stop, Ending: true}},
		{StopStatus: wf.StopStatus{OID: workflowTestOID(3), State: "lifted", Stop: &old, Lifted: &wf.StopLift{AtMS: 2000}}},
	}}
	second := WorkflowFleetStopStatusPage{Items: []WorkflowFleetStopStatus{}, Unknown: []WorkflowFleetUnknownOrg{{OID: workflowTestOID(4), Reason: "ORG_NOT_IN_REGION"}}}
	g := &testFleetGateway{replies: []any{later(t, first, "", "items"), second}}
	var got []WorkflowFleetStopStatusPage
	require.NoError(t, g.org(t).WorkflowFleetStopStatusPages(t.Context(), WorkflowFleetStopStatusRequest{StopID: testStopID, Limit: 3}, 5, func(p *WorkflowFleetStopStatusPage) error {
		got = append(got, *p)
		return nil
	}))
	require.Equal(t, []WorkflowFleetStopStatusPage{first, second}, got)
	require.Equal(t, []Dict{{"stop_id": testStopID, "limit": 3.}, {"stop_id": testStopID, "limit": 3., "cursor": "c1"}}, g.sent)
	require.True(t, strings.HasSuffix(g.paths[0], "/workflows-fleet/stops/status"))

	for name, in := range map[string]WorkflowFleetStopStatusRequest{
		"no stop": {}, "a stop": {StopID: "x"}, "limit": {StopID: testStopID, Limit: 2049}, "org": {StopID: testStopID, OIDs: []string{"x"}},
	} {
		_, err := g.org(t).WorkflowFleetStopStatus(t.Context(), in)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}
	row := func(d Dict, i int) map[string]any { return d["items"].([]any)[i].(map[string]any) }
	for name, change := range map[string]func(Dict){
		"order":           func(d Dict) { d["items"] = []any{row(d, 1), row(d, 0)} },
		"no stop":         func(d Dict) { delete(row(d, 0), "stop") },
		"no lift":         func(d Dict) { delete(row(d, 1), "lifted") },
		"a lift":          func(d Dict) { row(d, 0)["lifted"] = Dict{"at_ms": 1} },
		"not stopped":     func(d Dict) { row(d, 0)["state"] = "not_stopped" },
		"no not_stopped":  func(d Dict) { delete(d, "not_stopped") },
		"no unknown":      func(d Dict) { delete(d, "unknown") },
		"no asked":        func(d Dict) { delete(d, "asked"); delete(d, "not_allowed_count") },
		"too many":        func(d Dict) { d["not_stopped"] = 3 },
		"the last page":   func(d Dict) { delete(d, "cursor") },
		"an org twice":    func(d Dict) { d["unknown"] = []any{Dict{"oid": workflowTestOID(1), "reason": "NOT_OPEN"}} },
		"another org":     func(d Dict) { row(d, 1)["oid"] = workflowTestOID(5) },
		"too few asked":   func(d Dict) { d["asked"] = 3 },
		"refused as well": func(d Dict) { d["not_allowed"] = []string{workflowTestOID(3)} },
		"a refused org":   func(d Dict) { d["not_allowed"] = []string{workflowTestOID(8)} },
	} {
		ask := WorkflowFleetStopStatusRequest{StopID: testStopID, Limit: 5, OIDs: []string{workflowTestOID(1), workflowTestOID(2), workflowTestOID(3), workflowTestOID(4), workflowTestOID(9)}}
		page := asDict(t, first)
		_, err := (&testFleetGateway{replies: []any{page}}).org(t).WorkflowFleetStopStatus(t.Context(), ask)
		require.NoError(t, err)
		change(page)
		_, err = (&testFleetGateway{replies: []any{page}}).org(t).WorkflowFleetStopStatus(t.Context(), ask)
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
	}

	// Of the orgs of a group, one page has at most as many as the limit.
	over := asDict(t, first)
	over["not_stopped"], over["asked"] = 4, 9
	for limit, code := range map[int]string{5: "invalid_response", 6: ""} {
		_, err := (&testFleetGateway{replies: []any{over}}).org(t).WorkflowFleetStopStatus(t.Context(), WorkflowFleetStopStatusRequest{StopID: testStopID, GroupID: testGroupID, Limit: limit})
		require.Equal(t, code, WorkflowErrorCode(err))
	}

	// A walk that is not about all of the orgs is no all-clear.
	empty := WorkflowFleetStopStatusPage{Items: []WorkflowFleetStopStatus{}, Unknown: []WorkflowFleetUnknownOrg{}}
	short := &testFleetGateway{replies: []any{first, empty, empty}}
	pages := 0
	count := func(*WorkflowFleetStopStatusPage) error { pages++; return nil }
	require.ErrorIs(t, short.org(t).WorkflowFleetStopStatusPages(t.Context(), WorkflowFleetStopStatusRequest{StopID: testStopID}, 5, count), ErrWorkflowIncomplete)
	require.Equal(t, 2, pages)
	require.NoError(t, short.org(t).WorkflowFleetStopStatusPages(t.Context(), WorkflowFleetStopStatusRequest{StopID: testStopID, Cursor: "c1"}, 5, count))
	require.ErrorIs(t, short.org(t).WorkflowFleetStopStatusPages(t.Context(), WorkflowFleetStopStatusRequest{StopID: testStopID}, 5, nil), ErrWorkflowRequest)

	// A later page cannot change how many were asked or refused.
	other := empty
	other.WorkflowFleetReach = testReach(0, 1, workflowTestOID(8))
	err := (&testFleetGateway{replies: []any{first, other}}).org(t).WorkflowFleetStopStatusPages(t.Context(), WorkflowFleetStopStatusRequest{StopID: testStopID}, 5, count)
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))

	// One that comes again, or was refused before, does not count for another.
	for _, oid := range []string{workflowTestOID(3), workflowTestOID(9)} {
		again := WorkflowFleetStopStatusPage{Items: []WorkflowFleetStopStatus{}, Unknown: []WorkflowFleetUnknownOrg{{OID: oid, Reason: "ORG_NOT_IN_REGION"}}}
		require.ErrorIs(t, (&testFleetGateway{replies: []any{first, again}}).org(t).WorkflowFleetStopStatusPages(t.Context(), WorkflowFleetStopStatusRequest{StopID: testStopID}, 5, count), ErrWorkflowIncomplete)
	}

	// Page by page the numbers fit, and yet the org that was named is not there.
	for n, want := range map[int]error{4: nil, 5: ErrWorkflowIncomplete} {
		all := asDict(t, first)
		all["not_stopped"], all["asked"] = 0, 3
		last := WorkflowFleetStopStatusPage{Items: []WorkflowFleetStopStatus{}, Unknown: []WorkflowFleetUnknownOrg{{OID: workflowTestOID(4), Reason: "ORG_NOT_IN_REGION"}}}
		require.ErrorIs(t, (&testFleetGateway{replies: []any{all, last}}).org(t).WorkflowFleetStopStatusPages(t.Context(), WorkflowFleetStopStatusRequest{
			StopID: testStopID, GroupID: testGroupID, OIDs: []string{workflowTestOID(n)},
		}, 5, count), want)
	}

	// Beside a group, an org that was named is one of those that were asked.
	last := asDict(t, first)
	delete(last, "cursor")
	last["not_stopped"], last["asked"] = 0, 2
	ask := WorkflowFleetStopStatusRequest{StopID: testStopID, GroupID: testGroupID, OIDs: []string{workflowTestOID(1)}}
	_, err = (&testFleetGateway{replies: []any{last}}).org(t).WorkflowFleetStopStatus(t.Context(), ask)
	require.NoError(t, err)
	ask.OIDs = []string{workflowTestOID(2)}
	_, err = (&testFleetGateway{replies: []any{last}}).org(t).WorkflowFleetStopStatus(t.Context(), ask)
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))
}

// With a user API key a fleet call has a token for all orgs, which cannot carry
// the permissions that the client is limited to. So a call is not sent when its
// answer can hold what the limit leaves out.
func TestWorkflowFleetPermissionLimits(t *testing.T) {
	calls := map[string]func(*Organization) error{
		"workflow_policy.get": func(org *Organization) error {
			_, err := org.WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
			return err
		},
		" workflow_policy.get": func(org *Organization) error {
			_, err := org.WorkflowFleetStopStatus(t.Context(), WorkflowFleetStopStatusRequest{StopID: testStopID})
			return err
		},
		"workflow_policy.get workflow.run.get": func(org *Organization) error {
			_, err := org.WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{Health: true})
			return err
		},
		"workflow.run.get": func(org *Organization) error {
			_, err := org.WorkflowFleetAttention(t.Context(), WorkflowFleetAttentionRequest{})
			return err
		},
		"workflow.run.get workflow.approve": func(org *Organization) error {
			_, err := org.WorkflowFleetStopChanges(t.Context(), WorkflowFleetStopChangesRequest{StopID: testStopID, GroupID: testGroupID})
			return err
		},
		"workflow.approve workflow.run.get": func(org *Organization) error {
			_, err := org.WorkflowFleetHeldActions(t.Context(), WorkflowFleetHeldActionsRequest{})
			return err
		},
		" workflow.run.get workflow.approve": func(org *Organization) error {
			_, err := org.WorkflowFleetDecideHeld(t.Context(), WorkflowFleetDecideHeldRequest{DecisionID: testStopID, Decision: WorkflowHeldDrop, Everything: true, GroupID: testGroupID, Reason: "Done."})
			return err
		},
		"workflow.revoke": func(org *Organization) error {
			_, err := org.WorkflowFleetLift(t.Context(), WorkflowFleetLiftRequest{StopID: testStopID, GroupID: testGroupID, Reason: "Fixed."})
			return err
		},
	}
	for list, call := range calls {
		needed := strings.Fields(list)
		sent := 0
		org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "jwt.invalid" {
				return workflowResponse(200, Dict{"jwt": "token"})
			}
			sent++
			return workflowResponse(500, "{}")
		})
		org.client.options.APIKey, org.client.options.UID, org.client.jwtURL = "key", "user", "https://jwt.invalid"
		org.client.options.Permissions = needed
		require.NotEqual(t, "denied", WorkflowErrorCode(call(org)), list)
		require.Equal(t, 1, sent, list)
		for _, without := range needed {
			org.client.options.Permissions = append(slices.DeleteFunc(slices.Clone(needed), func(p string) bool { return p == without }), "workflow.get")
			err := call(org)
			require.Equal(t, "denied", WorkflowErrorCode(err), list)
			require.ErrorContains(t, err, without)
			require.Equal(t, 1, sent, list)
		}
	}
}

// A list never reads as an all-clear for orgs that nobody asked: the first page
// says how many there are.
func TestWorkflowFleetReach(t *testing.T) {
	oids, group := []string{workflowTestOID(1), workflowTestOID(2)}, ""
	calls := map[string]func(reply any) (WorkflowFleetReach, error){
		"attention": func(reply any) (r WorkflowFleetReach, err error) {
			g := &testFleetGateway{replies: []any{reply, testAttentionPage(false, "")}}
			err = g.org(t).WorkflowFleetAttentionPages(t.Context(), WorkflowFleetAttentionRequest{GroupID: group, OIDs: oids}, 5, func(p *WorkflowFleetAttentionPage) error {
				if p.Totals != nil {
					r = p.WorkflowFleetReach
				}
				return nil
			})
			return r, err
		},
		"activations": func(reply any) (WorkflowFleetReach, error) {
			p, err := (&testFleetGateway{replies: []any{reply}}).org(t).WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{GroupID: group, OIDs: oids})
			if err != nil {
				return WorkflowFleetReach{}, err
			}
			return p.WorkflowFleetReach, nil
		},
		"stop-changes": func(reply any) (WorkflowFleetReach, error) {
			p, err := (&testFleetGateway{replies: []any{reply}}).org(t).WorkflowFleetStopChanges(t.Context(), WorkflowFleetStopChangesRequest{StopID: testStopID, GroupID: group, OIDs: oids})
			if err != nil {
				return WorkflowFleetReach{}, err
			}
			return p.WorkflowFleetReach, nil
		},
	}
	fields := []string{"asked", "not_allowed", "not_allowed_count"}
	for name, call := range calls {
		reply := func(fields Dict) Dict {
			page := map[string]Dict{
				"attention": asDict(t, testAttentionPage(true, "c1")), "activations": {"items": []any{}},
				"stop-changes": asDict(t, testStopChanges(true, "")),
			}[name]
			delete(page, "asked")
			delete(page, "not_allowed_count")
			page["not_allowed"] = []string{}
			maps.Copy(page, fields)
			return page
		}
		one := []string{workflowTestOID(2)}
		got, err := call(reply(Dict{"asked": 1, "not_allowed": one, "not_allowed_count": 1}))
		require.NoError(t, err, name)
		require.Equal(t, testReach(1, 1, one...), got, name)
		// The list of them ends at some number. The orgs of a group are more than
		// those that were named.
		group = testGroupID
		got, err = call(reply(Dict{"asked": 1, "not_allowed": one, "not_allowed_count": 1298}))
		require.NoError(t, err, name)
		require.Equal(t, testReach(1, 1298, one...), got, name)
		_, err = call(reply(Dict{"asked": 1, "not_allowed_count": 0}))
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
		group = ""
		got, err = call(reply(Dict{"asked": 2, "not_allowed_count": 0}))
		require.NoError(t, err, name)
		require.Equal(t, testReach(2, 0, []string{}...), got, name)
		// An older service names all or says nothing.
		older := reply(Dict{"not_allowed": one})
		if name != "stop-changes" {
			delete(older, "not_allowed")
			one = nil
		}
		got, err = call(older)
		require.NoError(t, err, name)
		require.Equal(t, WorkflowFleetReach{NotAllowed: one, NotAllowedCount: uint64(len(one))}, got, name)

		for _, bad := range []Dict{
			{"asked": -1}, {"asked": 0}, {"asked": 2}, {"asked": nil}, {"not_allowed_count": nil}, {"not_allowed_count": 0}, {"not_allowed": nil}, {"not_allowed": []string{}},
			{"not_allowed": []string{"x"}}, {"not_allowed": []string{workflowTestOID(3)}}, {"not_allowed": []string{oids[1], oids[1]}, "not_allowed_count": 2},
		} {
			answer := reply(Dict{"asked": 1, "not_allowed": []string{oids[1]}, "not_allowed_count": 1})
			maps.Copy(answer, bad)
			_, err := call(answer)
			require.Equal(t, "invalid_response", WorkflowErrorCode(err), "%s %v", name, bad)
		}
		for _, field := range fields {
			answer := reply(Dict{"asked": 1, "not_allowed": []string{oids[1]}, "not_allowed_count": 1})
			delete(answer, field)
			_, err := call(answer)
			require.Equal(t, "invalid_response", WorkflowErrorCode(err), "%s without %s", name, field)
		}
	}
}

func TestWorkflowFleetHealth(t *testing.T) {
	none := uint64(0)
	item := testFleetItem(workflowTestOID(1), "contain", "revoked")
	item.Stop = &wf.Stop{StopID: testStopID, Scope: "workflow", By: "user:a", Reason: "wrong hosts", AtMS: 5}
	item.LastRunMS, item.LastState, item.OpenAlerts = 7, "failed", &none
	item.LastFailedAt = &wf.FailedAt{StepID: "isolate", Use: "http.send@1"}
	item.DayCountedSinceMS, item.StartsLastDay, item.FailuresLastDay, item.LastDayAtLeast = 3, &item.LastRunMS, &none, true
	item.Description, item.Tags, item.TagsMore = "Contains a host", []string{"soc", "tier-1"}, true
	// A code that this version does not know is passed on.
	item.ConnectionProblems = &wf.ConnectionProblems{Count: 2, Code: "a_later_code"}
	stale := testFleetItem(workflowTestOID(2), "contain", "blocked")
	stale.StaleReference, stale.HealthWithheld = &wf.StaleReference{Kind: "ai_agent", Name: "SOC triage"}, true
	off := testFleetItem(workflowTestOID(3), "contain", "disabled")
	off.DisabledBecause, off.ExpiredAtMS = "expired", 5
	version := testFleetItem(workflowTestOID(4), "contain", "blocked")
	version.Reason, version.VersionBecause, version.VersionExpiredAtMS = "CANDIDATE_NOT_FOUND", "expired", 5
	live := testFleetItem(workflowTestOID(5), "contain", "ready")
	live.LiveSinceMS = 5
	page := WorkflowFleetPage{Items: []WorkflowFleetActivation{item, stale, off, version, live}}
	g := &testFleetGateway{replies: []any{page}}
	got, err := g.org(t).WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{Health: true, Tag: "tier-1"})
	require.NoError(t, err)
	require.Equal(t, page, *got)
	require.Equal(t, []Dict{{"health": true, "tag": "tier-1"}}, g.sent)
	for _, tag := range []string{strings.Repeat("x", 1000), "a\x00b"} {
		_, err = g.org(t).WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{Tag: tag})
		require.ErrorIs(t, err, ErrWorkflowRequest)
	}
	require.Len(t, g.sent, 1)

	stopped, uncounted, uncoded := item, item, item
	stopped.Stop = &wf.Stop{StopID: "x"}
	uncounted.ConnectionProblems = &wf.ConnectionProblems{Code: "token_refused"}
	uncoded.ConnectionProblems = &wf.ConnectionProblems{Count: 1, Code: "No code"}
	unread := WorkflowFleetActivation{OID: item.OID, State: "unknown", Reason: "SITE_UNAVAILABLE", ConnectionProblems: item.ConnectionProblems}
	many, empty, long := item, item, item
	many.Tags, empty.Tags = strings.Split(strings.Repeat("x,", 16)+"x", ","), []string{"soc", ""}
	long.Description = strings.Repeat("x", 1025)
	tagged := WorkflowFleetActivation{OID: item.OID, State: "unknown", Reason: "SITE_UNAVAILABLE", Tags: item.Tags}
	counted := WorkflowFleetActivation{OID: item.OID, State: "unknown", Reason: "SITE_UNAVAILABLE", StartsLastDay: &none}
	since := WorkflowFleetActivation{OID: item.OID, State: "unknown", Reason: "SITE_UNAVAILABLE", LiveSinceMS: 5}
	atLeast := WorkflowFleetActivation{OID: item.OID, State: "unknown", Reason: "SITE_UNAVAILABLE", LastDayAtLeast: true}
	because := version
	because.VersionBecause = "No code"
	nowhere := item
	nowhere.LastFailedAt = &wf.FailedAt{StepID: "no step"}
	failed := WorkflowFleetActivation{OID: item.OID, State: "unknown", Reason: "SITE_UNAVAILABLE", LastFailedAt: item.LastFailedAt}
	for _, bad := range []WorkflowFleetActivation{stopped, uncounted, uncoded, unread, tagged, many, empty, long, counted, since, atLeast, because, nowhere, failed} {
		_, err = (&testFleetGateway{replies: []any{WorkflowFleetPage{Items: []WorkflowFleetActivation{bad}}}}).org(t).WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
		require.Equal(t, "invalid_response", WorkflowErrorCode(err))
	}
}
