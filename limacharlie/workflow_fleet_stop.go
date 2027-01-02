package limacharlie

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

// WorkflowFleetMaxRows is the most rows of a page of WorkflowFleetAttention
// and WorkflowFleetStopChanges.
const WorkflowFleetMaxRows = 500

// WorkflowFleetUnknownOrg is an org without an answer for a page. Its rows and
// numbers are missing there, which does not mean that there are none.
type WorkflowFleetUnknownOrg struct {
	OID  string `json:"oid"`
	Name string `json:"name,omitempty"`
	// Reason is SITE_UNAVAILABLE when the same request can get an answer
	// later. With the others it does not help. NOT_SUPPORTED: the region
	// cannot answer this yet, so the org may have rows that nobody read.
	// ORG_NOT_IN_REGION: the region does not have the org. NOT_OPEN: Workflows
	// is not open in the region, so nothing is missing.
	Reason string `json:"reason"`
}

// WorkflowFleetNamedOrg is an org by its ID, and its name when it is known.
type WorkflowFleetNamedOrg struct {
	OID  string `json:"oid"`
	Name string `json:"name,omitempty"`
}

// The orders of WorkflowFleetAttention.
const (
	WorkflowFleetNewest      = "newest"
	WorkflowFleetEndsFirst   = "ends_first"
	WorkflowFleetLongestWait = "longest_wait"
)

// WorkflowFleetAttentionRequest selects the runs that need attention. Every
// field is optional. Without OIDs or GroupID it is about every org the caller
// can see; orgs where the caller lacks workflow.run.get are left out, and the
// first page says how many (WorkflowFleetReach).
type WorkflowFleetAttentionRequest struct {
	// Kinds are any of failed, waiting (for an approval or an answer), unclear (a
	// change whose outcome a person must settle), waiting_for_sandbox (a Python
	// step has waited for a sandbox for more than 5 minutes), start_limit
	// (workflows, not runs: starts by D&R rules, webhooks or schedules wait, or were
	// lost in this clock hour or the one before, and Limits says why) and rule_fault (workflows too: a D&R
	// rule matched and could not start them, so the rule has to change). None is
	// the first three: the others come only when you name them. A run that waits
	// for a sandbox can be waiting or unclear too, and then has a row in both.
	Kinds []string `json:"kinds,omitempty"`
	// Workflow keeps only this workflow.
	Workflow string `json:"workflow,omitempty"`
	// SinceMS is since when to list failed runs; 0 is the last 24 hours. A run
	// is kept for 30 days after its end. What waits or is unclear is listed
	// however old it is.
	SinceMS uint64 `json:"since_ms,omitempty"`
	// Order is empty or WorkflowFleetNewest for the newest first, or
	// WorkflowFleetEndsFirst for the wait that ends first, only with the kind
	// waiting alone. When the wait of a run ends between two pages, the run can
	// come again with the end of its next wait: the later row is the right one.
	// WorkflowFleetLongestWait is for the run that has waited longest first, only
	// with the kind waiting_for_sandbox alone. A run can come again there too.
	Order string `json:"order,omitempty"`
	// ByWorkflow lists one row for each org and workflow, its newest failed run,
	// with the number of them in Runs, only with the kind failed alone.
	ByWorkflow bool `json:"by_workflow,omitempty"`
	// CountKinds are the kinds whose numbers the first page has, whatever Kinds
	// is: nil is failed, waiting and unclear, and an empty list none. Counting takes
	// the regions time, so leave out what you do not show.
	CountKinds []string `json:"count_kinds,omitzero"`
	GroupID    string   `json:"group_id,omitempty"`
	OIDs       []string `json:"oids,omitempty"`
	// Cursor is the previous page's Cursor. Send the other fields unchanged,
	// also a SinceMS of 0: the cursor keeps the time of the first page.
	Cursor string `json:"cursor,omitempty"`
	// Limit is the number of rows per page, up to WorkflowFleetMaxRows.
	Limit int `json:"limit,omitempty"`
}

// WorkflowFleetAttentionItem is a run that needs a person, or with the kinds
// start_limit and rule_fault a workflow. Those have no RunID, ReleaseSHA256 or
// State. start_limit has Limits, and its AtMS is since when the first start that
// waits does, or when the last one was lost. FailedAt is the step where a failed run failed. rule_fault has RuleFaults, and its AtMS
// is when the first of the starts came that did not fit the workflow; LastMS of a
// RuleFault is when the last one did, and Inputs which inputs that one was about. About is what the run is about. Its
// texts can come from outside: escape them before you print them to a terminal.
// WaitsFor says for what a run waits. Deciders are at most 5 who can decide its
// approval that ends first, for a caller with workflow.approve, and DecidersMore
// is how many others can. WaitingSinceMS is when the oldest wait of the run began, or 0
// when the service cannot tell. AtMS is not that time.
type WorkflowFleetAttentionItem struct {
	Name string `json:"name,omitempty"`
	wf.AttentionItem
}

// WorkflowFleetAttentionOrg has the numbers of an org. A kind that was not
// counted has none, which is not 0. WaitingFor is nil when the service does not
// say for what the runs wait. A run can be in two of its numbers. UnclearWaitingFor
// and StartLimitLost are as in WorkflowFleetAttentionTotals.
type WorkflowFleetAttentionOrg struct {
	Name string `json:"name,omitempty"`
	wf.AttentionCounts
}

