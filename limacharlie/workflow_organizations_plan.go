package limacharlie

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// workflowRecordExpired reports whether a record's expiry (Unix
// milliseconds; 0 is none) has passed: the hive then treats it as absent.
func workflowRecordExpired(m UsrMtd) bool {
	return m.Expiry != 0 && m.Expiry < time.Now().UnixMilli()
}

// A dry run of an organization-targeted step, computed by the client from
// what the caller may read (experimental). It never starts, approves or
// writes anything, and never claims more than it could check: what it
// cannot read is reported as unknown. The service checks effective
// authority again each time it dispatches a step.

// Target eligibility is unknown until the actual API key is used, or blocked
// when a known configuration or budget issue prevents execution.
const (
	WorkflowOrgBlocked = "blocked"
	WorkflowOrgUnknown = "unknown"
)

// WorkflowOrgDispatchRequest selects a direct or bulk step to preview.
// Inputs resolve $input references; references to earlier outputs remain unknown.
// This API reads only controller configuration and usage, never Secret values or target APIs.
type WorkflowOrgDispatchRequest struct {
	Workflow string
	Step     string
	Source   string
	Inputs   map[string]any
}

// WorkflowOrgTargetPlan is an exact destination and Secret reference. Eligibility
// is always unknown unless a known configuration issue blocks it. The API key is
// never fetched to test permissions, validity or product availability.
type WorkflowOrgTargetPlan struct {
	OID         string          `json:"oid"`
	APIKey      string          `json:"api_key"`
	Eligibility string          `json:"eligibility"`
	Issues      []WorkflowIssue `json:"issues"`
}

// WorkflowOrgBudget compares the proposed run's units with the
// controller's monthly run limits.
type WorkflowOrgBudget struct {
	OrganizationLimit int64 `json:"organization_limit"`
	OrganizationUnits int64 `json:"organization_units"`
	WorkflowLimit     int64 `json:"workflow_limit"`
	WorkflowUnits     int64 `json:"workflow_units"`
	// Remaining is the fewest units either limit still allows this month;
	// WorkflowUnlimitedRuns when neither has a limit.
	Remaining int64 `json:"remaining"`
	// Fits is true when MaxUnits is within Remaining.
	Fits bool `json:"fits"`
}

// WorkflowOrgDispatchPlan is what a step would dispatch, and where it
// would be refused.
type WorkflowOrgDispatchPlan struct {
	// OID is the controller.
	OID      string `json:"oid"`
	Workflow string `json:"workflow"`
	// SHA256 is the digest of the source planned.
	SHA256 string `json:"sha256"`
	Step   string `json:"step"`
	Use    string `json:"use"`
	// ChildWorkflow and ChildSHA256 name a controller-owned reusable workflow.
	ChildWorkflow string `json:"child_workflow,omitempty"`
	ChildSHA256   string `json:"child_sha256,omitempty"`
	// OIDs are the exact targets, in order, when TargetsResolved.
	OIDs            []string `json:"oids"`
	TargetsResolved bool     `json:"targets_resolved"`
	// MaxOrganizations, Concurrency and StopAfterFailures are a
	// for_each_org step's limits, defaults applied.
	MaxOrganizations  int `json:"max_organizations,omitempty"`
	Concurrency       int `json:"concurrency,omitempty"`
	StopAfterFailures int `json:"stop_after_failures,omitempty"`
	// RequiredActions names catalog actions; it does not assert key permissions.
	RequiredActions []string `json:"required_actions,omitempty"`
	// MaxUnits includes the controller start for an ordinary run (one unit).
	// A bulk coordinator instead counts one unit per target it starts.
	MaxUnits int64 `json:"max_units"`
	// Budget is nil when MaxUnits is 0 or the usage could not be read.
	Budget  *WorkflowOrgBudget      `json:"budget,omitempty"`
	Targets []WorkflowOrgTargetPlan `json:"targets"`
	// Issues refuse the step whatever the targets; Unknowns are what could
	// not be checked.
	Issues   []WorkflowIssue `json:"issues"`
	Unknowns []WorkflowIssue `json:"unknowns"`
}

