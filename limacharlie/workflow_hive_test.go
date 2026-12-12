package limacharlie

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Sources whose digest a lossy encoding would change: the final newline or
// its absence, CRLF, tabs, trailing spaces, leading blank lines, escapes that
// decode to the same text, characters YAML treats specially, and text YAML
// would otherwise fold or re-indent.
var trickyWorkflowSources = []string{
	`{"schema":1,"inputs":{},"steps":[{"id":"a","use":"transform"}]}`,
	"{\"schema\": 1,\n \"inputs\": {},\n \"steps\": [{\"id\": \"a\", \"use\": \"transform\"}]}\n",
	"{\"schema\": 1,\n \"inputs\": {},\n \"steps\": [{\"id\": \"a\", \"use\": \"transform\"}]}\n\n\n",
	"{\r\n\t\"schema\": 1,\r\n\t\"inputs\": {},\r\n\t\"steps\": [{\"id\": \"a\", \"use\": \"transform\"}]\r\n}\r\n",
	"\n\n  {\"schema\": 1,   \n\"inputs\": {},  \n\"steps\": [{\"id\": \"a\", \"use\": \"transform\", \"with\": {\"k\": \"# not a comment: - [x] & *y !z %w @v `u`\"}}]}   ",
	"{\"schema\":1,\"inputs\":{},\"steps\":[{\"id\":\"a\",\"use\":\"transform\",\"with\":{\"t\":\"café \\u00e9 \u2028 \u0085 \ufeff \U0001f600 \\\"q\\\" \\\\ <&>\"}}]}",
	"   {\"schema\":1,\"inputs\":{},\"steps\":[{\"id\":\"yes\",\"use\":\"transform\"}]}\t\n",
}

func TestWorkflowSourceExactBytesThroughHive(t *testing.T) {
	ms, org := setupMock(t)
	for i, src := range trickyWorkflowSources {
		name := "wf" + string(rune('a'+i))
		require.NoError(t, org.WorkflowPutSource(name, []byte(src), "", nil), name)
		got, err := org.WorkflowGetSource(name)
		require.NoError(t, err)
		require.Equal(t, src, got.Source, name)
		require.Equal(t, WorkflowSourceSHA256([]byte(src)), got.SHA256)
		require.True(t, got.UsrMtd.Enabled, "a new record is enabled: the engine reads enabled records only")
	}
	require.Empty(t, ms.HiveStore[WorkflowPolicyHive+"/"+testOID], "storing a source never writes a policy")
}

func TestWorkflowPutIsCompareAndSwap(t *testing.T) {
	_, org := setupMock(t)
	src := []byte(trickyWorkflowSources[1])
	require.NoError(t, org.WorkflowPutSource("inv", src, "", &UsrMtd{Enabled: true, Tags: []string{"team"}, Comment: "c"}))
	require.ErrorIs(t, org.WorkflowPutSource("inv", src, "", nil), ErrWorkflowRecordExists)
	require.ErrorIs(t, org.WorkflowPutSource("inv", src, "stale", nil), ErrWorkflowRecordChanged)
	require.ErrorIs(t, org.WorkflowPutSource("other", src, "some-etag", nil), ErrWorkflowRecordChanged, "an update of a missing record")

	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	edited := []byte(strings.Replace(string(src), "transform", "transform ", 1))
	require.Error(t, org.WorkflowPutSource("inv", []byte(`{"schema":2,"inputs":{},"steps":[{}]}`), cur.ETag, nil), "checked locally first")
	require.NoError(t, org.WorkflowPutSource("inv", edited, cur.ETag, nil))
	after, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Equal(t, string(edited), after.Source)
	require.Equal(t, []string{"team"}, after.UsrMtd.Tags, "nil metadata keeps the stored metadata")
	require.NotEqual(t, cur.ETag, after.ETag)

	// The policy is its own record and its own, explicit write.
	identity := "hive://secret/inventory-key"
	pol := WorkflowPolicy{SHA256: after.SHA256, AllowManual: true, Identity: &identity, HTTPHosts: []string{"inventory.example.org"}}
	require.Error(t, org.WorkflowPutPolicy("inv", WorkflowPolicy{SHA256: strings.ToUpper(after.SHA256)}, "", nil))
	require.NoError(t, org.WorkflowPutPolicy("inv", pol, "", nil))
	gotPol, err := org.WorkflowGetPolicy("inv")
	require.NoError(t, err)
	require.Equal(t, pol, gotPol.Policy)
	require.True(t, gotPol.UsrMtd.Enabled)
	require.ErrorIs(t, org.WorkflowPutPolicy("inv", pol, "stale", nil), ErrWorkflowRecordChanged)
}

