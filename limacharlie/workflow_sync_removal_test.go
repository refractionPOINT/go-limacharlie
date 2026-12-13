package limacharlie

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// workflowRemovalOrg stores a workflow whose policy uses a shared connection,
// a shared table, its tests record, an AI agent and an identity secret, and
// returns a configuration that replaces every one of them and points the
// policy at the replacements.
func workflowRemovalOrg(t *testing.T) (*MockServer, *Organization, OrgConfig) {
	ms, org := setupMock(t)
	rec := func(data Dict, etag string) HiveData {
		return HiveData{Data: data, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: etag}}
	}
	ms.HiveStore["secret/"+testOID] = map[string]HiveData{"old-id": rec(Dict{"secret": "s"}, "")}
	ms.HiveStore["ai_agent/"+testOID] = map[string]HiveData{"old-agent": rec(Dict{"prompt": "p"}, "")}
	ms.HiveStore[WorkflowConnectionHive+"/"+testOID] = map[string]HiveData{
		"old-conn": rec(Dict{"host": "jira.example.com", "secret": "hive://secret/jira", "kind": "bearer"}, "e-c"),
	}
	ms.HiveStore[WorkflowTableHive+"/"+testOID] = map[string]HiveData{
		"old-table": rec(Dict{"columns": Dict{"h": "string"}, "ttl_seconds": float64(60)}, "e-t"),
	}
	ms.HiveStore[WorkflowLibraryHive+"/"+testOID] = map[string]HiveData{
		"inv": rec(Dict{"kind": "tests", "workflow": "inv", "content": "{}"}, "e-l"),
	}
	ms.HiveStore[WorkflowHive+"/"+testOID] = map[string]HiveData{"inv": rec(Dict{"source": "{}"}, "e-w")}
	ms.HiveStore[WorkflowPolicyHive+"/"+testOID] = map[string]HiveData{"inv": rec(Dict{
		"sha256":             "a",
		"identity":           "hive://secret/old-id",
		"shared_connections": Dict{"jira": "old-conn"},
		"tables":             Dict{"old-table": "write"},
		"require_tests":      true,
		"ai_agents":          []interface{}{"old-agent"},
	}, "e-p")}
	enabled := UsrMtd{Enabled: true}
	cfg := OrgConfig{Version: OrgConfigLatestVersion, Hives: orgSyncHives{
		"secret":               {"new-id": {Data: Dict{"secret": "n"}, UsrMtd: enabled}},
		"ai_agent":             {"new-agent": {Data: Dict{"prompt": "n"}, UsrMtd: enabled}},
		WorkflowConnectionHive: {"new-conn": {Data: Dict{"host": "jira.example.com", "secret": "hive://secret/jira", "kind": "bearer"}, UsrMtd: enabled}},
		WorkflowTableHive:      {"new-table": {Data: Dict{"columns": Dict{"h": "string"}, "ttl_seconds": float64(60)}, UsrMtd: enabled}},
		WorkflowLibraryHive:    {},
		WorkflowHive:           {"inv": {Data: Dict{"source": "{}"}, UsrMtd: enabled}},
		WorkflowPolicyHive: {"inv": {Data: Dict{
			"sha256":             "a",
			"identity":           "hive://secret/new-id",
			"shared_connections": Dict{"jira": "new-conn"},
			"tables":             Dict{"new-table": "write"},
			"ai_agents":          []interface{}{"new-agent"},
		}, UsrMtd: enabled}},
	}}
	return ms, org, cfg
}

func workflowRemovalOpts(continuePast bool) SyncOptions {
	opts := SyncOptions{IsForce: true, ContinuePastRefusedRecords: continuePast, SyncHives: map[string]bool{}}
	for _, h := range []string{"secret", "ai_agent", WorkflowConnectionHive, WorkflowTableHive, WorkflowHive, WorkflowLibraryHive, WorkflowPolicyHive} {
		opts.SyncHives[h] = true
	}
	return opts
}

func requireOldWorkflowRecordsKept(t *testing.T, ms *MockServer) {
	t.Helper()
	require.Contains(t, ms.HiveStore["secret/"+testOID], "old-id")
	require.Contains(t, ms.HiveStore["ai_agent/"+testOID], "old-agent")
	require.Contains(t, ms.HiveStore[WorkflowConnectionHive+"/"+testOID], "old-conn")
	require.Contains(t, ms.HiveStore[WorkflowTableHive+"/"+testOID], "old-table")
	require.Contains(t, ms.HiveStore[WorkflowLibraryHive+"/"+testOID], "inv")
}

var workflowRemovalHives = []string{"secret", "ai_agent", WorkflowConnectionHive, WorkflowTableHive, WorkflowHive, WorkflowLibraryHive, WorkflowPolicyHive}

