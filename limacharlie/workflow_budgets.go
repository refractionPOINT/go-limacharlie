package limacharlie

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

// Workflow run usage and limits (experimental). One unit is counted per
// accepted new root live run, however it starts (manual, D&R, schedule or
// signed webhook). Child runs, waits, steps, retries, duplicates, recoveries,
// approvals, previews, simulations, tests and reconciliations are not
// counted; a run the platform confirms it failed is credited back in the UTC
// month it was counted in. AI, Replay and other separately metered services
// are outside these limits.
//
// A limit is monthly (UTC calendar month) and recurs until changed. The
// organization and each workflow have one, and a start is refused with
// WorkflowErrRunBudgetExceeded when either is reached; runs already going
// continue. Both calls act only on the Organization's own org: to set limits
// across a fleet, call them once per org.

const (
	// WorkflowUnlimitedRuns is the limit that lets any number of runs start.
	WorkflowUnlimitedRuns int64 = -1
	// WorkflowMaxRunLimit is the largest finite monthly limit. A limit of 0
	// stops new starts.
	WorkflowMaxRunLimit int64 = 1_000_000_000
	// WorkflowUnsetRunBudgetVersion is the version of a limit never set.
	WorkflowUnsetRunBudgetVersion = "0"

	// workflowMaxUsagePage is the most workflows one usage page holds.
	workflowMaxUsagePage = 100
	// workflowMaxUsageCount is the largest count the API reports (2^53-1).
	workflowMaxUsageCount int64 = 1<<53 - 1
	workflowMonthLayout         = "2006-01"
)

var workflowMonthRe = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)

var errWorkflowUsageAnswer = errors.New("missing or invalid workflow usage answer")

// WorkflowUsage is one month's run usage, and the limit in force now, of the
// organization or of one workflow.
type WorkflowUsage struct {
	// Workflow is the workflow's name; empty for the organization.
	Workflow string `json:"workflow"`
	// Started is the runs counted in the month: Manual + DR + Schedule +
	// Webhook.
	Started int64 `json:"started"`
	// Credited is the counted runs given back after a platform failure.
	Credited int64 `json:"credited"`
	// Units is Started - Credited: what counts against Limit.
	Units    int64 `json:"units"`
	Manual   int64 `json:"manual"`
	DR       int64 `json:"dr"`
	Schedule int64 `json:"schedule"`
	Webhook  int64 `json:"webhook"`
	// Limit is the CURRENT limit, also on a report of a previous month.
	// Values are WorkflowUnlimitedRuns, 0 (new starts are
	// stopped) or up to WorkflowMaxRunLimit.
	Limit int64 `json:"limit"`
	// Version is the current limit's version, to send back as
	// WorkflowSetRunBudgetRequest.ExpectedVersion:
	// WorkflowUnsetRunBudgetVersion if it was never set.
	Version string `json:"version"`
}

// WorkflowUsageOptions selects what WorkflowGetUsage reports.
type WorkflowUsageOptions struct {
	// Month is a UTC month as "YYYY-MM": the current one or one of the 12
	// before it. Empty is the current month.
	Month string
	// Workflow reports that one workflow, also when it has no usage, no
	// limit or does not exist. It excludes After.
	Workflow string
	// After continues a breakdown: the previous page's Next.
	After string
}

// WorkflowUsageReport is the answer to WorkflowGetUsage.
type WorkflowUsageReport struct {
	// Month is the month reported, as "YYYY-MM" (UTC).
	Month string `json:"month"`
	// ResetsAt is the start of the month after Month.
	ResetsAt     time.Time     `json:"resets_at"`
	Organization WorkflowUsage `json:"organization"`
	// Workflows is at most 100 workflows sorted by name: those with a limit
	// (even with no runs) or with usage (even if since deleted). With
	// WorkflowUsageOptions.Workflow it is exactly that one.
	Workflows []WorkflowUsage `json:"workflows"`
	// Next is set when another page exists: send it as
	// WorkflowUsageOptions.After, with the same Month.
	Next string `json:"next,omitempty"`
}