func TestValidateWorkflowSource(t *testing.T) {
	ok := `{"schema":1,"inputs":{},"steps":[{"id":"a"}]}`
	require.NoError(t, ValidateWorkflowSource([]byte(ok)))
	for name, src := range map[string]string{
		"empty":          " \n",
		"not object":     `[]`,
		"null":           `null`,
		"schema 2":       `{"schema":2,"inputs":{},"steps":[{}]}`,
		"schema string":  `{"schema":"1","inputs":{},"steps":[{}]}`,
		"no inputs":      `{"schema":1,"steps":[{}]}`,
		"inputs array":   `{"schema":1,"inputs":[],"steps":[{}]}`,
		"no steps":       `{"schema":1,"inputs":{},"steps":[]}`,
		"step not obj":   `{"schema":1,"inputs":{},"steps":[1]}`,
		"duplicate key":  `{"schema":1,"inputs":{},"steps":[{}],"steps":[{"id":"x"}]}`,
		"uppercase key":  `{"Schema":1,"schema":1,"inputs":{},"steps":[{}]}`,
		"invalid utf8":   "{\"schema\":1,\"inputs\":{},\"steps\":[{}],\"x\":\"\xff\"}",
		"over the limit": `{"schema":1,"inputs":{},"steps":[{}],"pad":"` + strings.Repeat("a", WorkflowMaxSourceBytes) + `"}`,
	} {
		require.Error(t, ValidateWorkflowSource([]byte(src)), name)
	}
}

func TestWorkflowSyncIsOptIn(t *testing.T) {
	all := SyncAll()
	for _, h := range OptInSyncHives {
		require.NotContains(t, KnownHives, h, "a sync-everything run must not start reading %s", h)
		require.False(t, all.SyncHives[h])
	}
	opts := WithWorkflowSync(all, true, false)
	require.True(t, opts.SyncHives[WorkflowHive])
	require.False(t, opts.SyncHives[WorkflowPolicyHive], "the policy is a separate opt-in")
	require.False(t, all.SyncHives[WorkflowHive], "the original options are not changed")
	require.True(t, WithWorkflowSync(SyncOptions{}, false, true).SyncHives[WorkflowPolicyHive])

	order := orderedSyncHiveNames(orgSyncHives{WorkflowPolicyHive: {}, WorkflowHive: {}, "zzz": {}, "secret": {}, "host_posture_rule": {}})
	require.Equal(t, []string{"secret", "host_posture_rule", WorkflowHive, WorkflowPolicyHive, "zzz"}, order, "a source is applied before the policy approving it")
}

// A source survives fetch, the YAML export a repository holds, and a push of
// that export byte for byte; pushing it back is a no-op.
func TestWorkflowSyncRoundTripExactBytes(t *testing.T) {
	ms, org := setupMock(t)
	cfg := OrgConfig{Version: OrgConfigLatestVersion, Hives: orgSyncHives{WorkflowHive: {}, WorkflowPolicyHive: {}}}
	for i, src := range trickyWorkflowSources {
		name := "wf" + string(rune('a'+i))
		cfg.Hives[WorkflowHive][name] = SyncHiveData{Data: Dict{"source": src}, UsrMtd: UsrMtd{Enabled: true}}
		cfg.Hives[WorkflowPolicyHive][name] = SyncHiveData{Data: Dict{"sha256": WorkflowSourceSHA256([]byte(src)), "allow_manual": true}, UsrMtd: UsrMtd{Enabled: true}}
	}
	require.Empty(t, CheckWorkflowSyncConfig(cfg))
	opts := WithWorkflowSync(SyncOptions{}, true, true)
	_, err := org.SyncPush(cfg, opts)
	require.NoError(t, err)

	fetched, err := org.SyncFetch(opts)
	require.NoError(t, err)
	exported, err := yaml.Marshal(fetched)
	require.NoError(t, err)
	var fromRepo OrgConfig
	require.NoError(t, yaml.Unmarshal(exported, &fromRepo))
	for i, src := range trickyWorkflowSources {
		name := "wf" + string(rune('a'+i))
		require.Equal(t, src, fromRepo.Hives[WorkflowHive][name].Data["source"], name)
		stored := ms.HiveStore[WorkflowHive+"/"+testOID][name].Data["source"]
		require.Equal(t, src, stored, name)
	}
	require.Empty(t, CheckWorkflowSyncConfig(fromRepo))

	ms.ResetCalls()
	ops, err := org.SyncPush(fromRepo, opts)
	require.NoError(t, err)
	for _, op := range ops {
		require.False(t, op.IsAdded || op.IsRemoved, "%s: an unchanged export writes nothing", op.ElementName)
	}
	for _, c := range ms.Calls() {
		require.Equal(t, http.MethodGet, c.Method, "%s %s", c.Method, c.Path)
	}

	// A source edit in the repository with its policy left alone is flagged
	// before the push, and the push writes the source only, with the
	// version it read (no blind overwrite).
	rec := fromRepo.Hives[WorkflowHive]["wfa"]
	rec.Data["source"] = trickyWorkflowSources[1]
	fromRepo.Hives[WorkflowHive]["wfa"] = rec
	issues := CheckWorkflowSyncConfig(fromRepo)
	require.Len(t, issues, 1)
	require.Equal(t, "digest_mismatch", issues[0].Code)
	require.Equal(t, "hives.workflow_policy.wfa.data.sha256", issues[0].Path)
	before := ms.HiveStore[WorkflowHive+"/"+testOID]["wfa"].SysMtd.Etag
	ms.ResetCalls()
	_, err = org.SyncPush(fromRepo, opts)
	require.NoError(t, err)
	writes := 0
	for _, c := range ms.Calls() {
		if c.Method == http.MethodPost {
			writes++
			require.Contains(t, c.Path, "/hive/workflow/"+testOID+"/wfa/")
			require.Contains(t, c.Body, before, "written against the listed version")
		}
	}
	require.Equal(t, 1, writes)
}

