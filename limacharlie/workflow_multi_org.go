package limacharlie

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Multi-organization Workflows (experimental). A workflow in one
// organization (the controller) may act in other organizations of the same
// site, but only where each of those organizations granted it, and never
// through credentials held centrally. Two hives carry the configuration.
// Like workflow_table they are served only where Workflows are enabled and
// reuse the workflow_policy.* permissions (no new permission name):
//
//   - workflow_fleet, in the controller: a named, explicit list of other
//     organizations (WorkflowOrgFleet). Membership alone grants nothing.
//   - workflow_delegation, in each target, named after a role slug: which
//     source organization and source workflows may act there, with which
//     actions, under which local identity, and which local workflows they
//     may start (WorkflowDelegation). The secret stays in the target.
//
// A named connection is the pair (target OID, role). The controller's
// workflow_policy says which roles it uses through each fleet
// (WorkflowPolicy.Fleets); every target's delegation says what that role
// may do there. Effective authority is checked by the service each time a
// step is dispatched; everything this SDK checks locally is advisory.
const (
	// WorkflowFleetHive holds the controller's named fleets.
	WorkflowFleetHive = "workflow_fleet"
	// WorkflowDelegationHive holds, in a target, one grant per role.
	WorkflowDelegationHive = "workflow_delegation"
)

const (
	// WorkflowMaxFleetOrgs bounds a fleet's members, a for_each_org step's
	// oids and max_organizations.
	WorkflowMaxFleetOrgs = 2000
	// WorkflowMaxDelegationWorkflows bounds WorkflowDelegation.Workflows.
	WorkflowMaxDelegationWorkflows = 64
	// WorkflowMaxDelegationActions bounds WorkflowDelegation.Actions.
	WorkflowMaxDelegationActions = 128
	// WorkflowMaxRemoteWorkflows bounds WorkflowDelegation.RemoteWorkflows.
	WorkflowMaxRemoteWorkflows = 64
	// WorkflowMaxPolicyFleets bounds WorkflowPolicy.Fleets.
	WorkflowMaxPolicyFleets = 32
	// WorkflowMaxFleetRoles bounds the roles of one WorkflowPolicy.Fleets
	// entry.
	WorkflowMaxFleetRoles = 32
	// WorkflowMaxForEachOrgConcurrency bounds a for_each_org step's
	// concurrency; WorkflowDefaultForEachOrgConcurrency is its default.
	WorkflowMaxForEachOrgConcurrency     = 32
	WorkflowDefaultForEachOrgConcurrency = 4
	// WorkflowDefaultStopAfterFailures is a for_each_org step's default
	// stop_after_failures.
	WorkflowDefaultStopAfterFailures = 1
	// workflowMaxBareAction bounds the action part of an lc.<action> grant.
	workflowMaxBareAction = 96
)

// The step uses and fields multi-organization Workflows add.
const (
	// WorkflowUseRemoteWorkflow starts one target-local workflow.
	WorkflowUseRemoteWorkflow = "remote_workflow"
	// WorkflowUseForEachOrg runs one approved workflow per fleet member.
	WorkflowUseForEachOrg = "for_each_org"
	// WorkflowForEachOrgDelegated (the default mode) runs a reusable
	// controller workflow once per target, under the target's role.
	WorkflowForEachOrgDelegated = "delegated"
	// WorkflowForEachOrgRemote runs each target's own approved workflow.
	WorkflowForEachOrgRemote = "remote"
)

// The per-organization states a run reports (WorkflowOrganizationRun.State)
// besides the ordinary run states.
const (
	WorkflowOrgStatePending = "pending"
	WorkflowOrgStateSkipped = "skipped"
	WorkflowOrgStateBlocked = "blocked"
	WorkflowOrgStateFailed  = "failed"
	WorkflowOrgStateUnknown = "unknown"
)

var (
	// workflowOIDRe is a canonical, lowercase UUID.
	workflowOIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	// workflowBareActionRe is the action of an lc.<action> grant.
	workflowBareActionRe = regexp.MustCompile(`^[a-z][a-z0-9_.-]*$`)
)

// WorkflowOrgFleet is a workflow_fleet record in the controller: the other
// organizations, by OID, a workflow may target through this fleet. Being a
// member grants nothing: each member still needs a workflow_delegation for
// the role used. A for_each_org step's targets are frozen when it is
// approved; editing the fleet never enlarges a set already approved.
type WorkflowOrgFleet struct {
	// OIDs lists 1 to WorkflowMaxFleetOrgs canonical lowercase OIDs, each
	// once, never the controller itself and never a wildcard.
	OIDs []string `json:"oids"`
}

