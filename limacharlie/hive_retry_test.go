package limacharlie

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// failFirstHivePost answers the first POST under /v1/hive with a 504 and lets
// the mock handle everything else, counting the POSTs.
func failFirstHivePost(ms *MockServer, path string, handler http.HandlerFunc) *atomic.Int32 {
	var posts atomic.Int32
	ms.CustomHandlers[path] = func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && posts.Add(1) == 1 {
			http.Error(w, `{"error":"gateway timeout"}`, http.StatusGatewayTimeout)
			return
		}
		handler(w, req)
	}
	return &posts
}

func TestHivePlainWritesRetryAfterGatewayTimeout(t *testing.T) {
	ms, org := setupMock(t)
	org.client.gatewayTimeoutRetryDelay = time.Millisecond
	posts := failFirstHivePost(ms, "/v1/hive/", ms.handleHive)
	h := NewHiveClient(org)
	args := HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "plain", Data: Dict{"v": "1"}}

	resp, err := h.Add(args)
	require.NoError(t, err)
	require.Equal(t, int32(2), posts.Load())
	require.Equal(t, "plain", resp.Name)
	require.NotEmpty(t, resp.Guid)

	posts.Store(0)
	args.Data = Dict{"v": "2"}
	_, err = h.Update(args)
	require.NoError(t, err)
	require.Equal(t, int32(2), posts.Load())
	require.Equal(t, "2", ms.HiveStore["dr-general/"+testOID]["plain"].Data["v"])
}

func TestHiveConditionalWriteIsSentOnce(t *testing.T) {
	ms, org := setupMock(t)
	org.client.gatewayTimeoutRetryDelay = time.Millisecond
	posts := failFirstHivePost(ms, "/v1/hive/", ms.handleHive)
	ha := HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "cas"}

	err := org.writeCASHive(ha, SyncHiveData{Data: Dict{"v": "1"}}, "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "504")
	require.Equal(t, int32(1), posts.Load())
	_, exists := ms.HiveStore["dr-general/"+testOID]["cas"]
	require.False(t, exists)
}

// A plain write accepts the acknowledgement the API gives; a conditional one
// needs a complete receipt for the record it wrote.
func TestHiveWriteReceiptCheckOnlyForConditionalWrites(t *testing.T) {
	ms, org := setupMock(t)
	var posts atomic.Int32
	ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			ms.handleHive(w, req)
			return
		}
		posts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true}`))
	}
	h := NewHiveClient(org)
	args := HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r", Data: Dict{"v": "1"}}
	_, err := h.Add(args)
	require.NoError(t, err)

	err = org.writeCASHive(HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r"}, SyncHiveData{Data: Dict{"v": "1"}}, "")
	require.ErrorIs(t, err, ErrHiveWriteOutcomeUnknown)
	require.Equal(t, int32(2), posts.Load())
}

func TestHiveBatchRetriesOnlyWithoutConditions(t *testing.T) {
	record := RecordID{Hive: HiveID{Name: "dr-general", Partition: PartitionID(testOID)}, Name: "b"}
	cases := []struct {
		name      string
		batch     func(b *HiveBatch)
		wantPosts int32
		wantErr   bool
	}{
		{"plain", func(b *HiveBatch) {
			b.SetRecord(record, ConfigRecordMutation{Data: Dict{"v": "1"}, UsrMtd: &UsrMtd{}})
		}, 2, false},
		{"etag", func(b *HiveBatch) {
			b.SetRecord(record, ConfigRecordMutation{Data: Dict{"v": "1"}, UsrMtd: &UsrMtd{}, SysMtd: &SysMtd{Etag: "e1"}})
		}, 1, true},
		{"write version", func(b *HiveBatch) {
			b.SetRecordMtd(record, UsrMtd{}, SysMtd{WriteVersion: "v1"})
		}, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ms, org := setupMock(t)
			org.client.gatewayTimeoutRetryDelay = time.Millisecond
			posts := failFirstHivePost(ms, "/v1/hive", ms.handleHiveBatch)
			b := NewHiveClient(org).NewBatchOperations()
			tc.batch(b)
			_, err := b.Execute()
			if tc.wantErr {
				require.Error(t, err)
				require.True(t, strings.Contains(err.Error(), "504"), err.Error())
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.wantPosts, posts.Load())
		})
	}
}

// A Workflows create sends an empty expected_version with the create-only
// etag, so Hive takes the versioned path and answers with a write receipt;
// other hives send no expected_version on create.
func TestSyncCASCreateVersionedForWorkflowHives(t *testing.T) {
	for _, hive := range append(append([]string{}, OptInSyncHives...), "dr-general") {
		t.Run(hive, func(t *testing.T) {
			ms, org := setupMock(t)
			forms := make(chan url.Values, 1)
			ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost {
					body, _ := io.ReadAll(req.Body)
					form, _ := url.ParseQuery(string(body))
					forms <- form
					req.Body = io.NopCloser(bytes.NewReader(body))
				}
				ms.handleHive(w, req)
			}
			ha := HiveArgs{HiveName: hive, PartitionKey: testOID, Key: "default"}
			require.NoError(t, org.writeCASHive(ha, SyncHiveData{Data: Dict{"v": "1"}}, ""))
			form := <-forms
			require.Equal(t, "create-only: the record must not exist", form.Get("etag"))
			versioned := hive == WorkflowHive || hive == WorkflowPolicyHive
			require.Equal(t, versioned, form.Has("expected_version"))
			require.Empty(t, form.Get("expected_version"))
			if versioned {
				require.NotEmpty(t, ms.HiveStore[hive+"/"+testOID]["default"].SysMtd.WriteVersion)
			}
		})
	}
}
