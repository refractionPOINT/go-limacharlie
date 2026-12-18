package limacharlie

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

func workflowPin(r *wf.Release) WorkflowReleasePin {
	return WorkflowReleasePin{ArtifactSHA256: r.ArtifactSHA256, BindingsSHA256: r.BindingsSHA256, ReleaseSHA256: r.ReleaseSHA256, ProofSHA256: r.ProofSHA256, GrantCeilingSHA256: r.GrantCeilingSHA256, GatePolicySHA256: r.GatePolicySHA256, Revision: r.Revision}
}

func workflowReady(r *wf.Release) bool {
	return r.State == "ready" && len(r.Blockers) == 0 && !r.Policy.Paused
}

// Historical policy and etag belong to the original preparation. Only use
// this view to check immutable identity and the latest review gate.
func (org *Organization) workflowGate(ctx context.Context, name, digest string) (*wf.Release, error) {
	r, e := org.WorkflowGetRelease(ctx, wf.GetReleaseRequest{ReleaseSHA256: digest})
	if e != nil {
		return nil, e
	}
	if r.Workflow != name || !(r.State == "ready" && len(r.Blockers) == 0 || r.State == "blocked" && len(r.Blockers) == 1 && r.Blockers[0] == "not_active") {
		return nil, &WorkflowError{Code: "release_blocked"}
	}
	return r, nil
}

func (org *Organization) workflowCurrent(ctx context.Context, name string, h *HiveData) (*wf.Release, error) {
	r, e := org.WorkflowGetCurrentRelease(ctx, wf.GetCurrentReleaseRequest{Workflow: name})
	if e != nil {
		return nil, e
	}
	if r.PolicyEtag != h.SysMtd.Etag || !workflowEqual(r.Policy, h.Data) {
		return nil, ErrWorkflowRecordChanged
	}
	return r, nil
}

func workflowPrepared(r *wf.Release) bool {
	return (r.State == "prepared" || r.State == "ready") && len(r.Blockers) == 0
}

func workflowKey(k string) string {
	if k != "" {
		return k
	}
	return uuid.NewString()
}

func workflowRetry(err error, op, key string) error {
	var failure *WorkflowError
	if errors.As(err, &failure) && failure.Unknown {
		copy := *failure
		copy.IdempotencyKey = key
		copy.Operation = op
		return &copy
	}
	return err
}

func (org *Organization) workflowPrepare(ctx context.Context, name, profile, artifact, etag string, data wf.Object, key string) (*wf.Release, error) {
	b, e := wf.Canonical(workflowGrants(data))
	if e != nil {
		return nil, ErrWorkflowRequest
	}
	proposed, e := wf.Decode[wf.ProposedPolicy](b)
	if e != nil {
		return nil, ErrWorkflowRequest
	}
	key = workflowKey(key)
	r, e := org.WorkflowPrepareRelease(ctx, wf.PrepareReleaseRequest{Workflow: name, Profile: profile, ArtifactSHA256: artifact, PolicyEtag: etag, ProposedPolicy: proposed, IdempotencyKey: key})
	if e != nil {
		return nil, workflowRetry(e, "prepare_release", key)
	}
	if !workflowPrepared(r) {
		return nil, ErrWorkflowRecordChanged
	}
	return r, nil
}

func (org *Organization) verifySelection(ctx context.Context, name string, pin WorkflowReleasePin, etag string, p wf.Policy, m UsrMtd) error {
	h, e := org.workflowRead(ctx, WorkflowPolicyHive, name)
	if e != nil {
		return e
	}
	if h.SysMtd.Etag != etag || !workflowEnabled(h) || !workflowEqual(h.Data, p) || !workflowMetadataEqual(h.UsrMtd, m) {
		return ErrWorkflowRecordChanged
	}
	r, e := org.workflowCurrent(ctx, name, h)
	if e != nil {
		return e
	}
	if !workflowReady(r) || workflowPin(r) != pin {
		return ErrWorkflowRecordChanged
	}
	return nil
}

// A replay may return a stored success even after selection moves.
func (org *Organization) workflowReconcile(ctx context.Context, name string, pin WorkflowReleasePin, etag string, p wf.Policy, m UsrMtd, key string) error {
	if e := org.verifySelection(ctx, name, pin, etag, p, m); e != nil {
		return e
	}
	key = workflowKey(key)
	r, e := org.WorkflowReconcileRelease(ctx, wf.ReconcileReleaseRequest{Workflow: name, ReleaseSHA256: pin.ReleaseSHA256, PolicyEtag: etag, IdempotencyKey: key})
	if e != nil {
		return workflowRetry(e, "reconcile_release", key)
	}
	if !workflowReady(r) || workflowPin(r) != pin || !workflowEqual(r.Policy, p) {
		return &WorkflowError{Code: "invalid_response", Unknown: true, Operation: "reconcile_release", IdempotencyKey: key}
	}
	return org.verifySelection(ctx, name, pin, etag, p, m)
}

