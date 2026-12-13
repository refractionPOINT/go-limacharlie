package limacharlie

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The Workflows studio operations: recovering a failed run, signalling a run
// that waits for an event, simulating a draft against a batch of sample
// inputs, summarizing recent runs, discussing a revision in a review, and
// checking a connection a policy grants. Like the rest of the Workflows API
// they are served only where Workflows are enabled, and every answer is
// metadata: no inputs, mocks, step arguments, outputs or credentials ever come
// back. Check WorkflowCatalog.HasCapability for the matching
// WorkflowCapability* constant before relying on one: a service that predates
// it answers not_found.
//
// Retries: WorkflowOperations and WorkflowListReviews are reads, re-sent by
// the client like any read. Every other call here is sent once and never
// replayed after an ambiguous failure, including WorkflowImpact and
// WorkflowCheckConnection, which change nothing but are costly (they count
// against the org's run quota). Use IsWorkflowOutcomeUnknown on their errors.

// The studio features a catalog can announce in Capabilities.
const (
	WorkflowCapabilityImpact          = "impact"
	WorkflowCapabilityOperations      = "operations"
	WorkflowCapabilityReviews         = "reviews"
	WorkflowCapabilityRecovery        = "recovery"
	WorkflowCapabilitySignals         = "signals"
	WorkflowCapabilityTables          = "tables"
	WorkflowCapabilityApprovalQuorum  = "approval_quorum"
	WorkflowCapabilitySettled         = "settled"
	WorkflowCapabilityConnectionCheck = "connection_check"
)

const (
	// WorkflowMaxImpactSamples bounds the sample inputs of one WorkflowImpact.
	WorkflowMaxImpactSamples = 32
	// WorkflowMaxReviewMessage bounds a review comment, in UTF-8 bytes.
	WorkflowMaxReviewMessage = 2 << 10
)

// The windows WorkflowOperations summarizes.
const (
	WorkflowWindow1h  = "1h"
	WorkflowWindow24h = "24h"
	WorkflowWindow7d  = "7d"
	WorkflowWindow30d = "30d"
)

// The answers of WorkflowCheckConnection.
const (
	WorkflowConnectionOK          = "ok"
	WorkflowConnectionUnsupported = "unsupported"
	WorkflowConnectionDenied      = "denied"
	WorkflowConnectionUnavailable = "unavailable"
)

func validWorkflowWindow(w string) bool {
	switch w {
	case WorkflowWindow1h, WorkflowWindow24h, WorkflowWindow7d, WorkflowWindow30d:
		return true
	}
	return false
}

// workflowID checks an id field (signal id, review thread) as the gateway
// does. The value is never quoted in the error.
func workflowID(field, v string) error {
	if v == "." || v == ".." || !workflowRunIDRe.MatchString(v) {
		return workflowRequestError("%s must be an id of 1 to 128 letters, digits or ._:-", field)
	}
	return nil
}

func workflowNameField(field, v string) error {
	if !ValidWorkflowName(v) {
		return workflowRequestError("%s must be a workflow name matching %s", field, workflowNameRe.String())
	}
	return nil
}

func workflowDigestField(field, v string) error {
	if !workflowSHA256Re.MatchString(v) {
		return workflowRequestError("%s must be 64 lowercase hex characters", field)
	}
	return nil
}

// workflowMessage checks a review comment: non-empty, at most
// WorkflowMaxReviewMessage bytes, newlines and tabs allowed.
func workflowMessage(v string) error {
	if strings.TrimSpace(v) == "" || len(v) > WorkflowMaxReviewMessage || !utf8.ValidString(v) {
		return workflowRequestError("message must be a non-empty string of at most %d bytes", WorkflowMaxReviewMessage)
	}
	for _, r := range v {
		if r == '\n' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return workflowRequestError("message must not contain control characters other than newlines and tabs")
		}
	}
	return nil
}

// workflowCheckReceipt refuses a receipt for another run.
func workflowCheckReceipt(runID string, out *WorkflowRunReceipt) error {
	if out.RunID != runID {
		return errors.New("receipt identifies a different workflow run")
	}
	return nil
}

