package limacharlie

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/stretchr/testify/require"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	orgA      = "a1111111-1111-4111-8111-11111111111a"
	orgB      = "b2222222-2222-4222-8222-22222222222b"
	orgC      = "c3333333-3333-4333-8333-33333333333c"
	targetKey = "hive://secret/customer-key"
	childSHA  = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func workflowOrganizationIssueCodes(issues []WorkflowIssue) []string {
	codes := make([]string, 0, len(issues))
	for _, issue := range issues {
		codes = append(codes, issue.Code)
	}
	return codes
}

func TestWorkflowOrganizationRetiredPolicyCanBePaused(t *testing.T) {
	ms, org, _ := simplePlanFixture(t, directStep())
	store := ms.HiveStore[WorkflowPolicyHive+"/"+testOID]
	record := store["hunt"]
	record.Data["fleets"] = Dict{"customers": []string{"reader"}}
	record.Data["future_option"] = Dict{"preserve": true}
	store["hunt"] = record
	rec, err := org.WorkflowGetPolicy("hunt")
	require.NoError(t, err)
	rec.Policy.Paused = true
	require.NoError(t, org.WorkflowPutPolicy("hunt", rec.Policy, rec.ETag, &rec.UsrMtd))
	saved := ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["hunt"]
	require.Equal(t, true, saved.Data["paused"])
	require.NotContains(t, saved.Data, "fleets")
	require.Equal(t, map[string]any{"preserve": true}, saved.Data["future_option"])
}

func TestWorkflowOrganizationSyncChecks(t *testing.T) {
	for name, want := range map[string]string{
		"retired hive": "retired_hive", "retired policy": "retired_field",
		"controller": "controller_target", "missing key": "key_not_granted",
		"nested duplicate": "source_invalid", "top duplicate": "source_invalid",
	} {
		t.Run(name, func(t *testing.T) {
			source := targetSource(directStep())
			if name == "controller" {
				source = strings.Replace(source, orgA, testOID, 1)
			}
			if name == "nested duplicate" {
				source = strings.Replace(source, `"oid":`, `"oid":"`+orgB+`","oid":`, 1)
			}
			if name == "top duplicate" {
				source = strings.Replace(source, `"schema":1`, `"schema":1,"schema":1`, 1)
			}
			policy := Dict{"sha256": WorkflowSourceSHA256([]byte(source)), "organization_keys": []string{targetKey}}
			conf := OrgConfig{Hives: orgSyncHives{
				WorkflowHive:       {"hunt": {Data: Dict{"source": source}}},
				WorkflowPolicyHive: {"hunt": {Data: policy}},
			}}
			switch name {
			case "retired hive":
				conf.Hives["workflow_fleet"] = map[HiveKey]SyncHiveData{}
			case "retired policy":
				policy["fleets"] = Dict{"old": []string{"reader"}}
			case "missing key":
				delete(policy, "organization_keys")
			}
			issues := CheckWorkflowSyncConfigFor(testOID, conf)
			codes := workflowOrganizationIssueCodes(issues)
			require.Contains(t, codes, want, "%+v", issues)
			count := 0
			for _, issue := range issues {
				if issue.Code == want {
					count++
					if want != "retired_hive" {
						require.Contains(t, issue.Path, ".data.")
					}
				}
			}
			require.Equal(t, 1, count, "%+v", issues)
			withoutController := workflowOrganizationIssueCodes(CheckWorkflowSyncConfig(conf))
			if name == "controller" {
				require.NotContains(t, withoutController, want)
			} else {
				require.Contains(t, withoutController, want)
			}
		})
	}
}

func targetSource(step string) string {
	return `{"schema":1,"inputs":{"customer":"string","targets":"array"},"steps":[{"id":"gate","use":"approval"},` + step + `]}`
}
func directStep() string {
	return `{"id":"read","use":"lc","action":"lookup.get","organization":{"oid":"` + orgA + `","api_key":"` + targetKey + `"},"with":{"name":"assets"}}`
}
func bulkStep() string {
	return `{"id":"scan","use":"for_each_org","workflow":"child","sha256":"` + childSHA + `","targets":[{"oid":"` + orgA + `","api_key":"` + targetKey + `"},{"oid":"` + orgB + `","api_key":"hive://secret/other"}],"max_organizations":2,"with":{}}`
}

