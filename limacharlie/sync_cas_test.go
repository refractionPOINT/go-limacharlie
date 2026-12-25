package limacharlie

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The listing is the diff baseline, not a later Get of the changed record.
func TestSyncNativeCASConflict(t *testing.T) {
	for _, hive := range OptInSyncHives {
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
			_, err := org.syncHive(orgSyncHives{hive: {"default": {Data: Dict{"value": "desired"}}}}, SyncOptions{SyncHives: map[string]bool{hive: true}}, nil, &SyncPushReport{})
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
		write := func(hd SyncHiveData, etag string) error {
			_, err := org.writeCASHive(ha, hd, etag)
			return err
		}
		require.NoError(t, write(SyncHiveData{Data: Dict{"keep": "original"}}, ""))
		// A second create does not overwrite the record.
		require.ErrorContains(t, write(SyncHiveData{Data: Dict{"keep": "bad"}}, ""), "ETAG_MISMATCH")
		record := ms.HiveStore[hive+"/"+testOID]["default"]
		require.Equal(t, "original", record.Data["keep"])
		// A stale version fails; the current one succeeds.
		require.ErrorContains(t, write(SyncHiveData{Data: Dict{"keep": "bad"}, writeVersion: record.SysMtd.WriteVersion}, "stale"), "ETAG_MISMATCH")
		require.NoError(t, write(SyncHiveData{Data: Dict{"keep": "updated"}, writeVersion: record.SysMtd.WriteVersion}, record.SysMtd.Etag))
	}
}

func TestSyncConditionalHiveWriteProtocol(t *testing.T) {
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
			require.NotEmpty(t, created.Get("etag"))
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
			require.NotEmpty(t, updated.Get("etag"))
			require.False(t, updated.Has("sys_mtd"))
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

// Even a committed write with a lost reply must not be replayed or
// silently counted as a success based on a later read.
func TestSyncCASTimeout(t *testing.T) {
	for _, hive := range append(slices.Clone(OptInSyncHives), "cloud_sensor") {
		t.Run(hive, func(t *testing.T) {
			ms, org := setupMock(t)
			var attempts atomic.Int32
			ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				ms.handleHive(httptest.NewRecorder(), r)
				w.WriteHeader(http.StatusGatewayTimeout)
			}
			_, err := org.writeCASHive(HiveArgs{HiveName: hive, Key: "default", PartitionKey: testOID}, SyncHiveData{Data: Dict{"message": "original"}}, "")
			var failure RESTError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 504, failure.StatusCode())
			require.EqualValues(t, 1, attempts.Load())
			require.Equal(t, "original", ms.HiveStore[hive+"/"+testOID]["default"].Data["message"])
		})
	}
}
