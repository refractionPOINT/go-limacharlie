package limacharlie

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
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

// The eligibility of one target in a WorkflowOrgDispatchPlan.
const (
	// WorkflowOrgEligible: every grant the step needs was read and is in
	// place. The service still checks them at dispatch.
	WorkflowOrgEligible = "eligible"
	// WorkflowOrgBlocked: something read refuses the step there.
	WorkflowOrgBlocked = "blocked"
	// WorkflowOrgUnknown: the caller could not read what decides it.
	WorkflowOrgUnknown = "unknown"
)

// WorkflowOrgDispatchRequest selects the step WorkflowPlanOrgDispatch plans.
type WorkflowOrgDispatchRequest struct {
	// Workflow is the controller workflow and Step the id of its
	// organization-targeted step (an lc, sensor or extension step with an
	// organization, a remote_workflow or a for_each_org step).
	Workflow string
	Step     string
	// Source, when set, is planned instead of the source the policy
	// approves (to plan a draft).
	Source string
	// Inputs resolve $input references to the target (oid or oids).
	// References to earlier outputs are resolved only when the run gets
	// there: the plan then reports the targets as unresolved.
	Inputs map[string]any
	// Target returns a client for a target organization, used only to read
	// its workflow_delegation record (and, for a remote workflow, its
	// policy). nil, or an error, leaves that target's eligibility unknown.
	Target func(ctx context.Context, oid string) (*Organization, error)
	// Concurrency bounds the targets read at once (8 when < 1).
	Concurrency int
}

// WorkflowOrgTargetPlan is one target's eligibility.
type WorkflowOrgTargetPlan struct {
	OID         string          `json:"oid"`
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
	// Mode is a for_each_org step's mode.
	Mode  string `json:"mode,omitempty"`
	Fleet string `json:"fleet"`
	Role  string `json:"role"`
	// ChildWorkflow and ChildSHA256 are the workflow a remote_workflow or
	// for_each_org step runs.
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
	// RequiredGrants are the delegation actions each target must grant;
	// nil when the step needs remote_workflows instead, or when they could
	// not be read (see Unknowns).
	RequiredGrants []string `json:"required_grants,omitempty"`
	// MaxUnits includes the controller start for an ordinary run (one unit).
	// A fleet coordinator instead counts one unit per target it starts.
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
	if errors.Is(err, errWorkflowStoredInvalid) {
		return workflowReadInvalid, err.Error()
	}
	return workflowReadFailed, "the record could not be read"
}