func TestWorkflowSimpleTargets(t *testing.T) {
	for name, step := range map[string]string{"direct": directStep(), "input": strings.Replace(directStep(), orgA, "$input.customer", 1), "bulk": bulkStep()} {
		t.Run(name, func(t *testing.T) {
			steps, issues := WorkflowTargetedSteps(targetSource(step))
			require.Empty(t, issues)
			require.Len(t, steps, 1)
		})
	}
	for name, source := range map[string]string{
		"legacy":            targetSource(strings.Replace(directStep(), `"api_key":"`+targetKey+`"`, `"fleet":"customers","role":"reader"`, 1)),
		"raw key":           targetSource(strings.Replace(directStep(), targetKey, "raw-credential", 1)),
		"dynamic key":       targetSource(strings.Replace(directStep(), targetKey, "$input.key", 1)),
		"null key":          targetSource(strings.Replace(directStep(), `"`+targetKey+`"`, `null`, 1)),
		"missing action":    targetSource(strings.Replace(directStep(), `"action":"lookup.get",`, "", 1)),
		"nonstring action":  targetSource(strings.Replace(directStep(), `"action":"lookup.get"`, `"action":4`, 1)),
		"repeated field":    targetSource(strings.Replace(directStep(), `"oid":`, `"oid":"`+orgB+`","oid":`, 1)),
		"nested":            targetSource(`{"id":"loop","use":"foreach","items":"$input.targets","do":` + directStep() + `}`),
		"remote workflow":   targetSource(`{"id":"remote","use":"remote_workflow"}`),
		"bulk mode":         targetSource(strings.Replace(bulkStep(), `"with":{}`, `"mode":"remote","with":{}`, 1)),
		"bulk wrapper":      targetSource(strings.Replace(bulkStep(), `"with":{}`, `"organization":{"oid":"`+orgA+`","api_key":"`+targetKey+`"},"with":{}`, 1)),
		"duplicate target":  targetSource(strings.Replace(bulkStep(), orgB, orgA, 1)),
		"nonliteral target": targetSource(strings.Replace(bulkStep(), orgA, "$input.customer", 1)),
		"too many":          targetSource(strings.Replace(bulkStep(), `"max_organizations":2`, `"max_organizations":1,"oids":["`+orgA+`","`+orgB+`"]`, 1)),
		"no approval":       strings.Replace(targetSource(bulkStep()), `{"id":"gate","use":"approval"},`, "", 1),
		"policy in source":  strings.Replace(targetSource(directStep()), `"schema":1`, `"schema":1,"organization_keys":[]`, 1),
	} {
		t.Run(name, func(t *testing.T) { require.NotEmpty(t, CheckWorkflowMultiOrgSource(source)) })
	}
}

func TestWorkflowOrganizationKeyPolicy(t *testing.T) {
	ms, org := setupMock(t)
	p := WorkflowPolicy{SHA256: childSHA, OrganizationKeys: []string{targetKey, "hive://secret/other"}}
	require.NoError(t, org.WorkflowPutPolicy("hunt", p, "", nil))
	got, err := org.WorkflowGetPolicy("hunt")
	require.NoError(t, err)
	require.Equal(t, p.OrganizationKeys, got.Policy.OrganizationKeys)
	for _, keys := range [][]string{{targetKey, targetKey}, {"raw-key"}, {"$input.key"}} {
		p.OrganizationKeys = keys
		ms.ResetCalls()
		require.Error(t, org.WorkflowPutPolicy("hunt", p, "", nil))
		require.Empty(t, ms.Calls())
	}
	p.OrganizationKeys = nil
	p.extra = map[string]json.RawMessage{"fleets": json.RawMessage(`{"old":["reader"]}`)}
	require.ErrorContains(t, p.validate(), "no longer supported")
	for _, hive := range []string{"workflow_fleet", "workflow_delegation"} {
		require.NotContains(t, OptInSyncHives, hive)
		require.NotContains(t, KnownHives, hive)
	}
}