// A forced push that stops at the first failure removes nothing a stored
// policy still uses when the policy's update fails.
func TestWorkflowForcedPushKeepsPolicyDependenciesOnFailedPolicyWrite(t *testing.T) {
	for name, reply := range map[string][2]interface{}{
		"refused":      {http.StatusBadRequest, refusalBody(WorkflowPolicyHive, "inv")},
		"etag":         {http.StatusConflict, `{"error":"lc_error_code:ETAG_MISMATCH - workflow_policy/inv: etag mismatch","retry":false}`},
		"server error": {http.StatusBadRequest, `{"error":"lc_error_code:INTERNAL - boom","retry":false}`},
	} {
		t.Run(name, func(t *testing.T) {
			ms, org, cfg := workflowRemovalOrg(t)
			log := &hiveReplyLog{}
			log.install(ms, workflowRemovalHives, func(method, hive, key string) (int, string) {
				if method == http.MethodPost && hive == WorkflowPolicyHive {
					return reply[0].(int), reply[1].(string)
				}
				return 0, ""
			})
			_, err := org.SyncPush(cfg, workflowRemovalOpts(false))
			require.Error(t, err)
			for _, ev := range log.list() {
				require.NotContains(t, ev, http.MethodDelete, "nothing is removed before every write succeeded")
			}
			requireOldWorkflowRecordsKept(t, ms)
		})
	}
}

// When every write succeeds, the stale records go, the policy's users first:
// removals run in the reverse of the apply order, after all writes.
func TestWorkflowForcedPushRemovesAfterPolicyWrite(t *testing.T) {
	ms, org, cfg := workflowRemovalOrg(t)
	log := &hiveReplyLog{}
	log.install(ms, workflowRemovalHives, nil)
	_, err := org.SyncPush(cfg, workflowRemovalOpts(false))
	require.NoError(t, err)
	require.Equal(t, []string{
		"POST secret/new-id",
		"POST ai_agent/new-agent",
		"POST " + WorkflowConnectionHive + "/new-conn",
		"POST " + WorkflowTableHive + "/new-table",
		"POST " + WorkflowPolicyHive + "/inv",
		"DELETE " + WorkflowLibraryHive + "/inv",
		"DELETE " + WorkflowTableHive + "/old-table",
		"DELETE " + WorkflowConnectionHive + "/old-conn",
		"DELETE ai_agent/old-agent",
		"DELETE secret/old-id",
	}, log.list())
}