// WorkflowRecoverRequest resumes a failed run at its failed step.
type WorkflowRecoverRequest struct {
	// Step is the failed step's id (WorkflowRun.Step).
	Step string
	// ExpectedSeq is the run's current WorkflowRun.Seq. The service refuses
	// the recovery (conflict) when the run moved on since it was read.
	ExpectedSeq int64
}

// WorkflowRecoverRun resumes a failed run from its failed step. Only a read
// or transform step that failed under the run's pinned policy can be
// recovered; a write, an unknown outcome and an expired run are refused.
// Requires workflow.run.get, workflow.exec and workflow.approve, and counts
// against the run quota. Sent once: if the outcome is unknown, read the run.
func (org *Organization) WorkflowRecoverRun(ctx context.Context, runID string, in WorkflowRecoverRequest) (*WorkflowRunReceipt, error) {
	path, err := workflowRunPath(org.GetOID(), runID)
	if err != nil {
		return nil, err
	}
	if err := workflowShortString("step", in.Step); err != nil {
		return nil, err
	}
	if in.ExpectedSeq < 1 {
		return nil, workflowRequestError("expected_seq must be the run's current seq, a positive number")
	}
	body := map[string]any{"step": in.Step, "expected_seq": strconv.FormatInt(in.ExpectedSeq, 10)}
	var out WorkflowRunReceipt
	if err := org.workflowCall(ctx, http.MethodPost, path+"/recover", body, true, &out); err != nil {
		return nil, err
	}
	if err := workflowCheckReceipt(runID, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowSignalRequest delivers data to a run waiting on a signal step.
type WorkflowSignalRequest struct {
	// Step is the waiting signal step's id (WorkflowRun.Step).
	Step string
	// SignalID is WorkflowRun.SignalID, set while the run waits.
	SignalID string
	// Data becomes the signal step's output. Required (an empty map sends
	// {}). Treat it as sensitive: it is never echoed back.
	Data map[string]any
}

// WorkflowSignalRun delivers data to a run waiting on a signal step. A signal
// never fulfils an approval. Requires workflow.run.get and workflow.exec, and
// counts against the run quota. Sent once: if the outcome is unknown, read
// the run (WorkflowRun.SignalID is cleared once the signal was taken).
func (org *Organization) WorkflowSignalRun(ctx context.Context, runID string, in WorkflowSignalRequest) (*WorkflowRunReceipt, error) {
	path, err := workflowRunPath(org.GetOID(), runID)
	if err != nil {
		return nil, err
	}
	if err := workflowShortString("step", in.Step); err != nil {
		return nil, err
	}
	if err := workflowID("signal_id", in.SignalID); err != nil {
		return nil, err
	}
	if in.Data == nil {
		return nil, workflowRequestError("data is required (an object)")
	}
	raw, err := json.Marshal(in.Data)
	if err != nil {
		return nil, workflowRequestError("data cannot be encoded as JSON")
	}
	if len(raw) > WorkflowMaxInputsBytes {
		return nil, workflowRequestError("data is %d bytes, over the %d maximum", len(raw), WorkflowMaxInputsBytes)
	}
	body := map[string]any{"step": in.Step, "signal_id": in.SignalID, "data": json.RawMessage(raw)}
	var out WorkflowRunReceipt
	if err := org.workflowCall(ctx, http.MethodPost, path+"/signal", body, true, &out); err != nil {
		return nil, err
	}
	if err := workflowCheckReceipt(runID, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowImpactRequest simulates one source against a batch of sample inputs.
type WorkflowImpactRequest struct {
	// Source is the workflow definition, as JSON text.
	Source string
	// Mocks, as for WorkflowSimulate, apply to every sample. nil sends none.
	Mocks map[string]any
	// Samples are 1 to WorkflowMaxImpactSamples input objects. The SDK keys
	// them by their index ("0", "1", ...): WorkflowImpactResult.ID is that
	// index, so map results back with WorkflowImpactResult.SampleIndex. Build
	// them locally (for example from detections read through the API with
	// your own permissions): the service fetches nothing.
	Samples []map[string]any
}

// WorkflowImpactBranches counts a branch step's routes.
type WorkflowImpactBranches struct {
	Yes int `json:"yes"`
	No  int `json:"no"`
}

// WorkflowImpactStep counts what one step did across the samples.
type WorkflowImpactStep struct {
	Step string `json:"step"`
	Use  string `json:"use"`
	// Visited counts the samples that reached the step. An action counts as
	// visited when it was attempted, including the first blocked step.
	Visited int `json:"visited"`
	Skipped int `json:"skipped"`
	Blocked int `json:"blocked"`
	// Branches is set on a branch step.
	Branches *WorkflowImpactBranches `json:"branches,omitempty"`
}

// WorkflowImpactResult is one sample's outcome: state, reason and the step it
// stopped at. Never its inputs or outputs.
type WorkflowImpactResult struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Step   string `json:"step,omitempty"`
}

// SampleIndex is the index, in WorkflowImpactRequest.Samples, of the sample
// this result is for.
func (r WorkflowImpactResult) SampleIndex() int {
	i, err := strconv.Atoi(r.ID)
	if err != nil {
		return -1
	}
	return i
}

// WorkflowImpact is the answer to WorkflowImpact: counts and states only.
// Nothing ran and nothing was stored.
type WorkflowImpact struct {
	SHA256 string `json:"sha256"`
	Total  int    `json:"total"`
	// States counts the samples by final state ("completed", "blocked", ...).
	States  map[string]int         `json:"states"`
	Steps   []WorkflowImpactStep   `json:"steps"`
	Results []WorkflowImpactResult `json:"results"`
}

// WorkflowImpact simulates a source against up to 32 sample inputs at once and
// returns counts per state and per step. Side-effect free: no action runs,
// nothing is written and no external service is called. Requires
// workflow.set and counts against the run quota, so it is never re-sent on
// an ambiguous failure.
func (org *Organization) WorkflowImpact(ctx context.Context, in WorkflowImpactRequest) (*WorkflowImpact, error) {
	if err := workflowLongString("source", in.Source); err != nil {
		return nil, err
	}
	if len(in.Samples) == 0 || len(in.Samples) > WorkflowMaxImpactSamples {
		return nil, workflowRequestError("samples must hold 1 to %d inputs", WorkflowMaxImpactSamples)
	}
	samples := make(map[string]any, len(in.Samples))
	for i, s := range in.Samples {
		if s == nil {
			return nil, workflowRequestError("sample %d is not an object", i)
		}
		samples[strconv.Itoa(i)] = s
	}
	body := map[string]any{"source": in.Source, "samples": samples}
	if in.Mocks != nil {
		body["mocks"] = in.Mocks
	}
	var out WorkflowImpact
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("impact"), body, true, &out); err != nil {
		return nil, err
	}
	if err := workflowCheckDigest(in.Source, out.SHA256); err != nil {
		return nil, err
	}
	for _, r := range out.Results {
		if i := r.SampleIndex(); i < 0 || i >= len(in.Samples) || strconv.Itoa(i) != r.ID {
			return nil, errors.New("the workflows service answered with a result for a sample that was not sent")
		}
	}
	return &out, nil
}

// WorkflowOperationsRequest selects the runs WorkflowOperations summarizes.
type WorkflowOperationsRequest struct {
	// Workflow keeps only that workflow's runs. Empty summarizes every
	// workflow.
	Workflow string
	// Window is one of the WorkflowWindow* constants; empty means 24h.
	Window string
}

// WorkflowOperationsSummary is one workflow's runs in the window.
type WorkflowOperationsSummary struct {
	Workflow string         `json:"workflow"`
	Total    int            `json:"total"`
	States   map[string]int `json:"states"`
	LastRun  time.Time      `json:"last_run"`
	// P50MS and P95MS are run durations, when the service has them.
	P50MS *float64 `json:"p50_ms,omitempty"`
	P95MS *float64 `json:"p95_ms,omitempty"`
}

var errWorkflowWindowMismatch = errors.New("the workflows service returned a different operations window")

// WorkflowOperations counts recent runs by workflow and state.
type WorkflowOperations struct {
	Window string    `json:"window"`
	AsOf   time.Time `json:"as_of"`
	// Partial is true when the window held more runs than the service
	// counts (the 5,000 most recent): the counts are then lower bounds.
	Partial   bool                        `json:"partial"`
	Total     int                         `json:"total"`
	Workflows []WorkflowOperationsSummary `json:"workflows"`
	States    map[string]int              `json:"states"`
}

// Workflow returns the summary of one workflow, or nil when it had no run in
// the window.
func (o *WorkflowOperations) Workflow(name string) *WorkflowOperationsSummary {
	if o == nil {
		return nil
	}
	for i := range o.Workflows {
		if o.Workflows[i].Workflow == name {
			return &o.Workflows[i]
		}
	}
	return nil
}

// WorkflowOperations counts the org's recent runs by workflow and state over
// a window, with no run payload. Requires workflow.run.get. A read: retried
// like any other.
func (org *Organization) WorkflowOperations(ctx context.Context, in WorkflowOperationsRequest) (*WorkflowOperations, error) {
	body := map[string]any{}
	if in.Workflow != "" {
		if err := workflowNameField("workflow", in.Workflow); err != nil {
			return nil, err
		}
		body["workflow"] = in.Workflow
	}
	if in.Window != "" {
		if !validWorkflowWindow(in.Window) {
			return nil, workflowRequestError("window must be 1h, 24h, 7d or 30d")
		}
		body["window"] = in.Window
	}
	var out WorkflowOperations
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("operations"), body, false, &out); err != nil {
		return nil, err
	}
	if in.Window != "" && out.Window != in.Window {
		return nil, errWorkflowWindowMismatch
	}
	if !validWorkflowWindow(out.Window) {
		return nil, errors.New("the workflows service answered with an unknown window")
	}
	return &out, nil
}

// The actions of WorkflowAddReview.
const (
	WorkflowReviewRequest  = "request"
	WorkflowReviewComment  = "comment"
	WorkflowReviewResolve  = "resolve"
	WorkflowReviewWithdraw = "withdraw"
)

// The decisions of WorkflowDecideReview.
const (
	WorkflowReviewApprove = "approve"
	WorkflowReviewChanges = "changes"
)

// WorkflowReviewEvent is one entry of a revision's review discussion.
type WorkflowReviewEvent struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	// Message is the comment, if any. Comments must never hold secrets.
	Message string `json:"message,omitempty"`
	Thread  string `json:"thread,omitempty"`
}