// Blocked reports whether the plan, or any target, would be refused.
func (p *WorkflowOrgDispatchPlan) Blocked() bool {
	if len(p.Issues) > 0 || (p.Budget != nil && !p.Budget.Fits) {
		return true
	}
	for _, t := range p.Targets {
		if t.Eligibility == WorkflowOrgBlocked {
			return true
		}
	}
	return false
}

func (p *WorkflowOrgDispatchPlan) issue(path, code, msg string) {
	p.Issues = append(p.Issues, WorkflowIssue{Path: path, Code: code, Message: msg})
}

func (p *WorkflowOrgDispatchPlan) unknown(path, code, msg string) {
	p.Unknowns = append(p.Unknowns, WorkflowIssue{Path: path, Code: code, Message: msg})
}

// workflowReadOutcome classifies an error reading one record.
type workflowReadOutcome int

const (
	workflowReadOK workflowReadOutcome = iota
	workflowReadMissing
	workflowReadUnauthorized
	workflowReadUnsupported
	workflowReadInvalid
	workflowReadFailed
)

func classifyWorkflowRead(err error) (workflowReadOutcome, string) {
	if err == nil {
		return workflowReadOK, ""
	}
	if recordNotFound(err) {
		return workflowReadMissing, ""
	}
	if unknownHiveAPIError(err) {
		return workflowReadUnsupported, ""
	}
	if perm, ok := unauthorizedAPIError(err); ok {
		msg := "the credentials may not read this record"
		if perm != "" {
			msg += "; it needs " + perm
		}
		return workflowReadUnauthorized, msg
	}
	return workflowReadFailed, "the record could not be read"
}

