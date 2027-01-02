package limacharlie

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

// later returns v as a later service would answer it: with one more field in
// each of the objects at paths ("" is the answer itself).
func later(t *testing.T, v any, paths ...string) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	for _, p := range paths {
		switch p {
		case "":
			out["new_field"] = map[string]any{"error_code": nil}
		case "items":
			for _, item := range out["items"].([]any) {
				item.(map[string]any)["new_field"] = "x"
			}
		default:
			out[p].(map[string]any)["new_field"] = "x"
		}
	}
	raw, err = json.Marshal(out)
	require.NoError(t, err)
	return string(raw)
}

// An answer with a field of a later service reads as the same answer without
// it. A released SDK must not break when the service adds one.
func TestWorkflowLaterServiceAnswers(t *testing.T) {
	answer := func(body string) *Organization {
		return workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, body) })
	}
	page := wf.RevocationPage{Items: []wf.Revocation{{RevocationID: oldArtifact, Selector: "workflow", Value: "triage", Generation: "3", Actor: "user:u", Reason: "r", ChangedMS: 1}}}
	got, err := answer(later(t, page, "", "items")).WorkflowListRevocations(t.Context(), wf.ListRevocationsRequest{})
	require.NoError(t, err)
	require.Equal(t, page, *got)

	// The rest of the answer is still checked.
	page.Items[0].Selector = "not a code"
	_, err = answer(later(t, page, "", "items")).WorkflowListRevocations(t.Context(), wf.ListRevocationsRequest{})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))

	// The fleet and write answers are types of this package.
	item := testFleetItem(workflowTestOID(2), "a", "blocked")
	item.Profile, item.ProfileSHA256, item.PolicySHA256, item.BlockingChild = "default", oldArtifact, newArtifact, "child"
	rebuild := true
	item.AuthorLabel, item.RebuildRequired, item.RebuildByMS = "Ada", &rebuild, 1700000000000
	fleet := WorkflowFleetPage{Items: []WorkflowFleetActivation{item}, Cursor: "c2"}
	gotFleet, err := answer(later(t, fleet, "", "items")).WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
	require.NoError(t, err)
	require.Equal(t, fleet, *gotFleet)

	receipt := WorkflowWriteReceipt{RecordID: RecordID{GUID: GlobalID(workflowTestOID(1)), Hive: HiveID{Name: WorkflowPolicyHive, Partition: PartitionID(testOID)}, Name: "triage"}, ETag: "etag-2", WriteVersion: "wv-2"}
	raw, err := json.Marshal(receipt)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(raw, &fields))
	for name, v := range fields {
		if _, nested := v.(map[string]any); nested {
			var back WorkflowWriteReceipt
			require.NoError(t, workflowReplyDecode([]byte(later(t, receipt, "", name)), &back))
			require.Equal(t, receipt, back)
			require.Error(t, workflowStrictDecode([]byte(later(t, receipt, name)), &back))
		}
	}
	var back WorkflowWriteReceipt
	require.Error(t, workflowReplyDecode([]byte(`{"new":1,"new":2}`), &back))
	require.Error(t, workflowReplyDecode([]byte(`[]`), &back))
}

// Who reviews a release decides from its policy. One with a field that this
// version does not know is refused, not shown without it.
func TestWorkflowLaterPolicyIsRefused(t *testing.T) {
	raw := []byte(`{"version":3,"package_sha256":"` + oldArtifact + `","profile":"default","profile_sha256":"` + newArtifact + `","allow_manual":true}`)
	policy, err := wf.Decode[wf.Policy](raw)
	require.NoError(t, err)
	intent, err := wf.PolicyIntent(raw)
	require.NoError(t, err)
	release := wf.Release{Policy: policy, PolicyEtag: "e", ProofSHA256: oldArtifact, Workflow: "triage", PackageSHA256: oldArtifact, ArtifactSHA256: newArtifact,
		IntentSHA256: intent, BindingsSHA256: newArtifact, ReleaseSHA256: newArtifact, Profile: "default", Revision: "1", State: "ready", Author: "user:u", Blockers: []string{}}
	for body, code := range map[string]string{
		later(t, release):           "",
		later(t, release, ""):       "",
		later(t, release, "policy"): "invalid_response",
	} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, body) })
		_, err := org.WorkflowGetRelease(t.Context(), wf.GetReleaseRequest{ReleaseSHA256: newArtifact})
		require.Equal(t, code, WorkflowErrorCode(err))
	}
}

