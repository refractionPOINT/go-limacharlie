package limacharlie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"
)

// Inspection, previews, shared table records, reconciliation and monitors
// (experimental). Every route is POST /v1/workflows/{oid}/..., served only
// where Workflows are enabled and only by a service that announces the
// matching capability (check WorkflowCatalog.HasCapability first: an older
// service answers not_found).
//
// Field values (WorkflowFields, WorkflowRecordValue) are what a run or a
// connector produced and may be sensitive, and so are the values a caller
// sends (WorkflowChangeRecordRequest.Value, WorkflowPreviewRequest.Inputs,
// typed WorkflowRecordValue and WorkflowInputValues). Their String and
// GoString methods never print a value, so formatting them, or a request
// holding them, with %v, %+v or %#v (in a log line, say) shows only how many
// there are. The SDK's errors never quote them either.
//
// Retries: WorkflowInspectRun, WorkflowSearchRecords and WorkflowListMonitors
// are reads, re-sent like any read. WorkflowPreviewRead, WorkflowChangeRecord
// and WorkflowReconcileRun are sent once and never replayed: use
// IsWorkflowOutcomeUnknown on their errors.

// The catalog capabilities of these features.
const (
	WorkflowCapabilityContextualLaunch  = "contextual_launch"
	WorkflowCapabilityInspection        = "inspection"
	WorkflowCapabilityPreviewRead       = "preview_read"
	WorkflowCapabilityRecords           = "records"
	WorkflowCapabilityGovernance        = "governance"
	WorkflowCapabilityMonitoring        = "monitoring"
	WorkflowCapabilitySharedConnections = "shared_connections"
	WorkflowCapabilityTeamLibrary       = "team_library"
	WorkflowCapabilityPrivateActions    = "private_actions"
	WorkflowCapabilityRequests          = "requests"
	WorkflowCapabilityAIAnswers         = "ai_answers"
	WorkflowCapabilityHistory           = "history"
)

const (
	// WorkflowMaxRecordKeyBytes bounds a shared table row's key.
	WorkflowMaxRecordKeyBytes = 512
	// WorkflowMaxRecordsPage is the most rows WorkflowSearchRecords returns
	// per page.
	WorkflowMaxRecordsPage = 50
	// WorkflowMaxMonitorAlerts is the most alerts WorkflowListMonitors
	// returns.
	WorkflowMaxMonitorAlerts = 100
)

// The environments of WorkflowPreviewRead.
const (
	WorkflowEnvironmentLive = "live"
	WorkflowEnvironmentTest = "test"
)

// The actions of WorkflowChangeRecord.
const (
	WorkflowRecordPut    = "put"
	WorkflowRecordDelete = "delete"
)

// The outcomes of WorkflowReconcileRun.
const (
	WorkflowReconcileApplied    = "applied"
	WorkflowReconcileNotApplied = "not_applied"
)

// WorkflowFields maps a field path (ValidWorkflowFieldPath) to a scalar
// value: a string, a bool, a json.Number or nil. A field the service did
// not return is absent: never assume every field asked for is there.
// Formatting it never prints a value.
type WorkflowFields map[string]any

// String names how many fields there are, never their values.
func (f WorkflowFields) String() string { return fmt.Sprintf("WorkflowFields(%d redacted)", len(f)) }

// GoString is String, so %#v redacts too.
func (f WorkflowFields) GoString() string { return f.String() }

// UnmarshalJSON reads a field map strictly: keys field paths, values
// scalars (numbers as json.Number). Errors never quote a value.
func (f *WorkflowFields) UnmarshalJSON(raw []byte) error {
	out, err := workflowDecodeFields(raw)
	if err != nil {
		return err
	}
	*f = out
	return nil
}

// Paths returns the field paths, without values.
func (f WorkflowFields) Paths() []string {
	out := make([]string, 0, len(f))
	for k := range f {
		out = append(out, k)
	}
	return out
}

// WorkflowRecordValue is a shared table row's value (column -> value).
// Formatting it never prints a value.
type WorkflowRecordValue map[string]any

// String names how many columns there are, never their values.
func (v WorkflowRecordValue) String() string {
	return fmt.Sprintf("WorkflowRecordValue(%d redacted)", len(v))
}

