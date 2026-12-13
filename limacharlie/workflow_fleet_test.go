package limacharlie

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	fleetV1 = `{"schema":1,"inputs":{"sid":"string"},"steps":[{"id":"a","use":"transform","with":{"v":1}}]}`
	fleetV2 = `{"schema":1,"inputs":{"sid":"string"},"steps":[{"id":"a","use":"transform","with":{"v":2}}]}`
)

var fleetAllPerms = []string{
	"workflow.get", "workflow.get.mtd", "workflow.set", "workflow.set.mtd",
	"workflow_policy.get", "workflow_policy.get.mtd", "workflow_policy.set", "workflow_policy.set.mtd",
	"secret.get", "workflow.run.get",
}

func fleetOID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// fleetTestOrg is one mock org of a fleet test.
type fleetTestOrg struct {
	ms  *MockServer
	org *Organization
	// ops is the operations answer for the org.
	ops atomic.Value
}

func newFleetTestOrg(t *testing.T, n int, perms ...string) *fleetTestOrg {
	t.Helper()
	oid := fleetOID(n)
	ms := NewMockServer(oid)
	t.Cleanup(ms.Close)
	org, err := ms.NewOrganization()
	require.NoError(t, err)
	if perms == nil {
		perms = fleetAllPerms
	}
	orgs := []string{oid}
	ms.WhoAmIResponse = &WhoAmIJsonResponse{Organizations: &orgs, Permissions: &perms}
	o := &fleetTestOrg{ms: ms, org: org}
	o.ops.Store(`{"window":"1h","as_of":"2026-12-02T00:00:00Z","partial":false,"total":0,"workflows":[],"states":{}}`)
	ms.CustomHandlers["/v1/workflows/"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(o.ops.Load().(string)))
	}
	return o
}

// seed stores the v1 source and a policy approving it, with grants.
func (o *fleetTestOrg) seed(t *testing.T) {
	t.Helper()
	require.NoError(t, o.org.WorkflowPutSource("triage", []byte(fleetV1), "", nil))
	id := "hive://secret/soar-key"
	require.NoError(t, o.org.WorkflowPutPolicy("triage", WorkflowPolicy{
		SHA256: WorkflowSourceSHA256([]byte(fleetV1)), AllowManual: true, DRRules: []string{"general.triage"},
		Identity: &id, HTTPHosts: []string{"api.example.com"},
	}, "", nil))
}

func (o *fleetTestOrg) record(hive string) (HiveData, bool) {
	o.ms.mu.RLock()
	defer o.ms.mu.RUnlock()
	hd, ok := o.ms.HiveStore[hive+"/"+o.org.GetOID()]["triage"]
	// A copy: the store's map must not change under the mock.
	data := make(Dict, len(hd.Data))
	for k, v := range hd.Data {
		data[k] = v
	}
	hd.Data = data
	return hd, ok
}

func (o *fleetTestOrg) writes() int {
	n := 0
	for _, c := range o.ms.Calls() {
		if c.Method == http.MethodPost && strings.HasPrefix(c.Path, "/v1/hive/") {
			n++
		}
	}
	return n
}

func fleetRollout(stages ...WorkflowRolloutStage) WorkflowRollout {
	return WorkflowRollout{
		Workflow: "triage", Source: []byte(fleetV2),
		PreviousSHA256: WorkflowSourceSHA256([]byte(fleetV1)), Stages: stages,
	}
}

func fleetMap(orgs ...*fleetTestOrg) map[string]*Organization {
	m := map[string]*Organization{}
	for _, o := range orgs {
		m[o.org.GetOID()] = o.org
	}
	return m
}

var (
	fleetDry  = WorkflowFleetOptions{Mode: WorkflowFleetDryRun}
	fleetExec = WorkflowFleetOptions{Mode: WorkflowFleetExecute}
)

func TestWorkflowRolloutValidate(t *testing.T) {
	ok := fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}})
	require.NoError(t, ok.Validate())
	cases := map[string]func(r *WorkflowRollout){
		"name":            func(r *WorkflowRollout) { r.Workflow = "Triage" },
		"source":          func(r *WorkflowRollout) { r.Source = []byte(`{"schema":2}`) },
		"previous":        func(r *WorkflowRollout) { r.PreviousSHA256 = "abc" },
		"same digest":     func(r *WorkflowRollout) { r.PreviousSHA256 = WorkflowSourceSHA256([]byte(fleetV2)) },
		"no stage":        func(r *WorkflowRollout) { r.Stages = nil },
		"stage name":      func(r *WorkflowRollout) { r.Stages[0].Name = "Canary!" },
		"empty stage":     func(r *WorkflowRollout) { r.Stages[0].Orgs = nil },
		"bad oid":         func(r *WorkflowRollout) { r.Stages[0].Orgs = []string{"not-an-oid"} },
		"concurrency":     func(r *WorkflowRollout) { r.Concurrency = WorkflowFleetMaxConcurrency + 1 },
		"neg concurrency": func(r *WorkflowRollout) { r.Concurrency = -1 },
		"dup stage": func(r *WorkflowRollout) {
			r.Stages = append(r.Stages, WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(2)}})
		},
		"org twice": func(r *WorkflowRollout) {
			r.Stages = append(r.Stages, WorkflowRolloutStage{Name: "wave", Orgs: []string{fleetOID(1)}})
		},
		"window":     func(r *WorkflowRollout) { r.Stages[0].Health = &WorkflowHealthGate{Window: "2h"} },
		"neg health": func(r *WorkflowRollout) { r.Stages[0].Health = &WorkflowHealthGate{MaxBadRuns: -1} },
	}
	for name, mutate := range cases {
		r := fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}})
		mutate(&r)
		require.ErrorIs(t, r.Validate(), ErrWorkflowRequest, name)
	}
}

