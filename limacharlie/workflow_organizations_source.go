package limacharlie

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// WorkflowOrganizationTarget pairs a destination with a controller-local Secret.
// APIKey is a literal hive://secret/name reference, never the key value.
// OID may be a $ reference on a direct step; bulk targets require literal OIDs.
type WorkflowOrganizationTarget struct {
	OID    string `json:"oid"`
	APIKey string `json:"api_key"`
}

// WorkflowTargetedStep is a parsed top-level destination or bounded bulk call.
type WorkflowTargetedStep struct {
	Step              string                       `json:"step"`
	Use               string                       `json:"use"`
	Action            string                       `json:"action,omitempty"`
	Organization      WorkflowOrganizationTarget   `json:"organization,omitempty"`
	Targets           []WorkflowOrganizationTarget `json:"targets,omitempty"`
	Workflow          string                       `json:"workflow,omitempty"`
	SHA256            string                       `json:"sha256,omitempty"`
	OIDs              []string                     `json:"oids,omitempty"`
	OIDsRef           string                       `json:"oids_ref,omitempty"`
	MaxOrganizations  int                          `json:"max_organizations,omitempty"`
	Concurrency       int                          `json:"concurrency,omitempty"`
	StopAfterFailures int                          `json:"stop_after_failures,omitempty"`
	Conditional       bool                         `json:"conditional,omitempty"`
}

// WorkflowOrganizationScope freezes the exact destination/Secret pairs an approval covers.
type WorkflowOrganizationScope struct {
	Step    string                       `json:"step"`
	Targets []WorkflowOrganizationTarget `json:"targets"`
}