// A write that replaces a record from the types of this version would remove
// what a later service can set in it. It is refused before it is sent.
func TestWorkflowWritesNeverLoseLaterFields(t *testing.T) {
	table := WorkflowTable{Columns: map[string]string{"n": "number"}}
	connection := WorkflowSharedConnection{WorkflowConnection: WorkflowConnection{Host: "example.test", Kind: "bearer", Secret: "hive://secret/key"}}
	item := WorkflowLibraryItem{Kind: "template", Content: "{}"}
	candidate := WorkflowCandidate{Version: 3, PackageSHA256: oldArtifact, Profiles: map[string]WorkflowProfile{"default": {}}}
	policy := testRollbackPolicy(oldArtifact, newArtifact, "")
	for hive, tc := range map[string]struct {
		stored any
		write  func(*Organization) error
	}{
		WorkflowTableHive:      {table, func(o *Organization) error { return o.WorkflowPutTable("r", table, "etag-1", nil) }},
		WorkflowConnectionHive: {connection, func(o *Organization) error { return o.WorkflowPutSharedConnection("r", connection, "etag-1", nil) }},
		WorkflowLibraryHive:    {item, func(o *Organization) error { return o.WorkflowPutLibraryItem("r", item, "etag-1", nil) }},
		WorkflowHive: {candidate, func(o *Organization) error {
			return o.WorkflowPutCandidate(t.Context(), "r", candidate, "etag-1", "wv-1", nil)
		}},
		WorkflowPolicyHive: {policy, func(o *Organization) error {
			_, err := o.WorkflowRollback(t.Context(), "r", WorkflowRollbackTarget{Back: 1})
			return err
		}},
	} {
		for _, known := range []bool{false, true} {
			var written []url.Values
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					var data map[string]any
					stored := later(t, tc.stored, "")
					if known {
						stored = later(t, tc.stored)
					}
					require.NoError(t, json.Unmarshal([]byte(stored), &data))
					return workflowResponse(200, Dict{"data": data, "sys_mtd": readSysMtd("etag-1", "wv-1"), "usr_mtd": Dict{"enabled": true, "new_field": 1}})
				}
				require.Contains(t, r.URL.Path, "/hive/", "nothing else is asked before the check")
				raw, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				form, err := url.ParseQuery(string(raw))
				require.NoError(t, err)
				written = append(written, form)
				return workflowResponse(200, Dict{"guid": testOID, "name": "r", "hive": Dict{"name": hive, "partition": testOID}})
			})
			if known {
				if hive == WorkflowPolicyHive || hive == WorkflowHive {
					continue // their receipts have tests of their own
				}
				require.NoError(t, tc.write(org), hive)
				require.Len(t, written, 1, hive)
				require.False(t, written[0].Has("usr_mtd"), "%s: the service keeps the metadata, also what is new in it", hive)
				continue
			}
			err := tc.write(org)
			refusal := ErrWorkflowRequest
			if hive == WorkflowPolicyHive || hive == WorkflowHive {
				refusal = ErrWorkflowIncomplete // the read before the write refuses it
			}
			require.ErrorIs(t, err, refusal, hive)
			require.ErrorContains(t, err, "does not know: new_field. Update go-limacharlie", hive)
			var refused *WorkflowLaterFieldsError
			require.ErrorAs(t, err, &refused, hive)
			require.Equal(t, []string{"new_field"}, refused.Fields, hive)
			require.Empty(t, written, hive)
		}
	}
}