func TestParseWorkflowRollout(t *testing.T) {
	prev := WorkflowSourceSHA256([]byte(fleetV1))
	spec := "workflow: triage\nsource: wf/triage.json\nprevious_sha256: " + prev + "\nconcurrency: 2\nstages:\n" +
		"  - name: canary\n    orgs: [" + fleetOID(1) + "]\n    health: {window: 24h, min_runs: 3, max_bad_runs: 1, bad_states: [failed]}\n" +
		"  - name: wave-1\n    orgs: [" + fleetOID(2) + ", " + fleetOID(3) + "]\n"
	var asked []string
	r, err := ParseWorkflowRollout([]byte(spec), func(p string) ([]byte, error) {
		asked = append(asked, p)
		return []byte(fleetV2), nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"wf/triage.json"}, asked)
	require.Equal(t, WorkflowSourceSHA256([]byte(fleetV2)), r.SHA256())
	require.Equal(t, 2, r.Concurrency)
	require.Equal(t, &WorkflowHealthGate{Window: "24h", MinRuns: 3, MaxBadRuns: 1, BadStates: []string{"failed"}}, r.Stages[0].Health)
	require.Equal(t, []string{fleetOID(2), fleetOID(3)}, r.Stages[1].Orgs)

	_, err = ParseWorkflowRollout([]byte(spec+"auto_grant: true\n"), func(string) ([]byte, error) { return []byte(fleetV2), nil })
	require.ErrorIs(t, err, ErrWorkflowRequest, "unknown fields are refused")
	_, err = ParseWorkflowRollout([]byte(spec), func(string) ([]byte, error) { return nil, errors.New("nope") })
	require.ErrorContains(t, err, "nope")
	_, err = ParseWorkflowRollout([]byte(strings.Replace(spec, "source: wf/triage.json\n", "", 1)), nil)
	require.ErrorIs(t, err, ErrWorkflowRequest)
}

func TestNewWorkflowFleetExplicitOrgs(t *testing.T) {
	a, other := newFleetTestOrg(t, 1), newFleetTestOrg(t, 9)
	r := fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}})
	_, err := NewWorkflowFleet(r, map[string]*Organization{})
	require.ErrorIs(t, err, ErrWorkflowRequest, "every declared org needs an Organization")
	_, err = NewWorkflowFleet(r, map[string]*Organization{fleetOID(1): other.org})
	require.ErrorIs(t, err, ErrWorkflowRequest, "an Organization for another org is refused")

	a.seed(t)
	other.seed(t)
	other.ms.ResetCalls()
	f, err := NewWorkflowFleet(r, fleetMap(a, other))
	require.NoError(t, err)
	f.Plan(context.Background())
	_, err = f.Promote(context.Background(), "canary", fleetExec)
	require.NoError(t, err)
	require.Empty(t, other.ms.Calls(), "an org the rollout does not declare is never contacted")
	pol, _ := other.record(WorkflowPolicyHive)
	require.Equal(t, WorkflowSourceSHA256([]byte(fleetV1)), pol.Data["sha256"])

	_, err = f.Promote(context.Background(), "canary", WorkflowFleetOptions{})
	require.ErrorIs(t, err, ErrWorkflowRequest, "the mode must be explicit")
	_, err = f.Rollback(context.Background(), []string{fleetOID(1)}, WorkflowFleetOptions{})
	require.ErrorIs(t, err, ErrWorkflowRequest, "the mode must be explicit")
	_, err = f.Promote(context.Background(), "nope", fleetExec)
	require.ErrorIs(t, err, ErrWorkflowRequest)
}

