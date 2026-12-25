package limacharlie

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// applyFirstHivePostThenTimeout lets the mock apply the first POST under
// path, then answers it with a 504 as a gateway whose reply was lost would.
func applyFirstHivePostThenTimeout(ms *MockServer, path string) *atomic.Int32 {
	return applyFirstHivePostThen(ms, path, func(w http.ResponseWriter) {
		http.Error(w, `{"error":"gateway timeout"}`, http.StatusGatewayTimeout)
	})
}

// applyFirstHivePostThen lets the mock apply the first POST under path, then
// answers it with lost instead of the mock's answer.
func applyFirstHivePostThen(ms *MockServer, path string, lost func(http.ResponseWriter)) *atomic.Int32 {
	var posts atomic.Int32
	ms.CustomHandlers[path] = func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && posts.Add(1) == 1 {
			ms.handleHive(httptest.NewRecorder(), req)
			lost(w)
			return
		}
		ms.handleHive(w, req)
	}
	return &posts
}

// A conditional write is not sent again: its first attempt landed, and a
// replay would answer ETAG_MISMATCH for the write's own effect.
func TestHiveConditionalWriteIsSentOnce(t *testing.T) {
	ms, org := setupMock(t)
	org.client.gatewayTimeoutRetryDelay = time.Millisecond
	posts := applyFirstHivePostThenTimeout(ms, "/v1/hive/")
	ha := HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "cas"}

	_, err := org.writeCASHive(ha, SyncHiveData{Data: Dict{"v": "1"}}, "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "504")
	require.NotContains(t, err.Error(), "ETAG_MISMATCH")
	require.Equal(t, int32(1), posts.Load())
	require.Equal(t, "1", ms.HiveStore["dr-general/"+testOID]["cas"].Data["v"], "the unanswered attempt landed")
}

// Add with an etag and Update keep their retries. When the attempt that went
// unanswered had landed, the retry is refused for its etag: the outcome is
// reported as unknown, not as someone else's change.
func TestHiveRetriedEtagWriteOutcomeUnknown(t *testing.T) {
	for _, op := range []string{"add-etag", "update"} {
		t.Run(op, func(t *testing.T) {
			ms, org := setupMock(t)
			org.client.gatewayTimeoutRetryDelay = time.Millisecond
			h := NewHiveClient(org)
			args := HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r", Data: Dict{"v": "1"}}
			_, err := h.Add(args)
			require.NoError(t, err)
			etag := ms.HiveStore["dr-general/"+testOID]["r"].SysMtd.Etag
			require.NotEmpty(t, etag)

			posts := applyFirstHivePostThenTimeout(ms, "/v1/hive/")
			args.Data = Dict{"v": "2"}
			if op == "update" {
				_, err = h.Update(args)
			} else {
				args.ETag = &etag
				_, err = h.Add(args)
			}
			require.ErrorIs(t, err, ErrHiveWriteOutcomeUnknown)
			require.Contains(t, err.Error(), "ETAG_MISMATCH")
			require.Equal(t, int32(2), posts.Load())
			require.Equal(t, "2", ms.HiveStore["dr-general/"+testOID]["r"].Data["v"])
		})
	}
}

// A 200 that cannot be read is retried like a lost answer, and the write it
// acknowledged had landed: the retry's ETAG_MISMATCH is an unknown outcome.
func TestHiveRetriedAfterUnreadableAnswerOutcomeUnknown(t *testing.T) {
	ms, org := setupMock(t)
	h := NewHiveClient(org)
	args := HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r", Data: Dict{"v": "1"}}
	_, err := h.Add(args)
	require.NoError(t, err)

	posts := applyFirstHivePostThen(ms, "/v1/hive/", func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not json"))
	})
	args.Data = Dict{"v": "2"}
	_, err = h.Update(args)
	require.ErrorIs(t, err, ErrHiveWriteOutcomeUnknown)
	require.Contains(t, err.Error(), "ETAG_MISMATCH")
	require.Equal(t, int32(2), posts.Load())
	require.Equal(t, "2", ms.HiveStore["dr-general/"+testOID]["r"].Data["v"])
}

