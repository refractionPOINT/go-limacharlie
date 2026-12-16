package limacharlie

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Workflows (experimental) is a regional service that runs declarative
// automation. Each workflow is stored as two Hive records under the same name:
// its source, in the `workflow` hive, and its policy, in the `workflow_policy`
// hive. A workflow runs only while the policy's sha256 is the SHA-256 of the
// exact source bytes (see workflow_hive.go). This file wraps the runtime API
// under /v1/workflows/{oid}. Every route is served only in regions where
// Workflows are enabled; elsewhere the API answers 404.
//
// Workflow sources, inputs, mocks and outputs may hold sensitive values. The
// SDK never logs them, and its errors never quote them: an error from these
// calls carries only the API's error code or the name of the field that is
// wrong.

const (
	// WorkflowMaxSourceBytes bounds a workflow source (raw bytes), as the
	// workflow hive and the engine do.
	WorkflowMaxSourceBytes = 128 * 1024
	// WorkflowMaxInputsBytes bounds the JSON encoding of a run's inputs.
	WorkflowMaxInputsBytes = 64 * 1024
	// WorkflowMaxRequestBytes bounds a request body, as the API gateway does.
	WorkflowMaxRequestBytes = 1 << 20
	// workflowMaxShortString bounds names, idempotency keys, steps, states
	// and cursors (bytes), as the API gateway does.
	workflowMaxShortString = 128
	// workflowTimeout covers the gateway's 30 second RPC budget and its 5
	// second grace.
	workflowTimeout = 40 * time.Second
)

// The error codes the Workflows API answers with ({"error": <code>}).
const (
	WorkflowErrBadRequest  = "bad_request"
	WorkflowErrForbidden   = "forbidden"
	WorkflowErrNotFound    = "not_found"
	WorkflowErrConflict    = "conflict"
	WorkflowErrUnavailable = "unavailable"
	// WorkflowErrRunBudgetExceeded refuses a start (HTTP 409) because the
	// organization's or the workflow's monthly run limit is reached. No run
	// was created. Sending it again does not help until the limit is raised
	// or the month changes (see WorkflowGetUsage).
	WorkflowErrRunBudgetExceeded = "run_budget_exceeded"
)

// ErrWorkflowRequest is wrapped by every error the SDK raises before sending a
// Workflows request, because the request is not one the API would accept.
var ErrWorkflowRequest = errors.New("invalid workflow request")

var (
	// workflowNameRe is the slug a workflow's name (both hive records) must be.
	workflowNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	// workflowRunIDRe is a run id or approval id, as the API gateway checks it.
	workflowRunIDRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	// workflowSHA256Re is a SHA-256 digest in lowercase hex.
	workflowSHA256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func workflowRequestError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrWorkflowRequest, fmt.Sprintf(format, args...))
}

// WorkflowSourceSHA256 returns the lowercase hex SHA-256 of a workflow source:
// the value its workflow_policy record's sha256 must hold. It hashes the exact
// bytes given, so the final newline (or its absence) counts.
func WorkflowSourceSHA256(source []byte) string {
	sum := sha256.Sum256(source)
	return hex.EncodeToString(sum[:])
}

// ValidWorkflowName reports whether name can name a workflow (both hive
// records): ^[a-z][a-z0-9_-]{0,63}$.
func ValidWorkflowName(name string) bool {
	return workflowNameRe.MatchString(name)
}

// WorkflowErrorCode returns the Workflows API error code an error carries
// (one of the WorkflowErr* constants), or "" when the error is not such an
// answer (a transport failure, a timeout, a gateway error, a client-side
// refusal).
func WorkflowErrorCode(err error) string {
	var restErr RESTError
	if !errors.As(err, &restErr) {
		return ""
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(restErr.body), &body) != nil {
		return ""
	}
	switch body.Error {
	case WorkflowErrBadRequest, WorkflowErrForbidden, WorkflowErrNotFound, WorkflowErrConflict, WorkflowErrUnavailable, WorkflowErrRunBudgetExceeded:
		return body.Error
	}
	return ""
}