// The whole life of a two-stage rollout: plan, out-of-order refusal, dry run,
// canary promotion with every grant preserved, health gate with soak time,
// second stage, idempotent re-promotion.
func TestWorkflowFleetPromoteStages(t *testing.T) {
	ctx := context.Background()
	a, b, c := newFleetTestOrg(t, 1), newFleetTestOrg(t, 2), newFleetTestOrg(t, 3)
	for _, o := range []*fleetTestOrg{a, b, c} {
		o.seed(t)
	}
	prevSHA, newSHA := WorkflowSourceSHA256([]byte(fleetV1)), WorkflowSourceSHA256([]byte(fleetV2))
	r := fleetRollout(
		WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}, Health: &WorkflowHealthGate{MinRuns: 1}},
		WorkflowRolloutStage{Name: "wave-1", Orgs: []string{fleetOID(2), fleetOID(3)}},
	)
	f, err := NewWorkflowFleet(r, fleetMap(a, b, c))
	require.NoError(t, err)

	plan := f.Plan(ctx)
	require.Empty(t, plan.Drift())
	for _, st := range plan.Stages {
		for _, o := range st.Orgs {
			require.Equal(t, WorkflowOrgPrevious, o.State)
			require.True(t, o.WriteSource)
			require.True(t, o.WritePolicy)
			require.True(t, o.PreviousResolvable)
			require.Equal(t, prevSHA, o.PolicySHA256)
		}
	}
	policyBefore, _ := a.record(WorkflowPolicyHive)
	before := a.writes() + b.writes() + c.writes()

	res, err := f.Promote(ctx, "wave-1", fleetExec)
	require.ErrorIs(t, err, ErrWorkflowStageBlocked, "stages go in order")
	require.False(t, res.Earlier[0].Promoted())
	res, err = f.Promote(ctx, "canary", fleetDry)
	require.NoError(t, err)
	require.Equal(t, "dry_run", res.Mode)
	require.Equal(t, WorkflowOutcomeWouldWrite, res.Changes[0].Outcome)
	require.True(t, res.Complete())
	require.Equal(t, before, a.writes()+b.writes()+c.writes(), "a dry run writes nothing")

	res, err = f.Promote(ctx, "canary", fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOrgChange{OID: fleetOID(1), Outcome: WorkflowOutcomeWritten, SourceWritten: true, PolicyWritten: true}, res.Changes[0])
	src, _ := a.record(WorkflowHive)
	require.Equal(t, fleetV2, src.Data["source"])
	require.Equal(t, []interface{}{fleetV1}, src.Data["revisions"], "the previous source is kept")
	pol, _ := a.record(WorkflowPolicyHive)
	require.Equal(t, newSHA, pol.Data["sha256"])
	delete(pol.Data, "sha256")
	delete(policyBefore.Data, "sha256")
	require.Equal(t, policyBefore.Data, pol.Data, "only the digest changes: no grant is added or removed")
	require.Equal(t, policyBefore.UsrMtd, pol.UsrMtd)
	for _, o := range []*fleetTestOrg{b, c} {
		p, _ := o.record(WorkflowPolicyHive)
		require.Equal(t, prevSHA, p.Data["sha256"], "later stages are untouched")
	}

	// The canary's gate: no soak yet, and no run.
	res, err = f.Promote(ctx, "wave-1", fleetExec)
	require.ErrorIs(t, err, ErrWorkflowStageBlocked)
	require.NotNil(t, res.Health, "%+v %v", res.Earlier, err)
	require.False(t, res.Health.Passed)
	require.ElementsMatch(t, []string{"soak_incomplete", "too_few_runs"}, res.Health.Orgs[0].Reasons)
	later := WorkflowFleetOptions{Mode: WorkflowFleetExecute, Now: func() time.Time { return time.Now().Add(2 * time.Hour) }}
	a.ops.Store(`{"window":"1h","as_of":"2026-12-02T00:00:00Z","partial":false,"total":3,"workflows":[{"workflow":"triage","total":3,"states":{"completed":3},"last_run":"2026-12-02T00:00:00Z"}],"states":{"completed":3}}`)
	h, err := f.CheckHealth(ctx, "canary", later)
	require.NoError(t, err)
	require.True(t, h.Passed, "%+v", h)

	res, err = f.Promote(ctx, "wave-1", later)
	require.NoError(t, err)
	require.True(t, res.Complete())
	for _, o := range []*fleetTestOrg{b, c} {
		p, _ := o.record(WorkflowPolicyHive)
		require.Equal(t, newSHA, p.Data["sha256"])
	}
	plan = f.Plan(ctx)
	require.Empty(t, plan.Drift())
	require.True(t, plan.Stages[0].Promoted())
	require.True(t, plan.Stages[1].Promoted())

	before = a.writes()
	res, err = f.Promote(ctx, "canary", fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOutcomeUnchanged, res.Changes[0].Outcome, "promoting again is a no-op")
	require.Equal(t, before, a.writes())
}

