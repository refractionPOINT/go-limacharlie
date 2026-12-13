package limacharlie

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

// Staged multi-org promotion of one workflow (WorkflowFleet).
//
// The model adds no service and no hidden state. Every org of the fleet holds
// the same workflow source record, and its own policy record pins the digest
// that runs there:
//
//   - Promoting a stage writes, in each of its orgs, the new source (keeping
//     the previous one in the record's revisions) and then changes the
//     policy's sha256 from the previous digest to the new one. Nothing else in
//     the policy changes: no identity, host, extension, connection, trigger or
//     rule is ever added or removed.
//   - Rolling back writes the policy's sha256 back to the previous digest, in
//     the orgs named, and nothing else. The source is not touched, so the
//     rollback cannot fail on revision limits. Runs already in flight keep
//     the definition they started with.
//   - Drift is what Plan reports: per org, which digest the source and the
//     policy hold against the two digests the rollout names.
//
// It never creates a source or a policy record (a missing one blocks the
// org), never reads or writes an org the rollout does not declare, and every
// write is a compare-and-swap on the etag Plan read. Plan and CheckHealth only
// read. Promote and Rollback take an explicit WorkflowFleetMode: dry run, or
// execute; there is no default.

const (
	// workflowFleetDefaultConcurrency is how many orgs are worked on at once
	// when the rollout does not say.
	workflowFleetDefaultConcurrency = 4
	// WorkflowFleetMaxConcurrency bounds WorkflowRollout.Concurrency.
	WorkflowFleetMaxConcurrency = 32
)

// ErrWorkflowStageBlocked is returned by Promote and Rollback when an org
// cannot be changed safely: nothing was written in any org. The result that
// comes with it says which orgs and why.
var ErrWorkflowStageBlocked = errors.New("the workflow stage is blocked: nothing was written")

// WorkflowFleetMode says whether Promote and Rollback write. It is required:
// the zero value is refused.
type WorkflowFleetMode int

const (
	// WorkflowFleetDryRun reads and plans exactly what would be written, and
	// writes nothing.
	WorkflowFleetDryRun WorkflowFleetMode = iota + 1
	// WorkflowFleetExecute writes.
	WorkflowFleetExecute
)

// WorkflowFleetOptions controls Promote, Rollback and CheckHealth.
type WorkflowFleetOptions struct {
	// Mode is required for Promote and Rollback.
	Mode WorkflowFleetMode
	// Now is the clock the health gate's soak time is measured with;
	// time.Now when nil.
	Now func() time.Time
}

// WorkflowRollout declares a staged promotion: one workflow, the digest the
// fleet runs now, the new source and the orgs of each stage, in order.
type WorkflowRollout struct {
	// Workflow is the workflow's name in every org.
	Workflow string `json:"workflow" yaml:"workflow"`
	// SourcePath is where ParseWorkflowRollout read Source from. Informative
	// only.
	SourcePath string `json:"source,omitempty" yaml:"source"`
	// Source is the new source, byte for byte.
	Source []byte `json:"-" yaml:"-"`
	// PreviousSHA256 is the digest the fleet's policies approve before the
	// rollout, and the one Rollback restores. It must stay resolvable (as the
	// source or one of its revisions) in every org.
	PreviousSHA256 string `json:"previous_sha256" yaml:"previous_sha256"`
	// Concurrency is how many orgs are read or written at once (default 4,
	// at most WorkflowFleetMaxConcurrency). Each org's own requests are
	// always sequential: source, then policy.
	Concurrency int `json:"concurrency,omitempty" yaml:"concurrency"`
	// Stages are promoted in order. Every org is in exactly one stage.
	Stages []WorkflowRolloutStage `json:"stages" yaml:"stages"`
}

// WorkflowRolloutStage is one set of orgs promoted together.
type WorkflowRolloutStage struct {
	Name string `json:"name" yaml:"name"`
	// Orgs are the stage's org ids, explicitly. Resolve an org group to ids
	// before writing the rollout, so that the list reviewed is the list
	// written.
	Orgs []string `json:"orgs" yaml:"orgs"`
	// Health, when set, must pass on this stage (CheckHealth) before the next
	// stage can be promoted.
	Health *WorkflowHealthGate `json:"health,omitempty" yaml:"health"`
}

// WorkflowHealthGate is a stage's health check, made from WorkflowOperations
// in each of its orgs.
type WorkflowHealthGate struct {
	// Window is the WorkflowOperations window (a WorkflowWindow* constant,
	// default 1h). The check also waits until every org's policy was
	// promoted at least one window ago, so the runs it counts all started
	// on the promoted version.
	Window string `json:"window,omitempty" yaml:"window"`
	// MinRuns is how many runs of the workflow each org must have had in
	// the window. 0 accepts an org with no run.
	MinRuns int `json:"min_runs,omitempty" yaml:"min_runs"`
	// MaxBadRuns is how many runs in a bad state each org may have had.
	MaxBadRuns int `json:"max_bad_runs,omitempty" yaml:"max_bad_runs"`
	// BadStates are the run states that count as bad. Default: failed,
	// unknown, expired.
	BadStates []string `json:"bad_states,omitempty" yaml:"bad_states"`
	// AllowPartial accepts counts the service marked partial (over 5,000
	// runs in the window). Otherwise a partial count fails the check.
	AllowPartial bool `json:"allow_partial,omitempty" yaml:"allow_partial"`
}

var workflowStageNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// SHA256 is the digest of the new source.
func (r *WorkflowRollout) SHA256() string {
	return WorkflowSourceSHA256(r.Source)
}

func (g *WorkflowHealthGate) window() string {
	if g.Window == "" {
		return WorkflowWindow1h
	}
	return g.Window
}

