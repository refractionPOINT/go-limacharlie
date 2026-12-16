package limacharlie

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	orgA = "a1111111-1111-4111-8111-11111111111a"
	orgB = "b2222222-2222-4222-8222-22222222222b"
	orgC = "c3333333-3333-4333-8333-33333333333c"
)

// mockOrgFor is an Organization for another OID served by the same mock.
func mockOrgFor(t *testing.T, ms *MockServer, oid string) *Organization {
	t.Helper()
	c, err := ms.NewClient()
	require.NoError(t, err)
	c.options.OID = oid
	return &Organization{client: c, logger: c.logger}
}

func validDelegation() WorkflowDelegation {
	return WorkflowDelegation{
		SourceOID: testOID, Workflows: []string{"hunt"}, Identity: "hive://secret/target-key",
		Actions:         []string{"lc.entity.search", "sensor.get", "extension:ext-cases/create_case"},
		RemoteWorkflows: map[string]string{"investigate": strings.Repeat("c", 64)},
	}
}

func TestValidWorkflowOIDAndActions(t *testing.T) {
	require.True(t, ValidWorkflowOID(orgA))
	for _, bad := range []string{"", "00000000-0000-0000-0000-000000000000", strings.ToUpper(orgA), "11111111111141118111111111111111", "{" + orgA + "}", orgA + " ", "*"} {
		require.False(t, ValidWorkflowOID(bad), bad)
	}
	for _, ok := range []string{"lc.entity.search", "lc.sensor.release", "lc.a", "lc." + strings.Repeat("a", 96), "sensor.get", "sensor.verify", "sensor.isolate", "extension:ext-cases/create_case"} {
		require.True(t, ValidWorkflowDelegatedAction(ok), ok)
	}
	for _, bad := range []string{"", "lc.", "lc.*", "lc.Entity", "lc.1x", "lc." + strings.Repeat("a", 97), "sensor.task", "sensor.*", "extension:ext-cases", "extension:ext-cases/*", "extension:Ext/x", "extension:a/b/c", "http.get", "entity.search"} {
		require.False(t, ValidWorkflowDelegatedAction(bad), bad)
	}
	require.Equal(t, "lc.entity.search", WorkflowStepGrant("lc", "entity.search"))
	require.Equal(t, "extension:ext-cases/create_case", WorkflowStepGrant("extension", "ext-cases/create_case"))
	require.Equal(t, "sensor.isolate", WorkflowStepGrant("sensor.isolate", ""))
	require.Equal(t, "", WorkflowStepGrant("http.get", ""))
	require.Equal(t, "", WorkflowStepGrant("lc", ""))
}

func TestValidateWorkflowOrgFleet(t *testing.T) {
	require.NoError(t, ValidateWorkflowOrgFleet(testOID, WorkflowOrgFleet{OIDs: []string{orgA, orgB}}))
	many := make([]string, WorkflowMaxFleetOrgs+1)
	for i := range many {
		many[i] = fmt.Sprintf("%08x-0000-4000-8000-000000000000", i+1)
	}
	require.NoError(t, ValidateWorkflowOrgFleet(testOID, WorkflowOrgFleet{OIDs: many[:WorkflowMaxFleetOrgs]}))
	for name, f := range map[string]WorkflowOrgFleet{
		"empty":      {},
		"too many":   {OIDs: many},
		"controller": {OIDs: []string{orgA, testOID}},
		"repeated":   {OIDs: []string{orgA, orgA}},
		"uppercase":  {OIDs: []string{strings.ToUpper(orgA)}},
		"wildcard":   {OIDs: []string{"*"}},
	} {
		err := ValidateWorkflowOrgFleet(testOID, f)
		require.Error(t, err, name)
		require.NotContains(t, err.Error(), orgA, "errors never quote an OID")
	}
}

func TestValidateWorkflowDelegation(t *testing.T) {
	require.NoError(t, ValidateWorkflowDelegation(orgA, validDelegation()))
	onlyRemote := validDelegation()
	onlyRemote.Actions, onlyRemote.Identity = nil, ""
	require.NoError(t, ValidateWorkflowDelegation(orgA, onlyRemote))
	onlyActions := validDelegation()
	onlyActions.RemoteWorkflows = nil
	require.NoError(t, ValidateWorkflowDelegation(orgA, onlyActions))

	many := func(n int, f func(i int) string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = f(i)
		}
		return out
	}
	for name, mutate := range map[string]func(d *WorkflowDelegation){
		"no source":         func(d *WorkflowDelegation) { d.SourceOID = "" },
		"source is self":    func(d *WorkflowDelegation) { d.SourceOID = orgA },
		"source uppercase":  func(d *WorkflowDelegation) { d.SourceOID = strings.ToUpper(orgB) },
		"no workflows":      func(d *WorkflowDelegation) { d.Workflows = nil },
		"empty workflows":   func(d *WorkflowDelegation) { d.Workflows = []string{} },
		"repeated workflow": func(d *WorkflowDelegation) { d.Workflows = []string{"hunt", "hunt"} },
		"too many workflows": func(d *WorkflowDelegation) {
			d.Workflows = many(65, func(i int) string { return fmt.Sprintf("w%d", i) })
		},
		"neither grant": func(d *WorkflowDelegation) { d.Actions, d.Identity, d.RemoteWorkflows = nil, "", nil },
		"empty actions": func(d *WorkflowDelegation) { d.Actions = []string{} },
		"too many actions": func(d *WorkflowDelegation) {
			d.Actions = many(129, func(i int) string { return fmt.Sprintf("lc.a%d", i) })
		},
		"repeated action":     func(d *WorkflowDelegation) { d.Actions = []string{"sensor.get", "sensor.get"} },
		"wildcard action":     func(d *WorkflowDelegation) { d.Actions = []string{"lc.*"} },
		"actions no identity": func(d *WorkflowDelegation) { d.Identity = "" },
		"identity no actions": func(d *WorkflowDelegation) { d.Actions = nil },
		"identity not secret": func(d *WorkflowDelegation) { d.Identity = "plain-key-value" },
		"empty remote":        func(d *WorkflowDelegation) { d.RemoteWorkflows = map[string]string{} },
		"remote bad digest":   func(d *WorkflowDelegation) { d.RemoteWorkflows = map[string]string{"x": "ABC"} },
		"remote bad name":     func(d *WorkflowDelegation) { d.RemoteWorkflows = map[string]string{"X": strings.Repeat("c", 64)} },
	} {
		d := validDelegation()
		mutate(&d)
		err := ValidateWorkflowDelegation(orgA, d)
		require.Error(t, err, name)
		require.NotContains(t, err.Error(), "plain-key-value", name)
	}
}