// Drift in any org of a stage blocks the whole stage before anything is
// written; nothing is ever created; an unsupported region is skipped.
func TestWorkflowFleetDriftBlocksStage(t *testing.T) {
	ctx := context.Background()
	prevSHA := WorkflowSourceSHA256([]byte(fleetV1))
	good := newFleetTestOrg(t, 1)
	good.seed(t)

	unexpectedPolicy := newFleetTestOrg(t, 2)
	unexpectedPolicy.seed(t)
	pol, err := unexpectedPolicy.org.WorkflowGetPolicy("triage")
	require.NoError(t, err)
	pol.Policy.SHA256 = strings.Repeat("c", 64)
	require.NoError(t, unexpectedPolicy.org.WorkflowPutPolicy("triage", pol.Policy, pol.ETag, nil))

	noPolicy := newFleetTestOrg(t, 3)
	require.NoError(t, noPolicy.org.WorkflowPutSource("triage", []byte(fleetV1), "", nil))

	noSource := newFleetTestOrg(t, 4)

	// The new source without history, while the policy still approves v1.
	noHistory := newFleetTestOrg(t, 5)
	noHistory.seed(t)
	cur, err := noHistory.org.WorkflowGetSource("triage")
	require.NoError(t, err)
	require.NoError(t, noHistory.org.WorkflowPutSourceRecord("triage", WorkflowSourceWrite{Source: []byte(fleetV2)}, cur.ETag, nil))

	noPerm := newFleetTestOrg(t, 6, "workflow.get", "workflow.get.mtd", "workflow.set", "workflow.set.mtd", "workflow_policy.get", "workflow_policy.get.mtd")
	noPerm.seed(t)

	unsupported := newFleetTestOrg(t, 7)
	unsupported.ms.CustomHandlers["/v1/hive/workflow"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(unknownHiveBody))
	}

	all := []*fleetTestOrg{good, unexpectedPolicy, noPolicy, noSource, noHistory, noPerm, unsupported}
	var oids []string
	for _, o := range all {
		oids = append(oids, o.org.GetOID())
	}
	f, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "all", Orgs: oids}), fleetMap(all...))
	require.NoError(t, err)
	plan := f.Plan(ctx)
	codes := map[string][]string{}
	states := map[string]string{}
	for _, o := range plan.Stages[0].Orgs {
		codes[o.OID] = issueCodes(o.Issues)
		states[o.OID] = o.State
	}
	require.Empty(t, codes[fleetOID(1)])
	require.Equal(t, WorkflowOrgPrevious, states[fleetOID(1)])
	require.Contains(t, codes[fleetOID(2)], "unexpected_policy")
	require.Contains(t, codes[fleetOID(2)], "digest_mismatch")
	require.Equal(t, []string{"policy_missing"}, codes[fleetOID(3)])
	require.Equal(t, []string{"source_missing", "policy_missing"}, codes[fleetOID(4)])
	require.Contains(t, codes[fleetOID(5)], "previous_missing_from_revisions")
	require.Contains(t, codes[fleetOID(5)], "digest_mismatch")
	require.Equal(t, []string{"unauthorized"}, codes[fleetOID(6)])
	require.Equal(t, WorkflowOrgUnsupported, states[fleetOID(7)])
	require.Len(t, plan.Drift(), 5)

	before := map[*fleetTestOrg]int{}
	for _, o := range all {
		before[o] = o.writes()
	}
	res, err := f.Promote(ctx, "all", fleetExec)
	require.ErrorIs(t, err, ErrWorkflowStageBlocked)
	for _, o := range all {
		require.Equal(t, before[o], o.writes(), "a blocked stage writes nothing anywhere")
	}
	require.Equal(t, WorkflowOutcomeNotAttempted, res.Changes[0].Outcome)
	_, ok := noPolicy.record(WorkflowPolicyHive)
	require.False(t, ok, "a rollout never creates a policy")
	_, ok = noSource.record(WorkflowHive)
	require.False(t, ok, "a rollout never creates a source")

	// Only the good and unsupported orgs: the stage goes through, the
	// unsupported org is reported, not failed.
	f, err = NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "ok", Orgs: []string{fleetOID(1), fleetOID(7)}}), fleetMap(all...))
	require.NoError(t, err)
	res, err = f.Promote(ctx, "ok", fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOutcomeWritten, res.Changes[0].Outcome)
	require.Equal(t, WorkflowOutcomeSkipped, res.Changes[1].Outcome)
	require.True(t, res.Complete())
	p, _ := good.record(WorkflowPolicyHive)
	require.NotEqual(t, prevSHA, p.Data["sha256"])
	back, err := f.Rollback(ctx, []string{fleetOID(1), fleetOID(7)}, fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOutcomeWritten, back.Changes[0].Outcome)
	require.Equal(t, WorkflowOutcomeSkipped, back.Changes[1].Outcome)
	require.Zero(t, unsupported.writes())
}