func (g *WorkflowHealthGate) badStates() []string {
	if len(g.BadStates) == 0 {
		return []string{"failed", "unknown", "expired"}
	}
	return g.BadStates
}

func workflowWindowDuration(w string) time.Duration {
	switch w {
	case WorkflowWindow1h:
		return time.Hour
	case WorkflowWindow24h:
		return 24 * time.Hour
	case WorkflowWindow7d:
		return 7 * 24 * time.Hour
	case WorkflowWindow30d:
		return 30 * 24 * time.Hour
	}
	return 0
}

// Validate checks the rollout locally, without any API call.
func (r *WorkflowRollout) Validate() error {
	if !ValidWorkflowName(r.Workflow) {
		return workflowRequestError("workflow must be a workflow name matching %s", workflowNameRe.String())
	}
	if err := ValidateWorkflowSource(r.Source); err != nil {
		return workflowRequestError("source: %v", err)
	}
	if !workflowSHA256Re.MatchString(r.PreviousSHA256) {
		return workflowRequestError("previous_sha256 must be 64 lowercase hex characters")
	}
	if r.PreviousSHA256 == r.SHA256() {
		return workflowRequestError("the new source is the previous one: there is nothing to promote")
	}
	if r.Concurrency < 0 || r.Concurrency > WorkflowFleetMaxConcurrency {
		return workflowRequestError("concurrency must be between 1 and %d (0 means %d)", WorkflowFleetMaxConcurrency, workflowFleetDefaultConcurrency)
	}
	if len(r.Stages) == 0 {
		return workflowRequestError("a rollout needs at least one stage")
	}
	names := map[string]bool{}
	seen := map[string]string{}
	for i, st := range r.Stages {
		if !workflowStageNameRe.MatchString(st.Name) {
			return workflowRequestError("stage %d: name must match %s", i, workflowStageNameRe.String())
		}
		if names[st.Name] {
			return workflowRequestError("stage %s is declared twice", st.Name)
		}
		names[st.Name] = true
		if len(st.Orgs) == 0 {
			return workflowRequestError("stage %s names no org", st.Name)
		}
		for _, oid := range st.Orgs {
			if _, err := uuid.Parse(oid); err != nil || len(oid) != 36 {
				return workflowRequestError("stage %s: %q is not an org id", st.Name, oid)
			}
			if prev, dup := seen[oid]; dup {
				return workflowRequestError("org %s is in stage %s and stage %s", oid, prev, st.Name)
			}
			seen[oid] = st.Name
		}
		if g := st.Health; g != nil {
			if !validWorkflowWindow(g.window()) {
				return workflowRequestError("stage %s: health window must be 1h, 24h, 7d or 30d", st.Name)
			}
			if g.MinRuns < 0 || g.MaxBadRuns < 0 {
				return workflowRequestError("stage %s: health counts cannot be negative", st.Name)
			}
			for _, s := range g.BadStates {
				if err := workflowShortString("bad_states", s); err != nil {
					return fmt.Errorf("stage %s: %w", st.Name, err)
				}
			}
		}
	}
	return nil
}