// WorkflowDelegation is a workflow_delegation record in a target,
// named after a role slug: the only thing that lets a source organization's
// workflows act here. It adds no permission to anyone. Changing Identity,
// Actions or Workflows revokes delegated authority already handed out.
type WorkflowDelegation struct {
	// SourceOID is the controller organization (never this one).
	SourceOID string `json:"source_oid"`
	// Workflows are 1 to WorkflowMaxDelegationWorkflows source workflow
	// names that may use this role.
	Workflows []string `json:"workflows"`
	// Identity is hive://secret/<name>, a local secret whose key targeted
	// actions run with. Required exactly when Actions is set. Writing or
	// re-enabling the record requires read access to it (secret.get).
	Identity string `json:"identity,omitempty"`
	// Actions are 1 to WorkflowMaxDelegationActions exact grants (see
	// ValidWorkflowDelegatedAction): lc.<action>, sensor.get, sensor.verify,
	// sensor.isolate or extension:<extension>/<action>.
	Actions []string `json:"actions,omitempty"`
	// RemoteWorkflows maps 1 to WorkflowMaxRemoteWorkflows local workflow
	// names to the exact digest the source may start (remote_workflow, or
	// for_each_org in remote mode). Each needs allow_subflow in its local
	// policy, which must approve that digest.
	RemoteWorkflows map[string]string `json:"remote_workflows,omitempty"`
}

// ValidWorkflowOID reports whether oid is a canonical lowercase UUID other
// than the zero UUID.
func ValidWorkflowOID(oid string) bool {
	return workflowOIDRe.MatchString(oid) && oid != "00000000-0000-0000-0000-000000000000"
}

// ValidWorkflowDelegatedAction reports whether a is an action a delegation
// may grant: lc.<action> (an action of 1 to 96 characters, [a-z] first then
// [a-z0-9_.-]), sensor.get, sensor.verify, sensor.isolate, or
// extension:<extension>/<action> (two slugs).
func ValidWorkflowDelegatedAction(a string) bool {
	switch a {
	case "sensor.get", "sensor.verify", "sensor.isolate":
		return true
	}
	if bare, ok := strings.CutPrefix(a, "lc."); ok {
		return len(bare) >= 1 && len(bare) <= workflowMaxBareAction && workflowBareActionRe.MatchString(bare)
	}
	if rest, ok := strings.CutPrefix(a, "extension:"); ok {
		ext, action, found := strings.Cut(rest, "/")
		return found && workflowNameRe.MatchString(ext) && workflowNameRe.MatchString(action)
	}
	return false
}

// WorkflowStepGrant returns the delegation grant a step of this use and
// action needs in a target, or "" when the step cannot be targeted: lc
// steps need lc.<action> (extension-backed lc actions included), extension
// steps extension:<action>, and sensor steps their own name.
func WorkflowStepGrant(use, action string) string {
	switch use {
	case "lc":
		if action == "" {
			return ""
		}
		return "lc." + action
	case "extension":
		if action == "" {
			return ""
		}
		return "extension:" + action
	case "sensor.get", "sensor.verify", "sensor.isolate":
		return use
	}
	return ""
}

// ValidateWorkflowOrgFleet checks a workflow_fleet record of the controller
// controllerOID locally. Errors name the field, never an OID.
func ValidateWorkflowOrgFleet(controllerOID string, f WorkflowOrgFleet) error {
	if len(f.OIDs) == 0 || len(f.OIDs) > WorkflowMaxFleetOrgs {
		return fmt.Errorf("oids must hold 1 to %d organizations", WorkflowMaxFleetOrgs)
	}
	seen := make(map[string]bool, len(f.OIDs))
	for i, oid := range f.OIDs {
		if !ValidWorkflowOID(oid) {
			return fmt.Errorf("oids[%d] must be a canonical lowercase organization id", i)
		}
		if oid == controllerOID {
			return fmt.Errorf("oids[%d] is the controller itself: a fleet lists other organizations", i)
		}
		if seen[oid] {
			return fmt.Errorf("oids[%d] repeats an earlier organization", i)
		}
		seen[oid] = true
	}
	return nil
}