// WorkflowPinPolicy requires explicit proof and revision pins and a fresh
// prepare against the requested Hive version. Only "0" allows creation.
func (org *Organization) WorkflowPinPolicy(ctx context.Context, name string, p wf.Policy, a WorkflowApproval, metadata *UsrMtd) error {
	var data wf.Object
	raw, e := wf.Canonical(p)
	if e != nil || json.Unmarshal(raw, &data) != nil {
		return ErrWorkflowRequest
	}
	if _, e := ParseWorkflowPolicy(raw, org.GetOID()); e != nil || !ValidWorkflowName(a.Profile) || a.PolicyETag == "" || (a.PolicyETag == "0" && a.ExpectedVersion != "") || (a.PolicyETag != "0" && !validWorkflowWriteVersion(a.ExpectedVersion)) || p.Paused {
		return ErrWorkflowRequest
	}
	candidate, e := org.workflowRead(ctx, WorkflowHive, name)
	if e != nil {
		return e
	}
	if !validWorkflowWriteVersion(candidate.SysMtd.WriteVersion) {
		return &WorkflowError{Code: "write_version_unsupported"}
	}
	profiles, _ := candidate.Data["profiles"].(wf.Object)
	if !workflowEnabled(candidate) || profiles[a.Profile] == nil || candidate.Data["candidate_artifact_sha256"] != p.ApprovedArtifactSHA256 {
		return ErrWorkflowRecordChanged
	}
	meta := UsrMtd{Enabled: true}
	var base *wf.Release
	var stored *HiveData
	if a.PolicyETag != "0" {
		stored, e = org.workflowRead(ctx, WorkflowPolicyHive, name)
		if e != nil {
			return e
		}
		if stored.SysMtd.Etag != a.PolicyETag || stored.SysMtd.WriteVersion != a.ExpectedVersion {
			return ErrWorkflowRecordChanged
		}
		meta = stored.UsrMtd
		base, e = org.workflowCurrent(ctx, name, stored)
		if e != nil {
			return e
		}
		if !workflowReady(base) || !workflowEnabled(stored) {
			return ErrWorkflowRecordChanged
		}
	}
	if metadata != nil {
		meta = *metadata
	}
	if !workflowEnabled(&HiveData{UsrMtd: meta}) {
		return ErrWorkflowRequest
	}
	r, e := org.workflowPrepare(ctx, name, a.Profile, p.ApprovedArtifactSHA256, a.PolicyETag, data, a.PrepareKey)
	if e != nil {
		return e
	}
	if !a.matches(r) || !workflowEqual(p, r.Policy) {
		return ErrWorkflowRecordChanged
	}
	current, e := org.workflowRead(ctx, WorkflowHive, name)
	if e != nil {
		return e
	}
	if workflowVersion(current) != workflowVersion(candidate) || !workflowEnabled(current) {
		return ErrWorkflowRecordChanged
	}
	if base != nil {
		current, e := org.workflowCurrent(ctx, name, stored)
		if e != nil {
			return e
		}
		if !workflowReady(current) || workflowPin(current) != workflowPin(base) {
			return ErrWorkflowRecordChanged
		}
	}
	gate, e := org.workflowGate(ctx, name, a.ReleaseSHA256)
	if e != nil {
		return e
	}
	if workflowPin(gate) != workflowPin(r) {
		return ErrWorkflowRecordChanged
	}
	if stored == nil || !workflowEqual(stored.Data, p) || !workflowMetadataEqual(stored.UsrMtd, meta) {
		etag := a.PolicyETag
		if etag == "0" {
			etag = ""
		}
		ack, err := org.workflowVersionedCAS(ctx, WorkflowPolicyHive, name, p, etag, a.ExpectedVersion, meta)
		if err != nil {
			return err
		}
		stored, e = org.workflowRead(ctx, WorkflowPolicyHive, name)
		if e != nil || stored.SysMtd.Etag != ack.ETag || stored.SysMtd.WriteVersion != ack.WriteVersion || stored.SysMtd.GUID != string(ack.RecordID.GUID) || !workflowEqual(stored.Data, p) || !workflowMetadataEqual(stored.UsrMtd, meta) {
			return &WorkflowError{Code: "outcome_unknown", Unknown: true}
		}
	}
	return org.workflowReconcile(ctx, name, workflowPin(r), stored.SysMtd.Etag, p, meta, a.ReconcileKey)
}