func TestWorkflowOrgRecordsCRUD(t *testing.T) {
	ms, ctl := setupMock(t)
	require.NoError(t, ctl.WorkflowPutOrgFleet("customers", WorkflowOrgFleet{OIDs: []string{orgA, orgB}}, "", nil))
	got, err := ctl.WorkflowGetOrgFleet("customers")
	require.NoError(t, err)
	require.Equal(t, []string{orgA, orgB}, got.Data.OIDs)
	require.True(t, got.UsrMtd.Enabled)
	require.ErrorIs(t, ctl.WorkflowPutOrgFleet("customers", WorkflowOrgFleet{OIDs: []string{orgA}}, "", nil), ErrWorkflowRecordExists)
	require.ErrorIs(t, ctl.WorkflowPutOrgFleet("customers", WorkflowOrgFleet{OIDs: []string{orgA}}, "stale", nil), ErrWorkflowRecordChanged)
	require.NoError(t, ctl.WorkflowPutOrgFleet("customers", WorkflowOrgFleet{OIDs: []string{orgA}}, got.ETag, nil))
	err = ctl.WorkflowPutOrgFleet("self", WorkflowOrgFleet{OIDs: []string{testOID}}, "", nil)
	require.ErrorIs(t, err, ErrWorkflowRequest, "the controller is never its own fleet member")

	target := mockOrgFor(t, ms, orgA)
	require.NoError(t, target.WorkflowPutDelegation("investigate", validDelegation(), "", nil))
	d, err := target.WorkflowGetDelegation("investigate")
	require.NoError(t, err)
	require.Equal(t, validDelegation(), d.Data)
	stored := ms.HiveStore[WorkflowDelegationHive+"/"+orgA]["investigate"].Data
	require.NotContains(t, stored, "Identity")
	self := validDelegation()
	self.SourceOID = orgA
	require.ErrorIs(t, target.WorkflowPutDelegation("self", self, "", nil), ErrWorkflowRequest)

	// Stored records that are not exactly the contract are refused, not
	// trimmed or reinterpreted.
	fkey := WorkflowFleetHive + "/" + testOID
	for name, data := range map[string]Dict{
		"null":          {"oids": nil},
		"null member":   {"oids": []interface{}{orgA, nil}},
		"case alias":    {"OIDS": []interface{}{orgA}},
		"unknown field": {"oids": []interface{}{orgA}, "group": "g1"},
		"wrong type":    {"oids": orgA},
	} {
		ms.HiveStore[fkey]["bad"] = HiveData{Data: data, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e"}}
		_, err := ctl.WorkflowGetOrgFleet("bad")
		require.ErrorIs(t, err, errWorkflowStoredInvalid, name)
	}
	dkey := WorkflowDelegationHive + "/" + orgA
	rec := ms.HiveStore[dkey]["investigate"]
	rec.Data = Dict{"Source_OID": testOID, "workflows": []interface{}{"hunt"}, "remote_workflows": map[string]interface{}{"x": strings.Repeat("c", 64)}}
	ms.HiveStore[dkey]["investigate"] = rec
	_, err = target.WorkflowGetDelegation("investigate")
	require.ErrorIs(t, err, errWorkflowStoredInvalid)

	// A duplicate key in raw JSON is refused too.
	var f WorkflowOrgFleet
	require.Error(t, workflowExactDecode([]byte(`{"oids":["`+orgA+`"],"oids":["`+orgB+`"]}`), &f, "oids"))
}

func TestWorkflowOrgFleetFromGroup(t *testing.T) {
	info := &GroupInfo{Orgs: []GroupOrg{{OrgID: orgB}, {OrgID: testOID}, {OrgID: orgA}, {OrgID: orgB}}}
	f, excluded, err := WorkflowOrgFleetFromGroup(info, testOID)
	require.NoError(t, err)
	require.True(t, excluded)
	require.Equal(t, []string{orgA, orgB}, f.OIDs)
	_, _, err = WorkflowOrgFleetFromGroup(&GroupInfo{Orgs: []GroupOrg{{OrgID: "not-an-oid"}}}, testOID)
	require.Error(t, err)
	_, _, err = WorkflowOrgFleetFromGroup(&GroupInfo{Orgs: []GroupOrg{{OrgID: testOID}}}, testOID)
	require.Error(t, err, "a group holding only the controller makes no fleet")
}

func TestWorkflowPolicyFleets(t *testing.T) {
	p := WorkflowPolicy{SHA256: strings.Repeat("a", 64), AllowManual: true, Fleets: map[string][]string{"customers": {"investigate", "respond"}}}
	require.NoError(t, p.validate())
	for name, fleets := range map[string]map[string][]string{
		"empty":         {},
		"no roles":      {"customers": {}},
		"repeated role": {"customers": {"a", "a"}},
		"bad role":      {"customers": {"Investigate"}},
		"bad fleet":     {"Customers": {"a"}},
		"too many roles": {"customers": func() []string {
			out := make([]string, 33)
			for i := range out {
				out[i] = fmt.Sprintf("r%d", i)
			}
			return out
		}()},
	} {
		q := p
		q.Fleets = fleets
		require.Error(t, q.validate(), name)
	}
	tooMany := map[string][]string{}
	for i := 0; i < 33; i++ {
		tooMany[fmt.Sprintf("f%d", i)] = []string{"r"}
	}
	q := p
	q.Fleets = tooMany
	require.Error(t, q.validate())

	_, org := setupMock(t)
	require.NoError(t, org.WorkflowPutPolicy("hunt", p, "", nil))
	got, err := org.WorkflowGetPolicy("hunt")
	require.NoError(t, err)
	require.Equal(t, p.Fleets, got.Policy.Fleets)
	require.Equal(t, p.Fleets, workflowPolicyFromData(Dict{"fleets": map[string]interface{}{"customers": []interface{}{"investigate", "respond"}}}).Fleets)

	// A source never carries grants.
	for _, field := range []string{"fleets", "source_oid", "workflows", "actions", "remote_workflows"} {
		require.Error(t, ValidateWorkflowSource([]byte(`{"schema":1,"inputs":{},"steps":[{}],"`+field+`":{}}`)), field)
	}
}

func TestWorkflowOrgSyncIsOptIn(t *testing.T) {
	all := SyncAll()
	for _, h := range []string{WorkflowFleetHive, WorkflowDelegationHive} {
		require.Contains(t, OptInSyncHives, h)
		require.NotContains(t, KnownHives, h, "a sync-everything run never reads %s", h)
		require.False(t, all.SyncHives[h])
		require.True(t, isCASSyncHive(h))
		require.True(t, deferSyncRemovals(h, SyncOptions{}))
	}
	opts := WithWorkflowOrgSync(all, true, false)
	require.True(t, opts.SyncHives[WorkflowFleetHive])
	require.False(t, opts.SyncHives[WorkflowDelegationHive])
	require.False(t, all.SyncHives[WorkflowFleetHive], "the original options are not changed")
	require.True(t, deferSyncRemovals("secret", WithWorkflowOrgSync(SyncOptions{}, false, true)), "a delegation's identity secret is removed only after the delegation")

	order := orderedSyncHiveNames(orgSyncHives{WorkflowDelegationHive: {}, WorkflowPolicyHive: {}, WorkflowHive: {}, WorkflowFleetHive: {}, "secret": {}})
	require.Equal(t, []string{"secret", WorkflowFleetHive, WorkflowHive, WorkflowPolicyHive, WorkflowDelegationHive}, order)

	refs := recordReferences(WorkflowPolicyHive, "hunt", map[string]interface{}{"sha256": "x", "fleets": map[string]interface{}{"customers": []interface{}{"r"}}})
	require.Contains(t, refs, WorkflowFleetHive+"/customers")
	for _, remote := range []any{Dict{"respond": childSHA}, map[string]string{"respond": childSHA}, map[any]any{"respond": childSHA}, map[string]any{"respond": childSHA}} {
		refs = recordReferences(WorkflowDelegationHive, "investigate", map[string]interface{}{"identity": "hive://secret/target-key", "remote_workflows": remote})
		require.ElementsMatch(t, []string{"secret/target-key", WorkflowHive + "/respond", WorkflowPolicyHive + "/respond"}, refs)
	}
}

func TestWorkflowOrgSyncConfig(t *testing.T) {
	src := `{"schema":1,"inputs":{},"steps":[{"id":"a","use":"transform"}]}`
	cfg := OrgConfig{Hives: orgSyncHives{
		WorkflowHive:       {"hunt": {Data: Dict{"source": src}}},
		WorkflowPolicyHive: {"hunt": {Data: Dict{"sha256": WorkflowSourceSHA256([]byte(src)), "allow_manual": true, "fleets": map[string]interface{}{"customers": []interface{}{"r"}, "ghost": []interface{}{"r"}}}}},
		WorkflowFleetHive: {
			"customers": {Data: Dict{"oids": []interface{}{orgA}}},
			"selfish":   {Data: Dict{"oids": []interface{}{testOID}}},
			"nulls":     {Data: Dict{"oids": nil}},
		},
		WorkflowDelegationHive: {
			"investigate": {Data: Dict{"source_oid": orgB, "workflows": []interface{}{"hunt"}, "remote_workflows": map[string]interface{}{"x": strings.Repeat("c", 64)}}},
			"bad":         {Data: Dict{"source_oid": orgB, "workflows": []interface{}{"hunt"}}},
		},
	}}
	codes := issueCodes(CheckWorkflowSyncConfig(cfg))
	require.ElementsMatch(t, []string{"record_invalid", "delegation_invalid", "fleet_not_in_config"}, codes, "selfish is only caught when the organization is known")
	codes = issueCodes(CheckWorkflowSyncConfigFor(testOID, cfg))
	require.ElementsMatch(t, []string{"record_invalid", "delegation_invalid", "fleet_invalid", "fleet_not_in_config"}, codes)
	require.Contains(t, issueCodes(CheckWorkflowSyncConfigFor(orgB, cfg)), "delegation_invalid", "a delegation never grants its own organization")
}

func TestWorkflowOrgSyncRoundTrip(t *testing.T) {
	_, org := setupMock(t)
	d := Dict{"source_oid": orgB, "workflows": []interface{}{"hunt"}, "identity": "hive://secret/target-key", "actions": []interface{}{"sensor.get"}}
	cfg := OrgConfig{Version: OrgConfigLatestVersion, Hives: orgSyncHives{
		WorkflowFleetHive:      {"customers": {Data: Dict{"oids": []interface{}{orgA}}, UsrMtd: UsrMtd{Enabled: true}}},
		WorkflowDelegationHive: {"investigate": {Data: d, UsrMtd: UsrMtd{Enabled: true}}},
	}}
	require.Empty(t, CheckWorkflowSyncConfigFor(testOID, cfg))
	opts := WithWorkflowOrgSync(SyncOptions{}, true, true)
	ops, err := org.SyncPush(cfg, opts)
	require.NoError(t, err)
	require.Len(t, ops, 2)
	fetched, err := org.SyncFetch(opts)
	require.NoError(t, err)
	require.Len(t, fetched.Hives[WorkflowFleetHive], 1)
	require.Len(t, fetched.Hives[WorkflowDelegationHive], 1)
	ops, err = org.SyncPush(fetched, opts)
	require.NoError(t, err)
	for _, op := range ops {
		require.False(t, op.IsAdded || op.IsRemoved, "%s changed on a second push", op.ElementName)
	}
	all, err := org.SyncFetch(SyncAll())
	require.NoError(t, err)
	require.NotContains(t, all.Hives, WorkflowFleetHive, "a sync-everything fetch never reads fleets")
	require.NotContains(t, all.Hives, WorkflowDelegationHive)
}

func TestWorkflowPreflightFleets(t *testing.T) {
	ms, org := setupMock(t)
	src := []byte(`{"schema":1,"inputs":{},"steps":[{"id":"a","use":"transform"}]}`)
	require.NoError(t, org.WorkflowPutSource("hunt", src, "", nil))
	require.NoError(t, org.WorkflowPutPolicy("hunt", WorkflowPolicy{SHA256: WorkflowSourceSHA256(src), AllowManual: true, Fleets: map[string][]string{"customers": {"r"}}}, "", nil))
	p, err := org.WorkflowPreflight("hunt", "")
	require.NoError(t, err)
	require.Equal(t, []string{"fleet_missing"}, issueCodes(p.Issues))
	require.False(t, p.RecordsReady)
	require.NoError(t, org.WorkflowPutOrgFleet("customers", WorkflowOrgFleet{OIDs: []string{orgA}}, "", &UsrMtd{Enabled: false}))
	p, err = org.WorkflowPreflight("hunt", "")
	require.NoError(t, err)
	require.Equal(t, []string{"fleet_disabled"}, issueCodes(p.Issues))
	key := WorkflowFleetHive + "/" + testOID
	rec := ms.HiveStore[key]["customers"]
	rec.UsrMtd.Enabled = true
	ms.HiveStore[key]["customers"] = rec
	p, err = org.WorkflowPreflight("hunt", "")
	require.NoError(t, err)
	require.Empty(t, p.Issues)
	require.True(t, p.RecordsReady)
	rec.Data = Dict{"oids": []interface{}{testOID}}
	ms.HiveStore[key]["customers"] = rec
	p, err = org.WorkflowPreflight("hunt", "")
	require.NoError(t, err)
	require.Equal(t, []string{"fleet_invalid"}, issueCodes(p.Issues))
}

const childSHA = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

func fleetSource(scan string) string {
	return `{"schema":1,"inputs":{"value":"string","targets":"array","customer":"string"},"steps":[` +
		`{"id":"pick","use":"transform","with":{"v":"$input.value"}},` +
		`{"id":"ok","use":"approval","timeout_seconds":3600},` + scan +
		`,{"id":"report","use":"transform","with":{"n":"$scan.count"}}]}`
}

func TestCheckWorkflowMultiOrgSource(t *testing.T) {
	scan := `{"id":"scan","use":"for_each_org","organization":{"fleet":"customers","role":"investigate"},"workflow":"hunt","sha256":"` + childSHA + `","with":{"indicator":"$input.value"},"max_organizations":500,"concurrency":8,"stop_after_failures":10}`
	steps, issues := WorkflowTargetedSteps(fleetSource(scan))
	require.Empty(t, issues)
	require.Len(t, steps, 1)
	require.Equal(t, WorkflowTargetedStep{Step: "scan", Use: WorkflowUseForEachOrg, Organization: WorkflowOrganizationTarget{Fleet: "customers", Role: "investigate"},
		Workflow: "hunt", SHA256: childSHA, Mode: WorkflowForEachOrgDelegated, MaxOrganizations: 500, Concurrency: 8, StopAfterFailures: 10}, steps[0])

	direct := `{"schema":1,"inputs":{"customer":"string","sid":"string"},"steps":[` +
		`{"id":"find","use":"lc","action":"entity.search","organization":{"fleet":"customers","role":"investigate","oid":"$input.customer"},"with":{"q":"x"}},` +
		`{"id":"look","use":"sensor.get","organization":{"fleet":"customers","role":"investigate","oid":"` + orgA + `"},"with":{"sid":"$input.sid"}},` +
		`{"id":"ok","use":"approval"},` +
		`{"id":"case","use":"extension","action":"ext-cases/create_case","organization":{"fleet":"customers","role":"investigate","oid":"$input.customer"}},` +
		`{"id":"ok2","use":"approval"},` +
		`{"id":"isolate","use":"sensor.isolate","organization":{"fleet":"customers","role":"respond","oid":"$input.customer"},"with":{"sid":"$input.sid"}},` +
		`{"id":"verify","use":"sensor.verify","organization":{"fleet":"customers","role":"respond","oid":"$input.customer"},"with":{"sid":"$input.sid"}},` +
		`{"id":"ok3","use":"approval"},` +
		`{"id":"investigate","use":"remote_workflow","organization":{"fleet":"customers","role":"respond","oid":"$input.customer"},"workflow":"hunt","sha256":"` + childSHA + `","with":{"indicator":"$input.sid"}}]}`
	steps, issues = WorkflowTargetedSteps(direct)
	require.Empty(t, issues)
	require.Len(t, steps, 6)
	require.Equal(t, "lc.entity.search", steps[0].Grant)
	require.Equal(t, "extension:ext-cases/create_case", steps[2].Grant)
	require.Empty(t, CheckWorkflowMultiOrgSource(tinyWorkflow), "a single-org source has no issue")

	bad := map[string]struct {
		src  string
		code string
	}{
		"not targetable":     {`{"steps":[{"id":"a","use":"http.get","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"}}]}`, "organization_not_allowed"},
		"no oid":             {`{"steps":[{"id":"a","use":"sensor.get","organization":{"fleet":"f","role":"r"}}]}`, "organization_invalid"},
		"role reference":     {`{"steps":[{"id":"a","use":"sensor.get","organization":{"fleet":"f","role":"$input.r","oid":"` + orgA + `"}}]}`, "organization_invalid"},
		"fleet reference":    {`{"steps":[{"id":"a","use":"sensor.get","organization":{"fleet":"$input.f","role":"r","oid":"` + orgA + `"}}]}`, "organization_invalid"},
		"bad oid":            {`{"steps":[{"id":"a","use":"sensor.get","organization":{"fleet":"f","role":"r","oid":"ORG"}}]}`, "organization_invalid"},
		"extra key":          {`{"steps":[{"id":"a","use":"sensor.get","organization":{"fleet":"f","role":"r","oid":"` + orgA + `","secret":"x"}}]}`, "organization_invalid"},
		"case alias":         {`{"steps":[{"id":"a","use":"sensor.get","organization":{"Fleet":"f","role":"r","oid":"` + orgA + `"}}]}`, "organization_invalid"},
		"null oid":           {`{"steps":[{"id":"a","use":"sensor.get","organization":{"fleet":"f","role":"r","oid":null}}]}`, "organization_invalid"},
		"in with":            {`{"steps":[{"id":"a","use":"lc","action":"x","with":{"organization":{"fleet":"f"}}}]}`, "organization_in_with"},
		"nested foreach":     {`{"steps":[{"id":"a","use":"foreach","items":"$input.x","do":{"id":"b","use":"sensor.get","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"}}}]}`, "organization_nested"},
		"nested parallel":    {`{"steps":[{"id":"a","use":"parallel","branches":[{"id":"b","use":"remote_workflow"}]}]}`, "organization_nested"},
		"remote no org":      {`{"steps":[{"id":"ok","use":"approval"},{"id":"a","use":"remote_workflow","workflow":"w","sha256":"` + childSHA + `"}]}`, "organization_required"},
		"write no approval":  {`{"steps":[{"id":"a","use":"extension","action":"e/x","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"}}]}`, "approval_required"},
		"conditional appr":   {`{"steps":[{"id":"ok","use":"approval","when":{"ref":"$input.x","equals":true}},{"id":"a","use":"sensor.isolate","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"}}]}`, "approval_required"},
		"conditional write":  {`{"steps":[{"id":"ok","use":"approval"},{"id":"a","use":"sensor.isolate","when":{"ref":"$input.x","equals":true},"organization":{"fleet":"f","role":"r","oid":"` + orgA + `"}}]}`, "approval_required"},
		"verify elsewhere":   {`{"steps":[{"id":"ok","use":"approval"},{"id":"a","use":"sensor.isolate","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"}},{"id":"b","use":"sensor.verify","organization":{"fleet":"f","role":"r","oid":"` + orgB + `"}}]}`, "target_mismatch"},
		"verify local":       {`{"steps":[{"id":"ok","use":"approval"},{"id":"a","use":"sensor.isolate","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"}},{"id":"b","use":"sensor.verify"}]}`, "target_mismatch"},
		"bulk elsewhere":     {`{"steps":[{"id":"p","use":"lc","action":"email.bulk.preview","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"}},{"id":"ok","use":"approval"},{"id":"x","use":"lc","action":"email.bulk.execute"}]}`, "target_mismatch"},
		"remote bad digest":  {`{"steps":[{"id":"ok","use":"approval"},{"id":"a","use":"remote_workflow","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"},"workflow":"w","sha256":"abc"}]}`, "digest_invalid"},
		"remote extra field": {`{"steps":[{"id":"ok","use":"approval"},{"id":"a","use":"remote_workflow","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"},"workflow":"w","sha256":"` + childSHA + `","identity":"hive://secret/x"}]}`, "unknown_field"},
		"each with oid":      {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5}`), "organization_invalid"},
		"each no max":        {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `"}`), "limit_invalid"},
		"each max 2001":      {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":2001}`), "limit_invalid"},
		"each max float":     {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":1.5}`), "limit_invalid"},
		"each concurrency":   {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5,"concurrency":33}`), "limit_invalid"},
		"each stop 0":        {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5,"stop_after_failures":0}`), "limit_invalid"},
		"each mode":          {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5,"mode":"all"}`), "mode_invalid"},
		"each oids over max": {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":1,"oids":["` + orgA + `","` + orgB + `"]}`), "max_organizations_exceeded"},
		"each oids repeated": {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5,"oids":["` + orgA + `","` + orgA + `"]}`), "oids_invalid"},
		"each oids empty":    {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5,"oids":[]}`), "oids_invalid"},
		"each oids literal":  {fleetSource(`{"id":"scan","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5,"oids":"all"}`), "oids_invalid"},
		"each twice": {`{"steps":[{"id":"ok","use":"approval"},{"id":"a","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5},` +
			`{"id":"ok2","use":"approval"},{"id":"b","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5}]}`, "for_each_org_repeated"},
		"each plus direct": {`{"steps":[{"id":"ok","use":"approval"},{"id":"a","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5},` +
			`{"id":"b","use":"sensor.get","organization":{"fleet":"f","role":"r","oid":"` + orgA + `"}}]}`, "fleet_coordinator_targeted"},
		"each preamble": {`{"steps":[{"id":"x","use":"http.get","url":"https://a.example.com"},{"id":"ok","use":"approval"},{"id":"a","use":"for_each_org","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5}]}`, "for_each_org_preamble"},
	}
	for name, c := range bad {
		require.Contains(t, issueCodes(CheckWorkflowMultiOrgSource(c.src)), c.code, name)
	}
	ref := fleetSource(`{"id":"scan","use":"for_each_org","mode":"remote","organization":{"fleet":"f","role":"r"},"workflow":"w","sha256":"` + childSHA + `","max_organizations":5,"oids":"$input.targets"}`)
	steps, issues = WorkflowTargetedSteps(ref)
	require.Empty(t, issues)
	require.Equal(t, "$input.targets", steps[0].OIDsRef)
	require.Equal(t, WorkflowForEachOrgRemote, steps[0].Mode)
	require.Equal(t, WorkflowDefaultForEachOrgConcurrency, steps[0].Concurrency)
	require.Equal(t, WorkflowDefaultStopAfterFailures, steps[0].StopAfterFailures)
}

