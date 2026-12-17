package limacharlie

import (
	"context"
	"maps"
	"sync"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

func (f *WorkflowFleet) run(ctx context.Context, ids []string, res *WorkflowStageResult, opts WorkflowFleetOptions, work func(context.Context, *WorkflowOrgChange) error) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var mu sync.Mutex
	var failure error
	res.Changes = make([]WorkflowOrgChange, len(ids))
	for i, id := range ids {
		res.Changes[i] = WorkflowOrgChange{OID: id, PlanSHA256: opts.PlanSHA256, OperationID: opts.OperationID, Outcome: WorkflowOutcomeNotAttempted}
	}
	f.each(ctx, len(ids), func(i int) {
		c := &res.Changes[i]
		if e := work(ctx, c); e != nil {
			c.fail(e)
		}
		if opts.Mode == WorkflowFleetExecute && opts.Checkpoint != nil {
			mu.Lock()
			defer mu.Unlock()
			if e := opts.Checkpoint(*c); e != nil && failure == nil {
				failure = e
				stop()
			}
		}
	})
	if failure != nil {
		return failure
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !res.Complete() {
		return ErrWorkflowIncomplete
	}
	return nil
}

func validWorkflowMode(m WorkflowFleetMode) bool {
	return m == WorkflowFleetExecute || m == WorkflowFleetDryRun
}

// Stage installs missing packages only with explicit source authority, then
// changes the candidate digest, keeping all profiles. It never writes policy.
func (f *WorkflowFleet) Stage(ctx context.Context, stage string, source *Organization, opts WorkflowFleetOptions) (*WorkflowStageResult, error) {
	ids, e := f.StageOrgs(stage)
	if e != nil || !validWorkflowMode(opts.Mode) || opts.Mode == WorkflowFleetExecute && !workflowText(opts.OperationID, 128) {
		return nil, ErrWorkflowRequest
	}
	if source != nil && (source.client == nil || !ValidWorkflowOID(source.GetOID())) {
		return nil, ErrWorkflowRequest
	}
	opts.PlanSHA256 = f.rolloutDigest
	opts.Prior = maps.Clone(opts.Prior)
	for id, c := range opts.Prior {
		if _, ok := f.targets[id]; !ok || c.OID != id || c.OperationID != opts.OperationID || c.PlanSHA256 != f.rolloutDigest {
			return nil, ErrWorkflowPlanChanged
		}
	}
	res := &WorkflowStageResult{Stage: stage}
	e = f.run(ctx, ids, res, opts, func(ctx context.Context, c *WorkflowOrgChange) error {
		id := c.OID
		t := f.targets[id]
		org := f.orgs[id]
		name := f.rollout.Workflow
		artifact := f.rollout.ArtifactSHA256
		s, e := f.read(ctx, id, true)
		if e != nil {
			return e
		}
		prev, e := f.previous(ctx, id, s)
		if e != nil {
			return e
		}
		c.PreviousReleaseSHA256 = prev.ReleaseSHA256
		c.PolicyETag = s.pol.SysMtd.Etag
		c.WorkflowETag = s.src.SysMtd.Etag
		prior, has := opts.Prior[id]
		if has && (prior.PolicyETag != "" && prior.PolicyETag != c.PolicyETag || prior.WorkflowETag != "" && prior.WorkflowETag != c.WorkflowETag) {
			return ErrWorkflowRecordChanged
		}
		if s.candidate.CandidateArtifactSHA256 != artifact && s.candidate.CandidateArtifactSHA256 != t.PreviousArtifactSHA256 {
			return ErrWorkflowRecordChanged
		}
		if prior.Outcome == WorkflowOutcomePrepared {
			r, e := org.WorkflowGetRelease(ctx, wf.GetReleaseRequest{ReleaseSHA256: prior.ReleaseSHA256})
			if e != nil {
				return e
			}
			if r.Workflow != name || r.ArtifactSHA256 != artifact || r.ProofSHA256 != prior.ProofSHA256 || r.State == "revoked" {
				return ErrWorkflowRecordChanged
			}
			*c = prior
			c.Revision = r.Revision
			return nil
		}
		if prior.TransferID != "" {
			c.TransferID = prior.TransferID
			c.SourceOID = prior.SourceOID
			if source != nil && source.GetOID() != c.SourceOID {
				return ErrWorkflowPlanChanged
			}
			v, e := org.WorkflowGetTransfer(ctx, wf.GetTransferRequest{TransferID: c.TransferID})
			if e != nil {
				return e
			}
			if v.SourceOID != c.SourceOID || v.TargetOID != id || v.ArtifactSHA256 != artifact {
				return ErrWorkflowPlanChanged
			}
			switch v.State {
			case "completed":
			case "queued", "building":
				c.Outcome = WorkflowOutcomePending
				return nil
			default:
				return &WorkflowError{Code: "transfer_failed"}
			}
		}
		_, e = org.WorkflowGetPackage(ctx, wf.GetPackageRequest{ArtifactSHA256: artifact})
		if e != nil {
			if WorkflowErrorCode(e) != "not_found" || source == nil || source.GetOID() == id || prior.TransferID != "" {
				return e
			}
			if opts.Mode == WorkflowFleetDryRun {
				c.Outcome = WorkflowOutcomeWouldWrite
				return nil
			}
			key, _ := wf.Digest([]string{opts.OperationID, f.rolloutDigest, source.GetOID(), id})
			transfer, e := org.WorkflowInstallPackage(ctx, source, artifact, key)
			if transfer != nil {
				c.TransferID = transfer.TransferID
				c.SourceOID = transfer.SourceOID
			}
			if e != nil {
				return e
			}
			c.Outcome = WorkflowOutcomePending
			return nil
		}
		if opts.Mode == WorkflowFleetDryRun {
			c.Outcome = WorkflowOutcomeWouldWrite
			return nil
		}
		if s.candidate.CandidateArtifactSHA256 != artifact {
			s.src.Data["candidate_artifact_sha256"] = artifact
			if e := org.workflowCAS(ctx, WorkflowHive, name, s.src.Data, c.WorkflowETag, s.src.UsrMtd); e != nil {
				return e
			}
			c.SourceWritten = true
			updated, e := org.workflowRead(ctx, WorkflowHive, name)
			if e != nil {
				return e
			}
			if !workflowEqual(updated.Data, s.src.Data) || !workflowEnabled(updated) {
				return ErrWorkflowRecordChanged
			}
			c.WorkflowETag = updated.SysMtd.Etag
		}
		r, e := org.workflowPrepare(ctx, name, t.Profile, artifact, c.PolicyETag, s.pol.Data)
		if e != nil {
			return e
		}
		if t.ExpectedBindingsSHA256 != "" && t.ExpectedBindingsSHA256 != r.BindingsSHA256 || t.ExpectedGrantCeilingSHA256 != "" && t.ExpectedGrantCeilingSHA256 != r.GrantCeilingSHA256 {
			return ErrWorkflowRecordChanged
		}
		c.ReleaseSHA256 = r.ReleaseSHA256
		c.ProofSHA256 = r.ProofSHA256
		c.Revision = r.Revision
		c.Outcome = WorkflowOutcomePrepared
		return nil
	})
	return res, e
}

func matchesWorkflowPolicy(s workflowState, p WorkflowReleasePin) bool {
	return s.policy.ApprovedArtifactSHA256 == p.ArtifactSHA256 && s.policy.BindingsSHA256 == p.BindingsSHA256
}

// preflight is read-only, including for dry runs. A saved receipt authorizes
// only the exact observed transition. Never adopt a newer etag on a conflict.
func (f *WorkflowFleet) preflight(ctx context.Context, row WorkflowOrgPlan, prior WorkflowOrgChange, rollback bool) (workflowState, bool, error) {
	id := row.OID
	s, e := f.read(ctx, id, rollback)
	if e != nil {
		return s, false, e
	}
	metadata, _ := wf.Digest(s.pol.UsrMtd)
	if row.MetadataSHA256 != metadata || s.grants != row.GrantsSHA256 || !maps.Equal(s.refs, row.ReferenceETags) {
		return s, false, ErrWorkflowRecordChanged
	}
	base, next := row.Previous, row.Desired
	etag := row.PolicyETag
	sourceETag := row.WorkflowETag
	candidate := row.CandidateArtifactSHA256
	if rollback {
		if !prior.PolicyWritten || prior.PolicyETag == "" || prior.ReleaseSHA256 != row.Desired.ReleaseSHA256 && prior.ReleaseSHA256 != row.Previous.ReleaseSHA256 {
			return s, false, ErrWorkflowRecordChanged
		}
		base, next = next, base
		etag = prior.PolicyETag
		if prior.SourceWritten && prior.WorkflowETag != "" {
			sourceETag = prior.WorkflowETag
			candidate = next.ArtifactSHA256
		}
	}
	if s.src.SysMtd.Etag != sourceETag || s.candidate.CandidateArtifactSHA256 != candidate {
		return s, false, ErrWorkflowRecordChanged
	}
	current := matchesWorkflowPolicy(s, next)
	if current {
		if prior.PolicyWritten && (!prior.Unknown || !prior.PolicyAttempted) && prior.ReleaseSHA256 == next.ReleaseSHA256 {
			etag = prior.PolicyETag
		} else if base != next {
			if !prior.Unknown || !prior.PolicyAttempted || prior.OID != id || prior.ReleaseSHA256 != next.ReleaseSHA256 {
				return s, false, ErrWorkflowRecordChanged
			}
			// A lost reply can be reconciled only against the exact reviewed tuple.
			etag = s.pol.SysMtd.Etag
		}
	} else if !matchesWorkflowPolicy(s, base) || !rollback && prior.PolicyWritten {
		return s, false, ErrWorkflowRecordChanged
	}
	if s.pol.SysMtd.Etag != etag {
		return s, false, ErrWorkflowRecordChanged
	}
	r, e := f.release(ctx, id, next.ReleaseSHA256)
	if e != nil {
		return s, false, e
	}
	want := s.policy
	want.ApprovedArtifactSHA256 = next.ArtifactSHA256
	want.BindingsSHA256 = next.BindingsSHA256
	if workflowPin(r) != next || !workflowEqual(want, r.Policy) {
		return s, false, ErrWorkflowRecordChanged
	}
	return s, current, nil
}

func (f *WorkflowFleet) apply(ctx context.Context, ids []string, rows map[string]WorkflowOrgPlan, opts WorkflowFleetOptions, res *WorkflowStageResult, rollback bool) error {
	res.Changes = make([]WorkflowOrgChange, len(ids))
	for i, id := range ids {
		res.Changes[i] = WorkflowOrgChange{OID: id, Outcome: WorkflowOutcomeNotAttempted}
	}
	f.each(ctx, len(ids), func(i int) {
		id := ids[i]
		if _, _, e := f.preflight(ctx, rows[id], opts.Prior[id], rollback); e != nil {
			res.Changes[i].fail(e)
		}
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, c := range res.Changes {
		if c.Error != "" {
			return ErrWorkflowStageBlocked
		}
	}
	return f.run(ctx, ids, res, opts, func(ctx context.Context, c *WorkflowOrgChange) error {
		id := c.OID
		row := rows[id]
		prior := opts.Prior[id]
		org := f.orgs[id]
		name := f.rollout.Workflow
		next := row.Desired
		if rollback {
			next = row.Previous
		}
		c.PreviousReleaseSHA256 = row.Previous.ReleaseSHA256
		c.ReleaseSHA256 = next.ReleaseSHA256
		c.ProofSHA256 = next.ProofSHA256
		c.Revision = next.Revision
		s, done, e := f.preflight(ctx, row, prior, rollback)
		if e != nil {
			// A failed re-read cannot erase the only receipt authorizing
			// rollback or reconciliation of an ambiguous previous write.
			if prior.PolicyWritten || prior.PolicyAttempted {
				*c = prior
			}
			return e
		}
		c.PolicyETag = s.pol.SysMtd.Etag
		c.WorkflowETag = s.src.SysMtd.Etag
		if done {
			c.Outcome = WorkflowOutcomeUnchanged
			c.PolicyWritten = prior.PolicyWritten || prior.Unknown && prior.PolicyAttempted
			c.SourceWritten = prior.SourceWritten
			c.Reconciled = prior.Reconciled
			if c.PolicyWritten && !c.Reconciled && opts.Mode == WorkflowFleetExecute {
				if err := org.workflowReconcile(ctx, name, next.ReleaseSHA256, c.PolicyETag, s.policy); err != nil {
					return err
				}
				c.Reconciled = true
			}
			if rollback {
				c.Outcome = WorkflowOutcomeRollback
			}
			return nil
		}
		if opts.Mode == WorkflowFleetDryRun {
			c.Outcome = WorkflowOutcomeWouldWrite
			return nil
		}
		// The engine requires the selected artifact to be staged even when
		// preparing a previous release. Rollback explicitly stages that candidate.
		if rollback {
			c.PolicyWritten = true
			c.ReleaseSHA256 = row.Desired.ReleaseSHA256
			c.SourceWritten = prior.SourceWritten
			if s.candidate.CandidateArtifactSHA256 != next.ArtifactSHA256 {
				s.src.Data["candidate_artifact_sha256"] = next.ArtifactSHA256
				if e := org.workflowCAS(ctx, WorkflowHive, name, s.src.Data, c.WorkflowETag, s.src.UsrMtd); e != nil {
					return e
				}
				c.SourceWritten = true
				stored, e := org.workflowRead(ctx, WorkflowHive, name)
				if e != nil {
					return e
				}
				if !workflowEqual(stored.Data, s.src.Data) || !workflowEnabled(stored) {
					return ErrWorkflowRecordChanged
				}
				c.WorkflowETag = stored.SysMtd.Etag
			}
		}
		prepared, e := org.workflowPrepare(ctx, name, row.Profile, next.ArtifactSHA256, c.PolicyETag, s.pol.Data)
		if e != nil {
			return e
		}
		if workflowPin(prepared) != next || prepared.State != "prepared" && prepared.State != "ready" || len(prepared.Blockers) != 0 {
			return ErrWorkflowRecordChanged
		}
		// A prior review or dependency may have changed while preparing.
		baseline := prior
		if rollback {
			baseline = *c
		}
		latest, done, e := f.preflight(ctx, row, baseline, rollback)
		if e != nil {
			return e
		}
		if done {
			return ErrWorkflowRecordChanged
		}
		if latest.pol.SysMtd.Etag != c.PolicyETag {
			return ErrWorkflowRecordChanged
		}
		c.ReleaseSHA256 = next.ReleaseSHA256
		c.PolicyAttempted = true
		e = org.workflowCAS(ctx, WorkflowPolicyHive, name, prepared.Policy, c.PolicyETag, latest.pol.UsrMtd)
		if e != nil && !IsWorkflowOutcomeUnknown(e) {
			return e
		}
		observed, readErr := org.workflowRead(ctx, WorkflowPolicyHive, name)
		if readErr != nil || observed.SysMtd.Etag == c.PolicyETag || !workflowEqual(observed.Data, prepared.Policy) || !workflowEqual(observed.UsrMtd, latest.pol.UsrMtd) {
			return &WorkflowError{Code: "outcome_unknown", Unknown: true}
		}
		c.PolicyWritten = true
		c.PolicyETag = observed.SysMtd.Etag
		c.Outcome = WorkflowOutcomeWritten
		c.PolicyAttempted = false
		if err := org.workflowReconcile(ctx, name, next.ReleaseSHA256, c.PolicyETag, prepared.Policy); err != nil {
			return err
		}
		c.Reconciled = true
		if rollback {
			c.Outcome = WorkflowOutcomeRollback
		}
		return nil
	})
}

// Promote verifies the approved plan, previous stages and whole requested
// stage before activating any target. Reinvoke with Prior to resume.
func (f *WorkflowFleet) Promote(ctx context.Context, stage string, opts WorkflowFleetOptions) (*WorkflowStageResult, error) {
	index, ok := f.stage[stage]
	if !ok || !validWorkflowMode(opts.Mode) {
		return nil, ErrWorkflowRequest
	}
	opts.Prior = maps.Clone(opts.Prior)
	rows, e := f.verify(opts)
	if e != nil {
		return nil, e
	}
	r := &WorkflowStageResult{Stage: stage}
	for i := 0; i < index; i++ {
		health, e := f.health(ctx, i, rows, opts)
		r.Health = health
		if e != nil {
			return r, e
		}
		if !health.Passed {
			return r, ErrWorkflowStageBlocked
		}
	}
	return r, f.apply(ctx, f.stages[index], rows, opts, r, false)
}

// Rollback accepts only an explicit subset with receipts for actual changes.
func (f *WorkflowFleet) Rollback(ctx context.Context, ids []string, opts WorkflowFleetOptions) (*WorkflowRollbackResult, error) {
	if len(ids) == 0 || len(ids) > len(f.targets) || !validWorkflowMode(opts.Mode) {
		return nil, ErrWorkflowRequest
	}
	opts.Prior = maps.Clone(opts.Prior)
	rows, e := f.verify(opts)
	if e != nil {
		return nil, e
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] || rows[id].OID == "" || !opts.Prior[id].PolicyWritten {
			return nil, ErrWorkflowPlanChanged
		}
		seen[id] = true
	}
	r := &WorkflowRollbackResult{Stage: "rollback"}
	return r, f.apply(ctx, ids, rows, opts, r, true)
}

type WorkflowOrgHealth struct {
	OID             string         `json:"oid"`
	ReleaseSHA256   string         `json:"release_sha256"`
	PromotedAt      time.Time      `json:"promoted_at"`
	ObservedAt      time.Time      `json:"observed_at"`
	Total           int            `json:"total"`
	Bad             int            `json:"bad"`
	Unknown         int            `json:"unknown"`
	OldestPendingMS int64          `json:"oldest_pending_ms"`
	States          map[string]int `json:"states"`
	Pages           int            `json:"pages"`
	Passed          bool           `json:"passed"`
	Error           string         `json:"error,omitempty"`
}

type WorkflowStageHealth struct {
	Stage  string              `json:"stage"`
	Passed bool                `json:"passed"`
	Orgs   []WorkflowOrgHealth `json:"orgs"`
}

func (f *WorkflowFleet) CheckHealth(ctx context.Context, stage string, opts WorkflowFleetOptions) (*WorkflowStageHealth, error) {
	i, ok := f.stage[stage]
	if !ok {
		return nil, ErrWorkflowRequest
	}
	rows, e := f.verify(opts)
	if e != nil {
		return nil, e
	}
	return f.health(ctx, i, rows, opts)
}

func (f *WorkflowFleet) health(ctx context.Context, i int, rows map[string]WorkflowOrgPlan, opts WorkflowFleetOptions) (*WorkflowStageHealth, error) {
	st := f.rollout.Stages[i]
	ids := f.stages[i]
	result := &WorkflowStageHealth{Stage: st.Name, Passed: true, Orgs: make([]WorkflowOrgHealth, len(ids))}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	f.each(ctx, len(ids), func(j int) {
		id := ids[j]
		row := rows[id]
		h := &result.Orgs[j]
		h.OID = id
		h.ReleaseSHA256 = row.Desired.ReleaseSHA256
		h.ObservedAt = now()
		s, done, e := f.preflight(ctx, row, opts.Prior[id], false)
		if e != nil {
			h.Error = workflowReason(e)
			return
		}
		if !done || opts.Prior[id].PolicyWritten && !opts.Prior[id].Reconciled {
			h.Error = "not_promoted"
			return
		}
		if st.Health == nil {
			h.Passed = true
			return
		}
		h.PromotedAt = time.UnixMilli(s.pol.SysMtd.LastMod)
		from := h.ObservedAt.Add(-st.Health.duration())
		if s.pol.SysMtd.LastMod <= 0 || h.PromotedAt.After(from) {
			h.Error = "soak_incomplete"
			return
		}
		budget := st.Health.MaxPages
		if budget == 0 {
			budget = 100
		}
		h.States = map[string]int{}
		seen := map[string]bool{}
		req := wf.ListRunsRequest{Workflow: f.rollout.Workflow, ReleaseSHA256: h.ReleaseSHA256, Limit: 100}
		e = f.orgs[id].WorkflowListRunsPages(ctx, req, budget, func(page *wf.RunPage) error {
			h.Pages++
			for _, run := range page.Items {
				if seen[run.RunID] || run.ArtifactSHA256 != row.Desired.ArtifactSHA256 || run.BindingsSHA256 != row.Desired.BindingsSHA256 || int64(run.CreatedMS) > h.ObservedAt.UnixMilli() || run.CreatedMS == 0 {
					return ErrWorkflowIncomplete
				}
				seen[run.RunID] = true
				if int64(run.CreatedMS) < from.UnixMilli() {
					continue
				}
				h.Total++
				h.States[run.State]++
				switch run.State {
				case "completed":
				case "failed", "partial", "blocked", "timed_out", "cancelled":
					h.Bad++
				case "needs_resolution":
					h.Unknown++
				case "accepted", "active", "waiting", "cancelling", "restoring":
					h.OldestPendingMS = max(h.OldestPendingMS, h.ObservedAt.UnixMilli()-int64(run.CreatedMS))
					if int64(run.DeadlineMS) <= h.ObservedAt.UnixMilli() {
						h.Bad++
					}
				default:
					return ErrWorkflowIncomplete
				}
			}
			return nil
		})
		if e != nil {
			h.Error = workflowReason(e)
			return
		}
		if h.Total < st.Health.MinRuns || h.Bad > st.Health.MaxBadRuns || h.Unknown > st.Health.MaxUnknown {
			h.Error = "health_gate"
			return
		}
		h.Passed = true
	})
	for _, h := range result.Orgs {
		if !h.Passed {
			result.Passed = false
		}
	}
	return result, ctx.Err()
}