// Metadata from the caller replaces all that is stored. What the caller does
// not mention or cannot know is kept, or the write is refused.
func TestWorkflowWritesNeverLoseLaterMetadata(t *testing.T) {
	table := WorkflowTable{Columns: map[string]string{"n": "number"}}
	connection := WorkflowSharedConnection{WorkflowConnection: WorkflowConnection{Host: "example.test", Kind: "bearer", Secret: "hive://secret/key"}}
	item := WorkflowLibraryItem{Kind: "template", Content: "{}"}
	candidate := WorkflowCandidate{Version: 3, PackageSHA256: oldArtifact, Profiles: map[string]WorkflowProfile{"default": {}}}
	action := Dict{"label": "Open", "location": "https://example.test"}
	for hive, tc := range map[string]struct {
		stored any
		write  func(*Organization, *UsrMtd) error
	}{
		WorkflowTableHive: {table, func(o *Organization, m *UsrMtd) error { return o.WorkflowPutTable("r", table, "etag-1", m) }},
		WorkflowConnectionHive: {connection, func(o *Organization, m *UsrMtd) error {
			return o.WorkflowPutSharedConnection("r", connection, "etag-1", m)
		}},
		WorkflowLibraryHive: {item, func(o *Organization, m *UsrMtd) error { return o.WorkflowPutLibraryItem("r", item, "etag-1", m) }},
		WorkflowHive: {candidate, func(o *Organization, m *UsrMtd) error {
			return o.WorkflowPutCandidate(t.Context(), "r", candidate, "etag-1", "wv-1", m)
		}},
	} {
		put := func(stored Dict, mtd *UsrMtd) (sent []url.Values, err error) {
			org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					return workflowResponse(200, Dict{"data": tc.stored, "sys_mtd": readSysMtd("etag-1", "wv-1"), "usr_mtd": stored})
				}
				raw, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				form, err := url.ParseQuery(string(raw))
				require.NoError(t, err)
				sent = append(sent, form)
				record := Dict{"guid": testOID, "name": "r", "hive": Dict{"name": hive, "partition": testOID}}
				if hive == WorkflowHive {
					return workflowResponse(200, Dict{"record_id": record, "etag": "etag-2", "write_version": "wv-2"})
				}
				return workflowResponse(200, record)
			})
			return sent, tc.write(org, mtd)
		}
		stored := Dict{"enabled": true, "comment": "old", "ui_actions": []Dict{action}}
		for want, mtd := range map[string]*UsrMtd{
			`{"enabled":true,"expiry":0,"tags":[],"comment":"new","ui_actions":[{"label":"Open","location":"https://example.test"}]}`: {Enabled: true, Comment: "new"},
			`{"enabled":true,"expiry":0,"tags":[],"comment":"new"}`:                                                                   {Enabled: true, Comment: "new", UIActions: []UIAction{}},
		} {
			before := *mtd
			sent, err := put(stored, mtd)
			require.NoError(t, err, hive)
			require.Len(t, sent, 1, hive)
			require.JSONEq(t, want, sent[0].Get("usr_mtd"), hive)
			require.Equal(t, before, *mtd, "the caller's metadata stays as it is")
		}

		later := Dict{"enabled": true, "new_field": "secret value", "ui_actions": []Dict{{"label": "Open", "location": "x", "color": "red"}}}
		sent, err := put(later, &UsrMtd{Enabled: true})
		require.ErrorIs(t, err, ErrWorkflowRequest, hive)
		var refused *WorkflowLaterFieldsError
		require.ErrorAs(t, err, &refused, hive)
		require.Equal(t, []string{"usr_mtd.new_field", "usr_mtd.ui_actions.*.color"}, refused.Fields, hive)
		require.NotContains(t, err.Error(), "secret value")
		require.Empty(t, sent, hive)

		// A record without metadata has nothing to lose.
		for _, stored := range []Dict{nil, {}} {
			sent, err := put(stored, &UsrMtd{Enabled: true})
			require.NoError(t, err, hive)
			require.Len(t, sent, 1, hive)
			require.JSONEq(t, `{"enabled":true,"expiry":0,"tags":[],"comment":""}`, sent[0].Get("usr_mtd"), hive)
		}

		// The service keeps the metadata of a write that sends none.
		sent, err = put(later, nil)
		require.NoError(t, err, hive)
		require.Len(t, sent, 1, hive)
		require.False(t, sent[0].Has("usr_mtd"), hive)
	}
}