// WorkflowPlanOrgDispatch previews source destinations, approved Secret references,
// reusable workflow settings and controller monthly usage. It reads only controller
// source, policy and usage records. Secret values, target credentials and target APIs
// are never read. Unknown key access never counts as verified eligibility.
func (org *Organization) WorkflowPlanOrgDispatch(ctx context.Context, req WorkflowOrgDispatchRequest) (*WorkflowOrgDispatchPlan, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !ValidWorkflowName(req.Workflow) {
		return nil, workflowRequestError("workflow must be a workflow name matching %s", workflowNameRe.String())
	}
	if !ValidWorkflowName(req.Step) {
		return nil, workflowRequestError("step must be a step id matching %s", workflowNameRe.String())
	}
	p := &WorkflowOrgDispatchPlan{OID: org.GetOID(), Workflow: req.Workflow, Step: req.Step, OIDs: []string{}, Targets: []WorkflowOrgTargetPlan{}, Issues: []WorkflowIssue{}, Unknowns: []WorkflowIssue{}}
	srcPath, polPath := WorkflowHive+"/"+req.Workflow, WorkflowPolicyHive+"/"+req.Workflow

	// The controller policy approves source bytes and Secret references.
	var policy *WorkflowPolicy
	pol, perr := org.WorkflowGetPolicy(req.Workflow)
	switch outcome, msg := classifyWorkflowRead(perr); outcome {
	case workflowReadOK:
		policy = &pol.Policy
		if !pol.UsrMtd.Enabled || workflowRecordExpired(pol.UsrMtd) || pol.Policy.Paused {
			p.issue(polPath, "policy_disabled", "the policy record is disabled, expired or paused")
		}
	case workflowReadMissing:
		p.issue(polPath, "policy_missing", "there is no policy record: the workflow is a draft")
	case workflowReadUnsupported:
		p.issue(polPath, "unsupported_region", "Workflows are not enabled in this organization's region")
		return p, nil
	default:
		p.unknown(polPath, "policy_unreadable", msg)
	}

	source := req.Source
	if source == "" {
		rec, err := org.WorkflowGetSource(req.Workflow)
		if err != nil {
			return nil, err
		}
		if !rec.UsrMtd.Enabled || workflowRecordExpired(rec.UsrMtd) {
			p.issue(srcPath, "source_disabled", "the stored source is disabled or expired")
		}
		source = rec.Source
		if policy != nil {
			if runs, ok := workflowResolve(rec.Source, rec.Revisions, policy.SHA256); ok {
				source = runs
			} else {
				p.issue(polPath, "digest_mismatch", "the policy approves neither the stored source nor any revision it keeps; the stored source is planned")
			}
		}
	} else if policy != nil && WorkflowSourceSHA256([]byte(source)) != policy.SHA256 {
		p.issue(srcPath, "draft", "the source planned is not the one the policy approves: it runs only once approved")
	}
	p.SHA256 = WorkflowSourceSHA256([]byte(source))

	steps, issues := WorkflowTargetedSteps(source)
	p.Issues = append(p.Issues, issues...)
	var ts *WorkflowTargetedStep
	for i := range steps {
		if steps[i].Step == req.Step {
			ts = &steps[i]
			break
		}
	}
	if ts == nil {
		p.issue("steps."+req.Step, "step_not_targeted", "the source has no valid organization-targeted top-level step with that id")
		return p, nil
	}
	p.Use = ts.Use
	p.ChildWorkflow, p.ChildSHA256 = ts.Workflow, ts.SHA256
	p.MaxOrganizations, p.Concurrency, p.StopAfterFailures = ts.MaxOrganizations, ts.Concurrency, ts.StopAfterFailures
	refs := map[string]string{}
	members := []string{}
	if ts.Use == WorkflowUseForEachOrg {
		for _, target := range ts.Targets {
			refs[target.OID] = target.APIKey
			members = append(members, target.OID)
		}
	}
	p.resolveTargets(ts, req.Inputs, members)
	if ts.Use == WorkflowUseForEachOrg && p.TargetsResolved && len(p.OIDs) > p.MaxOrganizations {
		p.issue("steps."+p.Step+".max_organizations", "max_organizations_exceeded", "the selection exceeds max_organizations; no destinations are truncated")
	}
	granted := map[string]bool{}
	if policy != nil {
		if err := policy.validate(); err != nil {
			p.issue(polPath, "policy_invalid", "the controller policy is invalid")
		}
		for _, ref := range policy.OrganizationKeys {
			granted[ref] = true
		}
	}
	// Even unresolved destinations require approval of the static Secret reference.
	usedRefs := []string{ts.Organization.APIKey}
	if ts.Use == WorkflowUseForEachOrg {
		usedRefs = nil
		for _, target := range ts.Targets {
			usedRefs = append(usedRefs, target.APIKey)
		}
	}
	for _, ref := range usedRefs {
		if policy != nil && !granted[ref] {
			p.issue(polPath+".organization_keys", "key_not_granted", "the policy does not authorize a required API-key Secret reference")
			break
		}
	}
	for _, oid := range p.OIDs {
		ref := ts.Organization.APIKey
		if ts.Use == WorkflowUseForEachOrg {
			var ok bool
			ref, ok = refs[oid]
			if !ok {
				p.issue("steps."+p.Step+".oids", "target_not_declared", "the subset names an organization absent from targets; nothing is silently dropped")
			}
		}
		if oid == p.OID {
			p.issue("steps."+p.Step, "controller_target", "use the current organization default for controller actions")
		}
		p.Targets = append(p.Targets, WorkflowOrgTargetPlan{OID: oid, APIKey: ref, Eligibility: WorkflowOrgUnknown, Issues: []WorkflowIssue{}})
	}
	if ts.Use == WorkflowUseForEachOrg {
		p.planReusableChild(org, ts)
	} else {
		p.RequiredActions = []string{workflowStepAction(ts.Use, ts.Action)}
	}
	p.unknown("targets", "key_access_unverified", "API-key validity, target permissions and product availability are checked only during execution; this plan reads no Secret values or target APIs")
	if ts.Use == WorkflowUseForEachOrg {
		p.MaxUnits = int64(p.MaxOrganizations)
		if p.TargetsResolved {
			p.MaxUnits = int64(len(p.OIDs))
		}
	} else {
		p.MaxUnits = 1
	}
	p.planBudget(ctx, org)
	if p.Blocked() {
		for i := range p.Targets {
			p.Targets[i].Eligibility = WorkflowOrgBlocked
		}
	}
	return p, nil
}

