package limacharlie

import (
	"bytes"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The listing is the diff baseline, not a later Get of the changed record.
func TestSyncNativeCASConflict(t *testing.T) {
	for _, hive := range OptInSyncHives {
		if hive == WorkflowPolicyHive {
			continue
		} // Policy CAS requires a live reviewed release, covered in the fleet suite.
		t.Run(hive, func(t *testing.T) {
			ms, org := setupMock(t)
			key := hive + "/" + testOID
			ms.HiveStore[key] = map[string]HiveData{"default": {Data: Dict{"value": "concurrent"}, SysMtd: SysMtd{Etag: "new-version"}}}
			forms := make(chan string, 1)
			ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && !strings.HasSuffix(req.URL.Path, "/data") {
					w.Header().Set("Content-Type", "application/json")
					// The store has advanced since the snapshot used for the diff.
					w.Write([]byte(`{"default":{"data":{"value":"old"},"usr_mtd":{},"sys_mtd":{"etag":"listed-version","write_version":"listed-stamp"}}}`))
					return
				}
				if req.Method == http.MethodGet {
					ms.handleHive(w, req)
					return
				}
				body, _ := io.ReadAll(req.Body)
				form, _ := url.ParseQuery(string(body))
				forms <- form.Get("etag")
				req.Body = io.NopCloser(bytes.NewReader(body))
				ms.handleHive(w, req)
			}
			_, err := org.syncHive(orgSyncHives{hive: {"default": {Data: Dict{"value": "desired"}}}}, SyncOptions{SyncHives: map[string]bool{hive: true}}, nil)
			require.ErrorContains(t, err, "ETAG_MISMATCH")
			select {
			case etag := <-forms:
				require.Equal(t, "listed-version", etag)
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for CAS request form")
			}
			require.Equal(t, "concurrent", ms.HiveStore[key]["default"].Data["value"])
		})
	}
}

func TestSyncNativeCASCreateAndUpdate(t *testing.T) {
	ms, org := setupMock(t)
	for _, hive := range OptInSyncHives {
		ha := HiveArgs{HiveName: hive, PartitionKey: testOID, Key: "default"}
		require.NoError(t, org.writeCASHive(ha, SyncHiveData{Data: Dict{"keep": "original"}}, ""))
		// A second create does not overwrite the record.
		require.ErrorContains(t, org.writeCASHive(ha, SyncHiveData{Data: Dict{"keep": "bad"}}, ""), "ETAG_MISMATCH")
		record := ms.HiveStore[hive+"/"+testOID]["default"]
		require.Equal(t, "original", record.Data["keep"])
		// A stale version fails; the current one succeeds.
		require.ErrorContains(t, org.writeCASHive(ha, SyncHiveData{Data: Dict{"keep": "bad"}, writeVersion: record.SysMtd.WriteVersion}, "stale"), "ETAG_MISMATCH")
		require.NoError(t, org.writeCASHive(ha, SyncHiveData{Data: Dict{"keep": "updated"}, writeVersion: record.SysMtd.WriteVersion}, record.SysMtd.Etag))
	}
}

func TestSyncNonCASHiveWriteProtocol(t *testing.T) {
	for _, hive := range KnownHives {
		t.Run(hive, func(t *testing.T) {
			ms, org := setupMock(t)
			posts := make(chan url.Values, 3)
			ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost {
					body, _ := io.ReadAll(req.Body)
					form, _ := url.ParseQuery(string(body))
					posts <- form
					req.Body = io.NopCloser(bytes.NewReader(body))
				}
				ms.handleHive(w, req)
			}
			opts := SyncOptions{SyncHives: map[string]bool{hive: true}}
			cfg := OrgConfig{Version: 3, Hives: orgSyncHives{hive: {"default": {Data: Dict{"value": "old"}}}}}
			_, err := org.SyncPush(cfg, opts)
			require.NoError(t, err)
			var created url.Values
			select {
			case created = <-posts:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for created request form")
			}
			require.False(t, created.Has("etag"))
			require.True(t, created.Has("gzdata"))
			cfg.Hives[hive]["default"] = SyncHiveData{Data: Dict{"value": "new"}}
			_, err = org.SyncPush(cfg, opts)
			require.NoError(t, err)
			var updated url.Values
			select {
			case updated = <-posts:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for updated request form")
			}
			require.False(t, updated.Has("etag"))
			require.True(t, updated.Has("sys_mtd"))
			require.True(t, updated.Has("data"))
			require.False(t, updated.Has("gzdata"))
			cfg.Hives[hive]["default"] = SyncHiveData{UsrMtd: UsrMtd{Comment: "metadata"}}
			_, err = org.SyncPush(cfg, opts)
			require.NoError(t, err)
			var metadata url.Values
			select {
			case metadata = <-posts:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for metadata request form")
			}
			require.True(t, metadata.Has("etag"))
			require.False(t, metadata.Has("data"))
			require.False(t, metadata.Has("gzdata"))
			require.Equal(t, "new", ms.HiveStore[hive+"/"+testOID]["default"].Data["value"])
		})
	}
}