// ParseWorkflowRollout reads a rollout file (YAML or JSON; unknown fields are
// refused) and loads its source through readSource, given the file's
// `source` value. readSource decides where paths resolve; the SDK reads no
// file itself.
//
//	workflow: triage
//	source: workflows/triage.json
//	previous_sha256: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08
//	concurrency: 4
//	stages:
//	  - name: canary
//	    orgs: [11111111-1111-4111-8111-111111111111]
//	    health: {window: 1h, min_runs: 1, max_bad_runs: 0}
//	  - name: wave-1
//	    orgs: [22222222-2222-4222-8222-222222222222, 33333333-3333-4333-8333-333333333333]
func ParseWorkflowRollout(spec []byte, readSource func(path string) ([]byte, error)) (*WorkflowRollout, error) {
	var r WorkflowRollout
	dec := yaml.NewDecoder(bytes.NewReader(spec))
	dec.KnownFields(true)
	if err := dec.Decode(&r); err != nil {
		return nil, workflowRequestError("the rollout cannot be read: %v", err)
	}
	if r.SourcePath == "" {
		return nil, workflowRequestError("the rollout names no source")
	}
	if readSource == nil {
		return nil, workflowRequestError("no way to read the rollout's source")
	}
	src, err := readSource(r.SourcePath)
	if err != nil {
		return nil, fmt.Errorf("reading the rollout's source: %w", err)
	}
	r.Source = src
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

// WorkflowFleet promotes one rollout over an explicit set of orgs.
// Context cancellation interrupts preflight and health reads and prevents
// starting further record updates. A Hive update already in progress uses
// the Hive client's own timeouts and etag-protected retries.
type WorkflowFleet struct {
	rollout WorkflowRollout
	orgs    map[string]*Organization
	stage   map[string]int
}

// NewWorkflowFleet checks the rollout and binds it to orgs, which must hold
// an Organization for every org the rollout declares (keyed by org id).
// Entries orgs holds for other ids are never used.
func NewWorkflowFleet(rollout WorkflowRollout, orgs map[string]*Organization) (*WorkflowFleet, error) {
	if err := rollout.Validate(); err != nil {
		return nil, err
	}
	f := &WorkflowFleet{rollout: rollout, orgs: map[string]*Organization{}, stage: map[string]int{}}
	f.rollout.Source = bytes.Clone(rollout.Source)
	for i, st := range rollout.Stages {
		f.stage[st.Name] = i
		for _, oid := range st.Orgs {
			org := orgs[oid]
			if org == nil {
				return nil, workflowRequestError("no organization was given for org %s", oid)
			}
			if org.GetOID() != oid {
				return nil, workflowRequestError("the organization given for org %s is another org", oid)
			}
			f.orgs[oid] = org
		}
	}
	return f, nil
}

// Rollout returns the fleet's rollout.
func (f *WorkflowFleet) Rollout() WorkflowRollout {
	r := f.rollout
	r.Source = bytes.Clone(f.rollout.Source)
	return r
}

func (f *WorkflowFleet) concurrency() int {
	if f.rollout.Concurrency > 0 {
		return f.rollout.Concurrency
	}
	return workflowFleetDefaultConcurrency
}

// The state of an org in a plan.
const (
	// WorkflowOrgPrevious: the policy approves the previous digest.
	WorkflowOrgPrevious = "previous"
	// WorkflowOrgPromoted: the policy approves the new digest.
	WorkflowOrgPromoted = "promoted"
	// WorkflowOrgUnsupported: the org's region does not serve Workflows.
	// Reported, skipped, never a failure of the fleet.
	WorkflowOrgUnsupported = "unsupported"
	// WorkflowOrgDrift: the records hold something the rollout does not
	// expect (see Issues); the org is never written.
	WorkflowOrgDrift = "drift"
	// WorkflowOrgError: the org could not be read.
	WorkflowOrgError = "error"
)

// WorkflowOrgPlan is what one org holds, and what promoting it would write.
type WorkflowOrgPlan struct {
	OID   string `json:"oid"`
	Stage string `json:"stage"`
	// State is one of the WorkflowOrg* states.
	State string `json:"state"`
	// SourceSHA256 and PolicySHA256 are the digests the records hold.
	SourceSHA256 string `json:"source_sha256,omitempty"`
	PolicySHA256 string `json:"policy_sha256,omitempty"`
	// PreviousResolvable is true when the record keeps the previous digest
	// (as its source or a revision): Rollback needs it.
	PreviousResolvable bool `json:"previous_resolvable"`
	// WriteSource and WritePolicy are what promoting the org would write.
	WriteSource bool `json:"write_source"`
	WritePolicy bool `json:"write_policy"`
	// SourceETag and PolicyETag are the versions read: every write checks
	// them.
	SourceETag string `json:"source_etag,omitempty"`
	PolicyETag string `json:"policy_etag,omitempty"`
	// PolicyModified is when the policy record last changed.
	PolicyModified time.Time `json:"policy_modified,omitzero"`
	// Issues block the org (and so its stage).
	Issues []WorkflowIssue `json:"issues"`
	Error  string          `json:"error,omitempty"`
}

// Blocked reports whether the org cannot be promoted or rolled back.
func (p *WorkflowOrgPlan) Blocked() bool {
	return p.State == WorkflowOrgDrift || p.State == WorkflowOrgError || len(p.Issues) > 0
}

func (p *WorkflowOrgPlan) issue(code, msg string) {
	p.Issues = append(p.Issues, WorkflowIssue{Path: p.OID, Code: code, Message: msg})
}

// WorkflowStagePlan is one stage of a plan.
type WorkflowStagePlan struct {
	Name string            `json:"name"`
	Orgs []WorkflowOrgPlan `json:"orgs"`
}

// Promoted reports whether every supported org of the stage approves the new
// digest without issue.
func (s *WorkflowStagePlan) Promoted() bool {
	for i := range s.Orgs {
		o := &s.Orgs[i]
		if o.State == WorkflowOrgUnsupported {
			continue
		}
		if o.State != WorkflowOrgPromoted || o.Blocked() {
			return false
		}
	}
	return true
}

// WorkflowRolloutPlan is the read-only view of a whole rollout: where every
// org stands, and its drift.
type WorkflowRolloutPlan struct {
	Workflow       string              `json:"workflow"`
	SHA256         string              `json:"sha256"`
	PreviousSHA256 string              `json:"previous_sha256"`
	Stages         []WorkflowStagePlan `json:"stages"`
}

// Drift lists the orgs whose records hold something the rollout does not
// expect, or that could not be read.
func (p *WorkflowRolloutPlan) Drift() []WorkflowOrgPlan {
	var out []WorkflowOrgPlan
	for _, st := range p.Stages {
		for _, o := range st.Orgs {
			if o.Blocked() {
				out = append(out, o)
			}
		}
	}
	return out
}

// workflowFleetEach runs fn for each index, at most n at once, and waits.
// Each fn call does one org's work sequentially.
func workflowFleetEach(ctx context.Context, count, n int, fn func(i int)) {
	sem := make(chan struct{}, max(1, min(count, n)))
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			// fn reports the cancellation itself.
			fn(i)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			fn(i)
		}()
	}
	wg.Wait()
}

// workflowFleetRead reads one record. It returns (nil, false, nil) when the
// record is missing, (nil, true, nil) when the hive is not served in the
// org's region, and the error otherwise.
func (org *Organization) workflowFleetRead(ctx context.Context, hive, name string) (*HiveData, bool, error) {
	var hd HiveData
	err := org.client.reliableRequest(ctx, http.MethodGet, fmt.Sprintf("hive/%s/%s/%s/data", hive, org.GetOID(), name), makeDefaultRequest(&hd))
	switch {
	case err == nil:
		return &hd, false, nil
	case unknownHiveAPIError(err):
		return nil, true, nil
	case recordNotFound(err):
		return nil, false, nil
	}
	return nil, false, err
}

// hiveModified reads a record's last_mod: milliseconds from Hive, seconds
// from older fixtures.
func hiveModified(v int64) time.Time {
	switch {
	case v <= 0:
		return time.Time{}
	case v > 1e12:
		return time.UnixMilli(v)
	}
	return time.Unix(v, 0)
}