// resolveTargets fills OIDs from the step's literal target, its inputs, or
// (for for_each_org without oids) every explicitly declared destination.
func (p *WorkflowOrgDispatchPlan) resolveTargets(ts *WorkflowTargetedStep, inputs map[string]any, members []string) {
	path := "steps." + p.Step + ".organization.oid"
	fromInput := func(ref string) (any, bool) {
		name, ok := strings.CutPrefix(ref, "$input.")
		if !ok {
			return nil, false
		}
		root, path, nested := strings.Cut(name, ".")
		input, exists := inputs[root]
		if !exists {
			return nil, false
		}
		// Walk the wire representation so typed slices, Dict and structs
		// resolve like the corresponding JSON in a real start request.
		encoded, err := json.Marshal(input)
		var v any
		if err != nil || json.Unmarshal(encoded, &v) != nil {
			return nil, true
		}
		if !nested {
			return v, true
		}
		for _, key := range strings.Split(path, ".") {
			switch value := v.(type) {
			case map[string]any:
				v, exists = value[key]
				if !exists {
					return nil, true
				}
			case []any:
				i, err := strconv.Atoi(key)
				if err != nil || i < 0 || i >= len(value) || strconv.Itoa(i) != key {
					return nil, true
				}
				v = value[i]
			default:
				return nil, true
			}
		}
		return v, true
	}
	unresolved := func(ref string) {
		p.unknown(path, "targets_unresolved", "the targets come from "+ref+", known only when the run gets there; they are frozen when the step is approved")
	}
	if ts.Use != WorkflowUseForEachOrg {
		oid := ts.Organization.OID
		if strings.HasPrefix(oid, "$") {
			v, ok := fromInput(oid)
			if !ok {
				if strings.HasPrefix(oid, "$input.") {
					p.issue(path, "input_missing", "the input "+oid+" is not given")
					return
				}
				unresolved(oid)
				return
			}
			s, isStr := v.(string)
			if !isStr || !ValidWorkflowOID(s) {
				p.issue(path, "input_invalid", "the input "+oid+" is not a canonical organization id")
				return
			}
			oid = s
		}
		p.OIDs, p.TargetsResolved = []string{oid}, true
		return
	}
	path = "steps." + p.Step + ".oids"
	switch {
	case len(ts.OIDs) > 0:
		p.OIDs, p.TargetsResolved = append([]string{}, ts.OIDs...), true
	case ts.OIDsRef != "":
		v, ok := fromInput(ts.OIDsRef)
		if !ok {
			if strings.HasPrefix(ts.OIDsRef, "$input.") {
				p.issue(path, "input_missing", "the input "+ts.OIDsRef+" is not given")
				return
			}
			unresolved(ts.OIDsRef)
			return
		}
		list := workflowStrings(v)
		raw, isList := v.([]any)
		if _, isStrs := v.([]string); !isList && !isStrs || isList && len(list) != len(raw) || len(list) == 0 || len(list) > WorkflowMaxOrganizationTargets {
			p.issue(path, "input_invalid", "the input "+ts.OIDsRef+" must be a list of 1 to 2000 organization ids")
			return
		}
		seen := map[string]bool{}
		for _, oid := range list {
			if !ValidWorkflowOID(oid) || seen[oid] {
				p.issue(path, "input_invalid", "the input "+ts.OIDsRef+" must list canonical organization ids, each once")
				return
			}
			seen[oid] = true
		}
		p.OIDs, p.TargetsResolved = list, true
	case members != nil:
		p.OIDs, p.TargetsResolved = append([]string{}, members...), true
	default:
		p.unknown(path, "targets_unresolved", "the step targets every explicitly declared destination, and the targets are unavailable")
	}
}