func TestWorkflowSyncUnsupportedRegion(t *testing.T) {
	ms, org := setupMock(t)
	ms.CustomHandlers["/v1/hive/workflow"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(unknownHiveBody))
	}
	opts := WithWorkflowSync(SyncOptions{SyncHives: map[string]bool{"secret": true}}, true, true)
	cfg, report, err := org.SyncFetchWithReport(opts)
	require.NoError(t, err, "a fetch skips a hive the region does not serve")
	require.NotContains(t, cfg.Hives, WorkflowHive)
	require.Len(t, report.SkippedHives, 2)

	push := OrgConfig{Version: OrgConfigLatestVersion, Hives: orgSyncHives{WorkflowHive: {"inv": {Data: Dict{"source": trickyWorkflowSources[0]}}}}}
	_, err = org.SyncPush(push, opts)
	require.Error(t, err, "a restore never drops workflow records silently")

	p, err := org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.False(t, p.Supported)
	require.False(t, p.RecordsReady)
	require.Equal(t, "unsupported_region", p.Issues[0].Code)
}

func TestWorkflowPreflight(t *testing.T) {
	ms, org := setupMock(t)
	src := []byte(trickyWorkflowSources[1])
	digest := WorkflowSourceSHA256(src)

	p, err := org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.True(t, p.Supported)
	require.Equal(t, []string{"source_missing", "policy_missing"}, issueCodes(p.Issues))

	require.NoError(t, org.WorkflowPutSource("inv", src, "", nil))
	p, err = org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Equal(t, []string{"policy_missing"}, issueCodes(p.Issues), "a source alone is a draft")
	require.False(t, p.RecordsReady)

	require.NoError(t, org.WorkflowPutPolicy("inv", WorkflowPolicy{SHA256: digest, DRRules: []string{"general.register-device"}}, "", nil))
	p, err = org.WorkflowPreflight("inv", digest)
	require.NoError(t, err)
	require.Empty(t, p.Issues)
	require.True(t, p.RecordsReady)
	require.Equal(t, []string{"general.register-device"}, p.DRRules)

	p, err = org.WorkflowPreflight("inv", strings.Repeat("a", 64))
	require.NoError(t, err)
	require.Equal(t, []string{"unexpected_source"}, issueCodes(p.Issues))
	require.False(t, p.RecordsReady)

	cur, err := org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.NoError(t, org.WorkflowPutSource("inv", []byte(trickyWorkflowSources[0]), cur.ETag, nil))
	p, err = org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Equal(t, []string{"draft_pending"}, issueCodes(p.Issues), "an edited source is a draft; the approved one is kept and runs")
	require.True(t, p.ApprovedRevision)
	require.True(t, p.RecordsReady)

	// Without a history (a record written exactly, revisions omitted), an
	// edited source stops new runs until it is approved, as before.
	cur, err = org.WorkflowGetSource("inv")
	require.NoError(t, err)
	require.Equal(t, []string{string(src)}, cur.Revisions)
	require.NoError(t, org.WorkflowPutSourceRecord("inv", WorkflowSourceWrite{Source: []byte(trickyWorkflowSources[0])}, cur.ETag, nil))
	_, hasRevisions := ms.HiveStore[WorkflowHive+"/"+testOID]["inv"].Data["revisions"]
	require.False(t, hasRevisions, "nil revisions leave the field out")
	p, err = org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Equal(t, []string{"digest_mismatch"}, issueCodes(p.Issues), "an edited source waits for a new approval")
	require.False(t, p.RecordsReady)
	require.False(t, p.ApprovedRevision)

	rec := ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["inv"]
	rec.UsrMtd.Enabled = false
	rec.Data["dr_rules"] = []interface{}{}
	rec.Data["sha256"] = WorkflowSourceSHA256([]byte(trickyWorkflowSources[0]))
	ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["inv"] = rec
	p, err = org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Equal(t, []string{"policy_disabled", "no_trigger"}, issueCodes(p.Issues))

	_, err = org.WorkflowPreflight("Bad", "")
	require.ErrorIs(t, err, ErrWorkflowRequest)
}

