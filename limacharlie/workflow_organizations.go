package limacharlie

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

// Cross-organization Workflows use explicit destinations and controller-local
// API-key Secret references. Target access is enforced by the target's API key.
const (
	WorkflowMaxOrganizationTargets       = 2000
	WorkflowMaxOrganizationKeys          = 2000
	WorkflowMaxForEachOrgConcurrency     = 32
	WorkflowDefaultForEachOrgConcurrency = 4
	WorkflowDefaultStopAfterFailures     = 1
	WorkflowUseForEachOrg                = "for_each_org"
	WorkflowOrgStatePending              = "pending"
	WorkflowOrgStateSkipped              = "skipped"
	WorkflowOrgStateBlocked              = "blocked"
	WorkflowOrgStateFailed               = "failed"
	WorkflowOrgStateUnknown              = "unknown"
)

var workflowNativeActionRe = regexp.MustCompile(`^[a-z][a-z0-9_.-]*$`)

var workflowOIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidWorkflowOID reports whether oid is a canonical lowercase nonzero UUID.
func ValidWorkflowOID(oid string) bool {
	return workflowOIDRe.MatchString(oid) && oid != "00000000-0000-0000-0000-000000000000"
}

func validateOrganizationKeys(keys []string) error {
	if len(keys) > WorkflowMaxOrganizationKeys {
		return fmt.Errorf("organization_keys exceeds %d references", WorkflowMaxOrganizationKeys)
	}
	seen := map[string]bool{}
	for _, key := range keys {
		if err := workflowSecretRef("organization_keys", key); err != nil {
			return err
		}
		if seen[key] {
			return errors.New("organization_keys must not repeat a reference")
		}
		seen[key] = true
	}
	return nil
}

// workflowStepAction returns the catalog action name, never an authority grant.
func workflowStepAction(use, action string) string {
	switch use {
	case "lc":
		if action != "" {
			return "lc." + action
		}
	case "extension":
		if action != "" {
			return "extension:" + action
		}
	case "sensor.get", "sensor.verify", "sensor.isolate":
		return use
	}
	return ""
}

// workflowExactDecode decodes one JSON object into out as
// workflowStrictDecode does, and also refuses null anywhere and any key
// whose spelling differs from a field of out (encoding/json would otherwise
// accept "OIDS" for "oids").
func workflowExactDecode(raw []byte, out any, keys ...string) error {
	if workflowHasNull(raw) {
		return errors.New("must not hold null")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return errors.New("must be a JSON object")
	}
	allowed := make(map[string]bool, len(keys))
	for _, k := range keys {
		allowed[k] = true
	}
	for k := range top {
		if !allowed[k] {
			return errors.New("holds a field that is unknown or of the wrong type")
		}
	}
	return workflowStrictDecode(raw, out)
}

// workflowHasNull reports whether a JSON document holds null at any depth.
func workflowHasNull(raw []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if tok == nil {
			return true
		}
	}
}

// checkWorkflowOrgSyncConfig checks targeted sources against their controller and
// the approved policy references. Old experimental records are rejected explicitly.
func checkWorkflowOrgSyncConfig(oid string, conf OrgConfig, add func(path, code, msg string)) {
	for _, hive := range []string{"workflow_fleet", "workflow_delegation"} {
		if _, found := conf.Hives[hive]; found {
			add("hives."+hive, "retired_hive", "use source organization/API-key pairs and workflow_policy.organization_keys")
		}
	}
	checkSource := func(source, path string) {
		steps, issues := WorkflowTargetedSteps(source)
		for _, issue := range issues {
			if issue.Code == "source_invalid" && ValidateWorkflowSource([]byte(source)) != nil {
				continue // Already reported by the general source validator.
			}
			issuePath := path
			if issue.Path != "source" {
				issuePath += "." + issue.Path
			}
			add(issuePath, issue.Code, issue.Message)
		}
		for _, step := range steps {
			targets := step.Targets
			if step.Use != WorkflowUseForEachOrg {
				targets = []WorkflowOrganizationTarget{step.Organization}
			}
			for _, target := range targets {
				if oid != "" && target.OID == oid {
					add(path+".steps."+step.Step, "controller_target", "use the current organization default for controller actions")
				}
			}
		}
	}
	for name, rec := range conf.Hives[WorkflowHive] {
		if source, ok := rec.Data["source"].(string); ok {
			checkSource(source, "hives."+WorkflowHive+"."+name+".data.source")
		}
	}
	for name, rec := range conf.Hives[WorkflowPolicyHive] {
		path := "hives." + WorkflowPolicyHive + "." + name + ".data"
		if _, ok := rec.Data["fleets"]; ok {
			add(path+".fleets", "retired_field", "replace fleets with organization_keys")
		}
		sourceRec, found := conf.Hives[WorkflowHive][name]
		if !found {
			continue
		}
		source, _ := sourceRec.Data["source"].(string)
		revisions, err := workflowRecordRevisions(sourceRec.Data)
		if err != nil {
			continue
		}
		policy := workflowPolicyFromData(rec.Data)
		approved, ok := workflowResolve(source, revisions, policy.SHA256)
		if !ok {
			continue
		}
		if approved != source {
			checkSource(approved, "hives."+WorkflowHive+"."+name+".data.revisions."+policy.SHA256)
		}
		for _, issue := range workflowOrganizationIssues(oid, approved, policy) {
			if issue.Code != "key_not_granted" {
				continue // Source structure and destination checks belong to the source.
			}
			add(path+"."+issue.Path, issue.Code, issue.Message)
		}
	}
}

