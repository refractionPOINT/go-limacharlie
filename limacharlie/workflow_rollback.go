package limacharlie

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

// WorkflowRollbackTarget names the retained release to return to: either its
// ReleaseSHA256, or Back releases before the live one (1 = the previous one).
type WorkflowRollbackTarget struct {
	ReleaseSHA256 string
	Back          int
}

// WorkflowRollbackResult is what a rollback chose and wrote.
type WorkflowRollbackResult struct {
	// Release is the retained release the rollback selected.
	Release wf.ReleaseHistoryEntry
	// Policy is the policy record written, or that the write was tried with.
	Policy wf.Object
	// Write is the receipt, nil when the write did not succeed.
	Write *WorkflowWriteReceipt
}

// WorkflowRollbackPolicy builds the policy record a rollback writes: the
// history entry's executable fields (package, profile, grants, review) with
// the current record's live controls (wf.LiveControls: pause, limits, queue,
// source orgs, retention, owner, monitor, approvers). A live control the current record
// leaves out stays out. The result is checked as a complete policy. A field of
// the current record that this version does not know refuses the rollback: it
// may be a live control, such as who may decide, that would be lost.
func WorkflowRollbackPolicy(entry wf.ReleaseHistoryEntry, current wf.Object, oid string) (wf.Object, error) {
	if entry.Policy == nil || entry.Policy["package_sha256"] != entry.PackageSHA256 || entry.Policy["profile"] != entry.Profile {
		return nil, ErrWorkflowRequest
	}
	if later := workflowLaterPolicyFields(current); len(later) > 0 {
		return nil, workflowRequestError("the current policy has fields that this version does not know, and a rollback could lose them: %s. Update the SDK first", strings.Join(later, ", "))
	}
	out := maps.Clone(entry.Policy)
	for _, k := range wf.LiveControls {
		delete(out, k)
		if v, ok := current[k]; ok {
			out[k] = v
		}
	}
	raw, err := wf.Canonical(out)
	if err != nil {
		return nil, ErrWorkflowRequest
	}
	if _, err := ParseWorkflowPolicy(raw, oid); err != nil {
		return nil, err
	}
	return out, nil
}

// workflowLaterPolicyFields returns the fields of a policy that wf.Policy does
// not have.
func workflowLaterPolicyFields(policy wf.Object) []string {
	known := map[string]bool{}
	for t, i := reflect.TypeFor[wf.Policy](), 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		known[name] = true
	}
	var later []string
	for name := range policy {
		if !known[name] {
			later = append(later, name)
		}
	}
	slices.Sort(later)
	return later
}

// WorkflowRollback returns the live policy of workflow to a retained release
// with one Hive write and no re-upload. It reads the current policy record,
// finds the target in the policy's release history (list_release_history),
// builds the record with WorkflowRollbackPolicy and writes it guarded by the
// record's etag and write version, keeping its metadata. Writing an enabled
// policy is the activation: read WorkflowGetActivationStatus to observe it.
//
// A release outside the history (older than the policy's keep_releases) is
// not retained: the engine then refuses the write with PACKAGE_MISMATCH and
// the package must be published again. Requires workflow_policy.get and
// workflow_policy.set, plus whatever the release's grants need.
//
// When the write fails, the result still names the chosen release. To try
// again, for example after IsWorkflowOutcomeUnknown, pass its ReleaseSHA256 as
// the target, never the same Back: if the first write did land, Back would
// count from the release it made live and select a different one.
func (org *Organization) WorkflowRollback(ctx context.Context, workflow string, to WorkflowRollbackTarget) (*WorkflowRollbackResult, error) {
	if !ValidWorkflowName(workflow) || (to.ReleaseSHA256 == "") == (to.Back == 0) || to.Back < 0 || to.Back > 100 ||
		to.ReleaseSHA256 != "" && !workflowSHA256Re.MatchString(to.ReleaseSHA256) {
		return nil, ErrWorkflowRequest
	}
	record, err := org.workflowRead(ctx, WorkflowPolicyHive, workflow)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(record.Data)
	if err != nil {
		return nil, ErrWorkflowIncomplete
	}
	current, err := wf.Parse(raw)
	currentPolicy, ok := current.(wf.Object)
	if err != nil || !ok {
		return nil, ErrWorkflowIncomplete
	}
	entry, err := org.workflowHistoryEntry(ctx, workflow, to)
	if err != nil {
		return nil, err
	}
	policy, err := WorkflowRollbackPolicy(*entry, currentPolicy, org.GetOID())
	if err != nil {
		return nil, err
	}
	receipt, err := org.workflowVersionedCAS(ctx, WorkflowPolicyHive, workflow, policy, record.SysMtd.Etag, record.SysMtd.WriteVersion, record.UsrMtd)
	return &WorkflowRollbackResult{Release: *entry, Policy: policy, Write: receipt}, err
}

// workflowHistoryEntry finds the target in the newest-first release history.
// Back counts from the live entry. Without one (the policy is disabled, or its
// selection is not live yet) there is nothing to count from, so only a
// ReleaseSHA256 can be found.
func (org *Organization) workflowHistoryEntry(ctx context.Context, workflow string, to WorkflowRollbackTarget) (*wf.ReleaseHistoryEntry, error) {
	var found *wf.ReleaseHistoryEntry
	index, live := 0, -1
	err := org.WorkflowListReleaseHistoryPages(ctx, wf.ListReleaseHistoryRequest{Workflow: workflow, Limit: 100}, 10, func(page *wf.ReleaseHistoryPage) error {
		for i := range page.Items {
			item := page.Items[i]
			if item.Live && live < 0 {
				live = index
			}
			if found == nil && (to.ReleaseSHA256 != "" && item.ReleaseSHA256 == to.ReleaseSHA256 || to.Back > 0 && live >= 0 && index == live+to.Back) {
				found = &item
			}
			index++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, &WorkflowError{Code: "not_found", Reason: "RELEASE_NOT_RETAINED"}
	}
	if found.Live {
		return nil, &WorkflowError{Code: "conflict", Reason: "RELEASE_IS_LIVE"}
	}
	return found, nil
}