// WorkflowFleetAttentionTotals are the sums over the orgs that answered. With
// AtLeast there may be more than were counted, also when a number is 0. A kind
// that was not counted has no number.
type WorkflowFleetAttentionTotals struct {
	Failed  *uint64 `json:"failed,omitempty"`
	Waiting *uint64 `json:"waiting,omitempty"`
	Unclear *uint64 `json:"unclear,omitempty"`
	// WaitingForSandbox is there only when CountKinds names it.
	WaitingForSandbox *uint64 `json:"waiting_for_sandbox,omitempty"`
	// StartLimit counts workflows, and is there only when CountKinds names it.
	StartLimit *uint64 `json:"start_limit,omitempty"`
	// StartLimitLost is how many of those in StartLimit lost starts. The others only
	// have starts that wait, which can still begin.
	StartLimitLost *uint64 `json:"start_limit_lost,omitempty"`
	// RuleFault counts workflows, and is there only when CountKinds names it.
	RuleFault *uint64 `json:"rule_fault,omitempty"`
	AtLeast   bool    `json:"at_least"`
	// WaitingFor is what the runs in Waiting wait for, and UnclearWaitingFor what
	// those in Unclear wait for beside their outcome. No run is in both, so Approval
	// of the two together is how many wait for an approval. Each of these two, and
	// StartLimitLost, is nil when a region did not say it of all that it counted.
	WaitingFor        *wf.AttentionWaits `json:"waiting_for,omitempty"`
	UnclearWaitingFor *wf.AttentionWaits `json:"unclear_waiting_for,omitempty"`
	// Workflows is the number of rows of the whole list with ByWorkflow, and
	// with WorkflowsAtLeast there may be more.
	Workflows        *uint64 `json:"workflows,omitempty"`
	WorkflowsAtLeast bool    `json:"workflows_at_least,omitempty"`
}

// WorkflowFleetAttentionPage lists one kind after the other, each with the
// newest first unless the request has another Order. A page may hold no items
// and still carry a Cursor.
type WorkflowFleetAttentionPage struct {
	// WorkflowFleetReach is about workflow.run.get.
	WorkflowFleetReach
	// Totals and Orgs come with the first page only.
	Totals  *WorkflowFleetAttentionTotals `json:"totals,omitempty"`
	Orgs    []WorkflowFleetAttentionOrg   `json:"orgs,omitempty"`
	Items   []WorkflowFleetAttentionItem  `json:"items"`
	Unknown []WorkflowFleetUnknownOrg     `json:"unknown"`
	// Incomplete are the orgs with more runs than a region reads for a list with
	// Order, ByWorkflow or the kinds waiting_for_sandbox, start_limit and
	// rule_fault: their rows are right, but others may be missing, also one that
	// belongs at the top.
	// Add them up over all pages, as Unknown.
	Incomplete []WorkflowFleetNamedOrg `json:"incomplete,omitempty"`
	SinceMS    uint64                  `json:"since_ms"`
	// AsOfMS is when the first page was read. What came later may be missing.
	AsOfMS uint64 `json:"as_of_ms"`
	Cursor string `json:"cursor,omitempty"`
}

// WorkflowFleetTarget is what a stop is about: exactly one of the three.
type WorkflowFleetTarget struct {
	// PackageSHA256 is one version: every workflow made from this package.
	PackageSHA256 string
	// Workflow is all versions of this workflow.
	Workflow string
	// Everything is every workflow.
	Everything bool
}

// WorkflowFleetStopRequest stops a target in many orgs.
type WorkflowFleetStopRequest struct {
	// StopID is a UUID that the caller chooses for a new stop. Sending the
	// same request with it again does nothing twice, and it lifts the stop.
	StopID string
	Target WorkflowFleetTarget
	// Reason is one line of 1 to 1000 bytes. Everybody who can see the status
	// of the workflow sees it.
	Reason string
	// GroupID or OIDs is needed. An org that joins the group later is not
	// covered.
	GroupID string
	OIDs    []string
	// DryRun changes nothing. Each result is what it would be, and Runs is how
	// many runs would end.
	DryRun bool
	// Cursor is the previous answer's Cursor. Nothing was done yet in the orgs
	// that follow it. Send the other fields unchanged.
	Cursor string
	// Limit is the number of orgs per call, up to WorkflowFleetMaxLimit.
	Limit int
}

// WorkflowFleetLiftRequest lifts one stop in many orgs. The fields are those
// of WorkflowFleetStopRequest.
type WorkflowFleetLiftRequest struct {
	StopID  string
	Reason  string
	GroupID string
	OIDs    []string
	DryRun  bool
	Cursor  string
	Limit   int
}

// WorkflowFleetStopResult is what a stop or a lift did in one org.
//
// Result of a stop is stopped, already_stopped (Stop says which stop holds,
// and only its StopID lifts it), lifted (this StopID was used and lifted
// before: take a new one), not_allowed or unknown. Result of a lift is lifted,
// not_stopped, other_stop (another stop still holds), not_allowed or unknown.
type WorkflowFleetStopResult struct {
	Name string `json:"name,omitempty"`
	wf.FleetStopResult
}

// workflowFleetNothingDone are the reasons that say for certain that nothing was
// done in an org. With any other one, also of a later service, nobody knows.
var workflowFleetNothingDone = []string{
	"CAPACITY_BUSY", "KEY_REUSED", "LIMIT_REACHED", "NOT_OPEN", "NOT_SUPPORTED", "ORG_NOT_IN_REGION", "REGION_PAUSED",
}