// workflowFleetPerms are the permissions promoting or rolling back an org
// takes. secret.get is added when the policy binds a secret.
var workflowFleetPerms = []string{
	"workflow.get", "workflow.get.mtd", "workflow.set", "workflow.set.mtd",
	"workflow_policy.get", "workflow_policy.get.mtd", "workflow_policy.set", "workflow_policy.set.mtd",
}

func workflowPolicyBindsSecret(d Dict) bool {
	if s, _ := d["identity"].(string); s != "" {
		return true
	}
	if s, _ := d["webhook_secret"].(string); s != "" {
		return true
	}
	if c, ok := d["connections"].(map[string]interface{}); ok && len(c) > 0 {
		return true
	}
	// A shared connection is granted by reading its record and every
	// secret it names.
	if c, ok := d["shared_connections"].(map[string]interface{}); ok && len(c) > 0 {
		return true
	}
	return false
}

// workflowPlanPurpose says what a plan of an org is for.
type workflowPlanPurpose int

const (
	// workflowPlanPromote checks everything a promotion writes.
	workflowPlanPromote workflowPlanPurpose = iota
	// workflowPlanPromoteHealth also checks the health gate's permission.
	workflowPlanPromoteHealth
	// workflowPlanRollback checks only what a policy-only rollback needs:
	// the policy, and that the record keeps the previous digest.
	workflowPlanRollback
)

// planOrg reads one org and says where it stands.
func (f *WorkflowFleet) planOrg(ctx context.Context, stage, oid string, purpose workflowPlanPurpose) WorkflowOrgPlan {
	rollback := purpose == workflowPlanRollback
	p := WorkflowOrgPlan{OID: oid, Stage: stage, Issues: []WorkflowIssue{}}
	if err := ctx.Err(); err != nil {
		p.State, p.Error = WorkflowOrgError, err.Error()
		return p
	}
	org := f.orgs[oid]
	name := f.rollout.Workflow
	newSHA, prevSHA := f.rollout.SHA256(), f.rollout.PreviousSHA256
	fail := func(what string, err error) WorkflowOrgPlan {
		p.State = WorkflowOrgError
		if perm, ok := unauthorizedAPIError(err); ok {
			p.State = WorkflowOrgDrift
			msg := "the credentials may not read the " + what
			if perm != "" {
				msg += "; it needs " + perm
			}
			p.issue("unauthorized", msg)
			return p
		}
		p.Error = "reading the " + what + " failed"
		if ctx.Err() != nil {
			p.Error = ctx.Err().Error()
		}
		return p
	}
	src, unsupported, err := org.workflowFleetRead(ctx, WorkflowHive, name)
	if err != nil {
		return fail("workflow source", err)
	}
	if unsupported {
		p.State = WorkflowOrgUnsupported
		return p
	}
	pol, unsupported, err := org.workflowFleetRead(ctx, WorkflowPolicyHive, name)
	if err != nil {
		return fail("workflow policy", err)
	}
	if unsupported {
		p.State = WorkflowOrgUnsupported
		return p
	}

	var source string
	var revisions []string
	sourceOK := false
	if src == nil {
		p.issue("source_missing", "the org has no source record; a rollout never creates one")
	} else {
		p.SourceETag = src.SysMtd.Etag
		text, isText := src.Data["source"].(string)
		revs, rerr := workflowRecordRevisions(src.Data)
		switch {
		case !isText:
			p.issue("source_invalid", "the stored record has no source text")
		case rerr != nil:
			p.issue("source_invalid", rerr.Error())
		default:
			source, revisions, sourceOK = text, revs, true
			p.SourceSHA256 = WorkflowSourceSHA256([]byte(text))
		}
		if !src.UsrMtd.Enabled && !rollback {
			p.issue("source_disabled", "the source record is disabled")
		}
	}
	if sourceOK {
		_, p.PreviousResolvable = workflowResolve(source, revisions, prevSHA)
		switch p.SourceSHA256 {
		case prevSHA:
			p.WriteSource = !rollback
		case newSHA:
		default:
			// A rollback never writes the source: a later draft there is
			// none of its business.
			if !rollback {
				p.issue("unexpected_source", "the stored source is neither the previous nor the new digest")
			}
		}
		if !p.PreviousResolvable {
			p.issue("previous_missing_from_revisions", "the record does not keep the previous digest: a rollback could not restore it")
		}
	}

	policyHasSecret := false
	if pol == nil {
		p.issue("policy_missing", "the org has no policy record; a rollout never creates or grants one")
	} else {
		p.PolicyETag = pol.SysMtd.Etag
		p.PolicyModified = hiveModified(pol.SysMtd.LastMod)
		p.PolicySHA256, _ = pol.Data["sha256"].(string)
		policyHasSecret = workflowPolicyBindsSecret(pol.Data)
		if !pol.UsrMtd.Enabled && !rollback {
			p.issue("policy_disabled", "the policy record is disabled")
		}
		switch p.PolicySHA256 {
		case prevSHA:
			p.State = WorkflowOrgPrevious
			p.WritePolicy = !rollback
		case newSHA:
			p.State = WorkflowOrgPromoted
			p.WritePolicy = rollback
		default:
			p.issue("unexpected_policy", "the policy approves neither the previous nor the new digest")
		}
		if sourceOK && p.PolicySHA256 != "" && !rollback {
			if _, ok := workflowResolve(source, revisions, p.PolicySHA256); !ok {
				p.issue("digest_mismatch", "the policy approves a digest the record does not keep")
			}
		}
	}
	if p.State == WorkflowOrgPromoted && p.SourceSHA256 != newSHA {
		// The new version runs from history while the record's source moved
		// on: that is a later draft the rollout does not know.
		p.WriteSource = false
	}
	if p.WriteSource && sourceOK {
		// Would the history keep the previous digest once the new source is
		// written? It keeps the approved one by construction.
		approved := p.PolicySHA256
		next, err := workflowNextRevisions(f.rollout.Source, source, revisions, func() (string, error) { return approved, nil })
		if err != nil {
			p.issue("revisions_full", "the record's history cannot take the new source: "+err.Error())
		} else if _, ok := workflowResolve(string(f.rollout.Source), next, prevSHA); !ok {
			p.issue("previous_missing_from_revisions", "writing the new source would drop the previous digest from the history")
		}
	}

	who, err := org.client.whoAmI(ctx)
	if err != nil {
		p.State, p.Error = WorkflowOrgError, "reading the credentials' permissions failed"
		if ctx.Err() != nil {
			p.Error = ctx.Err().Error()
		}
		return p
	}
	var perms []string
	for _, perm := range workflowFleetPerms {
		if rollback && strings.HasPrefix(perm, "workflow.set") {
			continue
		}
		perms = append(perms, perm)
	}
	if policyHasSecret {
		perms = append(perms, "secret.get")
	}
	if purpose == workflowPlanPromoteHealth {
		perms = append(perms, "workflow.run.get")
	}
	var missing []string
	for _, perm := range perms {
		if !who.HasPermissionForOrg(oid, perm) {
			missing = append(missing, perm)
		}
	}
	if len(missing) > 0 {
		p.issue("unauthorized", "the credentials lack "+strings.Join(missing, ", "))
	}
	if len(p.Issues) > 0 {
		p.State = WorkflowOrgDrift
	}
	return p
}

