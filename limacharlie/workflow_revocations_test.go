package limacharlie

import (
	"io"
	"net/http"
	"strings"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowPreviewRevocation(t *testing.T) {
	good := wf.RevocationPreview{
		Selector: "workflow", Value: "triage", Generation: "0", AffectedWorkflows: 1, AffectedReleases: 1, ActiveRuns: 2,
		Items: []wf.RevocationMatch{{Workflow: "parent", ReleaseSHA256: oldArtifact, ViaChild: "triage", ActiveRuns: 2}},
	}
	for name, tc := range map[string]struct {
		selector, value string
		change          func(*wf.RevocationPreview)
		ok              bool
	}{
		"scope":                   {"workflow", "triage", nil, true},
		"another value":           {"workflow", "triage", func(v *wf.RevocationPreview) { v.Value = "other" }, false},
		"another selector":        {"workflow", "triage", func(v *wf.RevocationPreview) { v.Selector = "org" }, false},
		"no generation":           {"workflow", "triage", func(v *wf.RevocationPreview) { v.Generation = "" }, false},
		"more than the limit":     {"workflow", "triage", func(v *wf.RevocationPreview) { v.Items = append(v.Items, v.Items[0]) }, false},
		"not a workflow name":     {"workflow", "triage", func(v *wf.RevocationPreview) { v.Items[0].Workflow = "a b" }, false},
		"not the name of a child": {"workflow", "triage", func(v *wf.RevocationPreview) { v.Items[0].ViaChild = "a b" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			reply := good
			reply.Items = append([]wf.RevocationMatch{}, reply.Items...)
			if tc.change != nil {
				tc.change(&reply)
			}
			org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, reply) })
			got, err := org.WorkflowPreviewRevocation(t.Context(), wf.PreviewRevocationRequest{Selector: tc.selector, Value: tc.value, Limit: 1})
			if !tc.ok {
				require.Equal(t, "invalid_response", WorkflowErrorCode(err))
				return
			}
			require.NoError(t, err)
			require.Equal(t, reply, *got)
		})
	}
}

func TestWorkflowListRecordUses(t *testing.T) {
	const guid = "33333333-3333-3333-3333-333333333333"
	uses := func(selector string) wf.RecordUses {
		v := wf.RecordUses{
			Selector: selector, Value: guid, AffectedWorkflows: 1, AffectedReleases: 2, ActiveRuns: 3, Cursor: "next", Incomplete: true,
			Items: []wf.RecordUse{{Workflow: "parent", ReleaseSHA256: oldArtifact, ViaChild: "triage", ActiveRuns: 3}},
		}
		if selector == "connection" {
			v.Items[0].UnusableBecause = "changed"
			v.LastCheck = &wf.ConnectionCheck{AtMS: 5, Code: "token_refused"}
		}
		return v
	}
	none, many := uint64(0), uint64(10_000)
	for name, tc := range map[string]struct {
		selector string
		change   func(*wf.RecordUses)
		ok       bool
	}{
		"connection": {"connection", nil, true},
		// Nobody knows how many records it has: that is no 0.
		"table":                   {"table", nil, true},
		"an empty table":          {"table", func(v *wf.RecordUses) { v.Records = &none }, true},
		"a large table":           {"table", func(v *wf.RecordUses) { v.Records, v.RecordsAtLeast = &many, true }, true},
		"records of no table":     {"connection", func(v *wf.RecordUses) { v.Records = &many }, false},
		"at least nothing":        {"table", func(v *wf.RecordUses) { v.RecordsAtLeast = true }, false},
		"another value":           {"connection", func(v *wf.RecordUses) { v.Value = "other" }, false},
		"another selector":        {"connection", func(v *wf.RecordUses) { *v = uses("table") }, false},
		"a check of a table":      {"table", func(v *wf.RecordUses) { v.LastCheck = &wf.ConnectionCheck{AtMS: 5, OK: true} }, false},
		"an unusable table":       {"table", func(v *wf.RecordUses) { v.Items[0].UnusableBecause = "changed" }, false},
		"not the name of a child": {"connection", func(v *wf.RecordUses) { v.Items[0].ViaChild = "a b" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			reply := uses(tc.selector)
			if tc.change != nil {
				tc.change(&reply)
			}
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				require.True(t, strings.HasSuffix(r.URL.Path, "/records/uses"))
				return workflowResponse(200, reply)
			})
			got, err := org.WorkflowListRecordUses(t.Context(), wf.ListRecordUsesRequest{Selector: tc.selector, Value: guid})
			if !tc.ok {
				require.Equal(t, "invalid_response", WorkflowErrorCode(err))
				return
			}
			require.NoError(t, err)
			require.Equal(t, reply, *got)
		})
	}
	// No revocation names a record.
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		t.Fatal("a request was sent")
		return nil, nil
	})
	_, err := org.WorkflowPreviewRevocation(t.Context(), wf.PreviewRevocationRequest{Selector: "connection", Value: guid})
	require.Error(t, err)
}