// Without an unanswered attempt, a stale etag is the plain ETAG_MISMATCH.
func TestHiveStaleEtagIsAPlainMismatch(t *testing.T) {
	ms, org := setupMock(t)
	h := NewHiveClient(org)
	args := HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r", Data: Dict{"v": "1"}}
	_, err := h.Add(args)
	require.NoError(t, err)
	stale := "stale"
	args.ETag = &stale
	_, err = h.Add(args)
	require.ErrorContains(t, err, "ETAG_MISMATCH")
	require.NotErrorIs(t, err, ErrHiveWriteOutcomeUnknown)
	require.Equal(t, "1", ms.HiveStore["dr-general/"+testOID]["r"].Data["v"])
}

// UpdateTx runs tx again after a concurrent change, but not after a write
// whose outcome is unknown: that write may have applied tx already.
func TestHiveUpdateTxStopsOnUnknownOutcome(t *testing.T) {
	ms, org := setupMock(t)
	org.client.gatewayTimeoutRetryDelay = time.Millisecond
	h := NewHiveClient(org)
	args := HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r", Data: Dict{"n": float64(1)}}
	_, err := h.Add(args)
	require.NoError(t, err)

	increment := func(calls *int) func(*HiveData) (*HiveData, error) {
		return func(rec *HiveData) (*HiveData, error) {
			*calls++
			rec.Data["n"] = rec.Data["n"].(float64) + 1
			return rec, nil
		}
	}

	// Unknown outcome: tx ran once, and its write landed once.
	applyFirstHivePostThenTimeout(ms, "/v1/hive/")
	calls := 0
	_, err = h.UpdateTx(HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r"}, increment(&calls))
	require.ErrorIs(t, err, ErrHiveWriteOutcomeUnknown)
	require.Equal(t, 1, calls)
	require.Equal(t, float64(2), ms.HiveStore["dr-general/"+testOID]["r"].Data["n"])

	// A concurrent change: tx runs again on the new record.
	delete(ms.CustomHandlers, "/v1/hive/")
	var once atomic.Bool
	ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && once.CompareAndSwap(false, true) {
			rec := ms.HiveStore["dr-general/"+testOID]["r"]
			rec.Data = Dict{"n": float64(10)}
			rec.SysMtd.Etag = "changed-by-another-writer"
			ms.HiveStore["dr-general/"+testOID]["r"] = rec
		}
		ms.handleHive(w, req)
	}
	calls = 0
	_, err = h.UpdateTx(HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r"}, increment(&calls))
	require.NoError(t, err)
	require.Equal(t, 2, calls)
	require.Equal(t, float64(11), ms.HiveStore["dr-general/"+testOID]["r"].Data["n"])
}

// UpdateTx gives up after updateTxMaxAttempts writes refused because another
// writer changed the record each time, with the last ETAG_MISMATCH.
func TestHiveUpdateTxBoundsConflicts(t *testing.T) {
	ms, org := setupMock(t)
	h := NewHiveClient(org)
	_, err := h.Add(HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r", Data: Dict{"n": float64(1)}})
	require.NoError(t, err)

	var posts atomic.Int32
	ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			n := posts.Add(1)
			rec := ms.HiveStore["dr-general/"+testOID]["r"]
			rec.SysMtd.Etag = fmt.Sprintf("changed-by-another-writer-%d", n)
			ms.HiveStore["dr-general/"+testOID]["r"] = rec
		}
		ms.handleHive(w, req)
	}
	calls := 0
	_, err = h.UpdateTx(HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r"},
		func(rec *HiveData) (*HiveData, error) {
			calls++
			return rec, nil
		})
	require.ErrorContains(t, err, "ETAG_MISMATCH")
	require.NotErrorIs(t, err, ErrHiveWriteOutcomeUnknown)
	require.Equal(t, updateTxMaxAttempts, calls)
	require.Equal(t, int32(updateTxMaxAttempts), posts.Load())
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

	_, err = org.writeCASHive(HiveArgs{HiveName: "dr-general", PartitionKey: testOID, Key: "r"}, SyncHiveData{Data: Dict{"v": "1"}}, "")
	require.ErrorIs(t, err, ErrHiveWriteOutcomeUnknown)
	require.Equal(t, int32(2), posts.Load())
}

