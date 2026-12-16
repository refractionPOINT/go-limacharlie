package limacharlie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// A workflow is stored as two records named after it: its source in the
// workflow hive and its policy in the workflow_policy hive. They are separate
// on purpose and take separate permissions: writing a source never lets it
// run. The policy's sha256 approves one exact source; editing the source
// stops new runs until a policy writer approves the new digest. The SDK never
// writes a policy as a side effect of anything else.
const (
	// WorkflowHive holds one record per workflow: {"source": "<JSON text>"}.
	// Reading needs workflow.get and workflow.get.mtd; writing needs
	// workflow.set and workflow.set.mtd; removing needs workflow.del.
	WorkflowHive = "workflow"
	// WorkflowPolicyHive holds one policy per workflow, under the same name.
	// Reading needs workflow_policy.get and workflow_policy.get.mtd; writing
	// needs workflow_policy.set and workflow_policy.set.mtd (and read access
	// to the secret a policy binds as its identity); removing needs
	// workflow_policy.del.
	WorkflowPolicyHive = "workflow_policy"
)

// OptInSyncHives are hives sync handles when a caller names them in
// SyncOptions.SyncHives, but that are deliberately not in KnownHives or
// SyncAll(): they exist only in regions where their product is enabled, and
// a "sync everything" run must not start reading them on its own. They are
// applied after every KnownHives hive, in this order: shared connections and
// tables, fleets, sources, the library, the policies that use them, then
// delegations (multi-organization grants, which other organizations use).
var OptInSyncHives = []string{
	WorkflowConnectionHive,
	WorkflowTableHive,
	WorkflowFleetHive,
	WorkflowHive,
	WorkflowLibraryHive,
	WorkflowPolicyHive,
	WorkflowDelegationHive,
}

// WithWorkflowSync returns a copy of opts that also syncs workflow sources
// (source) and, independently, workflow policies (policy). Selecting only
// sources lets a repository carry drafts while policies are approved
// elsewhere. Only use it for orgs in a region where Workflows are enabled: a
// fetch elsewhere skips the hives (unknown_hive), and a push that holds
// workflow records fails there.
func WithWorkflowSync(opts SyncOptions, source, policy bool) SyncOptions {
	hives := make(map[string]bool, len(opts.SyncHives)+2)
	for k, v := range opts.SyncHives {
		hives[k] = v
	}
	if source {
		hives[WorkflowHive] = true
	}
	if policy {
		hives[WorkflowPolicyHive] = true
	}
	opts.SyncHives = hives
	return opts
}

// WorkflowPolicy is a workflow_policy record: what the workflow of the same
// name may do. Everything absent is denied, and every entry is a literal.
type WorkflowPolicy struct {
	// SHA256 is WorkflowSourceSHA256 of the exact source this policy approves.
	SHA256 string `json:"sha256"`
	// AllowManual lets a holder of workflow.exec start the workflow.
	AllowManual bool `json:"allow_manual,omitempty"`
	// DRRules names, exactly, the D&R rules that may start the workflow.
	DRRules []string `json:"dr_rules,omitempty"`
	// Identity is hive://secret/<name>: the secret whose API key the workflow
	// runs with. Binding one, or widening what runs under it, requires read
	// access to that secret.
	Identity *string `json:"identity,omitempty"`
	// HTTPHosts are the only hosts the workflow may call.
	HTTPHosts []string `json:"http_hosts,omitempty"`
	// Extensions are the only `<extension>/<action>` pairs it may call.
	Extensions []string `json:"extensions,omitempty"`
	// Connections are the named credentials http and connector steps may
	// use, by name, each for one host listed in HTTPHosts (at most
	// WorkflowMaxConnections). Granting one requires read access to its
	// secret.
	Connections map[string]WorkflowConnection `json:"connections,omitempty"`
	// WebhookSecret is hive://secret/<name>: the secret whose value signs
	// webhook starts. Webhook starts need it and an approved source with
	// "triggers": {"webhook": true}. Setting it requires read access to the
	// secret.
	WebhookSecret *string `json:"webhook_secret,omitempty"`
	// AllowSchedule lets the approved source's schedule trigger start runs.
	AllowSchedule bool `json:"allow_schedule,omitempty"`
	// AllowSubflow lets other workflows start this one as a subflow.
	AllowSubflow bool `json:"allow_subflow,omitempty"`

	// InspectSeconds and InspectFields enable run inspection
	// (WorkflowInspectRun): for InspectSeconds (60 to 604800) after a run
	// is created, holders of the inspection permissions may read the exact
	// scalar output fields InspectFields names (1 to 64 paths, see
	// ValidWorkflowFieldPath), and nothing else. Both or neither; 0 and
	// absent turn inspection off. The window is independent of how long the
	// engine keeps the run's state. Never name credentials, sensitive
	// fields or raw bodies.
	InspectSeconds int      `json:"inspect_seconds,omitempty"`
	InspectFields  []string `json:"inspect_fields,omitempty"`
	// SharedConnections maps an alias the source uses (`connection:
	// <alias>`) to a workflow_connection record. Resolved live at each
	// execution: a changed, disabled or removed record fails the step
	// closed. Its host (and token URL host) must be listed in HTTPHosts.
	// With Connections at most WorkflowMaxConnections in all, and no alias
	// may also be a Connections name. Granting one requires read access to
	// the record and to every secret it names.
	SharedConnections map[string]string `json:"shared_connections,omitempty"`
	// RequireReview admits new starts of a digest only once an independent
	// reviewer approved it (WorkflowDecideReview).
	RequireReview bool `json:"require_review,omitempty"`
	// RequireTests admits new starts of a digest only once the engine ran
	// the workflow's test cases (the workflow_library tests record named
	// after the workflow) against that exact digest and they passed.
	RequireTests bool `json:"require_tests,omitempty"`
	// Owner is a display name for who owns the workflow (1 to 128 bytes).
	// It grants nothing.
	Owner string `json:"owner,omitempty"`
	// MaxActive caps the runs in progress at once (1 to 1000; 0 is no cap).
	MaxActive int `json:"max_active,omitempty"`
	// MaxStartsPerHour caps new starts per hour (1 to 10000; 0 is no cap).
	MaxStartsPerHour int `json:"max_starts_per_hour,omitempty"`
	// Paused refuses every new start; runs in progress go on.
	Paused bool `json:"paused,omitempty"`
	// Monitor raises failure and threshold alerts. Optional.
	Monitor *WorkflowMonitor `json:"monitor,omitempty"`
	// Tables grants access to shared typed tables (workflow_table records):
	// table slug -> WorkflowTableRead or WorkflowTableWrite (write includes
	// read). At most WorkflowMaxTableGrants.
	Tables map[string]string `json:"tables,omitempty"`
	// AIAgents (1 to 16 ai_agent names), AIMaxBudgetUSD (more than 0, at
	// most 100) and AIMaxSteps (1 to 16) grant AI steps: all three or none.
	AIAgents       []string `json:"ai_agents,omitempty"`
	AIMaxBudgetUSD float64  `json:"ai_max_budget_usd,omitempty"`
	AIMaxSteps     int      `json:"ai_max_steps,omitempty"`
	// PrivateActions are 1 to 16 private action names the workflow may call.
	PrivateActions []string `json:"private_actions,omitempty"`
	// Fleets (experimental, multi-organization) maps a workflow_fleet record
	// of this organization to the 1 to WorkflowMaxFleetRoles roles the
	// workflow may use through it (at most WorkflowMaxPolicyFleets fleets).
	// Each target must still grant the role (WorkflowDelegation). Widening
	// it requires read access to the enabled fleet records it names.
	Fleets map[string][]string `json:"fleets,omitempty"`

	// extra holds the fields of a stored policy this SDK does not know, so
	// that reading a policy and writing it back never drops a grant or a
	// limit a newer service added. Only WorkflowGetPolicy sets it.
	extra map[string]json.RawMessage
}