// workflowFleetMaybe reports whether nobody knows what a request did in an org.
// certain are the results that say it. A later service may have others.
func workflowFleetMaybe(result, reason string, certain ...string) bool {
	if result == "unknown" {
		return !slices.Contains(workflowFleetNothingDone, reason)
	}
	return !slices.Contains(certain, result)
}

// MaybeDone reports whether nobody knows what became of the request in the
// org, also when the Result or Reason is one that this SDK does not know. Send the
// same request again: nothing is done twice. An unknown result with one of these
// reasons was not done. CAPACITY_BUSY and REGION_PAUSED: the same request works
// later. With the others it does not help: NOT_SUPPORTED (the region cannot do
// this yet, and what runs there goes on), KEY_REUSED (the StopID belongs to a
// stop of something else), LIMIT_REACHED (too many stops are in force there),
// ORG_NOT_IN_REGION or NOT_OPEN (Workflows is not open in the region, so there is
// nothing to stop).
func (r WorkflowFleetStopResult) MaybeDone() bool {
	return workflowFleetMaybe(r.Result, r.Reason, "stopped", "already_stopped", "lifted", "not_stopped", "other_stop", "not_allowed")
}

// WorkflowFleetStopPage has one result for each org, by org ID.
type WorkflowFleetStopPage struct {
	StopID  string                    `json:"stop_id"`
	Results []WorkflowFleetStopResult `json:"results"`
	Cursor  string                    `json:"cursor,omitempty"`
}

// WorkflowFleetStopChangesRequest asks what a stop leaves behind: one that was
// made (StopID) or one that was not (Target), never both.
type WorkflowFleetStopChangesRequest struct {
	StopID string
	Target WorkflowFleetTarget
	// GroupID or OIDs is needed.
	GroupID string
	OIDs    []string
	// Cursor is the previous page's Cursor. Send the other fields unchanged.
	Cursor string
	// Limit is the number of rows per page, up to WorkflowFleetMaxRows.
	Limit int
}

// WorkflowFleetStopChange is a change that a stop does not take back.
// Change.HostIsolated says that the host stays isolated until someone
// reconnects it.
type WorkflowFleetStopChange struct {
	OID  string `json:"oid"`
	Name string `json:"name,omitempty"`
	// TopRunID is the run to open.
	TopRunID string       `json:"top_run_id"`
	Change   wf.RunChange `json:"change"`
}

// WorkflowFleetStopChangeOrg has the numbers of an org.
type WorkflowFleetStopChangeOrg struct {
	Name string `json:"name,omitempty"`
	wf.StopChangeCounts
}

// WorkflowFleetStopChangeTotals are the sums over the orgs that answered. With
// AtLeast there may be more than were counted, also when a number is 0. With
// Ending the stop is still ending runs: ask again.
type WorkflowFleetStopChangeTotals struct {
	Runs          uint64 `json:"runs"`
	HostsIsolated uint64 `json:"hosts_isolated"`
	Changes       uint64 `json:"changes"`
	AtLeast       bool   `json:"at_least"`
	Ending        bool   `json:"ending"`
}

// WorkflowFleetStopChangesPage lists the hosts that stay isolated in all orgs
// first, then every other change. A page may hold no items and still carry a
// Cursor. Hosts can be isolated in the NotAllowedCount orgs too, and in the
// orgs of Unknown with another Reason than NOT_OPEN: only without both is the
// list about all of the orgs.
type WorkflowFleetStopChangesPage struct {
	// WorkflowFleetReach is about workflow.run.get. An older service has only
	// NotAllowed.
	WorkflowFleetReach
	// Totals and Orgs come with the first page only.
	Totals  *WorkflowFleetStopChangeTotals `json:"totals,omitempty"`
	Orgs    []WorkflowFleetStopChangeOrg   `json:"orgs,omitempty"`
	Items   []WorkflowFleetStopChange      `json:"items"`
	Unknown []WorkflowFleetUnknownOrg      `json:"unknown"`
	Cursor  string                         `json:"cursor,omitempty"`
}

// WorkflowFleetStopStatusRequest asks about one stop. Without OIDs or GroupID it
// is about every org the caller can see.
type WorkflowFleetStopStatusRequest struct {
	StopID  string
	GroupID string
	OIDs    []string
	// Cursor is the previous page's Cursor. Send the other fields unchanged.
	Cursor string
	// Limit is the number of orgs per page, up to WorkflowFleetMaxLimit.
	Limit int
}

// WorkflowFleetStopStatus is an org that has the stop. State is "stopped" or
// "lifted", and Lifted is there with the second. Stop.StopID is another one than
// was asked for where an earlier stop of the same target held already: only
// that ID lifts it. By and Reason are empty from 30 days after the lift on. With
// Ending the stop is still ending runs: ask again.
type WorkflowFleetStopStatus struct {
	Name string `json:"name,omitempty"`
	wf.StopStatus
}

// WorkflowFleetStopStatusPage lists the orgs that have the stop, by their ID. A
// page may hold no items and still carry a Cursor. The stop may hold in the
// NotAllowedCount orgs too, and in the orgs of Unknown with another Reason than
// NOT_OPEN.
//
// Over all pages the Items, NotStopped and Unknown add up to Asked of the first.
// When they do not, the orgs changed between two pages: ask again before you say
// that the stop holds nowhere else.
type WorkflowFleetStopStatusPage struct {
	// WorkflowFleetReach is about workflow_policy.get.
	WorkflowFleetReach
	Items []WorkflowFleetStopStatus `json:"items"`
	// NotStopped is how many orgs of this page were asked and do not have the
	// stop. A lift is known for at least 400 days: after that its org can be
	// counted here.
	NotStopped uint64                    `json:"not_stopped"`
	Unknown    []WorkflowFleetUnknownOrg `json:"unknown"`
	Cursor     string                    `json:"cursor,omitempty"`
}

