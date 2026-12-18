package limacharlie

import (
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

func (c WorkflowOrgChange) matchesTransfer(v *wf.Transfer) bool {
	return v.SourceOID == c.SourceOID && v.TargetOID == c.OID && v.ArtifactSHA256 == c.TransferArtifact && (c.TransferID == "" || v.TransferID == c.TransferID && v.ExpiresAtMS == c.TransferExpiryMS)
}

// An offer exists at the source only. A destination read can establish that
// an import was accepted, but never that an offered transfer was installed.
func (f *WorkflowFleet) install(j *workflowJournal, c *WorkflowOrgChange, s workflowState, source *Organization) (bool, error) {
	org := f.orgs[c.OID]
	ctx := j.ctx
	artifact := f.rollout.ArtifactSHA256
	get := func() error {
		_, e := org.WorkflowGetPackage(ctx, wf.GetPackageRequest{ArtifactSHA256: artifact})
		return e
	}
	// Expiry limits the authority to import. It cannot tell us whether a
	// request already accepted by the destination has finished.
	expired := c.TransferID != "" && c.TransferExpiryMS <= uint64(time.Now().UnixMilli())
	restart := c.TransferState == "offered" && expired
	permissionErr := workflowPermissions(s.who, c.OID, "workflow.package.distribute", "workflow.set")
	if c.TransferState == "accepted" || c.TransferState == "importing" {
		if permissionErr != nil {
			return false, permissionErr
		}
		v, e := org.WorkflowGetTransfer(ctx, wf.GetTransferRequest{TransferID: c.TransferID})
		if e != nil {
			code := WorkflowErrorCode(e)
			switch {
			case expired && (code == "denied" || code == "not_found"):
				// The service can retire the transfer at expiry. A successful
				// package read still proves installation. Otherwise keep the
				// original receipt and never infer failure from a lost read.
				err := get()
				if err == nil {
					c.Unknown = false
					c.TransferState = "completed"
					return true, j.save(c, "installed")
				}
				if c.TransferState != "importing" || code != "not_found" || WorkflowErrorCode(err) != "not_found" || source == nil {
					return false, err
				}
				// Both authoritative reads found nothing and the old import
				// authority has expired. Revalidate the source and create a
				// fresh offer; accepted or denied receipts never take this path.
				restart = true
			case c.TransferState != "importing" || code != "not_found":
				return false, e
			}
			// A still-valid, unacknowledged import can reuse its exact key.
		} else {
			if !c.matchesTransfer(v) {
				return false, ErrWorkflowPlanChanged
			}
			c.Unknown = false
			switch v.State {
			case "completed":
				c.TransferState = "completed"
				if e = j.save(c, "installed"); e != nil {
					return false, e
				}
				return true, get()
			case "queued", "building":
				c.TransferState = "accepted"
				return false, nil
			case "failed":
				if source == nil {
					return false, &WorkflowError{Code: "transfer_failed"}
				}
				restart = true
			default:
				return false, &WorkflowError{Code: "transfer_failed"}
			}
		}
	}
	if c.TransferState == "" || c.TransferState == "completed" || restart {
		e := get()
		if e == nil {
			return true, nil
		}
		if WorkflowErrorCode(e) != "not_found" || c.TransferState == "completed" {
			return false, e
		}
		if source == nil || source.GetOID() == c.OID {
			return false, e
		}
		c.SourceOID = source.GetOID()
		c.TransferKey = workflowKey("")
		c.TransferID = ""
		c.TransferExpiryMS = 0
		c.TransferState = "exporting"
	}
	if permissionErr != nil {
		return false, permissionErr
	}
	if c.TransferState == "exporting" {
		if source == nil || source.GetOID() != c.SourceOID {
			return false, ErrWorkflowPlanChanged
		}
		who, e := source.workflowWho(ctx)
		if e != nil {
			return false, e
		}
		if e = workflowPermissions(who, c.SourceOID, "workflow.package.distribute", "workflow.get"); e != nil {
			return false, e
		}
		if _, e = source.WorkflowGetPackage(ctx, wf.GetPackageRequest{ArtifactSHA256: artifact}); e != nil {
			return false, e
		}
		if j.opts.Mode == WorkflowFleetDryRun {
			return false, nil
		}
		c.Unknown = true
		if e = j.save(c, "export_intent"); e != nil {
			return false, e
		}
		if _, e = f.stageRead(ctx, c, j.rows[c.OID]); e != nil {
			c.Unknown = false
			return false, e
		}
		v, e := source.WorkflowExportPackage(ctx, wf.ExportPackageRequest{TargetOID: c.OID, ArtifactSHA256: artifact, IdempotencyKey: c.TransferKey})
		if e != nil {
			c.Unknown = IsWorkflowOutcomeUnknown(e)
			return false, e
		}
		if v.State != "offered" || !c.matchesTransfer(v) {
			return false, ErrWorkflowIncomplete
		}
		c.TransferID = v.TransferID
		c.TransferExpiryMS = v.ExpiresAtMS
		c.TransferState = "offered"
		c.Unknown = false
		if e = j.save(c, "offered"); e != nil {
			return false, e
		}
	}
	if j.opts.Mode == WorkflowFleetDryRun {
		return false, nil
	}
	if c.TransferState != "offered" && c.TransferState != "importing" || c.TransferExpiryMS <= uint64(time.Now().UnixMilli()) {
		return false, ErrWorkflowIncomplete
	}
	c.TransferState = "importing"
	c.Unknown = true
	if e := j.save(c, "import_intent"); e != nil {
		return false, e
	}
	if _, e := f.stageRead(ctx, c, j.rows[c.OID]); e != nil {
		c.Unknown = false
		return false, e
	}
	v, e := org.WorkflowImportPackage(ctx, wf.ImportPackageRequest{SourceOID: c.SourceOID, ArtifactSHA256: artifact, TransferID: c.TransferID, IdempotencyKey: wf.Hash([]byte("import/" + c.TransferKey))})
	if e != nil {
		if !IsWorkflowOutcomeUnknown(e) {
			c.TransferState = "offered"
			c.Unknown = false
		}
		return false, e
	}
	if !c.matchesTransfer(v) || v.State != "queued" && v.State != "completed" {
		return false, ErrWorkflowIncomplete
	}
	c.Unknown = false
	c.TransferState = "accepted"
	return false, j.save(c, "import_accepted")
}