func TestWorkflowErrorDetails(t *testing.T) {
	// Also with a code that only a later service has.
	for _, code := range []string{"unprocessable", "a_later_code"} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
			return workflowResponse(422, Dict{
				"error_code": code, "reason_code": "GRANT_EXCEEDED", "detail_code": "connection_not_granted",
				"field": "shared_connections.crm", "remedy": "save_policy", "retryable": false,
				"stale_reference": Dict{"kind": "connection", "name": "crm"},
			})
		})
		_, err := org.WorkflowGetActivationStatus(t.Context(), wf.GetActivationStatusRequest{Workflow: "triage"})
		var e *WorkflowError
		require.ErrorAs(t, err, &e)
		require.Equal(t, []string{"GRANT_EXCEEDED", "connection_not_granted", "save_policy", ""}, []string{e.Reason, e.DetailCode, e.Remedy, e.CannotDecide}, code)
		require.Equal(t, &wf.StaleReference{Kind: "connection", Name: "crm"}, e.StaleReference, code)
	}
}

func TestWorkflowListRevocations(t *testing.T) {
	item := func(reason string) wf.Revocation {
		return wf.Revocation{RevocationID: oldArtifact, Selector: "workflow", Value: "triage", Generation: "3", Actor: "user:u", Reason: reason, ChangedMS: 1}
	}
	list := func(in wf.ListRevocationsRequest, page wf.RevocationPage) error {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, page) })
		got, err := org.WorkflowListRevocations(t.Context(), in)
		if err == nil {
			require.Equal(t, page, *got)
		}
		return err
	}
	// The reason is what a person wrote, up to the service's 256 bytes.
	for _, reason := range []string{"Token leaked, rotating", "Jeton divulgué…", "on hold 👩‍💻", "one\ntwo", strings.Repeat("é", 128)} {
		require.NoError(t, list(wf.ListRevocationsRequest{}, wf.RevocationPage{Items: []wf.Revocation{item(reason)}}), reason)
	}
	for _, reason := range []string{"", strings.Repeat("é", 129)} {
		require.Equal(t, "invalid_response", WorkflowErrorCode(list(wf.ListRevocationsRequest{}, wf.RevocationPage{Items: []wf.Revocation{item(reason)}})))
	}
	// Everywhere else a reason is a code.
	require.False(t, workflowEcho(nil, wf.Object{"reason": "Token leaked, rotating"}))

	page := wf.RevocationPage{Items: []wf.Revocation{item("why not")}, Cursor: "next"}
	require.NoError(t, list(wf.ListRevocationsRequest{Selector: "workflow", Value: "triage", Limit: 1}, page))
	require.NoError(t, list(wf.ListRevocationsRequest{Cursor: "before"}, wf.RevocationPage{Items: []wf.Revocation{}, Cursor: "next"}))
	require.NoError(t, list(wf.ListRevocationsRequest{}, wf.RevocationPage{Items: []wf.Revocation{}}))
	require.Equal(t, "invalid_response", WorkflowErrorCode(list(wf.ListRevocationsRequest{Selector: "workflow", Value: "other"}, page)))
	require.Equal(t, "invalid_response", WorkflowErrorCode(list(wf.ListRevocationsRequest{Selector: "org"}, page)))
}