// GoString is String, so %#v redacts too.
func (v WorkflowRecordValue) GoString() string { return v.String() }

// WorkflowInputValues are the inputs a request sends (input name -> value).
// Formatting them never prints a value.
type WorkflowInputValues map[string]any

// String names how many inputs there are, never their values.
func (v WorkflowInputValues) String() string {
	return fmt.Sprintf("WorkflowInputValues(%d redacted)", len(v))
}

// GoString is String, so %#v redacts too.
func (v WorkflowInputValues) GoString() string { return v.String() }

// workflowDecodeFields reads a field map: keys field paths, values scalars.
// Errors never quote a value.
func workflowDecodeFields(raw json.RawMessage) (WorkflowFields, error) {
	out := WorkflowFields{}
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return out, nil
	}
	if workflowJSONKind(raw) != '{' || workflowDuplicateKey(raw) {
		return nil, errors.New("the workflows service answered with fields that are not an object of field paths")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errors.New("the workflows service answered with fields that are not an object of field paths")
	}
	for k, v := range m {
		if !ValidWorkflowFieldPath(k) {
			return nil, errors.New("the workflows service answered with a field that is not a field path")
		}
		switch workflowJSONKind(v) {
		case '{', '[', 0:
			return nil, errors.New("the workflows service answered with a field that is not a scalar")
		}
		dec := json.NewDecoder(bytes.NewReader(v))
		dec.UseNumber()
		var val any
		if err := dec.Decode(&val); err != nil {
			return nil, errors.New("the workflows service answered with a field that cannot be read")
		}
		out[k] = val
	}
	return out, nil
}

// workflowCanonicalRunPath builds the path of a route that takes only a
// canonical run id (64 lowercase hex characters).
func workflowCanonicalRunPath(oid, runID string) (string, error) {
	if !workflowSHA256Re.MatchString(runID) {
		return "", workflowRequestError("run id must be 64 lowercase hex characters")
	}
	return fmt.Sprintf("workflows/%s/runs/%s", oid, runID), nil
}

// WorkflowInspection is the answer to WorkflowInspectRun.
type WorkflowInspection struct {
	RunID    string
	Workflow string
	// SHA256 is the digest of the source the run executes.
	SHA256 string
	// ExpiresAt is when the inspection window closes; after it the run can
	// no longer be inspected.
	ExpiresAt time.Time
	// Fields holds the exact scalar output fields the run's policy names in
	// inspect_fields that the run produced. Values may be omitted.
	Fields WorkflowFields
}

// WorkflowInspectRun reads the inspection fields of one run: the only way to
// see live run values. The service answers only while the run's policy
// snapshot enabled inspection, its window has not closed, and the caller is
// still authorized; otherwise forbidden or not_found. runID is the canonical
// run id (64 lowercase hex characters). Requires workflow.run.get,
// workflow.get, workflow_policy.get and workflow_policy.set.
func (org *Organization) WorkflowInspectRun(ctx context.Context, runID string) (*WorkflowInspection, error) {
	path, err := workflowCanonicalRunPath(org.GetOID(), runID)
	if err != nil {
		return nil, err
	}
	var out struct {
		RunID     string          `json:"run_id"`
		Workflow  string          `json:"workflow"`
		SHA256    string          `json:"sha256"`
		ExpiresAt string          `json:"expires_at"`
		Fields    json.RawMessage `json:"fields"`
	}
	if err := org.workflowCall(ctx, http.MethodPost, path+"/inspect", map[string]any{}, false, &out); err != nil {
		return nil, err
	}
	if out.RunID != runID {
		return nil, errors.New("the workflows service answered for a different run")
	}
	if !ValidWorkflowName(out.Workflow) || !workflowSHA256Re.MatchString(out.SHA256) {
		return nil, errors.New("the workflows service answered without the run's workflow and digest")
	}
	expires, err := time.Parse(time.RFC3339, out.ExpiresAt)
	if err != nil {
		return nil, errors.New("the workflows service answered with an invalid expires_at")
	}
	fields, err := workflowDecodeFields(out.Fields)
	if err != nil {
		return nil, err
	}
	return &WorkflowInspection{RunID: out.RunID, Workflow: out.Workflow, SHA256: out.SHA256, ExpiresAt: expires, Fields: fields}, nil
}

