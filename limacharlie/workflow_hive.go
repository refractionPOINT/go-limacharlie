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
// applied after every KnownHives hive, in this order.
var OptInSyncHives = []string{
	WorkflowHive,
	WorkflowPolicyHive,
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
}

// WorkflowSourceRecord is a workflow hive record.
type WorkflowSourceRecord struct {
	Name string
	// Source is the stored source, byte for byte.
	Source string
	// SHA256 is WorkflowSourceSHA256(Source).
	SHA256 string
	UsrMtd UsrMtd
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
// `inputs` an object and `steps` a non-empty array of objects. The engine
// checks the rest (WorkflowValidate). Errors never quote the source.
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
	if s := string(bytes.TrimSpace(top["schema"])); s != "1" {
		return fmt.Errorf("source.schema is required and must be 1")
	}
	if workflowJSONKind(top["inputs"]) != '{' {
		return fmt.Errorf("source.inputs must be an object ({} when the workflow takes none)")
	}
	if workflowJSONKind(top["steps"]) != '[' {
		return fmt.Errorf("source.steps must be an array of steps")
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

// validate checks the policy's digest locally; the hive checks the rest.
func (p WorkflowPolicy) validate() error {
	if !workflowSHA256Re.MatchString(p.SHA256) {
		return fmt.Errorf("sha256 must be 64 lowercase hex characters: WorkflowSourceSHA256 of the source it approves")
	}
	return nil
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
	return &WorkflowSourceRecord{Name: name, Source: source, SHA256: WorkflowSourceSHA256([]byte(source)), UsrMtd: hd.UsrMtd, ETag: hd.SysMtd.Etag}, nil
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
	return &WorkflowPolicyRecord{Name: name, Policy: p, UsrMtd: hd.UsrMtd, ETag: hd.SysMtd.Etag}, nil
}

// workflowPut creates a record (etag "") that must not exist yet, or updates
// one that must still be at etag. usrMtd nil keeps the stored metadata on an
// update and enables a new record. The write is a compare-and-swap on the
// version: a concurrent writer is never overwritten. A create is guarded by
// the read only (Hive has no create-only write), so two creators racing on a
// new name can both pass it; the last one wins.
func (org *Organization) workflowPut(hive, name string, data Dict, etag string, usrMtd *UsrMtd) error {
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
	mtd := UsrMtd{Enabled: true}
	if usrMtd != nil {
		mtd = *usrMtd
	} else if err == nil {
		mtd = current.UsrMtd
	}
	werr := org.writeCASHive(ha, SyncHiveData{Data: data, UsrMtd: mtd}, etag)
	if werr != nil && strings.Contains(werr.Error(), "ETAG_MISMATCH") {
		return fmt.Errorf("%w: %v", ErrWorkflowRecordChanged, werr)
	}
	return werr
}

// WorkflowPutSource stores a workflow's source, byte for byte. It is checked
// locally first (ValidateWorkflowSource). With etag "" it creates the record
// and fails with ErrWorkflowRecordExists if there is one; otherwise it updates
// the record only while it is still at etag. usrMtd nil keeps the stored
// metadata (a new record is enabled).
//
// It never touches the policy. A changed source does not run until a policy
// writer stores WorkflowSourceSHA256(source) in the workflow's policy.
// Requires workflow.set and workflow.set.mtd (and workflow.get to read the
// current version).
func (org *Organization) WorkflowPutSource(name string, source []byte, etag string, usrMtd *UsrMtd) error {
	if err := ValidateWorkflowSource(source); err != nil {
		return workflowRequestError("%v", err)
	}
	return org.workflowPut(WorkflowHive, name, Dict{"source": string(source)}, etag, usrMtd)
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
	// RecordsReady is true when both records are present and enabled, the source
	// passes the hive's checks and the policy approves its exact digest (and,
	// when an expected digest was given, it is that one).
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
// records the credentials may not read (`unauthorized`). Requires
// workflow.get(.mtd) and workflow_policy.get(.mtd).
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
	switch {
	case src != nil:
		p.Source.Present = true
		p.Source.Enabled = src.UsrMtd.Enabled
		if source, isText := src.Data["source"].(string); !isText {
			p.issue(srcPath, "source_invalid", "the stored record has no source text")
		} else {
			p.Source.SHA256 = WorkflowSourceSHA256([]byte(source))
			if err := ValidateWorkflowSource([]byte(source)); err != nil {
				p.issue(srcPath, "source_invalid", err.Error())
			} else {
				sourceValid = true
			}
		}
		if !p.Source.Enabled {
			p.issue(srcPath, "source_disabled", "the source record is disabled")
		}
	case !hasIssue(p.Issues, srcPath):
		p.issue(srcPath, "source_missing", "there is no source record")
	}
	switch {
	case pol != nil:
		p.Policy.Present = true
		p.Policy.Enabled = pol.UsrMtd.Enabled
		p.Policy.SHA256, _ = pol.Data["sha256"].(string)
		p.AllowManual, _ = pol.Data["allow_manual"].(bool)
		if rules, ok := pol.Data["dr_rules"].([]interface{}); ok {
			for _, r := range rules {
				if s, ok := r.(string); ok {
					p.DRRules = append(p.DRRules, s)
				}
			}
		}
		if !p.Policy.Enabled {
			p.issue(polPath, "policy_disabled", "the policy record is disabled")
		}
		if !p.AllowManual && len(p.DRRules) == 0 {
			p.issue(polPath, "no_trigger", "the policy allows no manual start and names no D&R rule")
		}
		if p.Source.SHA256 != "" && p.Policy.SHA256 != p.Source.SHA256 {
			p.issue(polPath, "digest_mismatch", "the policy approves another source: the stored source has not been approved")
		}
	case !hasIssue(p.Issues, polPath):
		p.issue(polPath, "policy_missing", "there is no policy record: the workflow is a draft")
	}
	expectedOK := expectedSHA256 == "" || p.Source.SHA256 == expectedSHA256
	if !expectedOK && p.Source.SHA256 != "" {
		p.issue(srcPath, "unexpected_source", "the stored source is not the expected one")
	}
	p.RecordsReady = sourceValid && p.Source.Enabled && p.Policy.Present && p.Policy.Enabled &&
		p.Policy.SHA256 == p.Source.SHA256 && (p.AllowManual || len(p.DRRules) > 0) && expectedOK
	return p, nil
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
// are sorted by path.
func CheckWorkflowSyncConfig(conf OrgConfig) []WorkflowIssue {
	issues := []WorkflowIssue{}
	add := func(path, code, msg string) {
		issues = append(issues, WorkflowIssue{Path: path, Code: code, Message: msg})
	}
	digests := map[string]string{}
	for name, rec := range conf.Hives[WorkflowHive] {
		path := "hives." + WorkflowHive + "." + name
		if !ValidWorkflowName(name) {
			add(path, "invalid_name", "the record name must match "+workflowNameRe.String())
		}
		for field := range rec.Data {
			if field != "source" {
				add(path+".data."+field, "unknown_field", "a workflow record holds only source")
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
		digests[name] = WorkflowSourceSHA256([]byte(source))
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
		want, ok := digests[name]
		switch {
		case !ok:
			if _, inConfig := conf.Hives[WorkflowHive]; inConfig {
				add(path, "source_not_in_config", "the configuration has no source for this policy")
			}
		case want != sha:
			add(path+".data.sha256", "digest_mismatch", "the policy does not approve the source in this configuration (its digest is "+want+")")
		}
	}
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
