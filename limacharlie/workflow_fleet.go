package limacharlie

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

type WorkflowFleetMode int

const (
	WorkflowFleetDryRun WorkflowFleetMode = iota + 1
	WorkflowFleetExecute
	WorkflowOutcomeWouldWrite   = "would_write"
	WorkflowOutcomeWritten      = "written"
	WorkflowOutcomeUnchanged    = "unchanged"
	WorkflowOutcomeSourceOnly   = "source_staged"
	WorkflowOutcomeFailed       = "failed"
	WorkflowOutcomeNotAttempted = "not_attempted"
	WorkflowOutcomePending      = "transfer_pending"
	WorkflowOutcomePrepared     = "prepared"
	WorkflowOutcomeRollback     = "rolled_back"
)

type WorkflowFleetOptions struct {
	Mode        WorkflowFleetMode
	OperationID string
	Plan        *WorkflowRolloutPlan
	// PlanSHA256 must come from the authenticated approval, separately from Plan.
	PlanSHA256 string
	// Prior contains the latest authenticated checkpoint for each attempted OID.
	Prior map[string]WorkflowOrgChange
	// Checkpoint is serialized. Return an error to stop dispatching more work.
	Checkpoint func(WorkflowOrgChange) error
	Now        func() time.Time
}

type WorkflowReleasePin struct {
	ArtifactSHA256     string `json:"artifact_sha256"`
	BindingsSHA256     string `json:"bindings_sha256"`
	ReleaseSHA256      string `json:"release_sha256"`
	ProofSHA256        string `json:"proof_sha256"`
	GrantCeilingSHA256 string `json:"grant_ceiling_sha256"`
	GatePolicySHA256   string `json:"gate_policy_sha256"`
	Revision           string `json:"revision"`
}

type WorkflowOrgPlan struct {
	OID                     string             `json:"oid"`
	Profile                 string             `json:"profile"`
	WorkflowETag            string             `json:"workflow_etag"`
	PolicyETag              string             `json:"policy_etag"`
	ReferenceETags          map[string]string  `json:"reference_etags,omitempty"`
	MetadataSHA256          string             `json:"metadata_sha256"`
	GrantsSHA256            string             `json:"grants_sha256"`
	CandidateArtifactSHA256 string             `json:"candidate_artifact_sha256"`
	Previous                WorkflowReleasePin `json:"previous_release"`
	Desired                 WorkflowReleasePin `json:"desired_release"`
	Blocker                 string             `json:"blocker,omitempty"`
}

type WorkflowPlanPage struct {
	Stage  string            `json:"stage"`
	Rows   []WorkflowOrgPlan `json:"rows"`
	SHA256 string            `json:"sha256"`
}

type WorkflowRolloutPlan struct {
	Workflow       string             `json:"workflow"`
	ArtifactSHA256 string             `json:"artifact_sha256"`
	RolloutSHA256  string             `json:"rollout_sha256"`
	Pages          []WorkflowPlanPage `json:"pages"`
	SHA256         string             `json:"sha256"`
}

type WorkflowOrgChange struct {
	OID                   string `json:"oid"`
	OperationID           string `json:"operation_id"`
	PlanSHA256            string `json:"plan_sha256,omitempty"`
	Outcome               string `json:"outcome"`
	Error                 string `json:"error,omitempty"`
	Unknown               bool   `json:"unknown,omitempty"`
	SourceWritten         bool   `json:"source_written,omitempty"`
	Reconciled            bool   `json:"reconciled,omitempty"`
	PolicyAttempted       bool   `json:"policy_attempted,omitempty"`
	PolicyWritten         bool   `json:"policy_written,omitempty"`
	WorkflowETag          string `json:"workflow_etag,omitempty"`
	PolicyETag            string `json:"policy_etag,omitempty"`
	ReleaseSHA256         string `json:"release_sha256,omitempty"`
	ProofSHA256           string `json:"proof_sha256,omitempty"`
	Revision              string `json:"revision,omitempty"`
	PreviousReleaseSHA256 string `json:"previous_release_sha256,omitempty"`
	TransferID            string `json:"transfer_id,omitempty"`
	SourceOID             string `json:"source_oid,omitempty"`
}

