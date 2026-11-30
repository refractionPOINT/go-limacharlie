package limacharlie

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// hiveReplyLog wraps the mock hive endpoint for several hives: it records every
// write and delete that went through, in arrival order, and answers the ones
// refuse picks with its status and body instead.
type hiveReplyLog struct {
	mu     sync.Mutex
	events []string
}

func (l *hiveReplyLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

func (l *hiveReplyLog) install(ms *MockServer, hives []string, refuse func(method, hive, key string) (int, string)) {
	for _, hive := range hives {
		hive := hive
		ms.CustomHandlers["/v1/hive/"+hive+"/"] = func(w http.ResponseWriter, req *http.Request) {
			parts := strings.Split(strings.Trim(strings.TrimPrefix(req.URL.Path, "/v1/hive/"+hive+"/"), "/"), "/")
			if (req.Method == http.MethodPost || req.Method == http.MethodDelete) && len(parts) >= 2 {
				key := parts[1]
				if refuse != nil {
					if status, body := refuse(req.Method, hive, key); status != 0 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(status)
						_, _ = w.Write([]byte(body))
						return
					}
				}
				l.mu.Lock()
				l.events = append(l.events, req.Method+" "+hive+"/"+key)
				l.mu.Unlock()
			}
			ms.handleHive(w, req)
		}
	}
}

// What the API answers for a record the hive refuses: the bridge relays the
// hive's non-retriable INVALID as a 400.
const legacyRefusalBody = `{"error":"lc_error_code:INVALID - investigation_plan/old-check: [legacy_template_format] the template is in the old format (it has facts): rewrite it in the current one","data":null,"retry":false}`

func refusalBody(hive, key string) string {
	return `{"error":"lc_error_code:INVALID - ` + hive + `/` + key + `: invalid record","data":null,"retry":false}`
}

func continueOpts(hives ...string) SyncOptions {
	opts := SyncOptions{SyncHives: map[string]bool{}, ContinuePastRefusedRecords: true}
	for _, h := range hives {
		opts.SyncHives[h] = true
	}
	return opts
}

// With nothing refused, continuing past refusals changes nothing: the same
// writes in the same order, the same operations, an empty report.
func TestSyncPushContinueAllAppliedIsUnchanged(t *testing.T) {
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{
		"cloudsec_query": SyncHiveConfigData{
			"a": {Data: Dict{"n": "a"}, UsrMtd: UsrMtd{Enabled: true}},
			"b": {Data: Dict{"n": "b"}, UsrMtd: UsrMtd{Enabled: true}},
		},
		"investigation_plan": SyncHiveConfigData{
			"a-alert": planRecord(alertSource("a-alert", "z-check")),
			"z-check": planRecord(checkSource("z-check")),
		},
	}}
	run := func(opts SyncOptions) ([]string, []OrgSyncOperation, SyncPushReport) {
		ms, org := setupMock(t)
		log := &hiveReplyLog{}
		log.install(ms, []string{"cloudsec_query", "investigation_plan"}, nil)
		ops, report, err := org.SyncPushWithReport(cfg, opts)
		require.NoError(t, err)
		return log.list(), ops, report
	}
	strict := continueOpts("cloudsec_query", "investigation_plan")
	strict.ContinuePastRefusedRecords = false
	wantWrites, wantOps, strictReport := run(strict)
	gotWrites, gotOps, report := run(continueOpts("cloudsec_query", "investigation_plan"))
	require.Equal(t, wantWrites, gotWrites)
	require.Equal(t, wantOps, gotOps)
	require.False(t, report.IsPartial())
	require.NotNil(t, report.Refused)
	require.NotNil(t, report.Skipped)
	require.False(t, strictReport.IsPartial())

	_, org := setupMock(t)
	_, err := org.SyncPush(cfg, continueOpts("cloudsec_query", "investigation_plan"))
	require.NoError(t, err, "SyncPush of a push with nothing refused succeeds")
}

