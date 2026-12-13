package limacharlie

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const launchSource = `{"schema":1,"inputs":{"detection_id":"string","sensor":"string","notes":"string","num":"number","sids":"array"},` +
	`"launch":[{"kind":"detection","bindings":{"detection_id":"detect_id","sensor":"sid"}},{"kind":"sensors","bindings":{"sids":"sids"}},{"kind":"case","bindings":{"num":"case_number"}}],` +
	`"steps":[{"id":"a","use":"transform"}]}`

func TestValidateWorkflowSourceLaunch(t *testing.T) {
	require.NoError(t, ValidateWorkflowSource([]byte(launchSource)))
	launches := WorkflowSourceLaunches(launchSource)
	require.Len(t, launches, 3)
	require.Equal(t, "detect_id", launches[0].Bindings["detection_id"])
	require.NoError(t, ValidateWorkflowSource([]byte(`{"schema":1,"inputs":{},"launch":[{"kind":"event","bindings":{}}],"steps":[{}]}`)), "unbound inputs are filled in by the operator")

	src := func(inputs, launch string) []byte {
		return []byte(`{"schema":1,"inputs":` + inputs + `,"launch":` + launch + `,"steps":[{}]}`)
	}
	seven := make([]string, 7)
	for i := range seven {
		seven[i] = `{"kind":"event","bindings":{}}`
	}
	for name, s := range map[string][]byte{
		"not array":        src(`{}`, `{}`),
		"empty":            src(`{}`, `[]`),
		"too many":         src(`{}`, "["+strings.Join(seven, ",")+"]"),
		"unknown kind":     src(`{}`, `[{"kind":"host","bindings":{}}]`),
		"repeated kind":    src(`{}`, `[{"kind":"event","bindings":{}},{"kind":"event","bindings":{}}]`),
		"extra field":      src(`{}`, `[{"kind":"event","bindings":{},"auto":true}]`),
		"no bindings":      src(`{}`, `[{"kind":"event"}]`),
		"bindings array":   src(`{}`, `[{"kind":"event","bindings":[]}]`),
		"undeclared input": src(`{}`, `[{"kind":"sensor","bindings":{"x":"sid"}}]`),
		"unknown field":    src(`{"x":"string"}`, `[{"kind":"sensor","bindings":{"x":"detect_id"}}]`),
		"type mismatch":    src(`{"x":"number"}`, `[{"kind":"sensor","bindings":{"x":"sid"}}]`),
		"object to string": src(`{"x":"string"}`, `[{"kind":"case","bindings":{"x":"case"}}]`),
		"array to string":  src(`{"x":"string"}`, `[{"kind":"sensors","bindings":{"x":"sids"}}]`),
		"duplicate key":    src(`{"x":"string"}`, `[{"kind":"sensor","bindings":{"x":"sid","x":"hostname"}}]`),
		"binding not str":  src(`{"x":"string"}`, `[{"kind":"sensor","bindings":{"x":1}}]`),
	} {
		require.Error(t, ValidateWorkflowSource(s), name)
	}
}

func TestWorkflowSourceRefusesNewPolicyFields(t *testing.T) {
	for _, field := range []string{"inspect_seconds", "inspect_fields", "shared_connections", "require_review", "require_tests", "owner", "max_active", "max_starts_per_hour", "paused", "monitor", "tables", "ai_agents", "ai_max_budget_usd", "ai_max_steps", "private_actions"} {
		err := ValidateWorkflowSource([]byte(`{"schema":1,"inputs":{},"steps":[{}],"` + field + `":"sekrit"}`))
		require.Error(t, err, field)
		require.NotContains(t, err.Error(), "sekrit")
	}
}

func TestValidWorkflowFieldPath(t *testing.T) {
	for _, ok := range []string{"input.sid", "lookup.items.0.name", "lookup.items.10", "a.b", "step-1.x_y." + strings.Repeat("a", 64)} {
		require.True(t, ValidWorkflowFieldPath(ok), ok)
	}
	for _, bad := range []string{"", "input", "lookup", "0.x", "a..b", "a.01", "a.-1", "a.B", "a.b c", "a.$x", "a." + strings.Repeat("a", 65), strings.Repeat("a.", 16) + "a", "a.b."} {
		require.False(t, ValidWorkflowFieldPath(bad), bad)
	}
	require.True(t, ValidWorkflowFieldPath(strings.Repeat("a.", 15)+"a"))
}

func governedPolicy() WorkflowPolicy {
	return WorkflowPolicy{
		SHA256: strings.Repeat("a", 64), AllowManual: true, HTTPHosts: []string{"api.example.com"},
		InspectSeconds: 3600, InspectFields: []string{"lookup.hostname", "input.sid"},
		SharedConnections: map[string]string{"jira": "corp-jira"},
		RequireReview:     true, RequireTests: true, Owner: "SOC team", MaxActive: 10, MaxStartsPerHour: 100,
		Monitor:  &WorkflowMonitor{Failures: true, SilenceSeconds: 3600, Channel: "soc-alerts"},
		Tables:   map[string]string{"seen": WorkflowTableWrite, "assets": WorkflowTableRead},
		AIAgents: []string{"triage-agent"}, AIMaxBudgetUSD: 2.5, AIMaxSteps: 8,
		PrivateActions: []string{"close-ticket"},
	}
}