type WorkflowStageResult struct {
	Stage   string               `json:"stage"`
	Changes []WorkflowOrgChange  `json:"changes"`
	Health  *WorkflowStageHealth `json:"health,omitempty"`
}

type WorkflowRollbackResult = WorkflowStageResult

func (r *WorkflowStageResult) Complete() bool {
	if r == nil || len(r.Changes) == 0 {
		return false
	}
	for _, c := range r.Changes {
		if c.Unknown || c.Error != "" {
			return false
		}
		switch c.Outcome {
		case WorkflowOutcomeWritten, WorkflowOutcomeUnchanged, WorkflowOutcomeWouldWrite, WorkflowOutcomePrepared, WorkflowOutcomeRollback:
		default:
			return false
		}
	}
	return true
}

func workflowReason(err error) string {
	if code := WorkflowErrorCode(err); code != "" {
		return code
	}
	switch {
	case errors.Is(err, ErrWorkflowRecordChanged):
		return "conflict"
	case errors.Is(err, ErrWorkflowPlanChanged):
		return "plan_changed"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, ErrWorkflowIncomplete):
		return "incomplete"
	case errors.Is(err, ErrWorkflowRequest):
		return "invalid"
	}
	return "failed"
}

func (c *WorkflowOrgChange) fail(err error) {
	c.Error = workflowReason(err)
	c.Unknown = c.Unknown || IsWorkflowOutcomeUnknown(err)
	c.Outcome = WorkflowOutcomeFailed
	if c.SourceWritten && !c.PolicyWritten {
		c.Outcome = WorkflowOutcomeSourceOnly
	}
}

func (f *WorkflowFleet) each(ctx context.Context, n int, fn func(int)) {
	indices := make(chan int)
	var wg sync.WaitGroup
	for range min(n, f.rollout.Concurrency) {
		wg.Go(func() {
			for j := range indices {
				if ctx.Err() == nil {
					fn(j)
				}
			}
		})
	}
	for i := range n {
		select {
		case indices <- i:
		case <-ctx.Done():
			close(indices)
			wg.Wait()
			return
		}
	}
	close(indices)
	wg.Wait()
}

type workflowState struct {
	src, pol  *HiveData
	policy    wf.Policy
	candidate WorkflowCandidate
	refs      map[string]string
	grants    string
}