// One refused record in the middle of a hive: the records after it are
// applied, it is reported with the hive's code and message, and the push says
// it was partial.
func TestSyncPushContinuePastOneRefusedRecord(t *testing.T) {
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{
		"cloudsec_query": SyncHiveConfigData{
			"a": {Data: Dict{"n": "a"}, UsrMtd: UsrMtd{Enabled: true}},
			"b": {Data: Dict{"n": "b"}, UsrMtd: UsrMtd{Enabled: true}},
			"c": {Data: Dict{"n": "c"}, UsrMtd: UsrMtd{Enabled: true}},
		},
		"host_posture_rule": SyncHiveConfigData{
			"r": {Data: Dict{"n": "r"}, UsrMtd: UsrMtd{Enabled: true}},
		},
	}}
	refuseB := func(method, hive, key string) (int, string) {
		if hive == "cloudsec_query" && key == "b" {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	}
	hives := []string{"cloudsec_query", "host_posture_rule"}

	ms, org := setupMock(t)
	log := &hiveReplyLog{}
	log.install(ms, hives, refuseB)
	ops, report, err := org.SyncPushWithReport(cfg, continueOpts(hives...))
	require.NoError(t, err)
	require.Equal(t, []string{"POST cloudsec_query/a", "POST cloudsec_query/c", "POST host_posture_rule/r"}, log.list())
	require.Equal(t, []string{"hives/cloudsec_query/a", "hives/cloudsec_query/c", "hives/host_posture_rule/r"}, func() []string {
		var out []string
		for _, op := range ops {
			out = append(out, op.ElementType+"/"+op.ElementName)
		}
		return out
	}(), "a refused record is not listed as applied")
	require.True(t, report.IsPartial())
	require.Equal(t, []SyncRefusedRecord{{
		Hive: "cloudsec_query", Key: "b", Operation: SyncRecordAdd, Code: "INVALID",
		Error: "lc_error_code:INVALID - cloudsec_query/b: invalid record",
	}}, report.Refused)
	require.Empty(t, report.Skipped)

	// SyncPush, which has no report, never calls it a success.
	ms, org = setupMock(t)
	(&hiveReplyLog{}).install(ms, hives, refuseB)
	_, err = org.SyncPush(cfg, continueOpts(hives...))
	require.ErrorIs(t, err, ErrSyncRecordsNotApplied)
	var notApplied *SyncRecordsNotAppliedError
	require.True(t, errors.As(err, &notApplied))
	require.Equal(t, report.Refused, notApplied.Report.Refused)
	require.Contains(t, err.Error(), "cloudsec_query/b refused (INVALID)")

	// Without the option the push stops at the refused record, as it always did.
	ms, org = setupMock(t)
	log = &hiveReplyLog{}
	log.install(ms, hives, refuseB)
	strict := continueOpts(hives...)
	strict.ContinuePastRefusedRecords = false
	_, report, err = org.SyncPushWithReport(cfg, strict)
	require.Error(t, err)
	require.Contains(t, err.Error(), "cloudsec_query/b: invalid record")
	require.Equal(t, []string{"POST cloudsec_query/a"}, log.list())
	require.False(t, report.IsPartial())
}