// ValidateWorkflowDelegation checks a workflow_delegation record of the
// target targetOID locally. The hive checks the rest, including read access
// to Identity. Errors name the field, never a value.
func ValidateWorkflowDelegation(targetOID string, d WorkflowDelegation) error {
	if !ValidWorkflowOID(d.SourceOID) {
		return fmt.Errorf("source_oid must be a canonical lowercase organization id")
	}
	if d.SourceOID == targetOID {
		return fmt.Errorf("source_oid is this organization: a delegation grants another organization")
	}
	if err := workflowSlugList("workflows", d.Workflows, WorkflowMaxDelegationWorkflows); err != nil {
		return err
	}
	if d.Actions == nil && d.RemoteWorkflows == nil {
		return fmt.Errorf("a delegation grants actions, remote_workflows or both")
	}
	if d.Actions != nil {
		if len(d.Actions) == 0 || len(d.Actions) > WorkflowMaxDelegationActions {
			return fmt.Errorf("actions must hold 1 to %d entries", WorkflowMaxDelegationActions)
		}
		seen := make(map[string]bool, len(d.Actions))
		for i, a := range d.Actions {
			if !ValidWorkflowDelegatedAction(a) {
				return fmt.Errorf("actions[%d] must be lc.<action>, sensor.get, sensor.verify, sensor.isolate or extension:<extension>/<action>", i)
			}
			if seen[a] {
				return fmt.Errorf("actions[%d] repeats an earlier action", i)
			}
			seen[a] = true
		}
		if d.Identity == "" {
			return fmt.Errorf("identity is required with actions: the local secret targeted actions run with")
		}
	}
	if d.Identity != "" {
		if d.Actions == nil {
			return fmt.Errorf("identity is set only with actions")
		}
		if err := workflowSecretRef("identity", d.Identity); err != nil {
			return err
		}
	}
	if d.RemoteWorkflows != nil {
		if len(d.RemoteWorkflows) == 0 || len(d.RemoteWorkflows) > WorkflowMaxRemoteWorkflows {
			return fmt.Errorf("remote_workflows must hold 1 to %d workflows", WorkflowMaxRemoteWorkflows)
		}
		for name, digest := range d.RemoteWorkflows {
			if !workflowNameRe.MatchString(name) {
				return fmt.Errorf("a remote_workflows key must be a workflow name (%s)", workflowNameRe.String())
			}
			if !workflowSHA256Re.MatchString(digest) {
				return fmt.Errorf("remote_workflows.%s must be 64 lowercase hex characters: the digest the policy approves", name)
			}
		}
	}
	return nil
}