func (f *WorkflowFleet) planStage(ctx context.Context, i int) WorkflowStagePlan {
	st := f.rollout.Stages[i]
	out := WorkflowStagePlan{Name: st.Name, Orgs: make([]WorkflowOrgPlan, len(st.Orgs))}
	workflowFleetEach(ctx, len(st.Orgs), f.concurrency(), func(j int) {
		purpose := workflowPlanPromote
		if st.Health != nil {
			purpose = workflowPlanPromoteHealth
		}
		out.Orgs[j] = f.planOrg(ctx, st.Name, st.Orgs[j], purpose)
	})
	return out
}

// Plan reads every org of the rollout and reports where each stands: its
// state, the digests its records hold, what promoting it would write, and
// its drift. It writes nothing. Requires, in each org, the read permissions
// of both hives; the write permissions it checks are reported as
// `unauthorized` issues.
func (f *WorkflowFleet) Plan(ctx context.Context) *WorkflowRolloutPlan {
	if ctx == nil {
		ctx = context.Background()
	}
	out := &WorkflowRolloutPlan{Workflow: f.rollout.Workflow, SHA256: f.rollout.SHA256(), PreviousSHA256: f.rollout.PreviousSHA256}
	for i := range f.rollout.Stages {
		out.Stages = append(out.Stages, f.planStage(ctx, i))
	}
	return out
}

// The outcome of one org in Promote or Rollback.
const (
	WorkflowOutcomeWouldWrite   = "would_write"
	WorkflowOutcomeWritten      = "written"
	WorkflowOutcomeUnchanged    = "unchanged"
	WorkflowOutcomeSkipped      = "skipped_unsupported"
	WorkflowOutcomeSourceOnly   = "source_staged"
	WorkflowOutcomeFailed       = "failed"
	WorkflowOutcomeNotAttempted = "not_attempted"
)

// WorkflowOrgChange is what Promote or Rollback did in one org.
type WorkflowOrgChange struct {
	OID string `json:"oid"`
	// Outcome is one of the WorkflowOutcome* values. source_staged means the
	// new source was written but the policy was not: the org still runs the
	// previous digest, and promoting again finishes it.
	Outcome       string `json:"outcome"`
	SourceWritten bool   `json:"source_written"`
	PolicyWritten bool   `json:"policy_written"`
	// Unknown is true when a write failed without a definitive answer: it may
	// have taken effect. Plan again before acting.
	Unknown bool   `json:"unknown,omitempty"`
	Error   string `json:"error,omitempty"`
}

// WorkflowStageResult is the answer to Promote.
type WorkflowStageResult struct {
	Stage string `json:"stage"`
	Mode  string `json:"mode"`
	// Earlier is set when an earlier stage blocked the promotion: its plan.
	Earlier []WorkflowStagePlan `json:"earlier,omitempty"`
	// Health is the previous stage's health check, when it declares one.
	Health *WorkflowStageHealth `json:"health,omitempty"`
	// Plan is what was read in the stage's orgs before writing.
	Plan    WorkflowStagePlan   `json:"plan"`
	Changes []WorkflowOrgChange `json:"changes"`
}

// Complete reports whether every supported org of the stage now approves
// the new digest (or would, in a dry run).
func (r *WorkflowStageResult) Complete() bool {
	for _, c := range r.Changes {
		switch c.Outcome {
		case WorkflowOutcomeWritten, WorkflowOutcomeUnchanged, WorkflowOutcomeSkipped, WorkflowOutcomeWouldWrite:
		default:
			return false
		}
	}
	return len(r.Changes) > 0
}

func (m WorkflowFleetMode) String() string {
	switch m {
	case WorkflowFleetDryRun:
		return "dry_run"
	case WorkflowFleetExecute:
		return "execute"
	}
	return "invalid"
}