// IsWorkflowOutcomeUnknown reports whether a failed Workflows write (start,
// decision, cancel, recover, signal, reconcile, review, shared table row
// change, run limit, or a costly call: impact, connection check, read preview) may
// still have taken effect: the request was sent and no
// definitive refusal came back (a transport error, a timeout, a 5xx or an
// unreadable answer). The SDK never replays these writes. After a start, call
// WorkflowStartRun again with the SAME idempotency key: it returns the
// original receipt if the first one was accepted. After a decision, a
// cancel, a recovery, a signal or a reconciliation, read the run with
// WorkflowGetRun before deciding what to do; after a review write, list the
// reviews; after a row change, search the table; after a run limit, read the
// usage.
func IsWorkflowOutcomeUnknown(err error) bool {
	if err == nil || errors.Is(err, ErrWorkflowRequest) {
		return false
	}
	var restErr RESTError
	if errors.As(err, &restErr) {
		s := restErr.StatusCode()
		// Only explicit client refusals are conclusive: a proxy can time out
		// with a 408, and an unexpected 1xx or 3xx says nothing either way.
		// A 2xx never gets here: the client reports it as a success.
		return s < 400 || s == http.StatusRequestTimeout || s >= 500
	}
	return true
}

// WorkflowIssue is one problem found in a workflow source, a simulation, an
// import or a preflight. Path locates it (a JSON path in the source, or a
// record), Code is a stable machine-readable code and Message explains it.
type WorkflowIssue struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WorkflowValidation is the answer to WorkflowValidate.
type WorkflowValidation struct {
	// SHA256 is the digest of the source as sent: the value a policy
	// approving it must hold.
	SHA256 string `json:"sha256"`
	// Steps is the number of steps the source compiles to.
	Steps int `json:"steps"`
}

// WorkflowCatalogAction is one action a workflow step may `use`.
type WorkflowCatalogAction struct {
	Use string `json:"use"`
	// Kind is "control" (transform, wait, approval), "read" or "write". A
	// write is never retried after an ambiguous failure.
	Kind        string   `json:"kind"`
	Description string   `json:"description"`
	Fields      []string `json:"fields"`
}

// WorkflowCatalogConnector is one connector action a `connector` step may
// name (`action`), through a connection its policy declares.
type WorkflowCatalogConnector struct {
	// Action is the connector action, such as "slack.send_message".
	Action      string   `json:"action"`
	Description string   `json:"description"`
	Fields      []string `json:"fields"`
	// Write is true when the action changes something: it is never retried
	// after an ambiguous failure.
	Write bool `json:"write"`
	// Host is the host the action calls: the connection's host, which the
	// policy's http_hosts must also list.
	Host string `json:"host"`
	// Provider, Required, Kinds, Example and Setup describe how to set the
	// connector up. All are optional: empty from a service that predates
	// them. Example holds non-sensitive example field values only.
	Provider string         `json:"provider,omitempty"`
	Required []string       `json:"required,omitempty"`
	Kinds    []string       `json:"kinds,omitempty"`
	Example  map[string]any `json:"example,omitempty"`
	Setup    string         `json:"setup,omitempty"`
}

// WorkflowCatalogLimits are the language's bounds.
type WorkflowCatalogLimits struct {
	Steps       int `json:"steps"`
	SourceBytes int `json:"source_bytes"`
	InputsBytes int `json:"inputs_bytes"`
}

// WorkflowCatalog describes the workflow language the region's service runs.
type WorkflowCatalog struct {
	Schema  int                     `json:"schema"`
	Inputs  []string                `json:"inputs"`
	Actions []WorkflowCatalogAction `json:"actions"`
	Limits  WorkflowCatalogLimits   `json:"limits"`
	// Example is a complete workflow source, as JSON text.
	Example string `json:"example"`
	// Connectors lists the connector actions the service offers. Empty from a
	// service that predates connectors.
	Connectors []WorkflowCatalogConnector `json:"connectors,omitempty"`
	// Capabilities names the language features the service runs (the
	// WorkflowCapability* constants). Empty from a service that predates
	// them: check with HasCapability before using a feature.
	Capabilities []string `json:"capabilities,omitempty"`
}

