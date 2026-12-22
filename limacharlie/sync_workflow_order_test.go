package limacharlie

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func workflowRecordWith(profile string, children ...string) SyncHiveData {
	pins := map[string]interface{}{}
	for _, name := range children {
		pins[name] = "sha"
	}
	return SyncHiveData{
		Data:   Dict{"version": 3, "profiles": map[string]interface{}{profile: map[string]interface{}{"children": pins}}},
		UsrMtd: UsrMtd{Enabled: true},
	}
}

func policyOf(profile string) SyncHiveData {
	return SyncHiveData{Data: Dict{"version": 3, "profile": profile}, UsrMtd: UsrMtd{Enabled: true}}
}

func TestWorkflowPoliciesFollowTheirChildren(t *testing.T) {
	policies := func(names ...string) SyncHiveConfigData {
		out := SyncHiveConfigData{}
		for _, n := range names {
			out[n] = policyOf("default")
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		hives orgSyncHives
		want  []string
	}{
		{"no children: by name", orgSyncHives{
			WorkflowHive:       {"b": workflowRecordWith("default"), "a": workflowRecordWith("default")},
			WorkflowPolicyHive: policies("b", "a"),
		}, []string{"a", "b"}},
		{"grandchildren first, a shared child once", orgSyncHives{
			WorkflowHive: {
				"a": workflowRecordWith("default", "z", "m"),
				"b": workflowRecordWith("default", "z"),
				"m": workflowRecordWith("default", "z"),
				"z": workflowRecordWith("default"),
			},
			WorkflowPolicyHive: policies("a", "b", "m", "z"),
		}, []string{"z", "m", "a", "b"}},
		{"a child outside the configuration", orgSyncHives{
			WorkflowHive:       {"a": workflowRecordWith("default", "elsewhere")},
			WorkflowPolicyHive: policies("a", "b"),
		}, []string{"a", "b"}},
		{"children of a profile the policy does not select", orgSyncHives{
			WorkflowHive:       {"a": workflowRecordWith("other", "b"), "b": workflowRecordWith("default")},
			WorkflowPolicyHive: policies("a", "b"),
		}, []string{"a", "b"}},
		{"workflows that name each other end", orgSyncHives{
			WorkflowHive:       {"a": workflowRecordWith("default", "b"), "b": workflowRecordWith("default", "a")},
			WorkflowPolicyHive: policies("a", "b"),
		}, []string{"b", "a"}},
		{"no workflow records: by name", orgSyncHives{
			WorkflowPolicyHive: policies("b", "a"),
		}, []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, orderedHiveKeys(tc.hives, WorkflowPolicyHive))
		})
	}
	// Only policies follow the children: drafts are written by name.
	hives := orgSyncHives{WorkflowHive: {"a": workflowRecordWith("default", "b"), "b": workflowRecordWith("default")}}
	require.Equal(t, []string{"a", "b"}, orderedHiveKeys(hives, WorkflowHive))
}

// A push of a new parent and child, read from a YAML file and with the parent
// first by name, reaches the API child first. The API refuses a parent whose
// child is not active, so the push also passes without the option to continue
// past refusals.
func TestSyncPushActivatesChildWorkflowFirst(t *testing.T) {
	var cfg OrgConfig
	require.NoError(t, yaml.Unmarshal([]byte(`
version: 3
hives:
  workflow:
    alert-storm:
      data: {version: 3, profiles: {default: {children: {tracker: abc}}}}
      usr_mtd: {enabled: true}
    tracker:
      data: {version: 3, profiles: {default: {}}}
      usr_mtd: {enabled: true}
  workflow_policy:
    alert-storm:
      data: {version: 3, profile: default}
      usr_mtd: {enabled: true}
    tracker:
      data: {version: 3, profile: default}
      usr_mtd: {enabled: true}
`), &cfg))
	ms, org := setupMock(t)
	log := &hiveReplyLog{}
	log.install(ms, []string{WorkflowHive, WorkflowPolicyHive}, func(method, hive, key string) (int, string) {
		if method == http.MethodPost && hive == WorkflowPolicyHive && key == "alert-storm" {
			for _, e := range log.list() {
				if e == "POST "+WorkflowPolicyHive+"/tracker" {
					return 0, ""
				}
			}
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	opts := continueOpts(WorkflowHive, WorkflowPolicyHive)
	opts.ContinuePastRefusedRecords = false
	_, err := org.SyncPush(cfg, opts)
	require.NoError(t, err)
	require.Equal(t, []string{
		"POST workflow/alert-storm", "POST workflow/tracker",
		"POST workflow_policy/tracker", "POST workflow_policy/alert-storm",
	}, log.list())
}
