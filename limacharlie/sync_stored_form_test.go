package limacharlie

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A workflow and its policy as somebody writes them by hand: rules by their
// short name, and values in the other spellings that YAML allows.
const handWrittenWorkflow = `version: 3
hives:
  workflow:
    triage:
      data:
        version: 3
        package_sha256: aa
        profiles:
          default: {tables: {}, config: {ratio: 1.0, big: 1e3, hex: 0x10, text: "1.0", list: [b, a], nested: {on: true}}}
      usr_mtd: {enabled: true}
  workflow_policy:
    triage:
      data:
        version: 3
        package_sha256: aa
        profile: default
        profile_sha256: bb
        dr_rules: [start, general.other, managed.third, service.fourth, my.rule]
        http_hosts: []
        extensions: [ext-b, ext-a]
        limits: {run_seconds: 60, cost_micros: "1000"}
        paused: false
      usr_mtd: {enabled: true}
`

func TestSyncWorkflowsWritesNothingWhenNothingChanged(t *testing.T) {
	ms, org := setupMock(t)
	opts := SyncOptions{SyncHives: map[string]bool{WorkflowHive: true, WorkflowPolicyHive: true}, IncludeLoader: LocalFileIncludeLoader}
	push := func(config string) []OrgSyncOperation {
		t.Helper()
		ms.ResetCalls()
		path := filepath.Join(t.TempDir(), "org.yaml")
		require.NoError(t, os.WriteFile(path, []byte(config), 0600))
		ops, err := org.SyncPushFromFiles(path, opts)
		require.NoError(t, err)
		return ops
	}
	storedPolicy := func() HiveData { return ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["triage"] }
	allRules := []interface{}{"general.start", "general.other", "managed.third", "service.fourth", "general.my.rule"}

	push(handWrittenWorkflow)
	require.Len(t, hiveWrites(ms), 2)
	require.Equal(t, allRules, storedPolicy().Data["dr_rules"], "the mock stores rules like the API")

	unchanged := func(what string, ops []OrgSyncOperation) {
		t.Helper()
		require.Empty(t, hiveWrites(ms), what)
		require.Len(t, ops, 2, what)
		for _, op := range ops {
			require.False(t, op.IsAdded, "%s: %s reported as changed", what, op.ElementName)
		}
	}
	unchanged("the same file again", push(handWrittenWorkflow))
	unchanged("the rule by its full name", push(strings.Replace(handWrittenWorkflow, "[start,", "[general.start,", 1)))

	// What the API returned after the write.
	fetched, err := org.SyncFetch(opts)
	require.NoError(t, err)
	ms.ResetCalls()
	ops, err := org.SyncPushFromFiles(writeConfig(t, fetched), opts)
	require.NoError(t, err)
	unchanged("an export", ops)

	// A policy stored before the API completed the names.
	old := storedPolicy()
	old.Data = Dict{}
	for k, v := range storedPolicy().Data {
		old.Data[k] = v
	}
	old.Data["dr_rules"] = []interface{}{"start", "other", "managed.third", "service.fourth", "my.rule"}
	ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["triage"] = old
	unchanged("a policy stored with short names", push(handWrittenWorkflow))

	for what, config := range map[string]string{
		"another rule":                       strings.Replace(handWrittenWorkflow, "[start,", "[begin,", 1),
		"the same rule in another namespace": strings.Replace(handWrittenWorkflow, "[start,", "[managed.start,", 1),
		"one rule less":                      strings.Replace(handWrittenWorkflow, "[start,", "[", 1),
		"no rules":                           strings.Replace(handWrittenWorkflow, "[start, general.other, managed.third, service.fourth, my.rule]", "[]", 1),
	} {
		push(config)
		require.Len(t, hiveWrites(ms), 1, what)
		push(handWrittenWorkflow)
		require.Equal(t, allRules, storedPolicy().Data["dr_rules"], what)
	}
}

// Sync never changes the configuration it was given, and leaves a value of
// another type for the API to refuse.
func TestStoredFormLeavesTheRecordAlone(t *testing.T) {
	names := []string{"start"}
	record := SyncHiveData{Data: Dict{"dr_rules": names}}
	require.Equal(t, []interface{}{"general.start"}, record.inStoredForm(WorkflowPolicyHive).Data["dr_rules"])
	require.Equal(t, []string{"start"}, names)
	require.Equal(t, names, record.Data["dr_rules"])
	require.Equal(t, record, record.inStoredForm(WorkflowHive))

	for _, value := range []interface{}{nil, "start", 5, []interface{}{5, ""}} {
		record := SyncHiveData{Data: Dict{"dr_rules": value}}
		require.Equal(t, record, record.inStoredForm(WorkflowPolicyHive))
	}
	require.Nil(t, SyncHiveData{}.inStoredForm(WorkflowPolicyHive).Data)
}