func TestWorkflowPolicyGovernanceValidation(t *testing.T) {
	require.NoError(t, governedPolicy().validate())
	require.NoError(t, WorkflowPolicy{SHA256: strings.Repeat("a", 64)}.validate(), "every new field is optional")

	for name, mutate := range map[string]func(p *WorkflowPolicy){
		"inspect short":       func(p *WorkflowPolicy) { p.InspectSeconds = 59 },
		"inspect long":        func(p *WorkflowPolicy) { p.InspectSeconds = 604801 },
		"inspect negative":    func(p *WorkflowPolicy) { p.InspectSeconds = -1 },
		"inspect no fields":   func(p *WorkflowPolicy) { p.InspectFields = nil },
		"fields no seconds":   func(p *WorkflowPolicy) { p.InspectSeconds = 0 },
		"bad field":           func(p *WorkflowPolicy) { p.InspectFields = []string{"Lookup.x"} },
		"repeated field":      func(p *WorkflowPolicy) { p.InspectFields = []string{"a.b", "a.b"} },
		"too many fields":     func(p *WorkflowPolicy) { p.InspectFields = make([]string, 65) },
		"alias overlap":       func(p *WorkflowPolicy) { p.Connections = map[string]WorkflowConnection{"jira": {}} },
		"bad shared slug":     func(p *WorkflowPolicy) { p.SharedConnections = map[string]string{"jira": "Corp"} },
		"bad alias":           func(p *WorkflowPolicy) { p.SharedConnections = map[string]string{"J": "corp"} },
		"owner long":          func(p *WorkflowPolicy) { p.Owner = strings.Repeat("o", 129) },
		"owner control":       func(p *WorkflowPolicy) { p.Owner = "a\nb" },
		"owner blank":         func(p *WorkflowPolicy) { p.Owner = "  " },
		"max active":          func(p *WorkflowPolicy) { p.MaxActive = 1001 },
		"max starts":          func(p *WorkflowPolicy) { p.MaxStartsPerHour = 10001 },
		"monitor empty":       func(p *WorkflowPolicy) { p.Monitor = &WorkflowMonitor{} },
		"monitor silence":     func(p *WorkflowPolicy) { p.Monitor = &WorkflowMonitor{SilenceSeconds: 299} },
		"monitor slow":        func(p *WorkflowPolicy) { p.Monitor = &WorkflowMonitor{SlowSeconds: 86401} },
		"monitor volume":      func(p *WorkflowPolicy) { p.Monitor = &WorkflowMonitor{VolumePerHour: 10001} },
		"monitor channel":     func(p *WorkflowPolicy) { p.Monitor = &WorkflowMonitor{Failures: true, Channel: "#soc"} },
		"table access":        func(p *WorkflowPolicy) { p.Tables = map[string]string{"seen": "admin"} },
		"table slug":          func(p *WorkflowPolicy) { p.Tables = map[string]string{"shared.seen": "read"} },
		"ai partial":          func(p *WorkflowPolicy) { p.AIMaxSteps = 0 },
		"ai no agents":        func(p *WorkflowPolicy) { p.AIAgents = nil },
		"ai empty agents":     func(p *WorkflowPolicy) { p.AIAgents = []string{} },
		"ai repeated":         func(p *WorkflowPolicy) { p.AIAgents = []string{"a", "a"} },
		"ai budget":           func(p *WorkflowPolicy) { p.AIMaxBudgetUSD = 100.01 },
		"ai budget negative":  func(p *WorkflowPolicy) { p.AIMaxBudgetUSD = -1 },
		"ai steps":            func(p *WorkflowPolicy) { p.AIMaxSteps = 17 },
		"private empty":       func(p *WorkflowPolicy) { p.PrivateActions = []string{} },
		"private repeated":    func(p *WorkflowPolicy) { p.PrivateActions = []string{"x", "x"} },
		"private bad":         func(p *WorkflowPolicy) { p.PrivateActions = []string{"X"} },
		"too many tables":     func(p *WorkflowPolicy) { p.Tables = manyGrants(17) },
		"connections + share": func(p *WorkflowPolicy) { p.SharedConnections = manyGrants(17) },
	} {
		p := governedPolicy()
		mutate(&p)
		require.Error(t, p.validate(), name)
	}
}

func manyGrants(n int) map[string]string {
	m := map[string]string{}
	for i := 0; i < n; i++ {
		m[fmt.Sprintf("t%d", i)] = "read"
	}
	return m
}