// A policy that changed between plan and write is not overwritten: the org
// stays on the previous digest with the new source staged, and promoting
// again finishes it.
func TestWorkflowFleetEtagConflict(t *testing.T) {
	ctx := context.Background()
	a := newFleetTestOrg(t, 1)
	a.seed(t)
	f, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}}), fleetMap(a))
	require.NoError(t, err)

	mux := http.NewServeMux()
	a.ms.registerRoutes(mux)
	var once sync.Once
	a.ms.CustomHandlers["/v1/hive/workflow/"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			// Someone edits the policy while the source is written.
			once.Do(func() {
				a.ms.mu.Lock()
				key := WorkflowPolicyHive + "/" + fleetOID(1)
				rec := a.ms.HiveStore[key]["triage"]
				rec.SysMtd.Etag = "edited-elsewhere"
				a.ms.HiveStore[key]["triage"] = rec
				a.ms.mu.Unlock()
			})
		}
		mux.ServeHTTP(w, r)
	}
	res, err := f.Promote(ctx, "canary", fleetExec)
	require.NoError(t, err)
	ch := res.Changes[0]
	require.Equal(t, WorkflowOutcomeSourceOnly, ch.Outcome)
	require.True(t, ch.SourceWritten)
	require.False(t, ch.PolicyWritten)
	require.False(t, ch.Unknown)
	require.Contains(t, ch.Error, "etag_conflict")
	require.False(t, res.Complete())
	p, _ := a.record(WorkflowPolicyHive)
	require.Equal(t, WorkflowSourceSHA256([]byte(fleetV1)), p.Data["sha256"], "the org still runs the previous digest")

	delete(a.ms.CustomHandlers, "/v1/hive/workflow/")
	plan := f.Plan(ctx)
	o := plan.Stages[0].Orgs[0]
	require.Equal(t, WorkflowOrgPrevious, o.State)
	require.False(t, o.WriteSource, "the new source is already there")
	require.True(t, o.WritePolicy)
	res, err = f.Promote(ctx, "canary", fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOrgChange{OID: fleetOID(1), Outcome: WorkflowOutcomeWritten, PolicyWritten: true}, res.Changes[0])
}

// A policy write that fails without a definitive answer is reported as
// unknown after the Hive client exhausts its etag-protected retries.
func TestWorkflowFleetAmbiguousWrite(t *testing.T) {
	a := newFleetTestOrg(t, 1)
	a.seed(t)
	f, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}}), fleetMap(a))
	require.NoError(t, err)
	var attempts atomic.Int32
	mux := http.NewServeMux()
	a.ms.registerRoutes(mux)
	a.ms.CustomHandlers["/v1/hive/workflow_policy/"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		mux.ServeHTTP(w, r)
	}
	res, err := f.Promote(context.Background(), "canary", fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOutcomeSourceOnly, res.Changes[0].Outcome)
	require.True(t, res.Changes[0].Unknown)
	require.Greater(t, attempts.Load(), int32(1))
}

// Rollback writes only the policy, only in the orgs named, and only from the
// new digest back to the previous one.
func TestWorkflowFleetRollback(t *testing.T) {
	ctx := context.Background()
	a, b, c := newFleetTestOrg(t, 1), newFleetTestOrg(t, 2), newFleetTestOrg(t, 3)
	for _, o := range []*fleetTestOrg{a, b, c} {
		o.seed(t)
	}
	prevSHA, newSHA := WorkflowSourceSHA256([]byte(fleetV1)), WorkflowSourceSHA256([]byte(fleetV2))
	f, err := NewWorkflowFleet(fleetRollout(
		WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1), fleetOID(2)}},
		WorkflowRolloutStage{Name: "wave", Orgs: []string{fleetOID(3)}},
	), fleetMap(a, b, c))
	require.NoError(t, err)
	_, err = f.Promote(ctx, "canary", fleetExec)
	require.NoError(t, err)

	_, err = f.Rollback(ctx, nil, fleetExec)
	require.ErrorIs(t, err, ErrWorkflowRequest)
	_, err = f.Rollback(ctx, []string{fleetOID(9)}, fleetExec)
	require.ErrorIs(t, err, ErrWorkflowRequest, "only declared orgs")
	_, err = f.Rollback(ctx, []string{fleetOID(1), fleetOID(1)}, fleetExec)
	require.ErrorIs(t, err, ErrWorkflowRequest)

	srcBefore, _ := a.record(WorkflowHive)
	polBefore, _ := a.record(WorkflowPolicyHive)
	writes := a.writes()
	res, err := f.Rollback(ctx, []string{fleetOID(1)}, fleetDry)
	require.NoError(t, err)
	require.Equal(t, WorkflowOutcomeWouldWrite, res.Changes[0].Outcome)
	require.Equal(t, writes, a.writes())

	res, err = f.Rollback(ctx, []string{fleetOID(1), fleetOID(3)}, fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOrgChange{OID: fleetOID(1), Outcome: WorkflowOutcomeWritten, PolicyWritten: true}, res.Changes[0])
	require.Equal(t, WorkflowOutcomeUnchanged, res.Changes[1].Outcome, "an org never promoted is already on the previous digest")
	src, _ := a.record(WorkflowHive)
	require.Equal(t, srcBefore, src, "a rollback never writes the source")
	pol, _ := a.record(WorkflowPolicyHive)
	require.Equal(t, prevSHA, pol.Data["sha256"])
	delete(pol.Data, "sha256")
	delete(polBefore.Data, "sha256")
	require.Equal(t, polBefore.Data, pol.Data)
	pb, _ := b.record(WorkflowPolicyHive)
	require.Equal(t, newSHA, pb.Data["sha256"], "an org not named is untouched")

	// The previous digest gone from b's history: b cannot be rolled back,
	// and a rollback naming it writes nowhere.
	cur, err := b.org.WorkflowGetSource("triage")
	require.NoError(t, err)
	require.NoError(t, b.org.WorkflowPutSourceRecord("triage", WorkflowSourceWrite{Source: []byte(fleetV2), Revisions: []string{}}, cur.ETag, nil))
	_, err = f.Promote(ctx, "canary", fleetExec)
	require.ErrorIs(t, err, ErrWorkflowStageBlocked, "b blocks a new promotion of its stage too")
	pa, err := a.org.WorkflowGetPolicy("triage")
	require.NoError(t, err)
	pa.Policy.SHA256 = newSHA
	require.NoError(t, a.org.WorkflowPutPolicy("triage", pa.Policy, pa.ETag, nil))
	wa, wb := a.writes(), b.writes()
	res, err = f.Rollback(ctx, []string{fleetOID(1), fleetOID(2)}, fleetExec)
	require.ErrorIs(t, err, ErrWorkflowStageBlocked)
	require.Equal(t, []string{"previous_missing_from_revisions"}, issueCodes(res.Plan[1].Issues))
	require.Equal(t, wa, a.writes())
	require.Equal(t, wb, b.writes())

	// A rollback does not need the source write permissions.
	c2 := newFleetTestOrg(t, 4, "workflow.get", "workflow.get.mtd", "workflow_policy.get", "workflow_policy.get.mtd", "workflow_policy.set", "workflow_policy.set.mtd", "secret.get")
	c2.seed(t)
	cur, err = c2.org.WorkflowGetSource("triage")
	require.NoError(t, err)
	require.NoError(t, c2.org.WorkflowPutSource("triage", []byte(fleetV2), cur.ETag, nil))
	pol2, err := c2.org.WorkflowGetPolicy("triage")
	require.NoError(t, err)
	pol2.Policy.SHA256 = newSHA
	require.NoError(t, c2.org.WorkflowPutPolicy("triage", pol2.Policy, pol2.ETag, nil))
	f2, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "x", Orgs: []string{fleetOID(4)}}), fleetMap(c2))
	require.NoError(t, err)
	res, err = f2.Rollback(ctx, []string{fleetOID(4)}, fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOutcomeWritten, res.Changes[0].Outcome)
	// ...but promoting does.
	_, err = f2.Promote(ctx, "x", fleetDry)
	require.ErrorIs(t, err, ErrWorkflowStageBlocked)
}