// WorkflowSourceRecord is a workflow hive record.
type WorkflowSourceRecord struct {
	Name string
	// Source is the stored source, byte for byte.
	Source string
	// SHA256 is WorkflowSourceSHA256(Source).
	SHA256 string
	// Revisions are the earlier sources the record keeps, byte for byte,
	// newest first. nil when the record keeps no history. The policy may
	// approve one of them: the runtime then runs it while Source is a draft.
	Revisions []string
	UsrMtd    UsrMtd
	// ETag is the record's version: pass it to WorkflowPutSource to update.
	ETag string
}

// WorkflowPolicyRecord is a workflow_policy hive record.
type WorkflowPolicyRecord struct {
	Name   string
	Policy WorkflowPolicy
	UsrMtd UsrMtd
	// ETag is the record's version: pass it to WorkflowPutPolicy to update.
	ETag string
}

// ErrWorkflowRecordExists is returned by WorkflowPutSource and
// WorkflowPutPolicy when asked to create a record that already exists.
var ErrWorkflowRecordExists = errors.New("the workflow record already exists; read it and pass its etag to update it")

// ErrWorkflowRecordChanged is returned by WorkflowPutSource and
// WorkflowPutPolicy when the record is not at the etag given.
var ErrWorkflowRecordChanged = errors.New("the workflow record changed since it was read; read it again")

// ValidateWorkflowSource checks, locally, what the workflow hive checks when a
// source is stored: valid UTF-8 JSON of at most WorkflowMaxSourceBytes, one
// object with lowercase ASCII keys and none repeated, `schema` the integer 1,
// `inputs` an object and `steps` a non-empty array of objects, no policy
// field, and an optional `launch` whose entries bind declared inputs of the
// matching type (WorkflowLaunchFields). The engine checks the rest
// (WorkflowValidate). Errors never quote the source.
func ValidateWorkflowSource(source []byte) error {
	if len(bytes.TrimSpace(source)) == 0 {
		return fmt.Errorf("source is required: the workflow definition as JSON text")
	}
	if len(source) > WorkflowMaxSourceBytes {
		return fmt.Errorf("source is %d bytes, over the %d maximum", len(source), WorkflowMaxSourceBytes)
	}
	if !utf8.Valid(source) {
		return fmt.Errorf("source is not valid UTF-8")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(source, &top); err != nil || top == nil {
		return fmt.Errorf("source is not a JSON object")
	}
	for field := range top {
		if field == "" || strings.ToLower(field) != field || strings.ContainsFunc(field, func(r rune) bool { return r > 127 }) {
			return fmt.Errorf("source fields must use lowercase ASCII")
		}
	}
	if dup := workflowDuplicateTopKey(source); dup != "" {
		return errors.New("source has a duplicate top-level key")
	}
	for _, field := range workflowPolicySourceKeys {
		if _, ok := top[field]; ok {
			return fmt.Errorf("source.%s is not a source field: grants and history belong to the workflow_policy record and the workflow record", field)
		}
	}
	if raw, ok := top["triggers"]; ok && workflowJSONKind(raw) != '{' {
		return fmt.Errorf("source.triggers must be an object")
	}
	if s := string(bytes.TrimSpace(top["schema"])); s != "1" {
		return fmt.Errorf("source.schema is required and must be 1")
	}
	if workflowJSONKind(top["inputs"]) != '{' {
		return fmt.Errorf("source.inputs must be an object ({} when the workflow takes none)")
	}
	if workflowJSONKind(top["steps"]) != '[' {
		return fmt.Errorf("source.steps must be an array of steps")
	}
	if raw, ok := top["launch"]; ok {
		if err := validateWorkflowLaunch(raw, top["inputs"]); err != nil {
			return err
		}
	}
	var steps []json.RawMessage
	if err := json.Unmarshal(top["steps"], &steps); err != nil {
		return fmt.Errorf("source.steps must be an array of steps")
	}
	if len(steps) == 0 {
		return fmt.Errorf("source.steps must hold at least one step")
	}
	for i, step := range steps {
		if workflowJSONKind(step) != '{' {
			return fmt.Errorf("source.steps[%d] must be an object", i)
		}
	}
	return nil
}

func workflowJSONKind(raw json.RawMessage) byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0
	}
	return raw[0]
}