// A policy read and written back keeps every field, including those this
// SDK does not know: a read-modify-write never drops a grant or a limit.
func TestWorkflowPolicyRoundTripKeepsFields(t *testing.T) {
	ms, org := setupMock(t)
	pol := governedPolicy()
	require.NoError(t, org.WorkflowPutPolicy("inv", pol, "", nil))
	got, err := org.WorkflowGetPolicy("inv")
	require.NoError(t, err)
	require.Equal(t, pol, got.Policy)

	key := WorkflowPolicyHive + "/" + testOID
	rec := ms.HiveStore[key]["inv"]
	rec.Data["future_limit"] = map[string]interface{}{"n": float64(3)}
	ms.HiveStore[key]["inv"] = rec
	got, err = org.WorkflowGetPolicy("inv")
	require.NoError(t, err)
	got.Policy.Owner = "Platform team"
	require.NoError(t, org.WorkflowPutPolicy("inv", got.Policy, got.ETag, nil))
	stored := ms.HiveStore[key]["inv"].Data
	require.Equal(t, map[string]interface{}{"n": float64(3)}, stored["future_limit"])
	require.Equal(t, "Platform team", stored["owner"])
	require.Equal(t, float64(3600), stored["inspect_seconds"])
	require.Equal(t, map[string]interface{}{"jira": "corp-jira"}, stored["shared_connections"])
}

func TestWorkflowSharedRecords(t *testing.T) {
	ms, org := setupMock(t)
	conn := WorkflowSharedConnection{
		WorkflowConnection: WorkflowConnection{Host: "jira.example.com", Secret: "hive://secret/jira", Kind: WorkflowConnectionOAuth2, TokenURL: "https://auth.example.com/token"},
		TestSecret:         "hive://secret/jira-test",
	}
	require.NoError(t, org.WorkflowPutSharedConnection("corp-jira", conn, "", nil))
	got, err := org.WorkflowGetSharedConnection("corp-jira")
	require.NoError(t, err)
	require.Equal(t, conn, got.Data)
	require.True(t, got.UsrMtd.Enabled)
	require.ErrorIs(t, org.WorkflowPutSharedConnection("corp-jira", conn, "", nil), ErrWorkflowRecordExists)
	bad := conn
	bad.TestSecret = "plain-text-secret"
	err = org.WorkflowPutSharedConnection("other", bad, "", nil)
	require.ErrorIs(t, err, ErrWorkflowRequest)
	require.NotContains(t, err.Error(), "plain-text-secret")
	bad = conn
	bad.Host = "10.0.0.1"
	require.Error(t, org.WorkflowPutSharedConnection("other", bad, "", nil))

	// A stored record with a field this SDK does not know is refused, not
	// silently trimmed.
	ckey := WorkflowConnectionHive + "/" + testOID
	rec := ms.HiveStore[ckey]["corp-jira"]
	rec.Data["value"] = "inline-credential"
	ms.HiveStore[ckey]["corp-jira"] = rec
	_, err = org.WorkflowGetSharedConnection("corp-jira")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "inline-credential")

	table := WorkflowTable{Columns: map[string]string{"host": WorkflowColumnString, "seen": WorkflowColumnTimestamp, "det": WorkflowColumnDetection}, TTLSeconds: 86400}
	require.NoError(t, org.WorkflowPutTable("seen-hosts", table, "", nil))
	gotT, err := org.WorkflowGetTable("seen-hosts")
	require.NoError(t, err)
	require.Equal(t, table, gotT.Data)
	require.Error(t, org.WorkflowPutTable("t2", WorkflowTable{Columns: map[string]string{"a": "date"}, TTLSeconds: 60}, "", nil))
	require.Error(t, org.WorkflowPutTable("t2", WorkflowTable{Columns: map[string]string{"a": "string"}, TTLSeconds: 59}, "", nil))
	require.Error(t, org.WorkflowPutTable("t2", WorkflowTable{TTLSeconds: 60}, "", nil))

	tests := `{"version":1,"cases":[{"name":"happy","inputs":{"sid":"s"},"mocks":{"a":{}},"expect":{"state":"completed","steps":{"a":"completed"}}}],"canvas":{"nodes":[]}}`
	require.NoError(t, org.WorkflowPutLibraryItem("inv", WorkflowLibraryItem{Kind: WorkflowLibraryTests, Workflow: "inv", Content: tests}, "", nil))
	gotL, err := org.WorkflowGetLibraryItem("inv")
	require.NoError(t, err)
	require.Equal(t, tests, gotL.Data.Content)
	require.Error(t, org.WorkflowPutLibraryItem("other", WorkflowLibraryItem{Kind: WorkflowLibraryTests, Workflow: "inv", Content: tests}, "", nil), "a tests record is named after its workflow")
	require.NoError(t, org.WorkflowPutLibraryItem("enrich-tpl", WorkflowLibraryItem{Kind: WorkflowLibraryTemplate, Content: `{"steps":[]}`}, "", nil))
	require.Equal(t, 3, len(ms.HiveStore)-countNonWorkflowStores(ms), "each record went to its own hive")
}

func countNonWorkflowStores(ms *MockServer) int {
	n := 0
	for k := range ms.HiveStore {
		hive := k[:strings.Index(k, "/")]
		if !isWorkflowHive(hive) {
			n++
		}
	}
	return n
}

