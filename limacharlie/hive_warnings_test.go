package limacharlie

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const warnedChannel = "monitor.channel: Feedback has no channel with the name ops in this organization"

// warnAbout makes the mock answer a data write of these policies with
// warnings beside the receipt, as the API does.
func warnAbout(ms *MockServer, names ...string) {
	const route = "/v1/hive/workflow_policy/"
	ms.CustomHandlers[route] = func(w http.ResponseWriter, req *http.Request) {
		answer := httptest.NewRecorder()
		ms.handleHive(answer, req)
		body := answer.Body.Bytes()
		for _, name := range names {
			if req.Method == http.MethodPost && answer.Code == http.StatusOK && strings.HasSuffix(req.URL.Path, "/"+name+"/data") {
				receipt := map[string]any{}
				_ = json.Unmarshal(body, &receipt)
				receipt["warnings"] = []any{
					map[string]any{"code": "channel_not_found", "field": "monitor.channel", "message": warnedChannel},
					map[string]any{"code": "later", "field": "queue", "message": "queue: a", "more": 1},
				}
				body, _ = json.Marshal(receipt)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.Code)
		_, _ = w.Write(body)
	}
}

func warningsOf(name, operation string) []SyncRecordWarning {
	return []SyncRecordWarning{
		{HiveWarning: HiveWarning{Code: "channel_not_found", Field: "monitor.channel", Message: warnedChannel}, Hive: WorkflowPolicyHive, Key: name, Operation: operation},
		{HiveWarning: HiveWarning{Code: "later", Field: "queue", Message: "queue: a"}, Hive: WorkflowPolicyHive, Key: name, Operation: operation},
	}
}

func TestSyncPushReportsTheWarningsAboutARecordItWrote(t *testing.T) {
	for _, goOn := range []bool{false, true} {
		ms, org := setupMock(t)
		warnAbout(ms, "contain")
		opts := continueOpts(WorkflowPolicyHive)
		opts.ContinuePastRefusedRecords = goOn
		push := func(value string, dry bool) SyncPushReport {
			t.Helper()
			opts.IsDryRun = dry
			_, report, err := org.SyncPushWithReport(OrgConfig{Version: 3, Hives: orgSyncHives{WorkflowPolicyHive: {
				"contain": {Data: Dict{"n": value}, UsrMtd: UsrMtd{Enabled: true}},
				"other":   {Data: Dict{"n": value}, UsrMtd: UsrMtd{Enabled: true}},
			}}}, opts)
			require.NoError(t, err)
			require.False(t, report.IsPartial())
			return report
		}
		require.Empty(t, push("a", true).Warnings)
		require.Equal(t, warningsOf("contain", SyncRecordAdd), push("a", false).Warnings)
		require.Equal(t, warningsOf("contain", SyncRecordUpdate), push("b", false).Warnings)

		// Nothing is written now, so nothing is said, and the report is as before.
		raw, err := json.Marshal(push("b", false))
		require.NoError(t, err)
		require.JSONEq(t, `{"refused": [], "skipped": []}`, string(raw))
	}
}

// The next push doesn't write the record again, so what was said about it must
// not be lost with the failure.
func TestSyncPushKeepsTheWarningsWhenALaterRecordFails(t *testing.T) {
	ms, org := setupMock(t)
	warnAbout(ms, "contain")
	taken := ms.CustomHandlers["/v1/hive/workflow_policy/"]
	ms.CustomHandlers["/v1/hive/workflow_policy/"] = func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/later/") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(refusalBody(WorkflowPolicyHive, "later")))
			return
		}
		taken(w, req)
	}
	conf := OrgConfig{Version: 3, Hives: orgSyncHives{WorkflowPolicyHive: {
		"contain": {Data: Dict{"n": "a"}, UsrMtd: UsrMtd{Enabled: true}},
		"later":   {Data: Dict{"n": "a"}, UsrMtd: UsrMtd{Enabled: true}},
	}}}
	_, report, err := org.SyncPushWithReport(conf, SyncOptions{SyncHives: map[string]bool{WorkflowPolicyHive: true}})
	require.Error(t, err)
	require.Equal(t, warningsOf("contain", SyncRecordAdd), report.Warnings)
	require.Empty(t, report.Refused)
}

// A warning is beside a write that is done. An answer that fails to decode would
// have the client send the write again.
func TestAWarningThatCannotBeReadRepeatsNoWrite(t *testing.T) {
	for raw, want := range map[string]int{
		`"x"`: 0, `{}`: 0, `null`: 0, `[1, "a", null, {"message": 1}, {"code": "c"}, {"code": "c", "message": "m"}]`: 1,
	} {
		ms, org := setupMock(t)
		writes := 0
		ms.CustomHandlers["/v1/hive/workflow_policy/"] = func(w http.ResponseWriter, _ *http.Request) {
			writes++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"guid": "g", "warnings": ` + raw + `}`))
		}
		resp, err := NewHiveClient(org).Add(HiveArgs{HiveName: WorkflowPolicyHive, PartitionKey: testOID, Key: "contain", Data: Dict{"n": "a"}})
		require.NoError(t, err, raw)
		require.Equal(t, "g", resp.Guid, raw)
		require.Len(t, resp.Warnings, want, raw)
		require.Equal(t, 1, writes, raw)

		var answer hiveBatchResponses
		require.NoError(t, json.Unmarshal([]byte(`{"responses": [{"data": {"guid": "g"}, "warnings": `+raw+`}]}`), &answer), raw)
		require.Len(t, answer.Responses[0].Warnings, want, raw)
	}
}

func TestHiveWritesHaveTheWarnings(t *testing.T) {
	ms, org := setupMock(t)
	warnAbout(ms, "contain")
	for name, want := range map[string]int{"contain": 2, "other": 0} {
		resp, err := NewHiveClient(org).Add(HiveArgs{HiveName: WorkflowPolicyHive, PartitionKey: testOID, Key: name, Data: Dict{"n": "a"}})
		require.NoError(t, err)
		require.Len(t, resp.Warnings, want)
	}

	var answer hiveBatchResponses
	require.NoError(t, json.Unmarshal([]byte(`{"responses": [
		{"Data": {"guid": "g"}, "Error": null, "warnings": [{"code": "channel_unusable", "field": "monitor.channel", "message": "m"}]},
		{"Data": {"guid": "h"}, "Error": null}
	]}`), &answer))
	require.Equal(t, HiveWarnings{{Code: "channel_unusable", Field: "monitor.channel", Message: "m"}}, answer.Responses[0].Warnings)
	require.Equal(t, Dict{"guid": "g"}, answer.Responses[0].Data)
	require.Empty(t, answer.Responses[1].Warnings)
}
