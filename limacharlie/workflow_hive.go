package limacharlie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"
	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

const (
	// WorkflowHive holds one record per workflow: a v2 candidate and profiles.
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
// tables, sources, the library and the policies that use them.
var OptInSyncHives = []string{
	WorkflowConnectionHive,
	WorkflowTableHive,
	WorkflowHive,
	WorkflowLibraryHive,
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
	delete(hives, WorkflowHive)
	if source {
		hives[WorkflowHive] = true
	}
	delete(hives, WorkflowPolicyHive)
	if policy {
		hives[WorkflowPolicyHive] = true
	}
	opts.SyncHives = hives
	return opts
}

var ErrWorkflowRecordChanged = errors.New("workflow record changed (ETAG_MISMATCH)")
var ErrWorkflowRecordExists = errors.New("workflow record already exists (ETAG_MISMATCH)")

type WorkflowPolicy = wf.Policy
type WorkflowCandidate struct {
	Version                 int                        `json:"version"`
	CandidateArtifactSHA256 string                     `json:"candidate_artifact_sha256"`
	Profiles                map[string]WorkflowProfile `json:"profiles"`
}

type WorkflowProfile struct {
	Connections map[string]string `json:"connections,omitzero"`
	Tables      map[string]string `json:"tables,omitzero"`
	Targets     map[string]string `json:"targets,omitzero"`
	Config      map[string]any    `json:"config,omitzero"`
	Children    map[string]string `json:"children,omitzero"`
}

type WorkflowApproval struct {
	Profile       string `json:"profile"`
	ReleaseSHA256 string `json:"release_sha256"`
	ProofSHA256   string `json:"proof_sha256"`
	Revision      string `json:"revision"`
	PolicyETag    string `json:"policy_etag"`
}

type WorkflowIssue struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func workflowObject(raw []byte) bool {
	v, e := wf.Parse(raw)
	_, ok := v.(wf.Object)
	return e == nil && ok
}

func workflowEqual(a, b any) bool {
	x, e := wf.Canonical(a)
	y, f := wf.Canonical(b)
	return e == nil && f == nil && bytes.Equal(x, y)
}

func workflowGrants(data wf.Object) wf.Object {
	out := maps.Clone(data)
	delete(out, "version")
	delete(out, "approved_artifact_sha256")
	delete(out, "bindings_sha256")
	return out
}

// ParseWorkflowCandidate rejects ambiguous fields before converting to Go maps.
func ParseWorkflowCandidate(raw []byte, oid string) (WorkflowCandidate, error) {
	var c WorkflowCandidate
	fail := func() (WorkflowCandidate, error) { return WorkflowCandidate{}, ErrWorkflowRequest }
	if len(raw) > 3<<20 || !workflowObject(raw) || json.Unmarshal(raw, &c) != nil || c.Version != 2 || len(c.Profiles) > 32 || c.Profiles == nil || !workflowSHA256Re.MatchString(c.CandidateArtifactSHA256) {
		return fail()
	}
	v, _ := wf.Parse(raw)
	m := v.(wf.Object)
	profiles, ok := m["profiles"].(wf.Object)
	if !ok || len(m) != 3 || m["version"] != float64(2) || m["candidate_artifact_sha256"] != c.CandidateArtifactSHA256 {
		return fail()
	}
	for name, p := range c.Profiles {
		fields, ok := profiles[name].(wf.Object)
		b, _ := wf.Canonical(fields)
		if !ok || !ValidWorkflowName(name) || len(b) > 65536 {
			return fail()
		}
		for k, value := range fields {
			obj, ok := value.(wf.Object)
			if !ok {
				return fail()
			}
			switch k {
			case "connections", "tables", "targets", "children":
			case "config":
				if !workflowSafeAuthoring(obj, true, false, true) {
					return fail()
				}
			default:
				return fail()
			}
		}
		for _, records := range []map[string]string{p.Connections, p.Tables} {
			for alias, record := range records {
				if !ValidWorkflowName(alias) || !ValidWorkflowName(record) {
					return fail()
				}
			}
		}
		for alias, target := range p.Targets {
			if !ValidWorkflowName(alias) || !ValidWorkflowOID(target) || target == oid {
				return fail()
			}
		}
		for alias, sha := range p.Children {
			if !ValidWorkflowName(alias) || !workflowSHA256Re.MatchString(sha) {
				return fail()
			}
		}
	}
	return c, nil
}

func workflowPolicyRefs(p wf.Object, oid string) bool {
	valid := func(x any) bool { s, _ := x.(string); return workflowSecretRef("secret", s) == nil }
	for _, k := range []string{"identity", "webhook_secret"} {
		if v, ok := p[k]; ok && !valid(v) {
			return false
		}
	}
	targets, _ := p["targets"].(wf.Object)
	for key, x := range targets {
		t, _ := x.(wf.Object)
		s, _ := t["oid"].(string)
		if !ValidWorkflowName(key) || !ValidWorkflowOID(s) || s == oid || !valid(t["api_key"]) {
			return false
		}
	}
	conns, _ := p["connections"].(wf.Object)
	for key, x := range conns {
		c, _ := x.(wf.Object)
		if !ValidWorkflowName(key) || !valid(c["secret"]) {
			return false
		}
	}
	return true
}

func ParseWorkflowPolicy(raw []byte, oid string) (wf.Policy, error) {
	if len(raw) > 1<<20 {
		return wf.Policy{}, ErrWorkflowRequest
	}
	p, e := wf.Decode[wf.Policy](raw)
	type plain wf.Policy
	var check plain
	if e != nil || json.Unmarshal(raw, &check) != nil {
		return wf.Policy{}, ErrWorkflowRequest
	}
	m, _ := wf.Parse(raw)
	obj := m.(wf.Object)
	if !workflowPolicyRefs(obj, oid) || !workflowEqual(p, obj) {
		return wf.Policy{}, ErrWorkflowRequest
	}
	hosts := map[string]bool{}
	for _, host := range p.HttpHosts {
		if !workflowPublicHost(host) {
			return wf.Policy{}, ErrWorkflowRequest
		}
		hosts[host] = true
	}
	for _, c := range p.Connections {
		if WorkflowConnection(c).validate("connection", hosts) != nil {
			return wf.Policy{}, ErrWorkflowRequest
		}
	}
	if limits, ok := obj["limits"].(wf.Object); ok {
		cap := map[string]float64{"run_seconds": 2592000, "max_logical_operations": 4096, "max_parallel_jobs": 16, "max_activity_attempts": 4, "ai_tokens": 2147483647, "provider_calls": 2147483647}
		for k, v := range limits {
			switch n := v.(type) {
			case float64:
				if n <= 0 || n > cap[k] {
					return wf.Policy{}, ErrWorkflowRequest
				}
			case string:
				i, e := strconv.ParseUint(n, 10, 63)
				if e != nil || i == 0 {
					return wf.Policy{}, ErrWorkflowRequest
				}
			}
		}
	}
	if c := p.Capture; c != nil && (len(c.Fields) < 1 || len(c.Fields) > 256 || c.RetentionSeconds < 60 || c.RetentionSeconds > 2592000) {
		return wf.Policy{}, ErrWorkflowRequest
	}
	return p, nil
}

func workflowPolicy(data Dict, oid string) (wf.Policy, error) {
	raw, e := json.Marshal(data)
	if e != nil {
		return wf.Policy{}, ErrWorkflowRequest
	}
	return ParseWorkflowPolicy(raw, oid)
}

func workflowHivePath(org *Organization, hive, name string) string {
	return "hive/" + hive + "/" + org.GetOID() + "/" + name + "/data"
}

func (org *Organization) workflowRead(ctx context.Context, hive, name string) (*HiveData, error) {
	if !ValidWorkflowName(name) || !isWorkflowHive(hive) {
		return nil, ErrWorkflowRequest
	}
	b, e := org.workflowHTTP(ctx, "hive", "GET", workflowHivePath(org, hive, name), nil, nil, 5<<20, false, 200)
	if e != nil {
		return nil, e
	}
	var hd HiveData
	if !workflowObject(b) || json.Unmarshal(b, &hd) != nil || hd.Data == nil || hd.SysMtd.Etag == "" || hd.SysMtd.Etag == "0" {
		return nil, ErrWorkflowIncomplete
	}
	var data struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(b, &data) != nil {
		return nil, ErrWorkflowIncomplete
	}
	switch hive {
	case WorkflowHive:
		_, e = ParseWorkflowCandidate(data.Data, org.GetOID())
	case WorkflowPolicyHive:
		_, e = ParseWorkflowPolicy(data.Data, org.GetOID())
	}
	if e != nil {
		return nil, ErrWorkflowIncomplete
	}
	return &hd, nil
}

func (org *Organization) workflowGet(hive, name string) (*HiveData, error) {
	return org.workflowRead(context.Background(), hive, name)
}

func (org *Organization) WorkflowGetCandidate(ctx context.Context, name string) (*WorkflowSharedRecord[WorkflowCandidate], error) {
	h, e := org.workflowRead(ctx, WorkflowHive, name)
	if e != nil {
		return nil, e
	}
	b, _ := json.Marshal(h.Data)
	c, e := ParseWorkflowCandidate(b, org.GetOID())
	if e != nil {
		return nil, e
	}
	return &WorkflowSharedRecord[WorkflowCandidate]{Name: name, Data: c, ETag: h.SysMtd.Etag, UsrMtd: h.UsrMtd}, nil
}

func (org *Organization) WorkflowGetPolicy(name string) (*WorkflowSharedRecord[wf.Policy], error) {
	h, e := org.workflowGet(WorkflowPolicyHive, name)
	if e != nil {
		return nil, e
	}
	p, e := workflowPolicy(h.Data, org.GetOID())
	if e != nil {
		return nil, e
	}
	return &WorkflowSharedRecord[wf.Policy]{Name: name, Data: p, ETag: h.SysMtd.Etag, UsrMtd: h.UsrMtd}, nil
}

func workflowEnabled(h *HiveData) bool {
	return h != nil && h.UsrMtd.Enabled && (h.UsrMtd.Expiry == 0 || h.UsrMtd.Expiry > time.Now().UnixMilli())
}

// The direct Hive endpoint accepts a form with JSON data and metadata. The
// etag always comes from the planned read, never from a retry.
func (org *Organization) workflowCAS(ctx context.Context, hive, name string, data any, etag string, mtd UsrMtd) error {
	if !isWorkflowHive(hive) || !ValidWorkflowName(name) || etag == "0" {
		return ErrWorkflowRequest
	}
	create := etag == ""
	if create {
		etag = "create-only: the record must not exist"
	}
	b, e := wf.Canonical(data)
	if e != nil {
		return ErrWorkflowRequest
	}
	m, e := wf.Canonical(mtd)
	if e != nil {
		return ErrWorkflowRequest
	}
	form := url.Values{"data": {string(b)}, "usr_mtd": {string(m)}, "etag": {etag}}
	raw, e := org.workflowHTTP(ctx, "hive", "POST", workflowHivePath(org, hive, name), []byte(form.Encode()), http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, 64<<10, true, 200)
	if e != nil {
		if create && errors.Is(e, ErrWorkflowRecordChanged) {
			return ErrWorkflowRecordExists
		}
		return e
	}
	if !workflowObject(raw) {
		return &WorkflowError{Code: "invalid_response", Unknown: true}
	}
	return nil
}

func (org *Organization) workflowSave(ctx context.Context, hive, name string, data any, etag string, mtd *UsrMtd) error {
	meta := UsrMtd{Enabled: true}
	if etag != "" {
		h, e := org.workflowRead(ctx, hive, name)
		if e != nil {
			return e
		}
		if h.SysMtd.Etag != etag {
			return ErrWorkflowRecordChanged
		}
		meta = h.UsrMtd
	}
	if mtd != nil {
		meta = *mtd
	}
	return org.workflowCAS(ctx, hive, name, data, etag, meta)
}

func (org *Organization) workflowPut(hive, name string, data Dict, etag string, mtd *UsrMtd) error {
	if hive == WorkflowPolicyHive || hive == WorkflowHive {
		return ErrWorkflowRequest
	}
	return org.workflowSave(context.Background(), hive, name, data, etag, mtd)
}

func (org *Organization) WorkflowPutCandidate(ctx context.Context, name string, c WorkflowCandidate, etag string, mtd *UsrMtd) error {
	b, e := wf.Canonical(c)
	if e != nil {
		return ErrWorkflowRequest
	}
	if _, e := ParseWorkflowCandidate(b, org.GetOID()); e != nil {
		return e
	}
	return org.workflowSave(ctx, WorkflowHive, name, c, etag, mtd)
}

func (a WorkflowApproval) matches(r *wf.Release) bool {
	return r != nil && ValidWorkflowName(a.Profile) && r.ReleaseSHA256 == a.ReleaseSHA256 && r.ProofSHA256 == a.ProofSHA256 && r.Revision == a.Revision && a.PolicyETag != ""
}

func (org *Organization) workflowPrepare(ctx context.Context, name, profile, artifact, etag string, data wf.Object) (*wf.Release, error) {
	b, e := wf.Canonical(workflowGrants(data))
	if e != nil {
		return nil, ErrWorkflowRequest
	}
	proposed, e := wf.Decode[wf.ProposedPolicy](b)
	if e != nil {
		return nil, ErrWorkflowRequest
	}
	return org.WorkflowPrepareRelease(ctx, wf.PrepareReleaseRequest{Workflow: name, Profile: profile, ArtifactSHA256: artifact, PolicyEtag: etag, ProposedPolicy: proposed, IdempotencyKey: uuid.NewString()})
}

func (org *Organization) workflowReady(ctx context.Context, name string, a WorkflowApproval, p wf.Policy) error {
	r, e := org.WorkflowGetRelease(ctx, wf.GetReleaseRequest{ReleaseSHA256: a.ReleaseSHA256})
	if e != nil {
		return e
	}
	if !a.matches(r) || r.Workflow != name || r.State != "ready" || len(r.Blockers) != 0 || !workflowEqual(p, r.Policy) {
		return ErrWorkflowRecordChanged
	}
	return nil
}

// WorkflowPinPolicy requires explicit proof and revision pins and a fresh
// prepare against the requested Hive version. Only "0" allows creation.
func (org *Organization) WorkflowPinPolicy(ctx context.Context, name string, p wf.Policy, a WorkflowApproval, metadata *UsrMtd) error {
	var data wf.Object
	raw, e := wf.Canonical(p)
	if e != nil || json.Unmarshal(raw, &data) != nil {
		return ErrWorkflowRequest
	}
	if _, e := ParseWorkflowPolicy(raw, org.GetOID()); e != nil || !ValidWorkflowName(a.Profile) || a.PolicyETag == "" {
		return ErrWorkflowRequest
	}
	etag := a.PolicyETag
	if etag == "0" {
		etag = ""
	}
	candidate, e := org.WorkflowGetCandidate(ctx, name)
	if e != nil {
		return e
	}
	if _, ok := candidate.Data.Profiles[a.Profile]; !ok || candidate.Data.CandidateArtifactSHA256 != p.ApprovedArtifactSHA256 {
		return ErrWorkflowRecordChanged
	}
	r, e := org.workflowPrepare(ctx, name, a.Profile, p.ApprovedArtifactSHA256, a.PolicyETag, data)
	if e != nil {
		return e
	}
	if !a.matches(r) || !workflowEqual(p, r.Policy) || len(r.Blockers) > 0 || r.State != "ready" && r.State != "prepared" {
		return ErrWorkflowRecordChanged
	}
	if e := org.workflowReady(ctx, name, a, p); e != nil {
		return e
	}
	current, e := org.WorkflowGetCandidate(ctx, name)
	if e != nil {
		return e
	}
	if current.ETag != candidate.ETag {
		return ErrWorkflowRecordChanged
	}
	e = org.workflowSave(ctx, WorkflowPolicyHive, name, p, etag, metadata)
	if e != nil && !IsWorkflowOutcomeUnknown(e) {
		return e
	}
	stored, readErr := org.workflowRead(ctx, WorkflowPolicyHive, name)
	if readErr != nil || stored.SysMtd.Etag == etag || !workflowEqual(stored.Data, p) || metadata != nil && !workflowEqual(*metadata, stored.UsrMtd) {
		return &WorkflowError{Code: "outcome_unknown", Unknown: true}
	}
	if !workflowEnabled(stored) {
		return nil
	}
	return org.workflowReconcile(ctx, name, a.ReleaseSHA256, stored.SysMtd.Etag, p)
}

// Reconciliation registers the schedule using the newly committed version.
// A failure does not undo Hive. The same operation can be resumed explicitly.
func (org *Organization) workflowReconcile(ctx context.Context, name, release, etag string, p wf.Policy) error {
	key, _ := wf.Digest([]string{"reconcile", org.GetOID(), name, release, etag})
	r, e := org.WorkflowReconcileRelease(ctx, wf.ReconcileReleaseRequest{Workflow: name, ReleaseSHA256: release, PolicyEtag: etag, IdempotencyKey: key})
	if e != nil {
		return e
	}
	if r.State != "ready" || len(r.Blockers) > 0 || !workflowEqual(r.Policy, p) {
		return ErrWorkflowRecordChanged
	}
	return nil
}

func CheckWorkflowSyncConfig(conf OrgConfig) []WorkflowIssue {
	return CheckWorkflowSyncConfigFor("", conf)
}

func CheckWorkflowSyncConfigFor(oid string, conf OrgConfig) []WorkflowIssue {
	var issues []WorkflowIssue
	add := func(path, code, msg string) { issues = append(issues, WorkflowIssue{path, code, msg}) }
	checkWorkflowSharedSyncConfig(conf, add)
	for _, hive := range []string{WorkflowHive, WorkflowPolicyHive} {
		for name, rec := range conf.Hives[hive] {
			path := "hives." + hive + "." + name
			if !ValidWorkflowName(name) {
				add(path, "invalid_name", "invalid workflow name")
			}
			if hive == WorkflowHive {
				raw, e := json.Marshal(rec.Data)
				_, err := ParseWorkflowCandidate(raw, oid)
				if e != nil || err != nil {
					add(path, "invalid_candidate", "invalid candidate or profile")
				}
			} else {
				p, e := workflowPolicy(rec.Data, oid)
				if e != nil {
					add(path, "invalid_policy", "invalid policy or release pins")
					continue
				}
				if src, ok := conf.Hives[WorkflowHive][name]; ok && src.Data["candidate_artifact_sha256"] != p.ApprovedArtifactSHA256 {
					add(path, "digest_mismatch", "policy does not match the selected candidate")
				}
			}
		}
	}
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].Path == issues[j].Path {
			return issues[i].Code < issues[j].Code
		}
		return issues[i].Path < issues[j].Path
	})
	return issues
}