// A check refused for its old format holds back what calls it, directly or
// through another check, and a template using a refused pack; everything else
// is applied.
func TestSyncPushContinueSkipsInvestigationDependents(t *testing.T) {
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{
		"investigation_pack": SyncHiveConfigData{
			"bad_pack":  {Data: Dict{"yaml": "name: bad_pack\n"}, UsrMtd: UsrMtd{Enabled: true}},
			"good_pack": {Data: Dict{"yaml": "name: good_pack\n"}, UsrMtd: UsrMtd{Enabled: true}},
		},
		"investigation_plan": SyncHiveConfigData{
			"old-check":   planRecord(checkSource("old-check")),
			"outer-check": planRecord(checkSource("outer-check", "old-check")),
			"ok-check":    planRecord(checkSource("ok-check")),
			"a-alert":     planRecord(alertSource("a-alert", "outer-check")),
			"b-alert":     planRecord(alertSource("b-alert", "ok-check")),
			"c-alert":     planRecord("kind: alert\nname: c-alert\ngather:\n  s:\n    use: bad_pack\n"),
			"d-alert":     planRecord("kind: alert\nname: d-alert\ngather:\n  s:\n    use: good_pack\n"),
			"e-alert": planRecord("kind: alert\nname: e-alert\ngather:\n  s:\n    op: x\n" +
				"on_lease_end:\n  check: template:old-check\n"),
		},
	}}
	hives := []string{"investigation_pack", "investigation_plan"}
	ms, org := setupMock(t)
	log := &hiveReplyLog{}
	log.install(ms, hives, func(method, hive, key string) (int, string) {
		switch hive + "/" + key {
		case "investigation_plan/old-check":
			return http.StatusBadRequest, legacyRefusalBody
		case "investigation_pack/bad_pack":
			return http.StatusBadRequest, `{"error":"lc_error_code:INVALID - investigation_pack/bad_pack: [pack_version_not_raised] raise version","retry":false}`
		}
		return 0, ""
	})
	_, report, err := org.SyncPushWithReport(cfg, continueOpts(hives...))
	require.NoError(t, err)
	require.Equal(t, []string{
		"POST investigation_pack/good_pack",
		"POST investigation_plan/ok-check",
		"POST investigation_plan/b-alert",
		"POST investigation_plan/d-alert",
	}, log.list())
	require.Equal(t, []SyncRefusedRecord{
		{Hive: "investigation_pack", Key: "bad_pack", Operation: SyncRecordAdd, Code: "pack_version_not_raised",
			Error: "lc_error_code:INVALID - investigation_pack/bad_pack: [pack_version_not_raised] raise version"},
		{Hive: "investigation_plan", Key: "old-check", Operation: SyncRecordAdd, Code: "legacy_template_format",
			Error: "lc_error_code:INVALID - investigation_plan/old-check: [legacy_template_format] the template is in the old format (it has facts): rewrite it in the current one"},
	}, report.Refused)
	require.Equal(t, []SyncSkippedRecord{
		{Hive: "investigation_plan", Key: "outer-check", Operation: SyncRecordAdd, DependsOn: []string{"investigation_plan/old-check"}},
		{Hive: "investigation_plan", Key: "a-alert", Operation: SyncRecordAdd, DependsOn: []string{"investigation_plan/outer-check"}},
		{Hive: "investigation_plan", Key: "c-alert", Operation: SyncRecordAdd, DependsOn: []string{"investigation_pack/bad_pack"}},
		{Hive: "investigation_plan", Key: "e-alert", Operation: SyncRecordAdd, DependsOn: []string{"investigation_plan/old-check"}},
	}, report.Skipped)
}

// An update that waits on a refused record is skipped as an update.
func TestSyncPushContinueSkipsDependentUpdate(t *testing.T) {
	ms, org := setupMock(t)
	ms.HiveStore["investigation_plan/"+testOID] = map[string]HiveData{
		"a-alert": {Data: Dict{"yaml": "kind: alert\nname: a-alert\n"}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-a"}},
	}
	log := &hiveReplyLog{}
	log.install(ms, []string{"investigation_plan"}, func(method, hive, key string) (int, string) {
		if key == "old-check" {
			return http.StatusBadRequest, legacyRefusalBody
		}
		return 0, ""
	})
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{"investigation_plan": SyncHiveConfigData{
		"old-check": planRecord(checkSource("old-check")),
		"a-alert":   planRecord(alertSource("a-alert", "old-check")),
	}}}
	_, report, err := org.SyncPushWithReport(cfg, continueOpts("investigation_plan"))
	require.NoError(t, err)
	require.Empty(t, log.list())
	require.Equal(t, []SyncSkippedRecord{{Hive: "investigation_plan", Key: "a-alert", Operation: SyncRecordUpdate,
		DependsOn: []string{"investigation_plan/old-check"}}}, report.Skipped)
	require.Equal(t, "kind: alert\nname: a-alert\n", ms.HiveStore["investigation_plan/"+testOID]["a-alert"].Data["yaml"], "the stored version is left as it was")
}