func TestValidateWorkflowLibraryItem(t *testing.T) {
	okTests := `{"version":1,"cases":[{"name":"c","inputs":{},"mocks":{},"expect":{"state":"completed"}}]}`
	require.NoError(t, ValidateWorkflowLibraryItem("inv", WorkflowLibraryItem{Kind: "tests", Workflow: "inv", Content: okTests}))
	require.NoError(t, ValidateWorkflowLibraryItem("inv-canvas", WorkflowLibraryItem{Kind: "canvas", Workflow: "inv", Content: `{"nodes":{}}`}))
	cases := make([]string, 33)
	for i := range cases {
		cases[i] = fmt.Sprintf(`{"name":"c%d","inputs":{},"mocks":{},"expect":{"state":"completed"}}`, i)
	}
	for name, it := range map[string]WorkflowLibraryItem{
		"kind":             {Kind: "script", Content: `{}`},
		"canvas workflow":  {Kind: "canvas", Content: `{}`},
		"not object":       {Kind: "template", Content: `[]`},
		"not json":         {Kind: "template", Content: `{`},
		"duplicate nested": {Kind: "template", Content: `{"a":{"b":1,"b":2}}`},
		"secret ref":       {Kind: "template", Content: `{"with":{"auth":"hive://secret/key"}}`},
		"escaped ref":      {Kind: "template", Content: `{"x":"hive:\/\/secret\/key"}`},
		"credential key":   {Kind: "template", Content: `{"mocks":{"api_key":"abc123"}}`},
		"oversize":         {Kind: "template", Content: `{"x":"` + strings.Repeat("a", WorkflowMaxLibraryBytes) + `"}`},
		"tests version":    {Kind: "tests", Workflow: "inv", Content: `{"version":2,"cases":[]}`},
		"tests empty":      {Kind: "tests", Workflow: "inv", Content: `{"version":1,"cases":[]}`},
		"tests 33":         {Kind: "tests", Workflow: "inv", Content: `{"version":1,"cases":[` + strings.Join(cases, ",") + `]}`},
		"tests unknown":    {Kind: "tests", Workflow: "inv", Content: `{"version":1,"cases":[{"name":"c","inputs":{},"mocks":{},"expect":{"state":"completed"},"run":true}]}`},
		"tests no mocks":   {Kind: "tests", Workflow: "inv", Content: `{"version":1,"cases":[{"name":"c","inputs":{},"expect":{"state":"completed"}}]}`},
		"tests no state":   {Kind: "tests", Workflow: "inv", Content: `{"version":1,"cases":[{"name":"c","inputs":{},"mocks":{},"expect":{}}]}`},
		"tests dup name":   {Kind: "tests", Workflow: "inv", Content: `{"version":1,"cases":[` + cases[0] + "," + cases[0] + `]}`},
	} {
		err := ValidateWorkflowLibraryItem("inv", it)
		require.Error(t, err, name)
		require.NotContains(t, err.Error(), "abc123")
		require.NotContains(t, err.Error(), "hive://secret/key")
	}
}

func TestValidateWorkflowTableRow(t *testing.T) {
	table := WorkflowTable{Columns: map[string]string{"host": "string", "n": "number", "ok": "boolean", "at": "timestamp", "case": "case"}, TTLSeconds: 60}
	require.NoError(t, ValidateWorkflowTableRow(table, map[string]any{"host": "h", "n": 1.5, "ok": true, "at": "2026-12-13T10:00:00Z", "case": "42"}))
	for name, v := range map[string]map[string]any{
		"unknown column": {"other": "x"},
		"number":         {"n": "1"},
		"boolean":        {"ok": "true"},
		"timestamp":      {"at": "yesterday"},
		"reference":      {"case": 42},
		"string":         {"host": 1},
	} {
		err := ValidateWorkflowTableRow(table, v)
		require.Error(t, err, name)
	}
}

func TestWorkflowSharedSyncConfig(t *testing.T) {
	src := trickyWorkflowSources[0]
	digest := WorkflowSourceSHA256([]byte(src))
	policy := Dict{"sha256": digest, "allow_manual": true, "http_hosts": []interface{}{"jira.example.com"},
		"shared_connections": map[string]interface{}{"jira": "corp-jira", "gone": "missing"},
		"tables":             map[string]interface{}{"seen": "write", "nope": "read"},
		"require_tests":      true}
	cfg := OrgConfig{Hives: orgSyncHives{
		WorkflowHive:       {"inv": {Data: Dict{"source": src}}},
		WorkflowPolicyHive: {"inv": {Data: policy}},
		WorkflowConnectionHive: {
			"corp-jira": {Data: Dict{"host": "jira.example.com", "secret": "hive://secret/jira", "kind": "bearer"}},
			"bad":       {Data: Dict{"host": "jira.example.com", "secret": "hive://secret/jira", "kind": "bearer", "value": "x"}},
		},
		WorkflowTableHive:   {"seen": {Data: Dict{"columns": map[string]interface{}{"host": "string"}, "ttl_seconds": float64(60)}}},
		WorkflowLibraryHive: {"tpl": {Data: Dict{"kind": "template", "content": `{}`}}, "orphan-canvas": {Data: Dict{"kind": "canvas", "workflow": "ghost", "content": `{}`}}},
	}}
	codes := issueCodes(CheckWorkflowSyncConfig(cfg))
	require.ElementsMatch(t, []string{"record_invalid", "source_not_in_config", "connection_not_in_config", "table_not_in_config", "tests_missing"}, codes)

	// A shared connection on a host the policy does not list.
	cfg.Hives[WorkflowPolicyHive]["inv"].Data["http_hosts"] = []interface{}{"other.example.com"}
	require.Contains(t, issueCodes(CheckWorkflowSyncConfig(cfg)), "connection_host_not_allowed")

	// A launch needs manual starts.
	launch := `{"schema":1,"inputs":{"sid":"string"},"launch":[{"kind":"sensor","bindings":{"sid":"sid"}}],"steps":[{}]}`
	cfg2 := OrgConfig{Hives: orgSyncHives{
		WorkflowHive:       {"inv": {Data: Dict{"source": launch}}},
		WorkflowPolicyHive: {"inv": {Data: Dict{"sha256": WorkflowSourceSHA256([]byte(launch)), "dr_rules": []interface{}{"r"}}}},
	}}
	require.Equal(t, []string{"launch_not_allowed"}, issueCodes(CheckWorkflowSyncConfig(cfg2)))
}