// WorkflowSetRunBudgetRequest sets one monthly run limit.
type WorkflowSetRunBudgetRequest struct {
	// Workflow is the workflow's name; empty sets the organization's limit.
	// A workflow's limit stays when the workflow is deleted or re-created.
	Workflow string
	// Limit is required (a nil one is refused, so that a forgotten field
	// never stops starts): WorkflowUnlimitedRuns, 0 to stop new starts, or
	// up to WorkflowMaxRunLimit.
	Limit *int64
	// ExpectedVersion is the Version read with WorkflowGetUsage
	// (WorkflowUnsetRunBudgetVersion for a limit never set). If the limit
	// changed since, the write is a conflict.
	ExpectedVersion string
}

// WorkflowRunBudget is a limit as stored.
type WorkflowRunBudget struct {
	// Workflow is the workflow's name; empty for the organization.
	Workflow string `json:"workflow"`
	Limit    int64  `json:"limit"`
	Version  string `json:"version"`
}

// The wire forms use pointers: every field is required, and a missing count or
// limit must not read as 0.
type workflowUsageWire struct {
	Workflow *string `json:"workflow"`
	Started  *int64  `json:"started"`
	Credited *int64  `json:"credited"`
	Units    *int64  `json:"units"`
	Manual   *int64  `json:"manual"`
	DR       *int64  `json:"dr"`
	Schedule *int64  `json:"schedule"`
	Webhook  *int64  `json:"webhook"`
	Limit    *int64  `json:"limit"`
	Version  *string `json:"version"`
}

func validWorkflowRunLimit(limit int64) bool {
	return limit >= WorkflowUnlimitedRuns && limit <= WorkflowMaxRunLimit
}

func validWorkflowRunBudgetVersion(v string) bool {
	return v == WorkflowUnsetRunBudgetVersion || workflowSHA256Re.MatchString(v)
}

func (w *workflowUsageWire) usage() (WorkflowUsage, bool) {
	if w == nil || w.Workflow == nil || w.Limit == nil || w.Version == nil {
		return WorkflowUsage{}, false
	}
	for _, n := range []*int64{w.Started, w.Credited, w.Units, w.Manual, w.DR, w.Schedule, w.Webhook} {
		if n == nil || *n < 0 || *n > workflowMaxUsageCount {
			return WorkflowUsage{}, false
		}
	}
	u := WorkflowUsage{
		Workflow: *w.Workflow, Started: *w.Started, Credited: *w.Credited, Units: *w.Units,
		Manual: *w.Manual, DR: *w.DR, Schedule: *w.Schedule, Webhook: *w.Webhook,
		Limit: *w.Limit, Version: *w.Version,
	}
	ok := u.Units == u.Started-u.Credited && u.Started == u.Manual+u.DR+u.Schedule+u.Webhook &&
		validWorkflowRunLimit(u.Limit) && validWorkflowRunBudgetVersion(u.Version)
	return u, ok
}