// A failure that is not a verdict on the record still stops the push.
func TestSyncPushContinueStillStopsOnOtherFailures(t *testing.T) {
	for name, reply := range map[string]hiveReply{
		"retriable 400":   {http.StatusBadRequest, `{"error":"lc_error_code:INVALID - cloudsec_query/b: lookup unavailable","retry":true}`},
		"server error":    {http.StatusInternalServerError, `{"exception":"boom"}`},
		"not the API":     {http.StatusBadRequest, `<html>bad gateway</html>`},
		"no error field":  {http.StatusBadRequest, `{"retry":false}`},
		"expired session": {http.StatusUnauthorized, `{"error":"lc_error_code:UNAUTHORIZED - token expired"}`},
	} {
		t.Run(name, func(t *testing.T) {
			ms, org := setupMock(t)
			log := &hiveReplyLog{}
			log.install(ms, []string{"cloudsec_query"}, func(method, hive, key string) (int, string) {
				if key == "b" {
					return reply.status, reply.body
				}
				return 0, ""
			})
			cfg := OrgConfig{Version: 3, Hives: orgSyncHives{"cloudsec_query": SyncHiveConfigData{
				"a": {Data: Dict{"n": "a"}, UsrMtd: UsrMtd{Enabled: true}},
				"b": {Data: Dict{"n": "b"}, UsrMtd: UsrMtd{Enabled: true}},
				"c": {Data: Dict{"n": "c"}, UsrMtd: UsrMtd{Enabled: true}},
			}}}
			_, report, err := org.SyncPushWithReport(cfg, continueOpts("cloudsec_query"))
			require.Error(t, err)
			require.Equal(t, []string{"POST cloudsec_query/a"}, log.list())
			require.False(t, report.IsPartial())
		})
	}
}