func TestWorkflowPreflightUnauthorizedPolicy(t *testing.T) {
	ms, org := setupMock(t)
	require.NoError(t, org.WorkflowPutSource("inv", []byte(trickyWorkflowSources[0]), "", nil))
	ms.CustomHandlers["/v1/hive/workflow_policy/"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"lc_error_code:UNAUTHORIZED - access to ` + testOID + ` requires workflow_policy.get"}`))
	}
	p, err := org.WorkflowPreflight("inv", "")
	require.NoError(t, err)
	require.Equal(t, []string{"unauthorized"}, issueCodes(p.Issues))
	require.Contains(t, p.Issues[0].Message, "workflow_policy.get")
	require.False(t, p.RecordsReady)
}

func TestWorkflowFleetPreflight(t *testing.T) {
	src := []byte(trickyWorkflowSources[1])
	digest := WorkflowSourceSHA256(src)
	_, ready := setupMock(t)
	require.NoError(t, ready.WorkflowPutSource("inv", src, "", nil))
	require.NoError(t, ready.WorkflowPutPolicy("inv", WorkflowPolicy{SHA256: digest, AllowManual: true}, "", nil))
	_, draft := setupMock(t)
	require.NoError(t, draft.WorkflowPutSource("inv", src, "", nil))
	unsupportedMS, unsupported := setupMock(t)
	unsupportedMS.CustomHandlers["/v1/hive/workflow"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(unknownHiveBody))
	}
	brokenMS, broken := setupMock(t)
	brokenMS.CustomHandlers["/v1/hive/workflow"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"something else"}`))
	}

	res := WorkflowFleetPreflight(context.Background(), []*Organization{ready, draft, unsupported, broken, nil}, "inv", digest, 2)
	require.Len(t, res, 5)
	require.True(t, res[0].Preflight.RecordsReady)
	require.Equal(t, []string{"policy_missing"}, issueCodes(res[1].Preflight.Issues))
	require.False(t, res[2].Preflight.Supported)
	require.Nil(t, res[3].Preflight)
	require.NotEmpty(t, res[3].Error)
	require.Equal(t, "no organization", res[4].Error)
}

func TestCheckWorkflowSyncConfig(t *testing.T) {
	src := trickyWorkflowSources[0]
	cfg := OrgConfig{Hives: orgSyncHives{
		WorkflowHive: {
			"draft":   {Data: Dict{"source": src}},
			"typed":   {Data: Dict{"source": Dict{"schema": 1}}},
			"extra":   {Data: Dict{"source": src, "policy": "x"}},
			"Invalid": {Data: Dict{"source": src}},
		},
		WorkflowPolicyHive: {
			"orphan": {Data: Dict{"sha256": WorkflowSourceSHA256([]byte(src))}},
			"extra":  {Data: Dict{"sha256": "ABC"}},
		},
	}}
	got := map[string]string{}
	for _, i := range CheckWorkflowSyncConfig(cfg) {
		got[i.Path] = i.Code
	}
	require.Equal(t, map[string]string{
		"hives.workflow.Invalid":                  "invalid_name",
		"hives.workflow.extra.data.policy":        "unknown_field",
		"hives.workflow.typed.data.source":        "source_invalid",
		"hives.workflow_policy.Invalid":           "policy_missing",
		"hives.workflow_policy.draft":             "policy_missing",
		"hives.workflow_policy.extra.data.sha256": "policy_invalid",
		"hives.workflow_policy.orphan":            "source_not_in_config",
	}, got)
	// Sources only (policies approved elsewhere): drafts are not reported.
	delete(cfg.Hives, WorkflowPolicyHive)
	for _, i := range CheckWorkflowSyncConfig(cfg) {
		require.NotEqual(t, "policy_missing", i.Code)
	}
}