// WorkflowPreviewRequest runs one read step of an approved workflow.
type WorkflowPreviewRequest struct {
	Workflow string
	// SHA256 is the approved digest the step comes from: it must still be
	// the digest the policy approves.
	SHA256 string
	// Step is the id of an eligible read step (sensor.get, a read-only lc
	// action or a typed connector read) with inspect fields declared and
	// arguments that reference only inputs or literals.
	Step string
	// Inputs are the inputs the step's arguments reference; nil sends {}.
	// Formatting the request never prints them.
	Inputs WorkflowInputValues
	// Environment is WorkflowEnvironmentLive or WorkflowEnvironmentTest.
	// Test uses the shared connection's separate test_secret, and is
	// refused when it has none.
	Environment string
}

// WorkflowPreview is the answer to WorkflowPreviewRead. No run was stored.
type WorkflowPreview struct {
	Workflow string
	Step     string
	SHA256   string
	// Fields holds the step's declared inspect fields it returned. Values
	// may be omitted.
	Fields WorkflowFields
}

// WorkflowPreviewRead executes exactly one approved read step, on an
// explicit request, and returns only its declared inspect fields. Nothing
// is written and no run is stored: no HTTP step, write, table, subflow,
// fan-out, condition or approval is ever run this way. It counts against
// the org's run quota and is sent once. Requires workflow.get, workflow.set,
// workflow_policy.get, workflow_policy.set, workflow.exec and secret.get.
func (org *Organization) WorkflowPreviewRead(ctx context.Context, in WorkflowPreviewRequest) (*WorkflowPreview, error) {
	if err := workflowNameField("workflow", in.Workflow); err != nil {
		return nil, err
	}
	if err := workflowDigestField("sha256", in.SHA256); err != nil {
		return nil, err
	}
	if err := workflowNameField("step", in.Step); err != nil {
		return nil, err
	}
	if in.Environment != WorkflowEnvironmentLive && in.Environment != WorkflowEnvironmentTest {
		return nil, workflowRequestError("environment must be live or test")
	}
	inputs := map[string]any{}
	if in.Inputs != nil {
		inputs = map[string]any(in.Inputs)
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return nil, workflowRequestError("inputs cannot be encoded as JSON")
	}
	if len(raw) > WorkflowMaxInputsBytes {
		return nil, workflowRequestError("inputs are %d bytes, over the %d maximum", len(raw), WorkflowMaxInputsBytes)
	}
	body := map[string]any{"workflow": in.Workflow, "sha256": in.SHA256, "step": in.Step, "inputs": json.RawMessage(raw), "environment": in.Environment}
	var out struct {
		Workflow string          `json:"workflow"`
		Step     string          `json:"step"`
		SHA256   string          `json:"sha256"`
		Fields   json.RawMessage `json:"fields"`
	}
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("preview"), body, true, &out); err != nil {
		return nil, err
	}
	if out.Workflow != in.Workflow || out.Step != in.Step || out.SHA256 != in.SHA256 {
		return nil, errors.New("the workflows service answered for a different workflow, step or digest")
	}
	fields, err := workflowDecodeFields(out.Fields)
	if err != nil {
		return nil, err
	}
	for path := range fields {
		if len(path) <= len(in.Step) || path[:len(in.Step)+1] != in.Step+"." {
			return nil, errors.New("the workflows service answered with a field of another step")
		}
	}
	return &WorkflowPreview{Workflow: out.Workflow, Step: out.Step, SHA256: out.SHA256, Fields: fields}, nil
}

// WorkflowRecordRow is one row of a shared table.
type WorkflowRecordRow struct {
	Key   string              `json:"key"`
	Value WorkflowRecordValue `json:"value"`
	// ExpiresAt is when the row expires, as the service wrote it.
	ExpiresAt string `json:"expires_at"`
	// ETag is the row's version: pass it to WorkflowChangeRecord to replace
	// or delete the row.
	ETag string `json:"etag"`
}

// WorkflowRecordPage is a page of a shared table's rows.
type WorkflowRecordPage struct {
	Rows []WorkflowRecordRow `json:"rows"`
	// Cursor fetches the next page; empty on the last one.
	Cursor string `json:"cursor,omitempty"`
}