// WorkflowGetUsage reports the organization's run usage and limit for one
// month, with a page of the per-workflow breakdown or, with
// opts.Workflow, that one workflow. Requires workflow.run.get. For the whole
// breakdown, call it again with After set to Next until Next is empty.
func (org *Organization) WorkflowGetUsage(ctx context.Context, opts WorkflowUsageOptions) (*WorkflowUsageReport, error) {
	body := map[string]any{}
	if opts.Month != "" {
		if !workflowMonthRe.MatchString(opts.Month) {
			return nil, workflowRequestError("month must be YYYY-MM")
		}
		body["month"] = opts.Month
	}
	if opts.Workflow != "" && opts.After != "" {
		return nil, workflowRequestError("workflow and after exclude each other")
	}
	for field, name := range map[string]string{"workflow": opts.Workflow, "after": opts.After} {
		if name == "" {
			continue
		}
		if !ValidWorkflowName(name) {
			return nil, workflowRequestError("%s must be a workflow name matching %s", field, workflowNameRe.String())
		}
		body[field] = name
	}
	var wire struct {
		Month        string               `json:"month"`
		ResetsAt     time.Time            `json:"resets_at"`
		Organization *workflowUsageWire   `json:"organization"`
		Workflows    []*workflowUsageWire `json:"workflows"`
		Next         *string              `json:"next"`
	}
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("usage"), body, false, &wire); err != nil {
		return nil, err
	}
	month, err := time.Parse(workflowMonthLayout, wire.Month)
	if err != nil || (opts.Month != "" && wire.Month != opts.Month) || !wire.ResetsAt.Equal(month.AddDate(0, 1, 0)) {
		return nil, errWorkflowUsageAnswer
	}
	total, ok := wire.Organization.usage()
	if !ok || total.Workflow != "" || wire.Workflows == nil || len(wire.Workflows) > workflowMaxUsagePage {
		return nil, errWorkflowUsageAnswer
	}
	out := &WorkflowUsageReport{Month: wire.Month, ResetsAt: wire.ResetsAt, Organization: total, Workflows: make([]WorkflowUsage, 0, len(wire.Workflows))}
	// Names must strictly increase past After, so that paging always ends.
	last := opts.After
	for _, w := range wire.Workflows {
		u, ok := w.usage()
		if !ok || !ValidWorkflowName(u.Workflow) || u.Workflow <= last {
			return nil, errWorkflowUsageAnswer
		}
		last = u.Workflow
		out.Workflows = append(out.Workflows, u)
	}
	if opts.Workflow != "" && (len(out.Workflows) != 1 || out.Workflows[0].Workflow != opts.Workflow || wire.Next != nil) {
		return nil, errWorkflowUsageAnswer
	}
	if wire.Next != nil {
		if len(out.Workflows) == 0 || *wire.Next != last {
			return nil, errWorkflowUsageAnswer
		}
		out.Next = *wire.Next
	}
	return out, nil
}

// WorkflowSetRunBudget sets the organization's or one workflow's monthly run
// limit. Requires workflow.run.get, workflow_policy.get and
// workflow_policy.set. A stale ExpectedVersion is an error with code
// conflict: read the usage again and decide again. The SDK never replays the
// write after an ambiguous failure; when the outcome is unknown
// (IsWorkflowOutcomeUnknown), read the usage.
func (org *Organization) WorkflowSetRunBudget(ctx context.Context, in WorkflowSetRunBudgetRequest) (*WorkflowRunBudget, error) {
	if in.Workflow != "" && !ValidWorkflowName(in.Workflow) {
		return nil, workflowRequestError("workflow must be a workflow name matching %s", workflowNameRe.String())
	}
	if in.Limit == nil || !validWorkflowRunLimit(*in.Limit) {
		return nil, workflowRequestError("limit is required, from %d to %d", WorkflowUnlimitedRuns, WorkflowMaxRunLimit)
	}
	if !validWorkflowRunBudgetVersion(in.ExpectedVersion) {
		return nil, workflowRequestError("expected_version must be %q or a version read from the usage", WorkflowUnsetRunBudgetVersion)
	}
	limit := *in.Limit
	body := map[string]any{"limit": strconv.FormatInt(limit, 10), "expected_version": in.ExpectedVersion}
	if in.Workflow != "" {
		body["workflow"] = in.Workflow
	}
	var wire struct {
		Workflow *string `json:"workflow"`
		Limit    *int64  `json:"limit"`
		Version  string  `json:"version"`
	}
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("budgets/set"), body, true, &wire); err != nil {
		return nil, err
	}
	if wire.Workflow == nil || *wire.Workflow != in.Workflow || wire.Limit == nil || *wire.Limit != limit || !workflowSHA256Re.MatchString(wire.Version) {
		return nil, errors.New("missing or invalid workflow run budget receipt")
	}
	return &WorkflowRunBudget{Workflow: in.Workflow, Limit: limit, Version: wire.Version}, nil
}