func (f *WorkflowFleet) read(ctx context.Context, id string, stage bool) (workflowState, error) {
	var s workflowState
	org := f.orgs[id]
	t := f.targets[id]
	name := f.rollout.Workflow
	if org == nil || org.GetOID() != id {
		return s, ErrWorkflowPlanChanged
	}
	raw, e := org.workflowHTTP(ctx, "who", "GET", "who", nil, nil, 4<<20, false, 200)
	if e != nil {
		return s, e
	}
	var who WhoAmIJsonResponse
	if !workflowObject(raw) || json.Unmarshal(raw, &who) != nil {
		return s, ErrWorkflowIncomplete
	}
	perms := []string{"workflow.get", "workflow_policy.get", "workflow_policy.set", "workflow_policy.set.mtd"}
	if stage {
		perms = append(perms, "workflow.set", "workflow.set.mtd")
	}
	for _, p := range perms {
		if !who.HasPermissionForOrg(id, p) {
			return s, &WorkflowError{Code: "unauthorized"}
		}
	}
	s.src, e = org.workflowRead(ctx, WorkflowHive, name)
	if e != nil {
		return s, e
	}
	s.pol, e = org.workflowRead(ctx, WorkflowPolicyHive, name)
	if e != nil {
		return s, e
	}
	if !workflowEnabled(s.src) || !workflowEnabled(s.pol) {
		return s, &WorkflowError{Code: "disabled"}
	}
	s.policy, e = workflowPolicy(s.pol.Data, id)
	if e != nil {
		return s, e
	}
	if (s.policy.Identity != "" || s.policy.WebhookSecret != "" || len(s.policy.Connections) > 0 || len(s.policy.Targets) > 0) && !who.HasPermissionForOrg(id, "secret.get") {
		return s, &WorkflowError{Code: "unauthorized"}
	}
	if s.policy.Paused {
		return s, &WorkflowError{Code: "paused"}
	}
	b, _ := json.Marshal(s.src.Data)
	s.candidate, e = ParseWorkflowCandidate(b, id)
	if e != nil {
		return s, e
	}
	profile, ok := s.candidate.Profiles[t.Profile]
	if !ok {
		return s, &WorkflowError{Code: "profile_missing"}
	}
	s.grants, e = wf.Digest(workflowGrants(s.pol.Data))
	if e != nil {
		return s, e
	}
	s.refs = map[string]string{}
	refs := map[string]string{}
	for _, v := range profile.Connections {
		refs[WorkflowConnectionHive+"/"+v] = v
	}
	for _, v := range s.policy.SharedConnections {
		refs[WorkflowConnectionHive+"/"+v] = v
	}
	for _, v := range profile.Tables {
		refs[WorkflowTableHive+"/"+v] = v
	}
	for v := range s.policy.Tables {
		refs[WorkflowTableHive+"/"+v] = v
	}
	for _, key := range slices.Sorted(maps.Keys(refs)) {
		v := refs[key]
		h, e := org.workflowRead(ctx, key[:len(key)-len(v)-1], v)
		if e != nil {
			return s, e
		}
		if !workflowEnabled(h) {
			return s, &WorkflowError{Code: "dependency_disabled"}
		}
		s.refs[key] = h.SysMtd.Etag
	}
	return s, nil
}

// This lookup key mirrors the pinned registry. A hash alone never proves
// approval. Fetch the release and check the complete policy and gate below.
func workflowReleaseKey(oid, name string, p wf.Policy) string {
	raw, _ := wf.Canonical(p)
	var m wf.Object
	_ = json.Unmarshal(raw, &m)
	for _, k := range []string{"approved_artifact_sha256", "bindings_sha256", "paused", "owner", "max_active", "max_starts_per_hour", "monitor", "require_tests", "require_review"} {
		delete(m, k)
	}
	grant, _ := wf.Digest(m)
	gate, _ := wf.Digest([]any{"lc.gates.v1", p.RequireReview, p.RequireTests})
	id, _ := wf.Digest([]any{"lc.release.v1", oid, name, p.ApprovedArtifactSHA256, p.BindingsSHA256, grant, gate})
	return id
}

func workflowPin(r *wf.Release) WorkflowReleasePin {
	return WorkflowReleasePin{ArtifactSHA256: r.ArtifactSHA256, BindingsSHA256: r.BindingsSHA256, ReleaseSHA256: r.ReleaseSHA256, ProofSHA256: r.ProofSHA256, GrantCeilingSHA256: r.GrantCeilingSHA256, GatePolicySHA256: r.GatePolicySHA256, Revision: r.Revision}
}

func (f *WorkflowFleet) release(ctx context.Context, id, digest string) (*wf.Release, error) {
	r, e := f.orgs[id].WorkflowGetRelease(ctx, wf.GetReleaseRequest{ReleaseSHA256: digest})
	if e != nil {
		return nil, e
	}
	if r.Workflow != f.rollout.Workflow || r.State != "ready" || len(r.Blockers) > 0 {
		return nil, &WorkflowError{Code: "release_blocked"}
	}
	return r, nil
}

