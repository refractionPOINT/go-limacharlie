package limacharlie

import (
	"strings"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func testHeldAction(n int, isolated bool) WorkflowFleetHeldAction {
	return WorkflowFleetHeldAction{Name: "Tenant", HeldAction: wf.HeldAction{
		OID: workflowTestOID(n), Workflow: "contain", TopRunID: newArtifact, RunID: oldArtifact, JobID: newArtifact,
		At: wf.Occurrence{StepID: "act", Path: []wf.PathItem{}, Attempt: 1}, EffectID: oldArtifact, JobRevision: "4",
		Operation: "sensor.rejoin@1", HostIsolated: isolated, RestoreHold: wf.RestoreHold{SinceMS: 5, EndsMS: 9}, Place: "p",
	}}
}

func testHeldActions(first bool, cursor string, items ...WorkflowFleetHeldAction) WorkflowFleetHeldActionsPage {
	p := WorkflowFleetHeldActionsPage{Items: append([]WorkflowFleetHeldAction{}, items...), Unknown: []WorkflowFleetUnknownOrg{}, Cursor: cursor}
	if first {
		p.Totals = &WorkflowFleetHeldTotals{Actions: 3, HostsIsolated: 2, AsksApproval: 1, AtLeast: true}
		p.Orgs = []WorkflowFleetHeldOrg{{
			Name: "Tenant", Restored: &wf.Restored{OpenedMS: 5, DataUntilMS: 2},
			HeldActionCounts: wf.HeldActionCounts{OID: workflowTestOID(1), Actions: 2, HostsIsolated: 1, AsksApproval: 1, AtLeast: true},
		}, {HeldActionCounts: wf.HeldActionCounts{OID: workflowTestOID(3), Actions: 1, HostsIsolated: 1}}}
		p.WorkflowFleetReach = testReach(2, 1, workflowTestOID(9))
	}
	return p
}

func TestWorkflowFleetHeldActions(t *testing.T) {
	first := testHeldActions(true, "c1", testHeldAction(1, true), testHeldAction(3, true), testHeldAction(1, false))
	// A short page, also an empty one, is not the last while it has a cursor.
	empty, last := testHeldActions(false, "c2"), testHeldActions(false, "", testHeldAction(3, false))
	g := &testFleetGateway{replies: []any{later(t, first, "", "items"), empty, last}}
	var got []WorkflowFleetHeldActionsPage
	in := WorkflowFleetHeldActionsRequest{Workflow: "contain", GroupID: testGroupID, Limit: 3}
	require.NoError(t, g.org(t).WorkflowFleetHeldActionsPages(t.Context(), in, 5, func(p *WorkflowFleetHeldActionsPage) error {
		got = append(got, *p)
		return nil
	}))
	require.Equal(t, []WorkflowFleetHeldActionsPage{first, empty, last}, got)
	require.Equal(t, Dict{"workflow": "contain", "group_id": testGroupID, "limit": 3.}, g.sent[0])
	require.Equal(t, "c2", g.sent[2]["cursor"])
	require.True(t, strings.HasSuffix(g.paths[0], "/workflows-fleet/held-actions"))

	// A later page is about an org that the first one refused or did not count.
	for n, want := range map[int]error{3: nil, 9: ErrWorkflowIncomplete, 5: ErrWorkflowIncomplete} {
		walk := &testFleetGateway{replies: []any{first, testHeldActions(false, "", testHeldAction(n, false))}}
		none := func(*WorkflowFleetHeldActionsPage) error { return nil }
		require.ErrorIs(t, walk.org(t).WorkflowFleetHeldActionsPages(t.Context(), WorkflowFleetHeldActionsRequest{}, 5, none), want, n)
		walk = &testFleetGateway{replies: []any{testHeldActions(false, "", testHeldAction(n, false))}}
		require.NoError(t, walk.org(t).WorkflowFleetHeldActionsPages(t.Context(), WorkflowFleetHeldActionsRequest{Cursor: "c1"}, 5, none), n)
	}

	// More orgs have rows than were asked, also when many others were refused.
	few := asDict(t, first)
	few["asked"], few["not_allowed_count"] = 1, 9
	_, err := (&testFleetGateway{replies: []any{few}}).org(t).WorkflowFleetHeldActions(t.Context(), WorkflowFleetHeldActionsRequest{GroupID: testGroupID})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))
	// Only the first page says who was asked.
	_, err = (&testFleetGateway{replies: []any{first}}).org(t).WorkflowFleetHeldActions(t.Context(), WorkflowFleetHeldActionsRequest{Cursor: "c0"})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))

	for name, in := range map[string]WorkflowFleetHeldActionsRequest{
		"a workflow": {Workflow: "a b"}, "limit": {Limit: 501}, "an org twice": {OIDs: []string{testOID, testOID}},
	} {
		_, err := g.org(t).WorkflowFleetHeldActions(t.Context(), in)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}
	ask := WorkflowFleetHeldActionsRequest{Workflow: "contain", OIDs: []string{workflowTestOID(1), workflowTestOID(3), workflowTestOID(9)}}
	item := func(d Dict) map[string]any { return d["items"].([]any)[0].(map[string]any) }
	for name, change := range map[string]func(Dict){
		"":                 func(Dict) {},
		"hosts last":       func(d Dict) { d["items"] = []any{d["items"].([]any)[2], d["items"].([]any)[0]} },
		"another workflow": func(d Dict) { item(d)["workflow"] = "other" },
		"no hold":          func(d Dict) { delete(item(d), "restore_hold") },
		"no revision":      func(d Dict) { delete(item(d), "job_revision") },
		"another org":      func(d Dict) { d["not_allowed"] = []string{workflowTestOID(8)} },
		"a refused one":    func(d Dict) { d["not_allowed"] = []string{workflowTestOID(3)} },
		"too few asked":    func(d Dict) { d["asked"] = 1 },
		"no not_allowed":   func(d Dict) { delete(d, "not_allowed") },
		"no count":         func(d Dict) { delete(d, "not_allowed_count") },
		"nobody asked":     func(d Dict) { delete(d, "asked"); delete(d, "not_allowed_count") },
		"no totals":        func(d Dict) { delete(d, "totals") },
		"other totals":     func(d Dict) { d["totals"].(map[string]any)["actions"] = 4 },
		"certain totals":   func(d Dict) { d["totals"].(map[string]any)["at_least"] = false },
		"an org too few":   func(d Dict) { d["orgs"] = d["orgs"].([]any)[:1] },
		"half totals":      func(d Dict) { delete(d["totals"].(map[string]any), "asks_approval") },
		"no orgs":          func(d Dict) { delete(d, "orgs") },
		"half an org":      func(d Dict) { delete(d["orgs"].([]any)[0].(map[string]any), "actions") },
		"half a restore": func(d Dict) {
			delete(d["orgs"].([]any)[0].(map[string]any)["restored"].(map[string]any), "opened_ms")
		},
	} {
		page := asDict(t, first)
		change(page)
		_, err := (&testFleetGateway{replies: []any{page}}).org(t).WorkflowFleetHeldActions(t.Context(), ask)
		if name == "" {
			require.NoError(t, err)
			continue
		}
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), name)
	}
}