// The language features a catalog can announce in Capabilities.
const (
	WorkflowCapabilityExpressions = "expressions"
	WorkflowCapabilityRevisions   = "revisions"
	WorkflowCapabilityTriggers    = "triggers"
	WorkflowCapabilityForeach     = "foreach"
	WorkflowCapabilitySubflow     = "subflow"
	WorkflowCapabilityOnError     = "on_error"
	WorkflowCapabilityHTTPOptions = "http_options"
	WorkflowCapabilityConnectors  = "connectors"
	// WorkflowCapabilityRunBudgets is run usage and limits (WorkflowGetUsage,
	// WorkflowSetRunBudget). Reading the catalog requires workflow.set, so a
	// caller that only reads usage should not depend on it: call
	// WorkflowGetUsage, which answers not_found where it is not served.
	WorkflowCapabilityRunBudgets = "run_budgets"
	// WorkflowCapabilityMultiOrg is multi-organization Workflows: the
	// `organization` step field, remote_workflow and for_each_org steps,
	// and the workflow_fleet and workflow_delegation hives.
	WorkflowCapabilityMultiOrg = "multi_org"
)

// HasCapability reports whether the region's service announced a language
// feature (a WorkflowCapability* constant).
func (c *WorkflowCatalog) HasCapability(name string) bool {
	if c == nil {
		return false
	}
	for _, have := range c.Capabilities {
		if have == name {
			return true
		}
	}
	return false
}

// WorkflowSimulateRequest is what WorkflowSimulate runs.
type WorkflowSimulateRequest struct {
	// Source is the workflow definition, as JSON text.
	Source string
	// Inputs are the run's inputs; nil sends {}.
	Inputs map[string]any
	// Mocks maps a step id to the output its action returns in the
	// simulation (an object), or, for an approval step, to
	// {"decision": "approve"} or {"decision": "deny"}. A step that would
	// reach out and has no mock blocks the simulation. A foreach step's
	// child actions are mocked per item as "<step>.<index>" (such as
	// "notify.0"), and a subflow step by its own step id. nil sends {}.
	Mocks map[string]any
}

// WorkflowSimulatedStep is one step of a simulation.
type WorkflowSimulatedStep struct {
	Step string `json:"step"`
	Use  string `json:"use"`
	// State is "mocked", "skipped", "completed", "blocked" or "denied".
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Output is the step's output, as JSON. It may hold sensitive values
	// from the inputs or mocks: never log it.
	Output json.RawMessage `json:"output,omitempty"`
}

// WorkflowSimulation is the answer to WorkflowSimulate. Nothing ran: no
// action, no secret, no wait, and no run was stored.
type WorkflowSimulation struct {
	// State is "completed", "blocked", "denied" or "invalid".
	State  string                  `json:"state"`
	SHA256 string                  `json:"sha256"`
	Steps  []WorkflowSimulatedStep `json:"steps"`
	Issues []WorkflowIssue         `json:"issues"`
}

// WithoutOutputs returns a copy of the simulation without any step output,
// safe to log or display where inputs and mocked values must not appear.
func (s WorkflowSimulation) WithoutOutputs() WorkflowSimulation {
	out := s
	out.Steps = make([]WorkflowSimulatedStep, len(s.Steps))
	for i, st := range s.Steps {
		st.Output = nil
		out.Steps[i] = st
	}
	return out
}

// WorkflowImportResult is the answer to WorkflowImportStory: a draft only.
// Nothing is stored, published or run.
type WorkflowImportResult struct {
	// Compatible is true when every part of the story has an equivalent in the
	// workflow language. Only then is Source set.
	Compatible bool `json:"compatible"`
	// Source is the draft workflow, as JSON text. Review it, then store it in
	// the workflow hive yourself; its policy is a separate, deliberate step.
	Source string          `json:"source,omitempty"`
	SHA256 string          `json:"sha256,omitempty"`
	Issues []WorkflowIssue `json:"issues"`
}

// WorkflowStartRunRequest starts a run.
type WorkflowStartRunRequest struct {
	// Workflow is the workflow's name.
	Workflow string
	// Inputs are the run's inputs (every input the workflow declares); nil
	// sends none.
	Inputs map[string]any
	// IdempotencyKey is required and chosen by the caller: it names this
	// start. Sending the same key again with the same workflow and inputs
	// returns the original receipt instead of starting a second run; with
	// anything else it is a conflict. At most 128 bytes, no control
	// characters.
	IdempotencyKey string
}

// WorkflowRunReceipt is the answer to a start, a decision or a cancel.
type WorkflowRunReceipt struct {
	RunID string `json:"run_id"`
	State string `json:"state"`
	// SHA256 is the digest of the source the run executes.
	SHA256 string `json:"sha256"`
}