func (org *Organization) workflowCheckPush(conf OrgConfig, opts SyncOptions) error {
	selected := OrgConfig{Hives: orgSyncHives{}}
	for _, h := range OptInSyncHives {
		if !opts.SyncHives[h] {
			continue
		}
		if opts.IsForce || opts.IsIgnoreInaccessible || opts.ContinuePastRefusedRecords || opts.SkipUnauthorizedHives {
			return workflowRequestError("workflow sync requires complete, non-pruning writes")
		}
		if records, ok := conf.Hives[h]; ok {
			selected.Hives[h] = records
		}
	}
	if len(selected.Hives) == 0 {
		return nil
	}
	if issues := CheckWorkflowSyncConfigFor(org.GetOID(), selected); len(issues) > 0 {
		return workflowRequestError("workflow sync: %s", issues[0].Code)
	}
	for name, rec := range selected.Hives[WorkflowPolicyHive] {
		a, ok := opts.WorkflowApprovals[name]
		if !ok || a.PolicyETag == "" || !ValidWorkflowName(a.Profile) {
			return workflowRequestError("explicit workflow approval required")
		}
		p, e := workflowPolicy(rec.Data, org.GetOID())
		if e != nil {
			return e
		}
		if e := org.workflowReady(context.Background(), name, a, p); e != nil {
			return e
		}
		if rec, included := selected.Hives[WorkflowHive][name]; included {
			raw, _ := json.Marshal(rec.Data)
			c, e := ParseWorkflowCandidate(raw, org.GetOID())
			if e != nil {
				return e
			}
			if _, ok := c.Profiles[a.Profile]; !ok {
				return ErrWorkflowRecordChanged
			}
		} else {
			c, e := org.WorkflowGetCandidate(context.Background(), name)
			if e != nil {
				return e
			}
			if _, ok := c.Data.Profiles[a.Profile]; !ok || c.Data.CandidateArtifactSHA256 != p.ApprovedArtifactSHA256 {
				return ErrWorkflowRecordChanged
			}
		}
	}
	return nil
}

func (org *Organization) workflowSyncWrite(opts SyncOptions, ha HiveArgs, hd SyncHiveData, etag string) error {
	if ha.HiveName != WorkflowPolicyHive {
		return org.writeCASHive(ha, hd, etag)
	}
	if etag == "" {
		etag = "0"
	}
	a := opts.WorkflowApprovals[ha.Key]
	if a.PolicyETag != etag {
		return ErrWorkflowRecordChanged
	}
	p, e := workflowPolicy(hd.Data, org.GetOID())
	if e != nil {
		return e
	}
	return org.WorkflowPinPolicy(context.Background(), ha.Key, p, a, &hd.UsrMtd)
}