func TestWorkflowFleetHealthGate(t *testing.T) {
	ctx := context.Background()
	a, b, u := newFleetTestOrg(t, 1), newFleetTestOrg(t, 2), newFleetTestOrg(t, 3)
	a.seed(t)
	b.seed(t)
	u.ms.CustomHandlers["/v1/hive/workflow"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(unknownHiveBody))
	}
	gate := &WorkflowHealthGate{Window: WorkflowWindow24h, MinRuns: 2, MaxBadRuns: 1}
	f, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1), fleetOID(2), fleetOID(3)}, Health: gate}), fleetMap(a, b, u))
	require.NoError(t, err)
	later := WorkflowFleetOptions{Now: func() time.Time { return time.Now().Add(25 * time.Hour) }}

	h, err := f.CheckHealth(ctx, "canary", later)
	require.NoError(t, err)
	require.False(t, h.Passed)
	require.Contains(t, h.Orgs[0].Reasons, "not_promoted")
	require.True(t, h.Orgs[2].Skipped)

	_, err = f.Promote(ctx, "canary", fleetExec)
	require.NoError(t, err)
	a.ops.Store(`{"window":"24h","as_of":"2026-12-02T00:00:00Z","partial":false,"total":9,"workflows":[{"workflow":"triage","total":4,"states":{"completed":2,"failed":1,"unknown":1}},{"workflow":"other","total":5,"states":{"failed":5}}],"states":{}}`)
	b.ops.Store(`{"window":"24h","as_of":"2026-12-02T00:00:00Z","partial":true,"total":3,"workflows":[{"workflow":"triage","total":3,"states":{"completed":3}}],"states":{}}`)
	h, err = f.CheckHealth(ctx, "canary", later)
	require.NoError(t, err)
	require.False(t, h.Passed)
	require.Equal(t, []string{"too_many_bad_runs"}, h.Orgs[0].Reasons, "only this workflow's bad runs count")
	require.Equal(t, 2, h.Orgs[0].Bad)
	require.Equal(t, []string{"partial"}, h.Orgs[1].Reasons)
	require.True(t, h.Orgs[2].Passed, "an unsupported org is skipped")

	gate.MaxBadRuns, gate.AllowPartial = 2, true
	f, err = NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1), fleetOID(2), fleetOID(3)}, Health: gate}), fleetMap(a, b, u))
	require.NoError(t, err)
	h, err = f.CheckHealth(ctx, "canary", later)
	require.NoError(t, err)
	require.True(t, h.Passed, "%+v", h)

	// Every call the health check made was a read.
	for _, o := range []*fleetTestOrg{a, b} {
		o.ms.ResetCalls()
		_, err = f.CheckHealth(ctx, "canary", later)
		require.NoError(t, err)
		require.Zero(t, o.writes())
	}

	// A stage with no supported org does not pass.
	fu, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "u", Orgs: []string{fleetOID(3)}, Health: gate}), fleetMap(u))
	require.NoError(t, err)
	h, err = fu.CheckHealth(ctx, "u", later)
	require.NoError(t, err)
	require.False(t, h.Passed)

	_, err = f.CheckHealth(ctx, "nope", later)
	require.ErrorIs(t, err, ErrWorkflowRequest)
}