// workflowDuplicateTopKey returns a key the source's top-level object holds
// twice, or "": a parser that kept the first would read another workflow from
// the same approved bytes.
func workflowDuplicateTopKey(source []byte) string {
	dec := json.NewDecoder(bytes.NewReader(source))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return ""
	}
	seen := map[string]struct{}{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		key, _ := tok.(string)
		if _, dup := seen[key]; dup {
			return key
		}
		seen[key] = struct{}{}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return ""
		}
	}
	return ""
}

// validate checks the policy locally: its digest, its secret references and
// its connections. The hive checks the rest, including secret access.
func (p WorkflowPolicy) validate() error {
	if !workflowSHA256Re.MatchString(p.SHA256) {
		return fmt.Errorf("sha256 must be 64 lowercase hex characters: WorkflowSourceSHA256 of the source it approves")
	}
	if p.Identity != nil {
		if err := workflowSecretRef("identity", *p.Identity); err != nil {
			return err
		}
	}
	if p.WebhookSecret != nil {
		if err := workflowSecretRef("webhook_secret", *p.WebhookSecret); err != nil {
			return err
		}
	}
	if err := p.validateConnections(); err != nil {
		return err
	}
	return p.validateGovernance()
}

func (p WorkflowPolicy) asData() (Dict, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	d := Dict{}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	for k, v := range p.extra {
		if workflowPolicyKnownKeys[k] {
			continue
		}
		var val interface{}
		if err := json.Unmarshal(v, &val); err != nil {
			return nil, err
		}
		d[k] = val
	}
	return d, nil
}

func recordNotFound(err error) bool {
	var rest RESTError
	if !errors.As(err, &rest) || (rest.status != 400 && rest.status != 404) {
		return false
	}
	var body struct {
		Error string `json:"error"`
	}
	return apiErrorCode(err) == "RECORD_NOT_FOUND" || json.Unmarshal([]byte(rest.body), &body) == nil && body.Error == "RECORD_NOT_FOUND"
}

func (org *Organization) workflowGet(hive, name string) (*HiveData, error) {
	if !ValidWorkflowName(name) {
		return nil, workflowRequestError("the workflow name must match %s", workflowNameRe.String())
	}
	return NewHiveClient(org).Get(HiveArgs{HiveName: hive, PartitionKey: org.GetOID(), Key: name})
}

// WorkflowGetSource reads a workflow's stored source. A missing record is an
// API error with RECORD_NOT_FOUND.
func (org *Organization) WorkflowGetSource(name string) (*WorkflowSourceRecord, error) {
	hd, err := org.workflowGet(WorkflowHive, name)
	if err != nil {
		return nil, err
	}
	source, ok := hd.Data["source"].(string)
	if !ok {
		return nil, fmt.Errorf("workflow/%s: the stored record has no source text", name)
	}
	revisions, err := workflowRecordRevisions(hd.Data)
	if err != nil {
		return nil, fmt.Errorf("workflow/%s: %v", name, err)
	}
	return &WorkflowSourceRecord{Name: name, Source: source, SHA256: WorkflowSourceSHA256([]byte(source)), Revisions: revisions, UsrMtd: hd.UsrMtd, ETag: hd.SysMtd.Etag}, nil
}

// WorkflowGetPolicy reads a workflow's policy. A missing record is an API
// error with RECORD_NOT_FOUND.
func (org *Organization) WorkflowGetPolicy(name string) (*WorkflowPolicyRecord, error) {
	hd, err := org.workflowGet(WorkflowPolicyHive, name)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(hd.Data)
	if err != nil {
		return nil, err
	}
	var p WorkflowPolicy
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("workflow_policy/%s: the stored record cannot be read: %v", name, err)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, fmt.Errorf("workflow_policy/%s: the stored record cannot be read: %v", name, err)
	}
	for k, v := range all {
		if !workflowPolicyKnownKeys[k] {
			if p.extra == nil {
				p.extra = map[string]json.RawMessage{}
			}
			p.extra[k] = v
		}
	}
	return &WorkflowPolicyRecord{Name: name, Policy: p, UsrMtd: hd.UsrMtd, ETag: hd.SysMtd.Etag}, nil
}

// workflowPut creates a record (etag "") or checks a previous revision.
// A nil usrMtd keeps existing metadata or enables a new record. Hive checks
// versions on existing records only, so a concurrent delete can still turn
// an update into a new record.
func (org *Organization) workflowPut(hive, name string, data Dict, etag string, usrMtd *UsrMtd) error {
	return org.workflowPutWith(hive, name, func(*HiveData) (Dict, error) { return data, nil }, etag, usrMtd)
}

// workflowPutWith is workflowPut with the data built from the current
// record (nil when creating), once its version has been checked.
func (org *Organization) workflowPutWith(hive, name string, build func(current *HiveData) (Dict, error), etag string, usrMtd *UsrMtd) error {
	if !ValidWorkflowName(name) {
		return workflowRequestError("the workflow name must match %s", workflowNameRe.String())
	}
	ha := HiveArgs{HiveName: hive, PartitionKey: org.GetOID(), Key: name}
	current, err := NewHiveClient(org).Get(ha)
	switch {
	case err != nil && !recordNotFound(err):
		return err
	case err != nil && etag != "":
		return ErrWorkflowRecordChanged
	case err == nil && etag == "":
		return ErrWorkflowRecordExists
	case err == nil && current.SysMtd.Etag != etag:
		return ErrWorkflowRecordChanged
	}
	var existing *HiveData
	if err == nil {
		existing = current
	}
	data, berr := build(existing)
	if berr != nil {
		return berr
	}
	mtd := UsrMtd{Enabled: true}
	if usrMtd != nil {
		mtd = *usrMtd
	} else if err == nil {
		mtd = current.UsrMtd
	}
	werr := org.writeCASHive(ha, SyncHiveData{Data: data, UsrMtd: mtd}, etag)
	if werr != nil && strings.Contains(werr.Error(), "ETAG_MISMATCH") {
		if etag == "" {
			return ErrWorkflowRecordExists
		}
		return ErrWorkflowRecordChanged
	}
	return werr
}

