package limacharlie

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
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
	// StageBaseline binds staging to a prior complete discovery, allowing only
	// a missing destination package as a discovery blocker.
	StageBaseline *WorkflowRolloutPlan
	// ReconcileOnly permits recovery of Prior promotions, without preparation
	// or new source/policy writes. Untouched tenants are omitted from the result.
	ReconcileOnly bool
	// DispatchDeadline limits new policy sends after durable intent storage
	// and bounds the send context. In-flight expiry remains an unknown outcome
	// requiring ReconcileOnly recovery.
	DispatchDeadline time.Time
	Mode             WorkflowFleetMode
	OperationID      string
	Plan             *WorkflowRolloutPlan
	// PlanSHA256 must come from the authenticated approval, separately from Plan.
	PlanSHA256 string
	// Prior contains the latest authenticated checkpoint for each attempted OID.
	Prior map[string]WorkflowOrgChange
	// Execute requires a stable OperationID and a durable Checkpoint.
	// The callback runs serially before each effect and after observations.
	// Return an error to stop dispatching more work.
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
	PinsVerified             bool               `json:"pins_verified"`
	SourceVersion            string             `json:"source_version"`
	PolicyVersion            string             `json:"policy_version"`
	SourceSHA256             string             `json:"source_sha256"`
	CurrentState             string             `json:"current_state"`
	RequestedPreviousRelease string             `json:"requested_previous_release,omitempty"`
	PreparationUnverified    bool               `json:"preparation_unverified"`
	ExecutionBlocker         string             `json:"execution_blocker,omitempty"`
	OID                      string             `json:"oid"`
	Profile                  string             `json:"profile"`
	WorkflowETag             string             `json:"workflow_etag"`
	PolicyETag               string             `json:"policy_etag"`
	ReferenceETags           map[string]string  `json:"reference_etags,omitempty"`
	MetadataSHA256           string             `json:"metadata_sha256"`
	GrantsSHA256             string             `json:"grants_sha256"`
	CandidateArtifactSHA256  string             `json:"candidate_artifact_sha256"`
	Previous                 WorkflowReleasePin `json:"previous_release"`
	Desired                  WorkflowReleasePin `json:"desired_release"`
	Blocker                  string             `json:"blocker,omitempty"`
}

type WorkflowPlanPage struct {
	Stage  string            `json:"stage"`
	Rows   []WorkflowOrgPlan `json:"rows"`
	SHA256 string            `json:"sha256"`
}

type WorkflowRolloutPlan struct {
	Incomplete     bool               `json:"incomplete,omitempty"`
	Error          string             `json:"error,omitempty"`
	Workflow       string             `json:"workflow"`
	ArtifactSHA256 string             `json:"artifact_sha256"`
	RolloutSHA256  string             `json:"rollout_sha256"`
	Pages          []WorkflowPlanPage `json:"pages"`
	SHA256         string             `json:"sha256"`
}

