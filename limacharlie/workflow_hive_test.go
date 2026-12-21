package limacharlie

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkflowHiveWireAndPresence(t *testing.T) {
	valid := fmt.Sprintf(`{"version":3,"package_sha256":%q,"profiles":{"default":{"config":{"threshold":0,"allowed":false}}}}`, newArtifact)
	c, e := ParseWorkflowCandidate([]byte(valid), testOID)
	require.NoError(t, e)
	require.False(t, c.Profiles["default"].Config["allowed"].(bool))
	empty := strings.Replace(valid, `"config":{"threshold":0,"allowed":false}`, `"connections":{},"config":{},"tables":{},"children":{},"targets":{}`, 1)
	c, e = ParseWorkflowCandidate([]byte(empty), testOID)
	require.NoError(t, e)
	b, e := json.Marshal(c)
	require.NoError(t, e)
	require.JSONEq(t, fmt.Sprintf(`{"version":3,"package_sha256":%q,"profiles":{"default":{}}}`, newArtifact), string(b))
	for _, raw := range []string{
		strings.Replace(valid, "threshold", "require_review", 1), strings.Replace(valid, "threshold", "api_key", 1), strings.Replace(valid, "threshold", "secret", 1),
		strings.Replace(valid, "false", "null", 1), strings.Replace(valid, "3,", "3.0,", 1), strings.Replace(valid, "3,", "3e0,", 1), strings.Replace(valid, "profiles", "PROFILES", 1),
		strings.Replace(valid, `"threshold"`, `"threshold":0,"threshold"`, 1), strings.Replace(valid, "false", `"hive://secret/hidden"`, 1),
		strings.Replace(valid, `"config"`, fmt.Sprintf(`"targets":{"here":%q},"config"`, testOID), 1),
		`{"source":"{}"}`,
	} {
		_, e := ParseWorkflowCandidate([]byte(raw), testOID)
		require.Error(t, e, raw)
	}
	raw := fmt.Sprintf(`{"version":3,"package_sha256":%q,"profile":"default","profile_sha256":%q,"allow_manual":false,"inspect_seconds":0,"operations":[],"targets":{},"monitor":{"failures":false,"slow_seconds":10}}`, newArtifact, oldArtifact)
	p, e := ParseWorkflowPolicy([]byte(raw), testOID)
	require.NoError(t, e)
	result, e := json.Marshal(p)
	require.NoError(t, e)
	require.JSONEq(t, raw, string(result))
	for _, field := range []string{`"sha256":"x"`, `"organization_keys":[]`, `"Identity":"x"`, `"identity":"credential"`, `"limits":{"provider_calls":0}`, `"limits":{"provider_calls":1.0}`, `"limits":{"cost_micros":"0"}`, `"inspect_seconds":1e0`} {
		_, e := ParseWorkflowPolicy([]byte(strings.Replace(raw, `"inspect_seconds":0`, field, 1)), testOID)
		require.Error(t, e, field)
	}
}

func TestWorkflowOrdinaryHiveSync(t *testing.T) {
	ms, org := setupMock(t)
	opts := SyncAll()
	for _, h := range OptInSyncHives {
		require.NotContains(t, KnownHives, h)
		require.False(t, opts.SyncHives[h])
	}
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{
		WorkflowHive:       {"demo": {Data: Dict{"version": 3, "package_sha256": newArtifact, "profiles": Dict{"default": Dict{}}}}},
		WorkflowPolicyHive: {"demo": {Data: Dict{"version": 3, "package_sha256": newArtifact, "profile": "default", "profile_sha256": oldArtifact}, UsrMtd: UsrMtd{Enabled: true}}},
	}}
	log := &hiveReplyLog{}
	log.install(ms, OptInSyncHives, nil)
	opts = continueOpts(WorkflowHive, WorkflowPolicyHive)
	opts.IsDryRun = true
	_, err := org.SyncPush(cfg, opts)
	require.NoError(t, err)
	require.Empty(t, log.list())
	opts.IsDryRun = false
	for range 2 {
		_, err = org.SyncPush(cfg, opts)
		require.NoError(t, err)
		require.Equal(t, []string{"POST workflow/demo", "POST workflow_policy/demo"}, log.list())
	}
	opts = continueOpts(WorkflowPolicyHive)
	opts.IsForce = true
	cfg.Hives[WorkflowPolicyHive] = SyncHiveConfigData{}
	_, err = org.SyncPush(cfg, opts)
	require.NoError(t, err)
	require.Contains(t, ms.HiveStore[WorkflowHive+"/"+testOID], "demo")
	require.Empty(t, ms.HiveStore[WorkflowPolicyHive+"/"+testOID])
}