// WorkflowPutSource stores a workflow's source, byte for byte, and keeps the
// source it replaces as the newest revision. It is checked locally first
// (ValidateWorkflowSource). With etag "" it creates the record (with no
// history) and fails with ErrWorkflowRecordExists if there is one; otherwise
// it updates an existing record only while it is still at etag. usrMtd nil
// keeps the stored metadata (a new record is enabled).
//
// The history keeps the previous source and the record's earlier revisions,
// once each, newest first, within WorkflowMaxRevisions and
// WorkflowMaxRecordSourceBytes. When something must go, the oldest revision
// goes, but never the one the policy approves: the policy is then read
// (workflow_policy.get), and when it cannot be read nothing is written.
//
// It never touches the policy. The new source is a draft: new runs keep
// running the approved source (kept in the history) until a policy writer
// approves WorkflowSourceSHA256(source). Requires workflow.set and
// workflow.set.mtd (and workflow.get to read the current version). Use
// WorkflowPutSourceRecord to write the history explicitly.
func (org *Organization) WorkflowPutSource(name string, source []byte, etag string, usrMtd *UsrMtd) error {
	if err := ValidateWorkflowSource(source); err != nil {
		return workflowRequestError("%v", err)
	}
	return org.workflowPutWith(WorkflowHive, name, func(current *HiveData) (Dict, error) {
		if current == nil {
			return workflowSourceData(source, nil), nil
		}
		return org.workflowKeepHistory(name, current, source, nil)
	}, etag, usrMtd)
}

// workflowKeepHistory builds the data of a record whose source becomes next,
// keeping the current source in its history. drop, when set, is a digest to
// leave out of the history (the revision a rollback restores).
func (org *Organization) workflowKeepHistory(name string, current *HiveData, next []byte, drop map[string]bool) (Dict, error) {
	prev, ok := current.Data["source"].(string)
	if !ok {
		return nil, fmt.Errorf("workflow/%s: the stored record has no source text", name)
	}
	prevRevisions, err := workflowRecordRevisions(current.Data)
	if err != nil {
		return nil, fmt.Errorf("workflow/%s: %v", name, err)
	}
	kept := make([]string, 0, len(prevRevisions))
	for _, r := range prevRevisions {
		if !drop[WorkflowSourceSHA256([]byte(r))] {
			kept = append(kept, r)
		}
	}
	revisions, err := workflowNextRevisions(next, prev, kept, func() (string, error) {
		pol, err := org.WorkflowGetPolicy(name)
		if err != nil {
			if recordNotFound(err) {
				return "", nil
			}
			return "", fmt.Errorf("the workflow's history is full; reading its policy to keep the approved source failed: %w", err)
		}
		return pol.Policy.SHA256, nil
	})
	if err != nil {
		return nil, err
	}
	return workflowSourceData(next, revisions), nil
}

// WorkflowSourceWrite is a workflow record written exactly as given.
type WorkflowSourceWrite struct {
	// Source is the workflow definition, byte for byte.
	Source []byte
	// Revisions are the earlier sources to keep, byte for byte. nil writes a
	// record with no history, which stops new runs whenever the policy does
	// not approve Source itself; an empty list writes an empty history.
	Revisions []string
}

// WorkflowPutSourceRecord writes a workflow record exactly as given: its
// source and its whole history, for tools that manage both (infrastructure
// as code, restores). Both are checked locally first
// (ValidateWorkflowSource, ValidateWorkflowRevisions). etag and usrMtd as
// for WorkflowPutSource. Dropping the revision the policy approves stops new
// runs: it is the caller's explicit choice. Requires the same permissions as
// WorkflowPutSource.
func (org *Organization) WorkflowPutSourceRecord(name string, rec WorkflowSourceWrite, etag string, usrMtd *UsrMtd) error {
	if err := ValidateWorkflowSource(rec.Source); err != nil {
		return workflowRequestError("%v", err)
	}
	if err := ValidateWorkflowRevisions(rec.Source, rec.Revisions); err != nil {
		return workflowRequestError("%v", err)
	}
	return org.workflowPut(WorkflowHive, name, workflowSourceData(rec.Source, rec.Revisions), etag, usrMtd)
}

// WorkflowRollbackSource restores the revision whose digest is sha256 as the
// workflow's source, and keeps the source it replaces in the history (as
// WorkflowPutSource does). The record must still be at etag. It never
// touches the policy: the restored source runs only once its digest is
// approved, unless it already is. Review the digest, then approve it with
// WorkflowPutPolicy. Requires the same permissions as WorkflowPutSource.
func (org *Organization) WorkflowRollbackSource(name, sha256, etag string) error {
	if !workflowSHA256Re.MatchString(sha256) {
		return workflowRequestError("the digest must be 64 lowercase hex characters")
	}
	if etag == "" {
		return workflowRequestError("etag is required: a rollback updates the record it read")
	}
	return org.workflowPutWith(WorkflowHive, name, func(current *HiveData) (Dict, error) {
		if current == nil {
			return nil, ErrWorkflowRecordChanged
		}
		revisions, err := workflowRecordRevisions(current.Data)
		if err != nil {
			return nil, fmt.Errorf("workflow/%s: %v", name, err)
		}
		restored := ""
		found := false
		for _, r := range revisions {
			if WorkflowSourceSHA256([]byte(r)) == sha256 {
				restored, found = r, true
				break
			}
		}
		if !found {
			return nil, ErrWorkflowRevisionNotFound
		}
		if err := ValidateWorkflowSource([]byte(restored)); err != nil {
			return nil, workflowRequestError("the revision cannot be restored: %v", err)
		}
		return org.workflowKeepHistory(name, current, []byte(restored), map[string]bool{sha256: true})
	}, etag, nil)
}

// WorkflowPutPolicy stores a workflow's policy: an explicit, separate
// approval. etag and usrMtd as for WorkflowPutSource. Requires
// workflow_policy.set and workflow_policy.set.mtd (and workflow_policy.get),
// plus read access to the secret named by Identity when the write binds it or
// lets more run under it.
func (org *Organization) WorkflowPutPolicy(name string, policy WorkflowPolicy, etag string, usrMtd *UsrMtd) error {
	if err := policy.validate(); err != nil {
		return workflowRequestError("%v", err)
	}
	data, err := policy.asData()
	if err != nil {
		return workflowRequestError("the policy cannot be encoded")
	}
	return org.workflowPut(WorkflowPolicyHive, name, data, etag, usrMtd)
}

