package limacharlie

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// workflowVersion returns a distinct valid source; pad grows it.
func workflowVersion(n int, pad int) string {
	return fmt.Sprintf(`{"schema":1,"inputs":{},"steps":[{"id":"v%d","use":"transform","with":{"pad":%q}}]}`, n, strings.Repeat("p", pad))
}

func TestWorkflowPutSourceKeepsHistory(t *testing.T) {
	ms, org := setupMock(t)
	put := func(src string) {
		t.Helper()
		etag := ""
		if cur, err := org.WorkflowGetSource("inv"); err == nil {
			etag = cur.ETag
		}
		require.NoError(t, org.WorkflowPutSource("inv", []byte(src), etag, nil))
	}
	put(trickyWorkflowSources[0])
	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Nil(t, cur.Revisions, "a new record starts without history")

	put(trickyWorkflowSources[1])
	put(trickyWorkflowSources[2])
	put(trickyWorkflowSources[1]) // back to an earlier text: kept once
	cur, err = org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Equal(t, trickyWorkflowSources[1], cur.Source)
	require.Equal(t, []string{trickyWorkflowSources[2], trickyWorkflowSources[0]}, cur.Revisions, "newest first, each text once, never the source itself")
	for _, rev := range cur.Revisions {
		got, ok := cur.SourceFor(WorkflowSourceSHA256([]byte(rev)))
		require.True(t, ok)
		require.Equal(t, rev, got, "revisions are kept byte for byte")
	}
	_, ok := cur.SourceFor(strings.Repeat("0", 64))
	require.False(t, ok)
	require.Empty(t, ms.HiveStore[WorkflowPolicyHive+"/"+testOID], "keeping history never writes a policy")

	// Saving the same text again changes nothing in the history.
	put(trickyWorkflowSources[1])
	again, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Equal(t, cur.Revisions, again.Revisions)
}

func TestWorkflowHistoryEvictsOldestButNeverTheApproved(t *testing.T) {
	_, org := setupMock(t)
	require.NoError(t, org.WorkflowPutSource("inv", []byte(workflowVersion(0, 0)), "", nil))
	// Approve the very first version, then save eleven more.
	require.NoError(t, org.WorkflowPutPolicy("inv", WorkflowPolicy{SHA256: WorkflowSourceSHA256([]byte(workflowVersion(0, 0))), AllowManual: true}, "", nil))
	for i := 1; i <= 11; i++ {
		cur, err := org.WorkflowGetSource("inv")
		require.NoError(t, err)
		require.NoError(t, org.WorkflowPutSource("inv", []byte(workflowVersion(i, 0)), cur.ETag, nil))
	}
	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Len(t, cur.Revisions, WorkflowMaxRevisions)
	require.Equal(t, workflowVersion(0, 0), cur.Revisions[len(cur.Revisions)-1], "the approved source, the oldest, is kept")
	require.Equal(t, workflowVersion(10, 0), cur.Revisions[0])
	_, kept := cur.SourceFor(WorkflowSourceSHA256([]byte(workflowVersion(1, 0))))
	require.False(t, kept, "the oldest unapproved revision made room")

	p, err := org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.True(t, p.RecordsReady, "the approved first version still runs")
	require.True(t, p.ApprovedRevision)
}

func TestWorkflowHistoryByteBound(t *testing.T) {
	_, org := setupMock(t)
	const big = 120 * 1024
	require.NoError(t, org.WorkflowPutSource("inv", []byte(workflowVersion(0, big)), "", nil))
	for i := 1; i <= 5; i++ {
		cur, err := org.WorkflowGetSource("inv")
		require.NoError(t, err)
		require.NoError(t, org.WorkflowPutSource("inv", []byte(workflowVersion(i, big)), cur.ETag, nil), "no policy: the oldest revisions make room")
	}
	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.NoError(t, ValidateWorkflowRevisions([]byte(cur.Source), cur.Revisions))
	require.Len(t, cur.Revisions, 3, "four sources of 120 KiB fit in 512 KiB, five do not")
	require.Equal(t, workflowVersion(4, big), cur.Revisions[0])
}