// The secret, yara and lookup hives are pushed twice: a refused secret is
// written once and reported once.
func TestSyncPushContinueRefusedSecretReportedOnce(t *testing.T) {
	ms, org := setupMock(t)
	log := &hiveReplyLog{}
	attempts := 0
	log.install(ms, []string{"secret"}, func(method, hive, key string) (int, string) {
		if key == "bad" {
			attempts++
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{"secret": SyncHiveConfigData{
		"bad":  {Data: Dict{"secret": "x"}, UsrMtd: UsrMtd{Enabled: true}},
		"good": {Data: Dict{"secret": "y"}, UsrMtd: UsrMtd{Enabled: true}},
	}}}
	_, report, err := org.SyncPushWithReport(cfg, continueOpts("secret"))
	require.NoError(t, err)
	require.Equal(t, 1, attempts)
	require.Equal(t, []string{"POST secret/good"}, log.list())
	require.Len(t, report.Refused, 1)
	require.Equal(t, "bad", report.Refused[0].Key)
}

// A forced push keeps a record that a held record still calls, reports a
// refused removal, and removes the rest.
func TestSyncPushContinueForcedRemovals(t *testing.T) {
	ms, org := setupMock(t)
	ms.HiveStore["investigation_plan/"+testOID] = map[string]HiveData{
		// a-alert stays (its update is refused) and its stored version calls y-check.
		"a-alert": {Data: Dict{"yaml": alertSource("a-alert", "y-check")}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-a"}},
		"y-check": {Data: Dict{"yaml": checkSource("y-check")}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-y"}},
		"stuck":   {Data: Dict{"yaml": "kind: alert\nname: stuck\n"}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-s"}},
		"gone":    {Data: Dict{"yaml": "kind: alert\nname: gone\n"}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-g"}},
	}
	log := &hiveReplyLog{}
	log.install(ms, []string{"investigation_plan"}, func(method, hive, key string) (int, string) {
		if (method == http.MethodPost && key == "a-alert") || (method == http.MethodDelete && key == "stuck") {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{"investigation_plan": SyncHiveConfigData{
		"a-alert": planRecord("kind: alert\nname: a-alert\n"),
	}}}
	opts := continueOpts("investigation_plan")
	opts.IsForce = true
	_, report, err := org.SyncPushWithReport(cfg, opts)
	require.NoError(t, err)
	require.Equal(t, []string{"DELETE investigation_plan/gone"}, log.list())
	require.Equal(t, []SyncRefusedRecord{
		{Hive: "investigation_plan", Key: "a-alert", Operation: SyncRecordUpdate, Code: "INVALID", Error: "lc_error_code:INVALID - investigation_plan/a-alert: invalid record"},
		{Hive: "investigation_plan", Key: "stuck", Operation: SyncRecordRemove, Code: "INVALID", Error: "lc_error_code:INVALID - investigation_plan/stuck: invalid record"},
	}, report.Refused)
	require.Equal(t, []SyncSkippedRecord{
		{Hive: "investigation_plan", Key: "y-check", Operation: SyncRecordRemove, DependsOn: []string{"investigation_plan/a-alert"}},
	}, report.Skipped)
	require.Contains(t, ms.HiveStore["investigation_plan/"+testOID], "y-check")
}

// A dry run writes nothing, so it has nothing to report.
func TestSyncPushContinueDryRunReportsNothing(t *testing.T) {
	ms, org := setupMock(t)
	(&hiveReplyLog{}).install(ms, []string{"investigation_plan"}, func(method, hive, key string) (int, string) {
		return http.StatusBadRequest, legacyRefusalBody
	})
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{"investigation_plan": SyncHiveConfigData{
		"old-check": planRecord(checkSource("old-check")),
		"a-alert":   planRecord(alertSource("a-alert", "old-check")),
	}}}
	opts := continueOpts("investigation_plan")
	opts.IsDryRun = true
	ops, report, err := org.SyncPushWithReport(cfg, opts)
	require.NoError(t, err)
	require.Len(t, ops, 2)
	require.False(t, report.IsPartial())
}

func TestRecordRefusal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		refused bool
		code    string
	}{
		{"hive reason code", 400, legacyRefusalBody, true, "legacy_template_format"},
		{"api code only", 400, `{"error":"lc_error_code:INVALID - dr-general/x: invalid rule","retry":false}`, true, "INVALID"},
		{"no retry field", 400, `{"error":"lc_error_code:INVALID - x/y: bad"}`, true, "INVALID"},
		{"policy envelope", 400, `{"error_code":"policy_enum","error":"unsupported field value","path":"/autonomy/x"}`, true, "policy_enum"},
		{"permission", 403, `{"error":"lc_error_code:UNAUTHORIZED - access to oid requires investigation_plan.set"}`, true, "UNAUTHORIZED"},
		{"plain message", 400, `{"error":"missing_arg"}`, true, "HTTP_400"},
		{"bracket later in text is not a code", 400, `{"error":"lc_error_code:INVALID - x/y: value [a_b] not allowed"}`, true, "INVALID"},
		{"retriable", 400, `{"error":"lc_error_code:INVALID - x","retry":true}`, false, ""},
		{"unauthorized session", 401, `{"error":"lc_error_code:UNAUTHORIZED - expired"}`, false, ""},
		{"rate limit", 429, `{"error":"slow down"}`, false, ""},
		{"timeout", 408, `{"error":"timeout"}`, false, ""},
		{"server", 500, `{"error":"boom"}`, false, ""},
		{"not json", 400, `nope`, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := RESTError{s: "x", status: tc.status, body: tc.body}
			code, _, refused := recordRefusal(err)
			require.Equal(t, tc.refused, refused)
			require.Equal(t, tc.code, code)
		})
	}
	_, _, refused := recordRefusal(errors.New("api error: 400"))
	require.False(t, refused, "only an API answer can refuse a record")
}

func TestInvestigationRecordRefs(t *testing.T) {
	checks, packs := investigationRecordRefs(Dict{"yaml": "kind: alert\ngather:\n  a:\n    use: template:c1\n  b:\n    use: p1\n  c:\n    use: p1\n" +
		"on_lease_end:\n  check: template:c2\n"})
	require.Equal(t, []string{"c1", "c2"}, checks)
	require.Equal(t, []string{"p1"}, packs)
	checks, packs = investigationRecordRefs(Dict{"yaml": ":\n\t- not yaml {"})
	require.Empty(t, checks)
	require.Empty(t, packs)
}
