package limacharlie

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

type workflowRoundTrip func(*http.Request) (*http.Response, error)

func (fn workflowRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func workflowResponse(status int, data any) (*http.Response, error) {
	var b []byte
	if raw, ok := data.(string); ok {
		b = []byte(raw)
	} else {
		var e error
		b, e = json.Marshal(data)
		if e != nil {
			return nil, e
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(b))}, nil
}

func workflowTestOrg(id string, rt workflowRoundTrip) *Organization {
	return &Organization{client: &Client{baseURL: "https://workflow.invalid", options: ClientOptions{OID: id, JWT: id}, httpClient: &http.Client{Transport: rt}}}
}

func workflowTestOID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

var oldArtifact = wf.Hash([]byte("old"))
var newArtifact = wf.Hash([]byte("new"))

func testRelease(id, artifact string) wf.Release {
	b := wf.Hash([]byte("profile/" + id + artifact))
	p := wf.Policy{Version: 2, ApprovedArtifactSHA256: artifact, BindingsSHA256: b, AllowManual: true, Owner: "integrations", RequireReview: true}
	return wf.Release{Policy: p, Workflow: "triage", PolicyEtag: "historic", ProofSHA256: wf.Hash([]byte("proof")), ArtifactSHA256: artifact, BindingsSHA256: b, Revision: "2", GrantCeilingSHA256: wf.Hash([]byte("grant")), GatePolicySHA256: wf.Hash([]byte("gate")), ReleaseSHA256: wf.Hash([]byte("opaque-incarnation/" + id + artifact)), State: "ready", Blockers: []string{}}
}

type fleetStore struct {
	mu                                           sync.Mutex
	oid                                          string
	source, policy                               HiveData
	before, after                                wf.Release
	deny, lose, stale, healthWrong, failReadback bool
	calls, writes, prepares                      int
	healthSnapshot                               time.Time
	inFlight, peak                               *atomic.Int64
}

func newFleetStore(id string, active, peak *atomic.Int64) *fleetStore {
	s := &fleetStore{oid: id, before: testRelease(id, oldArtifact), after: testRelease(id, newArtifact), inFlight: active, peak: peak}
	meta := UsrMtd{Enabled: true, Tags: []string{"keep"}, Comment: "retain"}
	s.source = HiveData{Data: Dict{"version": 2, "candidate_artifact_sha256": newArtifact, "profiles": Dict{"default": Dict{"config": Dict{"tier": 1}}}}, UsrMtd: meta, SysMtd: SysMtd{Etag: "source", WriteVersion: "source-v1", GUID: workflowTestOID(42)}}
	s.policy = HiveData{UsrMtd: meta, SysMtd: SysMtd{Etag: "policy", WriteVersion: "policy-v1", GUID: workflowTestOID(42), LastMod: time.Now().Add(-2 * time.Hour).UnixMilli()}}
	raw, _ := json.Marshal(s.before.Policy)
	_ = json.Unmarshal(raw, &s.policy.Data)
	return s
}

func (s *fleetStore) handle(r *http.Request) (*http.Response, error) {
	n := s.inFlight.Add(1)
	defer s.inFlight.Add(-1)
	for v := s.peak.Load(); v < n; v = s.peak.Load() {
		if s.peak.CompareAndSwap(v, n) {
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if r.Header.Get("Authorization") != "Bearer "+s.oid {
		return workflowResponse(401, "{}")
	}
	switch path := r.URL.Path; {
	case path == "/v1/who":
		perms := []string{"workflow.get", "workflow.set", "workflow.set.mtd", "workflow_policy.get", "workflow_policy.set", "workflow_policy.set.mtd"}
		if s.deny {
			perms = perms[:4]
		}
		return workflowResponse(200, Dict{"orgs": []string{s.oid}, "perms": perms})
	case strings.HasPrefix(path, "/v1/hive/"):
		record := &s.source
		if strings.Contains(path, "/workflow_policy/") {
			record = &s.policy
		}
		if r.Method == "GET" {
			if s.failReadback && s.writes > 0 {
				return workflowResponse(503, "{}")
			}
			return workflowResponse(200, record)
		}
		data, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(data))
		if s.stale || form.Get("etag") != record.SysMtd.Etag || form.Get("expected_version") != record.SysMtd.WriteVersion {
			return workflowResponse(409, `{"error":"ETAG_MISMATCH"}`)
		}
		var value Dict
		if json.Unmarshal([]byte(form.Get("data")), &value) != nil {
			return workflowResponse(400, "{}")
		}
		record.Data = value
		if json.Unmarshal([]byte(form.Get("usr_mtd")), &record.UsrMtd) != nil {
			return workflowResponse(400, "{}")
		}
		record.SysMtd.Etag += "-changed"
		record.SysMtd.WriteVersion += "-commit"
		s.writes++
		if s.lose {
			return nil, errors.New("private transport detail")
		}
		hive := WorkflowHive
		if record == &s.policy {
			hive = WorkflowPolicyHive
		}
		return workflowResponse(200, WorkflowWriteReceipt{RecordID: RecordID{GUID: GlobalID(workflowTestOID(42)), Name: "triage", Hive: HiveID{Name: hive, Partition: PartitionID(s.oid)}}, ETag: record.SysMtd.Etag, WriteVersion: record.SysMtd.WriteVersion})
	case strings.HasSuffix(path, "/releases/current/triage"):
		result := s.before
		if s.policy.Data["approved_artifact_sha256"] == s.after.ArtifactSHA256 {
			result = s.after
		}
		result.PolicyEtag = s.policy.SysMtd.Etag
		result.Policy, _ = workflowPolicy(s.policy.Data, s.oid)
		return workflowResponse(200, result)
	case strings.HasSuffix(path, "/releases/reconcile"):
		var in wf.ReconcileReleaseRequest
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.PolicyEtag == "historic" || in.PolicyEtag != s.policy.SysMtd.Etag {
			return workflowResponse(409, "{}")
		}
		result := s.after
		if in.ReleaseSHA256 == s.before.ReleaseSHA256 {
			result = s.before
		}
		result.PolicyEtag = in.PolicyEtag
		result.Policy, _ = workflowPolicy(s.policy.Data, s.oid)
		result.Policy.ApprovedArtifactSHA256 = result.ArtifactSHA256
		result.Policy.BindingsSHA256 = result.BindingsSHA256
		return workflowResponse(200, result)
	case strings.HasSuffix(path, "/releases/prepare"):
		var in wf.PrepareReleaseRequest
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.PolicyEtag != s.policy.SysMtd.Etag || in.ArtifactSHA256 != s.source.Data["candidate_artifact_sha256"] || !in.ProposedPolicy.RequireReview || in.Profile != "default" {
			return workflowResponse(409, "{}")
		}
		s.prepares++
		result := s.after
		if in.ArtifactSHA256 == oldArtifact {
			result = s.before
		}
		result.State = "prepared"
		result.PolicyEtag = in.PolicyEtag
		result.Policy, _ = workflowPolicy(s.policy.Data, s.oid)
		result.Policy.ApprovedArtifactSHA256 = result.ArtifactSHA256
		result.Policy.BindingsSHA256 = result.BindingsSHA256
		return workflowResponse(200, result)
	case strings.HasSuffix(path, "/releases/"+s.after.ReleaseSHA256):
		return s.historical(s.after)
	case strings.HasSuffix(path, "/releases/"+s.before.ReleaseSHA256):
		return s.historical(s.before)
	case strings.HasSuffix(path, "/runs/observe"):
		var in wf.ObserveRunsRequest
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.ReleaseSHA256 != s.after.ReleaseSHA256 || in.Workflow != "triage" {
			return workflowResponse(400, "{}")
		}
		if in.Cursor == "" {
			s.healthSnapshot = time.Now()
			return workflowResponse(200, testHealthPage(in, nil, "page-2", s.healthSnapshot))
		}
		run := wf.Run{RunID: wf.Hash([]byte("run")), Workflow: in.Workflow, State: "completed", Revision: "1", CreatedMS: uint64(time.Now().Add(-time.Minute).UnixMilli()), ReleaseSHA256: in.ReleaseSHA256, ArtifactSHA256: newArtifact, BindingsSHA256: s.after.BindingsSHA256}
		if s.healthWrong {
			run.ReleaseSHA256 = s.before.ReleaseSHA256
		}
		return workflowResponse(200, testHealthPage(in, []wf.Run{run}, "", s.healthSnapshot))
	}
	return workflowResponse(404, `{"error_code":"not_found","retryable":false}`)
}

func (s *fleetStore) historical(v wf.Release) (*http.Response, error) {
	if s.policy.Data["approved_artifact_sha256"] != v.ArtifactSHA256 && v.State == "ready" && len(v.Blockers) == 0 {
		v.State = "blocked"
		v.Blockers = []string{"not_active"}
	}
	return workflowResponse(200, v)
}

func fleetFixture(t *testing.T, n int) (*WorkflowFleet, map[string]*fleetStore, map[string]WorkflowApproval) {
	t.Helper()
	ids := make([]string, n)
	orgs := map[string]*Organization{}
	stores := map[string]*fleetStore{}
	approvals := map[string]WorkflowApproval{}
	var peak, active atomic.Int64
	for i := range n {
		id := workflowTestOID(i + 1)
		ids[i] = id
		s := newFleetStore(id, &active, &peak)
		stores[id] = s
		orgs[id] = workflowTestOrg(id, s.handle)
		approvals[id] = WorkflowApproval{Profile: "default", ReleaseSHA256: s.after.ReleaseSHA256, ProofSHA256: s.after.ProofSHA256, Revision: "2", PolicyETag: "policy", ExpectedVersion: "policy-v1"}
	}
	r := WorkflowRollout{Version: 2, Workflow: "triage", ArtifactSHA256: newArtifact, Concurrency: 8, PageSize: 100, Stages: []WorkflowRolloutStage{{Name: "pilot", Orgs: ids[:1], Profile: "default", PreviousArtifactSHA256: oldArtifact, Health: &WorkflowHealthGate{Window: "1h", MinRuns: 1}}, {Name: "all", Orgs: ids[1:], Profile: "default", PreviousArtifactSHA256: oldArtifact}}}
	f, e := NewWorkflowFleet(r, orgs)
	require.NoError(t, e)
	r.Stages[0].Orgs[0] = "mutated"
	delete(orgs, workflowTestOID(1))
	return f, stores, approvals
}

func TestWorkflowFleetInterruptedResumeAndRollback(t *testing.T) {
	ctx := t.Context()
	n := 2001
	if testing.Short() {
		n = 21
	}
	f, stores, a := fleetFixture(t, n)
	plan, e := f.Freeze(ctx, a)
	require.NoError(t, e)
	require.Len(t, plan.Pages, 1+(n-1+99)/100)
	for _, p := range plan.Pages {
		b, _ := json.Marshal(p)
		require.LessOrEqual(t, len(b), 1<<20)
	}
	checkpoint := map[string]WorkflowOrgChange{}
	opt := WorkflowFleetOptions{Mode: WorkflowFleetExecute, OperationID: "job", Plan: plan, PlanSHA256: plan.SHA256, Prior: checkpoint, Checkpoint: func(c WorkflowOrgChange) error { checkpoint[c.OID] = c; return nil }}
	_, e = f.Promote(ctx, "all", opt)
	require.ErrorIs(t, e, ErrWorkflowStageBlocked)
	first := stores[workflowTestOID(1)]
	r, e := f.Promote(ctx, "pilot", opt)
	require.NoError(t, e)
	require.True(t, r.Complete())
	require.Equal(t, 1, first.writes)
	h, e := f.CheckHealth(ctx, "pilot", opt)
	require.NoError(t, e)
	require.True(t, h.Passed)
	require.Equal(t, 2, h.Orgs[0].Pages)
	first.healthWrong = true
	_, e = f.Promote(ctx, "all", opt)
	require.ErrorIs(t, e, ErrWorkflowStageBlocked)
	first.healthWrong = false
	stop := errors.New("interrupted")
	committed := 0
	opt.Checkpoint = func(c WorkflowOrgChange) error {
		checkpoint[c.OID] = c
		if c.Step == "verified" {
			committed++
		}
		if committed == 12 {
			return stop
		}
		return nil
	}
	_, e = f.Promote(ctx, "all", opt)
	require.ErrorIs(t, e, stop)
	b, e := json.Marshal(plan)
	require.NoError(t, e)
	var restored WorkflowRolloutPlan
	require.NoError(t, json.Unmarshal(b, &restored))
	opt.Plan = &restored
	opt.Checkpoint = func(c WorkflowOrgChange) error { checkpoint[c.OID] = c; return nil }
	r, e = f.Promote(ctx, "all", opt)
	require.NoError(t, e)
	require.True(t, r.Complete())
	require.Len(t, checkpoint, n)
	require.LessOrEqual(t, first.peak.Load(), int64(8))
	for _, s := range stores {
		require.Equal(t, 1, s.writes)
		require.True(t, workflowEqual(s.policy.Data, s.after.Policy))
		require.Equal(t, "retain", s.policy.UsrMtd.Comment)
	}
	r, e = f.Rollback(ctx, []string{first.oid}, opt)
	require.NoError(t, e)
	require.True(t, r.Complete())
	require.True(t, workflowEqual(first.policy.Data, first.before.Policy))
	require.Equal(t, 3, first.writes)
	_, e = f.Rollback(ctx, []string{first.oid}, opt)
	require.NoError(t, e)
	require.Equal(t, 3, first.writes)
}

func TestWorkflowFleetBlocksDriftAndUnknownWrite(t *testing.T) {
	f, stores, a := fleetFixture(t, 4)
	ctx := t.Context()
	s := stores[workflowTestOID(1)]
	s.deny = true
	bad, e := f.Freeze(ctx, a)
	require.ErrorIs(t, e, ErrWorkflowStageBlocked)
	require.Empty(t, bad.SHA256)
	s.deny = false
	plan, e := f.Freeze(ctx, a)
	require.NoError(t, e)
	opt := WorkflowFleetOptions{Plan: plan, PlanSHA256: plan.SHA256, Mode: WorkflowFleetDryRun}
	r, e := f.Promote(ctx, "pilot", opt)
	require.NoError(t, e)
	require.True(t, r.Complete())
	require.Zero(t, s.writes)
	require.Zero(t, s.prepares)
	opt.OperationID = "job"
	opt.Checkpoint = func(WorkflowOrgChange) error { return nil }
	opt.Mode = WorkflowFleetExecute
	plan.Pages[0].Rows[0].PolicyETag = "fake"
	_, e = f.Promote(ctx, "pilot", opt)
	require.ErrorIs(t, e, ErrWorkflowPlanChanged)
	plan.Pages[0].Rows[0].PolicyETag = "policy"
	s.policy.SysMtd.Etag = "newer"
	_, e = f.Promote(ctx, "pilot", opt)
	require.ErrorIs(t, e, ErrWorkflowStageBlocked)
	require.Zero(t, s.writes)
	s.policy.SysMtd.Etag = "policy"
	s.after.Revision = "3"
	_, e = f.Promote(ctx, "pilot", opt)
	require.ErrorIs(t, e, ErrWorkflowStageBlocked)
	require.Zero(t, s.writes)
	s.after.Revision = "2"
	s.lose = true
	s.failReadback = true
	r, e = f.Promote(ctx, "pilot", opt)
	require.ErrorIs(t, e, ErrWorkflowIncomplete)
	require.True(t, r.Changes[0].Unknown)
	s.failReadback = false
	opt.Prior = map[string]WorkflowOrgChange{s.oid: r.Changes[0]}
	r, e = f.Promote(ctx, "pilot", opt)
	require.NoError(t, e)
	require.Equal(t, WorkflowOutcomeUnchanged, r.Changes[0].Outcome)
	require.Equal(t, 1, s.writes)
	opt.Prior[s.oid] = r.Changes[0]
	stores[workflowTestOID(3)].deny = true
	_, e = f.Promote(ctx, "all", opt)
	require.ErrorIs(t, e, ErrWorkflowStageBlocked)
	require.Zero(t, stores[workflowTestOID(2)].writes)
	s.policy.SysMtd.Etag = "independent"
	_, e = f.Rollback(ctx, []string{s.oid}, opt)
	require.ErrorIs(t, e, ErrWorkflowPlanChanged)
	require.Equal(t, 1, s.writes)
}

func TestWorkflowFleetTargets(t *testing.T) {
	row := WorkflowTarget{OID: testOID, Profile: "default", PreviousArtifactSHA256: oldArtifact}
	line, _ := json.Marshal(row)
	line = append(line, '\n')
	spec := fmt.Sprintf("version: 2\nworkflow: triage\nartifact_sha256: %s\nstages:\n - name: pilot\n   targets: {file: fleet.jsonl, sha256: %s}\n", newArtifact, wf.Hash(line))
	read := func(string) ([]byte, error) { return line, nil }
	r, e := ParseWorkflowRollout([]byte(spec), read)
	require.NoError(t, e)
	_, e = NewWorkflowFleet(*r, map[string]*Organization{})
	require.ErrorIs(t, e, ErrWorkflowPlanChanged)
	_, e = NewWorkflowFleet(*r, map[string]*Organization{testOID: workflowTestOrg(testOID, nil), "extra": nil})
	require.ErrorIs(t, e, ErrWorkflowPlanChanged)
	for _, extra := range []string{"version: 2", "unknown: a", "concurrency: '8'", "concurrency: &bad 2", "concurrency: 033", "---\nversion: 2"} {
		_, e = ParseWorkflowRollout([]byte(spec+extra+"\n"), read)
		require.Error(t, e)
	}
	line[1] = 'x'
	_, e = ParseWorkflowRollout([]byte(spec), read)
	require.ErrorIs(t, e, ErrWorkflowPlanChanged)
}

func testHealthPage(in wf.ObserveRunsRequest, items []wf.Run, cursor string, snapshot time.Time) wf.RunHealthPage {
	if in.WindowMS > 0 {
		in.UntilMS = uint64(snapshot.UnixMilli())
		in.FromMS = in.UntilMS - in.WindowMS
	}
	if items == nil {
		items = []wf.Run{}
	}
	out := wf.RunHealthPage{Workflow: in.Workflow, ReleaseSHA256: in.ReleaseSHA256, FromMS: in.FromMS, UntilMS: in.UntilMS, SnapshotAt: snapshot.Format(time.RFC3339Nano), Items: items, Cursor: cursor}
	if cursor == "" {
		out.CoveredThroughMS = in.UntilMS
	}
	return out
}
