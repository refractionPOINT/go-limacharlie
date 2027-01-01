package limacharlie

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// Every hive in KnownHives must be selected by SyncAll(), and vice versa, so a
// hive added to one list cannot silently be missing from a full export.
func TestSyncAllMatchesKnownHives(t *testing.T) {
	all := SyncAll().SyncHives
	require.Len(t, all, len(KnownHives))
	for _, hive := range KnownHives {
		require.True(t, all[hive], "%s is in KnownHives but not selected by SyncAll", hive)
	}
	for _, hive := range []string{"endpoint_control_policy", "endpoint_control_rule", "app_control_policy", "app_control_rule"} {
		require.Contains(t, KnownHives, hive)
	}
}

// endpointControlHives are in the order sync applies them. The record types
// that Endpoint Control replaces keep syncing next to it, so that nobody's
// files break.
var endpointControlHives = []string{"endpoint_control_policy", "endpoint_control_rule", "app_control_policy", "app_control_rule"}

func seedEndpointControl(ms *MockServer) {
	ms.HiveStore["endpoint_control_policy/"+testOID] = map[string]HiveData{
		"workstations": {
			Data: Dict{
				"priority": 100, "platforms": []interface{}{"windows"}, "tags": []interface{}{"workstations"},
				"programs": Dict{"mode": "audit", "default": "block"},
				"network":  Dict{"mode": "enforcing", "inbound": "block", "outbound": "allow"},
			},
			UsrMtd: UsrMtd{Enabled: true, Tags: []string{"managed"}, Comment: "IaC policy"},
		},
	}
	ms.HiveStore["endpoint_control_rule/"+testOID] = map[string]HiveData{
		"block-range": {
			Data: Dict{
				"apps": "any",
				"network": Dict{"block": []interface{}{
					"bad.example.com",
					Dict{"remote": []interface{}{"203.0.113.0/24"}, "ports": []interface{}{"443", 53}, "except": Dict{"remote": []interface{}{"203.0.113.10"}}},
					Dict{"remote": []interface{}{Dict{"lookup": "blocklist"}}},
				}},
				"active_from": "2027-01-01T00:00:00Z",
				"schedule":    Dict{"windows": []interface{}{Dict{"days": []interface{}{"mon"}, "start": "09:00", "end": "17:00"}}},
			},
			UsrMtd: UsrMtd{Enabled: true, Tags: []string{}, Expiry: 1893456000000},
		},
	}
	ms.HiveStore["app_control_policy/"+testOID] = map[string]HiveData{
		"old": {Data: Dict{"mode": "permissive", "stance": "allowlist"}, UsrMtd: UsrMtd{Enabled: true, Tags: []string{}}},
	}
	ms.HiveStore["app_control_rule/"+testOID] = map[string]HiveData{
		"old-tool": {Data: Dict{"action": "deny", "kind": "path", "value": `C:\tools\tool.exe`}, UsrMtd: UsrMtd{Enabled: true, Tags: []string{}}},
	}
}

func TestSyncEndpointControlHivesRoundTrip(t *testing.T) {
	source, sourceOrg := setupMock(t)
	seedEndpointControl(source)
	opts := SyncOptions{SyncHives: map[string]bool{}, IncludeLoader: LocalFileIncludeLoader}
	for _, hive := range endpointControlHives {
		opts.SyncHives[hive] = true
	}
	fetched, err := sourceOrg.SyncFetch(opts)
	require.NoError(t, err)
	path := writeConfig(t, fetched)

	target, targetOrg := setupMock(t)
	_, err = targetOrg.SyncPushFromFiles(path, opts)
	require.NoError(t, err)
	for _, hive := range endpointControlHives {
		require.Len(t, target.HiveStore[hive+"/"+testOID], 1, "%s not pushed", hive)
		for name, want := range source.HiveStore[hive+"/"+testOID] {
			got := target.HiveStore[hive+"/"+testOID][name]
			wantData, err := json.Marshal(want.Data)
			require.NoError(t, err)
			gotData, err := json.Marshal(got.Data)
			require.NoError(t, err)
			require.JSONEq(t, string(wantData), string(gotData), "%s/%s data", hive, name)
			require.Equal(t, want.UsrMtd, got.UsrMtd, "%s/%s usr_mtd", hive, name)
		}
	}

	target.ResetCalls()
	_, err = targetOrg.SyncPushFromFiles(path, opts)
	require.NoError(t, err)
	require.Empty(t, hiveWrites(target), "a repeated push must not rewrite any record")
}

// Deleting an Endpoint Control policy takes machines out of protection, so a
// forced push with files from before the new record types must leave the new
// records alone.
func TestSyncForceWithOldAppControlFilesKeepsEndpointControl(t *testing.T) {
	ms, org := setupMock(t)
	seedEndpointControl(ms)
	opts := SyncAll()
	conf := OrgConfig{Version: 3, Hives: orgSyncHives{"app_control_policy": {}, "app_control_rule": {}}}
	_, err := org.SyncPushFromFiles(writeConfig(t, conf), SyncOptions{SyncHives: opts.SyncHives, IsForce: true, IncludeLoader: LocalFileIncludeLoader})
	require.NoError(t, err)
	require.Empty(t, ms.HiveStore["app_control_policy/"+testOID])
	require.Len(t, ms.HiveStore["endpoint_control_policy/"+testOID], 1)
	require.Len(t, ms.HiveStore["endpoint_control_rule/"+testOID], 1)
}

// A region without the new record types, or one that no longer has the old
// ones, still backs up everything else.
func TestSyncFetchSkipsEndpointControlTypesTheRegionLacks(t *testing.T) {
	unknown := hiveReply{http.StatusBadRequest, `{"error":"lc_error_code:UNKNOWN_HIVE - unknown hive"}`}
	for _, missing := range [][]string{endpointControlHives[:2], endpointControlHives[2:]} {
		org := newHiveFetchOrg(t, map[string]hiveReply{missing[0]: unknown, missing[1]: unknown})
		hives := map[string]bool{}
		for _, hive := range endpointControlHives {
			hives[hive] = true
		}
		conf, report, err := org.SyncFetchWithReport(SyncOptions{SyncHives: hives})
		require.NoError(t, err)
		require.Len(t, report.SkippedHives, 2)
		for i, skipped := range report.SkippedHives {
			require.Equal(t, missing[i], skipped.Hive)
			require.Equal(t, SyncSkipReasonUnknownHive, skipped.Reason)
		}
		require.Len(t, conf.Hives, 2)
	}
}