// At most Concurrency orgs are worked on at once, and each org sees one
// request at a time.
func TestWorkflowFleetConcurrencyBound(t *testing.T) {
	var inFlight, peak atomic.Int32
	var perOrgBusy sync.Map
	var orgs []*fleetTestOrg
	var oids []string
	for i := 1; i <= 6; i++ {
		o := newFleetTestOrg(t, i)
		o.seed(t)
		mux := http.NewServeMux()
		o.ms.registerRoutes(mux)
		oid := o.org.GetOID()
		o.ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, r *http.Request) {
			busy, _ := perOrgBusy.LoadOrStore(oid, new(atomic.Int32))
			if busy.(*atomic.Int32).Add(1) > 1 {
				t.Errorf("org %s served two requests at once", oid)
			}
			n := inFlight.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			inFlight.Add(-1)
			busy.(*atomic.Int32).Add(-1)
			mux.ServeHTTP(w, r)
		}
		orgs = append(orgs, o)
		oids = append(oids, oid)
	}
	r := fleetRollout(WorkflowRolloutStage{Name: "all", Orgs: oids})
	r.Concurrency = 2
	f, err := NewWorkflowFleet(r, fleetMap(orgs...))
	require.NoError(t, err)
	res, err := f.Promote(context.Background(), "all", fleetExec)
	require.NoError(t, err)
	require.True(t, res.Complete())
	require.LessOrEqual(t, peak.Load(), int32(2))
	require.GreaterOrEqual(t, peak.Load(), int32(1))
}

// A cancelled context stops the fleet without writing.
func TestWorkflowFleetCancelled(t *testing.T) {
	a := newFleetTestOrg(t, 1)
	a.seed(t)
	f, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "c", Orgs: []string{fleetOID(1)}}), fleetMap(a))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := a.writes()
	res, err := f.Promote(ctx, "c", fleetExec)
	require.ErrorIs(t, err, ErrWorkflowStageBlocked)
	require.Equal(t, WorkflowOrgError, res.Plan.Orgs[0].State)
	require.Equal(t, w, a.writes())
}

func TestWorkflowFleetCancelPermissionRead(t *testing.T) {
	a := newFleetTestOrg(t, 1)
	a.seed(t)
	f, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}}), fleetMap(a))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.ms.CustomHandlers["/v1/who"] = func(w http.ResponseWriter, r *http.Request) {
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("permission read did not stop on cancellation")
		}
	}
	a.ms.ResetCalls()
	r, err := f.Promote(ctx, "canary", fleetExec)
	require.ErrorIs(t, err, ErrWorkflowStageBlocked)
	require.Equal(t, context.Canceled.Error(), r.Plan.Orgs[0].Error)
	require.Zero(t, a.writes())
}

func TestWorkflowFleetCancelAfterSource(t *testing.T) {
	a := newFleetTestOrg(t, 1)
	a.seed(t)
	f, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}}), fleetMap(a))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mux := http.NewServeMux()
	a.ms.registerRoutes(mux)
	a.ms.CustomHandlers["/v1/hive/workflow/"] = func(w http.ResponseWriter, r *http.Request) {
		// Cancel while the Hive update is in progress and before it replies.
		if r.Method == http.MethodPost {
			cancel()
		}
		mux.ServeHTTP(w, r)
	}
	a.ms.ResetCalls()
	res, err := f.Promote(ctx, "canary", fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOrgChange{OID: fleetOID(1), Outcome: WorkflowOutcomeSourceOnly, SourceWritten: true, Error: context.Canceled.Error()}, res.Changes[0])
	require.Equal(t, 1, a.writes())
	p, _ := a.record(WorkflowPolicyHive)
	require.Equal(t, WorkflowSourceSHA256([]byte(fleetV1)), p.Data["sha256"])
}