func TestWorkflowSourceGrants(t *testing.T) {
	src := `{"schema":1,"inputs":{},"steps":[{"id":"a","use":"lc","action":"entity.search"},{"id":"b","use":"foreach","items":"$a.x","do":{"id":"c","use":"sensor.get"}},` +
		`{"id":"ok","use":"approval"},{"id":"d","use":"extension","action":"ext-cases/create_case"},{"id":"e","use":"parallel","branches":[{"id":"f","use":"lc","action":"entity.search"}]},{"id":"g","use":"transform"}]}`
	grants, delegable := WorkflowSourceGrants(src)
	require.False(t, delegable, "nested parallel and foreach are not supported in delegated mode")
	require.Equal(t, []string{"extension:ext-cases/create_case", "lc.entity.search", "sensor.get"}, grants)
	_, delegable = WorkflowSourceGrants(`{"steps":[{"id":"a","use":"sensor.get"}]}`)
	require.True(t, delegable)
	_, delegable = WorkflowSourceGrants(`{"steps":[{"id":"a","use":"remote_workflow"}]}`)
	require.False(t, delegable, "no delegation chains")
	_, delegable = WorkflowSourceGrants(`{"steps":[{"id":"a","use":"sensor.get","organization":{}}]}`)
	require.False(t, delegable)
}

