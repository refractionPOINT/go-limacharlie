package limacharlie

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

func TestWorkflowPolicyParity(t *testing.T) {
	policy := func(extra string) []byte {
		return []byte(fmt.Sprintf(`{"version":3,"package_sha256":%q,"profile":"default","profile_sha256":%q,%s}`, oldArtifact, newArtifact, extra))
	}
	for _, fields := range []string{
		`"identity":"hive://secret/key","max_active":1000,"owner":"ops","operations":["sensor.get@2"]`,
		`"inspect_seconds":60,"inspect_fields":["input.items.0.state"],"capture":{"fields":["input.value"],"retention_seconds":60,"required":false}`,
		`"http_hosts":["example.test"],"connections":{"conn":{"host":"example.test","kind":"bearer","header":"","secret":"hive://secret/key"}}`,
		`"extensions":["Case/Set.status"],"ai_agents":["agent"],"limits":{"ai_tokens":1},"private_actions":["isolate"]`,
		`"monitor":{"failures":false,"slow_seconds":1},"require_review":false,"max_starts_per_hour":10000`,
	} {
		raw := policy(fields)
		p, e := ParseWorkflowPolicy(raw, testOID)
		require.NoError(t, e, fields)
		b, e := json.Marshal(p)
		require.NoError(t, e)
		require.JSONEq(t, string(raw), string(b))
	}
	for _, fields := range []string{
		`"identity":"hive://secret/*"`, `"max_active":0`, `"owner":""`, `"owner":" x"`, `"operations":["a","a"]`, `"operations":["a@01"]`, `"activity_classes":["X"]`,
		`"monitor":{"failures":false}`, `"monitor":{"failures":true,"volume_per_hour":0}`, `"inspect_seconds":60`, `"inspect_fields":[]`,
		`"capture":{"fields":["input.password"],"retention_seconds":60,"required":false}`,
		`"capture":{"fields":["input.value","input.value"],"retention_seconds":60,"required":true}`,
		`"inspect_fields":["input.token"],"inspect_seconds":60`, `"inspect_fields":["input.00"],"inspect_seconds":60`,
		`"shared_connections":{"a":"A"}`, `"tables":{"foo":"admin"}`, `"dr_rules":["*"]`, `"http_hosts":["a.0xff"]`,
		`"extensions":["bad"]`, `"extensions":["a/b","a/b"]`, `"private_actions":[]`, `"ai_agents":["a"]`, `"max_starts_per_hour":1000001`,
		`"http_hosts":["example.test"],"connections":{"conn":{"host":"example.test","kind":"bearer","secret":"hive://secret/key"}},"shared_connections":{"conn":"other"}`,
	} {
		_, e := ParseWorkflowPolicy(policy(fields), testOID)
		require.Error(t, e, fields)
	}
	for _, name := range []string{"*", "..", ".", "a\\b", "a\u2003b", "$x", "[a]", "%2F", strings.Repeat("é", 129)} {
		require.Error(t, workflowSecretRef("test", workflowSecretPrefix+name))
	}
	c := WorkflowSharedConnection{WorkflowConnection: WorkflowConnection{Host: "example.test", Secret: "hive://secret/key", Kind: "api_key", Header: strings.Repeat("a", 128)}}
	require.NoError(t, ValidateWorkflowSharedConnection(c))
	for _, header := range []string{"Host", "Transfer-Encoding", strings.Repeat("a", 129)} {
		c.Header = header
		require.Error(t, ValidateWorkflowSharedConnection(c))
	}
	c.Kind = "oauth2"
	c.Header = ""
	c.TokenURL = "https://example.test/issue#"
	require.Error(t, ValidateWorkflowSharedConnection(c))
	c.TokenURL = "https://example.test/issue"
	require.NoError(t, ValidateWorkflowSharedConnection(c))
	c.TestSecret = c.Secret
	require.Error(t, ValidateWorkflowSharedConnection(c))
}

//go:embed tests/workflow/capture_fields.json
var workflowCaptureCases []byte