func TestWorkflowRevocationReasonTooLongIsNotSent(t *testing.T) {
	sent := 0
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		sent++
		return workflowResponse(200, wf.Fence{RevocationID: strings.Repeat("a", 64), Generation: "1", Denied: sent == 1})
	})
	revoke := wf.RevokeRequest{Selector: "workflow", Value: "triage", Reason: strings.Repeat("é", 129), ExpectedGeneration: "0", IdempotencyKey: "one"}
	_, err := org.WorkflowRevoke(t.Context(), revoke)
	require.Error(t, err)
	clear := wf.ClearRevocationRequest{RevocationID: strings.Repeat("a", 64), Reason: revoke.Reason, ExpectedGeneration: "0", IdempotencyKey: "one"}
	_, err = org.WorkflowClearRevocation(t.Context(), clear)
	require.Error(t, err)
	require.Zero(t, sent)
	revoke.Reason, clear.Reason = strings.Repeat("é", 128), strings.Repeat("é", 128)
	_, err = org.WorkflowRevoke(t.Context(), revoke)
	require.NoError(t, err)
	_, err = org.WorkflowClearRevocation(t.Context(), clear)
	require.NoError(t, err)
	require.Equal(t, 2, sent)
}

func TestWorkflowListReplays(t *testing.T) {
	const never = 9007199254740991
	item := func(id string, expires uint64) wf.ReplaySummary {
		return wf.ReplaySummary{ReplayID: id, RunID: oldArtifact, Workflow: "triage", State: "matched", CreatedMS: 1, ExpiresAtMS: expires}
	}
	pages := map[string]wf.ReplayPage{
		"": {Items: []wf.ReplaySummary{item(oldArtifact, never)}, Cursor: "a"},
		// One that expired on its way here is gone, the rest of the page is not.
		"a": {Items: []wf.ReplaySummary{item(oldArtifact, 2)}, Cursor: "b"},
		"b": {Items: []wf.ReplaySummary{item(oldArtifact, 2), item(newArtifact, never)}},
	}
	pages["b"].Items[1].State, pages["b"].Items[1].Reason = "timed_out", "no_sandbox"
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		in, err := wf.Decode[wf.ListReplaysRequest](body)
		require.NoError(t, err)
		return workflowResponse(200, pages[in.Cursor])
	})
	var got []string
	require.NoError(t, org.WorkflowListReplaysPages(t.Context(), wf.ListReplaysRequest{Workflow: "triage", Limit: 2}, 5, func(p *wf.ReplayPage) error {
		for _, r := range p.Items {
			got = append(got, r.ReplayID, r.Reason)
		}
		return nil
	}))
	require.Equal(t, []string{oldArtifact, "", newArtifact, "no_sandbox"}, got)
	for _, in := range []wf.ListReplaysRequest{{Workflow: "other"}, {RunID: newArtifact}} {
		_, err := org.WorkflowListReplays(t.Context(), in)
		require.Equal(t, "invalid_response", WorkflowErrorCode(err))
	}
}

func TestWorkflowHealthSaysSinceWhenItCounts(t *testing.T) {
	unsettled := uint64(3)
	health := wf.Health{
		Workflow: "triage", Active: "0", Waiting: "0", PendingKeys: "0", QueuedEvents: "0", CountedSinceMS: 1797872400000,
		NeedsResolution: &unsettled,
		StartsLastHour:  "1", EventsLastHour: "1", FailuresLastHour: "0", RefusalsLastHour: map[string]string{}, State: "ok", Alerts: []string{},
		ConnectionProblems: &wf.ConnectionProblems{Count: 2, Code: "token_refused"},
	}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, health) })
	got, err := org.WorkflowGetHealth(t.Context(), wf.GetHealthRequest{Workflow: "triage"})
	require.NoError(t, err)
	require.Equal(t, health, *got)
}