func TestWorkflowFleetDecideHeld(t *testing.T) {
	result := func(n int, result, reason string) WorkflowFleetHeldResult {
		return WorkflowFleetHeldResult{Name: "Tenant", HeldDecisionResult: wf.HeldDecisionResult{OID: workflowTestOID(n), Result: result, Reason: reason}}
	}
	done := result(1, "decided", "")
	three, one, none := uint64(3), uint64(1), uint64(0)
	done.Actions, done.HostsIsolated, done.AsksApproval, done.AlreadyDropped, done.AtLeast = &three, &one, &one, &none, true
	done.AuditMissing = true
	page := WorkflowFleetHeldDecisionPage{DecisionID: testStopID, Results: []WorkflowFleetHeldResult{
		done, result(2, "already_decided", ""), result(3, "unknown", ""), result(4, "unknown", "KEY_REUSED"), result(5, "not_restored", ""),
		result(6, "not_allowed", ""), result(7, "unknown", "SITE_UNAVAILABLE"), result(8, "unknown", "SOMETHING_NEW"), result(9, "unknown", "REGION_PAUSED"),
		result(10, "postponed", ""),
	}, Cursor: "c1"}
	in := WorkflowFleetDecideHeldRequest{DecisionID: testStopID, Decision: WorkflowHeldSend, Workflow: "contain", Reason: "Checked.", GroupID: testGroupID, DryRun: true, Limit: 10}
	g := &testFleetGateway{replies: []any{page, page}}
	got, err := g.org(t).WorkflowFleetDecideHeld(t.Context(), in)
	require.NoError(t, err)
	require.Equal(t, page, *got)
	require.Nil(t, got.Results[1].AlreadyDropped) // not counted, which is not 0
	require.Equal(t, Dict{"decision": "send", "decision_id": testStopID, "workflow": "contain", "reason": "Checked.", "group_id": testGroupID, "dry_run": true, "limit": 10.}, g.sent[0])
	require.True(t, strings.HasSuffix(g.paths[0], "/workflows-fleet/held-actions/decide"))
	var maybe []bool
	for _, row := range got.Results {
		maybe = append(maybe, row.MaybeDone())
	}
	require.Equal(t, []bool{false, false, true, false, false, false, true, true, false, true}, maybe)

	all := in
	all.Workflow, all.Everything, all.Decision, all.DryRun = "", true, WorkflowHeldDrop, false
	_, err = g.org(t).WorkflowFleetDecideHeld(t.Context(), all)
	require.NoError(t, err)
	require.Equal(t, "everything", g.sent[1]["scope"])
	require.NotContains(t, g.sent[1], "dry_run")

	for name, change := range map[string]func(*WorkflowFleetDecideHeldRequest){
		"no decision":    func(r *WorkflowFleetDecideHeldRequest) { r.Decision = "" },
		"no target":      func(r *WorkflowFleetDecideHeldRequest) { r.Workflow = "" },
		"two targets":    func(r *WorkflowFleetDecideHeldRequest) { r.Everything = true },
		"no decision ID": func(r *WorkflowFleetDecideHeldRequest) { r.DecisionID = "" },
		"no reason":      func(r *WorkflowFleetDecideHeldRequest) { r.Reason = "" },
		"no orgs":        func(r *WorkflowFleetDecideHeldRequest) { r.GroupID = "" },
		"limit":          func(r *WorkflowFleetDecideHeldRequest) { r.Limit = 2049 },
	} {
		bad := in
		change(&bad)
		_, err := g.org(t).WorkflowFleetDecideHeld(t.Context(), bad)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
	}

	// An answer that cannot be read leaves open whether anything was sent.
	for name, change := range map[string]func(Dict){
		"another decision": func(d Dict) { d["decision_id"] = testOID },
		"order":            func(d Dict) { d["results"].([]any)[0].(map[string]any)["oid"] = workflowTestOID(3) },
		"no result":        func(d Dict) { delete(d["results"].([]any)[0].(map[string]any), "result") },
	} {
		for _, dry := range []bool{true, false} {
			reply, ask := asDict(t, page), in
			change(reply)
			ask.DryRun = dry
			_, err := (&testFleetGateway{replies: []any{reply}}).org(t).WorkflowFleetDecideHeld(t.Context(), ask)
			var refusal *WorkflowError
			require.ErrorAs(t, err, &refusal, name)
			require.Equal(t, "invalid_response", refusal.Code, name)
			require.Equal(t, !dry, refusal.Unknown, name)
		}
	}
}