// WorkflowPlanOrgDispatch is the client-side dry run of one
// organization-targeted step of a workflow in this (controller)
// organization: the exact targets, role, fleet, digest, concurrency and
// failure stop, the units it may count against the current monthly limits,
// and, for each target the caller can read, whether its delegation grants
// what the step needs. It reads only: the controller's source, policy,
// fleet and usage (workflow.get, workflow_policy.get, workflow.run.get),
// and each target's workflow_delegation (and policy, for a remote
// workflow) through req.Target. Whatever could not be read is reported
// in Unknowns, never assumed. Errors are only for an invalid request or a
// source that cannot be read at all.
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

	// The controller's policy: what it approves and the fleets it uses.
	var policy *WorkflowPolicy
	pol, perr := org.WorkflowGetPolicy(req.Workflow)
	switch outcome, msg := classifyWorkflowRead(perr); outcome {
	case workflowReadOK:
		policy = &pol.Policy
		if !pol.UsrMtd.Enabled || workflowRecordExpired(pol.UsrMtd) {
			p.issue(polPath, "policy_disabled", "the policy record is disabled")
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
		source = rec.Source
		if policy != nil {
			if runs, ok := workflowResolve(rec.Source, rec.Revisions, policy.SHA256); ok {
				source = runs
			} else {
				p.issue(polPath, "digest_mismatch", "the policy approves neither the stored source nor any revision it keeps; the stored source is planned")
			}
		}
	} else if policy != nil && WorkflowSourceSHA256([]byte(source)) != policy.SHA256 {
		p.unknown(srcPath, "draft", "the source planned is not the one the policy approves: it runs only once approved")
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
	p.Use, p.Mode, p.Fleet, p.Role = ts.Use, ts.Mode, ts.Organization.Fleet, ts.Organization.Role
	p.ChildWorkflow, p.ChildSHA256 = ts.Workflow, ts.SHA256
	p.MaxOrganizations, p.Concurrency, p.StopAfterFailures = ts.MaxOrganizations, ts.Concurrency, ts.StopAfterFailures

	if policy != nil {
		roles, ok := policy.Fleets[p.Fleet]
		granted := false
		for _, r := range roles {
			granted = granted || r == p.Role
		}
		if !ok || !granted {
			p.issue(polPath+".fleets."+p.Fleet, "fleet_not_granted", "the policy does not let this workflow use that role through that fleet")
		}
	}

	// The fleet and the exact targets.
	fleetPath := WorkflowFleetHive + "/" + p.Fleet
	var members map[string]bool
	var memberList []string
	fl, ferr := org.WorkflowGetOrgFleet(p.Fleet)
	switch outcome, msg := classifyWorkflowRead(ferr); outcome {
	case workflowReadOK:
		if !fl.UsrMtd.Enabled {
			p.issue(fleetPath, "fleet_disabled", "the fleet is disabled")
		}
		if workflowRecordExpired(fl.UsrMtd) {
			p.issue(fleetPath, "fleet_expired", "the fleet has expired")
		}
		memberList = fl.Data.OIDs
		members = make(map[string]bool, len(memberList))
		for _, oid := range memberList {
			members[oid] = true
		}
	case workflowReadMissing:
		p.issue(fleetPath, "fleet_missing", "the fleet does not exist")
	case workflowReadUnsupported:
		p.issue(fleetPath, "unsupported_feature", "the region does not serve the workflow_fleet hive yet")
	case workflowReadInvalid:
		p.issue(fleetPath, "fleet_invalid", msg)
	default:
		p.unknown(fleetPath, "fleet_unreadable", msg)
	}
	p.resolveTargets(ts, req.Inputs, memberList)
	if p.TargetsResolved && members != nil {
		for _, oid := range p.OIDs {
			if !members[oid] {
				p.issue("steps."+p.Step+".organization", "not_in_fleet", "a selected organization ("+oid+") is not a member of the fleet: nothing is dropped, the step is refused")
			}
		}
	}
	if ts.Use == WorkflowUseForEachOrg && p.TargetsResolved && p.MaxOrganizations > 0 && len(p.OIDs) > p.MaxOrganizations {
		p.issue("steps."+p.Step+".max_organizations", "max_organizations_exceeded", "more organizations are selected than max_organizations: nothing is truncated, the step is refused")
	}

	// What each target must grant.
	switch {
	case ts.Use == WorkflowUseForEachOrg && ts.Mode == WorkflowForEachOrgDelegated:
		p.planDelegatedChild(org, ts)
	case ts.Use == WorkflowUseForEachOrg || ts.Use == WorkflowUseRemoteWorkflow:
		// The target's own workflow: remote_workflows and its local policy.
	default:
		p.RequiredGrants = []string{ts.Grant}
	}

	if ts.Use == WorkflowUseForEachOrg {
		p.MaxUnits = int64(p.MaxOrganizations)
		if p.TargetsResolved {
			p.MaxUnits = int64(len(p.OIDs))
		}
	} else {
		p.MaxUnits = 1
	}
	p.planBudget(ctx, org)
	p.planTargets(ctx, req, ts)
	return p, nil
}

// resolveTargets fills OIDs from the step's literal target, its inputs, or
// (for for_each_org without oids) every fleet member.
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
		if _, isStrs := v.([]string); !isList && !isStrs || isList && len(list) != len(raw) || len(list) == 0 || len(list) > WorkflowMaxFleetOrgs {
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
		p.unknown(path, "targets_unresolved", "the step targets every fleet member, and the fleet could not be read")
	}
}