// WorkflowListRunsOptions filters WorkflowListRuns. Filters combine: a run
// must match every one given.
type WorkflowListRunsOptions struct {
	// State keeps only runs in that state ("approval" lists pending
	// approvals). Empty lists every state.
	State string
	// Workflow keeps only runs of that workflow (its name). Empty lists
	// every workflow.
	Workflow string
	// Step keeps only runs whose current step has that id. Empty lists
	// every step.
	Step string
	// Cursor continues an earlier listing (WorkflowRunList.Cursor).
	Cursor string
}

// WorkflowRunSummary is one run of a listing.
type WorkflowRunSummary struct {
	RunID    string    `json:"run_id"`
	State    string    `json:"state"`
	Workflow string    `json:"workflow"`
	Created  time.Time `json:"created"`
}

// WorkflowRunList is a page of runs, newest first (at most 50).
type WorkflowRunList struct {
	Runs []WorkflowRunSummary `json:"runs"`
	// Cursor fetches the next page; empty on the last one.
	Cursor string `json:"cursor"`
}

// WorkflowRunEvent is one entry of a run's ordered history.
type WorkflowRunEvent struct {
	Seq    int64     `json:"seq"`
	Step   string    `json:"step,omitempty"`
	State  string    `json:"state"`
	Actor  string    `json:"actor,omitempty"`
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at"`
}

// WorkflowTraceStep is one step of a run's trace: metadata only. It never
// holds the step's values (inputs, outputs or the fields' contents).
type WorkflowTraceStep struct {
	Step  string `json:"step"`
	Use   string `json:"use"`
	State string `json:"state"`
	// Reason explains a skipped, blocked or failed step.
	Reason string `json:"reason,omitempty"`
	// DurationMS is how long the step took, when it ran.
	DurationMS *int64 `json:"duration_ms,omitempty"`
	// Fields names the output fields the step produced, without values.
	Fields []string `json:"fields,omitempty"`
}

// WorkflowRun is a run's status and history. It never holds the run's inputs
// or step outputs; only a pending prompt's fields, which the workflow chose
// to show the person it asks (WorkflowInspectRun is the only way to read
// run outputs).
type WorkflowRun struct {
	RunID    string `json:"run_id"`
	Workflow string `json:"workflow"`
	SHA256   string `json:"sha256"`
	State    string `json:"state"`
	// Step is the current step's id.
	Step    string     `json:"step"`
	Seq     int64      `json:"seq"`
	Reason  string     `json:"reason"`
	Created time.Time  `json:"created"`
	Due     *time.Time `json:"due,omitempty"`
	// ApprovalID is set while the run waits for an approval: send it with
	// WorkflowDecide.
	ApprovalID string `json:"approval_id,omitempty"`
	// NextAction is the action the approval guards.
	NextAction string `json:"next_action,omitempty"`
	// ApprovalsRequired and ApprovalsReceived are set while the run waits
	// on an approval step that needs more than one distinct approver.
	ApprovalsRequired *int `json:"approvals_required,omitempty"`
	ApprovalsReceived *int `json:"approvals_received,omitempty"`
	// SignalID is set while the run waits on a signal step: send it with
	// WorkflowSignalRun. The run's state stays "waiting".
	SignalID      string `json:"signal_id,omitempty"`
	PrivateAction string `json:"private_action,omitempty"`
	// SID is the sensor an approved isolation would act on.
	SID    any                `json:"sid,omitempty"`
	Events []WorkflowRunEvent `json:"events"`
	// Trace is the steps the run went through, in order, as metadata (no
	// values). Empty from a service that predates traces.
	Trace []WorkflowTraceStep `json:"trace,omitempty"`
	// Prompt is what the run, waiting on a person, asks them. Optional.
	Prompt *WorkflowRunPrompt `json:"prompt,omitempty"`
	// Usage is what the run's AI steps used. Optional.
	Usage *WorkflowRunUsage `json:"usage,omitempty"`
	// OrganizationScope is, while the run waits on the approval of an
	// organization-targeted step, exactly what that approval covers.
	// Multi-organization only; optional.
	OrganizationScope *WorkflowOrganizationScope `json:"organization_scope,omitempty"`
	// OrganizationRuns is the status of each organization a step targeted
	// (one entry per target of a for_each_org step). Multi-organization
	// only; optional.
	OrganizationRuns []WorkflowOrganizationRun `json:"organization_runs,omitempty"`
	// DelegatedFrom is set on a run in a target organization that another
	// organization's workflow started. Multi-organization only; optional.
	DelegatedFrom *WorkflowDelegatedFrom `json:"delegated_from,omitempty"`
}