func TestWorkflowMultiOrgRunFields(t *testing.T) {
	raw := `{"run_id":"r-1","workflow":"hunt","sha256":"` + childSHA + `","state":"approval","step":"ok","seq":2,"reason":"","created":"2026-12-01T10:00:00Z","events":[],` +
		`"organization_scope":{"step":"scan","fleet":"customers","role":"investigate","oids":["` + orgA + `","` + orgB + `"]},` +
		`"organization_runs":[{"step":"scan","oid":"` + orgA + `","state":"completed","run_id":"t-1"},{"step":"scan","oid":"` + orgB + `","state":"blocked","reason":"no_grant"}],` +
		`"delegated_from":{"oid":"` + testOID + `","run_id":"r-0","workflow":"fleet","step":"scan","role":"investigate"}}`
	_, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) { return 200, raw })
	run, err := org.WorkflowGetRun(context.Background(), "r-1")
	require.NoError(t, err)
	require.Equal(t, &WorkflowOrganizationScope{Step: "scan", Fleet: "customers", Role: "investigate", OIDs: []string{orgA, orgB}}, run.OrganizationScope)
	require.Equal(t, []WorkflowOrganizationRun{{Step: "scan", OID: orgA, State: "completed", RunID: "t-1"}, {Step: "scan", OID: orgB, State: WorkflowOrgStateBlocked, Reason: "no_grant"}}, run.OrganizationRuns)
	require.Equal(t, "r-0", run.DelegatedFrom.RunID)

	single := `{"run_id":"r-1","workflow":"hunt","sha256":"` + childSHA + `","state":"completed","step":"","seq":2,"reason":"","created":"2026-12-01T10:00:00Z","events":[]}`
	_, org = setupWorkflowsAPI(t, func(c workflowCall) (int, string) { return 200, single })
	run, err = org.WorkflowGetRun(context.Background(), "r-1")
	require.NoError(t, err)
	require.Nil(t, run.OrganizationScope)
	require.Nil(t, run.OrganizationRuns)
	require.Nil(t, run.DelegatedFrom)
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