// The caller can see what the service sent, and which fields of it are new.
func TestWorkflowAnswersShowUnknownFields(t *testing.T) {
	var seen []WorkflowAnswer
	ctx := WithWorkflowAnswers(t.Context(), func(a WorkflowAnswer) { seen = append(seen, a) })
	body := ""
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, body) })
	at := wf.Occurrence{StepID: "decide", Path: []wf.PathItem{}, Attempt: 1}
	replay := wf.Replay{ReplayID: newArtifact, Revision: "2", State: "different", Comparison: &wf.Comparison{
		State: "different", Added: []string{}, Changed: []string{}, Removed: []string{}, FirstDivergence: &at,
		Divergence: &wf.Divergence{
			Recorded:  &wf.StepSide{State: "completed", Output: json.RawMessage(`{"decision":"raise"}`)},
			Candidate: &wf.StepSide{State: "completed", Output: json.RawMessage(`{"decision":"keep"}`), OutputOmitted: "a_later_reason"},
		},
		Missing: []wf.ReplayGap{{At: &at, Kind: "step", Field: "decide", Reason: "after_divergence"}, {Kind: "run", Reason: "a_later_reason"}},
	}}
	get := func() (*wf.Replay, error) {
		return org.WorkflowGetReplay(ctx, wf.GetReplayRequest{ReplayID: newArtifact})
	}
	body = later(t, replay, "", "comparison")
	got, err := get()
	require.NoError(t, err)
	require.Equal(t, replay, *got)
	require.Len(t, seen, 1)
	require.Equal(t, "get_replay", seen[0].Operation)
	require.JSONEq(t, body, string(seen[0].Body))
	require.Equal(t, []string{"comparison/new_field", "new_field"}, seen[0].UnknownFields)

	body = later(t, replay)
	_, err = get()
	require.NoError(t, err)
	require.Empty(t, seen[1].UnknownFields)

	// An answer that is refused is not shown.
	replay.State = "matched"
	body = later(t, replay)
	_, err = get()
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))
	require.Len(t, seen, 2)

	fleet := WorkflowFleetPage{Items: []WorkflowFleetActivation{testFleetItem(workflowTestOID(2), "a", "ready")}}
	body = later(t, fleet, "", "items")
	_, err = org.WorkflowFleetActivations(ctx, WorkflowFleetRequest{})
	require.NoError(t, err)
	require.Equal(t, "workflows_fleet", seen[2].Operation)
	require.JSONEq(t, body, string(seen[2].Body))
	require.Equal(t, []string{"items/*/new_field", "new_field"}, seen[2].UnknownFields)
}

// A reason or a state may be one that this version does not know.
func TestWorkflowLaterCodes(t *testing.T) {
	answer := func(state, reason string) (*wf.ActivationStatus, error) {
		body, err := json.Marshal(map[string]string{"workflow": "triage", "state": state, "reason": reason})
		require.NoError(t, err)
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, string(body)) })
		return org.WorkflowGetActivationStatus(t.Context(), wf.GetActivationStatusRequest{Workflow: "triage"})
	}
	got, err := answer("blocked", "A_LATER_REASON")
	require.NoError(t, err)
	require.Equal(t, "A_LATER_REASON", got.Reason)
	got, err = answer("a_later_state", "STALE_REFERENCES")
	require.NoError(t, err)
	require.Equal(t, "a_later_state", got.State)
	for _, bad := range [][2]string{{"blocked", "not a code"}, {"blocked", ""}, {"not a state", "STALE_REFERENCES"}} {
		_, err = answer(bad[0], bad[1])
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), bad)
	}
}