// validatePolicyFleets checks WorkflowPolicy.Fleets.
func validatePolicyFleets(fleets map[string][]string) error {
	if fleets == nil {
		return nil
	}
	if len(fleets) == 0 || len(fleets) > WorkflowMaxPolicyFleets {
		return fmt.Errorf("fleets must hold 1 to %d fleets", WorkflowMaxPolicyFleets)
	}
	for slug, roles := range fleets {
		if !workflowNameRe.MatchString(slug) {
			return fmt.Errorf("a fleets key must name a workflow_fleet record (%s)", workflowNameRe.String())
		}
		if err := workflowSlugList("fleets."+slug, roles, WorkflowMaxFleetRoles); err != nil {
			return err
		}
	}
	return nil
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

func decodeWorkflowOrgFleet(raw []byte) (WorkflowOrgFleet, error) {
	var f WorkflowOrgFleet
	err := workflowExactDecode(raw, &f, "oids")
	return f, err
}

func decodeWorkflowDelegation(raw []byte) (WorkflowDelegation, error) {
	var d WorkflowDelegation
	err := workflowExactDecode(raw, &d, "source_oid", "workflows", "identity", "actions", "remote_workflows")
	return d, err
}

// errWorkflowStoredInvalid marks a stored record that was read but does not
// decode or pass the local checks.
var errWorkflowStoredInvalid = errors.New("the stored record is invalid")

// workflowExactRead reads a record of hive and decodes it with decode, then
// checks it with check.
func workflowExactRead[T any](org *Organization, hive, name string, decode func([]byte) (T, error), check func(T) error) (*WorkflowSharedRecord[T], error) {
	hd, err := org.workflowGet(hive, name)
	if err != nil {
		return nil, err
	}
	raw, err := workflowDataJSON(hd.Data)
	if err != nil {
		return nil, fmt.Errorf("%s/%s: %w: it %v", hive, name, errWorkflowStoredInvalid, err)
	}
	out, err := decode(raw)
	if err != nil {
		return nil, fmt.Errorf("%s/%s: %w: it %v", hive, name, errWorkflowStoredInvalid, err)
	}
	if err := check(out); err != nil {
		return nil, fmt.Errorf("%s/%s: %w: %v", hive, name, errWorkflowStoredInvalid, err)
	}
	return &WorkflowSharedRecord[T]{Name: name, Data: out, UsrMtd: hd.UsrMtd, ETag: hd.SysMtd.Etag}, nil
}

// WorkflowGetOrgFleet reads one of this (controller) organization's
// workflow_fleet records. Requires workflow_policy.get and
// workflow_policy.get.mtd.
func (org *Organization) WorkflowGetOrgFleet(name string) (*WorkflowSharedRecord[WorkflowOrgFleet], error) {
	return workflowExactRead(org, WorkflowFleetHive, name, decodeWorkflowOrgFleet, func(f WorkflowOrgFleet) error {
		return ValidateWorkflowOrgFleet(org.GetOID(), f)
	})
}

// WorkflowPutOrgFleet creates (etag "") or updates (at etag) a
// workflow_fleet record, checked locally first. usrMtd nil keeps the stored
// metadata (a new record is enabled). The service checks every change
// again: steps already approved keep their frozen targets and are never
// enlarged, and members removed here are refused from then on. Requires
// workflow_policy.set, workflow_policy.set.mtd and workflow_policy.get.
func (org *Organization) WorkflowPutOrgFleet(name string, f WorkflowOrgFleet, etag string, usrMtd *UsrMtd) error {
	if err := ValidateWorkflowOrgFleet(org.GetOID(), f); err != nil {
		return workflowRequestError("%v", err)
	}
	return workflowSharedPut(org, WorkflowFleetHive, name, f, etag, usrMtd)
}

// WorkflowGetDelegation reads one of this (target) organization's
// workflow_delegation records, named after its role. Requires
// workflow_policy.get and workflow_policy.get.mtd.
func (org *Organization) WorkflowGetDelegation(role string) (*WorkflowSharedRecord[WorkflowDelegation], error) {
	return workflowExactRead(org, WorkflowDelegationHive, role, decodeWorkflowDelegation, func(d WorkflowDelegation) error {
		return ValidateWorkflowDelegation(org.GetOID(), d)
	})
}

// WorkflowPutDelegation creates (etag "") or updates (at etag) a
// workflow_delegation record named after its role, checked locally first.
// usrMtd nil keeps the stored metadata (a new record is enabled). Changing
// Identity, Actions or Workflows revokes delegated authority already handed
// out. Requires workflow_policy.set, workflow_policy.set.mtd and
// workflow_policy.get, plus read access to Identity (secret.get) when it is
// set, also to re-enable the record.
func (org *Organization) WorkflowPutDelegation(role string, d WorkflowDelegation, etag string, usrMtd *UsrMtd) error {
	if err := ValidateWorkflowDelegation(org.GetOID(), d); err != nil {
		return workflowRequestError("%v", err)
	}
	return workflowSharedPut(org, WorkflowDelegationHive, role, d, etag, usrMtd)
}

// WorkflowOrgFleetFromGroup takes a snapshot of an Organization Group's
// organizations as a fleet for the controller controllerOID: each OID once,
// sorted, the controller left out (excludedController reports whether it was
// a member). The fleet is a copy: later changes to the group never change
// it, and being in the group grants nothing. Store it with
// WorkflowPutOrgFleet. An OID that is not canonical is an error, never
// dropped.
func WorkflowOrgFleetFromGroup(info *GroupInfo, controllerOID string) (fleet WorkflowOrgFleet, excludedController bool, err error) {
	if info == nil {
		return WorkflowOrgFleet{}, false, workflowRequestError("the group is required")
	}
	seen := map[string]bool{}
	for i, o := range info.Orgs {
		if !ValidWorkflowOID(o.OrgID) {
			return WorkflowOrgFleet{}, false, workflowRequestError("the group's organization %d does not have a canonical organization id", i)
		}
		if o.OrgID == controllerOID {
			excludedController = true
			continue
		}
		if !seen[o.OrgID] {
			seen[o.OrgID] = true
			fleet.OIDs = append(fleet.OIDs, o.OrgID)
		}
	}
	sort.Strings(fleet.OIDs)
	if err := ValidateWorkflowOrgFleet(controllerOID, fleet); err != nil {
		return WorkflowOrgFleet{}, excludedController, workflowRequestError("%v", err)
	}
	return fleet, excludedController, nil
}

// WithWorkflowOrgSync returns a copy of opts that also syncs, each
// independently, workflow_fleet records (fleets) and workflow_delegation
// records (delegations). Fetching either needs workflow_policy.get and
// workflow_policy.get.mtd; pushing needs workflow_policy.set and
// workflow_policy.set.mtd, plus secret.get on a delegation's identity. As
// with WithWorkflowSync, neither joins KnownHives or SyncAll(): a "sync
// everything" run never reads them. A push applies fleets before the
// policies that use them, and delegations after their identity secrets.
func WithWorkflowOrgSync(opts SyncOptions, fleets, delegations bool) SyncOptions {
	hives := make(map[string]bool, len(opts.SyncHives)+2)
	for k, v := range opts.SyncHives {
		hives[k] = v
	}
	if fleets {
		hives[WorkflowFleetHive] = true
	}
	if delegations {
		hives[WorkflowDelegationHive] = true
	}
	opts.SyncHives = hives
	return opts
}

// checkWorkflowOrgSyncConfig checks the fleet and delegation hives of a sync
// configuration for the organization oid ("" when unknown: the checks that
// need it are skipped), and the fleets policies name.
func checkWorkflowOrgSyncConfig(oid string, conf OrgConfig, add func(path, code, msg string)) {
	decodeData := func(path string, d Dict) ([]byte, bool) {
		raw, err := workflowDataJSON(d)
		if err != nil {
			add(path+".data", "record_invalid", "the record "+err.Error())
			return nil, false
		}
		return raw, true
	}
	fleets := map[string]bool{}
	for name, rec := range conf.Hives[WorkflowFleetHive] {
		path := "hives." + WorkflowFleetHive + "." + name
		if !ValidWorkflowName(name) {
			add(path, "invalid_name", "the record name must match "+workflowNameRe.String())
		}
		raw, ok := decodeData(path, rec.Data)
		if !ok {
			continue
		}
		f, err := decodeWorkflowOrgFleet(raw)
		if err != nil {
			add(path+".data", "record_invalid", "the record "+err.Error())
			continue
		}
		if err := ValidateWorkflowOrgFleet(oid, f); err != nil {
			add(path+".data", "fleet_invalid", err.Error())
			continue
		}
		fleets[name] = true
	}
	for name, rec := range conf.Hives[WorkflowDelegationHive] {
		path := "hives." + WorkflowDelegationHive + "." + name
		if !ValidWorkflowName(name) {
			add(path, "invalid_name", "the record name must be a role slug matching "+workflowNameRe.String())
		}
		raw, ok := decodeData(path, rec.Data)
		if !ok {
			continue
		}
		d, err := decodeWorkflowDelegation(raw)
		if err != nil {
			add(path+".data", "record_invalid", "the record "+err.Error())
			continue
		}
		if err := ValidateWorkflowDelegation(oid, d); err != nil {
			add(path+".data", "delegation_invalid", err.Error())
		}
	}
	_, haveFleets := conf.Hives[WorkflowFleetHive]
	for name, rec := range conf.Hives[WorkflowPolicyHive] {
		path := "hives." + WorkflowPolicyHive + "." + name
		for slug := range workflowFleetsFromData(rec.Data["fleets"]) {
			if haveFleets && !fleets[slug] {
				add(path+".data.fleets."+slug, "fleet_not_in_config", "the configuration has no valid workflow_fleet record of that name")
			}
		}
	}
}

// workflowFleetsFromData reads a stored policy's fleets, skipping entries of
// the wrong shape.
func workflowFleetsFromData(v interface{}) map[string][]string {
	var out map[string][]string
	add := func(k string, roles interface{}) {
		if out == nil {
			out = map[string][]string{}
		}
		out[k] = workflowStrings(roles)
	}
	switch m := v.(type) {
	case map[string]interface{}:
		for k, roles := range m {
			add(k, roles)
		}
	case Dict:
		for k, roles := range m {
			add(k, roles)
		}
	case map[string][]string:
		for k, roles := range m {
			add(k, roles)
		}
	}
	return out
}