func TestWorkflowSharedSyncOptIn(t *testing.T) {
	all := SyncAll()
	for _, h := range []string{WorkflowConnectionHive, WorkflowLibraryHive, WorkflowTableHive} {
		require.NotContains(t, KnownHives, h)
		require.False(t, all.SyncHives[h])
		require.True(t, isCASSyncHive(h), "%s is written as a compare-and-swap", h)
	}
	opts := WithWorkflowSharedSync(all, true, false, true)
	require.True(t, opts.SyncHives[WorkflowLibraryHive])
	require.False(t, opts.SyncHives[WorkflowConnectionHive])
	require.True(t, opts.SyncHives[WorkflowTableHive])
	require.False(t, all.SyncHives[WorkflowLibraryHive], "the original options are not changed")

	order := orderedSyncHiveNames(orgSyncHives{WorkflowPolicyHive: {}, WorkflowLibraryHive: {}, WorkflowHive: {}, WorkflowTableHive: {}, WorkflowConnectionHive: {}, "secret": {}})
	require.Equal(t, []string{"secret", WorkflowConnectionHive, WorkflowTableHive, WorkflowHive, WorkflowLibraryHive, WorkflowPolicyHive}, order, "what a policy uses is applied before the policy")
}

// The shared records round-trip through sync and a second push is a no-op.
func TestWorkflowSharedSyncRoundTrip(t *testing.T) {
	_, org := setupMock(t)
	cfg := OrgConfig{Version: OrgConfigLatestVersion, Hives: orgSyncHives{
		WorkflowConnectionHive: {"corp-jira": {Data: Dict{"host": "jira.example.com", "secret": "hive://secret/jira", "kind": "api_key", "header": "X-Api-Key"}, UsrMtd: UsrMtd{Enabled: true}}},
		WorkflowTableHive:      {"seen": {Data: Dict{"columns": map[string]interface{}{"host": "string"}, "ttl_seconds": float64(600)}, UsrMtd: UsrMtd{Enabled: true}}},
		WorkflowLibraryHive:    {"tpl": {Data: Dict{"kind": "template", "content": "{\"a\": 1}\n"}, UsrMtd: UsrMtd{Enabled: true}}},
	}}
	require.Empty(t, CheckWorkflowSyncConfig(cfg))
	opts := WithWorkflowSharedSync(SyncOptions{}, true, true, true)
	ops, err := org.SyncPush(cfg, opts)
	require.NoError(t, err)
	require.Len(t, ops, 3)
	fetched, err := org.SyncFetch(opts)
	require.NoError(t, err)
	require.Equal(t, "{\"a\": 1}\n", fetched.Hives[WorkflowLibraryHive]["tpl"].Data["content"])
	ops, err = org.SyncPush(fetched, opts)
	require.NoError(t, err)
	for _, op := range ops {
		require.False(t, op.IsAdded || op.IsRemoved, "%s changed on a second push", op.ElementName)
	}
}

func TestWorkflowPreflightGovernance(t *testing.T) {
	ms, org := setupMock(t)
	src := []byte(launchSource)
	digest := WorkflowSourceSHA256(src)
	require.NoError(t, org.WorkflowPutSource("inv", src, "", nil))
	pol := WorkflowPolicy{
		SHA256: digest, AllowManual: true, HTTPHosts: []string{"jira.example.com"},
		SharedConnections: map[string]string{"jira": "corp-jira"}, Tables: map[string]string{"seen": "read"},
		RequireTests: true, RequireReview: true,
	}
	require.NoError(t, org.WorkflowPutPolicy("inv", pol, "", nil))
	p, err := org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"connection_missing", "table_missing", "tests_missing"}, issueCodes(p.Issues))
	require.False(t, p.RecordsReady)
	require.True(t, p.Launch)
	require.True(t, p.RequireReview)

	require.NoError(t, org.WorkflowPutSharedConnection("corp-jira", WorkflowSharedConnection{WorkflowConnection: WorkflowConnection{Host: "jira.example.com", Secret: "hive://secret/j", Kind: "bearer"}}, "", nil))
	require.NoError(t, org.WorkflowPutTable("seen", WorkflowTable{Columns: map[string]string{"h": "string"}, TTLSeconds: 60}, "", &UsrMtd{Enabled: false}))
	require.NoError(t, org.WorkflowPutLibraryItem("inv", WorkflowLibraryItem{Kind: "tests", Workflow: "inv", Content: `{"version":1,"cases":[{"name":"c","inputs":{},"mocks":{},"expect":{"state":"completed"}}]}`}, "", nil))
	p, err = org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Equal(t, []string{"table_disabled"}, issueCodes(p.Issues))
	require.False(t, p.RecordsReady)

	tkey := WorkflowTableHive + "/" + testOID
	rec := ms.HiveStore[tkey]["seen"]
	rec.UsrMtd.Enabled = true
	ms.HiveStore[tkey]["seen"] = rec
	p, err = org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Empty(t, p.Issues)
	require.True(t, p.RecordsReady)

	// A connection on a host the policy no longer lists, and a paused policy.
	cur, err := org.WorkflowGetPolicy("inv")
	require.NoError(t, err)
	cur.Policy.HTTPHosts = []string{"other.example.com"}
	cur.Policy.Paused = true
	require.NoError(t, org.WorkflowPutPolicy("inv", cur.Policy, cur.ETag, nil))
	p, err = org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"paused", "connection_host_not_allowed"}, issueCodes(p.Issues))
	require.True(t, p.Paused)
	require.False(t, p.RecordsReady)
}