// Without a result nobody knows what was done in an org.
func TestWorkflowFleetResultsHaveNoGap(t *testing.T) {
	orgs := func(ns ...int) (oids []string) {
		for _, n := range ns {
			oids = append(oids, workflowTestOID(n))
		}
		return oids
	}
	for name, c := range map[string]struct {
		rows       []string
		sent, next string
		limit      int
		ok         bool
	}{
		"all": {rows: orgs(1, 2, 3), ok: true}, "the first": {rows: orgs(1, 2), next: "c1", limit: 2, ok: true},
		"the last": {rows: orgs(3), sent: "c1", ok: true}, "none": {}, "none yet": {next: "c1"}, "a gap": {rows: orgs(1, 3)},
		"a late start": {rows: orgs(2, 3)}, "an early end": {rows: orgs(1, 2)}, "more after the last": {rows: orgs(1, 2, 3), next: "c1"},
		"over the limit": {rows: orgs(1, 2, 3), limit: 2}, "the start again": {rows: orgs(1, 2, 3), sent: "c1"},
	} {
		asked := orgs(3, 1, 2)
		stop, decision := WorkflowFleetStopPage{StopID: testStopID, Cursor: c.next}, WorkflowFleetHeldDecisionPage{DecisionID: testStopID, Cursor: c.next}
		stop.Results, decision.Results = []WorkflowFleetStopResult{}, []WorkflowFleetHeldResult{}
		for _, oid := range c.rows {
			stop.Results = append(stop.Results, WorkflowFleetStopResult{FleetStopResult: wf.FleetStopResult{OID: oid, Result: "stopped"}})
			decision.Results = append(decision.Results, WorkflowFleetHeldResult{HeldDecisionResult: wf.HeldDecisionResult{OID: oid, Result: "decided"}})
		}
		org := (&testFleetGateway{replies: []any{stop, decision}}).org(t)
		_, stopped := org.WorkflowFleetStop(t.Context(), WorkflowFleetStopRequest{StopID: testStopID, Target: WorkflowFleetTarget{Everything: true}, Reason: "r", OIDs: asked, Cursor: c.sent, Limit: c.limit})
		_, decided := org.WorkflowFleetDecideHeld(t.Context(), WorkflowFleetDecideHeldRequest{DecisionID: testStopID, Decision: WorkflowHeldDrop, Everything: true, Reason: "r", OIDs: asked, Cursor: c.sent, Limit: c.limit})
		for _, err := range []error{stopped, decided} {
			if c.ok {
				require.NoError(t, err, name)
				continue
			}
			var refusal *WorkflowError
			require.ErrorAs(t, err, &refusal, name)
			require.True(t, refusal.Unknown, name)
		}
		require.Equal(t, orgs(3, 1, 2), asked)
	}

	// An org that is named beside a group has a result too.
	for name, c := range map[string]struct {
		rows       []string
		sent, next string
		ok         bool
	}{
		"there": {rows: orgs(1, 3), ok: true}, "on a later page": {rows: orgs(1, 2), next: "c1", ok: true}, "on an earlier page": {rows: orgs(4), sent: "c1", ok: true},
		"missing": {rows: orgs(1, 2)}, "skipped": {rows: orgs(1, 4), next: "c1"}, "none": {},
	} {
		page := WorkflowFleetStopPage{StopID: testStopID, Cursor: c.next, Results: []WorkflowFleetStopResult{}}
		for _, oid := range c.rows {
			page.Results = append(page.Results, WorkflowFleetStopResult{FleetStopResult: wf.FleetStopResult{OID: oid, Result: "stopped"}})
		}
		_, err := (&testFleetGateway{replies: []any{page}}).org(t).WorkflowFleetStop(t.Context(), WorkflowFleetStopRequest{
			StopID: testStopID, Target: WorkflowFleetTarget{Everything: true}, Reason: "r", GroupID: testGroupID, OIDs: orgs(3), Cursor: c.sent,
		})
		require.Equal(t, c.ok, err == nil, name)
	}
}