// WorkflowRecordState is what a preflight found for one of a workflow's two
// records.
type WorkflowRecordState struct {
	Present bool `json:"present"`
	Enabled bool `json:"enabled"`
	// SHA256 is the source's digest (source record) or the approved digest
	// (policy record).
	SHA256 string `json:"sha256,omitempty"`
}

// WorkflowPreflight reports source and policy drift in one organization.
// It cannot prove that the plan compiles or that the runtime has authority.
type WorkflowPreflight struct {
	OID  string `json:"oid"`
	Name string `json:"name"`
	// Supported is false when the org's region does not serve Workflows.
	Supported bool                `json:"supported"`
	Source    WorkflowRecordState `json:"source"`
	Policy    WorkflowRecordState `json:"policy"`
	// AllowManual and DRRules are what the policy lets start the workflow.
	AllowManual bool     `json:"allow_manual"`
	DRRules     []string `json:"dr_rules,omitempty"`
	// Schedule is true when the approved source declares a schedule and the
	// policy allows scheduled starts.
	Schedule bool `json:"schedule"`
	// Webhook is true when the approved source accepts webhook starts and
	// the policy names a webhook secret.
	Webhook bool `json:"webhook"`
	// AllowSubflow is true when other workflows may start this one.
	AllowSubflow bool `json:"allow_subflow"`
	// Launch is true when the approved source declares launch entries and
	// the policy allows manual starts, so the console can offer it on a
	// selected item.
	Launch bool `json:"launch"`
	// Paused is true when the policy refuses new starts (`paused`).
	Paused bool `json:"paused"`
	// RequireReview and RequireTests are the policy's gates on new starts.
	// A preflight cannot see review decisions or test results: the service
	// checks them when a run starts.
	RequireReview bool `json:"require_review"`
	RequireTests  bool `json:"require_tests"`
	// ApprovedRevision is true when the policy approves one of the record's
	// earlier revisions rather than its source: that revision runs, and the
	// source is a draft awaiting approval (`draft_pending`).
	ApprovedRevision bool `json:"approved_revision"`
	// RecordsReady is true when both records are present and enabled, the
	// source passes the hive's checks, the policy approves the exact digest of
	// the source or of one of its revisions, something can start it, the
	// policy is not paused, the shared connections, tables, fleets and tests it
	// relies on are present and enabled (and, when an expected digest was
	// given, the stored source is that one).
	RecordsReady bool            `json:"records_ready"`
	Issues       []WorkflowIssue `json:"issues"`
}

func (p *WorkflowPreflight) issue(path, code, msg string) {
	p.Issues = append(p.Issues, WorkflowIssue{Path: path, Code: code, Message: msg})
}