// The case file is the service's own, unchanged: what it says of a field, ParseWorkflowPolicy says too.
func TestWorkflowPolicyCaptureFields(t *testing.T) {
	var lists struct {
		Accepted []string `json:"accepted"`
		Refused  []string `json:"refused"`
	}
	require.NoError(t, json.Unmarshal(workflowCaptureCases, &lists))
	require.NotEmpty(t, lists.Accepted)
	require.NotEmpty(t, lists.Refused)
	parse := func(fields ...string) error {
		raw, err := json.Marshal(Dict{"version": 3, "package_sha256": oldArtifact, "profile": "default", "profile_sha256": newArtifact,
			"capture": Dict{"fields": fields, "retention_seconds": 60, "required": false}})
		require.NoError(t, err)
		p, err := ParseWorkflowPolicy(raw, testOID)
		if err == nil {
			require.Equal(t, fields, p.Capture.Fields)
		}
		return err
	}
	require.NoError(t, parse(lists.Accepted...))
	for _, field := range lists.Accepted {
		require.NoError(t, parse(field), field)
		require.Error(t, parse(field, field), "%s twice", field)
	}
	for _, field := range lists.Refused {
		require.Error(t, parse(field), field)
		require.Error(t, parse("input.name", field), field)
	}
	require.Error(t, parse())
	many := make([]string, 257)
	for i := range many {
		many[i] = fmt.Sprintf("input.f%d", i)
	}
	require.NoError(t, parse(many[:256]...))
	require.Error(t, parse(many...))
}

//go:embed tests/workflow/withheld_fields.json
var workflowWithheldCases []byte

func TestWorkflowCredentialNames(t *testing.T) {
	var cases struct {
		Names struct{ Withheld, Kept []string } `json:"names"`
	}
	require.NoError(t, json.Unmarshal(workflowWithheldCases, &cases))
	require.NotEmpty(t, cases.Names.Withheld)
	require.NotEmpty(t, cases.Names.Kept)
	for _, name := range cases.Names.Withheld {
		require.True(t, workflowCredentialName(name), name)
	}
	for _, name := range cases.Names.Kept {
		require.False(t, workflowCredentialName(name), name)
	}
	for path, ok := range map[string]bool{
		"input.headers": true, "read.body.0.id": true, "input.token.id": true, "input.session_id": true, "input.next_page_token": true,
		"input.token": false, "input.items.0.api_key": false, "input.tokens.0": false, "input.tokens.0.1": false, "input.01": false,
		"0.name": false, "input": false, "input.webUrl": false,
	} {
		require.Equal(t, ok, workflowSelector(path), path)
	}
}