// WorkflowSearchRecordsRequest pages through a shared table.
type WorkflowSearchRecordsRequest struct {
	// Table is a workflow_table record's name.
	Table string
	// Cursor continues an earlier page (WorkflowRecordPage.Cursor).
	Cursor string
}

func workflowRecordKey(key string) error {
	if key == "" || len(key) > WorkflowMaxRecordKeyBytes || !utf8.ValidString(key) {
		return workflowRequestError("key must be a non-empty string of at most %d bytes", WorkflowMaxRecordKeyBytes)
	}
	for _, r := range key {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return workflowRequestError("key must not contain control or format characters")
		}
	}
	return nil
}

// WorkflowSearchRecords returns a page of at most 50 rows of a shared typed
// table, in key order. Filter, sort and aggregate over the pages you read:
// the service does neither. Requires workflow.run.get, workflow_policy.get
// and workflow_policy.set.
func (org *Organization) WorkflowSearchRecords(ctx context.Context, in WorkflowSearchRecordsRequest) (*WorkflowRecordPage, error) {
	if err := workflowNameField("table", in.Table); err != nil {
		return nil, err
	}
	body := map[string]any{"table": in.Table}
	if in.Cursor != "" {
		if err := workflowDigestField("cursor", in.Cursor); err != nil {
			return nil, err
		}
		body["cursor"] = in.Cursor
	}
	var out WorkflowRecordPage
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("records/search"), body, false, &out); err != nil {
		return nil, err
	}
	if len(out.Rows) > WorkflowMaxRecordsPage {
		return nil, errors.New("the workflows service answered with more rows than a page holds")
	}
	if out.Cursor != "" && !workflowSHA256Re.MatchString(out.Cursor) {
		return nil, errors.New("the workflows service answered with an invalid cursor")
	}
	for _, r := range out.Rows {
		if workflowRecordKey(r.Key) != nil || !workflowSHA256Re.MatchString(r.ETag) {
			return nil, errors.New("the workflows service answered with an invalid row")
		}
	}
	return &out, nil
}

// WorkflowChangeRecordRequest creates, replaces or deletes one row.
type WorkflowChangeRecordRequest struct {
	Table string
	Key   string
	// Action is WorkflowRecordPut or WorkflowRecordDelete.
	Action string
	// Value is the row (column -> value) for a put. Check it against the
	// table with ValidateWorkflowTableRow first; the service refuses a row
	// that does not match the schema. Formatting the request never prints
	// it.
	Value WorkflowRecordValue
	// ETag is the row's current version: required to delete or replace a
	// row. A put without it only creates, and is a conflict when the row
	// exists.
	ETag string
}

// WorkflowChangeRecord creates, replaces or deletes one row of a shared
// typed table, and reports whether anything changed. Requires
// workflow.run.get, workflow_policy.get, workflow_policy.set and
// workflow.exec, counts against the quota, and is sent once: if the outcome
// is unknown, search the table.
func (org *Organization) WorkflowChangeRecord(ctx context.Context, in WorkflowChangeRecordRequest) (bool, error) {
	if err := workflowNameField("table", in.Table); err != nil {
		return false, err
	}
	if err := workflowRecordKey(in.Key); err != nil {
		return false, err
	}
	body := map[string]any{"table": in.Table, "key": in.Key, "action": in.Action}
	switch in.Action {
	case WorkflowRecordPut:
		if in.Value == nil {
			return false, workflowRequestError("value is required for put (an object)")
		}
		raw, err := json.Marshal(map[string]any(in.Value))
		if err != nil {
			return false, workflowRequestError("value cannot be encoded as JSON")
		}
		if len(raw) > WorkflowMaxInputsBytes {
			return false, workflowRequestError("value is %d bytes, over the %d maximum", len(raw), WorkflowMaxInputsBytes)
		}
		body["value"] = json.RawMessage(raw)
	case WorkflowRecordDelete:
		if in.Value != nil {
			return false, workflowRequestError("value is only for put")
		}
		if in.ETag == "" {
			return false, workflowRequestError("etag is required to delete a row")
		}
	default:
		return false, workflowRequestError("action must be put or delete")
	}
	if in.ETag != "" {
		if err := workflowDigestField("etag", in.ETag); err != nil {
			return false, err
		}
		body["etag"] = in.ETag
	}
	var out struct {
		Changed *bool `json:"changed"`
	}
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("records/change"), body, true, &out); err != nil {
		return false, err
	}
	if out.Changed == nil {
		return false, errors.New("the workflows service answered without saying whether the row changed")
	}
	return *out.Changed, nil
}