// WorkflowReplayRequest replays a stored run offline (WorkflowReplayRun).
type WorkflowReplayRequest struct {
	// Source supplies the exact approved bytes for a run without a source
	// snapshot. The service refuses a different digest.
	Source *string
}

// WorkflowDecisionRequest approves or denies a run's pending approval.
type WorkflowDecisionRequest struct {
	// Step is the approval step's id (WorkflowRun.Step).
	Step string
	// ApprovalID is WorkflowRun.ApprovalID. It is single use.
	ApprovalID string
	// Decision is "approve" or "deny".
	Decision string
}

// workflowShortString checks a field the gateway bounds to 128 bytes without
// control or format characters. The value is never quoted in the error.
func workflowShortString(field, v string) error {
	if v == "" || len(v) > workflowMaxShortString || !utf8.ValidString(v) {
		return workflowRequestError("%s must be a non-empty string of at most %d bytes", field, workflowMaxShortString)
	}
	for _, r := range v {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return workflowRequestError("%s must not contain control or format characters", field)
		}
	}
	return nil
}

func workflowLongString(field, v string) error {
	if strings.TrimSpace(v) == "" {
		return workflowRequestError("%s is required", field)
	}
	if !utf8.ValidString(v) {
		return workflowRequestError("%s is not valid UTF-8", field)
	}
	return nil
}

func workflowRunPath(oid, runID string) (string, error) {
	if runID == "." || runID == ".." || !workflowRunIDRe.MatchString(runID) {
		return "", workflowRequestError("invalid run id")
	}
	return fmt.Sprintf("workflows/%s/runs/%s", oid, url.PathEscape(runID)), nil
}