// planFixture is a controller with a fleet coordinator, a delegated child
// workflow, and two targets: orgA grants everything, orgB grants a role to
// another workflow only.
func planFixture(t *testing.T, scan string, usage string) (*MockServer, *Organization, map[string]*Organization) {
	t.Helper()
	ms, ctl := setupMock(t)
	ms.CustomHandlers["/v1/workflows/"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if usage == "" {
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"error":"forbidden"}`))
			return
		}
		_, _ = w.Write([]byte(usage))
	}
	child := `{"schema":1,"inputs":{"indicator":"string"},"steps":[{"id":"find","use":"lc","action":"entity.search","with":{"q":"$input.indicator"}},{"id":"look","use":"sensor.get","with":{"sid":"$find.sid"}}]}`
	childDigest := WorkflowSourceSHA256([]byte(child))
	scan = strings.ReplaceAll(scan, childSHA, childDigest)
	src := []byte(fleetSource(scan))
	require.NoError(t, ctl.WorkflowPutSource("fleet-hunt", src, "", nil))
	require.NoError(t, ctl.WorkflowPutPolicy("fleet-hunt", WorkflowPolicy{SHA256: WorkflowSourceSHA256(src), AllowManual: true, Fleets: map[string][]string{"customers": {"investigate"}}}, "", nil))
	require.NoError(t, ctl.WorkflowPutSource("hunt", []byte(child), "", nil))
	require.NoError(t, ctl.WorkflowPutPolicy("hunt", WorkflowPolicy{SHA256: childDigest, AllowSubflow: true}, "", nil))
	require.NoError(t, ctl.WorkflowPutOrgFleet("customers", WorkflowOrgFleet{OIDs: []string{orgA, orgB}}, "", nil))

	targets := map[string]*Organization{orgA: mockOrgFor(t, ms, orgA), orgB: mockOrgFor(t, ms, orgB)}
	require.NoError(t, targets[orgA].WorkflowPutDelegation("investigate", WorkflowDelegation{
		SourceOID: testOID, Workflows: []string{"fleet-hunt"}, Identity: "hive://secret/k",
		Actions: []string{"lc.entity.search", "sensor.get"}, RemoteWorkflows: map[string]string{"hunt": childDigest},
	}, "", nil))
	require.NoError(t, targets[orgA].WorkflowPutPolicy("hunt", WorkflowPolicy{SHA256: childDigest, AllowSubflow: true}, "", nil))
	require.NoError(t, targets[orgB].WorkflowPutDelegation("investigate", WorkflowDelegation{
		SourceOID: testOID, Workflows: []string{"other"}, Identity: "hive://secret/k", Actions: []string{"sensor.get"},
	}, "", nil))
	return ms, ctl, targets
}

func usageJSON(orgLimit, orgUnits, wfLimit, wfUnits int64) string {
	row := func(name string, limit, units int64) string {
		return fmt.Sprintf(`{"workflow":%q,"started":%d,"credited":0,"units":%d,"manual":%d,"dr":0,"schedule":0,"webhook":0,"limit":%d,"version":"0"}`, name, units, units, units, limit)
	}
	return `{"month":"2026-12","resets_at":"2027-01-01T00:00:00Z","organization":` + row("", orgLimit, orgUnits) + `,"workflows":[` + row("fleet-hunt", wfLimit, wfUnits) + `]}`
}

func targetsOf(targets map[string]*Organization) func(context.Context, string) (*Organization, error) {
	return func(_ context.Context, oid string) (*Organization, error) {
		if o, ok := targets[oid]; ok {
			return o, nil
		}
		return nil, fmt.Errorf("no access")
	}
}

func eligibility(p *WorkflowOrgDispatchPlan) map[string]string {
	out := map[string]string{}
	for _, t := range p.Targets {
		out[t.OID] = t.Eligibility
	}
	return out
}

func TestWorkflowPlanOrgDispatchDelegated(t *testing.T) {
	scan := `{"id":"scan","use":"for_each_org","organization":{"fleet":"customers","role":"investigate"},"workflow":"hunt","sha256":"` + childSHA + `","with":{"indicator":"$input.value"},"max_organizations":500,"concurrency":8,"stop_after_failures":10}`
	_, ctl, targets := planFixture(t, scan, usageJSON(100, 99, WorkflowUnlimitedRuns, 5))
	ctx := context.Background()

	p, err := ctl.WorkflowPlanOrgDispatch(ctx, WorkflowOrgDispatchRequest{Workflow: "fleet-hunt", Step: "scan", Target: targetsOf(targets)})
	require.NoError(t, err)
	require.Empty(t, p.Issues)
	require.True(t, p.TargetsResolved)
	require.Equal(t, []string{orgA, orgB}, p.OIDs, "every fleet member, exactly")
	require.Equal(t, "customers", p.Fleet)
	require.Equal(t, "investigate", p.Role)
	require.Equal(t, WorkflowForEachOrgDelegated, p.Mode)
	require.Equal(t, 8, p.Concurrency)
	require.Equal(t, 10, p.StopAfterFailures)
	require.Equal(t, []string{"lc.entity.search", "sensor.get"}, p.RequiredGrants)
	require.Equal(t, int64(2), p.MaxUnits)
	require.Equal(t, &WorkflowOrgBudget{OrganizationLimit: 100, OrganizationUnits: 99, WorkflowLimit: WorkflowUnlimitedRuns, WorkflowUnits: 5, Remaining: 1, Fits: false}, p.Budget)
	require.Equal(t, map[string]string{orgA: WorkflowOrgEligible, orgB: WorkflowOrgBlocked}, eligibility(p))
	require.ElementsMatch(t, []string{"workflow_not_delegated", "action_not_granted"}, issueCodes(p.Targets[1].Issues))
	require.True(t, p.Blocked())

	// Without target access, nothing is claimed.
	p, err = ctl.WorkflowPlanOrgDispatch(ctx, WorkflowOrgDispatchRequest{Workflow: "fleet-hunt", Step: "scan"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{orgA: WorkflowOrgUnknown, orgB: WorkflowOrgUnknown}, eligibility(p))
	require.Contains(t, issueCodes(p.Unknowns), "targets_not_inspected")

	// A target the caller has no client for is unknown, not eligible.
	p, err = ctl.WorkflowPlanOrgDispatch(ctx, WorkflowOrgDispatchRequest{Workflow: "fleet-hunt", Step: "scan", Target: targetsOf(map[string]*Organization{orgA: targets[orgA]})})
	require.NoError(t, err)
	require.Equal(t, map[string]string{orgA: WorkflowOrgEligible, orgB: WorkflowOrgUnknown}, eligibility(p))

	_, err = ctl.WorkflowPlanOrgDispatch(ctx, WorkflowOrgDispatchRequest{Workflow: "fleet-hunt", Step: "Scan"})
	require.ErrorIs(t, err, ErrWorkflowRequest)
	p, err = ctl.WorkflowPlanOrgDispatch(ctx, WorkflowOrgDispatchRequest{Workflow: "fleet-hunt", Step: "report"})
	require.NoError(t, err)
	require.Equal(t, []string{"step_not_targeted"}, issueCodes(p.Issues))
}

func TestWorkflowPlanOrgDispatchSubsets(t *testing.T) {
	scan := `{"id":"scan","use":"for_each_org","mode":"remote","organization":{"fleet":"customers","role":"investigate"},"workflow":"hunt","sha256":"` + childSHA + `","max_organizations":2,"oids":"$input.targets"}`
	_, ctl, targets := planFixture(t, scan, "")
	ctx := context.Background()
	req := WorkflowOrgDispatchRequest{Workflow: "fleet-hunt", Step: "scan", Target: targetsOf(targets), Inputs: map[string]any{"targets": []any{orgA}}}
	p, err := ctl.WorkflowPlanOrgDispatch(ctx, req)
	require.NoError(t, err)
	require.Empty(t, p.Issues)
	require.Equal(t, []string{orgA}, p.OIDs)
	require.Nil(t, p.RequiredGrants, "a remote run needs the target's own approved workflow")
	require.Equal(t, map[string]string{orgA: WorkflowOrgEligible}, eligibility(p))
	require.Nil(t, p.Budget)
	require.Contains(t, issueCodes(p.Unknowns), "budget_unknown")

	// A selection outside the fleet is refused, never intersected.
	req.Inputs = map[string]any{"targets": []any{orgA, orgC}}
	p, err = ctl.WorkflowPlanOrgDispatch(ctx, req)
	require.NoError(t, err)
	require.Equal(t, []string{"not_in_fleet"}, issueCodes(p.Issues))
	require.Equal(t, []string{orgA, orgC}, p.OIDs)

	// More than max_organizations is refused, never truncated.
	req.Inputs = map[string]any{"targets": []any{orgA, orgB, orgC}}
	p, err = ctl.WorkflowPlanOrgDispatch(ctx, req)
	require.NoError(t, err)
	require.Contains(t, issueCodes(p.Issues), "max_organizations_exceeded")

	for name, inputs := range map[string]map[string]any{
		"missing":   {},
		"repeated":  {"targets": []any{orgA, orgA}},
		"not oids":  {"targets": []any{"x"}},
		"mixed":     {"targets": []any{orgA, 1}},
		"not list":  {"targets": orgA},
		"empty":     {"targets": []any{}},
		"uppercase": {"targets": []string{strings.ToUpper(orgA)}},
	} {
		req.Inputs = inputs
		p, err = ctl.WorkflowPlanOrgDispatch(ctx, req)
		require.NoError(t, err)
		require.False(t, p.TargetsResolved, name)
		require.NotEmpty(t, p.Issues, name)
	}

	// orgB has no remote_workflows grant; changing orgA's policy digest
	// blocks it there.
	req.Inputs = map[string]any{"targets": []any{orgA, orgB}}
	pol, err := targets[orgA].WorkflowGetPolicy("hunt")
	require.NoError(t, err)
	pol.Policy.SHA256 = strings.Repeat("d", 64)
	require.NoError(t, targets[orgA].WorkflowPutPolicy("hunt", pol.Policy, pol.ETag, nil))
	p, err = ctl.WorkflowPlanOrgDispatch(ctx, req)
	require.NoError(t, err)
	require.Equal(t, map[string]string{orgA: WorkflowOrgBlocked, orgB: WorkflowOrgBlocked}, eligibility(p))
	require.Equal(t, []string{"remote_digest_not_approved"}, issueCodes(p.Targets[0].Issues))
	require.Contains(t, issueCodes(p.Targets[1].Issues), "remote_workflow_not_granted")

	// An expired grant is no grant.
	d, err := targets[orgA].WorkflowGetDelegation("investigate")
	require.NoError(t, err)
	mtd := d.UsrMtd
	mtd.Expiry = 1
	require.NoError(t, targets[orgA].WorkflowPutDelegation("investigate", d.Data, d.ETag, &mtd))
	req.Inputs = map[string]any{"targets": []any{orgA}}
	p, err = ctl.WorkflowPlanOrgDispatch(ctx, req)
	require.NoError(t, err)
	require.Contains(t, issueCodes(p.Targets[0].Issues), "delegation_expired")
}

func TestWorkflowPlanOrgDispatchDirectStep(t *testing.T) {
	ms, ctl := setupMock(t)
	src := []byte(`{"schema":1,"inputs":{"customer":"string"},"steps":[{"id":"find","use":"lc","action":"entity.search","organization":{"fleet":"customers","role":"investigate","oid":"$input.customer"}},` +
		`{"id":"later","use":"sensor.get","organization":{"fleet":"customers","role":"investigate","oid":"$find.oid"}}]}`)
	require.NoError(t, ctl.WorkflowPutSource("lookup", src, "", nil))
	require.NoError(t, ctl.WorkflowPutPolicy("lookup", WorkflowPolicy{SHA256: WorkflowSourceSHA256(src), AllowManual: true}, "", nil))
	ctx := context.Background()
	target := mockOrgFor(t, ms, orgA)
	req := WorkflowOrgDispatchRequest{Workflow: "lookup", Step: "find", Inputs: map[string]any{"customer": orgA}, Target: targetsOf(map[string]*Organization{orgA: target})}

	p, err := ctl.WorkflowPlanOrgDispatch(ctx, req)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"fleet_not_granted", "fleet_missing"}, issueCodes(p.Issues))
	require.Equal(t, []string{"lc.entity.search"}, p.RequiredGrants)
	require.Equal(t, int64(1), p.MaxUnits, "a direct targeted step includes the root run")
	require.Equal(t, map[string]string{orgA: WorkflowOrgBlocked}, eligibility(p))
	require.Equal(t, []string{"delegation_missing"}, issueCodes(p.Targets[0].Issues))

	// A target from an earlier output is known only at run time.
	req.Step = "later"
	p, err = ctl.WorkflowPlanOrgDispatch(ctx, req)
	require.NoError(t, err)
	require.False(t, p.TargetsResolved)
	require.Contains(t, issueCodes(p.Unknowns), "targets_unresolved")
	require.Empty(t, p.Targets)

	// Planning a draft source.
	req.Step = "find"
	req.Source = `{"schema":1,"inputs":{},"steps":[{"id":"find","use":"sensor.get","organization":{"fleet":"customers","role":"investigate","oid":"` + orgB + `"}}]}`
	p, err = ctl.WorkflowPlanOrgDispatch(ctx, req)
	require.NoError(t, err)
	require.Equal(t, []string{orgB}, p.OIDs)
	require.Contains(t, issueCodes(p.Unknowns), "draft")
	require.Equal(t, map[string]string{orgB: WorkflowOrgUnknown}, eligibility(p))
}

func TestWorkflowOrgNestedTargets(t *testing.T) {
	inputs := map[string]any{"customer": Dict{"targets": []string{orgA, orgB}}}
	var step WorkflowTargetedStep
	step.Use = "lc"
	step.Organization.OID = "$input.customer.targets.1"
	p := new(WorkflowOrgDispatchPlan)
	p.resolveTargets(&step, inputs, nil)
	require.Equal(t, []string{orgB}, p.OIDs)
	require.Empty(t, p.Issues)
	step.Use = WorkflowUseForEachOrg
	step.OIDsRef = "$input.customer.targets"
	p = new(WorkflowOrgDispatchPlan)
	p.resolveTargets(&step, inputs, nil)
	require.Equal(t, []string{orgA, orgB}, p.OIDs)
	require.Empty(t, p.Issues)
	step.Use = "lc"
	for _, key := range []string{"-1", "01", "2", "unknown"} {
		p = new(WorkflowOrgDispatchPlan)
		step.Organization.OID = "$input.customer.targets." + key
		p.resolveTargets(&step, inputs, nil)
		require.Equal(t, []string{"input_invalid"}, issueCodes(p.Issues))
	}
}
func TestWorkflowOrgPlanRefusals(t *testing.T) {
	_, ctl := setupMock(t)
	src := []byte(`{"schema":1,"inputs":{},"steps":[{"id":"s","use":"http.get","url":"https://example.com"}]}`)
	digest := WorkflowSourceSHA256(src)
	require.NoError(t, ctl.WorkflowPutSource("child", src, "", nil))
	require.NoError(t, ctl.WorkflowPutPolicy("child", WorkflowPolicy{SHA256: digest, MaxActive: 1}, "", nil))
	p := new(WorkflowOrgDispatchPlan)
	step := &WorkflowTargetedStep{Workflow: "child", SHA256: childSHA}
	p.planDelegatedChild(ctl, step)
	require.ElementsMatch(t, []string{"child_not_subflow", "child_digest_not_approved", "child_digest_missing", "child_admission"}, issueCodes(p.Issues))
	p = new(WorkflowOrgDispatchPlan)
	step.SHA256 = digest
	p.planDelegatedChild(ctl, step)
	require.Contains(t, issueCodes(p.Issues), "child_not_delegable")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p = &WorkflowOrgDispatchPlan{TargetsResolved: true, OIDs: []string{orgA, orgB}}
	p.planTargets(ctx, WorkflowOrgDispatchRequest{Target: targetsOf(nil)}, step)
	for _, target := range p.Targets {
		require.Equal(t, WorkflowOrgUnknown, target.Eligibility)
		require.Equal(t, []string{"cancelled"}, issueCodes(target.Issues))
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