// A list deep in an answer may have a value that this version does not know: it
// reaches the caller as text, alone, in a page and in a page of the fleet.
func TestWorkflowLaterValuesDeepInAnswers(t *testing.T) {
	answer := func(v any) *Organization {
		return workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, later(t, v)) })
	}
	stale := &wf.StaleReference{Kind: "a_later_record", Name: "notes"}
	status := wf.ActivationStatus{Workflow: "triage", State: "blocked", Reason: "STALE_REFERENCES", StaleReference: stale}
	one, err := answer(status).WorkflowGetActivationStatus(t.Context(), wf.GetActivationStatusRequest{Workflow: "triage"})
	require.NoError(t, err)
	require.Equal(t, status, *one)
	page := wf.ActivationStatusPage{Items: []wf.ActivationStatus{status}}
	list, err := answer(page).WorkflowListActivationStatus(t.Context(), wf.ListActivationStatusRequest{})
	require.NoError(t, err)
	require.Equal(t, page, *list)
	item := testFleetItem(workflowTestOID(2), "a", "blocked")
	item.Reason, item.StaleReference = "STALE_REFERENCES", stale
	rows, err := answer(WorkflowFleetPage{Items: []WorkflowFleetActivation{item}}).WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
	require.NoError(t, err)
	require.Equal(t, []WorkflowFleetActivation{item}, rows.Items)
}

// A refusal with a field of a later service is the same refusal, and names the
// field without its value.
func TestWorkflowLaterServiceRefusal(t *testing.T) {
	refusal := map[string]any{"error_code": "conflict", "reason_code": "REVISION_CHANGED", "retryable": false}
	status := 409
	refused := func(body string) WorkflowError {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(status, body) })
		_, err := org.WorkflowListRevocations(t.Context(), wf.ListRevocationsRequest{})
		var got *WorkflowError
		require.ErrorAs(t, err, &got)
		return *got
	}
	want, got := refused(later(t, refusal)), refused(later(t, refusal, ""))
	require.Equal(t, "REVISION_CHANGED", want.Reason)
	require.Empty(t, want.UnknownFields)
	require.Equal(t, []string{"new_field"}, got.UnknownFields)
	got.UnknownFields = nil
	require.Equal(t, want, got)

	// The status gives the code when the service's is a later one. The rest stays.
	refusal["error_code"], refusal["message"], refusal["field"] = "a_later_code", "The limit is 5.", "limit"
	refusal["retryable"] = true
	for at, code := range map[int]string{400: "invalid", 409: "conflict", 413: "invalid", 422: "unprocessable"} {
		status = at
		got = refused(later(t, refusal, ""))
		require.Equal(t, []string{code, "REVISION_CHANGED", "limit", "The limit is 5."}, []string{got.Code, got.Reason, got.Field, got.Message})
		require.Equal(t, []string{"new_field"}, got.UnknownFields)
		require.True(t, got.Retryable)
	}
}