// planReusableChild checks the controller workflow a delegated
// for_each_org step runs and collects the grants it needs.
func (p *WorkflowOrgDispatchPlan) planReusableChild(org *Organization, ts *WorkflowTargetedStep) {
	if !ValidWorkflowName(ts.Workflow) || !workflowSHA256Re.MatchString(ts.SHA256) {
		return
	}
	polPath := WorkflowPolicyHive + "/" + ts.Workflow
	pol, err := org.WorkflowGetPolicy(ts.Workflow)
	switch outcome, msg := classifyWorkflowRead(err); outcome {
	case workflowReadOK:
		if !pol.UsrMtd.Enabled || workflowRecordExpired(pol.UsrMtd) {
			p.issue(polPath, "child_policy_disabled", "the policy of the workflow run per organization is disabled")
		}
		if pol.Policy.Paused || pol.Policy.MaxActive > 0 || pol.Policy.MaxStartsPerHour > 0 {
			p.issue(polPath, "child_admission", "the reusable workflow is paused or has local admission limits")
		}
		if !pol.Policy.AllowSubflow {
			p.issue(polPath, "child_not_subflow", "the workflow run per organization needs allow_subflow in its policy")
		}
		if pol.Policy.SHA256 != ts.SHA256 {
			p.issue(polPath, "child_digest_not_approved", "the workflow run per organization is pinned to a digest its policy does not approve")
		}
	case workflowReadMissing:
		p.issue(polPath, "child_policy_missing", "the workflow run per organization has no policy")
	default:
		p.unknown(polPath, "child_policy_unreadable", msg)
	}
	srcPath := WorkflowHive + "/" + ts.Workflow
	rec, err := org.WorkflowGetSource(ts.Workflow)
	switch outcome, msg := classifyWorkflowRead(err); outcome {
	case workflowReadOK:
		if !rec.UsrMtd.Enabled || workflowRecordExpired(rec.UsrMtd) {
			p.issue(srcPath, "child_source_disabled", "the reusable workflow is disabled or expired")
		}
		child, ok := workflowResolve(rec.Source, rec.Revisions, ts.SHA256)
		if !ok {
			p.issue(srcPath, "child_digest_missing", "the workflow run per organization keeps no source with the pinned digest")
			return
		}
		grants, delegable := WorkflowSourceActions(child)
		if !delegable {
			p.issue(srcPath, "child_not_reusable", "the workflow targets other organizations or uses a step unavailable in a targeted reusable workflow")
		}
		p.RequiredActions = grants
		if p.RequiredActions == nil {
			p.RequiredActions = []string{}
		}
	case workflowReadMissing:
		p.issue(srcPath, "child_source_missing", "the workflow run per organization does not exist")
	default:
		p.unknown(srcPath, "child_source_unreadable", msg)
	}
}

// planBudget compares MaxUnits with the controller's current usage.
func (p *WorkflowOrgDispatchPlan) planBudget(ctx context.Context, org *Organization) {
	usage, err := org.WorkflowGetUsage(ctx, WorkflowUsageOptions{Workflow: p.Workflow})
	if err != nil || len(usage.Workflows) != 1 {
		p.unknown("usage", "budget_unknown", "the controller's run usage could not be read (it needs workflow.run.get)")
		return
	}
	b := &WorkflowOrgBudget{
		OrganizationLimit: usage.Organization.Limit, OrganizationUnits: usage.Organization.Units,
		WorkflowLimit: usage.Workflows[0].Limit, WorkflowUnits: usage.Workflows[0].Units,
		Remaining: WorkflowUnlimitedRuns,
	}
	for _, l := range [][2]int64{{b.OrganizationLimit, b.OrganizationUnits}, {b.WorkflowLimit, b.WorkflowUnits}} {
		if l[0] == WorkflowUnlimitedRuns {
			continue
		}
		left := max(l[0]-l[1], 0)
		if b.Remaining == WorkflowUnlimitedRuns || left < b.Remaining {
			b.Remaining = left
		}
	}
	b.Fits = b.Remaining == WorkflowUnlimitedRuns || p.MaxUnits <= b.Remaining
	p.Budget = b
}