// A promotion copies every grant and limit as stored, changing only the
// digest; a policy with shared connections needs secret.get.
func TestWorkflowFleetKeepsGovernanceFields(t *testing.T) {
	o := newFleetTestOrg(t, 1)
	o.seed(t)
	cur, err := o.org.WorkflowGetPolicy("triage")
	require.NoError(t, err)
	gov := governedPolicy()
	gov.SHA256, gov.Identity, gov.DRRules = cur.Policy.SHA256, cur.Policy.Identity, cur.Policy.DRRules
	require.NoError(t, o.org.WorkflowPutPolicy("triage", gov, cur.ETag, nil))
	before, _ := o.record(WorkflowPolicyHive)

	fleet, err := NewWorkflowFleet(fleetRollout(WorkflowRolloutStage{Name: "all", Orgs: []string{o.org.GetOID()}}), fleetMap(o))
	require.NoError(t, err)
	res, err := fleet.Promote(context.Background(), "all", fleetExec)
	require.NoError(t, err)
	require.True(t, res.Complete())
	after, _ := o.record(WorkflowPolicyHive)
	require.Equal(t, WorkflowSourceSHA256([]byte(fleetV2)), after.Data["sha256"])
	delete(before.Data, "sha256")
	delete(after.Data, "sha256")
	require.Equal(t, before.Data, after.Data)

	require.True(t, workflowPolicyBindsSecret(Dict{"shared_connections": map[string]interface{}{"a": "b"}}))
}

func TestWorkflowInspectionRoutes(t *testing.T) {
	run := strings.Repeat("ab", 32)
	digest := strings.Repeat("c", 64)
	etag := strings.Repeat("e", 64)
	replies := map[string]string{
		"runs/" + run + "/inspect":   `{"run_id":"` + run + `","workflow":"inv","sha256":"` + digest + `","expires_at":"2026-12-14T10:00:00Z","fields":{"lookup.hostname":"web-1","lookup.ports.0":443,"input.sid":null,"lookup.ok":true}}`,
		"preview":                    `{"workflow":"inv","step":"lookup","sha256":"` + digest + `","fields":{"lookup.hostname":"web-1"}}`,
		"records/search":             `{"rows":[{"key":"web-1","value":{"seen":"2026-12-13T00:00:00Z"},"expires_at":"2026-12-14T00:00:00Z","etag":"` + etag + `"}],"cursor":"` + digest + `"}`,
		"records/change":             `{"changed":true}`,
		"runs/" + run + "/reconcile": `{"run_id":"` + run + `","state":"unknown","sha256":"` + digest + `"}`,
		"monitors":                   `{"alerts":[{"workflow":"inv","kind":"failure","at":"2026-12-13T10:00:00Z","run_id":"` + run + `","state":"open"}],"partial":false}`,
	}
	prefix := "/v1/workflows/" + testOID + "/"
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) {
		if c.Method != "POST" {
			return 405, `{"error":"bad_request"}`
		}
		body, ok := replies[strings.TrimPrefix(c.Path, prefix)]
		if !ok {
			return 404, `{"error":"not_found"}`
		}
		return 200, body
	})
	ctx := context.Background()
	r := require.New(t)

	ins, err := org.WorkflowInspectRun(ctx, run)
	r.NoError(err)
	r.Equal("web-1", ins.Fields["lookup.hostname"])
	r.Equal(json.Number("443"), ins.Fields["lookup.ports.0"])
	r.Nil(ins.Fields["input.sid"])
	r.Equal(2026, ins.ExpiresAt.Year())
	formatted := fmt.Sprintf("%v %+v %#v %s", ins.Fields, ins.Fields, ins.Fields, ins.Fields)
	r.NotContains(formatted, "web-1", "formatting never prints a value")
	r.Len(ins.Fields.Paths(), 4)

	pv, err := org.WorkflowPreviewRead(ctx, WorkflowPreviewRequest{Workflow: "inv", SHA256: digest, Step: "lookup", Inputs: map[string]any{"sid": "s-1"}, Environment: WorkflowEnvironmentTest})
	r.NoError(err)
	r.Equal("web-1", pv.Fields["lookup.hostname"])

	page, err := org.WorkflowSearchRecords(ctx, WorkflowSearchRecordsRequest{Table: "seen"})
	r.NoError(err)
	r.Equal(digest, page.Cursor)
	r.Equal(etag, page.Rows[0].ETag)
	r.NotContains(fmt.Sprintf("%v", page.Rows[0]), "2026-12-13T00:00:00Z")

	changed, err := org.WorkflowChangeRecord(ctx, WorkflowChangeRecordRequest{Table: "seen", Key: "web-1", Action: WorkflowRecordPut, Value: map[string]any{"seen": "2026-12-13T00:00:00Z"}})
	r.NoError(err)
	r.True(changed)
	_, err = org.WorkflowChangeRecord(ctx, WorkflowChangeRecordRequest{Table: "seen", Key: "web-1", Action: WorkflowRecordDelete, ETag: etag})
	r.NoError(err)

	rc, err := org.WorkflowReconcileRun(ctx, run, WorkflowReconcileRequest{ExpectedSeq: 7, Outcome: WorkflowReconcileNotApplied})
	r.NoError(err)
	r.Equal("unknown", rc.State)

	mon, err := org.WorkflowListMonitors(ctx, "inv")
	r.NoError(err)
	r.Equal("failure", mon.Alerts[0].Kind)

	calls := f.recorded()
	r.Len(calls, 7)
	r.JSONEq(`{}`, calls[0].RawBody)
	r.JSONEq(`{"workflow":"inv","sha256":"`+digest+`","step":"lookup","inputs":{"sid":"s-1"},"environment":"test"}`, calls[1].RawBody)
	r.JSONEq(`{"table":"seen"}`, calls[2].RawBody)
	r.JSONEq(`{"table":"seen","key":"web-1","action":"put","value":{"seen":"2026-12-13T00:00:00Z"}}`, calls[3].RawBody)
	r.JSONEq(`{"table":"seen","key":"web-1","action":"delete","etag":"`+etag+`"}`, calls[4].RawBody)
	r.JSONEq(`{"expected_seq":"7","outcome":"not_applied"}`, calls[5].RawBody)
	r.JSONEq(`{"workflow":"inv"}`, calls[6].RawBody)
}