// These kinds are about workflows, not runs.
const (
	workflowAttentionStartLimit = "start_limit"
	workflowAttentionRuleFault  = "rule_fault"
)

// workflowAttentionKinds are all kinds in the order of the list, and
// workflowAttentionDefault those of a request that names none.
var (
	workflowAttentionKinds   = []string{"failed", "waiting", "unclear", "waiting_for_sandbox", workflowAttentionStartLimit, workflowAttentionRuleFault}
	workflowAttentionDefault = workflowAttentionKinds[:3:3]
)

// workflowFleetSelection checks the fields that every fleet request has.
func workflowFleetSelection(groupID string, oids []string, cursor string, limit, maxLimit int, needed bool) error {
	if needed && groupID == "" && len(oids) == 0 {
		return workflowRequestError("name the organizations: GroupID, OIDs or both")
	}
	if limit < 0 || limit > maxLimit {
		return workflowRequestError("Limit is 1 to %d", maxLimit)
	}
	if !(WorkflowFleetRequest{GroupID: groupID, OIDs: oids, Cursor: cursor}).valid() {
		return workflowRequestError("GroupID and OIDs hold at most %d IDs, each once, and Cursor is that of the previous page", WorkflowFleetMaxOIDs)
	}
	return nil
}

// fields returns the target as the fields of a request.
func (t WorkflowFleetTarget) fields() (Dict, error) {
	switch {
	case t.PackageSHA256 != "" && t.Workflow == "" && !t.Everything && workflowSHA256Re.MatchString(t.PackageSHA256):
		return Dict{"package_sha256": t.PackageSHA256}, nil
	case t.Workflow != "" && t.PackageSHA256 == "" && !t.Everything && ValidWorkflowName(t.Workflow):
		return Dict{"workflow": t.Workflow}, nil
	case t.Everything && t.PackageSHA256 == "" && t.Workflow == "":
		return Dict{"scope": "everything"}, nil
	}
	return nil, workflowRequestError("Target is exactly one of PackageSHA256, Workflow and Everything")
}

func workflowFleetBody(body Dict, groupID string, oids []string, cursor string, limit int) Dict {
	if groupID != "" {
		body["group_id"] = groupID
	}
	if len(oids) > 0 {
		body["oids"] = oids
	}
	if cursor != "" {
		body["cursor"] = cursor
	}
	if limit > 0 {
		body["limit"] = limit
	}
	return body
}

// workflowFleetPost sends a fleet request once and reads the answer. valid
// checks it against the request, with the answer as it came.
func workflowFleetPost[P any](ctx context.Context, org *Organization, op, path string, body any, write bool, valid func(*P, wf.Object) bool) (*P, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, ErrWorkflowRequest
	}
	raw, err = org.workflowHTTP(ctx, op, "POST", "workflows-fleet/"+path, raw, nil, 8<<20, write, 200)
	if err != nil {
		return nil, err
	}
	var page P
	unknown, err := workflowReplyDecodeUnknown(raw, &page)
	if err == nil {
		parsed, _ := wf.Parse(raw)
		if answer, ok := parsed.(wf.Object); ok && valid(&page, answer) {
			workflowAnswered(ctx, op, raw, unknown)
			return &page, nil
		}
	}
	return nil, &WorkflowError{Code: "invalid_response", Status: 200, Unknown: write}
}

// workflowFleetRows holds the rows of an answer to a model of the contract,
// without the org name that the API adds.
func workflowFleetRows(rows any, model string) bool {
	list, ok := rows.([]any)
	for _, x := range list {
		row, isObject := x.(wf.Object)
		if !isObject {
			return false
		}
		named := make(wf.Object, len(row))
		for k, v := range row {
			if k != "name" {
				named[k] = v
			}
		}
		if !workflowFleetModel(named, model) {
			return false
		}
	}
	return ok
}

func workflowFleetModel(v any, model string) bool {
	raw, err := wf.Canonical(v)
	if err != nil {
		return false
	}
	_, _, err = wf.ProjectAnswer(model, raw)
	return err == nil
}

func workflowFleetHas(v any, names ...string) bool {
	object, ok := v.(wf.Object)
	return ok && !slices.ContainsFunc(names, func(name string) bool { return object[name] == nil })
}

// workflowFleetOrgs reports whether every org is valid and was asked for.
func workflowFleetOrgs(groupID string, asked []string, oids ...string) bool {
	requested := make(map[string]bool, len(asked))
	for _, oid := range asked {
		requested[oid] = true
	}
	return !slices.ContainsFunc(oids, func(oid string) bool {
		return !ValidWorkflowOID(oid) || groupID == "" && len(asked) > 0 && !requested[oid]
	})
}

