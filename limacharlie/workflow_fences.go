package limacharlie

import (
	"context"
	"maps"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

func (j *workflowJournal) dispatchContext() (context.Context, context.CancelFunc, error) {
	if j.opts.DispatchDeadline.IsZero() {
		return j.ctx, func() {}, nil
	}
	now := time.Now
	if j.opts.Now != nil {
		now = j.opts.Now
	}
	remaining := j.opts.DispatchDeadline.Sub(now())
	if remaining <= 0 {
		return nil, nil, &WorkflowError{Code: "health_expired"}
	}
	ctx, cancel := context.WithTimeout(j.ctx, remaining)
	return ctx, cancel, nil
}

// Discovery can report a missing package while retaining a complete source,
// policy and dependency baseline. No other incomplete observation is usable.
func (f *WorkflowFleet) stageBaseline(p *WorkflowRolloutPlan) (map[string]WorkflowOrgPlan, string, error) {
	if p == nil {
		return nil, "", nil
	}
	if p.Workflow != f.rollout.Workflow || p.ArtifactSHA256 != f.rollout.ArtifactSHA256 || p.RolloutSHA256 != f.rolloutDigest ||
		(p.Error != "" && p.Error != "stage_blocked") || (p.Incomplete && p.Error != "stage_blocked") || len(p.Pages) == 0 || len(p.Pages) > len(f.targets) {
		return nil, "", ErrWorkflowPlanChanged
	}
	rows := map[string]WorkflowOrgPlan{}
	stage, index := 0, 0
	for _, page := range p.Pages {
		b, e := wf.Canonical([]any{page.Stage, page.Rows})
		if stage >= len(f.stages) || page.Stage != f.rollout.Stages[stage].Name || len(page.Rows) == 0 || len(page.Rows) > f.rollout.PageSize ||
			e != nil || len(b) >= (1<<20)-256 || wf.Hash(b) != page.SHA256 {
			return nil, "", ErrWorkflowPlanChanged
		}
		for _, row := range page.Rows {
			if index >= len(f.stages[stage]) || row.OID != f.stages[stage][index] || row.Profile != f.targets[row.OID].Profile ||
				(row.Blocker != "" && row.Blocker != "not_found") || row.ExecutionBlocker != "" ||
				!validWorkflowWriteVersion(row.SourceVersion) || !validWorkflowWriteVersion(row.PolicyVersion) || row.SourceSHA256 == "" || row.Previous.ReleaseSHA256 == "" {
				return nil, "", ErrWorkflowPlanChanged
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
		return nil, "", ErrWorkflowPlanChanged
	}
	return rows, p.digest(), nil
}

// Recovery is independent per previously attempted tenant. A failed predecessor
// health gate must not prevent readback of a promotion already sent. This path
// cannot prepare, transfer, or write Hive, even if the original version remains.
func (f *WorkflowFleet) reconcilePromotions(ctx context.Context, ids []string, rows map[string]WorkflowOrgPlan, opts WorkflowFleetOptions, res *WorkflowStageResult) error {
	if opts.Mode != WorkflowFleetExecute {
		return ErrWorkflowRequest
	}
	pending := []string{}
	for _, id := range ids {
		c, ok := opts.Prior[id]
		if ok && c.BaseSHA256 != "" && (c.PolicyAttempted || c.PolicyAcknowledged || c.PolicyWritten || c.Unattributed || c.ReconcileKey != "") {
			pending = append(pending, id)
		}
	}
	j := newWorkflowJournal(ctx, pending, res, opts, "promote")
	defer j.stop()
	return f.wave(j, res, func(c *WorkflowOrgChange) error {
		row := rows[c.OID]
		s, done, err := f.inspect(j.ctx, row, *c, false)
		if err != nil {
			return err
		}
		if !done {
			c.Unknown = true
			return &WorkflowError{Code: "outcome_unknown", Unknown: true}
		}
		if c.PolicyAttempted {
			c.PolicyETag, c.PolicyVersion = s.pol.SysMtd.Etag, workflowVersion(s.pol)
			c.PolicyWritten, c.Unattributed = c.PolicyAcknowledged, !c.PolicyAcknowledged
			c.PolicyAttempted, c.Unknown = false, false
			if err = j.save(c, "policy_verified"); err != nil {
				return err
			}
		}
		if !c.Reconciled {
			c.ReconcileKey = workflowKey(c.ReconcileKey)
			c.Unknown = true
			if err = j.save(c, "reconcile_intent"); err != nil {
				return err
			}
			if err = f.orgs[c.OID].workflowReconcile(j.ctx, f.rollout.Workflow, c.Destination, c.PolicyETag, transitionPolicy(s, c.Destination), s.pol.UsrMtd, c.ReconcileKey); err != nil {
				return err
			}
			c.Reconciled = true
		}
		if _, stillSelected, err := f.inspect(j.ctx, row, *c, false); err != nil || !stillSelected {
			if err != nil {
				return err
			}
			return ErrWorkflowRecordChanged
		}
		c.Unknown, c.Step, c.Outcome = false, "verified", WorkflowOutcomeUnchanged
		if c.PolicyWritten {
			c.Outcome = WorkflowOutcomeWritten
		}
		return nil
	})
}