func simplePlanFixture(t *testing.T, step string) (*MockServer, *Organization, string) {
	t.Helper()
	ms, org := setupMock(t)
	child := `{"schema":1,"inputs":{},"steps":[{"id":"read","use":"lc","action":"lookup.get","with":{"name":"assets"}}]}`
	sha := WorkflowSourceSHA256([]byte(child))
	source := targetSource(strings.ReplaceAll(step, childSHA, sha))
	require.NoError(t, org.WorkflowPutSource("hunt", []byte(source), "", nil))
	require.NoError(t, org.WorkflowPutPolicy("hunt", WorkflowPolicy{SHA256: WorkflowSourceSHA256([]byte(source)), AllowManual: true, OrganizationKeys: []string{targetKey, "hive://secret/other"}}, "", nil))
	require.NoError(t, org.WorkflowPutSource("child", []byte(child), "", nil))
	require.NoError(t, org.WorkflowPutPolicy("child", WorkflowPolicy{SHA256: sha, AllowSubflow: true}, "", nil))
	ms.CustomHandlers["/v1/workflows/"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, simpleUsage(-1, 0))
	}
	ms.ResetCalls()
	return ms, org, source
}
func simpleUsage(limit, units int64) string {
	now := time.Now().UTC()
	row := func(name string) string {
		return fmt.Sprintf(`{"workflow":%q,"started":%d,"credited":0,"units":%d,"manual":%d,"dr":0,"schedule":0,"webhook":0,"limit":%d,"version":"0"}`, name, units, units, units, limit)
	}
	reset := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	return `{"month":"` + now.Format("2006-01") + `","resets_at":"` + reset.Format(time.RFC3339) + `","organization":` + row("") + `,"workflows":[` + row("hunt") + `]}`
}
func TestWorkflowOrganizationPlanNeverReadsKeysOrTargets(t *testing.T) {
	ms, org, _ := simplePlanFixture(t, bulkStep())
	p, err := org.WorkflowPlanOrgDispatch(context.Background(), WorkflowOrgDispatchRequest{Workflow: "hunt", Step: "scan"})
	require.NoError(t, err)
	require.False(t, p.Blocked())
	require.True(t, p.TargetsResolved)
	require.Equal(t, []string{orgA, orgB}, p.OIDs)
	require.EqualValues(t, 2, p.MaxUnits)
	require.Len(t, p.Targets, 2)
	for _, target := range p.Targets {
		require.Equal(t, WorkflowOrgUnknown, target.Eligibility)
		require.NotEmpty(t, target.APIKey)
	}
	require.Contains(t, p.Unknowns, WorkflowIssue{Path: "targets", Code: "key_access_unverified", Message: "API-key validity, target permissions and product availability are checked only during execution; this plan reads no Secret values or target APIs"})
	for _, c := range ms.Calls() {
		require.NotContains(t, c.Path, orgA)
		require.NotContains(t, c.Path, orgB)
		require.NotContains(t, c.Path, "/secret/")
		require.True(t, strings.Contains(c.Path, "/hive/workflow/") || strings.Contains(c.Path, "/hive/workflow_policy/") || strings.HasSuffix(c.Path, "/usage"), c.Path)
	}
}
func TestWorkflowOrganizationPlanRefusals(t *testing.T) {
	for condition, code := range map[string]string{"paused": "policy_disabled", "disabled": "policy_disabled", "expired": "policy_disabled", "grant": "key_not_granted", "budget": "", "draft": "draft", "controller": "controller_target", "outsider": "target_not_declared", "excess": "max_organizations_exceeded", "malformed": "input_invalid"} {
		t.Run(condition, func(t *testing.T) {
			step := strings.Replace(bulkStep(), `"with":{}`, `"oids":"$input.targets","with":{}`, 1)
			ms, org, source := simplePlanFixture(t, step)
			req := WorkflowOrgDispatchRequest{Workflow: "hunt", Step: "scan", Inputs: map[string]any{"targets": []string{orgA}}}
			baseline, err := org.WorkflowPlanOrgDispatch(context.Background(), req)
			require.NoError(t, err)
			require.False(t, baseline.Blocked(), "%+v", baseline)
			rec, err := org.WorkflowGetPolicy("hunt")
			require.NoError(t, err)
			switch condition {
			case "paused":
				rec.Policy.Paused = true
			case "disabled":
				rec.UsrMtd.Enabled = false
			case "expired":
				rec.UsrMtd.Expiry = time.Now().Add(-time.Hour).UnixMilli()
			case "grant":
				rec.Policy.OrganizationKeys = nil
			case "budget":
				ms.CustomHandlers["/v1/workflows/"] = func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, simpleUsage(0, 0))
				}
			case "draft":
				req.Source = source + " "
			case "controller":
				source = strings.Replace(source, orgA, testOID, 1)
				req.Inputs["targets"] = []string{testOID}
			case "outsider":
				req.Inputs["targets"] = []string{orgC}
			case "excess":
				source = strings.Replace(source, `"max_organizations":2`, `"max_organizations":1`, 1)
				req.Inputs["targets"] = []string{orgA, orgB}
			case "malformed":
				req.Inputs["targets"] = []any{[]string{orgA}}
			}
			if condition == "controller" || condition == "excess" {
				stored, err := org.WorkflowGetSource("hunt")
				require.NoError(t, err)
				require.NoError(t, org.WorkflowPutSource("hunt", []byte(source), stored.ETag, nil))
				rec.Policy.SHA256 = WorkflowSourceSHA256([]byte(source))
			}
			require.NoError(t, org.WorkflowPutPolicy("hunt", rec.Policy, rec.ETag, &rec.UsrMtd))
			p, err := org.WorkflowPlanOrgDispatch(context.Background(), req)
			require.NoError(t, err)
			require.True(t, p.Blocked(), "%+v", p)
			if condition == "budget" {
				require.NotNil(t, p.Budget)
				require.False(t, p.Budget.Fits)
			} else {
				require.Contains(t, workflowOrganizationIssueCodes(p.Issues), code)
			}
			if condition != "draft" {
				require.NotContains(t, workflowOrganizationIssueCodes(p.Issues), "draft")
			}
		})
	}
}
func TestWorkflowSimpleScopeAndParent(t *testing.T) {
	raw := `{"organization_scope":{"step":"read","targets":[{"oid":"` + orgA + `","api_key":"` + targetKey + `"}]},"organization_runs":[{"step":"read","oid":"` + orgA + `","run_id":"child","state":"completed"}],"organization_parent":{"oid":"` + orgA + `","run_id":"parent","workflow":"hunt","step":"read"}}`
	var run WorkflowRun
	require.NoError(t, json.Unmarshal([]byte(raw), &run))
	require.Equal(t, targetKey, run.OrganizationScope.Targets[0].APIKey)
	require.Equal(t, "parent", run.OrganizationParent.RunID)
	require.Equal(t, "child", run.OrganizationRuns[0].RunID)
}
func TestParseWorkflowForEachOrgOutput(t *testing.T) {
	out, err := ParseWorkflowForEachOrgOutput(json.RawMessage(`{"count":3,"completed":1,"failed":1,"skipped":1,"items":[{"oid":"` + orgA + `","state":"completed"},{"oid":"` + orgB + `","state":"unknown"},{"oid":"` + orgC + `","state":"skipped"}]}`))
	require.NoError(t, err)
	require.Equal(t, 3, out.Count)
	for name, raw := range map[string]string{
		"overflow":      `{"count":0,"completed":9223372036854775807,"failed":9223372036854775807,"skipped":2,"items":[]}`,
		"wrong buckets": `{"count":1,"completed":1,"failed":0,"skipped":0,"items":[{"oid":"` + orgA + `","state":"unknown"}]}`,
		"pending":       `{"count":1,"failed":1,"items":[{"oid":"` + orgA + `","state":"pending"}]}`,
		"counts":        `{"count":2,"completed":1,"failed":0,"skipped":0,"items":[{"oid":"` + orgA + `","state":"completed"}]}`,
		"items":         `{"count":1,"completed":1,"failed":0,"skipped":0,"items":[]}`,
		"repeated":      `{"count":2,"completed":2,"failed":0,"skipped":0,"items":[{"oid":"` + orgA + `","state":"completed"},{"oid":"` + orgA + `","state":"completed"}]}`,
		"bad oid":       `{"count":1,"completed":1,"failed":0,"skipped":0,"items":[{"oid":"x","state":"completed"}]}`,
		"no state":      `{"count":1,"completed":1,"failed":0,"skipped":0,"items":[{"oid":"` + orgA + `"}]}`,
		"negative":      `{"count":0,"completed":1,"failed":-1,"skipped":0,"items":[]}`,
		"not json":      `[`,
		"not shape":     `{"count":"1"}`,
	} {
		_, err := ParseWorkflowForEachOrgOutput(json.RawMessage(raw))
		require.Error(t, err, name)
	}
}