func TestWorkflowDecideHeldAction(t *testing.T) {
	row := testHeldAction(1, true)
	in := wf.DecideHeldActionRequest{
		RunID: row.RunID, JobID: row.JobID, At: row.At, ExpectedRevision: row.JobRevision, EffectID: row.EffectID,
		Decision: WorkflowHeldSend, Note: "The host is clean.", IdempotencyKey: "k",
	}
	ask := func(decision, outcome, approval string) error {
		in := in
		in.Decision = decision
		reply := wf.HeldDecision{RunID: in.RunID, JobID: in.JobID, Workflow: "contain", Operation: "sensor.isolate@1", Outcome: outcome, ApprovalID: approval, State: "running", Revision: "5"}
		g := &testFleetGateway{replies: []any{reply}}
		got, err := g.org(t).WorkflowDecideHeldAction(t.Context(), in)
		require.True(t, strings.HasSuffix(g.paths[0], "/runs/"+in.RunID+"/effects/"+in.EffectID+"/held-decision"))
		if err == nil {
			require.Equal(t, reply, *got)
		}
		return err
	}
	require.NoError(t, ask(WorkflowHeldSend, "sends", ""))
	require.NoError(t, ask(WorkflowHeldSend, "asks_approval", newArtifact))
	require.NoError(t, ask(WorkflowHeldDrop, "dropped", ""))
	for _, bad := range [][3]string{
		{WorkflowHeldSend, "dropped", ""}, {WorkflowHeldDrop, "sends", ""}, {WorkflowHeldSend, "asks_approval", ""}, {WorkflowHeldSend, "sends", newArtifact},
		{WorkflowHeldSend, "postponed", ""},
	} {
		require.Equal(t, "invalid_response", WorkflowErrorCode(ask(bad[0], bad[1], bad[2])), bad)
	}
}