type WorkflowOrgChange struct {
	StageBaselineSHA256   string                `json:"stage_baseline_sha256,omitempty"`
	BaseSourceVersion     string                `json:"base_source_version,omitempty"`
	SourceReceipt         *WorkflowWriteReceipt `json:"source_receipt,omitempty"`
	PolicyReceipt         *WorkflowWriteReceipt `json:"policy_receipt,omitempty"`
	SourceVersion         string                `json:"source_version,omitempty"`
	PolicyVersion         string                `json:"policy_version,omitempty"`
	PromotionETag         string                `json:"promotion_etag,omitempty"`
	OriginalCandidate     string                `json:"original_candidate,omitempty"`
	Phase                 string                `json:"phase"`
	Step                  string                `json:"step"`
	DryRun                bool                  `json:"dry_run,omitempty"`
	PreparationUnverified bool                  `json:"preparation_unverified,omitempty"`
	BaseWorkflowETag      string                `json:"base_workflow_etag,omitempty"`
	BasePolicyETag        string                `json:"base_policy_etag,omitempty"`
	BaseSHA256            string                `json:"base_sha256,omitempty"`
	ExpectedSourceSHA256  string                `json:"expected_source_sha256,omitempty"`
	ExpectedPolicySHA256  string                `json:"expected_policy_sha256,omitempty"`
	Predecessor           WorkflowReleasePin    `json:"predecessor"`
	Destination           WorkflowReleasePin    `json:"destination"`
	PrepareKey            string                `json:"prepare_key,omitempty"`
	ReconcileKey          string                `json:"reconcile_key,omitempty"`
	SourceAttempted       bool                  `json:"source_attempted,omitempty"`
	SourceAcknowledged    bool                  `json:"source_acknowledged,omitempty"`
	PolicyAcknowledged    bool                  `json:"policy_acknowledged,omitempty"`
	Unattributed          bool                  `json:"unattributed,omitempty"`
	TransferKey           string                `json:"transfer_key,omitempty"`
	TransferState         string                `json:"transfer_state,omitempty"`
	TransferExpiryMS      uint64                `json:"transfer_expiry_ms,omitempty"`
	TransferArtifact      string                `json:"transfer_artifact,omitempty"`
	OID                   string                `json:"oid"`
	OperationID           string                `json:"operation_id"`
	PlanSHA256            string                `json:"plan_sha256,omitempty"`
	Outcome               string                `json:"outcome"`
	Error                 string                `json:"error,omitempty"`
	Unknown               bool                  `json:"unknown,omitempty"`
	SourceWritten         bool                  `json:"source_written,omitempty"`
	Reconciled            bool                  `json:"reconciled,omitempty"`
	PolicyAttempted       bool                  `json:"policy_attempted,omitempty"`
	PolicyWritten         bool                  `json:"policy_written,omitempty"`
	WorkflowETag          string                `json:"workflow_etag,omitempty"`
	PolicyETag            string                `json:"policy_etag,omitempty"`
	ReleaseSHA256         string                `json:"release_sha256,omitempty"`
	ProofSHA256           string                `json:"proof_sha256,omitempty"`
	Revision              string                `json:"revision,omitempty"`
	PreviousReleaseSHA256 string                `json:"previous_release_sha256,omitempty"`
	TransferID            string                `json:"transfer_id,omitempty"`
	SourceOID             string                `json:"source_oid,omitempty"`
}

type WorkflowStageResult struct {
	CheckpointFailed bool                 `json:"checkpoint_failed,omitempty"`
	Stage            string               `json:"stage"`
	Changes          []WorkflowOrgChange  `json:"changes"`
	Health           *WorkflowStageHealth `json:"health,omitempty"`
}

type WorkflowRollbackResult = WorkflowStageResult