// WorkflowPreflight reads a workflow's source and policy and reports whether
// they agree, without running anything. expectedSHA256, when not
// empty, is the digest the caller means to have deployed: a different stored
// source is reported as drift (`unexpected_source`). A region that does not
// serve Workflows is reported (Supported false), not an error, and so are
// records the credentials may not read (`unauthorized`). A policy that uses
// shared connections, tables or required tests also has those records
// read and checked (`connection_missing`, `connection_disabled`,
// `connection_host_not_allowed`, `table_missing`, `table_disabled`,
// `tests_missing`, `tests_disabled`, `tests_invalid`, `fleet_missing`,
// `fleet_disabled`, `fleet_expired`, `fleet_invalid`, and
// `unsupported_feature` where the region does not serve those hives yet).
// Requires workflow.get(.mtd) and workflow_policy.get(.mtd).
func (org *Organization) WorkflowPreflight(name, expectedSHA256 string) (*WorkflowPreflight, error) {
	return org.workflowPreflight(context.Background(), name, expectedSHA256)
}
func (org *Organization) workflowPreflight(ctx context.Context, name, expectedSHA256 string) (*WorkflowPreflight, error) {
	if !ValidWorkflowName(name) {
		return nil, workflowRequestError("the workflow name must match %s", workflowNameRe.String())
	}
	if expectedSHA256 != "" && !workflowSHA256Re.MatchString(expectedSHA256) {
		return nil, workflowRequestError("the expected digest must be 64 lowercase hex characters")
	}
	p := &WorkflowPreflight{OID: org.GetOID(), Name: name, Supported: true, Issues: []WorkflowIssue{}}
	srcPath, polPath := WorkflowHive+"/"+name, WorkflowPolicyHive+"/"+name
	// read returns the record, or nil when it is missing, unreadable (an
	// issue) or its hive is not served here (Supported false).
	read := func(hive, path string) (*HiveData, error) {
		var hd HiveData
		err := org.client.reliableRequest(ctx, http.MethodGet, fmt.Sprintf("hive/%s/%s/%s/data", hive, org.GetOID(), name), makeDefaultRequest(&hd))
		if err == nil {
			return &hd, nil
		}
		if unknownHiveAPIError(err) {
			p.Supported = false
			return nil, nil
		}
		if recordNotFound(err) {
			return nil, nil
		}
		if perm, ok := unauthorizedAPIError(err); ok {
			msg := "the credentials may not read this record"
			if perm != "" {
				msg += "; it needs " + perm
			}
			p.issue(path, "unauthorized", msg)
			return nil, nil
		}
		return nil, err
	}
	src, err := read(WorkflowHive, srcPath)
	if err != nil {
		return nil, err
	}
	var pol *HiveData
	if p.Supported {
		if pol, err = read(WorkflowPolicyHive, polPath); err != nil {
			return nil, err
		}
	}
	if !p.Supported {
		p.Issues = []WorkflowIssue{{Path: srcPath, Code: "unsupported_region", Message: "Workflows are not enabled in this organization's region"}}
		return p, nil
	}
	sourceValid := false
	var sourceText string
	var revisions []string
	switch {
	case src != nil:
		p.Source.Present = true
		p.Source.Enabled = src.UsrMtd.Enabled
		if source, isText := src.Data["source"].(string); !isText {
			p.issue(srcPath, "source_invalid", "the stored record has no source text")
		} else {
			sourceText = source
			p.Source.SHA256 = WorkflowSourceSHA256([]byte(source))
			revs, err := workflowRecordRevisions(src.Data)
			if err == nil {
				err = ValidateWorkflowSource([]byte(source))
			}
			if err == nil {
				err = ValidateWorkflowRevisions([]byte(source), revs)
			}
			if err != nil {
				p.issue(srcPath, "source_invalid", err.Error())
			} else {
				revisions = revs
				sourceValid = true
			}
		}
		if !p.Source.Enabled {
			p.issue(srcPath, "source_disabled", "the source record is disabled")
		}
	case !hasIssue(p.Issues, srcPath):
		p.issue(srcPath, "source_missing", "there is no source record")
	}
	approved := false
	startable := false
	switch {
	case pol != nil:
		p.Policy.Present = true
		p.Policy.Enabled = pol.UsrMtd.Enabled
		policy := workflowPolicyFromData(pol.Data)
		p.Policy.SHA256 = policy.SHA256
		p.AllowManual = policy.AllowManual
		p.DRRules = policy.DRRules
		p.AllowSubflow = policy.AllowSubflow
		if !p.Policy.Enabled {
			p.issue(polPath, "policy_disabled", "the policy record is disabled")
		}
		runs, resolved := "", false
		if sourceValid {
			runs, resolved = workflowResolve(sourceText, revisions, p.Policy.SHA256)
		}
		switch {
		case resolved:
			approved = true
			if p.Policy.SHA256 != p.Source.SHA256 {
				p.ApprovedRevision = true
				p.issue(srcPath, "draft_pending", "the policy approves an earlier revision, which runs; the stored source is a draft awaiting approval")
			}
		case p.Source.SHA256 != "" && (sourceValid || p.Policy.SHA256 != p.Source.SHA256):
			p.issue(polPath, "digest_mismatch", "the policy approves another source: neither the stored source nor any revision it keeps has been approved")
		}
		webhook, schedule := workflowSourceTriggers(runs)
		p.Webhook = webhook && policy.WebhookSecret != nil
		p.Schedule = schedule && policy.AllowSchedule
		startable = workflowTriggerIssues(runs, policy, func(code, msg string) { p.issue(polPath, code, msg) })
		if !startable {
			p.issue(polPath, "no_trigger", "nothing can start the workflow: no manual start, D&R rule, allowed schedule, webhook or subflow")
		}
		p.Launch = policy.AllowManual && len(WorkflowSourceLaunches(runs)) > 0
		p.Paused, p.RequireReview, p.RequireTests = policy.Paused, policy.RequireReview, policy.RequireTests
		if p.Paused {
			p.issue(polPath, "paused", "the policy is paused: new starts are refused")
		}
		depsOK, err := org.workflowPreflightDeps(ctx, p, name, policy)
		if err != nil {
			return nil, err
		}
		startable = startable && !p.Paused && depsOK
	case !hasIssue(p.Issues, polPath):
		p.issue(polPath, "policy_missing", "there is no policy record: the workflow is a draft")
	}
	expectedOK := expectedSHA256 == "" || p.Source.SHA256 == expectedSHA256
	if !expectedOK && p.Source.SHA256 != "" {
		p.issue(srcPath, "unexpected_source", "the stored source is not the expected one")
	}
	p.RecordsReady = sourceValid && p.Source.Enabled && p.Policy.Present && p.Policy.Enabled &&
		approved && startable && expectedOK
	return p, nil
}