// planDelegatedChild checks the controller workflow a delegated
// for_each_org step runs and collects the grants it needs.
func (p *WorkflowOrgDispatchPlan) planDelegatedChild(org *Organization, ts *WorkflowTargetedStep) {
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
		grants, delegable := WorkflowSourceGrants(child)
		if !delegable {
			p.issue(srcPath, "child_not_delegable", "the workflow targets other organizations or uses a step unavailable in delegated mode")
		}
		p.RequiredGrants = grants
		if p.RequiredGrants == nil {
			p.RequiredGrants = []string{}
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

// planTargets reads each target's grant.
func (p *WorkflowOrgDispatchPlan) planTargets(ctx context.Context, req WorkflowOrgDispatchRequest, ts *WorkflowTargetedStep) {
	if !p.TargetsResolved {
		return
	}
	p.Targets = make([]WorkflowOrgTargetPlan, len(p.OIDs))
	for i, oid := range p.OIDs {
		p.Targets[i] = WorkflowOrgTargetPlan{OID: oid, Eligibility: WorkflowOrgUnknown, Issues: []WorkflowIssue{}}
	}
	if req.Target == nil {
		p.unknown("targets", "targets_not_inspected", "no target access was given: each target's grant is unknown")
		return
	}
	conc := req.Concurrency
	if conc < 1 {
		conc = 8
	}
	remote := ts.Use == WorkflowUseRemoteWorkflow || ts.Use == WorkflowUseForEachOrg && ts.Mode == WorkflowForEachOrgRemote
	workflowFleetEach(ctx, len(p.Targets), conc, func(i int) {
		t := &p.Targets[i]
		if ctx.Err() != nil {
			t.Issues = append(t.Issues, WorkflowIssue{Path: "targets." + t.OID, Code: "cancelled", Message: ctx.Err().Error()})
			return
		}
		target, err := req.Target(ctx, t.OID)
		if err != nil || target == nil || target.GetOID() != t.OID {
			t.Issues = append(t.Issues, WorkflowIssue{Path: "targets." + t.OID, Code: "target_unavailable", Message: "no client for this organization"})
			return
		}
		t.Eligibility = planTarget(target, p, ts, remote, &t.Issues)
	})
}

// planTarget decides one target's eligibility from its delegation (and,
// for a remote workflow, its policy).
func planTarget(target *Organization, p *WorkflowOrgDispatchPlan, ts *WorkflowTargetedStep, remote bool, issues *[]WorkflowIssue) string {
	add := func(path, code, msg string) {
		*issues = append(*issues, WorkflowIssue{Path: path, Code: code, Message: msg})
	}
	delPath := WorkflowDelegationHive + "/" + p.Role
	d, err := target.WorkflowGetDelegation(p.Role)
	switch outcome, msg := classifyWorkflowRead(err); outcome {
	case workflowReadOK:
	case workflowReadMissing:
		add(delPath, "delegation_missing", "the organization has not granted this role")
		return WorkflowOrgBlocked
	case workflowReadUnsupported:
		add(delPath, "unsupported_region", "the organization's region does not serve multi-organization Workflows")
		return WorkflowOrgBlocked
	case workflowReadInvalid:
		add(delPath, "delegation_invalid", msg)
		return WorkflowOrgBlocked
	default:
		add(delPath, "delegation_unreadable", msg)
		return WorkflowOrgUnknown
	}
	verdict := WorkflowOrgEligible
	block := func(path, code, msg string) {
		add(path, code, msg)
		verdict = WorkflowOrgBlocked
	}
	if !d.UsrMtd.Enabled {
		block(delPath, "delegation_disabled", "the role's grant is disabled")
	}
	if workflowRecordExpired(d.UsrMtd) {
		block(delPath, "delegation_expired", "the role's grant has expired")
	}
	if d.Data.SourceOID != p.OID {
		block(delPath+".source_oid", "delegation_other_source", "the role is granted to another organization")
	}
	listed := false
	for _, w := range d.Data.Workflows {
		listed = listed || w == p.Workflow
	}
	if !listed {
		block(delPath+".workflows", "workflow_not_delegated", "the role is not granted to this workflow")
	}
	if remote {
		if got, ok := d.Data.RemoteWorkflows[ts.Workflow]; !ok || got != ts.SHA256 {
			block(delPath+".remote_workflows", "remote_workflow_not_granted", "the role does not grant starting this workflow at this digest")
			return verdict
		}
		polPath := WorkflowPolicyHive + "/" + ts.Workflow
		pol, err := target.WorkflowGetPolicy(ts.Workflow)
		switch outcome, msg := classifyWorkflowRead(err); outcome {
		case workflowReadOK:
			if !pol.UsrMtd.Enabled || workflowRecordExpired(pol.UsrMtd) {
				block(polPath, "remote_policy_disabled", "the organization's policy for this workflow is disabled")
			}
			if !pol.Policy.AllowSubflow {
				block(polPath, "remote_not_subflow", "the organization's policy for this workflow does not allow_subflow")
			}
			if pol.Policy.SHA256 != ts.SHA256 {
				block(polPath, "remote_digest_not_approved", "the organization's policy approves another digest")
			}
			if pol.Policy.Paused {
				block(polPath, "remote_paused", "the organization's policy for this workflow is paused")
			}
		case workflowReadMissing:
			block(polPath, "remote_policy_missing", "the organization has no policy for this workflow")
		default:
			add(polPath, "remote_policy_unreadable", msg)
			if verdict == WorkflowOrgEligible {
				verdict = WorkflowOrgUnknown
			}
		}
		return verdict
	}
	if p.RequiredGrants == nil {
		if verdict == WorkflowOrgEligible {
			verdict = WorkflowOrgUnknown
		}
		return verdict
	}
	if len(d.Data.Actions) == 0 && len(p.RequiredGrants) == 0 {
		block(delPath+".actions", "action_not_granted", "the role only permits remote workflows")
	}
	granted := make(map[string]bool, len(d.Data.Actions))
	for _, a := range d.Data.Actions {
		granted[a] = true
	}
	var missing []string
	for _, g := range p.RequiredGrants {
		if !granted[g] {
			missing = append(missing, g)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		block(delPath+".actions", "action_not_granted", "the role does not grant "+strings.Join(missing, ", "))
	}
	return verdict
}