func workflowFleetWriteError(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrWorkflowRecordChanged), errors.Is(err, ErrWorkflowRecordExists):
		return "etag_conflict: the record changed since it was planned", false
	case errors.Is(err, ErrWorkflowRequest):
		return err.Error(), false
	}
	if perm, ok := unauthorizedAPIError(err); ok {
		msg := "unauthorized"
		if perm != "" {
			msg += ": needs " + perm
		}
		return msg, false
	}
	var rest RESTError
	if errors.As(err, &rest) && rest.status >= 400 && rest.status < 500 && rest.status != http.StatusRequestTimeout {
		return fmt.Sprintf("write refused (HTTP %d)", rest.status), false
	}
	return "write failed without a definitive answer", true
}

// Promote promotes one stage. It refuses (ErrWorkflowStageBlocked, nothing
// written anywhere) unless:
//   - every org of every earlier stage approves the new digest without drift,
//   - the previous stage's health gate, if it declares one, passes now,
//   - every org of this stage is on the previous or the new digest, keeps the
//     previous digest in its history, and the credentials hold the needed
//     permissions there.
//
// Orgs in regions without Workflows are skipped and reported. With
// WorkflowFleetExecute it then writes, in each org that needs it and at most
// Concurrency orgs at once: the new source (keeping the previous one in the
// history) at the etag read, then the policy's sha256 at the etag read. A
// policy that cannot be written leaves the org on the previous digest
// (source_staged). Promoting a stage again is safe: done orgs are unchanged.
func (f *WorkflowFleet) Promote(ctx context.Context, stage string, opts WorkflowFleetOptions) (*WorkflowStageResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Mode != WorkflowFleetDryRun && opts.Mode != WorkflowFleetExecute {
		return nil, workflowRequestError("the mode must be WorkflowFleetDryRun or WorkflowFleetExecute")
	}
	idx, ok := f.stage[stage]
	if !ok {
		return nil, workflowRequestError("the rollout has no stage %q", stage)
	}
	res := &WorkflowStageResult{Stage: stage, Mode: opts.Mode.String(), Changes: []WorkflowOrgChange{}}
	for i := 0; i < idx; i++ {
		sp := f.planStage(ctx, i)
		res.Earlier = append(res.Earlier, sp)
		if !sp.Promoted() {
			res.Plan = WorkflowStagePlan{Name: stage}
			return res, fmt.Errorf("%w: stage %s is not fully promoted", ErrWorkflowStageBlocked, sp.Name)
		}
	}
	res.Earlier = nil
	if idx > 0 && f.rollout.Stages[idx-1].Health != nil {
		h, err := f.CheckHealth(ctx, f.rollout.Stages[idx-1].Name, opts)
		if err != nil {
			return nil, err
		}
		res.Health = h
		if !h.Passed {
			res.Plan = WorkflowStagePlan{Name: stage}
			return res, fmt.Errorf("%w: the health check of stage %s does not pass", ErrWorkflowStageBlocked, h.Stage)
		}
	}
	res.Plan = f.planStage(ctx, idx)
	blocked := false
	for _, o := range res.Plan.Orgs {
		if o.State != WorkflowOrgUnsupported && o.Blocked() {
			blocked = true
		}
	}
	res.Changes = make([]WorkflowOrgChange, len(res.Plan.Orgs))
	for j, o := range res.Plan.Orgs {
		c := WorkflowOrgChange{OID: o.OID, Outcome: WorkflowOutcomeNotAttempted}
		switch {
		case blocked:
		case o.State == WorkflowOrgUnsupported:
			c.Outcome = WorkflowOutcomeSkipped
		case !o.WriteSource && !o.WritePolicy:
			c.Outcome = WorkflowOutcomeUnchanged
		case opts.Mode == WorkflowFleetDryRun:
			c.Outcome = WorkflowOutcomeWouldWrite
		}
		res.Changes[j] = c
	}
	if blocked {
		return res, fmt.Errorf("%w: an org of stage %s has drift or could not be read", ErrWorkflowStageBlocked, stage)
	}
	if opts.Mode == WorkflowFleetDryRun {
		return res, nil
	}
	workflowFleetEach(ctx, len(res.Plan.Orgs), f.concurrency(), func(j int) {
		c := &res.Changes[j]
		if c.Outcome != WorkflowOutcomeNotAttempted {
			return
		}
		if err := ctx.Err(); err != nil {
			c.Error = err.Error()
			return
		}
		f.promoteOrg(ctx, &res.Plan.Orgs[j], c)
	})
	return res, nil
}

// promoteOrg writes one org: source, then policy.
func (f *WorkflowFleet) promoteOrg(ctx context.Context, p *WorkflowOrgPlan, c *WorkflowOrgChange) {
	org := f.orgs[p.OID]
	name := f.rollout.Workflow
	newSHA, prevSHA := f.rollout.SHA256(), f.rollout.PreviousSHA256
	failed := func(err error) {
		c.Outcome = WorkflowOutcomeFailed
		if c.SourceWritten {
			c.Outcome = WorkflowOutcomeSourceOnly
		}
		c.Error, c.Unknown = workflowFleetWriteError(err)
	}
	if p.WriteSource {
		err := org.workflowPutWith(WorkflowHive, name, func(current *HiveData) (Dict, error) {
			if current == nil {
				return nil, ErrWorkflowRecordChanged
			}
			if s, _ := current.Data["source"].(string); WorkflowSourceSHA256([]byte(s)) != prevSHA {
				return nil, ErrWorkflowRecordChanged
			}
			data, err := org.workflowKeepHistory(name, current, f.rollout.Source, nil)
			if err != nil {
				return nil, err
			}
			kept, err := workflowRecordRevisions(data)
			if err != nil {
				return nil, err
			}
			if _, ok := workflowResolve(string(f.rollout.Source), kept, prevSHA); !ok {
				return nil, workflowRequestError("writing the new source would drop the previous digest from the history")
			}
			return data, nil
		}, p.SourceETag, nil)
		if err != nil {
			failed(err)
			return
		}
		c.SourceWritten = true
	}
	if p.WritePolicy {
		if err := ctx.Err(); err != nil {
			if c.SourceWritten {
				c.Outcome = WorkflowOutcomeSourceOnly
			}
			c.Error = err.Error()
			return
		}
		err := org.workflowPutWith(WorkflowPolicyHive, name, func(current *HiveData) (Dict, error) {
			if current == nil {
				return nil, ErrWorkflowRecordChanged
			}
			if s, _ := current.Data["sha256"].(string); s != prevSHA {
				return nil, ErrWorkflowRecordChanged
			}
			// Copy the policy as stored and change its digest only: every
			// grant stays exactly as it was.
			data := make(Dict, len(current.Data))
			for k, v := range current.Data {
				data[k] = v
			}
			data["sha256"] = newSHA
			return data, nil
		}, p.PolicyETag, nil)
		if err != nil {
			failed(err)
			return
		}
		c.PolicyWritten = true
	}
	c.Outcome = WorkflowOutcomeWritten
}