// workflowPreflightDeps reads the shared records a policy relies on and
// reports what is missing. It returns whether all of them are usable.
func (org *Organization) workflowPreflightDeps(ctx context.Context, p *WorkflowPreflight, name string, policy WorkflowPolicy) (bool, error) {
	ok := true
	read := func(hive, key string) (*HiveData, bool, error) {
		path := hive + "/" + key
		var hd HiveData
		err := org.client.reliableRequest(ctx, http.MethodGet, fmt.Sprintf("hive/%s/%s/%s/data", hive, org.GetOID(), key), makeDefaultRequest(&hd))
		switch {
		case err == nil:
			return &hd, true, nil
		case unknownHiveAPIError(err):
			p.issue(path, "unsupported_feature", "the region does not serve the "+hive+" hive yet")
			return nil, true, nil
		case recordNotFound(err):
			return nil, false, nil
		}
		if perm, isAuth := unauthorizedAPIError(err); isAuth {
			msg := "the credentials may not read this record"
			if perm != "" {
				msg += "; it needs " + perm
			}
			p.issue(path, "unauthorized", msg)
			return nil, true, nil
		}
		return nil, false, err
	}
	hosts := map[string]bool{}
	for _, h := range policy.HTTPHosts {
		hosts[h] = true
	}
	aliases := make([]string, 0, len(policy.SharedConnections))
	for alias := range policy.SharedConnections {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		slug := policy.SharedConnections[alias]
		path := WorkflowConnectionHive + "/" + slug
		if !ValidWorkflowName(slug) {
			p.issue(WorkflowPolicyHive+"/"+name, "policy_invalid", "shared_connections."+alias+" does not name a workflow_connection record")
			ok = false
			continue
		}
		hd, found, err := read(WorkflowConnectionHive, slug)
		if err != nil {
			return false, err
		}
		switch {
		case hd == nil && !found:
			p.issue(path, "connection_missing", "the policy's shared connection "+alias+" names a record that does not exist: its steps fail")
			ok = false
		case hd == nil:
			ok = false
		case !hd.UsrMtd.Enabled:
			p.issue(path, "connection_disabled", "the policy's shared connection "+alias+" is disabled: its steps fail")
			ok = false
		default:
			var c WorkflowSharedConnection
			raw, err := workflowDataJSON(hd.Data)
			if err == nil {
				err = workflowStrictDecode(raw, &c)
			}
			if err == nil {
				err = ValidateWorkflowSharedConnection(c)
			}
			if err != nil {
				p.issue(path, "connection_invalid", "the stored record is invalid: "+err.Error())
				ok = false
			} else if err := c.WorkflowConnection.validate("shared_connections."+alias, hosts); err != nil {
				p.issue(path, "connection_host_not_allowed", err.Error())
				ok = false
			}
		}
	}
	tables := make([]string, 0, len(policy.Tables))
	for t := range policy.Tables {
		tables = append(tables, t)
	}
	sort.Strings(tables)
	for _, t := range tables {
		if !ValidWorkflowName(t) {
			p.issue(WorkflowPolicyHive+"/"+name, "policy_invalid", "tables names a record that is not a slug")
			ok = false
			continue
		}
		hd, found, err := read(WorkflowTableHive, t)
		if err != nil {
			return false, err
		}
		switch {
		case hd == nil && !found:
			p.issue(WorkflowTableHive+"/"+t, "table_missing", "the policy grants a table that does not exist")
			ok = false
		case hd == nil:
			ok = false
		case !hd.UsrMtd.Enabled:
			p.issue(WorkflowTableHive+"/"+t, "table_disabled", "the policy grants a table that is disabled")
			ok = false
		}
	}
	fleets := make([]string, 0, len(policy.Fleets))
	for f := range policy.Fleets {
		fleets = append(fleets, f)
	}
	sort.Strings(fleets)
	for _, f := range fleets {
		path := WorkflowFleetHive + "/" + f
		if !ValidWorkflowName(f) {
			p.issue(WorkflowPolicyHive+"/"+name, "policy_invalid", "fleets names a record that is not a slug")
			ok = false
			continue
		}
		hd, found, err := read(WorkflowFleetHive, f)
		if err != nil {
			return false, err
		}
		switch {
		case hd == nil && !found:
			p.issue(path, "fleet_missing", "the policy uses a fleet that does not exist: its organization-targeted steps are refused")
			ok = false
		case hd == nil:
			ok = false
		case !hd.UsrMtd.Enabled:
			p.issue(path, "fleet_disabled", "the policy uses a fleet that is disabled: its organization-targeted steps are refused")
			ok = false
		case workflowRecordExpired(hd.UsrMtd):
			p.issue(path, "fleet_expired", "the policy uses a fleet that has expired: its organization-targeted steps are refused")
			ok = false
		default:
			raw, err := workflowDataJSON(hd.Data)
			var fl WorkflowOrgFleet
			if err == nil {
				fl, err = decodeWorkflowOrgFleet(raw)
			}
			if err == nil {
				err = ValidateWorkflowOrgFleet(org.GetOID(), fl)
			}
			if err != nil {
				p.issue(path, "fleet_invalid", "the stored record is invalid: "+err.Error())
				ok = false
			}
		}
	}
	if policy.RequireTests {
		path := WorkflowLibraryHive + "/" + name
		hd, found, err := read(WorkflowLibraryHive, name)
		if err != nil {
			return false, err
		}
		switch {
		case hd == nil && !found:
			p.issue(path, "tests_missing", "the policy requires tests but the workflow has no tests record: new starts are refused")
			ok = false
		case hd == nil:
			ok = false
		case !hd.UsrMtd.Enabled:
			p.issue(path, "tests_disabled", "the policy requires tests but the tests record is disabled: new starts are refused")
			ok = false
		default:
			var it WorkflowLibraryItem
			raw, err := workflowDataJSON(hd.Data)
			if err == nil {
				err = workflowStrictDecode(raw, &it)
			}
			if err == nil {
				err = ValidateWorkflowLibraryItem(name, it)
			}
			if err == nil && it.Kind != WorkflowLibraryTests {
				err = errors.New("the record is not a tests record")
			}
			if err != nil {
				p.issue(path, "tests_invalid", "the tests record cannot be used: "+err.Error())
				ok = false
			}
		}
	}
	return ok, nil
}

// workflowPolicyFromData reads a stored policy, field by field, so that one
// malformed field does not hide the others.
func workflowPolicyFromData(d Dict) WorkflowPolicy {
	var p WorkflowPolicy
	p.SHA256, _ = d["sha256"].(string)
	p.AllowManual, _ = d["allow_manual"].(bool)
	p.AllowSchedule, _ = d["allow_schedule"].(bool)
	p.AllowSubflow, _ = d["allow_subflow"].(bool)
	p.RequireReview, _ = d["require_review"].(bool)
	p.RequireTests, _ = d["require_tests"].(bool)
	p.Paused, _ = d["paused"].(bool)
	p.Owner, _ = d["owner"].(string)
	if s, ok := d["webhook_secret"].(string); ok && s != "" {
		p.WebhookSecret = &s
	}
	p.DRRules = workflowStrings(d["dr_rules"])
	p.HTTPHosts = workflowStrings(d["http_hosts"])
	p.SharedConnections = workflowStringMap(d["shared_connections"])
	p.Tables = workflowStringMap(d["tables"])
	p.Fleets = workflowFleetsFromData(d["fleets"])
	return p
}

// workflowStrings reads the strings of a stored list, skipping others.
func workflowStrings(v interface{}) []string {
	var out []string
	switch list := v.(type) {
	case []interface{}:
		for _, r := range list {
			if s, ok := r.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, list...)
	}
	return out
}

// workflowStringMap reads the string values of a stored object, skipping
// others.
func workflowStringMap(v interface{}) map[string]string {
	var out map[string]string
	switch m := v.(type) {
	case map[string]interface{}:
		for k, val := range m {
			if s, ok := val.(string); ok {
				if out == nil {
					out = map[string]string{}
				}
				out[k] = s
			}
		}
	case map[string]string:
		for k, val := range m {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = val
		}
	}
	return out
}

func hasIssue(issues []WorkflowIssue, path string) bool {
	for _, i := range issues {
		if i.Path == path {
			return true
		}
	}
	return false
}

// WorkflowFleetResult is one org's answer in WorkflowFleetPreflight.
type WorkflowFleetResult struct {
	OID       string             `json:"oid"`
	Preflight *WorkflowPreflight `json:"preflight,omitempty"`
	// Error is set when the org could not be checked at all.
	Error string `json:"error,omitempty"`
}