// WorkflowOrganizationRun describes a destination. RunID belongs to the controller,
// not OID; use the controller organization when reading the child run.
type WorkflowOrganizationRun struct {
	Step   string `json:"step"`
	OID    string `json:"oid"`
	State  string `json:"state"`
	RunID  string `json:"run_id,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// WorkflowOrganizationParent links a controller-owned child to its controller-owned parent.
// OID is the destination of the child, not the organization in which the parent is stored.
type WorkflowOrganizationParent struct {
	OID      string `json:"oid"`
	RunID    string `json:"run_id"`
	Workflow string `json:"workflow"`
	Step     string `json:"step"`
}

// WorkflowForEachOrgItem is one target of a for_each_org step.
type WorkflowForEachOrgItem struct {
	OID   string `json:"oid"`
	State string `json:"state"`
}

// WorkflowForEachOrgOutput is a for_each_org step's output: metadata only.
// Count is every organization selected; Failed includes unknown, blocked
// and cancelled targets. Retry failures with a new run on an explicit
// subset: never repeat a write whose outcome is unknown without checking.
type WorkflowForEachOrgOutput struct {
	Count     int                      `json:"count"`
	Completed int                      `json:"completed"`
	Failed    int                      `json:"failed"`
	Skipped   int                      `json:"skipped"`
	Items     []WorkflowForEachOrgItem `json:"items"`
}

// ParseWorkflowForEachOrgOutput decodes and checks a for_each_org step's
// output: every count accounted for, one item per selected organization,
// each OID once.
func ParseWorkflowForEachOrgOutput(raw json.RawMessage) (*WorkflowForEachOrgOutput, error) {
	if workflowDuplicateKey(raw) {
		return nil, fmt.Errorf("the for_each_org output repeats a field")
	}
	var out WorkflowForEachOrgOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("the for_each_org output is not an object of the expected shape")
	}
	if out.Count < 1 || out.Count > WorkflowMaxOrganizationTargets || len(out.Items) != out.Count {
		return nil, fmt.Errorf("invalid for_each_org item count")
	}
	completed, failed, skipped := 0, 0, 0
	seen := make(map[string]bool, len(out.Items))
	for i, it := range out.Items {
		if !ValidWorkflowOID(it.OID) || seen[it.OID] || it.State == "" {
			return nil, fmt.Errorf("the for_each_org output's item %d is invalid", i)
		}
		seen[it.OID] = true
		switch it.State {
		case "completed":
			completed++
		case "skipped":
			skipped++
		case "failed", "blocked", "unknown", "cancelled", "expired", "denied":
			failed++
		default:
			return nil, fmt.Errorf("the for_each_org output's item %d has no terminal state", i)
		}
	}
	if out.Completed != completed || out.Failed != failed || out.Skipped != skipped {
		return nil, fmt.Errorf("the for_each_org output's counts do not match its items")
	}
	return &out, nil
}

// workflowTargetableUses can carry "organization".
var workflowTargetableUses = map[string]bool{
	"lc": true, "sensor.get": true, "sensor.verify": true, "sensor.isolate": true, "extension": true,
}

// workflowTargetedWrite reports whether a targeted step of this use needs an
// approval the SDK can see from the source alone. Targeted lc actions that
// write also need one; which lc actions write is the catalog's call, so the
// service checks those.
func workflowTargetedWrite(use string) bool {
	switch use {
	case "extension", "sensor.isolate", WorkflowUseForEachOrg:
		return true
	}
	return false
}

// workflowRef reports whether v is a $ reference to an input or an earlier
// output.
func workflowRef(v string) bool {
	rest, ok := strings.CutPrefix(v, "$")
	return ok && ValidWorkflowFieldPath(rest)
}

type workflowRawStep struct {
	index int
	raw   map[string]json.RawMessage
	id    string
	use   string
}

func (s workflowRawStep) path(field string) string {
	p := fmt.Sprintf("steps[%d]", s.index)
	if ValidWorkflowName(s.id) {
		p = "steps." + s.id
	}
	if field != "" {
		p += "." + field
	}
	return p
}

func (s workflowRawStep) str(field string) string {
	var v string
	_ = json.Unmarshal(s.raw[field], &v)
	return v
}

func (s workflowRawStep) has(field string) bool {
	_, ok := s.raw[field]
	return ok
}

// workflowInt reads a JSON integer, reporting whether it is one.
func workflowInt(raw json.RawMessage) (int, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var n json.Number
	if dec.Decode(&n) != nil {
		return 0, false
	}
	i, err := n.Int64()
	if err != nil || i < -1<<31 || i > 1<<31-1 {
		return 0, false
	}
	return int(i), true
}

// WorkflowTargetedSteps returns a source's organization-targeted top-level
// steps, in order, with the issues CheckWorkflowMultiOrgSource reports.
// A source that is not a JSON object with a steps array has no targeted
// steps and one issue.
func WorkflowTargetedSteps(source string) ([]WorkflowTargetedStep, []WorkflowIssue) {
	issues := []WorkflowIssue{}
	add := func(path, code, msg string) {
		issues = append(issues, WorkflowIssue{Path: path, Code: code, Message: msg})
	}
	var top struct {
		Steps []json.RawMessage `json:"steps"`
	}
	if ValidateWorkflowSource([]byte(source)) != nil || workflowStrictDecode([]byte(source), &map[string]json.RawMessage{}) != nil || json.Unmarshal([]byte(source), &top) != nil {
		add("source", "source_invalid", "the source must be valid schema 1 JSON with inputs and steps, within the source size limit and without duplicate keys")
		return nil, issues
	}
	steps := make([]workflowRawStep, 0, len(top.Steps))
	for i, raw := range top.Steps {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil || m == nil {
			m = map[string]json.RawMessage{}
		}
		s := workflowRawStep{index: i, raw: m}
		s.id, s.use = s.str("id"), s.str("use")
		steps = append(steps, s)
	}

	var out []WorkflowTargetedStep
	targetedAt := map[int]bool{}
	coordinator := -1
	for i, s := range steps {
		// Nested steps never target another organization.
		for _, field := range []string{"do", "branches"} {
			if raw, ok := s.raw[field]; ok && workflowNestedTargets(raw, 0) {
				add(s.path(field), "organization_nested", "steps inside foreach, parallel or other nested steps cannot target another organization")
			}
		}
		if raw, ok := s.raw["with"]; ok && workflowJSONKind(raw) == '{' {
			var with map[string]json.RawMessage
			if json.Unmarshal(raw, &with) == nil {
				if _, inWith := with["organization"]; inWith {
					add(s.path("with.organization"), "organization_in_with", "the target goes in the step's organization field, outside with")
				}
			}
		}
		orgRaw, targeted := s.raw["organization"]
		bulk := s.use == WorkflowUseForEachOrg
		if s.use == "remote_workflow" {
			add(s.path("use"), "retired_syntax", "remote_workflow is no longer supported; use an explicit organization and API-key Secret")
			continue
		}
		if !targeted && !bulk {
			continue
		}
		if !bulk && !workflowTargetableUses[s.use] {
			add(s.path("organization"), "organization_not_allowed", "only top-level lc, sensor and extension actions support organization")
			continue
		}
		ts := WorkflowTargetedStep{Step: s.id, Use: s.use, Action: s.str("action"), Conditional: s.has("when")}
		if !ValidWorkflowName(s.id) {
			add(s.path("id"), "step_invalid", "a targeted step needs a valid id")
		}
		if bulk {
			workflowCheckChildStep(s, &ts, add)
		} else {
			if !workflowCheckTarget(s, orgRaw, &ts.Organization, add) {
				continue
			}
			if s.use == "lc" && (len(ts.Action) > 96 || !workflowNativeActionRe.MatchString(ts.Action)) {
				add(s.path("action"), "action_invalid", "a targeted lc step needs a valid bare action name")
			}
			if s.use == "extension" {
				ext, action, ok := strings.Cut(ts.Action, "/")
				if !ok || !ValidWorkflowName(ext) || !ValidWorkflowName(action) {
					add(s.path("action"), "action_invalid", "a targeted extension step needs extension/action")
				}
			}
		}
		if s.use == WorkflowUseForEachOrg {
			if coordinator >= 0 {
				add(s.path(""), "for_each_org_repeated", "a workflow holds at most one for_each_org step")
			} else {
				coordinator = i
			}
		}
		if workflowTargetedWrite(s.use) {
			if ts.Conditional {
				add(s.path("when"), "approval_required", "an organization-targeted write cannot be conditional: it runs right after an unconditional approval")
			}
			if i == 0 || steps[i-1].use != "approval" || steps[i-1].has("when") {
				add(s.path(""), "approval_required", "an organization-targeted write needs an unconditional approval step right before it")
			}
		}
		out = append(out, ts)
		targetedAt[i] = true
	}

	if coordinator >= 0 {
		for i, s := range steps {
			if i == coordinator {
				continue
			}
			if targetedAt[i] {
				add(s.path("organization"), "coordinator_targeted", "a workflow with a for_each_org step holds no other organization-targeted step")
			}
			// Before the approval that covers for_each_org, only
			// transform, map and filter steps.
			if i < coordinator-1 {
				switch s.use {
				case "transform", "map", "filter":
				default:
					add(s.path("use"), "for_each_org_preamble", "before a for_each_org step's approval only transform, map and filter steps are allowed")
				}
			}
		}
	}

	// A sensor isolation and its verification, and a bulk preview and its
	// execution, act on the same organization.
	lastIsolate := -1
	for i, s := range steps {
		switch {
		case s.use == "sensor.isolate":
			lastIsolate = i
		case s.use == "sensor.verify" && lastIsolate >= 0:
			if !workflowSameTarget(steps[lastIsolate], s) {
				add(s.path("organization"), "target_mismatch", "a sensor.verify step targets the organization of the sensor.isolate step before it")
			}
		case s.use == "lc" && s.str("action") == "email.bulk.execute" && i >= 2:
			if p := steps[i-2]; p.use == "lc" && p.str("action") == "email.bulk.preview" && !workflowSameTarget(p, s) {
				add(s.path("organization"), "target_mismatch", "a bulk execution targets the organization of its preview")
			}
		}
	}
	sort.SliceStable(issues, func(i, j int) bool { return issues[i].Path < issues[j].Path })
	return out, issues
}

// CheckWorkflowMultiOrgSource reports, locally, the multi-organization
// rules a source breaks that can be seen from the source alone: a targeted
// step's organization field and for_each_org settings,
// the approval before a targeted write, nested targets, one for_each_org
// per workflow with only transform, map and filter before its approval
// and no other targeted step, and the same target for an isolation and its
// verification or a bulk preview and its execution. A source without any
// of these has no issue. The service checks everything again, including
// which lc actions write and need an approval.
func CheckWorkflowMultiOrgSource(source string) []WorkflowIssue {
	_, issues := WorkflowTargetedSteps(source)
	return issues
}

// workflowCheckTarget checks a direct step's organization pair.
func workflowCheckTarget(s workflowRawStep, raw json.RawMessage, out *WorkflowOrganizationTarget, add func(path, code, msg string)) bool {
	path := s.path("organization")
	if workflowExactDecode(raw, out, "oid", "api_key") != nil {
		add(path, "organization_invalid", "organization must contain only oid and api_key")
		return false
	}
	if !ValidWorkflowOID(out.OID) && !workflowRef(out.OID) {
		add(path+".oid", "organization_invalid", "oid must be a canonical organization id or $ reference")
		return false
	}
	if workflowSecretRef("api_key", out.APIKey) != nil {
		add(path+".api_key", "organization_invalid", "api_key must be a literal controller Secret reference: hive://secret/name")
		return false
	}
	return true
}

// workflowCheckChildStep checks explicit bulk destinations and limits.
func workflowCheckChildStep(s workflowRawStep, ts *WorkflowTargetedStep, add func(path, code, msg string)) {
	allowed := map[string]bool{"id": true, "use": true, "targets": true, "workflow": true, "sha256": true, "with": true}
	if s.use == WorkflowUseForEachOrg {
		for _, k := range []string{"max_organizations", "concurrency", "stop_after_failures", "oids"} {
			allowed[k] = true
		}
	}
	for k := range s.raw {
		if !allowed[k] && k != "when" {
			add(s.path(k), "unknown_field", s.use+" does not take "+k)
		}
	}
	ts.Workflow, ts.SHA256 = s.str("workflow"), s.str("sha256")
	if !ValidWorkflowName(ts.Workflow) {
		add(s.path("workflow"), "workflow_invalid", "workflow must be a workflow name")
	}
	if !workflowSHA256Re.MatchString(ts.SHA256) {
		add(s.path("sha256"), "digest_invalid", "sha256 must be the exact approved digest: 64 lowercase hex characters")
	}
	if raw, ok := s.raw["with"]; ok && workflowJSONKind(raw) != '{' {
		add(s.path("with"), "with_invalid", "with must be an object")
	}
	var targetRaw []json.RawMessage
	if json.Unmarshal(s.raw["targets"], &targetRaw) != nil || len(targetRaw) < 1 || len(targetRaw) > WorkflowMaxOrganizationTargets {
		add(s.path("targets"), "targets_invalid", "targets must contain 1 to 2000 explicit organization/Secret pairs")
	} else {
		seen := map[string]bool{}
		for i, raw := range targetRaw {
			var target WorkflowOrganizationTarget
			path := fmt.Sprintf("%s[%d]", s.path("targets"), i)
			if workflowExactDecode(raw, &target, "oid", "api_key") != nil || !ValidWorkflowOID(target.OID) || workflowSecretRef("api_key", target.APIKey) != nil || seen[target.OID] {
				add(path, "target_invalid", "each target needs a distinct literal organization id and a literal Secret reference")
			} else {
				seen[target.OID] = true
				ts.Targets = append(ts.Targets, target)
			}
		}
	}
	bounded := func(field string, lo, hi, def int, required bool) int {
		raw, ok := s.raw[field]
		if !ok {
			if required {
				add(s.path(field), "limit_invalid", fmt.Sprintf("%s is required: %d to %d", field, lo, hi))
			}
			return def
		}
		n, isInt := workflowInt(raw)
		if !isInt || n < lo || n > hi {
			add(s.path(field), "limit_invalid", fmt.Sprintf("%s must be an integer from %d to %d", field, lo, hi))
			return def
		}
		return n
	}
	ts.MaxOrganizations = bounded("max_organizations", 1, WorkflowMaxOrganizationTargets, 0, true)
	ts.Concurrency = bounded("concurrency", 1, WorkflowMaxForEachOrgConcurrency, WorkflowDefaultForEachOrgConcurrency, false)
	ts.StopAfterFailures = bounded("stop_after_failures", 1, WorkflowMaxOrganizationTargets, WorkflowDefaultStopAfterFailures, false)
	raw, ok := s.raw["oids"]
	if !ok {
		return
	}
	switch workflowJSONKind(raw) {
	case '"':
		ref := s.str("oids")
		if !workflowRef(ref) {
			add(s.path("oids"), "oids_invalid", "oids must be a list of organization ids or a $ reference to one")
			return
		}
		ts.OIDsRef = ref
	case '[':
		var list []string
		if json.Unmarshal(raw, &list) != nil || len(list) == 0 || len(list) > WorkflowMaxOrganizationTargets {
			add(s.path("oids"), "oids_invalid", fmt.Sprintf("oids must hold 1 to %d organization ids", WorkflowMaxOrganizationTargets))
			return
		}
		seen := map[string]bool{}
		for i, oid := range list {
			if !ValidWorkflowOID(oid) || seen[oid] {
				add(fmt.Sprintf("%s[%d]", s.path("oids"), i), "oids_invalid", "each oid must be a canonical lowercase organization id, listed once")
				return
			}
			seen[oid] = true
		}
		if ts.MaxOrganizations > 0 && len(list) > ts.MaxOrganizations {
			add(s.path("oids"), "max_organizations_exceeded", "oids lists more organizations than max_organizations: nothing is truncated, the step is refused")
		}
		ts.OIDs = list
	default:
		add(s.path("oids"), "oids_invalid", "oids must be a list of organization ids or a $ reference to one")
	}
}

// workflowNestedTargets reports whether nested steps (an object or list of
// them, at any depth) target another organization.
func workflowNestedTargets(raw json.RawMessage, depth int) bool {
	if depth > 32 {
		return true
	}
	switch workflowJSONKind(raw) {
	case '[':
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) != nil {
			return false
		}
		for _, e := range list {
			if workflowNestedTargets(e, depth+1) {
				return true
			}
		}
	case '{':
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return false
		}
		if _, ok := m["organization"]; ok {
			return true
		}
		var use string
		_ = json.Unmarshal(m["use"], &use)
		if use == "remote_workflow" || use == WorkflowUseForEachOrg {
			return true
		}
		for _, field := range []string{"do", "branches"} {
			if r, ok := m[field]; ok && workflowNestedTargets(r, depth+1) {
				return true
			}
		}
	}
	return false
}

// workflowSameTarget reports whether two steps carry the same organization
// field (both none counts as the same).
func workflowSameTarget(a, b workflowRawStep) bool {
	ra, okA := a.raw["organization"]
	rb, okB := b.raw["organization"]
	if okA != okB {
		return false
	}
	if !okA {
		return true
	}
	var ta, tb WorkflowOrganizationTarget
	if json.Unmarshal(ra, &ta) != nil || json.Unmarshal(rb, &tb) != nil {
		return false
	}
	return ta == tb
}

// WorkflowSourceActions returns the catalog action names used by a reusable
// workflow (workflowStepAction of
// every lc, extension and sensor step, nested ones included), and whether
// the source can run for each organization: a workflow a for_each_org step runs
// never targets another organization itself (no delegation chains).
func WorkflowSourceActions(source string) (grants []string, delegable bool) {
	var top struct {
		Steps []json.RawMessage `json:"steps"`
	}
	if ValidateWorkflowSource([]byte(source)) != nil || workflowDuplicateKey([]byte(source)) || json.Unmarshal([]byte(source), &top) != nil {
		return nil, false
	}
	set := map[string]bool{}
	delegable = true
	var walk func(raw json.RawMessage, depth int)
	walk = func(raw json.RawMessage, depth int) {
		if depth > 32 {
			delegable = false
			return
		}
		switch workflowJSONKind(raw) {
		case '[':
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) == nil {
				for _, e := range list {
					walk(e, depth+1)
				}
			}
		case '{':
			var m map[string]json.RawMessage
			if json.Unmarshal(raw, &m) != nil {
				return
			}
			var use, action string
			_ = json.Unmarshal(m["use"], &use)
			_ = json.Unmarshal(m["action"], &action)
			if _, ok := m["organization"]; ok || use == "remote_workflow" || use == WorkflowUseForEachOrg {
				delegable = false
			}
			if g := workflowStepAction(use, action); g != "" {
				set[g] = true
			} else {
				switch use {
				case "transform", "map", "filter", "branch", "jump", "approval", "wait":
				default:
					delegable = false
				}
			}
			if raw, ok := m["prompt"]; ok {
				var prompt struct {
					Channel    string `json:"channel"`
					Escalation string `json:"escalate_channel"`
				}
				if json.Unmarshal(raw, &prompt) != nil || prompt.Channel != "" || prompt.Escalation != "" {
					delegable = false
				}
			}
			for _, field := range []string{"do", "branches"} {
				if r, ok := m[field]; ok {
					walk(r, depth+1)
				}
			}
		}
	}
	for _, s := range top.Steps {
		walk(s, 0)
	}
	for g := range set {
		grants = append(grants, g)
	}
	sort.Strings(grants)
	return grants, delegable
}