func TestHiveBatchRetriesOnlyWithoutConditions(t *testing.T) {
	record := RecordID{Hive: HiveID{Name: "dr-general", Partition: PartitionID(testOID)}, Name: "b"}
	cases := []struct {
		name      string
		batch     func(b *HiveBatch)
		wantPosts int32
		wantErr   string
	}{
		{"plain", func(b *HiveBatch) {
			b.SetRecord(record, ConfigRecordMutation{Data: Dict{"v": "1"}, UsrMtd: &UsrMtd{}})
		}, 2, ""},
		{"etag", func(b *HiveBatch) {
			b.SetRecord(record, ConfigRecordMutation{Data: Dict{"v": "1"}, UsrMtd: &UsrMtd{}, SysMtd: &SysMtd{Etag: "e1"}})
		}, 1, "504"},
		// A batch cannot be conditional on a write version: never sent.
		{"mtd write version", func(b *HiveBatch) {
			b.SetRecordMtd(record, UsrMtd{}, SysMtd{WriteVersion: "v1"})
		}, 0, "not on a write version"},
		{"mtd etag", func(b *HiveBatch) {
			b.SetRecordMtd(record, UsrMtd{}, SysMtd{Etag: "e1"})
		}, 1, "504"},
		{"write version", func(b *HiveBatch) {
			b.SetRecord(record, ConfigRecordMutation{Data: Dict{"v": "1"}, UsrMtd: &UsrMtd{}, SysMtd: &SysMtd{WriteVersion: "v1"}})
		}, 0, "not on a write version"},
		{"plain mtd", func(b *HiveBatch) {
			b.SetRecordMtd(record, UsrMtd{}, SysMtd{})
		}, 2, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ms, org := setupMock(t)
			org.client.gatewayTimeoutRetryDelay = time.Millisecond
			posts := failFirstHivePost(ms, "/v1/hive", ms.handleHiveBatch)
			b := NewHiveClient(org).NewBatchOperations()
			tc.batch(b)
			_, err := b.Execute()
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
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
			_, err := org.writeCASHive(ha, SyncHiveData{Data: Dict{"v": "1"}}, "")
			require.NoError(t, err)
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

// A forced push removes a stale record. When the first DELETE landed but went
// unanswered, the retry finds the record gone: that is the removal done.
func TestSyncForcedRemovalRetriedDeleteNotFound(t *testing.T) {
	ms, org := setupMock(t)
	org.client.gatewayTimeoutRetryDelay = time.Millisecond
	ms.HiveStore["dr-general/"+testOID] = map[string]HiveData{
		"keep":  {Data: Dict{"v": "1"}, SysMtd: SysMtd{Etag: "e1"}},
		"stale": {Data: Dict{"v": "1"}, SysMtd: SysMtd{Etag: "e2"}},
	}
	var deletes atomic.Int32
	ms.CustomHandlers["/v1/hive/dr-general/"+testOID+"/stale"] = func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodDelete {
			ms.handleHive(w, req)
			return
		}
		if deletes.Add(1) == 1 {
			ms.handleHive(httptest.NewRecorder(), req)
			http.Error(w, `{"error":"gateway timeout"}`, http.StatusGatewayTimeout)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"lc_error_code:RECORD_NOT_FOUND - record not found"}`))
	}
	cfg := orgSyncHives{"dr-general": {"keep": {Data: Dict{"v": "1"}}}}
	ops, err := org.syncHive(cfg, SyncOptions{SyncHives: map[string]bool{"dr-general": true}, IsForce: true}, nil, &SyncPushReport{})
	require.NoError(t, err)
	require.Equal(t, int32(2), deletes.Load())
	require.Contains(t, ops, OrgSyncOperation{ElementType: OrgSyncOperationElementType.Hives, ElementName: "dr-general/stale", IsRemoved: true})
	_, exists := ms.HiveStore["dr-general/"+testOID]["stale"]
	require.False(t, exists)
}