// A timeout can hide a committed write. Verify the data and metadata without replay.
func TestSyncCASTimeoutReadback(t *testing.T) {
	for _, hive := range OptInSyncHives {
		for _, scenario := range []string{"committed", "data changed", "metadata changed", "read denied"} {
			t.Run(hive+"/"+scenario, func(t *testing.T) {
				t.Parallel()
				ms, org := setupMock(t)
				org.client.gatewayTimeoutRetryDelay = time.Millisecond
				key := hive + "/" + testOID
				ms.HiveStore[key] = map[string]HiveData{"default": {Data: Dict{"value": "old"}, SysMtd: SysMtd{Etag: "listed", WriteVersion: "listed-stamp"}}}
				attempts := make(chan string, 4)
				first := true
				ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, req *http.Request) {
					if req.Method == http.MethodPost {
						attempts <- "write"
						if first {
							first = false
							// Commit through the enforcing mock, then lose the response.
							ms.handleHive(httptest.NewRecorder(), req)
							ms.mu.Lock()
							rec := ms.HiveStore[key]["default"]
							if scenario == "data changed" {
								rec.Data = Dict{"value": "concurrent"}
							}
							if scenario == "metadata changed" {
								rec.UsrMtd.Comment = "concurrent"
							}
							ms.HiveStore[key]["default"] = rec
							ms.mu.Unlock()
							w.WriteHeader(http.StatusGatewayTimeout)
							return
						}
					} else if strings.HasSuffix(req.URL.Path, "/data") {
						attempts <- "readback"
						if scenario == "read denied" {
							ms.writeError(w, http.StatusForbidden, "DENIED")
							return
						}
					}
					ms.handleHive(w, req)
				}
				desired := SyncHiveData{writeVersion: "listed-stamp", Data: Dict{"value": "desired"}, UsrMtd: UsrMtd{Enabled: true, Expiry: 1900000000, Tags: []string{"fictional"}, Comment: "authored"}}
				switch hive {
				case WorkflowHive:
					desired.Data = Dict{"version": 2, "candidate_artifact_sha256": strings.Repeat("a", 64), "profiles": Dict{}}
				case WorkflowPolicyHive:
					desired.Data = Dict{"version": 2, "approved_artifact_sha256": strings.Repeat("a", 64), "bindings_sha256": strings.Repeat("b", 64)}
				}
				err := org.writeCASHive(HiveArgs{HiveName: hive, PartitionKey: testOID, Key: "default"}, desired, "listed")
				if scenario == "committed" && hive != WorkflowHive && hive != WorkflowPolicyHive {
					require.NoError(t, err)
				} else {
					require.True(t, IsWorkflowOutcomeUnknown(err))
				}
				expectedCalls := []string{"write", "readback"}
				if hive == WorkflowHive || hive == WorkflowPolicyHive {
					expectedCalls = expectedCalls[:1]
				}
				for i, expected := range expectedCalls {
					select {
					case actual := <-attempts:
						require.Equal(t, expected, actual)
					case <-time.After(5 * time.Second):
						t.Fatalf("timed out waiting for request %d (%s)", i+1, expected)
					}
				}
				require.Empty(t, attempts) // No write with a refreshed ETag.
				ms.mu.Lock()
				stored := ms.HiveStore[key]["default"]
				ms.mu.Unlock()
				if scenario == "data changed" {
					require.Equal(t, "concurrent", stored.Data["value"])
				} else {
					require.True(t, workflowEqual(desired.Data, stored.Data))
				}
				if scenario == "metadata changed" {
					require.Equal(t, "concurrent", stored.UsrMtd.Comment)
				} else {
					require.Equal(t, "authored", stored.UsrMtd.Comment)
				}
			})
		}
	}
}