// WorkflowFleetPreflight runs WorkflowPreflight in each org given, and only
// those: the caller names the fleet explicitly. At most concurrency orgs are
// checked at once (8 when concurrency < 1). Results are in the order given.
// It reads only; nothing is written or run. Orgs in regions without Workflows
// come back with Supported false, never as failures, so one list can span
// regions.
func WorkflowFleetPreflight(ctx context.Context, orgs []*Organization, name, expectedSHA256 string, concurrency int) []WorkflowFleetResult {
	if concurrency < 1 {
		concurrency = 8
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out := make([]WorkflowFleetResult, len(orgs))
	sem := make(chan struct{}, min(len(orgs), concurrency))
	var wg sync.WaitGroup
	for i, org := range orgs {
		if org == nil {
			out[i] = WorkflowFleetResult{Error: "no organization"}
			continue
		}
		out[i].OID = org.GetOID()
		if ctx.Err() != nil {
			out[i].Error = ctx.Err().Error()
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			out[i].Error = ctx.Err().Error()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			p, err := org.workflowPreflight(ctx, name, expectedSHA256)
			if err != nil {
				out[i].Error = "workflow preflight failed"
				if ctx.Err() != nil {
					out[i].Error = ctx.Err().Error()
				}
				return
			}
			out[i].Preflight = p
		}()
	}
	wg.Wait()
	return out
}

// CheckWorkflowSyncConfig checks, locally and without any API call, the
// workflow and workflow_policy records of a sync configuration before it is
// pushed: every source is a string that passes ValidateWorkflowSource, and
// every policy approves the digest of the source the same configuration
// carries. A policy whose workflow is not in the configuration
// (`source_not_in_config`) and a source without a policy (`policy_missing`, a
// draft) are reported too; whether they matter is the caller's call. Issues
// are sorted by path. Fleet and delegation records are checked too
// (CheckWorkflowSyncConfigFor also checks them against the organization).
func CheckWorkflowSyncConfig(conf OrgConfig) []WorkflowIssue {
	return CheckWorkflowSyncConfigFor("", conf)
}

// CheckWorkflowSyncConfigFor is CheckWorkflowSyncConfig for the
// configuration of the organization oid: a workflow_fleet record must not
// list oid itself, and a workflow_delegation record must not grant it.
func CheckWorkflowSyncConfigFor(oid string, conf OrgConfig) []WorkflowIssue {
	issues := []WorkflowIssue{}
	add := func(path, code, msg string) {
		issues = append(issues, WorkflowIssue{Path: path, Code: code, Message: msg})
	}
	type syncSource struct {
		source    string
		revisions []string
	}
	digests := map[string]string{}
	sources := map[string]syncSource{}
	for name, rec := range conf.Hives[WorkflowHive] {
		path := "hives." + WorkflowHive + "." + name
		if !ValidWorkflowName(name) {
			add(path, "invalid_name", "the record name must match "+workflowNameRe.String())
		}
		for field := range rec.Data {
			if field != "source" && field != "revisions" {
				add(path+".data."+field, "unknown_field", "a workflow record holds only source and revisions")
			}
		}
		source, ok := rec.Data["source"].(string)
		if !ok {
			add(path+".data.source", "source_invalid", "source must be the workflow definition as a string of JSON text")
			continue
		}
		if err := ValidateWorkflowSource([]byte(source)); err != nil {
			add(path+".data.source", "source_invalid", err.Error())
		}
		revisions, err := workflowRecordRevisions(rec.Data)
		if err == nil {
			err = ValidateWorkflowRevisions([]byte(source), revisions)
		}
		if err != nil {
			add(path+".data.revisions", "revisions_invalid", err.Error())
			revisions = nil
		}
		digests[name] = WorkflowSourceSHA256([]byte(source))
		sources[name] = syncSource{source: source, revisions: revisions}
	}
	for name, rec := range conf.Hives[WorkflowPolicyHive] {
		path := "hives." + WorkflowPolicyHive + "." + name
		if !ValidWorkflowName(name) {
			add(path, "invalid_name", "the record name must match "+workflowNameRe.String())
		}
		sha, _ := rec.Data["sha256"].(string)
		if !workflowSHA256Re.MatchString(sha) {
			add(path+".data.sha256", "policy_invalid", "sha256 must be 64 lowercase hex characters")
			continue
		}
		var policy WorkflowPolicy
		if raw, err := json.Marshal(rec.Data); err != nil || json.Unmarshal(raw, &policy) != nil {
			add(path+".data", "policy_invalid", "the policy's fields do not have the expected types")
			policy = workflowPolicyFromData(rec.Data)
		} else if err := policy.validate(); err != nil {
			add(path+".data", "policy_invalid", err.Error())
		}
		want, ok := digests[name]
		switch {
		case !ok:
			if _, inConfig := conf.Hives[WorkflowHive]; inConfig {
				add(path, "source_not_in_config", "the configuration has no source for this policy")
			}
			continue
		case want != sha:
			s := sources[name]
			if _, inHistory := workflowResolve(s.source, s.revisions, sha); inHistory {
				add(path+".data.sha256", "approved_revision", "the policy approves an earlier revision, which runs; the source in this configuration (its digest is "+want+") is a draft")
			} else {
				add(path+".data.sha256", "digest_mismatch", "the policy approves neither the source in this configuration (its digest is "+want+") nor any of its revisions")
				continue
			}
		}
		s := sources[name]
		runs, _ := workflowResolve(s.source, s.revisions, sha)
		workflowTriggerIssues(runs, policy, func(code, msg string) { add(path, code, msg) })
	}
	checkWorkflowSharedSyncConfig(conf, add)
	checkWorkflowOrgSyncConfig(oid, conf, add)
	if _, inConfig := conf.Hives[WorkflowPolicyHive]; inConfig {
		for name := range digests {
			if _, ok := conf.Hives[WorkflowPolicyHive][name]; !ok {
				add("hives."+WorkflowPolicyHive+"."+name, "policy_missing", "the configuration has no policy for this source: it will not run")
			}
		}
	}
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Path != issues[j].Path {
			return issues[i].Path < issues[j].Path
		}
		return issues[i].Code < issues[j].Code
	})
	return issues
}