// workflowFleetResults reports whether an answer has the results of the orgs that
// a request with this cursor is about: by org ID, and one for each org that was
// named. An org without a result would look as if it was done there.
func workflowFleetResults(groupID string, asked, oids []string, sent, next string, limit int) bool {
	if !workflowFleetNext(next, sent) || !workflowFleetOrgs(groupID, asked, oids...) || len(oids) > cmp.Or(limit, WorkflowFleetMaxLimit) {
		return false
	}
	for i := 1; i < len(oids); i++ {
		if oids[i-1] >= oids[i] {
			return false
		}
	}
	if len(asked) == 0 {
		return true
	}
	if len(oids) == 0 {
		return false
	}
	first, last := oids[0], oids[len(oids)-1]
	for _, oid := range asked {
		// Before the first row are those of an earlier page, and after the last one
		// those of a later page.
		if _, found := slices.BinarySearch(oids, oid); !found && (sent == "" || oid > first) && (next == "" || oid < last) {
			return false
		}
	}
	return groupID != "" || (sent == "" || slices.Min(asked) < first) && (next == "" || last < slices.Max(asked))
}

func workflowFleetNext(cursor, sent string) bool {
	return cursor == "" || validFleetCursor(cursor) && cursor != sent
}

func workflowFleetUnknown(rows []WorkflowFleetUnknownOrg) (oids []string, ok bool) {
	for _, row := range rows {
		if !workflowCodeRe.MatchString(row.Reason) {
			return nil, false
		}
		oids = append(oids, row.OID)
	}
	return oids, rows != nil
}

// WorkflowFleetAttention sends POST /workflows-fleet/attention once: the runs
// that failed, wait for a person or have an unclear outcome, in many orgs, and with
// the kind waiting_for_sandbox those that wait long for a sandbox. The kind
// start_limit lists the workflows with starts that wait or were lost, and
// rule_fault those that a D&R rule could not start.
// Requires workflow.run.get in each. As with WorkflowFleetActivations, the
// organization only supplies the credentials.
func (org *Organization) WorkflowFleetAttention(ctx context.Context, in WorkflowFleetAttentionRequest) (*WorkflowFleetAttentionPage, error) {
	if err := workflowFleetSelection(in.GroupID, in.OIDs, in.Cursor, in.Limit, WorkflowFleetMaxRows, false); err != nil {
		return nil, err
	}
	if in.Workflow != "" && !ValidWorkflowName(in.Workflow) {
		return nil, workflowRequestError("Workflow is not a workflow name")
	}
	isKind := func(s string) bool { return slices.Contains(workflowAttentionKinds, s) }
	if !workflowListValid(in.Kinds, len(workflowAttentionKinds), isKind) || !workflowListValid(in.CountKinds, len(workflowAttentionKinds), isKind) {
		return nil, workflowRequestError("Kinds and CountKinds are failed, waiting, unclear, waiting_for_sandbox, start_limit and rule_fault, each at most once")
	}
	endsFirst, longest := in.Order == WorkflowFleetEndsFirst, in.Order == WorkflowFleetLongestWait
	switch {
	case in.Order != "" && in.Order != WorkflowFleetNewest && !endsFirst && !longest:
		return nil, workflowRequestError("Order is WorkflowFleetNewest, WorkflowFleetEndsFirst or WorkflowFleetLongestWait")
	case longest && !slices.Equal(in.Kinds, []string{"waiting_for_sandbox"}):
		return nil, workflowRequestError("WorkflowFleetLongestWait needs the kind waiting_for_sandbox alone")
	case endsFirst && !slices.Equal(in.Kinds, []string{"waiting"}):
		return nil, workflowRequestError("WorkflowFleetEndsFirst needs the kind waiting alone")
	case in.ByWorkflow && !slices.Equal(in.Kinds, []string{"failed"}):
		return nil, workflowRequestError("ByWorkflow needs the kind failed alone")
	}
	counted := in.CountKinds
	if counted == nil {
		counted = workflowAttentionDefault
	}
	listed := in.Kinds
	if len(listed) == 0 {
		listed = workflowAttentionDefault
	}
	var totals []string
	if len(counted) > 0 || in.ByWorkflow {
		totals = append([]string{"at_least"}, counted...)
	}
	if in.SinceMS > 1<<53-1 {
		return nil, workflowRequestError("SinceMS is a time in milliseconds since 1970")
	}
	return workflowFleetPost(ctx, org, "workflows_fleet_attention", "attention", in, false, func(p *WorkflowFleetAttentionPage, answer wf.Object) bool {
		oids, ok := workflowFleetUnknown(p.Unknown)
		first := in.Cursor == ""
		if !ok || !workflowFleetRows(answer["items"], "AttentionItem") || len(p.Items) > cmp.Or(in.Limit, WorkflowFleetMaxRows) ||
			p.SinceMS == 0 || p.AsOfMS == 0 || !workflowFleetNext(p.Cursor, in.Cursor) ||
			first && totals != nil && !workflowFleetHas(answer["totals"], totals...) ||
			(first && len(counted) > 0 || answer["orgs"] != nil) && !workflowFleetRows(answer["orgs"], "AttentionCounts") {
			return false
		}
		if rows, _ := answer["orgs"].([]any); slices.ContainsFunc(rows, func(row any) bool { return !workflowFleetHas(row, counted...) }) {
			return false
		}
		type group struct{ oid, workflow string }
		groups := map[group]bool{}
		for i, row := range p.Items {
			if of := (group{row.OID, row.Workflow}); in.ByWorkflow {
				if row.Runs == 0 || groups[of] {
					return false
				}
				groups[of] = true
			}
			if endsFirst && row.ExpiresAtMS == 0 {
				return false // it has no place in this order, and the service leaves it out
			}
			// A row is about a run, or about a workflow and what its alerts met.
			noRun := row.ofWorkflow()
			if noRun != (row.RunID == "") || noRun != (row.ReleaseSHA256 == "") || noRun != (row.State == "") ||
				row.Kind == workflowAttentionStartLimit && len(row.Limits) == 0 || row.Kind == workflowAttentionRuleFault && len(row.RuleFaults) == 0 {
				return false
			}
			if !slices.Contains(listed, row.Kind) || in.Workflow != "" && row.Workflow != in.Workflow || i > 0 && compareWorkflowAttention(p.Items[i-1], row, in.Order) >= 0 {
				return false
			}
			oids = append(oids, row.OID)
		}
		for _, row := range p.Orgs {
			oids = append(oids, row.OID)
		}
		for _, row := range p.Incomplete {
			oids = append(oids, row.OID)
		}
		return p.accept(answer, in.GroupID, in.OIDs, oids)
	})
}

