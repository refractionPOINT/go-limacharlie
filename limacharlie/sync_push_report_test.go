package limacharlie

import (
	"errors"
	"fmt"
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
		"retriable 400":      {http.StatusBadRequest, `{"error":"lc_error_code:INVALID - cloudsec_query/b: lookup unavailable","retry":true}`},
		"server error":       {http.StatusInternalServerError, `{"exception":"boom"}`},
		"not the API":        {http.StatusBadRequest, `<html>bad gateway</html>`},
		"no error field":     {http.StatusBadRequest, `{"retry":false}`},
		"expired session":    {http.StatusUnauthorized, `{"error":"lc_error_code:UNAUTHORIZED - token expired"}`},
		"missing permission": {http.StatusBadRequest, `{"error":"lc_error_code:UNAUTHORIZED - cloudsec_query/b: needs cloudsec.set","retry":false}`},
		"concurrent writer":  {http.StatusBadRequest, `{"error":"lc_error_code:ETAG_MISMATCH - cloudsec_query/b","retry":false}`},
		"hive rate limit":    {http.StatusBadRequest, `{"error":"lc_error_code:RATE_LIMIT_EXCEEDED","retry":false}`},
		"hive permission":    {http.StatusBadRequest, `{"error":"lc_error_code:PERMISSION_ERROR","retry":false}`},
		"unknown code":       {http.StatusBadRequest, `{"error":"lc_error_code:SOMETHING_NEW - x","retry":false}`},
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

// The secret, yara and lookup records are used by sections sync cannot see
// into (D&R rules, outputs, extensions), so a refused one still stops the push,
// and nothing that may use it is written.
func TestSyncPushContinueRefusedLookupStillStops(t *testing.T) {
	ms, org := setupMock(t)
	log := &hiveReplyLog{}
	log.install(ms, []string{"lookup", "dr-general"}, func(method, hive, key string) (int, string) {
		if hive == "lookup" && key == "bad" {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{
		"lookup": SyncHiveConfigData{
			"bad":  {Data: Dict{"lookup_data": Dict{"x": Dict{}}}, UsrMtd: UsrMtd{Enabled: true}},
			"good": {Data: Dict{"lookup_data": Dict{"y": Dict{}}}, UsrMtd: UsrMtd{Enabled: true}},
		},
		"dr-general": SyncHiveConfigData{
			"rule": {Data: Dict{"detect": Dict{"op": "lookup", "resource": "hive://lookup/bad"}}, UsrMtd: UsrMtd{Enabled: true}},
		},
	}}
	_, report, err := org.SyncPushWithReport(cfg, continueOpts("lookup", "dr-general"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "lookup/bad: invalid record")
	require.Empty(t, log.list())
	require.False(t, report.IsPartial())
}

// A hive record that names a record refused earlier in the push
// (hive://<hive>/<key>) is skipped.
func TestSyncPushContinueSkipsHiveReferences(t *testing.T) {
	ms, org := setupMock(t)
	log := &hiveReplyLog{}
	log.install(ms, []string{"cloud_sensor", "external_adapter"}, func(method, hive, key string) (int, string) {
		if hive == "cloud_sensor" && key == "bad" {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{
		"cloud_sensor": SyncHiveConfigData{
			"bad": {Data: Dict{"n": "bad"}, UsrMtd: UsrMtd{Enabled: true}},
		},
		"external_adapter": SyncHiveConfigData{
			"uses-bad": {Data: Dict{"cfg": []interface{}{Dict{"src": "hive://cloud_sensor/bad"}}}, UsrMtd: UsrMtd{Enabled: true}},
			"other":    {Data: Dict{"src": "hive://cloud_sensor/fine"}, UsrMtd: UsrMtd{Enabled: true}},
		},
	}}
	_, report, err := org.SyncPushWithReport(cfg, continueOpts("cloud_sensor", "external_adapter"))
	require.NoError(t, err)
	require.Equal(t, []string{"POST external_adapter/other"}, log.list())
	require.Equal(t, []SyncSkippedRecord{{Hive: "external_adapter", Key: "uses-bad", Operation: SyncRecordAdd,
		DependsOn: []string{"cloud_sensor/bad"}}}, report.Skipped)
}

// In a forced push, a record of an earlier hive is not removed while a record
// of a later hive that still uses it was refused, secrets included.
func TestSyncPushContinueForcedRemovalAcrossHives(t *testing.T) {
	ms, org := setupMock(t)
	ms.HiveStore["cloud_sensor/"+testOID] = map[string]HiveData{
		"old":   {Data: Dict{"n": "old"}, UsrMtd: UsrMtd{Enabled: true}},
		"stale": {Data: Dict{"n": "stale"}, UsrMtd: UsrMtd{Enabled: true}},
	}
	ms.HiveStore["secret/"+testOID] = map[string]HiveData{
		"key": {Data: Dict{"secret": "s"}, UsrMtd: UsrMtd{Enabled: true}},
	}
	ms.HiveStore["external_adapter/"+testOID] = map[string]HiveData{
		"x": {Data: Dict{"src": "hive://cloud_sensor/old", "auth": "hive://secret/key"}, UsrMtd: UsrMtd{Enabled: true}},
	}
	log := &hiveReplyLog{}
	log.install(ms, []string{"secret", "cloud_sensor", "external_adapter"}, func(method, hive, key string) (int, string) {
		if method == http.MethodPost && hive == "external_adapter" && key == "x" {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	// The config drops cloud_sensor/old, cloud_sensor/stale and secret/key,
	// and changes x to stop using them; the update of x is refused.
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{
		"secret":           SyncHiveConfigData{"other": {Data: Dict{"secret": "o"}, UsrMtd: UsrMtd{Enabled: true}}},
		"cloud_sensor":     SyncHiveConfigData{},
		"external_adapter": SyncHiveConfigData{"x": {Data: Dict{"src": "none"}, UsrMtd: UsrMtd{Enabled: true}}},
	}}
	opts := continueOpts("secret", "cloud_sensor", "external_adapter")
	opts.IsForce = true
	_, report, err := org.SyncPushWithReport(cfg, opts)
	require.NoError(t, err)
	require.Equal(t, []string{"POST secret/other", "DELETE cloud_sensor/stale"}, log.list())
	require.Equal(t, []SyncSkippedRecord{
		// Removals run in the reverse of the hive order.
		{Hive: "secret", Key: "key", Operation: SyncRecordRemove, DependsOn: []string{"external_adapter/x"}},
		{Hive: "cloud_sensor", Key: "old", Operation: SyncRecordRemove, DependsOn: []string{"external_adapter/x"}},
	}, report.Skipped)
	require.Contains(t, ms.HiveStore["secret/"+testOID], "key")
	require.Contains(t, ms.HiveStore["cloud_sensor/"+testOID], "old")
}

// A forced push with an empty secret section: a refused removal of a secret
// leaves it in place and is reported; a refused secret write in the pass over
// every hive would still stop the push (strictSyncHives).
func TestSyncPushContinueForcedEmptySecretSection(t *testing.T) {
	ms, org := setupMock(t)
	ms.HiveStore["secret/"+testOID] = map[string]HiveData{
		"a": {Data: Dict{"secret": "a"}, UsrMtd: UsrMtd{Enabled: true}},
		"b": {Data: Dict{"secret": "b"}, UsrMtd: UsrMtd{Enabled: true}},
	}
	log := &hiveReplyLog{}
	log.install(ms, []string{"secret"}, func(method, hive, key string) (int, string) {
		if method == http.MethodDelete && key == "a" {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	opts := continueOpts("secret")
	opts.IsForce = true
	_, report, err := org.SyncPushWithReport(OrgConfig{Version: 3, Hives: orgSyncHives{"secret": SyncHiveConfigData{}}}, opts)
	require.NoError(t, err)
	require.Equal(t, []string{"DELETE secret/b"}, log.list())
	require.Len(t, report.Refused, 1)
	require.Equal(t, SyncRecordRemove, report.Refused[0].Operation)
	require.Contains(t, ms.HiveStore["secret/"+testOID], "a")
}

// A record found to stay only during the removals (its own removal refused, or
// a chain of stale records) keeps what it uses: stale records are removed
// before the stale records they use.
func TestSyncPushContinueRemovalKeepsWhatAStayingRecordUses(t *testing.T) {
	ms, org := setupMock(t)
	ms.HiveStore["lookup/"+testOID] = map[string]HiveData{
		"x": {Data: Dict{"lookup_data": Dict{}}, UsrMtd: UsrMtd{Enabled: true}},
	}
	ms.HiveStore["secret/"+testOID] = map[string]HiveData{
		"k": {Data: Dict{"secret": "s"}, UsrMtd: UsrMtd{Enabled: true}},
	}
	ms.HiveStore["dr-general/"+testOID] = map[string]HiveData{
		// Its removal is refused; it uses lookup/x.
		"r": {Data: Dict{"detect": Dict{"resource": "hive://lookup/x"}}, UsrMtd: UsrMtd{Enabled: true}},
	}
	ms.HiveStore["cloud_sensor/"+testOID] = map[string]HiveData{
		// a uses b, b uses secret/k; the refused external_adapter/x uses a.
		"a": {Data: Dict{"next": "hive://cloud_sensor/b"}, UsrMtd: UsrMtd{Enabled: true}},
		"b": {Data: Dict{"auth": "hive://secret/k"}, UsrMtd: UsrMtd{Enabled: true}},
		"z": {Data: Dict{"n": "z"}, UsrMtd: UsrMtd{Enabled: true}},
	}
	ms.HiveStore["external_adapter/"+testOID] = map[string]HiveData{
		"x": {Data: Dict{"src": "hive://cloud_sensor/a"}, UsrMtd: UsrMtd{Enabled: true}},
	}
	hives := []string{"lookup", "secret", "dr-general", "cloud_sensor", "external_adapter"}
	log := &hiveReplyLog{}
	log.install(ms, hives, func(method, hive, key string) (int, string) {
		if (method == http.MethodDelete && hive == "dr-general" && key == "r") ||
			(method == http.MethodPost && hive == "external_adapter" && key == "x") {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		return 0, ""
	})
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{
		"lookup": SyncHiveConfigData{}, "secret": SyncHiveConfigData{}, "dr-general": SyncHiveConfigData{},
		"cloud_sensor":     SyncHiveConfigData{},
		"external_adapter": SyncHiveConfigData{"x": {Data: Dict{"src": "none"}, UsrMtd: UsrMtd{Enabled: true}}},
	}}
	opts := continueOpts(hives...)
	opts.IsForce = true
	_, report, err := org.SyncPushWithReport(cfg, opts)
	require.NoError(t, err)
	require.Equal(t, []string{"DELETE cloud_sensor/z"}, log.list())
	for hive, key := range map[string]string{"lookup": "x", "secret": "k", "dr-general": "r", "cloud_sensor": "a"} {
		require.Contains(t, ms.HiveStore[hive+"/"+testOID], key)
	}
	require.Contains(t, ms.HiveStore["cloud_sensor/"+testOID], "b")
	require.Equal(t, []SyncRefusedRecord{
		{Hive: "external_adapter", Key: "x", Operation: SyncRecordUpdate, Code: "INVALID", Error: "lc_error_code:INVALID - external_adapter/x: invalid record"},
		{Hive: "dr-general", Key: "r", Operation: SyncRecordRemove, Code: "INVALID", Error: "lc_error_code:INVALID - dr-general/r: invalid record"},
	}, report.Refused)
	require.Equal(t, []SyncSkippedRecord{
		{Hive: "cloud_sensor", Key: "a", Operation: SyncRecordRemove, DependsOn: []string{"external_adapter/x"}},
		{Hive: "cloud_sensor", Key: "b", Operation: SyncRecordRemove, DependsOn: []string{"cloud_sensor/a"}},
		{Hive: "secret", Key: "k", Operation: SyncRecordRemove, DependsOn: []string{"cloud_sensor/b"}},
		{Hive: "lookup", Key: "x", Operation: SyncRecordRemove, DependsOn: []string{"dr-general/r"}},
	}, report.Skipped)
}

func TestUsersFirst(t *testing.T) {
	rec := func(hive, key string, refs ...string) staleRecord {
		d := Dict{}
		for i, r := range refs {
			d[fmt.Sprintf("r%d", i)] = "hive://" + r
		}
		return staleRecord{hive: hive, key: key, stored: SyncHiveData{Data: d}}
	}
	names := func(in []staleRecord) []string {
		var out []string
		for _, r := range in {
			out = append(out, r.hive+"/"+r.key)
		}
		return out
	}
	// Given order kept where nothing is used; a user goes before what it uses;
	// a cycle is released in the given order.
	got := names(usersFirst([]staleRecord{
		rec("l", "x"), rec("d", "r", "l/x"), rec("c", "a", "c/b"), rec("c", "b"), rec("p", "1", "p/2"), rec("p", "2", "p/1"),
	}))
	require.Equal(t, []string{"d/r", "l/x", "c/a", "c/b", "p/1", "p/2"}, got)
	// A cycle that uses a record outside it goes before that record.
	require.Equal(t, []string{"c/b", "c/c", "c/a"}, names(usersFirst([]staleRecord{
		rec("c", "a"), rec("c", "b", "c/c", "c/a"), rec("c", "c", "c/b"),
	})))
	// A record that uses a cycle goes before it.
	require.Equal(t, []string{"u/0", "p/1", "p/2"}, names(usersFirst([]staleRecord{
		rec("p", "1", "p/2"), rec("p", "2", "p/1"), rec("u", "0", "p/2"),
	})))
}

func TestSyncPushReportSummaryIsBounded(t *testing.T) {
	r := SyncPushReport{Refused: []SyncRefusedRecord{}, Skipped: []SyncSkippedRecord{{Hive: "h", Key: "s", DependsOn: []string{"h/0"}}}}
	many := SyncSkippedRecord{Hive: "h", Key: "pack"}
	for i := 0; i < 3000; i++ {
		many.DependsOn = append(many.DependsOn, fmt.Sprintf("investigation_plan/t%04d", i))
	}
	one := SyncPushReport{Refused: []SyncRefusedRecord{}, Skipped: []SyncSkippedRecord{many}}
	require.Equal(t, "0 record(s) refused and 1 skipped: h/pack skipped (depends on investigation_plan/t0000, investigation_plan/t0001, "+
		"investigation_plan/t0002, investigation_plan/t0003, investigation_plan/t0004, +2995 more)", one.Summary())
	for i := 0; i < maxSummaryRecords+5; i++ {
		r.Refused = append(r.Refused, SyncRefusedRecord{Hive: "h", Key: fmt.Sprint(i), Code: "INVALID", Error: "bad"})
	}
	r.Refused[1].Error = strings.Repeat("y", 10*maxSummaryMessageLen)
	sum := r.Summary()
	require.True(t, strings.HasPrefix(sum, fmt.Sprintf("%d record(s) refused and 1 skipped: h/0 refused (INVALID): bad; ", maxSummaryRecords+5)))
	require.True(t, strings.HasSuffix(sum, "; and 6 more"))
	require.Equal(t, maxSummaryRecords+1, strings.Count(sum, "; ")+1)
	require.Contains(t, sum, "h/1 refused (INVALID): "+strings.Repeat("y", maxSummaryMessageLen)+"...;")
	require.Less(t, len(sum), maxSummaryRecords*(maxSummaryMessageLen+64))
}

// A push that stops on another failure after refusing records names both.
func TestSyncPushRefusalThenFailureNamesBoth(t *testing.T) {
	ms, org := setupMock(t)
	(&hiveReplyLog{}).install(ms, []string{"cloudsec_query"}, func(method, hive, key string) (int, string) {
		switch key {
		case "a":
			return http.StatusBadRequest, refusalBody(hive, key)
		case "b":
			return http.StatusInternalServerError, `{"exception":"boom"}`
		}
		return 0, ""
	})
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{"cloudsec_query": SyncHiveConfigData{
		"a": {Data: Dict{"n": "a"}, UsrMtd: UsrMtd{Enabled: true}},
		"b": {Data: Dict{"n": "b"}, UsrMtd: UsrMtd{Enabled: true}},
	}}}
	_, err := org.SyncPush(cfg, continueOpts("cloudsec_query"))
	require.Error(t, err)
	require.ErrorIs(t, err, ErrSyncRecordsNotApplied)
	require.Contains(t, err.Error(), "boom")
	require.Contains(t, err.Error(), "cloudsec_query/a refused (INVALID)")
}

// A forced push keeps a record that a held record still calls, reports a
// refused removal, and removes the rest.
func TestSyncPushContinueForcedRemovals(t *testing.T) {
	ms, org := setupMock(t)
	ms.HiveStore["investigation_plan/"+testOID] = map[string]HiveData{
		// a-alert stays (its update is refused) and its stored version calls y-check.
		"a-alert":  {Data: Dict{"yaml": alertSource("a-alert", "y-check")}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-a"}},
		"y-check":  {Data: Dict{"yaml": checkSource("y-check")}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-y"}},
		"stuck":    {Data: Dict{"yaml": "kind: alert\nname: stuck\n"}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-s"}},
		"gone":     {Data: Dict{"yaml": "kind: alert\nname: gone\n"}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-g"}},
		"vanished": {Data: Dict{"yaml": "kind: alert\nname: vanished\n"}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e-v"}},
	}
	log := &hiveReplyLog{}
	log.install(ms, []string{"investigation_plan"}, func(method, hive, key string) (int, string) {
		if (method == http.MethodPost && key == "a-alert") || (method == http.MethodDelete && key == "stuck") {
			return http.StatusBadRequest, refusalBody(hive, key)
		}
		if method == http.MethodDelete && key == "vanished" {
			// Another writer removed it after the listing.
			return http.StatusBadRequest, `{"error":"lc_error_code:RECORD_NOT_FOUND","retry":false}`
		}
		return 0, ""
	})
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{"investigation_plan": SyncHiveConfigData{
		"a-alert": planRecord("kind: alert\nname: a-alert\n"),
	}}}
	opts := continueOpts("investigation_plan")
	opts.IsForce = true
	ops, report, err := org.SyncPushWithReport(cfg, opts)
	require.NoError(t, err)
	require.Equal(t, []string{"DELETE investigation_plan/gone"}, log.list())
	require.Contains(t, opNames(ops), "investigation_plan/vanished add=false rm=true", "a record already gone counts as removed")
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
		{"unprocessable", 422, `{"error":"lc_error_code:INVALID - x/y: bad"}`, true, "INVALID"},
		{"bracket later in text is not a code", 400, `{"error":"lc_error_code:INVALID - x/y: value [a_b] not allowed"}`, true, "INVALID"},
		{"bracket after a later colon is not a code", 400, `{"error":"lc_error_code:INVALID - x/y: field foo: [bar] wrong"}`, true, "INVALID"},
		{"permission at the gateway", 403, `{"error":"lc_error_code:UNAUTHORIZED - access to oid requires investigation_plan.set"}`, false, ""},
		{"permission in the hive", 400, `{"error":"lc_error_code:UNAUTHORIZED - x/y: needs investigation_plan.activate","retry":false}`, false, ""},
		{"concurrent writer", 400, `{"error":"lc_error_code:ETAG_MISMATCH - x/y","retry":false}`, false, ""},
		{"hive rate limit", 400, `{"error":"lc_error_code:RATE_LIMIT_EXCEEDED","retry":false}`, false, ""},
		{"unknown hive", 400, `{"error":"lc_error_code:UNKNOWN_HIVE - nope","retry":false}`, false, ""},
		{"record gone", 400, `{"error":"lc_error_code:RECORD_NOT_FOUND","retry":false}`, false, ""},
		{"hive permission error", 400, `{"error":"lc_error_code:PERMISSION_ERROR","retry":false}`, false, ""},
		{"no schema", 400, `{"error":"lc_error_code:NO_SCHEMA_AVAILABLE","retry":false}`, false, ""},
		{"invalid record", 400, `{"error":"lc_error_code:INVALID_RECORD - x/y","retry":false}`, true, "INVALID_RECORD"},
		{"invalid expiry", 400, `{"error":"lc_error_code:INVALID_EXPIRY_TIME","retry":false}`, true, "INVALID_EXPIRY_TIME"},
		{"gateway message without a code", 400, `{"error":"site not found"}`, false, ""},
		{"not found route", 404, `{"error":"lc_error_code:INVALID - x"}`, false, ""},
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
	require.Equal(t, []string{"investigation_pack/p1", "investigation_plan/c1", "investigation_plan/c2", "secret/k"},
		recordReferences("investigation_plan", "self", Dict{"yaml": "kind: alert\ngather:\n  a:\n    use: template:c1\n  b:\n    use: p1\n" +
			"  c:\n    use: template:self\n    args: {key: \"hive://secret/k\"}\non_lease_end:\n  check: template:c2\n"}))
	require.Equal(t, []string{"lookup/l", "secret/s"}, recordReferences("dr-general", "r", Dict{
		"detect": Dict{"resource": "hive://lookup/l"}, "respond": []interface{}{map[string]interface{}{"k": "[[hive://secret/s]]"}},
		"self": "hive://dr-general/r",
	}))
	checks, packs = investigationRecordRefs(Dict{"yaml": ":\n\t- not yaml {"})
	require.Empty(t, checks)
	require.Empty(t, packs)
}