func TestWorkflowPolicyControls(t *testing.T) {
	parse := func(fields string) (wf.Policy, error) {
		return ParseWorkflowPolicy([]byte(fmt.Sprintf(`{"version":3,"package_sha256":%q,"profile":"default","profile_sha256":%q%s}`, oldArtifact, newArtifact, fields)), testOID)
	}
	for fields, ok := range map[string]bool{
		// Any one of these turns a monitor on. A channel alone, or a false, does not.
		`,"monitor":{"approvals":true}`:                  true,
		`,"monitor":{"failures":true}`:                   true,
		`,"monitor":{"failures":false,"approvals":true}`: true,
		`,"monitor":{"silence_seconds":300}`:             true,
		`,"monitor":{"silence_seconds":299}`:             false,
		`,"monitor":{"slow_seconds":86400}`:              true,
		`,"monitor":{"slow_seconds":86401}`:              false,
		`,"monitor":{"volume_per_hour":1000000}`:         true,
		`,"monitor":{"volume_per_hour":1000001}`:         false,
		`,"monitor":{"backlog_runs":1000000}`:            true,
		`,"monitor":{"backlog_runs":0}`:                  false,
		`,"monitor":{"queue_depth":1}`:                   true,
		`,"monitor":{"queue_depth":1000001}`:             false,
		`,"monitor":{"lag_seconds":10}`:                  true,
		`,"monitor":{"lag_seconds":9}`:                   false,
		`,"monitor":{}`:                                  false,
		`,"monitor":{"approvals":false}`:                 false,
		`,"monitor":{"channel":"soc"}`:                   false,
		`,"monitor":{"approvals":true,"channel":"soc"}`:  true,
		`,"monitor":{"approvals":true,"channel":"S"}`:    false,

		`,"monitor":{"questions":["ask-analyst"],"channel":"soc"}`:                                                             true,
		`,"monitor":{"questions":[]}`:                                                                                          false,
		`,"monitor":{"approval_channel":"leads"}`:                                                                              false,
		`,"monitor":{"approvals":true,"approval_channel":"leads","approval_reminders_seconds":[600,3600]}`:                     true,
		`,"monitor":{"approvals":true,"approval_reminders_seconds":[3600,600]}`:                                                false,
		`,"monitor":{"approvals":true,"approval_escalation":{"after_seconds":3600,"channel":"leads","approvers":["key:k-1"]}}`: false,
		`,"approvers":["ana@provider.example"],"monitor":{"approvals":true,"approval_escalation":{"after_seconds":3600,"channel":"leads","approvers":["key:k-1"]}}`: true,
		`,"monitor":{"approvals":true,"approval_escalation":{"after_seconds":3600}}`:                                                                                false,
		`,"approvers":["ana@provider.example","key:k-1"]`:                                                                                                           true,
		`,"approvers":["ana"]`: false,
		`,"approvers":[]`:      false,

		`,"ai_agents":["Triage 1"],"limits":{"ai_tokens":200000}`:                true,
		`,"ai_agents":["Triage 1"]`:                                              false,
		`,"ai_agents":["a/b"],"limits":{"ai_tokens":200000}`:                     false,
		`,"ai_agents":[],"limits":{"ai_tokens":200000}`:                          false,
		`,"ai_agents":["triage"],"ai_max_steps":1,"limits":{"ai_tokens":200000}`: false,
		`,"ai_agents":["triage"],"ai_max_steps":1,"ai_max_budget_usd":1`:         false,
		`,"ai_max_steps":1,"ai_max_budget_usd":1,"limits":{"ai_tokens":200000}`:  false,

		`,"max_active":50000`:            true,
		`,"max_active":50001`:            false,
		`,"max_starts_per_hour":1000000`: true,
		`,"max_starts_per_hour":1000001`: false,

		`,"inspect_seconds":60,"inspect_step_values":true`:                                 true,
		`,"inspect_seconds":60,"inspect_step_values":false`:                                false,
		`,"inspect_seconds":60,"inspect_step_values":true,"inspect_fields":["input.name"]`: true,
		`,"inspect_seconds":60,"inspect_step_values":true,"inspect_fields":[]`:             false,
		`,"inspect_step_values":true,"inspect_fields":["input.name"]`:                      false,
		`,"inspect_seconds":60,"inspect_fields":["create.json.webUrl"]`:                    false,

		`,"max_start_delay_seconds":1`:     true,
		`,"max_start_delay_seconds":21600`: true,
		`,"max_start_delay_seconds":21601`: false,
		`,"max_start_delay_seconds":-1`:    false,
		`,"max_start_delay_seconds":1.5`:   false,
		`,"max_start_delay_seconds":null`:  false,
		`,"max_start_delay_seconds":"0"`:   false,
	} {
		_, err := parse(fields)
		require.Equal(t, ok, err == nil, fields)
	}

	// 0 is never late. Absent is the service's default. Neither may turn into the other.
	never, err := parse(`,"max_start_delay_seconds":0`)
	require.NoError(t, err)
	require.NotNil(t, never.MaxStartDelaySeconds)
	require.Zero(t, *never.MaxStartDelaySeconds)
	raw, err := json.Marshal(never)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"max_start_delay_seconds":0`)
	absent, err := parse("")
	require.NoError(t, err)
	require.Nil(t, absent.MaxStartDelaySeconds)
	raw, err = json.Marshal(absent)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "max_start_delay_seconds")
}

//go:embed tests/workflow/policy_settings.json
var workflowSettingCases []byte

// policy_settings.json is the same file in the Python SDK, and the service
// gives the same answers to it.
func TestWorkflowPolicySettingsWithoutEffect(t *testing.T) {
	require.Equal(t, "24e99ad659c5f1d341e199207a355c67b8f9befd9869d1e7a88de4cc3d3774eb", wf.Hash(workflowSettingCases), "a change belongs in the other copy too")
	var cases struct {
		Accepted, Refused []struct {
			Name, Says string
			Policy     Dict
		}
	}
	require.NoError(t, json.Unmarshal(workflowSettingCases, &cases))
	require.Len(t, cases.Accepted, 17)
	require.Len(t, cases.Refused, 52)
	parse := func(policy Dict) error {
		policy["version"], policy["package_sha256"], policy["profile"], policy["profile_sha256"] = 3, oldArtifact, "default", newArtifact
		raw, err := json.Marshal(policy)
		require.NoError(t, err)
		_, err = ParseWorkflowPolicy(raw, testOID)
		return err
	}
	for _, c := range cases.Accepted {
		require.NoError(t, parse(c.Policy), c.Name)
	}
	for _, c := range cases.Refused {
		err := parse(c.Policy)
		require.ErrorIs(t, err, ErrWorkflowRequest, c.Name)
		require.ErrorContains(t, err, c.Says, c.Name)
	}
}

// A record from before a rule can still be read, and is refused when it is written.
func TestWorkflowPolicyOfBeforeARuleIsReadable(t *testing.T) {
	stored := Dict{"version": 3, "package_sha256": oldArtifact, "profile": "default", "profile_sha256": newArtifact,
		"ai_agents": []string{"triage"}, "ai_max_steps": 1, "ai_max_budget_usd": 1, "monitor": Dict{"failures": true, "approval_channel": "leads"}}
	org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
		return workflowResponse(200, Dict{"data": stored, "sys_mtd": readSysMtd("etag-1", "v1"), "usr_mtd": Dict{"enabled": true}})
	})
	got, err := org.WorkflowGetPolicy("contain")
	require.NoError(t, err)
	require.Equal(t, "leads", got.Data.Monitor.ApprovalChannel)
	raw, err := json.Marshal(stored)
	require.NoError(t, err)
	_, err = ParseWorkflowPolicy(raw, testOID)
	require.ErrorContains(t, err, "monitor.approval_channel needs")
}

// Reading a connection record and writing it back keeps every field of it.
func TestWorkflowSharedConnectionRoundTrip(t *testing.T) {
	stored := Dict{"host": "example.test", "kind": "oauth2", "secret": "hive://secret/key",
		"token_url": "https://example.test/token", "test_secret": "hive://secret/test-key",
		"scope": "https://example.test/.default", "token_params": Dict{"audience": "api"}, "client_auth": "basic"}
	var written url.Values
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return workflowResponse(200, Dict{"data": stored, "sys_mtd": readSysMtd("etag-1", ""), "usr_mtd": Dict{"enabled": true}})
		}
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		written, err = url.ParseQuery(string(raw))
		require.NoError(t, err)
		return workflowResponse(200, Dict{"guid": testOID, "name": "conn", "hive": Dict{"name": WorkflowConnectionHive, "partition": testOID}})
	})
	record, err := org.WorkflowGetSharedConnection("conn")
	require.NoError(t, err)
	record.Data.Secret = "hive://secret/new-key"
	require.NoError(t, org.WorkflowPutSharedConnection("conn", record.Data, record.ETag, nil))
	stored["secret"] = "hive://secret/new-key"
	want, err := json.Marshal(stored)
	require.NoError(t, err)
	require.JSONEq(t, string(want), written.Get("data"))
	require.Equal(t, "etag-1", written.Get("etag"))
}

// What the token service of a connection is asked for: the same rules as those of the service.
func TestWorkflowConnectionTokenRequest(t *testing.T) {
	many := map[string]string{}
	for i := range 9 {
		many[fmt.Sprintf("p%d", i)] = "x"
	}
	oauth := func(change func(*WorkflowSharedConnection)) WorkflowSharedConnection {
		c := WorkflowSharedConnection{WorkflowConnection: WorkflowConnection{Host: "example.test", Secret: "hive://secret/key", Kind: "oauth2", TokenURL: "https://example.test/token"}}
		change(&c)
		return c
	}
	for name, change := range map[string]func(*WorkflowSharedConnection){
		"nothing": func(*WorkflowSharedConnection) {},
		"all": func(c *WorkflowSharedConnection) {
			c.Scope, c.ClientAuth = "https://example.test/.default", WorkflowClientAuthBasic
			c.TokenParams = map[string]string{"audience": "https://example.test", "resource": strings.Repeat("r", 1024)}
		},
		"body":        func(c *WorkflowSharedConnection) { c.ClientAuth = WorkflowClientAuthBody },
		"private key": func(c *WorkflowSharedConnection) { c.ClientAuth = WorkflowClientAuthPrivateKey },
	} {
		require.NoError(t, ValidateWorkflowSharedConnection(oauth(change)), name)
	}
	param := func(name, value string) func(*WorkflowSharedConnection) {
		return func(c *WorkflowSharedConnection) { c.TokenParams = map[string]string{name: value} }
	}
	for name, change := range map[string]func(*WorkflowSharedConnection){
		"scope":        func(c *WorkflowSharedConnection) { c.Scope = strings.Repeat("s", 1025) },
		"scope line":   func(c *WorkflowSharedConnection) { c.Scope = "a\nb" },
		"client_auth":  func(c *WorkflowSharedConnection) { c.ClientAuth = "post" },
		"nine":         func(c *WorkflowSharedConnection) { c.TokenParams = many },
		"name":         param("1st", "x"),
		"own field":    param("Grant-Type", "password"),
		"credential":   param("Client_Secret", "x"),
		"a credential": param("my.api-key", "x"),
		"empty":        param("audience", ""),
		"control":      param("audience", "a\x7f"),
		"not UTF-8":    param("audience", "a\xff"),
	} {
		require.Error(t, ValidateWorkflowSharedConnection(oauth(change)), name)
	}
	for name, change := range map[string]func(*WorkflowSharedConnection){
		"scope":        func(c *WorkflowSharedConnection) { c.Scope = "read" },
		"token_params": param("audience", "x"),
		"client_auth":  func(c *WorkflowSharedConnection) { c.ClientAuth = "body" },
		"private key":  func(c *WorkflowSharedConnection) { c.ClientAuth = WorkflowClientAuthPrivateKey },
	} {
		require.Error(t, ValidateWorkflowSharedConnection(oauth(func(c *WorkflowSharedConnection) {
			c.Kind, c.TokenURL = "bearer", ""
			change(c)
		})), name)
	}
}

func TestWorkflowSharedParity(t *testing.T) {
	for _, content := range []string{`{"layout":[null]}`, `{"steps":[],"schema":1}`} {
		require.Error(t, ValidateWorkflowLibraryItem("item", WorkflowLibraryItem{Kind: "template", Content: content}))
	}
	require.Error(t, ValidateWorkflowLibraryItem("item", WorkflowLibraryItem{Kind: "tests", Workflow: "item", Content: fmt.Sprintf(`{"Version":2,"artifact_sha256":%q,"suite_sha256":%q}`, oldArtifact, newArtifact)}))
	require.Error(t, ValidateWorkflowLibraryItem("item", WorkflowLibraryItem{Kind: "canvas", Workflow: "other", Content: "{}"}))
	var c WorkflowSharedConnection
	for _, raw := range []string{`{"Header":""}`, `{"header":null}`, `{"teſt_secret":"hive://secret/key"}`} {
		require.Error(t, workflowStrictDecode([]byte(raw), &c))
	}
	ttl := uint64(60)
	table := WorkflowTable{Columns: map[string]string{"n": "number", "summary": "string", "id": "run"}, TtlSeconds: &ttl}
	row := map[string]any{"n": json.Number("0.5"), "summary": "ordinary", "id": oldArtifact}
	require.NoError(t, ValidateWorkflowTableRow(table, row))
	// Any column may be absent; an unknown one or a null is refused.
	delete(row, "id")
	require.NoError(t, ValidateWorkflowTableRow(table, row))
	row["other"] = "x"
	require.Error(t, ValidateWorkflowTableRow(table, row))
	delete(row, "other")
	require.NoError(t, ValidateWorkflowTableRow(table, map[string]any{}))
	require.Error(t, ValidateWorkflowTableRow(table, nil))
	require.Error(t, ValidateWorkflowTableRow(table, map[string]any{"n": nil}))
	row["id"] = "xyz"
	require.Error(t, ValidateWorkflowTableRow(table, row))
	row["id"] = oldArtifact
	for _, v := range []any{math.Inf(1), uint64(1) << 53, json.Number("1e-999"), true} {
		row["n"] = v
		require.Error(t, ValidateWorkflowTableRow(table, row))
	}
	row["n"] = 1
	// A string holds any text, up to the size limit of the whole row.
	for v, ok := range map[string]bool{
		"line one\nhttps://x.example/?token=1 password: hunter2": true,
		strings.Repeat("x", 4000):                                true,
		strings.Repeat("x", 8192):                                false,
		"bad \xff text":                                          false,
	} {
		row["summary"] = v
		require.Equal(t, ok, ValidateWorkflowTableRow(table, row) == nil, "%.40q", v)
	}
}

func TestWorkflowMutationSuccessEcho(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		revision, state string
		ok              bool
	}{{"7", "correct", false}, {"8", "wrong", false}, {"8", "correct", true}, {"8", "1bad", false}} {
		var response any
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, response) })
		state := func(good string) string {
			if tc.state == "correct" {
				return good
			}
			return tc.state
		}
		response = wf.Capture{EvidenceID: oldArtifact, RunID: newArtifact, ArtifactSHA256: oldArtifact, ExpiresAtMS: 1, Revision: tc.revision, State: state("deleted")}
		_, e := org.WorkflowDeleteEvidence(ctx, wf.DeleteEvidenceRequest{EvidenceID: oldArtifact, ExpectedRevision: "7", IdempotencyKey: "delete"})
		require.Equal(t, tc.ok, e == nil)
		require.Equal(t, !tc.ok, IsWorkflowOutcomeUnknown(e))
		response = wf.ReadSession{SessionID: oldArtifact, Workflow: "triage", ReleaseSHA256: newArtifact, ArtifactSHA256: oldArtifact, ExpiresAtMS: 1, Revision: tc.revision, State: state("closed")}
		_, e = org.WorkflowCloseReadSession(ctx, wf.CloseReadSessionRequest{SessionID: oldArtifact, ExpectedRevision: "7", IdempotencyKey: "close"})
		require.Equal(t, tc.ok, e == nil)
		require.Equal(t, !tc.ok, IsWorkflowOutcomeUnknown(e))
		r := wf.ReviewTarget{Workflow: "triage", Author: "apikey:writer", Reviewer: "user:reviewer", PackageSHA256: oldArtifact, ReleaseSHA256: newArtifact, ProofSHA256: oldArtifact, Review: state("approved")}
		r.Revision = tc.revision
		response = r
		_, e = org.WorkflowAddReview(ctx, wf.AddReviewRequest{ReleaseSHA256: r.ReleaseSHA256, ProofSHA256: r.ProofSHA256, ExpectedRevision: "7", IdempotencyKey: "review", Decision: "approve"})
		require.Equal(t, tc.ok, e == nil)
		require.Equal(t, !tc.ok, IsWorkflowOutcomeUnknown(e))
	}
	for _, field := range []string{"disposition", "reason", "state"} {
		require.False(t, workflowEcho(nil, wf.Object{field: "1bad"}))
	}
}

// A denial and a revocation take effect whatever revision they name, so the one that they made can
// be any: with 3 stored and 5 named, it is 4. What lets something happen makes the next one.
func TestWorkflowStopWithAnOldRevision(t *testing.T) {
	for _, tc := range []struct {
		revision       string
		stop, approval bool
	}{{"0", false, false}, {"04", false, false}, {"4", true, false}, {"5", true, false}, {"6", true, true}, {"7", true, false}, {"12", true, false}} {
		var response any
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, response) })
		for decision, review := range map[string]string{"approve": "approved", "deny": "denied", "revoke": "revoked"} {
			response = wf.ReviewTarget{Workflow: "triage", Author: "apikey:writer", Reviewer: "user:reviewer", PackageSHA256: oldArtifact, ReleaseSHA256: newArtifact, ProofSHA256: oldArtifact, Review: review, Revision: tc.revision}
			_, e := org.WorkflowAddReview(t.Context(), wf.AddReviewRequest{ReleaseSHA256: newArtifact, ProofSHA256: oldArtifact, ExpectedRevision: "5", IdempotencyKey: "review", Decision: decision})
			ok := tc.stop
			if decision == "approve" {
				ok = tc.approval
			}
			require.Equal(t, ok, e == nil, "%s to %s: %v", decision, tc.revision, e)
			require.Equal(t, !ok, IsWorkflowOutcomeUnknown(e))
		}
		// The rest of the answer still has to be that of this stop.
		for _, other := range []wf.ReviewTarget{{ReleaseSHA256: newArtifact, Review: "approved"}, {ReleaseSHA256: newArtifact, Review: "revoked"}, {ReleaseSHA256: oldArtifact, Review: "denied"}} {
			response = wf.ReviewTarget{Workflow: "triage", Author: "apikey:writer", Reviewer: "user:reviewer", PackageSHA256: oldArtifact, ReleaseSHA256: other.ReleaseSHA256, ProofSHA256: oldArtifact, Review: other.Review, Revision: tc.revision}
			_, e := org.WorkflowAddReview(t.Context(), wf.AddReviewRequest{ReleaseSHA256: newArtifact, ProofSHA256: oldArtifact, ExpectedRevision: "5", IdempotencyKey: "review", Decision: "deny"})
			require.True(t, IsWorkflowOutcomeUnknown(e), "%s of %s: %v", other.Review, other.ReleaseSHA256, e)
		}
		response = wf.Fence{RevocationID: oldArtifact, Generation: tc.revision, Denied: true}
		_, e := org.WorkflowRevoke(t.Context(), wf.RevokeRequest{Selector: "workflow", Value: "triage", Reason: "stop", ExpectedGeneration: "5", IdempotencyKey: "revoke"})
		require.Equal(t, tc.stop, e == nil, "revoke to %s: %v", tc.revision, e)
		response = wf.Fence{RevocationID: oldArtifact, Generation: tc.revision}
		_, e = org.WorkflowRevoke(t.Context(), wf.RevokeRequest{Selector: "workflow", Value: "triage", Reason: "stop", ExpectedGeneration: "5", IdempotencyKey: "revoke"})
		require.True(t, IsWorkflowOutcomeUnknown(e), "revoke without a denial: %v", e)
		_, e = org.WorkflowClearRevocation(t.Context(), wf.ClearRevocationRequest{RevocationID: oldArtifact, Reason: "go", ExpectedGeneration: "5", IdempotencyKey: "clear"})
		require.Equal(t, tc.approval, e == nil, "clear to %s: %v", tc.revision, e)
	}
}

func TestWorkflowHiveAck(t *testing.T) {
	for _, fault := range []string{"valid", "guid", "partition", "hive", "name", "empty", "same_version", "missing_version"} {
		ack := WorkflowWriteReceipt{RecordID: RecordID{GUID: GlobalID(workflowTestOID(1)), Hive: HiveID{Name: WorkflowHive, Partition: PartitionID(testOID)}, Name: "triage"}, ETag: "etag", WriteVersion: "commit"}
		switch fault {
		case "guid":
			ack.RecordID.GUID = "bad"
		case "partition":
			ack.RecordID.Hive.Partition = PartitionID(workflowTestOID(42))
		case "hive":
			ack.RecordID.Hive.Name = WorkflowPolicyHive
		case "name":
			ack.RecordID.Name = "other"
		case "empty":
			ack = WorkflowWriteReceipt{}
		case "same_version":
			ack.WriteVersion = "v1"
		case "missing_version":
			ack.WriteVersion = ""
		}
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, ack) })
		etag, version := "", ""
		if fault == "same_version" {
			etag, version = "e1", "v1"
		}
		_, err := org.workflowVersionedCAS(t.Context(), WorkflowHive, "triage", WorkflowCandidate{Version: 3, PackageSHA256: oldArtifact, Profiles: map[string]WorkflowProfile{}}, etag, version, &UsrMtd{})
		if fault == "valid" {
			require.NoError(t, err)
		} else {
			require.True(t, IsWorkflowOutcomeUnknown(err))
		}
	}
}

func TestWorkflowVersionedCreateConflict(t *testing.T) {
	for _, code := range []string{"ETAG_MISMATCH", "WRITE_VERSION_MISMATCH"} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
			return workflowResponse(409, Dict{"error": code, "error_code": code})
		})
		for _, creating := range []bool{true, false} {
			etag, version, want := "e1", "v1", ErrWorkflowRecordChanged
			if creating {
				etag, version, want = "", "", ErrWorkflowRecordExists
			}
			_, err := org.workflowVersionedCAS(t.Context(), WorkflowHive, "triage", Dict{}, etag, version, &UsrMtd{})
			require.ErrorIs(t, err, want)
			require.False(t, IsWorkflowOutcomeUnknown(err))
		}
	}
}

func TestWorkflowJWTExpirationAndRace(t *testing.T) {
	var exchanges, requests atomic.Int32
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "jwt.invalid" {
			n := exchanges.Add(1)
			if n == 2 {
				claims := fmt.Sprintf(`{"exp":%d}`, time.Now().Add(-time.Second).Unix())
				return workflowResponse(200, Dict{"jwt": "a." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".c"})
			}
			return workflowResponse(200, Dict{"jwt": fmt.Sprint(n)})
		}
		if r.Header.Get("Authorization") == "Bearer "+testOID {
			t.Error("shared JWT leaked")
		}
		if requests.Add(1) == 1 {
			return workflowResponse(401, "{}")
		}
		return workflowResponse(200, wf.RunPage{Items: []wf.Run{}})
	})
	org.client.options.APIKey = "test"
	org.client.jwtURL = "https://jwt.invalid"
	_, e := org.WorkflowStartRun(t.Context(), wf.StartRunRequest{Workflow: "triage", Inputs: wf.Object{}, IdempotencyKey: "x"})
	require.Error(t, e)
	require.Equal(t, int32(1), requests.Load())
	for range 2 {
		_, e = org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{})
		require.NoError(t, e)
	}
	require.Equal(t, int32(3), exchanges.Load())
	var group sync.WaitGroup
	group.Go(func() {
		for range 100 {
			if _, e := org.client.RefreshJWT(time.Minute); e != nil {
				t.Error(e)
			}
		}
	})
	group.Go(func() {
		for range 100 {
			if _, e := org.WorkflowListRuns(t.Context(), wf.ListRunsRequest{}); e != nil {
				t.Error(e)
			}
		}
	})
	group.Wait()
}

func TestWorkflowExchangeCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	org.client.options.APIKey = "test"
	org.client.jwtURL = "https://jwt.invalid"
	_, e := org.WorkflowListRuns(ctx, wf.ListRunsRequest{})
	require.ErrorIs(t, e, context.Canceled)
}

func TestWorkflowLocalOriginAndInventory(t *testing.T) {
	t.Setenv("WORKFLOWS_UPLOAD_ORIGIN", "")
	t.Setenv("WORKFLOWS_UPLOAD_BUCKET", "")
	t.Setenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN", "http://storage-emulator:8080")
	_, ok := workflowObjectURL("http://storage-emulator:8080/slot")
	require.True(t, ok)
	for _, url := range []string{"http://storage-emulator:8081/slot", "http://other:8080/slot", "https://storage.googleapis.com/bucket/object"} {
		_, ok := workflowObjectURL(url)
		require.False(t, ok)
	}
	// Without a local origin only the storage service is trusted. It needs no
	// setting, and the settings can only narrow it.
	t.Setenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN", "")
	const object = "https://storage.googleapis.com/bucket/quarantine/1/file?X-Goog-Signature=private"
	path, ok := workflowObjectURL(object)
	require.True(t, ok)
	require.Equal(t, "/bucket/quarantine/1/file", path)
	for _, url := range []string{
		"https://bad.invalid/bucket/file",
		"https://storage.googleapis.com.bad.invalid/bucket/file",
		"https://bucket.storage.googleapis.com/file/x",
		"https://storage.googleapis.com@bad.invalid/bucket/file",
		`https://bad.invalid\@storage.googleapis.com/bucket/file`,
		"https://user@storage.googleapis.com/bucket/file",
		"https://storage.googleapis.com:444/bucket/file",
		"https://storage.googleapis.com./bucket/file",
		"https://STORAGE.googleapis.com/bucket/file",
		"http://storage.googleapis.com/bucket/file",
		"//storage.googleapis.com/bucket/file",
		"https://storage.googleapis.com/bucket",
		"https://storage.googleapis.com/bucket/",
		"https://storage.googleapis.com//bucket/file",
		"https://storage.googleapis.com/-bucket/file",
		"https://storage.googleapis.com/Bucket/file",
		"https://storage.googleapis.com/bucket/../file",
		"https://storage.googleapis.com/bucket/%2e%2e/file",
		"https://storage.googleapis.com/bucket/file#",
		"https://storage.googleapis.com/bucket/file\r\nX-Injected: 1",
		"https://storage.googleapis.com/bucket/file?a b",
		"https://storage.googleapis.com/bucket/file?\u00e9",
		"http://storage-emulator:8080/slot",
		"http://169.254.169.254/bucket/file",
	} {
		_, ok := workflowObjectURL(url)
		require.False(t, ok, url)
	}
	for _, tc := range []struct {
		origin, bucket string
		ok             bool
	}{
		{"https://storage.googleapis.com", "bucket", true},
		{"", "bucket", true},
		{"", "buck", false},
		{"", "other-bucket", false},
		{"https://store.invalid", "bucket", false},
	} {
		t.Setenv("WORKFLOWS_UPLOAD_ORIGIN", tc.origin)
		t.Setenv("WORKFLOWS_UPLOAD_BUCKET", tc.bucket)
		_, ok := workflowObjectURL(object)
		require.Equal(t, tc.ok, ok, tc)
		_, ok = workflowObjectURL("https://store.invalid/bucket/file")
		require.False(t, ok, tc)
	}
	for _, kind := range []string{"other", "project", "lock", "tree", "suite"} {
		size := uint64(16<<20) + 1
		if kind == "other" {
			size = 1
		}
		_, e := workflowInventory([]wf.UploadFile{{Kind: kind, Size: size, SHA256: oldArtifact}})
		require.Error(t, e)
	}
}

