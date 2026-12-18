package limacharlie

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowHiveWireAndPresence(t *testing.T) {
	valid := fmt.Sprintf(`{"version":2,"candidate_artifact_sha256":%q,"profiles":{"default":{"config":{"threshold":0,"allowed":false}}}}`, newArtifact)
	c, e := ParseWorkflowCandidate([]byte(valid), testOID)
	require.NoError(t, e)
	require.False(t, c.Profiles["default"].Config["allowed"].(bool))
	empty := strings.Replace(valid, `"config":{"threshold":0,"allowed":false}`, `"connections":{},"config":{},"tables":{},"children":{},"targets":{}`, 1)
	c, e = ParseWorkflowCandidate([]byte(empty), testOID)
	require.NoError(t, e)
	b, e := json.Marshal(c)
	require.NoError(t, e)
	require.JSONEq(t, empty, string(b))
	for _, raw := range []string{
		strings.Replace(valid, "threshold", "require_review", 1), strings.Replace(valid, "threshold", "api_key", 1), strings.Replace(valid, "threshold", "secret", 1),
		strings.Replace(valid, "false", "null", 1), strings.Replace(valid, "2,", "2.0,", 1), strings.Replace(valid, "2,", "2e0,", 1), strings.Replace(valid, "profiles", "PROFILES", 1),
		strings.Replace(valid, `"threshold"`, `"threshold":0,"threshold"`, 1), strings.Replace(valid, "false", `"hive://secret/hidden"`, 1),
		strings.Replace(valid, `"config"`, fmt.Sprintf(`"targets":{"here":%q},"config"`, testOID), 1),
		`{"source":"{}"}`,
	} {
		_, e := ParseWorkflowCandidate([]byte(raw), testOID)
		require.Error(t, e, raw)
	}
	raw := fmt.Sprintf(`{"version":2,"approved_artifact_sha256":%q,"bindings_sha256":%q,"allow_manual":false,"inspect_seconds":0,"operations":[],"targets":{},"monitor":{"failures":false,"slow_seconds":10}}`, newArtifact, oldArtifact)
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

func TestWorkflowSyncRejectsUnreviewedPolicyAndPruning(t *testing.T) {
	ms, org := setupMock(t)
	h := WorkflowPolicyHive + "/" + testOID
	source := Dict{"version": 2, "candidate_artifact_sha256": newArtifact, "profiles": Dict{"default": Dict{}}}
	grant := Dict{"version": 2, "approved_artifact_sha256": newArtifact, "bindings_sha256": oldArtifact, "allow_manual": true}
	conf := OrgConfig{Version: 3, Hives: orgSyncHives{WorkflowHive: {"triage": {Data: source, UsrMtd: UsrMtd{Enabled: true}}}, WorkflowPolicyHive: {"triage": {Data: grant, UsrMtd: UsrMtd{Enabled: true}}}}}
	opts := WithWorkflowSync(SyncOptions{}, true, true)
	_, e := org.SyncPush(conf, opts)
	require.ErrorIs(t, e, ErrWorkflowRequest)
	require.Empty(t, ms.HiveStore)
	sourceOnly := WithWorkflowSync(opts, true, false)
	require.True(t, opts.SyncHives[WorkflowPolicyHive])
	require.False(t, sourceOnly.SyncHives[WorkflowPolicyHive])
	_, e = org.SyncPush(conf, sourceOnly)
	require.NoError(t, e)
	require.Empty(t, ms.HiveStore[h])
	require.Contains(t, ms.HiveStore[WorkflowHive+"/"+testOID], "triage")
	for _, flag := range []string{"force", "skip", "continue", "ignore"} {
		o := sourceOnly
		o.IsForce = flag == "force"
		o.SkipUnauthorizedHives = flag == "skip"
		o.ContinuePastRefusedRecords = flag == "continue"
		o.IsIgnoreInaccessible = flag == "ignore"
		_, e = org.SyncPush(conf, o)
		require.ErrorIs(t, e, ErrWorkflowRequest)
		require.Empty(t, ms.HiveStore[h])
	}
	for _, hive := range OptInSyncHives {
		require.NotContains(t, KnownHives, hive)
	}
}

func TestWorkflowPinAndPolicySync(t *testing.T) {
	ms, org := setupMock(t)
	s := newFleetStore(testOID, &atomic.Int64{}, &atomic.Int64{})
	ms.HiveStore[WorkflowHive+"/"+testOID] = map[string]HiveData{"triage": s.source}
	ms.HiveStore[WorkflowPolicyHive+"/"+testOID] = map[string]HiveData{"triage": s.policy}
	ms.CustomHandlers["/v1/workflows/"] = func(w http.ResponseWriter, r *http.Request) {
		s.policy = ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["triage"]
		r.Header.Set("Authorization", "Bearer "+testOID)
		resp, e := s.handle(r)
		if e != nil {
			t.Error(e)
			return
		}
		defer resp.Body.Close()
		var v any
		_ = json.NewDecoder(resp.Body).Decode(&v)
		w.WriteHeader(resp.StatusCode)
		_ = json.NewEncoder(w).Encode(v)
	}
	a := WorkflowApproval{Profile: "default", ReleaseSHA256: s.after.ReleaseSHA256, ProofSHA256: s.after.ProofSHA256, Revision: "2", PolicyETag: "policy", ExpectedVersion: "policy-v1"}
	var data Dict
	b, _ := json.Marshal(s.after.Policy)
	require.NoError(t, json.Unmarshal(b, &data))
	conf := OrgConfig{Version: 3, Hives: orgSyncHives{WorkflowPolicyHive: {"triage": {Data: data, UsrMtd: s.policy.UsrMtd}}}}
	opts := WithWorkflowSync(SyncOptions{WorkflowApprovals: map[string]WorkflowApproval{"triage": a}}, false, true)
	opts.IsDryRun = true
	ops, e := org.SyncPush(conf, opts)
	require.NoError(t, e)
	require.True(t, ops[0].WorkflowPreparationUnverified)
	require.Zero(t, s.prepares)
	stale := a
	stale.PolicyETag = "different"
	opts.WorkflowApprovals["triage"] = stale
	_, e = org.SyncPush(conf, opts)
	require.ErrorIs(t, e, ErrWorkflowRecordChanged)
	opts.WorkflowApprovals["triage"] = a
	opts.IsDryRun = false
	s.after.State = "revoked"
	_, e = org.SyncPush(conf, opts)
	require.Error(t, e)
	s.after.State = "ready"
	_, e = org.SyncPush(conf, opts)
	require.NoError(t, e)
	require.Equal(t, 1, s.prepares)
	stored := ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["triage"]
	require.True(t, workflowEqual(stored.Data, s.after.Policy))
	a.PolicyETag = stored.SysMtd.Etag
	a.ExpectedVersion = stored.SysMtd.WriteVersion
	opts.WorkflowApprovals["triage"] = a
	_, e = org.SyncPush(conf, opts)
	require.NoError(t, e)
	require.Equal(t, 2, s.prepares)
	require.Equal(t, a.PolicyETag, ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["triage"].SysMtd.Etag)
	stored.Data["allow_manual"] = false
	_, e = org.SyncPush(conf, opts)
	require.Error(t, e)
	require.False(t, ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["triage"].Data["allow_manual"].(bool))
}

func TestWorkflowStageAndResume(t *testing.T) {
	b, e := wf.Decode[wf.Bundle](decisionPackage)
	require.NoError(t, e)
	digest, _ := wf.Digest(b.Manifest)
	s := newFleetStore(testOID, &atomic.Int64{}, &atomic.Int64{})
	s.after = testRelease(testOID, digest)
	s.source.Data["candidate_artifact_sha256"] = oldArtifact
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/packages/"+digest) {
			return workflowResponse(200, wf.Artifact{Manifest: b.Manifest, ArtifactSHA256: digest, ProvenanceSHA256: oldArtifact})
		}
		return s.handle(r)
	})
	f, e := NewWorkflowFleet(WorkflowRollout{Version: 2, Workflow: "triage", ArtifactSHA256: digest, Stages: []WorkflowRolloutStage{{Name: "pilot", Orgs: []string{testOID}, Profile: "default", PreviousArtifactSHA256: oldArtifact}}}, map[string]*Organization{testOID: org})
	require.NoError(t, e)
	opts := WorkflowFleetOptions{Mode: WorkflowFleetDryRun}
	_, e = f.Stage(t.Context(), "pilot", nil, opts)
	require.NoError(t, e)
	require.Zero(t, s.writes)
	require.Zero(t, s.prepares)
	opts.Mode = WorkflowFleetExecute
	opts.OperationID = "stage"
	opts.Checkpoint = func(WorkflowOrgChange) error { return nil }
	res, e := f.Stage(t.Context(), "pilot", nil, opts)
	require.NoError(t, e)
	require.True(t, res.Complete())
	require.Equal(t, digest, s.source.Data["candidate_artifact_sha256"])
	require.True(t, workflowEqual(s.before.Policy, s.policy.Data))
	require.Equal(t, 1, s.writes)
	opts.Prior = map[string]WorkflowOrgChange{testOID: res.Changes[0]}
	_, e = f.Stage(t.Context(), "pilot", nil, opts)
	require.NoError(t, e)
	require.Equal(t, 1, s.prepares)
	require.Equal(t, 1, s.writes)
}