// Requests the API would refuse are refused before anything is sent.
func TestWorkflowInspectionRoutesRefuseBadRequests(t *testing.T) {
	f, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) { return 200, `{}` })
	ctx := context.Background()
	digest := strings.Repeat("c", 64)
	for name, call := range map[string]func() error{
		"inspect legacy id": func() error { _, err := org.WorkflowInspectRun(ctx, "r-1"); return err },
		"inspect upper":     func() error { _, err := org.WorkflowInspectRun(ctx, strings.Repeat("A", 64)); return err },
		"preview env": func() error {
			_, err := org.WorkflowPreviewRead(ctx, WorkflowPreviewRequest{Workflow: "inv", SHA256: digest, Step: "a", Environment: "prod"})
			return err
		},
		"preview digest": func() error {
			_, err := org.WorkflowPreviewRead(ctx, WorkflowPreviewRequest{Workflow: "inv", SHA256: "x", Step: "a", Environment: "live"})
			return err
		},
		"search cursor": func() error {
			_, err := org.WorkflowSearchRecords(ctx, WorkflowSearchRecordsRequest{Table: "t", Cursor: "next"})
			return err
		},
		"search table": func() error {
			_, err := org.WorkflowSearchRecords(ctx, WorkflowSearchRecordsRequest{Table: "shared.t"})
			return err
		},
		"delete no etag": func() error {
			_, err := org.WorkflowChangeRecord(ctx, WorkflowChangeRecordRequest{Table: "t", Key: "k", Action: "delete"})
			return err
		},
		"put no value": func() error {
			_, err := org.WorkflowChangeRecord(ctx, WorkflowChangeRecordRequest{Table: "t", Key: "k", Action: "put"})
			return err
		},
		"long key": func() error {
			_, err := org.WorkflowChangeRecord(ctx, WorkflowChangeRecordRequest{Table: "t", Key: strings.Repeat("k", 513), Action: "put", Value: map[string]any{}})
			return err
		},
		"control key": func() error {
			_, err := org.WorkflowChangeRecord(ctx, WorkflowChangeRecordRequest{Table: "t", Key: "a\nb", Action: "put", Value: map[string]any{}})
			return err
		},
		"action": func() error {
			_, err := org.WorkflowChangeRecord(ctx, WorkflowChangeRecordRequest{Table: "t", Key: "k", Action: "upsert"})
			return err
		},
		"reconcile outcome": func() error {
			_, err := org.WorkflowReconcileRun(ctx, digest, WorkflowReconcileRequest{ExpectedSeq: 1, Outcome: "maybe"})
			return err
		},
		"reconcile seq": func() error {
			_, err := org.WorkflowReconcileRun(ctx, digest, WorkflowReconcileRequest{Outcome: "applied"})
			return err
		},
		"monitors name": func() error { _, err := org.WorkflowListMonitors(ctx, "Inv"); return err },
	} {
		err := call()
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
		require.False(t, IsWorkflowOutcomeUnknown(err), name)
	}
	require.Empty(t, f.recorded())
}