func TestWorkflowOrgPlanTypedInputs(t *testing.T) {
	type oid string
	type customer struct {
		ID oid `json:"id"`
	}
	obj := &customer{ID: oid(orgA)}
	inputs := map[string]any{"customer": obj, "id": oid(orgA), "ids": []oid{oid(orgA)}}
	for _, target := range []string{"$input.customer.id", "$input.id", "$input.ids.0", "$input.ids"} {
		step := WorkflowTargetedStep{Use: "lc"}
		if target == "$input.ids" {
			step.Use = WorkflowUseForEachOrg
			step.OIDsRef = target
		} else {
			step.Organization.OID = target
		}
		p := new(WorkflowOrgDispatchPlan)
		p.resolveTargets(&step, inputs, nil)
		require.Empty(t, p.Issues, target)
		require.Equal(t, []string{orgA}, p.OIDs, target)
	}
	require.Equal(t, oid(orgA), obj.ID)
}

// A user type can run arbitrary code while decoding. Resolving inputs must decode
// into a fresh wire value rather than invoking that type's UnmarshalJSON method.
type organizationInputProbe struct {
	ID      string `json:"id"`
	Decoded bool   `json:"-"`
}

func (p *organizationInputProbe) UnmarshalJSON(raw []byte) error {
	p.Decoded = true
	return fmt.Errorf("caller object must not be decoded")
}
func TestWorkflowOrganizationPlanDoesNotMutateInput(t *testing.T) {
	input := &organizationInputProbe{ID: orgA}
	p := new(WorkflowOrgDispatchPlan)
	p.resolveTargets(&WorkflowTargetedStep{Use: "lc", Organization: WorkflowOrganizationTarget{OID: "$input.customer.id"}}, map[string]any{"customer": input}, nil)
	require.Equal(t, []string{orgA}, p.OIDs)
	require.False(t, input.Decoded)
	require.Equal(t, orgA, input.ID)
}