func TestWorkflowFleetHealthReadFailures(t *testing.T) {
	ctx := context.Background()
	a, b := newFleetTestOrg(t, 1), newFleetTestOrg(t, 2)
	a.seed(t)
	b.seed(t)
	f, err := NewWorkflowFleet(fleetRollout(
		WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}, Health: &WorkflowHealthGate{Window: WorkflowWindow1h, MinRuns: 1}},
		WorkflowRolloutStage{Name: "wave", Orgs: []string{fleetOID(2)}},
	), fleetMap(a, b))
	require.NoError(t, err)
	r, err := f.Promote(ctx, "canary", fleetExec)
	require.NoError(t, err)
	require.True(t, r.Complete())
	b.ms.ResetCalls()
	later := WorkflowFleetOptions{Mode: WorkflowFleetExecute, Now: func() time.Time { return time.Now().Add(2 * time.Hour) }}
	a.ops.Store(`{"window":"24h","total":10,"workflows":[{"workflow":"triage","total":10,"states":{"completed":10}}]}`)
	r, err = f.Promote(ctx, "wave", later)
	require.ErrorIs(t, err, ErrWorkflowStageBlocked)
	require.NotNil(t, r.Health)
	h := r.Health.Orgs[0]
	require.Equal(t, []string{"error"}, h.Reasons)
	require.Contains(t, h.Error, "window")
	require.Zero(t, h.Total)
	require.Zero(t, b.writes())

	for _, tc := range []struct {
		path   string
		status int
		want   string
	}{
		{"/v1/workflows/", 403, "workflow.run.get"},
		{"/v1/workflows/", 400, "reading workflow operations failed"},
		{"/v1/hive/workflow_policy/", 403, "workflow_policy.get"},
		{"/v1/hive/workflow_policy/", 400, "reading workflow policy failed"},
	} {
		t.Run(fmt.Sprintf("%s%d", tc.path, tc.status), func(t *testing.T) {
			a.ms.CustomHandlers[tc.path] = func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":"sensitive proxy text"}`))
			}
			report, err := f.CheckHealth(ctx, "canary", later)
			require.NoError(t, err)
			require.False(t, report.Passed)
			org := report.Orgs[0]
			require.Equal(t, []string{"error"}, org.Reasons)
			require.Contains(t, org.Error, tc.want)
			require.NotContains(t, org.Error, "sensitive")
		})
	}
}

func TestWorkflowFleetRecordDrift(t *testing.T) {
	for _, code := range []string{"source_disabled", "policy_disabled", "unexpected_source", "revisions_full"} {
		t.Run(code, func(t *testing.T) {
			a := newFleetTestOrg(t, 1)
			a.seed(t)
			rollout := fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}})
			src, _ := a.record(WorkflowHive)
			pol, _ := a.record(WorkflowPolicyHive)
			switch code {
			case "source_disabled":
				src.UsrMtd.Enabled = false
			case "policy_disabled":
				pol.UsrMtd.Enabled = false
			case "unexpected_source":
				src.Data["source"] = fleetV1 + " "
			case "revisions_full":
				// A valid source and the previous pinned source always fit.
				// Exercise the defensive check on a corrupt, oversized record.
				large := fleetV1 + strings.Repeat(" ", WorkflowMaxRecordSourceBytes)
				src.Data["source"] = large
				rollout.PreviousSHA256 = WorkflowSourceSHA256([]byte(large))
				pol.Data["sha256"] = rollout.PreviousSHA256
			}
			a.ms.mu.Lock()
			a.ms.HiveStore[WorkflowHive+"/"+fleetOID(1)]["triage"] = src
			a.ms.HiveStore[WorkflowPolicyHive+"/"+fleetOID(1)]["triage"] = pol
			a.ms.mu.Unlock()
			a.ms.ResetCalls()
			f, err := NewWorkflowFleet(rollout, fleetMap(a))
			require.NoError(t, err)
			r, err := f.Promote(context.Background(), "canary", fleetExec)
			require.ErrorIs(t, err, ErrWorkflowStageBlocked)
			require.Contains(t, issueCodes(r.Plan.Orgs[0].Issues), code)
			require.Zero(t, a.writes())
		})
	}
}

func TestWorkflowFleetFullHistory(t *testing.T) {
	a := newFleetTestOrg(t, 1)
	a.seed(t)
	src, err := a.org.WorkflowGetSource("triage")
	require.NoError(t, err)
	history := make([]string, WorkflowMaxRevisions)
	for i := range history {
		history[i] = workflowVersion(i, 0)
	}
	require.NoError(t, a.org.WorkflowPutSourceRecord("triage", WorkflowSourceWrite{Source: []byte(fleetV1), Revisions: history}, src.ETag, nil))
	f, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "canary", Orgs: []string{fleetOID(1)}}), fleetMap(a))
	require.NoError(t, err)
	ctx := context.Background()
	require.Empty(t, f.Plan(ctx).Drift())
	r, err := f.Promote(ctx, "canary", fleetExec)
	require.NoError(t, err)
	require.True(t, r.Complete())
	src, err = a.org.WorkflowGetSource("triage")
	require.NoError(t, err)
	require.Equal(t, fleetV2, src.Source)
	require.Equal(t, append([]string{fleetV1}, history[:len(history)-1]...), src.Revisions)
	back, err := f.Rollback(ctx, []string{fleetOID(1)}, fleetExec)
	require.NoError(t, err)
	require.Equal(t, WorkflowOutcomeWritten, back.Changes[0].Outcome)
}