// Answers that break the contract are refused, and their values never
// reach an error.
func TestWorkflowInspectionRoutesRefuseBadAnswers(t *testing.T) {
	run := strings.Repeat("ab", 32)
	digest := strings.Repeat("c", 64)
	var reply string
	_, org := setupWorkflowsAPI(t, func(c workflowCall) (int, string) { return 200, reply })
	ctx := context.Background()
	for name, tc := range map[string]struct {
		reply string
		call  func() error
	}{
		"nested field": {`{"run_id":"` + run + `","workflow":"inv","sha256":"` + digest + `","expires_at":"2026-12-14T10:00:00Z","fields":{"a.b":{"pw":"leak-me"}}}`, func() error { _, err := org.WorkflowInspectRun(ctx, run); return err }},
		"array field":  {`{"run_id":"` + run + `","workflow":"inv","sha256":"` + digest + `","expires_at":"2026-12-14T10:00:00Z","fields":{"a.b":["leak-me"]}}`, func() error { _, err := org.WorkflowInspectRun(ctx, run); return err }},
		"bad path":     {`{"run_id":"` + run + `","workflow":"inv","sha256":"` + digest + `","expires_at":"2026-12-14T10:00:00Z","fields":{"a":"leak-me"}}`, func() error { _, err := org.WorkflowInspectRun(ctx, run); return err }},
		"other run":    {`{"run_id":"` + digest + `","workflow":"inv","sha256":"` + digest + `","expires_at":"2026-12-14T10:00:00Z","fields":{}}`, func() error { _, err := org.WorkflowInspectRun(ctx, run); return err }},
		"bad expiry":   {`{"run_id":"` + run + `","workflow":"inv","sha256":"` + digest + `","expires_at":"soon","fields":{}}`, func() error { _, err := org.WorkflowInspectRun(ctx, run); return err }},
		"preview other step": {`{"workflow":"inv","step":"lookup","sha256":"` + digest + `","fields":{"other.x":"leak-me"}}`, func() error {
			_, err := org.WorkflowPreviewRead(ctx, WorkflowPreviewRequest{Workflow: "inv", SHA256: digest, Step: "lookup", Environment: "live"})
			return err
		}},
		"preview digest": {`{"workflow":"inv","step":"lookup","sha256":"` + run + `","fields":{}}`, func() error {
			_, err := org.WorkflowPreviewRead(ctx, WorkflowPreviewRequest{Workflow: "inv", SHA256: digest, Step: "lookup", Environment: "live"})
			return err
		}},
		"no changed": {`{}`, func() error {
			_, err := org.WorkflowChangeRecord(ctx, WorkflowChangeRecordRequest{Table: "t", Key: "k", Action: "put", Value: map[string]any{}})
			return err
		}},
		"bad row etag": {`{"rows":[{"key":"k","value":{"v":"leak-me"},"expires_at":"x","etag":"nope"}]}`, func() error {
			_, err := org.WorkflowSearchRecords(ctx, WorkflowSearchRecordsRequest{Table: "t"})
			return err
		}},
		"other workflow": {`{"alerts":[{"workflow":"other","kind":"failure","at":"x","state":"open"}],"partial":false}`, func() error { _, err := org.WorkflowListMonitors(ctx, "inv"); return err }},
	} {
		reply = tc.reply
		err := tc.call()
		require.Error(t, err, name)
		require.NotContains(t, err.Error(), "leak-me", name)
	}
}

func TestWorkflowRunPromptAndUsage(t *testing.T) {
	var run WorkflowRun
	require.NoError(t, json.Unmarshal([]byte(`{"run_id":"r","state":"waiting","prompt":{"question":"Isolate?","fields":{"lookup.hostname":"web-1"},"assignees":["soc"],"deadline":"2026-12-14T10:00:00Z"},"usage":{"cost_usd":0.12,"input_tokens":1000,"output_tokens":200}}`), &run))
	require.Equal(t, "Isolate?", run.Prompt.Question)
	require.Equal(t, "web-1", run.Prompt.Fields["lookup.hostname"])
	require.Equal(t, int64(200), run.Usage.OutputTokens)
	require.NotContains(t, fmt.Sprintf("%+v", *run.Prompt), "web-1")
	require.Error(t, json.Unmarshal([]byte(`{"prompt":{"question":"q","fields":{"a.b":{"x":1}}}}`), &run), "prompt fields are scalars")

	var old WorkflowRun
	require.NoError(t, json.Unmarshal([]byte(`{"run_id":"r","state":"running"}`), &old))
	require.Nil(t, old.Prompt)
	require.Nil(t, old.Usage)

	cat := &WorkflowCatalog{Capabilities: []string{WorkflowCapabilityInspection, WorkflowCapabilityTeamLibrary}}
	require.True(t, cat.HasCapability(WorkflowCapabilityInspection))
	require.False(t, cat.HasCapability(WorkflowCapabilityPreviewRead))
}
