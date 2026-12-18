package limacharlie

import (
	"context"
	"maps"
	"sync"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

// A journal is scoped to one invocation. The caller authenticates its durable
// storage. No checkpoint contains a credential, URL, policy or source body.
type workflowJournal struct {
	result  *WorkflowStageResult
	rows    map[string]WorkflowOrgPlan
	ctx     context.Context
	stop    context.CancelFunc
	opts    WorkflowFleetOptions
	mu      sync.Mutex
	failure error
}

func validWorkflowOptions(o WorkflowFleetOptions) bool {
	return o.Mode == WorkflowFleetDryRun || o.Mode == WorkflowFleetExecute && workflowText(o.OperationID, 128) && o.Checkpoint != nil
}

func newWorkflowJournal(ctx context.Context, ids []string, res *WorkflowStageResult, opts WorkflowFleetOptions, phase string) *workflowJournal {
	ctx, stop := context.WithCancel(ctx)
	j := &workflowJournal{ctx: ctx, stop: stop, opts: opts, result: res}
	res.Changes = make([]WorkflowOrgChange, len(ids))
	for i, id := range ids {
		c, ok := opts.Prior[id]
		if !ok {
			c = WorkflowOrgChange{OID: id, PlanSHA256: opts.PlanSHA256, OperationID: opts.OperationID, Phase: phase, Outcome: WorkflowOutcomeNotAttempted}
		}
		c.DryRun = opts.Mode == WorkflowFleetDryRun
		res.Changes[i] = c
	}
	return j
}

func (j *workflowJournal) save(c *WorkflowOrgChange, step string) error {
	c.Step = step
	if j.opts.Mode == WorkflowFleetDryRun {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failure != nil {
		return j.failure
	}
	if e := j.opts.Checkpoint(*c); e != nil {
		j.failure = e
		j.result.CheckpointFailed = true
		j.stop()
		return e
	}
	return j.ctx.Err()
}

// Join the entire wave before proceeding. In-flight workers can finish after
// cancellation. Their last durable intent is sufficient for readback.
func (f *WorkflowFleet) wave(j *workflowJournal, res *WorkflowStageResult, work func(*WorkflowOrgChange) error) error {
	f.each(j.ctx, len(res.Changes), func(i int) {
		c := &res.Changes[i]
		c.Error = ""
		if err := work(c); err != nil {
			c.fail(err)
		}
		c.DryRun = j.opts.Mode == WorkflowFleetDryRun
		_ = j.save(c, c.Step)
	})
	if j.failure != nil {
		return j.failure
	}
	if j.ctx.Err() != nil {
		return j.ctx.Err()
	}
	for _, c := range res.Changes {
		if c.Error != "" {
			return ErrWorkflowStageBlocked
		}
	}
	return nil
}

func (c *WorkflowOrgChange) bind(p WorkflowReleasePin) {
	c.Destination = p
	c.ReleaseSHA256 = p.ReleaseSHA256
	c.ProofSHA256 = p.ProofSHA256
	c.Revision = p.Revision
}

func (c *WorkflowOrgChange) begin(s workflowState, artifact string) {
	c.Predecessor = workflowPin(s.current)
	c.PreviousReleaseSHA256 = s.current.ReleaseSHA256
	c.SourceVersion = workflowVersion(s.src)
	c.BaseSourceVersion = c.SourceVersion
	c.PolicyVersion = workflowVersion(s.pol)
	c.BasePolicyETag = s.pol.SysMtd.Etag
	c.PolicyETag = c.BasePolicyETag
	c.BaseWorkflowETag = s.src.SysMtd.Etag
	c.WorkflowETag = c.BaseWorkflowETag
	c.BaseSHA256, _ = wf.Digest([]any{workflowRecordHash(s.src.Data, s.src.UsrMtd), workflowRecordHash(s.pol.Data, s.pol.UsrMtd), s.refs})
	data := maps.Clone(s.src.Data)
	data["candidate_artifact_sha256"] = artifact
	c.ExpectedSourceSHA256 = workflowRecordHash(data, s.src.UsrMtd)
}

// The only permitted change to source is the candidate digest. Reconstruct
// the old state from the new one to check metadata, references and profiles.
func (c WorkflowOrgChange) sourceMatches(s workflowState, original string) bool {
	if c.SourceAcknowledged && !workflowReceiptMatches(c.SourceReceipt, s.src, WorkflowHive, c.OID) {
		return false
	}
	if c.SourceAttempted {
		if !c.SourceAcknowledged && c.SourceVersion == workflowVersion(s.src) && s.candidate.CandidateArtifactSHA256 == original {
			return true
		}
		return s.src.SysMtd.Etag != c.BaseWorkflowETag && workflowRecordHash(s.src.Data, s.src.UsrMtd) == c.ExpectedSourceSHA256
	}
	if c.SourceVersion != workflowVersion(s.src) {
		return false
	}
	if c.WorkflowETag != c.BaseWorkflowETag {
		return s.src.SysMtd.Etag == c.WorkflowETag && workflowRecordHash(s.src.Data, s.src.UsrMtd) == c.ExpectedSourceSHA256
	}
	return s.src.SysMtd.Etag == c.BaseWorkflowETag && s.candidate.CandidateArtifactSHA256 == original
}

func (f *WorkflowFleet) stageSource(j *workflowJournal, c *WorkflowOrgChange, s workflowState, artifact string) error {
	org := f.orgs[c.OID]
	// On explicit resume a pre-dispatch crash may have left only an
	// intent. Revalidate the entire old version before a new guarded CAS.
	if c.SourceAttempted && !c.SourceAcknowledged && c.SourceVersion == workflowVersion(s.src) {
		c.SourceAttempted = false
	}
	if !c.SourceAttempted && s.candidate.CandidateArtifactSHA256 == artifact {
		return nil
	}
	if !c.SourceAttempted {
		data := maps.Clone(s.src.Data)
		data["candidate_artifact_sha256"] = artifact
		if workflowRecordHash(data, s.src.UsrMtd) != c.ExpectedSourceSHA256 {
			return ErrWorkflowRecordChanged
		}
		c.SourceAttempted = true
		c.Unknown = true
		if e := j.save(c, "source_intent"); e != nil {
			return e
		}
		baseline := *c
		baseline.SourceAttempted = false
		var err error
		if c.Phase == "stage" {
			_, err = f.stageRead(j.ctx, &baseline, j.rows[c.OID])
		} else {
			_, _, err = f.inspect(j.ctx, j.rows[c.OID], baseline, true)
		}
		if err != nil {
			c.SourceAttempted = false
			c.Unknown = false
			c.Step = "source_refused"
			return err
		}
		ack, e := org.workflowVersionedCAS(j.ctx, WorkflowHive, f.rollout.Workflow, data, c.BaseWorkflowETag, c.SourceVersion, s.src.UsrMtd)
		if e != nil {
			if !IsWorkflowOutcomeUnknown(e) {
				c.SourceAttempted = false
				c.Unknown = false
			}
			return e
		}
		c.SourceReceipt = ack
		c.SourceAcknowledged = true
		if e := j.save(c, "source_acknowledged"); e != nil {
			return e
		}
	}
	h, e := org.workflowRead(j.ctx, WorkflowHive, f.rollout.Workflow)
	if e != nil {
		return e
	}
	if !workflowEnabled(h) || h.SysMtd.Etag == c.BaseWorkflowETag || workflowRecordHash(h.Data, h.UsrMtd) != c.ExpectedSourceSHA256 || c.SourceAcknowledged && !workflowReceiptMatches(c.SourceReceipt, h, WorkflowHive, c.OID) {
		return ErrWorkflowRecordChanged
	}
	c.SourceVersion = workflowVersion(h)
	c.WorkflowETag = h.SysMtd.Etag
	c.SourceWritten = c.SourceAcknowledged
	c.SourceAttempted = false
	c.Unknown = false
	return j.save(c, "source_verified")
}

// Use the exact key on recovery of an interrupted request. After a confirmed
// response a new invocation must resolve the profile afresh.
func (f *WorkflowFleet) prepare(j *workflowJournal, c *WorkflowOrgChange, s workflowState, artifact string) (*wf.Release, error) {
	if c.Step != "prepare_intent" {
		c.PrepareKey = workflowKey("")
	}
	c.Unknown = true
	if e := j.save(c, "prepare_intent"); e != nil {
		return nil, e
	}
	if c.Phase == "stage" {
		if _, e := f.stageRead(j.ctx, c, j.rows[c.OID]); e != nil {
			c.Unknown = false
			c.Step = "prepare_refused"
			return nil, e
		}
	}
	r, e := f.orgs[c.OID].workflowPrepare(j.ctx, f.rollout.Workflow, f.targets[c.OID].Profile, artifact, c.PolicyETag, s.pol.Data, c.PrepareKey)
	if e != nil {
		if !IsWorkflowOutcomeUnknown(e) {
			c.Unknown = false
			c.Step = "prepare_refused"
		}
		return nil, e
	}
	c.Unknown = false
	c.Step = "prepared"
	if !f.targets[c.OID].matches(r) && c.Phase != "rollback" {
		return nil, ErrWorkflowRecordChanged
	}
	return r, nil
}

func (f *WorkflowFleet) stageRead(ctx context.Context, c *WorkflowOrgChange, row WorkflowOrgPlan) (workflowState, error) {
	s, e := f.read(ctx, c.OID, true)
	if e != nil {
		return s, e
	}
	if e = f.previous(c.OID, s); e != nil {
		return s, e
	}
	if e = s.canWrite(c.OID, true, false); e != nil {
		return s, e
	}
	artifact := f.rollout.ArtifactSHA256
	if row.OID != "" {
		original := maps.Clone(s.src.Data)
		original["candidate_artifact_sha256"] = row.CandidateArtifactSHA256
		metadata, _ := wf.Digest(workflowMetadata(s.pol.UsrMtd))
		if row.OID != c.OID || row.Previous != workflowPin(s.current) || row.PolicyVersion != workflowVersion(s.pol) || row.PolicyETag != s.pol.SysMtd.Etag ||
			row.MetadataSHA256 != metadata || row.GrantsSHA256 != s.grants || !maps.Equal(row.ReferenceETags, s.refs) ||
			row.SourceSHA256 != workflowRecordHash(original, s.src.UsrMtd) ||
			(c.BaseSHA256 == "" && (row.SourceVersion != workflowVersion(s.src) || row.WorkflowETag != s.src.SysMtd.Etag || row.CandidateArtifactSHA256 != s.candidate.CandidateArtifactSHA256)) ||
			(c.BaseSHA256 != "" && (c.BaseSourceVersion != row.SourceVersion || c.BaseWorkflowETag != row.WorkflowETag || c.OriginalCandidate != row.CandidateArtifactSHA256)) {
			return s, ErrWorkflowRecordChanged
		}
	}
	if s.candidate.CandidateArtifactSHA256 != artifact && s.candidate.CandidateArtifactSHA256 != f.targets[c.OID].PreviousArtifactSHA256 {
		return s, ErrWorkflowRecordChanged
	}
	if c.BaseSHA256 == "" {
		c.begin(s, artifact)
		c.TransferArtifact = artifact
		c.OriginalCandidate = s.candidate.CandidateArtifactSHA256
	}
	if c.Predecessor != workflowPin(s.current) || c.BasePolicyETag != s.pol.SysMtd.Etag || c.PolicyVersion != workflowVersion(s.pol) || !c.sourceMatches(s, c.OriginalCandidate) {
		return s, ErrWorkflowRecordChanged
	}
	original := maps.Clone(s.src.Data)
	original["candidate_artifact_sha256"] = c.OriginalCandidate
	base, _ := wf.Digest([]any{workflowRecordHash(original, s.src.UsrMtd), workflowRecordHash(s.pol.Data, s.pol.UsrMtd), s.refs})
	if base != c.BaseSHA256 {
		return s, ErrWorkflowRecordChanged
	}
	return s, nil
}

// Stage installs missing packages only with explicit source authority, then
// changes the candidate digest, keeping all profiles. It never writes policy.
func (f *WorkflowFleet) Stage(ctx context.Context, stage string, source *Organization, opts WorkflowFleetOptions) (*WorkflowStageResult, error) {
	ids, e := f.StageOrgs(stage)
	if e != nil || !validWorkflowOptions(opts) || source != nil && (source.client == nil || !ValidWorkflowOID(source.GetOID())) {
		return nil, ErrWorkflowRequest
	}
	baselineRows, baselineHash, e := f.stageBaseline(opts.StageBaseline)
	if e != nil {
		return nil, e
	}
	opts.PlanSHA256 = f.rolloutDigest
	opts.Prior = maps.Clone(opts.Prior)
	for id, c := range opts.Prior {
		if _, ok := f.targets[id]; !ok || c.StageBaselineSHA256 != baselineHash || c.OID != id || c.DryRun || c.Phase != "stage" || c.OperationID != opts.OperationID || c.PlanSHA256 != f.rolloutDigest || c.SourceOID != "" && source != nil && source.GetOID() != c.SourceOID {
			return nil, ErrWorkflowPlanChanged
		}
	}
	res := &WorkflowStageResult{Stage: stage}
	j := newWorkflowJournal(ctx, ids, res, opts, "stage")
	j.rows = baselineRows
	for i := range res.Changes {
		res.Changes[i].StageBaselineSHA256 = baselineHash
	}
	defer j.stop()
	e = f.wave(j, res, func(c *WorkflowOrgChange) error {
		s, e := f.stageRead(j.ctx, c, j.rows[c.OID])
		if e != nil {
			return e
		}
		ready, e := f.install(j, c, s, source)
		if e != nil {
			return e
		}
		if opts.Mode == WorkflowFleetDryRun {
			if c.Unknown || c.SourceAttempted {
				return ErrWorkflowIncomplete
			}
			c.preview(false)
			return nil
		}
		if !ready {
			c.Outcome = WorkflowOutcomePending
			return nil
		}
		if c.TransferID != "" {
			s, e = f.stageRead(j.ctx, c, j.rows[c.OID])
			if e != nil {
				return e
			}
		}
		if e = f.stageSource(j, c, s, f.rollout.ArtifactSHA256); e != nil {
			return e
		}
		s, e = f.stageRead(j.ctx, c, j.rows[c.OID])
		if e != nil {
			return e
		}
		if c.Destination.ReleaseSHA256 == "" {
			r, e := f.prepare(j, c, s, f.rollout.ArtifactSHA256)
			if e != nil {
				return e
			}
			c.bind(workflowPin(r))
			if e = j.save(c, "prepared"); e != nil {
				return e
			}
		}
		// Stage may produce a pending review. Freeze checks eligibility later.
		r, e := f.orgs[c.OID].WorkflowGetRelease(j.ctx, wf.GetReleaseRequest{ReleaseSHA256: c.ReleaseSHA256})
		if e != nil {
			return e
		}
		pin := workflowPin(r)
		pin.Revision = c.Destination.Revision
		if r.Workflow != f.rollout.Workflow || pin != c.Destination || r.State == "revoked" {
			return ErrWorkflowRecordChanged
		}
		c.bind(workflowPin(r))
		c.Outcome = WorkflowOutcomePrepared
		c.Unknown = false
		c.Step = "staged"
		return nil
	})
	if e == nil && !res.Complete() {
		e = ErrWorkflowIncomplete
	}
	return res, e
}

func (c *WorkflowOrgChange) preview(done bool) {
	*c = WorkflowOrgChange{OID: c.OID, Phase: c.Phase, DryRun: true, PlanSHA256: c.PlanSHA256, OperationID: c.OperationID, PreparationUnverified: true, Outcome: WorkflowOutcomeWouldWrite, WorkflowETag: c.WorkflowETag, PolicyETag: c.PolicyETag}
	if done {
		c.Outcome = WorkflowOutcomeUnchanged
	}
}

// A receipt never substitutes for a live read. Both sides of a transition
// must retain the exact frozen grants, metadata, profile and dependency set.
func (f *WorkflowFleet) inspect(ctx context.Context, row WorkflowOrgPlan, c WorkflowOrgChange, write bool) (workflowState, bool, error) {
	s, e := f.read(ctx, row.OID, write)
	if e != nil {
		return s, false, e
	}
	rollback := c.Phase == "rollback"
	if write {
		if e = s.canWrite(row.OID, rollback, true); e != nil {
			return s, false, e
		}
	}
	metadata, _ := wf.Digest(workflowMetadata(s.pol.UsrMtd))
	if row.MetadataSHA256 != metadata || s.grants != row.GrantsSHA256 || !maps.Equal(s.refs, row.ReferenceETags) || !workflowReady(s.current) {
		return s, false, ErrWorkflowRecordChanged
	}
	base, next := row.Previous, row.Desired
	if rollback {
		base, next = next, base
	}
	if c.BaseSHA256 != "" && (c.Destination != next || c.Predecessor != base || c.BaseWorkflowETag != row.WorkflowETag || !rollback && c.BasePolicyETag != row.PolicyETag) {
		return s, false, ErrWorkflowPlanChanged
	}
	data := maps.Clone(s.src.Data)
	data["candidate_artifact_sha256"] = row.CandidateArtifactSHA256
	if workflowRecordHash(data, s.src.UsrMtd) != row.SourceSHA256 {
		return s, false, ErrWorkflowRecordChanged
	}
	if rollback && c.BaseSHA256 != "" {
		if !c.sourceMatches(s, row.CandidateArtifactSHA256) {
			return s, false, ErrWorkflowRecordChanged
		}
	} else if workflowVersion(s.src) != row.SourceVersion || s.src.SysMtd.Etag != row.WorkflowETag || s.candidate.CandidateArtifactSHA256 != row.CandidateArtifactSHA256 {
		return s, false, ErrWorkflowRecordChanged
	}
	actual := workflowPin(s.current)
	etag, version := row.PolicyETag, row.PolicyVersion
	if c.BaseSHA256 != "" {
		etag, version = c.BasePolicyETag, c.PolicyVersion
	}
	unchanged := actual == base && s.pol.SysMtd.Etag == etag && workflowVersion(s.pol) == version
	expectDestination := c.PolicyWritten || c.Unattributed || c.PolicyAttempted && (c.PolicyAcknowledged || !unchanged)
	if expectDestination {
		if c.PolicyAcknowledged && !workflowReceiptMatches(c.PolicyReceipt, s.pol, WorkflowPolicyHive, c.OID) {
			return s, false, ErrWorkflowRecordChanged
		}
		if actual != next || s.pol.SysMtd.Etag == etag || workflowRecordHash(s.pol.Data, s.pol.UsrMtd) != c.ExpectedPolicySHA256 || !c.PolicyAttempted && (s.pol.SysMtd.Etag != c.PolicyETag || workflowVersion(s.pol) != version) {
			return s, false, ErrWorkflowRecordChanged
		}
		return s, true, nil
	}
	if !unchanged {
		return s, false, ErrWorkflowRecordChanged
	}
	if base == next {
		return s, true, nil
	}
	if base.ArtifactSHA256 == next.ArtifactSHA256 && base.BindingsSHA256 == next.BindingsSHA256 {
		// No Hive pair change could select another incarnation or proof.
		return s, false, ErrWorkflowRecordChanged
	}
	gate, e := f.orgs[row.OID].workflowGate(ctx, f.rollout.Workflow, next.ReleaseSHA256)
	if e != nil {
		return s, false, e
	}
	if workflowPin(gate) != next {
		return s, false, ErrWorkflowRecordChanged
	}
	return s, false, nil
}

func (c WorkflowOrgChange) promotionReceipt(row WorkflowOrgPlan) bool {
	if c.DryRun || c.Phase != "promote" || c.Step != "verified" || c.Unknown || c.PolicyAttempted || !c.Reconciled ||
		c.BaseSHA256 == "" || c.ExpectedPolicySHA256 == "" || c.BasePolicyETag != row.PolicyETag || c.WorkflowETag != row.WorkflowETag || c.PolicyETag == "" {
		return false
	}
	if c.Predecessor != row.Previous || c.Destination != row.Desired || c.ReleaseSHA256 != row.Desired.ReleaseSHA256 ||
		c.ProofSHA256 != row.Desired.ProofSHA256 || c.Revision != row.Desired.Revision {
		return false
	}
	if c.PolicyWritten {
		return c.PolicyAcknowledged && !c.Unattributed && c.PolicyReceipt != nil && c.PolicyReceipt.WriteVersion == c.PolicyVersion && c.PolicyReceipt.ETag == c.PolicyETag && string(c.PolicyReceipt.RecordID.Hive.Partition) == c.OID && c.PolicyReceipt.RecordID.Hive.Name == WorkflowPolicyHive
	}
	return c.Unattributed || row.Previous == row.Desired
}

func (c WorkflowOrgChange) confirmed(row WorkflowOrgPlan) bool {
	return c.Error == "" && c.promotionReceipt(row) && (c.Outcome == WorkflowOutcomeWritten && c.PolicyWritten || c.Outcome == WorkflowOutcomeUnchanged && !c.PolicyWritten)
}

func transitionPolicy(s workflowState, next WorkflowReleasePin) wf.Policy {
	p := s.policy
	p.ApprovedArtifactSHA256 = next.ArtifactSHA256
	p.BindingsSHA256 = next.BindingsSHA256
	return p
}

func (f *WorkflowFleet) apply(ctx context.Context, ids []string, rows map[string]WorkflowOrgPlan, opts WorkflowFleetOptions, res *WorkflowStageResult, rollback bool) error {
	j := newWorkflowJournal(ctx, ids, res, opts, "promote")
	j.rows = rows
	defer j.stop()
	// Read-only barrier, including the promotion receipt before rollback.
	e := f.wave(j, res, func(c *WorkflowOrgChange) error {
		row := rows[c.OID]
		s, done, e := f.inspect(j.ctx, row, *c, true)
		if e != nil {
			return e
		}
		if !done && c.PolicyAttempted && !c.PolicyAcknowledged && opts.Mode == WorkflowFleetExecute {
			// The original version is still selected. The next wave must
			// prepare anew and check the old version again before dispatch.
			c.PolicyAttempted = false
			c.Unknown = false
			c.Step = "baseline_verified"
		}
		if rollback && c.Phase == "promote" {
			if !done || !c.PolicyWritten || !c.PolicyAcknowledged || c.Unattributed || c.PolicyETag != s.pol.SysMtd.Etag {
				return ErrWorkflowRecordChanged
			}
			*c = WorkflowOrgChange{OID: c.OID, Phase: "rollback", OperationID: opts.OperationID, PlanSHA256: opts.PlanSHA256, PromotionETag: c.PolicyETag, Outcome: WorkflowOutcomeNotAttempted}
			done = false
		}
		if c.BaseSHA256 == "" {
			next := row.Desired
			if rollback {
				next = row.Previous
			}
			c.begin(s, next.ArtifactSHA256)
			c.bind(next)
			c.ExpectedPolicySHA256 = workflowRecordHash(transitionPolicy(s, next), s.pol.UsrMtd)
			if rollback {
				if _, _, e = f.inspect(j.ctx, row, *c, true); e != nil {
					return e
				}
			}
		}
		if opts.Mode == WorkflowFleetDryRun {
			if c.Unknown || c.PolicyAttempted || c.SourceAttempted {
				return ErrWorkflowIncomplete
			}
			c.preview(done)
		}
		return nil
	})
	if e != nil || opts.Mode == WorkflowFleetDryRun {
		return e
	}
	// Restaging is an independent, journaled source operation. No policy CAS
	// is dispatched until every required fresh preparation and gate succeeds.
	e = f.wave(j, res, func(c *WorkflowOrgChange) error {
		row := rows[c.OID]
		s, done, e := f.inspect(j.ctx, row, *c, true)
		if e != nil {
			return e
		}
		if done && row.Previous != row.Desired {
			return nil
		}
		if rollback {
			if e = f.stageSource(j, c, s, row.Previous.ArtifactSHA256); e != nil {
				return e
			}
			s, _, e = f.inspect(j.ctx, row, *c, true)
			if e != nil {
				return e
			}
		}
		r, e := f.prepare(j, c, s, c.Destination.ArtifactSHA256)
		if e != nil {
			return e
		}
		if workflowPin(r) != c.Destination || !workflowEqual(transitionPolicy(s, c.Destination), r.Policy) {
			return ErrWorkflowRecordChanged
		}
		_, _, e = f.inspect(j.ctx, row, *c, true)
		return e
	})
	if e != nil {
		return e
	}
	e = f.wave(j, res, func(c *WorkflowOrgChange) error {
		row := rows[c.OID]
		org := f.orgs[c.OID]
		name := f.rollout.Workflow
		s, done, e := f.inspect(j.ctx, row, *c, true)
		if e != nil {
			return e
		}
		p := transitionPolicy(s, c.Destination)
		if !done {
			c.PolicyAttempted = true
			c.Unknown = true
			if e = j.save(c, "policy_intent"); e != nil {
				return e
			}
			// Check again after durable storage, which can block behind other
			// checkpoints. Nothing has been sent for this intent yet.
			baseline := *c
			baseline.PolicyAttempted = false
			if _, moved, err := f.inspect(j.ctx, row, baseline, true); err != nil || moved {
				c.PolicyAttempted = false
				c.Unknown = false
				c.Step = "policy_refused"
				if err != nil {
					return err
				}
				return ErrWorkflowRecordChanged
			}
			sendCtx, cancel, err := j.dispatchContext()
			if err != nil {
				c.PolicyAttempted, c.Unknown, c.Step = false, false, "policy_refused"
				return err
			}
			ack, err := org.workflowVersionedCAS(sendCtx, WorkflowPolicyHive, name, p, c.BasePolicyETag, c.PolicyVersion, s.pol.UsrMtd)
			cancel()
			if err != nil {
				e = err
				if !IsWorkflowOutcomeUnknown(e) {
					c.PolicyAttempted = false
					c.Unknown = false
					c.Step = "policy_refused"
				}
				return e
			}
			c.PolicyReceipt = ack
			c.PolicyAcknowledged = true
			if e = j.save(c, "policy_acknowledged"); e != nil {
				return e
			}
			s, done, e = f.inspect(j.ctx, row, *c, true)
			if e != nil {
				return e
			}
			if !done {
				return ErrWorkflowRecordChanged
			}
		}
		if c.PolicyAttempted {
			c.PolicyETag = s.pol.SysMtd.Etag
			c.PolicyVersion = workflowVersion(s.pol)
			c.PolicyWritten = c.PolicyAcknowledged
			c.Unattributed = !c.PolicyAcknowledged
			c.PolicyAttempted = false
			c.Unknown = false
			if e = j.save(c, "policy_verified"); e != nil {
				return e
			}
		}
		if !c.Reconciled {
			c.ReconcileKey = workflowKey(c.ReconcileKey)
			c.Unknown = true
			if e = j.save(c, "reconcile_intent"); e != nil {
				return e
			}
			if e = org.workflowReconcile(j.ctx, name, c.Destination, c.PolicyETag, p, s.pol.UsrMtd, c.ReconcileKey); e != nil {
				return e
			}
			c.Reconciled = true
		}
		c.Unknown = false
		c.Step = "verified"
		c.Outcome = WorkflowOutcomeUnchanged
		if c.PolicyWritten {
			c.Outcome = WorkflowOutcomeWritten
		}
		if rollback {
			c.Outcome = WorkflowOutcomeRollback
		}
		return nil
	})
	if e == ErrWorkflowStageBlocked {
		return ErrWorkflowIncomplete
	}
	return e
}

// Promote verifies the approved plan, previous stages and whole requested
// stage before activating any target. Reinvoke with Prior to resume.
func (f *WorkflowFleet) Promote(ctx context.Context, stage string, opts WorkflowFleetOptions) (*WorkflowStageResult, error) {
	index, ok := f.stage[stage]
	if !ok || !validWorkflowOptions(opts) {
		return nil, ErrWorkflowRequest
	}
	opts.Prior = maps.Clone(opts.Prior)
	rows, e := f.verify(opts)
	if e != nil {
		return nil, e
	}
	for _, id := range f.stages[index] {
		if opts.Prior[id].Phase == "rollback" {
			return nil, ErrWorkflowPlanChanged
		}
	}
	r := &WorkflowStageResult{Stage: stage}
	if opts.ReconcileOnly {
		return r, f.reconcilePromotions(ctx, f.stages[index], rows, opts, r)
	}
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
	if len(ids) == 0 || len(ids) > len(f.targets) || !validWorkflowOptions(opts) {
		return nil, ErrWorkflowRequest
	}
	opts.Prior = maps.Clone(opts.Prior)
	rows, e := f.verify(opts)
	if e != nil {
		return nil, e
	}
	seen := map[string]bool{}
	for _, id := range ids {
		c := opts.Prior[id]
		if seen[id] || rows[id].OID == "" || !(c.promotionReceipt(rows[id]) && c.PolicyWritten || c.Phase == "rollback" && c.PromotionETag != "" && c.PromotionETag == c.BasePolicyETag) {
			return nil, ErrWorkflowPlanChanged
		}
		seen[id] = true
	}
	r := &WorkflowRollbackResult{Stage: "rollback"}
	return r, f.apply(ctx, ids, rows, opts, r, true)
}

type WorkflowOrgHealth struct {
	CoveredThroughMS int64          `json:"covered_through_ms"`
	OID              string         `json:"oid"`
	ReleaseSHA256    string         `json:"release_sha256"`
	PromotedAt       time.Time      `json:"promoted_at"`
	ObservedAt       time.Time      `json:"observed_at"`
	Total            int            `json:"total"`
	Bad              int            `json:"bad"`
	Unknown          int            `json:"unknown"`
	OldestPendingMS  int64          `json:"oldest_pending_ms"`
	States           map[string]int `json:"states"`
	Pages            int            `json:"pages"`
	Passed           bool           `json:"passed"`
	Error            string         `json:"error,omitempty"`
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
		if !opts.Prior[id].confirmed(row) {
			h.Error = "not_promoted"
			return
		}
		s, done, e := f.inspect(ctx, row, opts.Prior[id], false)
		h.ObservedAt = now()
		if e != nil {
			h.Error = workflowReason(e)
			return
		}
		if !done {
			h.Error = "not_promoted"
			return
		}
		if st.Health == nil {
			h.Passed = true
			return
		}
		h.PromotedAt = time.UnixMilli(s.pol.SysMtd.LastMod)
		if s.pol.SysMtd.LastMod <= 0 {
			h.Error = "soak_incomplete"
			return
		}
		budget := st.Health.MaxPages
		if budget == 0 {
			budget = 100
		}
		h.States = map[string]int{}
		seen := map[string]bool{}
		var oldestPending int64
		var snapshot time.Time
		var deadlines []int64
		req := wf.ObserveRunsRequest{Workflow: f.rollout.Workflow, ReleaseSHA256: h.ReleaseSHA256, WindowMS: uint64(st.Health.duration().Milliseconds()), Limit: 100}
		e = f.orgs[id].WorkflowObserveRunsPages(ctx, req, budget, func(page *wf.RunHealthPage) error {
			snapshot, _ = time.Parse(time.RFC3339Nano, page.SnapshotAt)
			h.CoveredThroughMS = int64(page.CoveredThroughMS)
			h.Pages++
			for _, run := range page.Items {
				if seen[run.RunID] || run.ArtifactSHA256 != row.Desired.ArtifactSHA256 || run.BindingsSHA256 != row.Desired.BindingsSHA256 || run.CreatedMS == 0 {
					return ErrWorkflowIncomplete
				}
				seen[run.RunID] = true
				h.Total++
				h.States[run.State]++
				switch run.State {
				case "completed":
				case "failed", "partial", "blocked", "timed_out", "cancelled":
					h.Bad++
				case "needs_resolution":
					h.Unknown++
				case "accepted", "active", "waiting", "cancelling", "restoring":
					if oldestPending == 0 || oldestPending > int64(run.CreatedMS) {
						oldestPending = int64(run.CreatedMS)
					}
					deadlines = append(deadlines, int64(run.DeadlineMS))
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
		// Coverage is certified only by the final page. Mutable states and
		// pending deadlines are evaluated at the one server snapshot.
		end := now()
		if end.Before(h.ObservedAt) || h.CoveredThroughMS != snapshot.UnixMilli() || snapshot.IsZero() || snapshot.After(end.Add(30*time.Second)) {
			h.Error = "incomplete"
			return
		}
		h.ObservedAt = snapshot
		if h.PromotedAt.After(snapshot.Add(-st.Health.duration())) {
			h.Error = "soak_incomplete"
			return
		}
		if oldestPending > 0 {
			h.OldestPendingMS = max(0, snapshot.UnixMilli()-oldestPending)
		}
		for _, deadline := range deadlines {
			if deadline <= snapshot.UnixMilli() {
				h.Bad++
			}
		}
		if _, done, e := f.inspect(ctx, row, opts.Prior[id], false); e != nil || !done {
			h.Error = "selection_changed"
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
	if ctx.Err() != nil {
		result.Passed = false
	}
	return result, ctx.Err()
}
