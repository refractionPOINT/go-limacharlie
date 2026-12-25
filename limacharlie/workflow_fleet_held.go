package limacharlie

import (
	"cmp"
	"context"
	"encoding/json"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

// The decisions about actions that wait since a restore, for
// WorkflowDecideHeldAction and WorkflowFleetDecideHeld.
const (
	// WorkflowHeldSend lets the action go out, maybe for the second time.
	WorkflowHeldSend = "send"
	// WorkflowHeldDrop ends the step without sending the action. Whether it was
	// done before the restore stays unknown. A drop of many is final for every
	// action that it covers: no later send brings one back.
	WorkflowHeldDrop = "drop"
)

// WorkflowFleetHeldActionsRequest selects the actions that wait since the
// service was restored from a backup. Every field is optional. Without OIDs or
// GroupID it is about every org the caller can see.
type WorkflowFleetHeldActionsRequest struct {
	// Workflow keeps only the runs of this workflow and those that they started.
	Workflow string   `json:"workflow,omitempty"`
	GroupID  string   `json:"group_id,omitempty"`
	OIDs     []string `json:"oids,omitempty"`
	// Cursor is the previous page's Cursor. Send the other fields unchanged.
	Cursor string `json:"cursor,omitempty"`
	// Limit is the number of rows per page, up to WorkflowFleetMaxRows.
	Limit int `json:"limit,omitempty"`
}

// WorkflowFleetHeldAction is an action that waits. Workflow is that of
// TopRunID, the run to open. JobRevision is the ExpectedRevision of
// WorkflowDecideHeldAction. HostIsolated says that the action would reconnect
// a host, which stays isolated until somebody decides.
type WorkflowFleetHeldAction struct {
	Name string `json:"name,omitempty"`
	wf.HeldAction
}

// WorkflowFleetHeldOrg has the numbers of an org where something waits.
// Restored has the time that the backup of its region does not have.
type WorkflowFleetHeldOrg struct {
	Name     string       `json:"name,omitempty"`
	Restored *wf.Restored `json:"restored,omitempty"`
	wf.HeldActionCounts
}

// WorkflowFleetHeldTotals are the sums over the orgs that answered. With
// AtLeast there may be more than were counted, also when a number is 0.
// AsksApproval is how many ask for their approval again because it has expired.
// Others can ask as well, so it is always a lower bound.
type WorkflowFleetHeldTotals struct {
	Actions       uint64 `json:"actions"`
	HostsIsolated uint64 `json:"hosts_isolated"`
	AsksApproval  uint64 `json:"asks_approval"`
	AtLeast       bool   `json:"at_least"`
}

// WorkflowFleetHeldActionsPage lists the actions that would reconnect a host in
// all orgs first, then every other one. It shows what waits now: what was
// decided since the first page is not on the next one. A page may hold no items
// and still carry a Cursor. Hosts can be isolated in the NotAllowedCount orgs
// too, and in the orgs of Unknown with another Reason than NOT_OPEN: only
// without both is the list about all of the orgs.
type WorkflowFleetHeldActionsPage struct {
	// WorkflowFleetReach is about workflow.run.get.
	WorkflowFleetReach
	// Totals and Orgs come with the first page only.
	Totals  *WorkflowFleetHeldTotals  `json:"totals,omitempty"`
	Orgs    []WorkflowFleetHeldOrg    `json:"orgs,omitempty"`
	Items   []WorkflowFleetHeldAction `json:"items"`
	Unknown []WorkflowFleetUnknownOrg `json:"unknown"`
	Cursor  string                    `json:"cursor,omitempty"`
}

// WorkflowFleetDecideHeldRequest sends or drops what waits in many orgs.
type WorkflowFleetDecideHeldRequest struct {
	// DecisionID is a UUID that the caller chooses for a new decision. Sending
	// the same request with it again does nothing twice.
	DecisionID string
	// Decision is WorkflowHeldSend or WorkflowHeldDrop.
	Decision string
	// Exactly one of the two: the runs of Workflow and those that they started,
	// or the runs of every workflow. The decision also counts for what the same
	// runs would send later.
	Workflow   string
	Everything bool
	// Reason is one line of 1 to 1000 bytes. It is in the audit log of each org.
	Reason string
	// GroupID or OIDs is needed.
	GroupID string
	OIDs    []string
	// DryRun changes nothing. Each result is what it would be.
	DryRun bool
	// Cursor is the previous answer's Cursor. Nothing was done yet in the orgs
	// that follow it. Send the other fields unchanged.
	Cursor string
	// Limit is the number of orgs per call, up to WorkflowFleetMaxLimit.
	Limit int
}

// WorkflowFleetHeldResult is what a decision did in one org.
//
// Result is decided, already_decided (by an earlier request with this
// DecisionID), not_restored (nothing waits, because there was no restore),
// not_allowed or unknown. Actions is how many waited, HostsIsolated how many of
// those would reconnect a host, and AsksApproval at least how many ask for
// their approval again. AlreadyDropped is how many more a WorkflowHeldSend leaves
// out, because an earlier WorkflowHeldDrop covers them. It comes with decided only,
// and nil says that nobody counted them, not that there are none. With AtLeast
// each number can be higher.
type WorkflowFleetHeldResult struct {
	Name string `json:"name,omitempty"`
	wf.HeldDecisionResult
	// AuditMissing says that the audit log of the org may not have the entry about
	// this decision. The same request writes what is missing, and decides nothing
	// twice. It says nothing about the decision itself: Result does.
	AuditMissing bool `json:"audit_missing,omitempty"`
}

// MaybeDone reports whether nobody knows what became of the request in the
// org, also when the Result or Reason is one that this SDK does not know. Send the
// same request again: nothing is done twice. An unknown result with one of these
// reasons was not done. CAPACITY_BUSY and REGION_PAUSED: the same request works
// later. With the others it does not help: NOT_SUPPORTED (the region cannot do
// this yet), KEY_REUSED (the DecisionID belongs to a decision about something
// else, or to one from before another restore: choose a new one. Or nobody can
// read what it was for, and that decision may be in force: look at what is still
// held first), LIMIT_REACHED (too many decisions are in force there: decide with
// WorkflowDecideHeldAction. Or nobody can read them: then only a drop works, of
// Everything or of one action),
// ORG_NOT_IN_REGION or NOT_OPEN (Workflows is not open in the region, so nothing
// waits).
func (r WorkflowFleetHeldResult) MaybeDone() bool {
	return workflowFleetMaybe(r.Result, r.Reason, "decided", "already_decided", "not_restored", "not_allowed")
}

// WorkflowFleetHeldDecisionPage has one result for each org, by org ID.
type WorkflowFleetHeldDecisionPage struct {
	DecisionID string                    `json:"decision_id"`
	Results    []WorkflowFleetHeldResult `json:"results"`
	Cursor     string                    `json:"cursor,omitempty"`
}

// WorkflowFleetHeldActions sends POST /workflows-fleet/held-actions once: the
// actions that wait since the service was restored from a backup, in many orgs.
// Most writes of a run from before a restore wait, because they may have been
// done already in the time that the backup does not have. Each waits for
// WorkflowFleetDecideHeld or WorkflowDecideHeldAction, at most until
// RestoreHold.EndsMS.
//
// An empty list does not say that nothing happened in that time, or that nothing
// goes out again. A run whose time was over at the restore ended without anything
// here, and its last action may have gone out. These go out without a decision:
// cases.create@1 and cases.note@2, which Cases takes once, a write whose approval
// was given after the restore, what a run undoes of its own changes, and an
// http.send@1 that was being checked, on a connection with idempotency_header.
//
// Requires workflow.run.get in each org, and workflow.approve to see the
// targets. A client with ClientOptions.UID that limits its Permissions needs
// both there.
func (org *Organization) WorkflowFleetHeldActions(ctx context.Context, in WorkflowFleetHeldActionsRequest) (*WorkflowFleetHeldActionsPage, error) {
	if err := workflowFleetSelection(in.GroupID, in.OIDs, in.Cursor, in.Limit, WorkflowFleetMaxRows, false); err != nil {
		return nil, err
	}
	if in.Workflow != "" && !ValidWorkflowName(in.Workflow) {
		return nil, workflowRequestError("Workflow is not a workflow name")
	}
	return workflowFleetPost(ctx, org, "workflows_fleet_held_actions", "held-actions", in, false, func(p *WorkflowFleetHeldActionsPage, answer wf.Object) bool {
		oids, ok := workflowFleetUnknown(p.Unknown)
		first := in.Cursor == ""
		if !ok || !workflowFleetRows(answer["items"], "HeldAction") || len(p.Items) > cmp.Or(in.Limit, WorkflowFleetMaxRows) ||
			!workflowFleetNext(p.Cursor, in.Cursor) || !workflowFleetReachOnce(answer, first) ||
			first && !workflowFleetHas(answer["totals"], "actions", "hosts_isolated", "asks_approval", "at_least") ||
			(first || answer["orgs"] != nil) && !workflowHeldOrgs(answer["orgs"]) || first && !p.addsUp() {
			return false
		}
		for i, row := range p.Items {
			if in.Workflow != "" && row.Workflow != in.Workflow {
				return false
			}
			// The hosts of all orgs come first.
			if i > 0 {
				before := p.Items[i-1]
				if before.HostIsolated == row.HostIsolated && before.OID > row.OID || !before.HostIsolated && row.HostIsolated {
					return false
				}
			}
			oids = append(oids, row.OID)
		}
		for _, row := range p.Orgs {
			oids = append(oids, row.OID)
		}
		return p.accept(answer, in.GroupID, in.OIDs, oids)
	})
}

// addsUp reports whether the totals are the sums over the orgs, each of them once.
func (p *WorkflowFleetHeldActionsPage) addsUp() bool {
	var sum WorkflowFleetHeldTotals
	seen := map[string]bool{}
	for _, row := range p.Orgs {
		sum.Actions += row.Actions
		sum.HostsIsolated += row.HostsIsolated
		sum.AsksApproval += row.AsksApproval
		sum.AtLeast = sum.AtLeast || row.AtLeast
		seen[row.OID] = true
	}
	return p.Totals != nil && *p.Totals == sum && len(seen) == len(p.Orgs)
}

// workflowHeldOrgs holds the rows to the contract, whose counts do not have the
// times of the restore: the API adds them.
func workflowHeldOrgs(rows any) bool {
	list, ok := rows.([]any)
	counts := make([]any, len(list))
	for i, x := range list {
		row, isObject := x.(wf.Object)
		if !isObject || row["restored"] != nil && !workflowFleetModel(row["restored"], "Restored") {
			return false
		}
		count := make(wf.Object, len(row))
		for k, v := range row {
			if k != "restored" {
				count[k] = v
			}
		}
		counts[i] = count
	}
	return ok && workflowFleetRows(counts, "HeldActionCounts")
}

// WorkflowFleetHeldActionsPages follows the cursor of WorkflowFleetHeldActions
// until the last page, as WorkflowFleetAttentionPages does. When a page is about
// an org that the first one did not count, or named as refused, the call returns
// ErrWorkflowIncomplete after the last page. Start again.
func (org *Organization) WorkflowFleetHeldActionsPages(ctx context.Context, in WorkflowFleetHeldActionsRequest, maxPages int, visit func(*WorkflowFleetHeldActionsPage) error) error {
	if visit == nil {
		return ErrWorkflowRequest
	}
	var asked *uint64 // nil in a walk that goes on from a cursor
	refused, answered := map[string]bool{}, map[string]bool{}
	err := workflowFleetPages(ctx, maxPages, in.Cursor, func(cursor string) (*WorkflowFleetHeldActionsPage, error) {
		in.Cursor = cursor
		return org.WorkflowFleetHeldActions(ctx, in)
	}, func(p *WorkflowFleetHeldActionsPage) (string, []WorkflowFleetUnknownOrg) { return p.Cursor, p.Unknown }, func(p *WorkflowFleetHeldActionsPage) error {
		asked = cmp.Or(asked, p.Asked)
		for _, oid := range p.NotAllowed {
			refused[oid] = true
		}
		for _, row := range p.Items {
			answered[row.OID] = true
		}
		for _, row := range p.Unknown {
			answered[row.OID] = true
		}
		for _, row := range p.Orgs {
			answered[row.OID] = true
		}
		return visit(p)
	})
	if err != nil {
		return err
	}
	if asked != nil && uint64(len(answered)) > *asked {
		return ErrWorkflowIncomplete
	}
	for oid := range answered {
		if refused[oid] {
			return ErrWorkflowIncomplete
		}
	}
	return nil
}

// WorkflowFleetDecideHeld sends POST /workflows-fleet/held-actions/decide once:
// it sends or drops what waits since a restore in many orgs. Requires
// workflow.run.get and workflow.approve in each. Show the list of
// WorkflowFleetHeldActions, or the results of a DryRun, before.
//
// WorkflowHeldSend lets the actions go out, and each of them may happen a second
// time. An action asks for its approval again when that has expired, when the
// caller could not decide it, or when the policy lists approvers.
// When the service refuses an action that was sent so, its outcome stays unclear:
// it may have been done before the restore. WorkflowHeldDrop ends the steps, also
// those that an earlier WorkflowHeldSend let go, or that somebody approved after
// the restore, and whose action did not go out yet. The numbers do not have these,
// and a request that is on its way, or leaves within 2 seconds of the drop, is not
// taken back. A host that a dropped step would have
// reconnected stays isolated until somebody reconnects it.
//
// A WorkflowHeldDrop is final for every action that it covers. A later
// WorkflowHeldSend is only about what is held after it. After a drop of one
// Workflow, a send with Everything leaves that workflow out, also what it would send
// later, until a send names it. WorkflowDecideHeldAction refuses to send a dropped
// action with STATE_CHANGED: start a new run.
//
// The call is not all or nothing: read every result, and follow the Cursor.
// After a WorkflowError with Unknown, and for a result with MaybeDone, send the
// same request again.
func (org *Organization) WorkflowFleetDecideHeld(ctx context.Context, in WorkflowFleetDecideHeldRequest) (*WorkflowFleetHeldDecisionPage, error) {
	if err := workflowFleetSelection(in.GroupID, in.OIDs, in.Cursor, in.Limit, WorkflowFleetMaxLimit, true); err != nil {
		return nil, err
	}
	if in.Decision != WorkflowHeldSend && in.Decision != WorkflowHeldDrop {
		return nil, workflowRequestError("Decision is WorkflowHeldSend or WorkflowHeldDrop")
	}
	body, err := WorkflowFleetTarget{Workflow: in.Workflow, Everything: in.Everything}.fields()
	if err != nil {
		return nil, workflowRequestError("give exactly one of Workflow and Everything")
	}
	if !ValidWorkflowOID(in.DecisionID) {
		return nil, workflowRequestError("DecisionID is a UUID in lowercase")
	}
	if reason, err := json.Marshal(in.Reason); err != nil || wf.Validate("stop_reason", reason) != nil {
		return nil, workflowRequestError("Reason is one line of 1 to 1000 bytes")
	}
	body["decision"], body["decision_id"], body["reason"] = in.Decision, in.DecisionID, in.Reason
	if in.DryRun {
		body["dry_run"] = true
	}
	workflowFleetBody(body, in.GroupID, in.OIDs, in.Cursor, in.Limit)
	return workflowFleetPost(ctx, org, "workflows_fleet_decide_held", "held-actions/decide", body, !in.DryRun, func(p *WorkflowFleetHeldDecisionPage, answer wf.Object) bool {
		if p.DecisionID != in.DecisionID || !workflowFleetRows(answer["results"], "HeldDecisionResult") {
			return false
		}
		oids := make([]string, len(p.Results))
		for i, row := range p.Results {
			oids[i] = row.OID
		}
		return workflowFleetResults(in.GroupID, in.OIDs, oids, in.Cursor, p.Cursor, in.Limit)
	})
}