// The new request fields are sent, and the answers have the new facts.
func TestWorkflowDayHealthAndStepIO(t *testing.T) {
	var sent map[string]any
	var body any
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		sent = nil
		require.NoError(t, json.NewDecoder(r.Body).Decode(&sent))
		return workflowResponse(200, body)
	})
	health := map[string]any{"workflow": "triage", "active": "0", "waiting": "0", "pending_keys": "0", "queued_events": "0", "lag_ms": 0,
		"starts_last_hour": "0", "events_last_hour": "0", "failures_last_hour": "0", "refusals_last_hour": map[string]any{},
		"thresholds": map[string]any{}, "state": "ok", "alerts": []any{}, "starts_last_day": "5", "failures_last_day": "1",
		"denied_last_hour": "2", "denied_last_day": "3",
		"recent_runs": []any{map[string]any{"run_id": oldArtifact, "state": "failed", "created_ms": 7, "failed_at": map[string]any{"step_id": "send", "use": "http.send@1"}}},
		"triggers":    []any{map[string]any{"kind": "dr", "rules": []string{"general.triage"}}}, "rebuild_required": true, "rebuild_by_ms": 9,
		"connection_problems": map[string]any{"count": 1, "code": "a_later_code"}}
	body = map[string]any{"items": []any{health}}
	page, err := org.WorkflowListHealth(t.Context(), wf.ListHealthRequest{RecentRuns: 3})
	require.NoError(t, err)
	require.EqualValues(t, 3, sent["recent_runs"])
	require.True(t, page.Items[0].RebuildRequired)
	require.EqualValues(t, 9, page.Items[0].RebuildByMS)
	require.Equal(t, []string{"2", "3"}, []string{page.Items[0].DeniedLastHour, page.Items[0].DeniedLastDay})
	require.Equal(t, &wf.ConnectionProblems{Count: 1, Code: "a_later_code"}, page.Items[0].ConnectionProblems)
	require.Equal(t, []wf.RecentRun{{RunID: oldArtifact, State: "failed", CreatedMS: 7, FailedAt: &wf.FailedAt{StepID: "send", Use: "http.send@1"}}}, page.Items[0].RecentRuns)

	body = map[string]any{"items": []any{}}
	_, err = org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{FromMS: 5, UntilMS: 9})
	require.NoError(t, err)
	require.EqualValues(t, 5, sent["from_ms"])
	require.EqualValues(t, 9, sent["until_ms"])

	body = map[string]any{"run_id": oldArtifact, "job_id": newArtifact, "step_id": "enrich", "path": []any{map[string]any{"scope": "each_host", "key": "h1"}},
		"available": false, "reason": "not_evaluated", "input_truncated": false, "output_truncated": false}
	io, err := org.WorkflowGetStepIo(t.Context(), wf.GetStepIoRequest{RunID: oldArtifact, JobID: newArtifact, StepID: "enrich"})
	require.NoError(t, err)
	require.Equal(t, "enrich", sent["step_id"])
	require.Equal(t, "not_evaluated", io.Reason)
	require.Equal(t, []wf.PathItem{{Scope: "each_host", Key: "h1"}}, io.Path)

	// Values of another step, or of one that nobody names, are not the answer.
	reply := body.(map[string]any)
	reply["available"] = true
	delete(reply, "reason")
	for _, step := range []any{"other", nil} {
		reply["step_id"] = step
		if step == nil {
			delete(reply, "step_id")
		}
		_, err = org.WorkflowGetStepIo(t.Context(), wf.GetStepIoRequest{RunID: oldArtifact, JobID: newArtifact, StepID: "enrich"})
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), "%v", step)
	}
	_, err = org.WorkflowGetStepIo(t.Context(), wf.GetStepIoRequest{RunID: oldArtifact, JobID: newArtifact})
	require.NoError(t, err)

	// A refusal has no values. It may leave the step out, but not name another one.
	reply["available"] = false
	for _, reason := range []string{"inspection_disabled", "inspection_no_time", "inspection_expired", "authorization_revoked", "not_evaluated"} {
		reply["reason"] = reason
		delete(reply, "step_id")
		io, err := org.WorkflowGetStepIo(t.Context(), wf.GetStepIoRequest{RunID: oldArtifact, JobID: newArtifact, StepID: "enrich"})
		require.NoError(t, err, reason)
		require.Equal(t, reason, io.Reason)
		reply["step_id"] = "other"
		_, err = org.WorkflowGetStepIo(t.Context(), wf.GetStepIoRequest{RunID: oldArtifact, JobID: newArtifact, StepID: "enrich"})
		require.Equal(t, "invalid_response", WorkflowErrorCode(err), reason)
	}
}