func (f *WorkflowFleet) previous(ctx context.Context, id string, s workflowState) (*wf.Release, error) {
	t := f.targets[id]
	if t.PreviousArtifactSHA256 != s.policy.ApprovedArtifactSHA256 {
		return nil, ErrWorkflowRecordChanged
	}
	digest := t.PreviousReleaseSHA256
	if digest == "" {
		digest = workflowReleaseKey(id, f.rollout.Workflow, s.policy)
	}
	r, e := f.release(ctx, id, digest)
	if e != nil {
		return nil, e
	}
	if !workflowEqual(s.policy, r.Policy) {
		return nil, ErrWorkflowRecordChanged
	}
	return r, nil
}

func (f *WorkflowFleet) planRow(ctx context.Context, id string, a WorkflowApproval, freeze bool) (WorkflowOrgPlan, error) {
	t := f.targets[id]
	row := WorkflowOrgPlan{OID: id, Profile: t.Profile}
	s, e := f.read(ctx, id, false)
	if e != nil {
		return row, e
	}
	row.WorkflowETag = s.src.SysMtd.Etag
	row.PolicyETag = s.pol.SysMtd.Etag
	row.ReferenceETags = s.refs
	row.GrantsSHA256 = s.grants
	row.MetadataSHA256, _ = wf.Digest(s.pol.UsrMtd)
	row.CandidateArtifactSHA256 = s.candidate.CandidateArtifactSHA256
	row.Previous = WorkflowReleasePin{ArtifactSHA256: s.policy.ApprovedArtifactSHA256, BindingsSHA256: s.policy.BindingsSHA256}
	if !freeze {
		if row.CandidateArtifactSHA256 != f.rollout.ArtifactSHA256 && row.CandidateArtifactSHA256 != t.PreviousArtifactSHA256 || row.Previous.ArtifactSHA256 != t.PreviousArtifactSHA256 && row.Previous.ArtifactSHA256 != f.rollout.ArtifactSHA256 {
			return row, ErrWorkflowRecordChanged
		}
		_, e = f.orgs[id].WorkflowGetPackage(ctx, wf.GetPackageRequest{ArtifactSHA256: f.rollout.ArtifactSHA256})
		return row, e
	}
	if row.CandidateArtifactSHA256 != f.rollout.ArtifactSHA256 || a.Profile != t.Profile || a.PolicyETag != row.PolicyETag {
		return row, ErrWorkflowRecordChanged
	}
	previous, e := f.previous(ctx, id, s)
	if e != nil {
		return row, e
	}
	desired, e := f.release(ctx, id, a.ReleaseSHA256)
	if e != nil {
		return row, e
	}
	row.Previous = workflowPin(previous)
	row.Desired = workflowPin(desired)
	p := s.policy
	p.ApprovedArtifactSHA256 = f.rollout.ArtifactSHA256
	p.BindingsSHA256 = desired.BindingsSHA256
	if !a.matches(desired) || !workflowEqual(p, desired.Policy) || t.ExpectedBindingsSHA256 != "" && t.ExpectedBindingsSHA256 != desired.BindingsSHA256 || t.ExpectedGrantCeilingSHA256 != "" && t.ExpectedGrantCeilingSHA256 != desired.GrantCeilingSHA256 {
		return row, ErrWorkflowRecordChanged
	}
	return row, nil
}

func (p *WorkflowRolloutPlan) digest() string {
	hashes := []string{}
	for _, page := range p.Pages {
		hashes = append(hashes, page.SHA256)
	}
	d, _ := wf.Digest([]any{2, p.Workflow, p.ArtifactSHA256, p.RolloutSHA256, hashes})
	return d
}