func TestWorkflowOrganizationApprovedRevisionGrants(t *testing.T) {
	source := targetSource(directStep())
	issues := workflowOrganizationIssues(testOID, source, WorkflowPolicy{})
	require.NotEmpty(t, issues)
	require.Empty(t, workflowOrganizationIssues(testOID, source, WorkflowPolicy{OrganizationKeys: []string{targetKey}}))
	require.NotEmpty(t, workflowOrganizationIssues(orgA, source, WorkflowPolicy{OrganizationKeys: []string{targetKey}}))
}

func TestWorkflowOrganizationRetryNeverRepeatsUnknownWrites(t *testing.T) {
	run := WorkflowRun{OrganizationRuns: []WorkflowOrganizationRun{
		{Step: "scan", OID: orgA, State: "failed", Reason: "outcome_unknown"},
		{Step: "scan", OID: orgB, State: "skipped"},
		{Step: "scan", OID: orgC, State: "denied"},
	}}
	plan := WorkflowPlanOrganizationRetry(run, "scan")
	require.Equal(t, []string{orgB}, plan.OIDs)
	require.Equal(t, []string{orgA}, plan.Reconcile)
	require.Equal(t, []string{orgC}, plan.Denied)
	run.OrganizationRuns = append(run.OrganizationRuns, WorkflowOrganizationRun{Step: "scan", OID: orgB, State: "completed"})
	plan = WorkflowPlanOrganizationRetry(run, "scan")
	require.Empty(t, plan.OIDs)
	require.Contains(t, plan.Reconcile, orgB)
	require.Empty(t, WorkflowPlanOrganizationRetry(run, "other").OIDs)
}

func TestWorkflowOrganizationPreflightRejectsMissingGrant(t *testing.T) {
	_, org, source := simplePlanFixture(t, directStep())
	rec, err := org.WorkflowGetPolicy("hunt")
	require.NoError(t, err)
	rec.Policy.OrganizationKeys = nil
	require.NoError(t, org.WorkflowPutPolicy("hunt", rec.Policy, rec.ETag, &rec.UsrMtd))
	p, err := org.WorkflowPreflight("hunt", WorkflowSourceSHA256([]byte(source)))
	require.NoError(t, err)
	require.False(t, p.RecordsReady)
	found := false
	for _, issue := range p.Issues {
		if issue.Code == "key_not_granted" {
			found = true
		}
	}
	require.True(t, found)
}

func TestWorkflowOrganizationSyncChecksApprovedRevision(t *testing.T) {
	for name, want := range map[string]string{"controller": "controller_target", "duplicate": "source_invalid", "grant": "key_not_granted"} {
		t.Run(name, func(t *testing.T) {
			current := `{"schema":1,"inputs":{},"steps":[{"id":"prepare","use":"transform","with":{}}]}`
			approved := targetSource(directStep())
			if name == "controller" {
				approved = strings.Replace(approved, orgA, testOID, 1)
			}
			if name == "duplicate" {
				approved = strings.Replace(approved, `"oid":`, `"oid":"`+orgB+`","oid":`, 1)
			}
			policy := Dict{"sha256": WorkflowSourceSHA256([]byte(approved)), "organization_keys": []string{targetKey}}
			if name == "grant" {
				delete(policy, "organization_keys")
			}
			conf := OrgConfig{Hives: orgSyncHives{
				WorkflowHive:       {"hunt": {Data: Dict{"source": current, "revisions": []string{approved}}}},
				WorkflowPolicyHive: {"hunt": {Data: policy}},
			}}
			issues := CheckWorkflowSyncConfigFor(testOID, conf)
			count := 0
			for _, issue := range issues {
				if issue.Code == want {
					count++
					if name != "grant" {
						require.Contains(t, issue.Path, ".data.revisions.")
					}
				}
			}
			require.Equal(t, 1, count, "%+v", issues)
		})
	}
}