// WorkflowReviews is a revision's review discussion, oldest first.
type WorkflowReviews struct {
	Events []WorkflowReviewEvent `json:"events"`
	// Partial is true when the service returned only part of the history.
	Partial bool `json:"partial"`
}

// WorkflowReviewRef names the revision a review is about.
type WorkflowReviewRef struct {
	Workflow string
	// SHA256 is the digest of the revision under review.
	SHA256 string
}

func (r WorkflowReviewRef) body() (map[string]any, error) {
	if err := workflowNameField("workflow", r.Workflow); err != nil {
		return nil, err
	}
	if err := workflowDigestField("sha256", r.SHA256); err != nil {
		return nil, err
	}
	return map[string]any{"workflow": r.Workflow, "sha256": r.SHA256}, nil
}

// WorkflowListReviews returns the review discussion of one revision.
// Requires workflow.get. A read: retried like any other.
func (org *Organization) WorkflowListReviews(ctx context.Context, ref WorkflowReviewRef) (*WorkflowReviews, error) {
	body, err := ref.body()
	if err != nil {
		return nil, err
	}
	var out WorkflowReviews
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("reviews/search"), body, false, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowAddReviewRequest requests, comments on, resolves or withdraws a
// review.
type WorkflowAddReviewRequest struct {
	WorkflowReviewRef
	// Action is one of the WorkflowReview* actions.
	Action string
	// Message is optional, at most WorkflowMaxReviewMessage bytes. Never put
	// secrets in it.
	Message string
	// Thread answers an earlier event (its ID). Optional.
	Thread string
}

// WorkflowAddReview adds to a revision's review discussion. Discussion only:
// it never changes a workflow or a policy. Requires workflow.get and
// workflow.set. Sent once: if the outcome is unknown, list the reviews.
func (org *Organization) WorkflowAddReview(ctx context.Context, in WorkflowAddReviewRequest) (*WorkflowReviews, error) {
	body, err := in.body()
	if err != nil {
		return nil, err
	}
	switch in.Action {
	case WorkflowReviewRequest, WorkflowReviewComment, WorkflowReviewResolve, WorkflowReviewWithdraw:
	default:
		return nil, workflowRequestError("action must be request, comment, resolve or withdraw")
	}
	body["action"] = in.Action
	if in.Message != "" {
		if err := workflowMessage(in.Message); err != nil {
			return nil, err
		}
		body["message"] = in.Message
	}
	if in.Thread != "" {
		if err := workflowID("thread", in.Thread); err != nil {
			return nil, err
		}
		body["thread"] = in.Thread
	}
	var out WorkflowReviews
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("reviews"), body, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowDecideReviewRequest approves a revision or asks for changes.
type WorkflowDecideReviewRequest struct {
	WorkflowReviewRef
	// Decision is WorkflowReviewApprove or WorkflowReviewChanges.
	Decision string
	// Message is optional, as for WorkflowAddReviewRequest.
	Message string
}

// WorkflowDecideReview records a reviewer's decision on a revision. It never
// writes a policy: approving a review is not approving the digest. Approve
// the digest separately with WorkflowPutPolicy (or a fleet promotion). The
// requester cannot approve their own review. Requires workflow.get and
// workflow_policy.set. Sent once: if the outcome is unknown, list the reviews.
func (org *Organization) WorkflowDecideReview(ctx context.Context, in WorkflowDecideReviewRequest) (*WorkflowReviews, error) {
	body, err := in.body()
	if err != nil {
		return nil, err
	}
	if in.Decision != WorkflowReviewApprove && in.Decision != WorkflowReviewChanges {
		return nil, workflowRequestError("decision must be approve or changes")
	}
	body["decision"] = in.Decision
	if in.Message != "" {
		if err := workflowMessage(in.Message); err != nil {
			return nil, err
		}
		body["message"] = in.Message
	}
	var out WorkflowReviews
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("reviews/decide"), body, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowCheckConnectionRequest names a connection a workflow's approved
// policy grants, and the connector action to check it with.
type WorkflowCheckConnectionRequest struct {
	Workflow   string
	Connection string
	// Action is the connector action whose provider's fixed read-only check
	// runs (such as "slack.send_message": its provider is checked, nothing is
	// sent).
	Action string
}

// WorkflowCheckConnection runs the provider's fixed read-only check through
// a connection the workflow's approved policy already grants, and returns one
// of the WorkflowConnection* statuses. No URL, header or credential can be
// supplied, and none comes back. Requires workflow_policy.get,
// workflow_policy.set and secret.get, and counts against the run quota, so it
// is never re-sent on an ambiguous failure.
func (org *Organization) WorkflowCheckConnection(ctx context.Context, in WorkflowCheckConnectionRequest) (string, error) {
	if err := workflowNameField("workflow", in.Workflow); err != nil {
		return "", err
	}
	if err := workflowShortString("connection", in.Connection); err != nil {
		return "", err
	}
	if err := workflowShortString("action", in.Action); err != nil {
		return "", err
	}
	body := map[string]any{"workflow": in.Workflow, "connection": in.Connection, "action": in.Action}
	var out struct {
		Status string `json:"status"`
	}
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("connections/check"), body, true, &out); err != nil {
		return "", err
	}
	switch out.Status {
	case WorkflowConnectionOK, WorkflowConnectionUnsupported, WorkflowConnectionDenied, WorkflowConnectionUnavailable:
		return out.Status, nil
	}
	return "", errors.New("the workflows service answered with an unknown connection status")
}