// WorkflowReconcileRequest records what really happened to a write whose
// outcome is unknown.
type WorkflowReconcileRequest struct {
	// ExpectedSeq is the run's current WorkflowRun.Seq: a run that moved on
	// is a conflict.
	ExpectedSeq int64
	// Outcome is WorkflowReconcileApplied or WorkflowReconcileNotApplied,
	// as checked by a person in the system the write targeted.
	Outcome string
}

// WorkflowReconcileRun records, for a run that ended on a write with an
// unknown outcome, whether that write was applied. The run keeps its
// terminal state; one immutable event (reason reconciled_applied or
// reconciled_not_applied) is added to its history. runID is the canonical
// run id. Requires workflow.run.get, workflow.exec and workflow.approve, and
// is sent once: if the outcome is unknown, read the run.
func (org *Organization) WorkflowReconcileRun(ctx context.Context, runID string, in WorkflowReconcileRequest) (*WorkflowRunReceipt, error) {
	path, err := workflowCanonicalRunPath(org.GetOID(), runID)
	if err != nil {
		return nil, err
	}
	if in.ExpectedSeq < 1 {
		return nil, workflowRequestError("expected_seq must be the run's current seq, a positive number")
	}
	if in.Outcome != WorkflowReconcileApplied && in.Outcome != WorkflowReconcileNotApplied {
		return nil, workflowRequestError("outcome must be applied or not_applied")
	}
	body := map[string]any{"expected_seq": strconv.FormatInt(in.ExpectedSeq, 10), "outcome": in.Outcome}
	var out WorkflowRunReceipt
	if err := org.workflowCall(ctx, http.MethodPost, path+"/reconcile", body, true, &out); err != nil {
		return nil, err
	}
	if err := workflowCheckReceipt(runID, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowMonitorAlert is one monitoring alert: fixed codes, no detail.
type WorkflowMonitorAlert struct {
	Workflow string `json:"workflow"`
	// Kind is the alert's code, such as a failure or a threshold.
	Kind string `json:"kind"`
	// At is when it was raised, as the service wrote it.
	At    string `json:"at"`
	RunID string `json:"run_id,omitempty"`
	State string `json:"state"`
}

// WorkflowMonitors is the answer to WorkflowListMonitors.
type WorkflowMonitors struct {
	Alerts []WorkflowMonitorAlert `json:"alerts"`
	// Partial is true when there were more alerts than returned.
	Partial bool `json:"partial"`
}

// WorkflowListMonitors lists the most recent monitoring alerts (at most
// 100), for one workflow or all. Requires workflow.run.get.
func (org *Organization) WorkflowListMonitors(ctx context.Context, workflow string) (*WorkflowMonitors, error) {
	body := map[string]any{}
	if workflow != "" {
		if err := workflowNameField("workflow", workflow); err != nil {
			return nil, err
		}
		body["workflow"] = workflow
	}
	var out WorkflowMonitors
	if err := org.workflowCall(ctx, http.MethodPost, org.workflowPath("monitors"), body, false, &out); err != nil {
		return nil, err
	}
	if len(out.Alerts) > WorkflowMaxMonitorAlerts {
		return nil, errors.New("the workflows service answered with more alerts than it returns")
	}
	for _, a := range out.Alerts {
		if workflow != "" && a.Workflow != workflow {
			return nil, errors.New("the workflows service answered with an alert of another workflow")
		}
	}
	return &out, nil
}

// WorkflowRunPrompt is what a run waiting on a person asks them.
type WorkflowRunPrompt struct {
	Question string `json:"question"`
	// Fields are scalar values shown with the question. Formatting them
	// never prints a value.
	Fields    WorkflowFields `json:"fields,omitempty"`
	Assignees []string       `json:"assignees,omitempty"`
	// Deadline is when the wait ends, as the service wrote it.
	Deadline string `json:"deadline,omitempty"`
}

// WorkflowRunUsage is what a run's AI steps used.
type WorkflowRunUsage struct {
	CostUSD      float64 `json:"cost_usd"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
}