func (f *WorkflowFleet) plan(ctx context.Context, approvals map[string]WorkflowApproval, freeze bool) (*WorkflowRolloutPlan, error) {
	p := &WorkflowRolloutPlan{Workflow: f.rollout.Workflow, ArtifactSHA256: f.rollout.ArtifactSHA256, RolloutSHA256: f.rolloutDigest}
	blocked := false
	for i, ids := range f.stages {
		name := f.rollout.Stages[i].Name
		for group := range slices.Chunk(ids, f.rollout.PageSize) {
			rows := make([]WorkflowOrgPlan, len(group))
			f.each(ctx, len(rows), func(j int) {
				id := group[j]
				r, e := f.planRow(ctx, id, approvals[id], freeze)
				if e != nil {
					r.Blocker = workflowReason(e)
				}
				rows[j] = r
			})
			if ctx.Err() != nil {
				return p, ctx.Err()
			}
			for len(rows) > 0 {
				n := len(rows)
				var hash string
				for n > 0 {
					b, e := wf.Canonical([]any{name, rows[:n]})
					if e != nil {
						return p, ErrWorkflowIncomplete
					}
					if len(b) < (1<<20)-256 {
						hash = wf.Hash(b)
						break
					}
					n /= 2
				}
				if n == 0 {
					return p, ErrWorkflowIncomplete
				}
				for _, row := range rows[:n] {
					if row.Blocker != "" {
						blocked = true
					}
				}
				p.Pages = append(p.Pages, WorkflowPlanPage{Stage: name, Rows: rows[:n:n], SHA256: hash})
				rows = rows[n:]
			}
		}
	}
	if blocked {
		return p, ErrWorkflowStageBlocked
	}
	if freeze {
		p.SHA256 = p.digest()
	}
	return p, nil
}

// Plan is read-only drift discovery. Only Freeze produces an executable plan.
func (f *WorkflowFleet) Plan(ctx context.Context) *WorkflowRolloutPlan {
	p, _ := f.plan(ctx, nil, false)
	return p
}

func (f *WorkflowFleet) Freeze(ctx context.Context, approvals map[string]WorkflowApproval) (*WorkflowRolloutPlan, error) {
	if len(approvals) != len(f.targets) {
		return nil, ErrWorkflowPlanChanged
	}
	for id := range f.targets {
		if _, ok := approvals[id]; !ok {
			return nil, ErrWorkflowPlanChanged
		}
	}
	return f.plan(ctx, approvals, true)
}

func (f *WorkflowFleet) verify(opts WorkflowFleetOptions) (map[string]WorkflowOrgPlan, error) {
	p := opts.Plan
	if p == nil || p.SHA256 == "" || p.SHA256 != opts.PlanSHA256 || p.RolloutSHA256 != f.rolloutDigest || p.ArtifactSHA256 != f.rollout.ArtifactSHA256 || p.Workflow != f.rollout.Workflow || len(p.Pages) > len(f.targets) || p.digest() != p.SHA256 {
		return nil, ErrWorkflowPlanChanged
	}
	rows := map[string]WorkflowOrgPlan{}
	stage, index := 0, 0
	for _, page := range p.Pages {
		if stage >= len(f.stages) || page.Stage != f.rollout.Stages[stage].Name || len(page.Rows) == 0 || len(page.Rows) > f.rollout.PageSize {
			return nil, ErrWorkflowPlanChanged
		}
		b, e := wf.Canonical([]any{page.Stage, page.Rows})
		if e != nil || len(b) >= (1<<20)-256 || wf.Hash(b) != page.SHA256 {
			return nil, ErrWorkflowPlanChanged
		}
		for _, row := range page.Rows {
			if index >= len(f.stages[stage]) || row.OID != f.stages[stage][index] || row.Blocker != "" {
				return nil, ErrWorkflowPlanChanged
			}
			row.ReferenceETags = maps.Clone(row.ReferenceETags)
			rows[row.OID] = row
			index++
		}
		if index == len(f.stages[stage]) {
			stage++
			index = 0
		}
	}
	if stage != len(f.stages) {
		return nil, ErrWorkflowPlanChanged
	}
	for id, c := range opts.Prior {
		if _, ok := rows[id]; !ok || c.OID != id || c.PlanSHA256 != p.SHA256 {
			return nil, ErrWorkflowPlanChanged
		}
	}
	return rows, nil
}