func TestWorkflowBoundTest(t *testing.T) {
	cases := []struct {
		key   string
		tier  bool
		child string
	}{{"bound", false, newArtifact}, {"new-config", true, newArtifact}, {"new-child", true, oldArtifact}}
	calls := 0
	org := workflowTestOrg(testOID, func(r *http.Request) (*http.Response, error) {
		require.Less(t, calls, len(cases))
		want := cases[calls]
		calls++
		var m wf.Object
		require.NoError(t, json.NewDecoder(r.Body).Decode(&m))
		require.Equal(t, want.key, m["idempotency_key"])
		require.True(t, workflowEqual(m["config"], wf.Object{"tier": want.tier}))
		require.True(t, workflowEqual(m["children"], wf.Object{"child": want.child}))
		return workflowResponse(202, wf.Build{BuildID: "test", State: "queued", Revision: "1"})
	})
	var in wf.TestPackageRequest
	for _, tc := range cases {
		in = wf.TestPackageRequest{ArtifactSHA256: oldArtifact, IdempotencyKey: tc.key, Config: wf.Object{"tier": tc.tier}, Children: map[string]string{"child": tc.child}}
		_, e := org.WorkflowTestPackage(t.Context(), in)
		require.NoError(t, e)
	}
	for _, config := range []wf.Object{{"password": "synthetic"}, {"password2": "synthetic"}, {"tier": strings.Repeat("x", (64<<10)-12)}} {
		in.Config = config
		_, e := org.WorkflowTestPackage(t.Context(), in)
		require.ErrorIs(t, e, ErrWorkflowRequest)
	}
	require.Equal(t, len(cases), calls)
}