// ofWorkflow reports whether the row is about a workflow and not a run.
func (row WorkflowFleetAttentionItem) ofWorkflow() bool {
	return row.Kind == workflowAttentionStartLimit || row.Kind == workflowAttentionRuleFault
}

// workflowAttentionPlace is the last part of the order: the run, or the hash of the
// name for a row that is about a workflow.
func workflowAttentionPlace(row WorkflowFleetAttentionItem) string {
	if row.ofWorkflow() {
		return wf.Hash([]byte(row.Workflow))
	}
	return row.RunID
}

// compareWorkflowAttention is the order of the rows: by kind, and the newest, the
// wait that ends first or the longest one.
func compareWorkflowAttention(a, b WorkflowFleetAttentionItem, order string) int {
	when := cmp.Compare(b.AtMS, a.AtMS)
	switch order {
	case WorkflowFleetEndsFirst:
		when = cmp.Compare(a.ExpiresAtMS, b.ExpiresAtMS)
	case WorkflowFleetLongestWait:
		when = cmp.Compare(a.AtMS, b.AtMS)
	}
	return cmp.Or(cmp.Compare(slices.Index(workflowAttentionKinds, a.Kind), slices.Index(workflowAttentionKinds, b.Kind)),
		when, cmp.Compare(a.OID, b.OID), cmp.Compare(workflowAttentionPlace(a), workflowAttentionPlace(b)))
}

// WorkflowFleetStop sends POST /workflows-fleet/stops once: it ends the open
// runs of the target in many orgs and refuses new ones until WorkflowFleetLift.
// Requires workflow.revoke in each.
//
// A stop takes nothing back: what a workflow already did stays done, and hosts
// that it isolated stay isolated until someone reconnects them.
// WorkflowFleetStopChanges lists that, before the stop and after it.
//
// The call is not all or nothing: read every result, and follow the Cursor.
// After a WorkflowError with Unknown, and for a result with MaybeDone, send the
// same request again.
func (org *Organization) WorkflowFleetStop(ctx context.Context, in WorkflowFleetStopRequest) (*WorkflowFleetStopPage, error) {
	body, err := in.Target.fields()
	if err != nil {
		return nil, err
	}
	body["action"] = "stop"
	return org.workflowFleetStops(ctx, body, in)
}

// WorkflowFleetLift sends POST /workflows-fleet/stops once: it lifts the stop
// with this StopID in many orgs, and no other. New runs start at once, on the
// same release. Runs that the stop ended do not come back. Requires
// workflow.revoke in each org. Read the results as for WorkflowFleetStop.
func (org *Organization) WorkflowFleetLift(ctx context.Context, in WorkflowFleetLiftRequest) (*WorkflowFleetStopPage, error) {
	return org.workflowFleetStops(ctx, Dict{"action": "lift"}, WorkflowFleetStopRequest{
		StopID: in.StopID, Reason: in.Reason, GroupID: in.GroupID, OIDs: in.OIDs, DryRun: in.DryRun, Cursor: in.Cursor, Limit: in.Limit,
	})
}

func (org *Organization) workflowFleetStops(ctx context.Context, body Dict, in WorkflowFleetStopRequest) (*WorkflowFleetStopPage, error) {
	if err := workflowFleetSelection(in.GroupID, in.OIDs, in.Cursor, in.Limit, WorkflowFleetMaxLimit, true); err != nil {
		return nil, err
	}
	if !ValidWorkflowOID(in.StopID) {
		return nil, workflowRequestError("StopID is a UUID in lowercase")
	}
	if reason, err := json.Marshal(in.Reason); err != nil || wf.Validate("stop_reason", reason) != nil {
		return nil, workflowRequestError("Reason is one line of 1 to 1000 bytes")
	}
	body["stop_id"], body["reason"] = in.StopID, in.Reason
	if in.DryRun {
		body["dry_run"] = true
	}
	workflowFleetBody(body, in.GroupID, in.OIDs, in.Cursor, in.Limit)
	return workflowFleetPost(ctx, org, "workflows_fleet_stops", "stops", body, !in.DryRun, func(p *WorkflowFleetStopPage, answer wf.Object) bool {
		if p.StopID != in.StopID || !workflowFleetRows(answer["results"], "FleetStopResult") {
			return false
		}
		// What only the opposite request can do is no answer to this one.
		other := []string{"stopped", "already_stopped"}
		if body["action"] == "stop" {
			other = []string{"not_stopped", "other_stop"}
		}
		oids := make([]string, len(p.Results))
		for i, row := range p.Results {
			if slices.Contains(other, row.Result) {
				return false
			}
			oids[i] = row.OID
		}
		return workflowFleetResults(in.GroupID, in.OIDs, oids, in.Cursor, p.Cursor, in.Limit)
	})
}