func issueCodes(issues []WorkflowIssue) []string {
	out := []string{}
	for _, i := range issues {
		out = append(out, i.Code)
	}
	return out
}

func TestWorkflowFleetCancelledBeforeRead(t *testing.T) {
	ms, org := setupMock(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ms.ResetCalls()
	res := WorkflowFleetPreflight(ctx, []*Organization{org, org}, "example", "", 1)
	for _, r := range res {
		require.Equal(t, context.Canceled.Error(), r.Error)
		require.Nil(t, r.Preflight)
	}
	require.Empty(t, ms.Calls())
}

func TestWorkflowCreateRequiresExplicitMissingRecord(t *testing.T) {
	ms, org := setupMock(t)
	ms.CustomHandlers["/v1/hive/workflow"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s", r.Method)
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"access refused, RECORD_NOT_FOUND"}`))
	}
	require.Error(t, org.WorkflowPutSource("example", []byte(tinyWorkflow), "", nil))
}

// Insert another writer's version after the read/list but before the POST.
// The direct methods and sync must both send the condition to Hive.
func TestWorkflowConcurrentCreate(t *testing.T) {
	for _, h := range []string{WorkflowHive, WorkflowPolicyHive} {
		for _, mode := range []string{"direct", "sync"} {
			for _, scenario := range []string{"different", "identical", "metadata-only"} {
				t.Run(h+"/"+mode+"/"+scenario, func(t *testing.T) {
					ms, org := setupMock(t)
					data := Dict{"source": tinyWorkflow}
					other := Dict{"source": tinyWorkflow + "\n"}
					digest := WorkflowSourceSHA256([]byte(tinyWorkflow))
					if h == WorkflowPolicyHive {
						data = Dict{"sha256": digest}
						other = Dict{"sha256": digest, "allow_manual": true}
					}
					if scenario != "different" {
						other = data
					}
					metadata := UsrMtd{Enabled: true}
					if scenario == "metadata-only" {
						metadata.Comment = "other writer"
					}
					key := h + "/" + testOID
					ms.CustomHandlers["/v1/hive/"+key+"/inv"] = func(w http.ResponseWriter, r *http.Request) {
						if r.Method == http.MethodPost {
							ms.mu.Lock()
							if ms.HiveStore[key] == nil {
								ms.HiveStore[key] = map[string]HiveData{}
							}
							if _, ok := ms.HiveStore[key]["inv"]; !ok {
								ms.HiveStore[key]["inv"] = HiveData{Data: other, SysMtd: SysMtd{Etag: "competing"}, UsrMtd: metadata}
							}
							ms.mu.Unlock()
						}
						ms.handleHive(w, r)
					}
					var err error
					if mode == "sync" {
						cfg := OrgConfig{Version: OrgConfigLatestVersion, Hives: orgSyncHives{h: {"inv": {Data: data, UsrMtd: UsrMtd{Enabled: true}}}}}
						_, err = org.SyncPush(cfg, WithWorkflowSync(SyncOptions{}, h == WorkflowHive, h == WorkflowPolicyHive))
					} else if h == WorkflowHive {
						err = org.WorkflowPutSource("inv", []byte(tinyWorkflow), "", nil)
					} else {
						err = org.WorkflowPutPolicy("inv", WorkflowPolicy{SHA256: digest}, "", nil)
					}
					if scenario == "identical" {
						require.NoError(t, err)
					} else if mode == "sync" {
						require.ErrorContains(t, err, "ETAG_MISMATCH")
					} else {
						require.ErrorIs(t, err, ErrWorkflowRecordExists)
					}
					require.Equal(t, "competing", ms.HiveStore[key]["inv"].SysMtd.Etag)
					require.EqualValues(t, other, ms.HiveStore[key]["inv"].Data)
					require.Equal(t, metadata, ms.HiveStore[key]["inv"].UsrMtd)
				})
			}
		}
	}
}