// When room must be made and the policy cannot be read, nothing is written:
// the SDK cannot know which revision is approved.
func TestWorkflowHistoryUnreadablePolicyWritesNothing(t *testing.T) {
	ms, org := setupMock(t)
	require.NoError(t, org.WorkflowPutSourceRecord("inv", WorkflowSourceWrite{Source: []byte(workflowVersion(0, 0)), Revisions: []string{
		workflowVersion(1, 0), workflowVersion(2, 0), workflowVersion(3, 0), workflowVersion(4, 0), workflowVersion(5, 0),
		workflowVersion(6, 0), workflowVersion(7, 0), workflowVersion(8, 0), workflowVersion(9, 0), workflowVersion(10, 0),
	}}, "", nil))
	ms.CustomHandlers["/v1/hive/workflow_policy/"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"lc_error_code:UNAUTHORIZED - requires workflow_policy.get"}`))
	}
	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	err = org.WorkflowPutSource("inv", []byte(workflowVersion(11, 0)), cur.ETag, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "policy")
	after, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Equal(t, cur.ETag, after.ETag)
	require.Equal(t, workflowVersion(0, 0), after.Source)

	// With room to spare, the policy is not needed.
	cur2 := cur.Revisions[:8]
	require.NoError(t, org.WorkflowPutSourceRecord("inv", WorkflowSourceWrite{Source: []byte(cur.Source), Revisions: cur2}, cur.ETag, nil))
	now, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.NoError(t, org.WorkflowPutSource("inv", []byte(workflowVersion(11, 0)), now.ETag, nil))
}

func TestWorkflowRollbackSource(t *testing.T) {
	ms, org := setupMock(t)
	v0, v1, v2 := workflowVersion(0, 0), workflowVersion(1, 0), workflowVersion(2, 0)
	require.NoError(t, org.WorkflowPutSource("inv", []byte(v0), "", nil))
	require.NoError(t, org.WorkflowPutPolicy("inv", WorkflowPolicy{SHA256: WorkflowSourceSHA256([]byte(v1)), AllowManual: true}, "", nil))
	for _, v := range []string{v1, v2} {
		cur, err := org.WorkflowGetSource("inv")
		require.NoError(t, err)
		require.NoError(t, org.WorkflowPutSource("inv", []byte(v), cur.ETag, nil))
	}
	policyBefore := ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["inv"].SysMtd.Etag

	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.ErrorIs(t, org.WorkflowRollbackSource("inv", WorkflowSourceSHA256([]byte(v0)), "stale"), ErrWorkflowRecordChanged)
	require.ErrorIs(t, org.WorkflowRollbackSource("inv", strings.Repeat("0", 64), cur.ETag), ErrWorkflowRevisionNotFound)
	require.ErrorIs(t, org.WorkflowRollbackSource("inv", WorkflowSourceSHA256([]byte(v2)), cur.ETag), ErrWorkflowRevisionNotFound, "the source is not a revision")
	require.ErrorIs(t, org.WorkflowRollbackSource("inv", "ABC", cur.ETag), ErrWorkflowRequest)
	require.ErrorIs(t, org.WorkflowRollbackSource("inv", WorkflowSourceSHA256([]byte(v0)), ""), ErrWorkflowRequest)
	require.ErrorIs(t, org.WorkflowRollbackSource("other", WorkflowSourceSHA256([]byte(v0)), "x"), ErrWorkflowRecordChanged)

	require.NoError(t, org.WorkflowRollbackSource("inv", WorkflowSourceSHA256([]byte(v0)), cur.ETag))
	after, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Equal(t, v0, after.Source, "the revision is restored byte for byte")
	require.Equal(t, []string{v2, v1}, after.Revisions, "the replaced source is kept; the restored one leaves the history")
	require.Equal(t, policyBefore, ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["inv"].SysMtd.Etag, "a rollback never touches the policy")

	p, err := org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Equal(t, []string{"draft_pending"}, issueCodes(p.Issues), "the restored source is a draft until approved; v1 keeps running")
	require.True(t, p.RecordsReady)
}

func TestWorkflowPutSourceRecordChecks(t *testing.T) {
	_, org := setupMock(t)
	src := []byte(workflowVersion(0, 0))
	many := []string{}
	for i := 1; i <= WorkflowMaxRevisions+1; i++ {
		many = append(many, workflowVersion(i, 0))
	}
	big := []string{workflowVersion(1, 120*1024), workflowVersion(2, 120*1024), workflowVersion(3, 120*1024), workflowVersion(4, 120*1024), workflowVersion(5, 120*1024)}
	refused := map[string][]string{
		"too many":          many,
		"too big":           big,
		"repeat":            {workflowVersion(1, 0), workflowVersion(1, 0)},
		"repeats source":    {string(src)},
		"invalid revision":  {`{"schema":2,"inputs":{},"steps":[{}]}`},
		"revision not JSON": {"sekrit"},
	}
	for name, revs := range refused {
		err := org.WorkflowPutSourceRecord("inv", WorkflowSourceWrite{Source: src, Revisions: revs}, "", nil)
		require.ErrorIs(t, err, ErrWorkflowRequest, name)
		require.NotContains(t, err.Error(), "sekrit", name)
	}
	_, err := org.WorkflowGetSource("inv")
	require.True(t, recordNotFound(err), "nothing was written")

	require.NoError(t, org.WorkflowPutSourceRecord("inv", WorkflowSourceWrite{Source: src, Revisions: []string{}}, "", nil))
	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.NotNil(t, cur.Revisions, "an empty history is kept as written")
	require.Empty(t, cur.Revisions)
}

func TestValidateWorkflowSourceRefusesGrants(t *testing.T) {
	for _, field := range workflowPolicySourceKeys {
		src := `{"schema":1,"inputs":{},"steps":[{"id":"a","use":"transform"}],"` + field + `":"hive://secret/sekrit"}`
		err := ValidateWorkflowSource([]byte(src))
		require.Error(t, err, field)
		require.NotContains(t, err.Error(), "sekrit")
	}
	require.Error(t, ValidateWorkflowSource([]byte(`{"schema":1,"inputs":{},"steps":[{}],"triggers":true}`)))
	require.NoError(t, ValidateWorkflowSource([]byte(`{"schema":1,"inputs":{},"steps":[{}],"triggers":{"webhook":true,"schedule":{"cron":"*/5 * * * *","timezone":"America/Vancouver","missed":"skip"}}}`)))
}

func TestWorkflowPolicyConnections(t *testing.T) {
	secret := "hive://secret/slack-token"
	valid := WorkflowPolicy{
		SHA256:    strings.Repeat("a", 64),
		HTTPHosts: []string{"slack.com", "api.vendor.io", "auth.vendor.io"},
		Connections: map[string]WorkflowConnection{
			"team":   {Host: "slack.com", Secret: secret, Kind: WorkflowConnectionBearer},
			"basic":  {Host: "api.vendor.io", Secret: "hive://secret/basic", Kind: WorkflowConnectionBasic},
			"key":    {Host: "api.vendor.io", Secret: "hive://secret/key", Kind: WorkflowConnectionAPIKey, Header: "X-Api-Key"},
			"oauth":  {Host: "api.vendor.io", Secret: "hive://secret/oauth", Kind: WorkflowConnectionOAuth2, TokenURL: "https://auth.vendor.io/oauth/token"},
			"second": {Host: "slack.com", Secret: secret, Kind: WorkflowConnectionBearer},
		},
		WebhookSecret: &secret,
		AllowSchedule: true,
		AllowSubflow:  true,
	}
	require.NoError(t, valid.validate())

	mutate := func(f func(p *WorkflowPolicy)) WorkflowPolicy {
		p := valid
		p.Connections = map[string]WorkflowConnection{}
		for k, v := range valid.Connections {
			p.Connections[k] = v
		}
		f(&p)
		return p
	}
	conn := func(name string, f func(c *WorkflowConnection)) WorkflowPolicy {
		return mutate(func(p *WorkflowPolicy) {
			c := p.Connections[name]
			f(&c)
			p.Connections[name] = c
		})
	}
	bad := "hive://other/x"
	refused := map[string]WorkflowPolicy{
		"host not in http_hosts": conn("team", func(c *WorkflowConnection) { c.Host = "hooks.slack.com" }),
		"ip host":                conn("team", func(c *WorkflowConnection) { c.Host = "10.0.0.1" }),
		"host with port":         conn("team", func(c *WorkflowConnection) { c.Host = "slack.com:8443" }),
		"single label host":      conn("team", func(c *WorkflowConnection) { c.Host = "metadata" }),
		"internal host":          conn("team", func(c *WorkflowConnection) { c.Host = "svc.internal" }),
		"uppercase host":         conn("team", func(c *WorkflowConnection) { c.Host = "Slack.com" }),
		"secret not hive":        conn("team", func(c *WorkflowConnection) { c.Secret = "xoxb-raw-token" }),
		"secret empty name":      conn("team", func(c *WorkflowConnection) { c.Secret = "hive://secret/" }),
		"unknown kind":           conn("team", func(c *WorkflowConnection) { c.Kind = "digest" }),
		"api_key no header":      conn("key", func(c *WorkflowConnection) { c.Header = "" }),
		"api_key bad header":     conn("key", func(c *WorkflowConnection) { c.Header = "X Api Key" }),
		"header on bearer":       conn("team", func(c *WorkflowConnection) { c.Header = "X-Token" }),
		"oauth2 no token_url":    conn("oauth", func(c *WorkflowConnection) { c.TokenURL = "" }),
		"oauth2 http token_url":  conn("oauth", func(c *WorkflowConnection) { c.TokenURL = "http://auth.vendor.io/token" }),
		"oauth2 relative":        conn("oauth", func(c *WorkflowConnection) { c.TokenURL = "/token" }),
		"oauth2 userinfo":        conn("oauth", func(c *WorkflowConnection) { c.TokenURL = "https://u:p@auth.vendor.io/token" }),
		"oauth2 host not listed": conn("oauth", func(c *WorkflowConnection) { c.TokenURL = "https://login.other.io/token" }),
		"token_url on basic":     conn("basic", func(c *WorkflowConnection) { c.TokenURL = "https://auth.vendor.io/token" }),
		"bad connection name":    mutate(func(p *WorkflowPolicy) { p.Connections["Team"] = p.Connections["team"] }),
		"webhook secret":         mutate(func(p *WorkflowPolicy) { p.WebhookSecret = &bad }),
		"identity":               mutate(func(p *WorkflowPolicy) { p.Identity = &bad }),
		"too many connections": mutate(func(p *WorkflowPolicy) {
			for i := 0; i < WorkflowMaxConnections; i++ {
				p.Connections[fmt.Sprintf("c%d", i)] = p.Connections["team"]
			}
		}),
	}
	for name, p := range refused {
		require.Error(t, p.validate(), name)
	}

	_, org := setupMock(t)
	require.ErrorIs(t, org.WorkflowPutPolicy("inv", refused["secret not hive"], "", nil), ErrWorkflowRequest)
	require.NoError(t, org.WorkflowPutPolicy("inv", valid, "", nil))
	got, err := org.WorkflowGetPolicy("inv")
	require.NoError(t, err)
	require.Equal(t, valid, got.Policy, "every new field round-trips through the hive")
}

func TestWorkflowPreflightTriggers(t *testing.T) {
	secret := "hive://secret/hook"
	webhookSrc := `{"schema":1,"inputs":{},"steps":[{"id":"a","use":"transform"}],"triggers":{"webhook":true}}`
	scheduleSrc := `{"schema":1,"inputs":{},"steps":[{"id":"a","use":"transform"}],"triggers":{"schedule":{"cron":"*/5 * * * *","timezone":"America/Vancouver","missed":"once"}}}`
	cases := []struct {
		name     string
		src      string
		policy   WorkflowPolicy
		codes    []string
		ready    bool
		webhook  bool
		schedule bool
	}{
		{"webhook without secret", webhookSrc, WorkflowPolicy{}, []string{"webhook_secret_missing", "no_trigger"}, false, false, false},
		{"webhook with secret", webhookSrc, WorkflowPolicy{WebhookSecret: &secret}, []string{}, true, true, false},
		{"secret without webhook trigger", scheduleSrc, WorkflowPolicy{WebhookSecret: &secret}, []string{"schedule_not_allowed", "no_trigger"}, false, false, false},
		{"schedule allowed", scheduleSrc, WorkflowPolicy{AllowSchedule: true}, []string{}, true, false, true},
		{"schedule not allowed but manual", scheduleSrc, WorkflowPolicy{AllowManual: true}, []string{"schedule_not_allowed"}, true, false, false},
		{"subflow only", trickyWorkflowSources[0], WorkflowPolicy{AllowSubflow: true}, []string{}, true, false, false},
	}
	for _, c := range cases {
		_, org := setupMock(t)
		require.NoError(t, org.WorkflowPutSource("inv", []byte(c.src), "", nil), c.name)
		c.policy.SHA256 = WorkflowSourceSHA256([]byte(c.src))
		require.NoError(t, org.WorkflowPutPolicy("inv", c.policy, "", nil), c.name)
		p, err := org.WorkflowPreflight("inv", "")
		require.NoError(t, err, c.name)
		require.Equal(t, c.codes, issueCodes(p.Issues), c.name)
		require.Equal(t, c.ready, p.RecordsReady, c.name)
		require.Equal(t, c.webhook, p.Webhook, c.name)
		require.Equal(t, c.schedule, p.Schedule, c.name)
	}
}

// Triggers are read from the source that runs: the approved revision, not
// the draft.
func TestWorkflowPreflightTriggersFollowApprovedRevision(t *testing.T) {
	_, org := setupMock(t)
	approved := `{"schema":1,"inputs":{},"steps":[{"id":"a","use":"transform"}],"triggers":{"schedule":{"cron":"0 * * * *"}}}`
	require.NoError(t, org.WorkflowPutSource("inv", []byte(approved), "", nil))
	require.NoError(t, org.WorkflowPutPolicy("inv", WorkflowPolicy{SHA256: WorkflowSourceSHA256([]byte(approved)), AllowSchedule: true}, "", nil))
	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.NoError(t, org.WorkflowPutSource("inv", []byte(trickyWorkflowSources[0]), cur.ETag, nil))
	p, err := org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.True(t, p.Schedule)
	require.True(t, p.RecordsReady)
	require.Equal(t, []string{"draft_pending"}, issueCodes(p.Issues))
}

func TestWorkflowPreflightInvalidRevisions(t *testing.T) {
	ms, org := setupMock(t)
	src := trickyWorkflowSources[0]
	require.NoError(t, org.WorkflowPutSource("inv", []byte(src), "", nil))
	require.NoError(t, org.WorkflowPutPolicy("inv", WorkflowPolicy{SHA256: WorkflowSourceSHA256([]byte(src)), AllowManual: true}, "", nil))
	rec := ms.HiveStore[WorkflowHive+"/"+testOID]["inv"]
	rec.Data["revisions"] = []interface{}{src}
	ms.HiveStore[WorkflowHive+"/"+testOID]["inv"] = rec
	p, err := org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Equal(t, []string{"source_invalid"}, issueCodes(p.Issues), "a revision repeating the source is refused")
	require.False(t, p.RecordsReady)

	rec.Data["revisions"] = "sekrit"
	ms.HiveStore[WorkflowHive+"/"+testOID]["inv"] = rec
	p, err = org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Equal(t, []string{"source_invalid"}, issueCodes(p.Issues))
	require.NotContains(t, p.Issues[0].Message, "sekrit")
	_, err = org.WorkflowGetSource("inv")
	require.Error(t, err)
}

func TestCheckWorkflowSyncConfigRevisionsAndPolicy(t *testing.T) {
	v0, v1 := workflowVersion(0, 0), workflowVersion(1, 0)
	secret := "hive://secret/hook"
	hookSrc := `{"schema":1,"inputs":{},"steps":[{"id":"a","use":"transform"}],"triggers":{"webhook":true}}`
	cfg := OrgConfig{Hives: orgSyncHives{
		WorkflowHive: {
			"draft":    {Data: Dict{"source": v1, "revisions": []interface{}{v0}}},
			"stale":    {Data: Dict{"source": v1, "revisions": []interface{}{v0}}},
			"badrevs":  {Data: Dict{"source": v1, "revisions": []interface{}{v1}}},
			"typedrev": {Data: Dict{"source": v1, "revisions": "x"}},
			"hook":     {Data: Dict{"source": hookSrc}},
			"conn":     {Data: Dict{"source": v0}},
		},
		WorkflowPolicyHive: {
			"draft":    {Data: Dict{"sha256": WorkflowSourceSHA256([]byte(v0)), "allow_manual": true}},
			"stale":    {Data: Dict{"sha256": strings.Repeat("e", 64), "allow_manual": true}},
			"badrevs":  {Data: Dict{"sha256": WorkflowSourceSHA256([]byte(v1)), "allow_manual": true}},
			"typedrev": {Data: Dict{"sha256": WorkflowSourceSHA256([]byte(v1)), "allow_manual": true}},
			"hook":     {Data: Dict{"sha256": WorkflowSourceSHA256([]byte(hookSrc)), "allow_manual": true}},
			"conn": {Data: Dict{"sha256": WorkflowSourceSHA256([]byte(v0)), "webhook_secret": secret, "http_hosts": []interface{}{"slack.com"},
				"connections": map[string]interface{}{"team": map[string]interface{}{"host": "hooks.slack.com", "secret": secret, "kind": "bearer"}}}},
		},
	}}
	got := map[string]string{}
	for _, i := range CheckWorkflowSyncConfig(cfg) {
		got[i.Path] += i.Code + " "
	}
	require.Equal(t, map[string]string{
		"hives.workflow_policy.draft.data.sha256": "approved_revision ",
		"hives.workflow_policy.stale.data.sha256": "digest_mismatch ",
		"hives.workflow.badrevs.data.revisions":   "revisions_invalid ",
		"hives.workflow.typedrev.data.revisions":  "revisions_invalid ",
		"hives.workflow_policy.hook":              "webhook_secret_missing ",
		"hives.workflow_policy.conn.data":         "policy_invalid ",
	}, got)
}

// A record's history survives a repository round trip byte for byte, and an
// unchanged export writes nothing.
func TestWorkflowSyncRevisionsRoundTrip(t *testing.T) {
	ms, org := setupMock(t)
	revs := []interface{}{trickyWorkflowSources[1], trickyWorkflowSources[3], trickyWorkflowSources[5]}
	cfg := OrgConfig{Version: OrgConfigLatestVersion, Hives: orgSyncHives{
		WorkflowHive:       {"inv": {Data: Dict{"source": trickyWorkflowSources[4], "revisions": revs}, UsrMtd: UsrMtd{Enabled: true}}},
		WorkflowPolicyHive: {"inv": {Data: Dict{"sha256": WorkflowSourceSHA256([]byte(trickyWorkflowSources[3])), "allow_manual": true}, UsrMtd: UsrMtd{Enabled: true}}},
	}}
	require.Equal(t, []string{"approved_revision"}, issueCodes(CheckWorkflowSyncConfig(cfg)))
	opts := WithWorkflowSync(SyncOptions{}, true, true)
	_, err := org.SyncPush(cfg, opts)
	require.NoError(t, err)

	fetched, err := org.SyncFetch(opts)
	require.NoError(t, err)
	exported, err := yaml.Marshal(fetched)
	require.NoError(t, err)
	var fromRepo OrgConfig
	require.NoError(t, yaml.Unmarshal(exported, &fromRepo))
	gotRevs, err := workflowRecordRevisions(fromRepo.Hives[WorkflowHive]["inv"].Data)
	require.NoError(t, err)
	require.Equal(t, []string{trickyWorkflowSources[1], trickyWorkflowSources[3], trickyWorkflowSources[5]}, gotRevs)

	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Equal(t, gotRevs, cur.Revisions)
	p, err := org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.True(t, p.RecordsReady)
	require.True(t, p.ApprovedRevision)

	ms.ResetCalls()
	ops, err := org.SyncPush(fromRepo, opts)
	require.NoError(t, err)
	for _, op := range ops {
		require.False(t, op.IsAdded || op.IsRemoved, "%s: an unchanged export writes nothing", op.ElementName)
	}
	for _, c := range ms.Calls() {
		require.Equal(t, http.MethodGet, c.Method, "%s %s", c.Method, c.Path)
	}

	// Sync writes exactly what the repository holds: dropping the history
	// there drops it in the org, and the check says the policy no longer
	// approves anything the configuration carries.
	rec := fromRepo.Hives[WorkflowHive]["inv"]
	delete(rec.Data, "revisions")
	fromRepo.Hives[WorkflowHive]["inv"] = rec
	require.Equal(t, []string{"digest_mismatch"}, issueCodes(CheckWorkflowSyncConfig(fromRepo)))
	_, err = org.SyncPush(fromRepo, opts)
	require.NoError(t, err)
	cur, err = org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Nil(t, cur.Revisions)
}