// WorkflowFleetStopChanges sends POST /workflows-fleet/stop-changes once: what
// a stop leaves behind in many orgs. With StopID it is what the runs changed
// that the stop ended, also after its lift. With Target it is what the open
// runs changed so far that such a stop would end now. Requires
// workflow.run.get in each org, and workflow.approve to see the targets. A
// client with ClientOptions.UID that limits its Permissions needs both there.
func (org *Organization) WorkflowFleetStopChanges(ctx context.Context, in WorkflowFleetStopChangesRequest) (*WorkflowFleetStopChangesPage, error) {
	if err := workflowFleetSelection(in.GroupID, in.OIDs, in.Cursor, in.Limit, WorkflowFleetMaxRows, true); err != nil {
		return nil, err
	}
	body := Dict{"stop_id": in.StopID}
	if in.StopID == "" {
		var err error
		if body, err = in.Target.fields(); err != nil {
			return nil, err
		}
	} else if !ValidWorkflowOID(in.StopID) || in.Target != (WorkflowFleetTarget{}) {
		return nil, workflowRequestError("give StopID, a UUID in lowercase, for a stop that was made, or Target, not both")
	}
	workflowFleetBody(body, in.GroupID, in.OIDs, in.Cursor, in.Limit)
	return workflowFleetPost(ctx, org, "workflows_fleet_stop_changes", "stop-changes", body, false, func(p *WorkflowFleetStopChangesPage, answer wf.Object) bool {
		oids, ok := workflowFleetUnknown(p.Unknown)
		rows, isList := answer["items"].([]any)
		first := in.Cursor == ""
		if !ok || !isList || len(rows) > cmp.Or(in.Limit, WorkflowFleetMaxRows) || !workflowFleetNext(p.Cursor, in.Cursor) ||
			first && (!workflowFleetHas(answer["totals"], "runs", "hosts_isolated", "changes", "at_least", "ending") || p.NotAllowed == nil) ||
			(first || answer["orgs"] != nil) && !workflowFleetRows(answer["orgs"], "StopChangeCounts") {
			return false
		}
		for i, row := range p.Items {
			if !workflowFleetModel(rows[i].(wf.Object)["change"], "RunChange") || !workflowSHA256Re.MatchString(row.TopRunID) {
				return false
			}
			// The isolated hosts of all orgs come first.
			if i > 0 {
				before := p.Items[i-1]
				if before.Change.HostIsolated == row.Change.HostIsolated && before.OID > row.OID || !before.Change.HostIsolated && row.Change.HostIsolated {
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

// WorkflowFleetStopStatus sends POST /workflows-fleet/stops/status once: where
// one stop holds or was lifted, what it stops, and who made and lifted it, when
// and why. Requires workflow_policy.get in each org.
func (org *Organization) WorkflowFleetStopStatus(ctx context.Context, in WorkflowFleetStopStatusRequest) (*WorkflowFleetStopStatusPage, error) {
	if err := workflowFleetSelection(in.GroupID, in.OIDs, in.Cursor, in.Limit, WorkflowFleetMaxLimit, false); err != nil {
		return nil, err
	}
	if !ValidWorkflowOID(in.StopID) {
		return nil, workflowRequestError("StopID is a UUID in lowercase")
	}
	body := workflowFleetBody(Dict{"stop_id": in.StopID}, in.GroupID, in.OIDs, in.Cursor, in.Limit)
	return workflowFleetPost(ctx, org, "workflows_fleet_stop_status", "stops/status", body, false, func(p *WorkflowFleetStopStatusPage, answer wf.Object) bool {
		oids, ok := workflowFleetUnknown(p.Unknown)
		if !ok || !workflowFleetRows(answer["items"], "StopStatus") || !workflowFleetHas(answer, "not_stopped") ||
			len(p.Items) > cmp.Or(in.Limit, WorkflowFleetMaxLimit) || !workflowFleetNext(p.Cursor, in.Cursor) {
			return false
		}
		for i, row := range p.Items {
			lifted := row.State == "lifted"
			if row.Stop == nil || !lifted && row.State != "stopped" || lifted != (row.Lifted != nil) || i > 0 && p.Items[i-1].OID >= row.OID {
				return false
			}
			oids = append(oids, row.OID)
		}
		// Every org of the page is counted once, and the first page alone has all of
		// them when no other follows.
		count := uint64(len(oids)) + p.NotStopped
		if len(slices.Compact(slices.Sorted(slices.Values(oids)))) != len(oids) || p.NotStopped > WorkflowFleetMaxLimit ||
			count > uint64(cmp.Or(in.Limit, WorkflowFleetMaxLimit)) {
			return false
		}
		if first := in.Cursor == ""; !workflowFleetReachOnce(answer, first) ||
			first && (p.Asked == nil || count > *p.Asked || p.Cursor == "" && count != *p.Asked) {
			return false
		}
		return p.accept(answer, in.GroupID, in.OIDs, oids)
	})
}

// workflowFleetPageWaits is how long to wait before each new request for a page
// that misses the rows of an org whose region did not answer.
var workflowFleetPageWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// workflowFleetPages follows the cursor. The page after one with a silent org
// starts after the rows of that org, so the same page is asked for again
// first. An org that stays silent is waited for once in a walk.
func workflowFleetPages[P any](ctx context.Context, maxPages int, cursor string, ask func(cursor string) (*P, error), read func(*P) (string, []WorkflowFleetUnknownOrg), visit func(*P) error) error {
	if visit == nil {
		return ErrWorkflowRequest
	}
	givenUp := map[string]bool{}
	silent := func(page *P) (oids []string) {
		_, unknown := read(page)
		for _, row := range unknown {
			if row.Reason == "SITE_UNAVAILABLE" && !givenUp[row.OID] {
				oids = append(oids, row.OID)
			}
		}
		return oids
	}
	return workflowPages(maxPages, cursor, func(cursor string) (string, error) {
		page, err := ask(cursor)
		if err != nil {
			return "", err
		}
		for _, wait := range workflowFleetPageWaits {
			if len(silent(page)) == 0 {
				break
			}
			if waitForRetry(ctx, wait) != nil {
				break // visit gets the page that is there
			}
			again, err := ask(cursor)
			if err != nil {
				break // the page that is there says what is missing
			}
			if len(silent(again)) <= len(silent(page)) {
				page = again
			}
		}
		for _, oid := range silent(page) {
			givenUp[oid] = true
		}
		next, _ := read(page)
		return next, visit(page)
	})
}

// WorkflowFleetAttentionPages follows the cursor of WorkflowFleetAttention
// until the last page. visit gets at most maxPages pages; when more remain, the
// call returns ErrWorkflowIncomplete and the last visited page's Cursor resumes
// the walk.
//
// When the region of an org does not answer, the page is asked for again after
// 1, 2 and 4 seconds. An org that stays silent is in Unknown of that page and
// can answer on the next: add up Unknown over all pages before you call the
// list complete.
func (org *Organization) WorkflowFleetAttentionPages(ctx context.Context, in WorkflowFleetAttentionRequest, maxPages int, visit func(*WorkflowFleetAttentionPage) error) error {
	return workflowFleetPages(ctx, maxPages, in.Cursor, func(cursor string) (*WorkflowFleetAttentionPage, error) {
		in.Cursor = cursor
		return org.WorkflowFleetAttention(ctx, in)
	}, func(p *WorkflowFleetAttentionPage) (string, []WorkflowFleetUnknownOrg) { return p.Cursor, p.Unknown }, visit)
}

// WorkflowFleetStopChangesPages follows the cursor of WorkflowFleetStopChanges
// until the last page, as WorkflowFleetAttentionPages does.
//
// All pages show the moment of the first, for less than an hour. After that
// the Cursor is refused with a WorkflowError (code "invalid", field "cursor").
// Start again without it, and drop the rows you have: they are from another
// moment.
func (org *Organization) WorkflowFleetStopChangesPages(ctx context.Context, in WorkflowFleetStopChangesRequest, maxPages int, visit func(*WorkflowFleetStopChangesPage) error) error {
	return workflowFleetPages(ctx, maxPages, in.Cursor, func(cursor string) (*WorkflowFleetStopChangesPage, error) {
		in.Cursor = cursor
		return org.WorkflowFleetStopChanges(ctx, in)
	}, func(p *WorkflowFleetStopChangesPage) (string, []WorkflowFleetUnknownOrg) { return p.Cursor, p.Unknown }, visit)
}

// WorkflowFleetStopStatusPages follows the cursor of WorkflowFleetStopStatus until
// the last page, as WorkflowFleetAttentionPages does. Add up NotStopped and
// Unknown over all pages. When the pages are not about as many orgs as the first
// one says, or have one twice, some joined or left meanwhile and one may be
// missing: the call then returns ErrWorkflowIncomplete after the last page. Start
// again.
func (org *Organization) WorkflowFleetStopStatusPages(ctx context.Context, in WorkflowFleetStopStatusRequest, maxPages int, visit func(*WorkflowFleetStopStatusPage) error) error {
	if visit == nil {
		return ErrWorkflowRequest
	}
	whole := in.Cursor == "" // the number of a walk that goes on from a cursor is not known
	var asked *uint64
	var count, refused uint64
	seen, twice := map[string]bool{}, false
	err := workflowFleetPages(ctx, maxPages, in.Cursor, func(cursor string) (*WorkflowFleetStopStatusPage, error) {
		in.Cursor = cursor
		return org.WorkflowFleetStopStatus(ctx, in)
	}, func(p *WorkflowFleetStopStatusPage) (string, []WorkflowFleetUnknownOrg) { return p.Cursor, p.Unknown }, func(p *WorkflowFleetStopStatusPage) error {
		asked = cmp.Or(asked, p.Asked)
		refused += p.NotAllowedCount
		count += uint64(len(p.Items)+len(p.Unknown)) + p.NotStopped
		// One that comes a second time, or was refused before, takes the place of
		// one that is missing.
		oids, _ := workflowFleetUnknown(p.Unknown)
		for _, row := range p.Items {
			oids = append(oids, row.OID)
		}
		twice = twice || slices.ContainsFunc(oids, func(oid string) bool { return seen[oid] })
		for _, oid := range append(oids, p.NotAllowed...) {
			seen[oid] = true
		}
		return visit(p)
	})
	if err != nil {
		return err
	}
	for _, oid := range in.OIDs {
		seen[oid] = true
	}
	// Those that were named or have a row are never more than were asked or refused.
	if twice || whole && (count != *asked || uint64(len(seen)) > *asked+refused) {
		return ErrWorkflowIncomplete
	}
	return nil
}