func (r *WorkflowStageResult) Complete() bool {
	if r == nil || r.CheckpointFailed || len(r.Changes) == 0 {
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
	case errors.Is(err, ErrWorkflowStageBlocked):
		return "stage_blocked"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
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
	secrets   []string
	current   *wf.Release
	who       WhoAmIJsonResponse
	src, pol  *HiveData
	policy    wf.Policy
	candidate WorkflowCandidate
	refs      map[string]string
	grants    string
}

func (org *Organization) workflowWho(ctx context.Context) (WhoAmIJsonResponse, error) {
	var who WhoAmIJsonResponse
	raw, e := org.workflowHTTP(ctx, "who", "GET", "who", nil, nil, 4<<20, false, 200)
	if e != nil {
		return who, e
	}
	if !workflowObject(raw) || json.Unmarshal(raw, &who) != nil {
		return who, ErrWorkflowIncomplete
	}
	return who, nil
}

func workflowPermissions(who WhoAmIJsonResponse, id string, perms ...string) error {
	for _, p := range perms {
		if !who.HasPermissionForOrg(id, p) {
			return &WorkflowError{Code: "unauthorized"}
		}
	}
	return nil
}

func (s workflowState) canWrite(id string, source, policy bool) error {
	perms := []string{"workflow.get", "workflow_policy.get", "workflow_policy.set"}
	if source {
		perms = append(perms, "workflow.set", "workflow.set.mtd")
	}
	if policy {
		perms = append(perms, "workflow_policy.set.mtd")
		// A changed pair requires secret authority again. The service
		// additionally verifies ACL scopes and existence at write time.
		if !s.who.HasPermissionForOrg(id, "secret.get") {
			for _, ref := range s.secrets {
				if ref != "" {
					perms = append(perms, "secret.get."+strings.TrimPrefix(ref, workflowSecretPrefix))
				}
			}
		}
	}
	return workflowPermissions(s.who, id, perms...)
}

func (f *WorkflowFleet) read(ctx context.Context, id string, capabilities bool) (workflowState, error) {
	var s workflowState
	org := f.orgs[id]
	t := f.targets[id]
	name := f.rollout.Workflow
	if org == nil || org.GetOID() != id {
		return s, ErrWorkflowPlanChanged
	}
	var e error
	if capabilities {
		s.who, e = org.workflowWho(ctx)
		if e != nil {
			return s, e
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
	if !validWorkflowWriteVersion(workflowVersion(s.src)) || !validWorkflowWriteVersion(workflowVersion(s.pol)) {
		return s, &WorkflowError{Code: "write_version_unsupported"}
	}
	if !workflowEnabled(s.src) || !workflowEnabled(s.pol) {
		return s, &WorkflowError{Code: "disabled"}
	}
	s.policy, e = workflowPolicy(s.pol.Data, id)
	if e != nil {
		return s, e
	}
	s.current, e = org.workflowCurrent(ctx, name, s.pol)
	if e != nil {
		return s, e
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
	s.secrets = []string{s.policy.Identity, s.policy.WebhookSecret}
	for _, t := range s.policy.Targets {
		s.secrets = append(s.secrets, t.ApiKey)
	}
	for _, c := range s.policy.Connections {
		s.secrets = append(s.secrets, c.Secret)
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
		if strings.HasPrefix(key, WorkflowConnectionHive+"/") {
			var c WorkflowSharedConnection
			b, e := wf.Canonical(h.Data)
			if e != nil || workflowStrictDecode(b, &c) != nil || ValidateWorkflowSharedConnection(c) != nil {
				return s, ErrWorkflowIncomplete
			}
			s.secrets = append(s.secrets, c.Secret, c.TestSecret)
		}
		s.refs[key] = h.SysMtd.Etag
	}
	return s, nil
}

// The server generates a non-repeating version for every committed mutation,
// including equal-content and metadata-only writes.
func workflowVersion(h *HiveData) string {
	if h == nil {
		return ""
	}
	return h.SysMtd.WriteVersion
}

func workflowRecordHash(data any, m UsrMtd) string {
	d, _ := wf.Digest([]any{data, workflowMetadata(m)})
	return d
}

func (f *WorkflowFleet) previous(id string, s workflowState) error {
	t := f.targets[id]
	if s.current.ArtifactSHA256 != t.PreviousArtifactSHA256 || t.PreviousReleaseSHA256 != "" && t.PreviousReleaseSHA256 != s.current.ReleaseSHA256 {
		return ErrWorkflowRecordChanged
	}
	if !workflowReady(s.current) {
		return &WorkflowError{Code: "release_blocked"}
	}
	return nil
}

func (f *WorkflowFleet) planRow(ctx context.Context, id string, a WorkflowApproval, freeze bool) (WorkflowOrgPlan, error) {
	t := f.targets[id]
	row := WorkflowOrgPlan{OID: id, Profile: t.Profile, RequestedPreviousRelease: t.PreviousReleaseSHA256, PreparationUnverified: true,
		Desired: WorkflowReleasePin{ArtifactSHA256: f.rollout.ArtifactSHA256, BindingsSHA256: t.ExpectedBindingsSHA256, GrantCeilingSHA256: t.ExpectedGrantCeilingSHA256}}
	s, e := f.read(ctx, id, false)
	if s.current != nil {
		row.Previous = workflowPin(s.current)
		row.CurrentState = s.current.State
		if s.policy.Paused {
			row.CurrentState = "paused"
		}
	}
	if e != nil {
		return row, e
	}
	row.WorkflowETag = s.src.SysMtd.Etag
	row.PolicyETag = s.pol.SysMtd.Etag
	row.ReferenceETags = s.refs
	row.GrantsSHA256 = s.grants
	row.MetadataSHA256, _ = wf.Digest(workflowMetadata(s.pol.UsrMtd))
	row.SourceVersion = workflowVersion(s.src)
	row.PolicyVersion = workflowVersion(s.pol)
	row.SourceSHA256 = workflowRecordHash(s.src.Data, s.src.UsrMtd)
	row.CandidateArtifactSHA256 = s.candidate.CandidateArtifactSHA256
	s.who, e = f.orgs[id].workflowWho(ctx)
	if e != nil {
		row.ExecutionBlocker = "unverified"
		return row, e
	}
	if e = s.canWrite(id, row.CandidateArtifactSHA256 != f.rollout.ArtifactSHA256, true); e != nil {
		row.ExecutionBlocker = workflowReason(e)
		if freeze {
			return row, e
		}
	}
	if e = f.previous(id, s); e != nil {
		return row, e
	}
	if !freeze {
		if row.CandidateArtifactSHA256 != f.rollout.ArtifactSHA256 && row.CandidateArtifactSHA256 != t.PreviousArtifactSHA256 {
			return row, ErrWorkflowRecordChanged
		}
		_, e = f.orgs[id].WorkflowGetPackage(ctx, wf.GetPackageRequest{ArtifactSHA256: f.rollout.ArtifactSHA256})
		return row, e
	}
	if row.CandidateArtifactSHA256 != f.rollout.ArtifactSHA256 || a.Profile != t.Profile || a.PolicyETag != row.PolicyETag || a.ExpectedVersion != row.PolicyVersion {
		return row, ErrWorkflowRecordChanged
	}
	desired, e := f.orgs[id].workflowGate(ctx, f.rollout.Workflow, a.ReleaseSHA256)
	if e != nil {
		return row, e
	}
	if !a.matches(desired) || desired.ArtifactSHA256 != f.rollout.ArtifactSHA256 || !t.matches(desired) {
		return row, ErrWorkflowRecordChanged
	}
	row.Desired = workflowPin(desired)
	row.PinsVerified = true
	if row.Previous.ArtifactSHA256 == row.Desired.ArtifactSHA256 && row.Previous.BindingsSHA256 == row.Desired.BindingsSHA256 && row.Previous != row.Desired {
		return row, ErrWorkflowRecordChanged
	}
	return row, nil
}

func (t WorkflowTarget) matches(r *wf.Release) bool {
	return (t.ExpectedBindingsSHA256 == "" || t.ExpectedBindingsSHA256 == r.BindingsSHA256) && (t.ExpectedGrantCeilingSHA256 == "" || t.ExpectedGrantCeilingSHA256 == r.GrantCeilingSHA256)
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
	if ctx.Err() != nil {
		return p, ctx.Err()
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
	p, e := f.plan(ctx, nil, false)
	if e != nil {
		p.Incomplete = true
		p.Error = workflowReason(e)
	}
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
	if p == nil || p.Incomplete || p.Error != "" || p.SHA256 == "" || p.SHA256 != opts.PlanSHA256 || p.RolloutSHA256 != f.rolloutDigest || p.ArtifactSHA256 != f.rollout.ArtifactSHA256 || p.Workflow != f.rollout.Workflow || len(p.Pages) > len(f.targets) || p.digest() != p.SHA256 {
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
			if index >= len(f.stages[stage]) || row.OID != f.stages[stage][index] || row.Blocker != "" || !row.PinsVerified || row.ExecutionBlocker != "" {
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
		if _, ok := rows[id]; !ok || c.OID != id || c.PlanSHA256 != p.SHA256 || c.DryRun || c.OperationID == "" || c.OperationID != opts.OperationID || c.Phase != "promote" && c.Phase != "rollback" {
			return nil, ErrWorkflowPlanChanged
		}
	}
	return rows, nil
}