// WorkflowRollbackResult is the answer to Rollback.
type WorkflowRollbackResult struct {
	Mode    string              `json:"mode"`
	Plan    []WorkflowOrgPlan   `json:"plan"`
	Changes []WorkflowOrgChange `json:"changes"`
}

// Rollback writes, in each org named, the policy's sha256 back to the
// previous digest. oids must be orgs the rollout declares, named explicitly
// (use StageOrgs for a whole stage). The source is never written; runs in
// flight keep their definition. It refuses (ErrWorkflowStageBlocked, nothing
// written) when an org's policy approves neither digest, when its record no
// longer keeps the previous digest, or when the credentials lack the needed
// permissions. Orgs already on the previous digest are unchanged. Requires
// workflow_policy.set and workflow_policy.set.mtd, and secret.get when the
// policy binds a secret.
func (f *WorkflowFleet) Rollback(ctx context.Context, oids []string, opts WorkflowFleetOptions) (*WorkflowRollbackResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Mode != WorkflowFleetDryRun && opts.Mode != WorkflowFleetExecute {
		return nil, workflowRequestError("the mode must be WorkflowFleetDryRun or WorkflowFleetExecute")
	}
	if len(oids) == 0 {
		return nil, workflowRequestError("name the orgs to roll back")
	}
	stageOf := map[string]string{}
	for _, st := range f.rollout.Stages {
		for _, oid := range st.Orgs {
			stageOf[oid] = st.Name
		}
	}
	seen := map[string]bool{}
	for _, oid := range oids {
		if _, ok := stageOf[oid]; !ok {
			return nil, workflowRequestError("org %s is not in the rollout", oid)
		}
		if seen[oid] {
			return nil, workflowRequestError("org %s is named twice", oid)
		}
		seen[oid] = true
	}
	res := &WorkflowRollbackResult{Mode: opts.Mode.String(), Plan: make([]WorkflowOrgPlan, len(oids)), Changes: make([]WorkflowOrgChange, len(oids))}
	workflowFleetEach(ctx, len(oids), f.concurrency(), func(j int) {
		res.Plan[j] = f.planOrg(ctx, stageOf[oids[j]], oids[j], workflowPlanRollback)
	})
	blocked := false
	for _, p := range res.Plan {
		if p.State != WorkflowOrgUnsupported && p.Blocked() {
			blocked = true
		}
	}
	for j, p := range res.Plan {
		c := WorkflowOrgChange{OID: p.OID, Outcome: WorkflowOutcomeNotAttempted}
		switch {
		case blocked:
		case p.State == WorkflowOrgUnsupported:
			c.Outcome = WorkflowOutcomeSkipped
		case p.State == WorkflowOrgPrevious:
			c.Outcome = WorkflowOutcomeUnchanged
		case opts.Mode == WorkflowFleetDryRun:
			c.Outcome = WorkflowOutcomeWouldWrite
		}
		res.Changes[j] = c
	}
	if blocked {
		return res, fmt.Errorf("%w: an org cannot be rolled back safely", ErrWorkflowStageBlocked)
	}
	if opts.Mode == WorkflowFleetDryRun {
		return res, nil
	}
	newSHA, prevSHA := f.rollout.SHA256(), f.rollout.PreviousSHA256
	workflowFleetEach(ctx, len(oids), f.concurrency(), func(j int) {
		c := &res.Changes[j]
		if c.Outcome != WorkflowOutcomeNotAttempted {
			return
		}
		if err := ctx.Err(); err != nil {
			c.Error = err.Error()
			return
		}
		org := f.orgs[oids[j]]
		err := org.workflowPutWith(WorkflowPolicyHive, f.rollout.Workflow, func(current *HiveData) (Dict, error) {
			if current == nil {
				return nil, ErrWorkflowRecordChanged
			}
			if s, _ := current.Data["sha256"].(string); s != newSHA {
				return nil, ErrWorkflowRecordChanged
			}
			data := make(Dict, len(current.Data))
			for k, v := range current.Data {
				data[k] = v
			}
			data["sha256"] = prevSHA
			return data, nil
		}, res.Plan[j].PolicyETag, nil)
		if err != nil {
			c.Outcome = WorkflowOutcomeFailed
			c.Error, c.Unknown = workflowFleetWriteError(err)
			return
		}
		c.PolicyWritten = true
		c.Outcome = WorkflowOutcomeWritten
	})
	return res, nil
}