// workflowOrganizationIssues checks source/policy consistency without fetching Secrets.
func workflowOrganizationIssues(oid, source string, policy WorkflowPolicy) []WorkflowIssue {
	steps, issues := WorkflowTargetedSteps(source)
	granted := map[string]bool{}
	for _, ref := range policy.OrganizationKeys {
		granted[ref] = true
	}
	for _, step := range steps {
		targets := step.Targets
		if step.Use != WorkflowUseForEachOrg {
			targets = []WorkflowOrganizationTarget{step.Organization}
		}
		for _, target := range targets {
			if oid != "" && target.OID == oid {
				issues = append(issues, WorkflowIssue{Path: "steps." + step.Step, Code: "controller_target", Message: "use the current organization default for controller actions"})
			}
			if !granted[target.APIKey] {
				issues = append(issues, WorkflowIssue{Path: "steps." + step.Step, Code: "key_not_granted", Message: "the policy does not authorize a required API-key Secret reference"})
			}
		}
	}
	return issues
}

// WorkflowOrganizationRetryPlan lists destinations for a separately reviewed new
// run. It starts nothing. Unknown outcomes require reconciliation; denied targets
// require an access change before another attempt. Active/completed targets are
// never offered for retry.
type WorkflowOrganizationRetryPlan struct {
	OIDs      []string `json:"oids"`
	Reconcile []string `json:"reconcile"`
	Denied    []string `json:"denied"`
}

// WorkflowPlanOrganizationRetry groups the receipts of one step. Conflicting,
// malformed or ambiguous receipts fail closed into Reconcile, never OIDs.
func WorkflowPlanOrganizationRetry(run WorkflowRun, step string) WorkflowOrganizationRetryPlan {
	out := WorkflowOrganizationRetryPlan{OIDs: []string{}, Reconcile: []string{}, Denied: []string{}}
	seen := map[string]int{}
	for _, row := range run.OrganizationRuns {
		if row.Step == step && ValidWorkflowOID(row.OID) {
			seen[row.OID]++
		}
	}
	for _, row := range run.OrganizationRuns {
		if row.Step != step || !ValidWorkflowOID(row.OID) || seen[row.OID] == 0 {
			continue
		}
		duplicate := seen[row.OID] > 1
		seen[row.OID] = 0
		switch {
		case duplicate || row.State == "unknown" || row.Reason == "outcome_unknown" || row.Reason == "cancel_during_write":
			out.Reconcile = append(out.Reconcile, row.OID)
		case row.State == "denied" || row.State == "blocked":
			out.Denied = append(out.Denied, row.OID)
		case row.State == "skipped" || row.State == "failed" || row.State == "cancelled" || row.State == "expired":
			out.OIDs = append(out.OIDs, row.OID)
		case row.State == "completed" || row.State == "pending" || row.State == "running" || row.State == "approval" || row.State == "waiting":
		default:
			out.Reconcile = append(out.Reconcile, row.OID)
		}
	}
	return out
}