// A push that continues past refusals keeps every record the stored policy
// uses by plain slug when the policy's update is refused.
func TestWorkflowContinuePushKeepsPolicyDependenciesOnRefusedUpdate(t *testing.T) {
	ms, org, cfg := workflowRemovalOrg(t)
	log := &hiveReplyLog{}
	log.install(ms, workflowRemovalHives, func(method, hive, key string) (int, string) {
		if method == http.MethodPost && hive == WorkflowPolicyHive {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	_, report, err := org.SyncPushWithReport(cfg, workflowRemovalOpts(true))
	require.NoError(t, err)
	require.Equal(t, []SyncRefusedRecord{{Hive: WorkflowPolicyHive, Key: "inv", Operation: SyncRecordUpdate, Code: "INVALID",
		Error: "lc_error_code:INVALID - workflow_policy/inv: invalid record"}}, report.Refused)
	users := []string{WorkflowPolicyHive + "/inv"}
	require.ElementsMatch(t, []SyncSkippedRecord{
		{Hive: WorkflowLibraryHive, Key: "inv", Operation: SyncRecordRemove, DependsOn: users},
		{Hive: WorkflowTableHive, Key: "old-table", Operation: SyncRecordRemove, DependsOn: users},
		{Hive: WorkflowConnectionHive, Key: "old-conn", Operation: SyncRecordRemove, DependsOn: users},
		{Hive: "ai_agent", Key: "old-agent", Operation: SyncRecordRemove, DependsOn: users},
		{Hive: "secret", Key: "old-id", Operation: SyncRecordRemove, DependsOn: users},
	}, report.Skipped)
	requireOldWorkflowRecordsKept(t, ms)
}

// A refused removal of a policy keeps its source and what it uses; the
// policy is removed before them.
func TestWorkflowContinuePushKeepsDependenciesOnRefusedPolicyRemoval(t *testing.T) {
	ms, org, cfg := workflowRemovalOrg(t)
	cfg.Hives[WorkflowHive] = SyncHiveConfigData{}
	cfg.Hives[WorkflowPolicyHive] = SyncHiveConfigData{}
	log := &hiveReplyLog{}
	log.install(ms, workflowRemovalHives, func(method, hive, key string) (int, string) {
		if method == http.MethodDelete && hive == WorkflowPolicyHive {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	_, report, err := org.SyncPushWithReport(cfg, workflowRemovalOpts(true))
	require.NoError(t, err)
	require.Len(t, report.Refused, 1)
	require.Equal(t, SyncRecordRemove, report.Refused[0].Operation)
	skipped := map[string][]string{}
	for _, s := range report.Skipped {
		skipped[s.Hive+"/"+s.Key] = s.DependsOn
	}
	users := []string{WorkflowPolicyHive + "/inv"}
	require.Equal(t, map[string][]string{
		WorkflowHive + "/inv":                users,
		WorkflowLibraryHive + "/inv":         users,
		WorkflowTableHive + "/old-table":     users,
		WorkflowConnectionHive + "/old-conn": users,
		"ai_agent/old-agent":                 users,
		"secret/old-id":                      users,
	}, skipped)
	require.Contains(t, ms.HiveStore[WorkflowHive+"/"+testOID], "inv")
	requireOldWorkflowRecordsKept(t, ms)
}

// A policy update waits on the shared records it starts using: when the new
// connection is refused, the policy is skipped and keeps the old one.
func TestWorkflowContinuePushHoldsPolicyBehindRefusedConnection(t *testing.T) {
	ms, org, cfg := workflowRemovalOrg(t)
	log := &hiveReplyLog{}
	log.install(ms, workflowRemovalHives, func(method, hive, key string) (int, string) {
		if method == http.MethodPost && hive == WorkflowConnectionHive && key == "new-conn" {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	_, report, err := org.SyncPushWithReport(cfg, workflowRemovalOpts(true))
	require.NoError(t, err)
	require.Contains(t, report.Skipped, SyncSkippedRecord{Hive: WorkflowPolicyHive, Key: "inv", Operation: SyncRecordUpdate,
		DependsOn: []string{WorkflowConnectionHive + "/new-conn"}})
	require.NotContains(t, log.list(), "POST "+WorkflowPolicyHive+"/inv")
	require.Equal(t, "old-conn", ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["inv"].Data["shared_connections"].(Dict)["jira"])
	requireOldWorkflowRecordsKept(t, ms)
}

func TestWorkflowPolicyRecordReferences(t *testing.T) {
	for name, data := range map[string]map[string]interface{}{
		"json": {
			"shared_connections": map[string]interface{}{"a": "c1", "b": "c2"},
			"tables":             map[string]interface{}{"t1": "read"},
			"require_tests":      true,
			"ai_agents":          []interface{}{"ag"},
			"identity":           "hive://secret/id",
		},
		"yaml": {
			"shared_connections": map[interface{}]interface{}{"a": "c1", "b": "c2"},
			"tables":             map[interface{}]interface{}{"t1": "read"},
			"require_tests":      true,
			"ai_agents":          []string{"ag"},
			"identity":           "hive://secret/id",
		},
	} {
		require.Equal(t, []string{
			"ai_agent/ag", "secret/id",
			WorkflowHive + "/inv", WorkflowConnectionHive + "/c1", WorkflowConnectionHive + "/c2",
			WorkflowLibraryHive + "/inv", WorkflowTableHive + "/t1",
		}, recordReferences(WorkflowPolicyHive, "inv", data), name)
	}
	// Without require_tests the tests record is not used; malformed fields
	// name nothing.
	require.Equal(t, []string{WorkflowHive + "/inv"}, recordReferences(WorkflowPolicyHive, "inv", map[string]interface{}{
		"require_tests": false, "shared_connections": []interface{}{"x"}, "tables": "t", "ai_agents": map[string]interface{}{"a": "b"},
	}))
	// Only a policy names records by plain slug.
	require.Empty(t, recordReferences(WorkflowHive, "inv", map[string]interface{}{"shared_connections": map[string]interface{}{"a": "c"}}))
}

// Requests that carry caller values never print them when formatted.
func TestWorkflowRequestValuesRedacted(t *testing.T) {
	const secretValue = "do-not-log-me"
	preview := WorkflowPreviewRequest{Workflow: "inv", Step: "a", Inputs: map[string]any{"sid": secretValue}}
	change := WorkflowChangeRecordRequest{Table: "t", Key: "k", Value: map[string]any{"h": secretValue}}
	for _, v := range []interface{}{preview, &preview, change, &change} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			require.NotContains(t, fmt.Sprintf(verb, v), secretValue, verb)
		}
	}
	require.Contains(t, fmt.Sprintf("%+v", preview), "WorkflowInputValues(1 redacted)")
	require.Contains(t, fmt.Sprintf("%+v", change), "WorkflowRecordValue(1 redacted)")
}

type rowCount int16

func TestValidateWorkflowTableRowNumbers(t *testing.T) {
	table := WorkflowTable{Columns: map[string]string{"n": "number"}, TTLSeconds: 60}
	for _, v := range []any{int8(-1), int16(2), int32(3), int64(4), int(5), uint(6), uint8(7), uint16(8), uint32(9), uint64(10),
		float32(1.5), 2.5, rowCount(3), json.Number("12"), json.Number("-1.5e3"), json.Number("0")} {
		require.NoError(t, ValidateWorkflowTableRow(table, map[string]any{"n": v}), "%T %v", v, v)
	}
	for _, v := range []any{json.Number("abc"), json.Number(""), json.Number("NaN"), json.Number("Inf"), json.Number("0x10"),
		json.Number("1e400"), json.Number(`"1"`), json.Number("01"), json.Number("1 "), json.Number("true"),
		math.NaN(), math.Inf(1), float32(math.Inf(-1)), "1", true, []any{1}} {
		require.Error(t, ValidateWorkflowTableRow(table, map[string]any{"n": v}), "%T %v", v, v)
	}
}