// workflowCall sends one Workflows request. body nil sends no body (GET). A
// read may be retried by the client like any other read; a write is never
// replayed after an ambiguous failure.
func (org *Organization) workflowCall(ctx context.Context, method, path string, body any, write bool, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	req := makeDefaultRequest(out).withTimeout(workflowTimeout)
	if body != nil {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(body); err != nil {
			return workflowRequestError("the request cannot be encoded as JSON")
		}
		raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
		if len(raw) > WorkflowMaxRequestBytes {
			return workflowRequestError("the request is %d bytes, over the %d maximum", len(raw), WorkflowMaxRequestBytes)
		}
		req = req.withRawBody(raw, "application/json")
	}
	if write {
		req = req.withoutAmbiguousRetry()
	}
	if err := org.client.reliableRequest(ctx, method, path, req); err != nil {
		// A proxy can echo inputs in its HTTP error, even when the regional
		// service never does. Retain only classified codes and the HTTP status.
		var rest RESTError
		if errors.As(err, &rest) {
			code := WorkflowErrorCode(err)
			rest.s = fmt.Sprintf("workflow request failed (HTTP %d)", rest.status)
			rest.body = ""
			if code != "" {
				rest.s += ": " + code
				rest.body = `{"error":"` + code + `"}`
			}
			return rest
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("workflow request failed without a valid response")
	}
	if receipt, ok := out.(*WorkflowRunReceipt); ok {
		if !workflowRunIDRe.MatchString(receipt.RunID) || receipt.RunID == "." || receipt.RunID == ".." || receipt.State == "" || !workflowSHA256Re.MatchString(receipt.SHA256) {
			return errors.New("missing or invalid workflow run receipt")
		}
	}
	return nil
}

func (org *Organization) workflowPath(sub string) string {
	return fmt.Sprintf("workflows/%s/%s", org.GetOID(), sub)
}

// workflowCheckDigest refuses an answer whose digest is not the one of the
// source it describes: what was checked must be exactly what will be stored.
func workflowCheckDigest(source, digest string) error {
	if digest != WorkflowSourceSHA256([]byte(source)) {
		return fmt.Errorf("the workflows service answered with a digest that does not match the source")
	}
	return nil
}

// WorkflowCatalog describes the actions, input types, limits and an example of
// the workflow language served in the org's region. Requires workflow.set.
func (org *Organization) WorkflowCatalog(ctx context.Context) (*WorkflowCatalog, error) {
	var out WorkflowCatalog
	if err := org.workflowCall(ctx, http.MethodGet, org.workflowPath("catalog"), nil, false, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowValidate compiles a workflow source without storing or running it,
// and returns its digest and step count. A source the engine refuses is an
// error with code bad_request. Requires workflow.set.
func (org *Organization) WorkflowValidate(ctx context.Context, source string) (*WorkflowValidation, error) {
	if err := workflowLongString("source", source); err != nil {
		return nil, err
	}
	var out WorkflowValidation
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("validate"), map[string]any{"source": source}, false, &out); err != nil {
		return nil, err
	}
	if err := workflowCheckDigest(source, out.SHA256); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowSimulate runs a workflow source against inputs and mocked step
// outputs. Nothing reaches out: no action, no secret, no wait, and no run is
// stored. A source that does not compile answers State "invalid" with Issues
// (not an error). Requires workflow.set.
func (org *Organization) WorkflowSimulate(ctx context.Context, in WorkflowSimulateRequest) (*WorkflowSimulation, error) {
	if err := workflowLongString("source", in.Source); err != nil {
		return nil, err
	}
	body := map[string]any{"source": in.Source, "inputs": map[string]any{}, "mocks": map[string]any{}}
	if in.Inputs != nil {
		body["inputs"] = in.Inputs
	}
	if in.Mocks != nil {
		body["mocks"] = in.Mocks
	}
	var out WorkflowSimulation
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("simulate"), body, false, &out); err != nil {
		return nil, err
	}
	if err := workflowCheckDigest(in.Source, out.SHA256); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowImportStory converts an exported automation story (its raw JSON
// export) into a draft workflow source. The result is a draft: nothing is
// stored, published or run. A story with any step that has no equivalent
// answers Compatible false with Issues and no Source (not an error). Requires
// workflow.set.
func (org *Organization) WorkflowImportStory(ctx context.Context, story []byte) (*WorkflowImportResult, error) {
	if err := workflowLongString("story", string(story)); err != nil {
		return nil, err
	}
	var out WorkflowImportResult
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("import/tines"), map[string]any{"story": string(story)}, false, &out); err != nil {
		return nil, err
	}
	if !out.Compatible {
		// Never hand back a partial conversion as something to store.
		out.Source = ""
		out.SHA256 = ""
	} else if out.Source == "" {
		return nil, errors.New("compatible story has no workflow source")
	} else if err := workflowCheckDigest(out.Source, out.SHA256); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowStartRun starts a run of a stored, approved workflow. Requires
// workflow.exec, and the workflow's policy must allow manual starts.
//
// The SDK never retries a start with an uncertain outcome. When the outcome is unknown
// (IsWorkflowOutcomeUnknown), call it again with the same IdempotencyKey: an
// accepted start returns its receipt, never a second run.
func (org *Organization) WorkflowStartRun(ctx context.Context, in WorkflowStartRunRequest) (*WorkflowRunReceipt, error) {
	if !ValidWorkflowName(in.Workflow) {
		return nil, workflowRequestError("workflow must be a workflow name matching %s", workflowNameRe.String())
	}
	if err := workflowShortString("idempotency_key", in.IdempotencyKey); err != nil {
		return nil, err
	}
	body := map[string]any{"workflow": in.Workflow, "idempotency_key": in.IdempotencyKey}
	if in.Inputs != nil {
		raw, err := json.Marshal(in.Inputs)
		if err != nil {
			return nil, workflowRequestError("inputs cannot be encoded as JSON")
		}
		if len(raw) > WorkflowMaxInputsBytes {
			return nil, workflowRequestError("inputs are %d bytes, over the %d maximum", len(raw), WorkflowMaxInputsBytes)
		}
		body["inputs"] = json.RawMessage(raw)
	}
	var out WorkflowRunReceipt
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("runs"), body, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowListRuns lists the org's recent runs, newest first, 50 per page,
// optionally filtered by state, workflow and current step. Requires
// workflow.run.get.
func (org *Organization) WorkflowListRuns(ctx context.Context, opts WorkflowListRunsOptions) (*WorkflowRunList, error) {
	body := map[string]any{}
	if opts.State != "" {
		if err := workflowShortString("state", opts.State); err != nil {
			return nil, err
		}
		body["state"] = opts.State
	}
	if opts.Workflow != "" {
		if !ValidWorkflowName(opts.Workflow) {
			return nil, workflowRequestError("workflow must be a workflow name matching %s", workflowNameRe.String())
		}
		body["workflow"] = opts.Workflow
	}
	if opts.Step != "" {
		if err := workflowShortString("step", opts.Step); err != nil {
			return nil, err
		}
		body["step"] = opts.Step
	}
	if opts.Cursor != "" {
		if err := workflowShortString("cursor", opts.Cursor); err != nil {
			return nil, err
		}
		body["cursor"] = opts.Cursor
	}
	var out WorkflowRunList
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("runs/search"), body, false, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowGetRun returns a run's status, its pending approval if any, and its
// ordered history. Requires workflow.run.get.
func (org *Organization) WorkflowGetRun(ctx context.Context, runID string) (*WorkflowRun, error) {
	path, err := workflowRunPath(org.GetOID(), runID)
	if err != nil {
		return nil, err
	}
	var out WorkflowRun
	if err := org.workflowCall(ctx, http.MethodGet, path, nil, false, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowReplayRun shows committed decisions on the original plan without
// evaluating private inputs or calling external services. It requires
// workflow.run.get and workflow.set. Use WorkflowSimulate for custom mocks.
func (org *Organization) WorkflowReplayRun(ctx context.Context, runID string, in WorkflowReplayRequest) (*WorkflowSimulation, error) {
	path, err := workflowRunPath(org.GetOID(), runID)
	if err != nil {
		return nil, err
	}
	body := map[string]any{}
	if in.Source != nil {
		if err := workflowLongString("source", *in.Source); err != nil {
			return nil, err
		}
		body["source"] = *in.Source
	}
	var out WorkflowSimulation
	if err := org.workflowCall(ctx, http.MethodPost, path+"/replay", body, false, &out); err != nil {
		return nil, err
	}
	if in.Source != nil {
		if err := workflowCheckDigest(*in.Source, out.SHA256); err != nil {
			return nil, err
		}
	} else if !workflowSHA256Re.MatchString(out.SHA256) {
		return nil, errors.New("the workflows service answered without the digest of the replayed plan")
	}
	return &out, nil
}

// WorkflowDecide approves or denies a run's pending approval. Requires
// workflow.approve and workflow.run.get. A stale approval (already decided,
// expired, or for another step) is a conflict. If the
// outcome is unknown, read the run.
func (org *Organization) WorkflowDecide(ctx context.Context, runID string, in WorkflowDecisionRequest) (*WorkflowRunReceipt, error) {
	path, err := workflowRunPath(org.GetOID(), runID)
	if err != nil {
		return nil, err
	}
	if err := workflowShortString("step", in.Step); err != nil {
		return nil, err
	}
	if in.ApprovalID == "." || in.ApprovalID == ".." || !workflowRunIDRe.MatchString(in.ApprovalID) {
		return nil, workflowRequestError("invalid approval_id")
	}
	if in.Decision != "approve" && in.Decision != "deny" {
		return nil, workflowRequestError("decision must be approve or deny")
	}
	body := map[string]any{"step": in.Step, "approval_id": in.ApprovalID, "decision": in.Decision}
	var out WorkflowRunReceipt
	if err := org.workflowCall(ctx, http.MethodPost, path+"/decision", body, true, &out); err != nil {
		return nil, err
	}
	if out.RunID != runID {
		return nil, errors.New("receipt identifies a different workflow run")
	}
	return &out, nil
}

// WorkflowCancelRun cancels a run. Requires workflow.cancel. A write already
// dispatched cannot be recalled; the run then ends in `unknown`. If the
// outcome is unknown, read the run before taking further action.
func (org *Organization) WorkflowCancelRun(ctx context.Context, runID string) (*WorkflowRunReceipt, error) {
	path, err := workflowRunPath(org.GetOID(), runID)
	if err != nil {
		return nil, err
	}
	var out WorkflowRunReceipt
	if err := org.workflowCall(ctx, http.MethodPost, path+"/cancel", map[string]any{}, true, &out); err != nil {
		return nil, err
	}
	if out.RunID != runID {
		return nil, errors.New("receipt identifies a different workflow run")
	}
	return &out, nil
}