// StageOrgs returns the org ids of a stage, for Rollback.
func (f *WorkflowFleet) StageOrgs(stage string) ([]string, error) {
	idx, ok := f.stage[stage]
	if !ok {
		return nil, workflowRequestError("the rollout has no stage %q", stage)
	}
	return append([]string(nil), f.rollout.Stages[idx].Orgs...), nil
}

// WorkflowOrgHealth is one org's health check.
type WorkflowOrgHealth struct {
	OID    string `json:"oid"`
	Window string `json:"window"`
	// PromotedAt is when the org's policy last changed.
	PromotedAt time.Time      `json:"promoted_at,omitzero"`
	Total      int            `json:"total"`
	Bad        int            `json:"bad"`
	States     map[string]int `json:"states,omitempty"`
	Partial    bool           `json:"partial"`
	Skipped    bool           `json:"skipped,omitempty"`
	Passed     bool           `json:"passed"`
	// Reasons say why the org failed: not_promoted, soak_incomplete,
	// too_few_runs, too_many_bad_runs, partial, error.
	Reasons []string `json:"reasons,omitempty"`
	// Error describes a failed health read without exposing response data.
	Error string `json:"error,omitempty"`
}

func (h *WorkflowOrgHealth) readFailed(ctx context.Context, what, permission string, err error) {
	h.Reasons = append(h.Reasons, "error")
	var rest RESTError
	_, denied := unauthorizedAPIError(err)
	switch {
	case ctx.Err() != nil:
		h.Error = ctx.Err().Error()
	case errors.Is(err, errWorkflowWindowMismatch):
		h.Error = errWorkflowWindowMismatch.Error()
	case denied || (errors.As(err, &rest) && (rest.status == http.StatusUnauthorized || rest.status == http.StatusForbidden)):
		h.Error = "access denied reading " + what + " (requires " + permission + ")"
	default:
		h.Error = "reading " + what + " failed"
	}
}

// WorkflowStageHealth is the answer to CheckHealth.
type WorkflowStageHealth struct {
	Stage  string              `json:"stage"`
	Passed bool                `json:"passed"`
	Orgs   []WorkflowOrgHealth `json:"orgs"`
}

// CheckHealth checks a stage against its health gate, from WorkflowOperations
// in each org. Each supported org passes when its policy approves the new
// digest and was last changed at least one window ago, and its runs of the
// workflow in the window meet MinRuns and MaxBadRuns (and are not partial,
// unless allowed). Orgs in regions without Workflows are skipped; a stage
// with no supported org does not pass. It reads only. Requires
// workflow_policy.get and workflow.run.get in each org.
func (f *WorkflowFleet) CheckHealth(ctx context.Context, stage string, opts WorkflowFleetOptions) (*WorkflowStageHealth, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	idx, ok := f.stage[stage]
	if !ok {
		return nil, workflowRequestError("the rollout has no stage %q", stage)
	}
	st := f.rollout.Stages[idx]
	if st.Health == nil {
		return nil, workflowRequestError("stage %s declares no health gate", stage)
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	g := st.Health
	window := g.window()
	bad := map[string]bool{}
	for _, s := range g.badStates() {
		bad[s] = true
	}
	out := &WorkflowStageHealth{Stage: stage, Orgs: make([]WorkflowOrgHealth, len(st.Orgs))}
	workflowFleetEach(ctx, len(st.Orgs), f.concurrency(), func(j int) {
		h := WorkflowOrgHealth{OID: st.Orgs[j], Window: window}
		defer func() { out.Orgs[j] = h }()
		if err := ctx.Err(); err != nil {
			h.Reasons = []string{"error"}
			h.Error = err.Error()
			return
		}
		org := f.orgs[h.OID]
		pol, unsupported, err := org.workflowFleetRead(ctx, WorkflowPolicyHive, f.rollout.Workflow)
		if err != nil {
			h.readFailed(ctx, "workflow policy", "workflow_policy.get", err)
			return
		}
		if unsupported {
			h.Skipped, h.Passed = true, true
			return
		}
		if pol == nil {
			h.Reasons = append(h.Reasons, "not_promoted")
			return
		}
		if s, _ := pol.Data["sha256"].(string); s != f.rollout.SHA256() || !pol.UsrMtd.Enabled {
			h.Reasons = append(h.Reasons, "not_promoted")
		}
		h.PromotedAt = hiveModified(pol.SysMtd.LastMod)
		if h.PromotedAt.IsZero() || now().Sub(h.PromotedAt) < workflowWindowDuration(window) {
			h.Reasons = append(h.Reasons, "soak_incomplete")
		}
		ops, err := org.WorkflowOperations(ctx, WorkflowOperationsRequest{Workflow: f.rollout.Workflow, Window: window})
		if err != nil {
			h.readFailed(ctx, "workflow operations", "workflow.run.get", err)
			return
		}
		h.Partial = ops.Partial
		if w := ops.Workflow(f.rollout.Workflow); w != nil {
			h.Total = w.Total
			h.States = w.States
			for s, n := range w.States {
				if bad[s] {
					h.Bad += n
				}
			}
		}
		if h.Total < g.MinRuns {
			h.Reasons = append(h.Reasons, "too_few_runs")
		}
		if h.Bad > g.MaxBadRuns {
			h.Reasons = append(h.Reasons, "too_many_bad_runs")
		}
		if h.Partial && !g.AllowPartial {
			h.Reasons = append(h.Reasons, "partial")
		}
		h.Passed = len(h.Reasons) == 0
	})
	supported := 0
	out.Passed = true
	for _, h := range out.Orgs {
		if !h.Skipped {
			supported++
		}
		if !h.Passed {
			out.Passed = false
		}
		sort.Strings(h.Reasons)
	}
	if supported == 0 {
		out.Passed = false
	}
	return out, nil
}
