package limacharlie

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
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
		return []byte(fmt.Sprintf(`{"version":2,"approved_artifact_sha256":%q,"bindings_sha256":%q,%s}`, oldArtifact, newArtifact, extra))
	}
	for _, fields := range []string{
		`"identity":"hive://secret/key","max_active":1000,"owner":"ops","operations":["sensor.get@1"]`,
		`"inspect_seconds":60,"inspect_fields":["input.items.0.state"],"capture":{"fields":["input.value"],"retention_seconds":60,"required":false}`,
		`"http_hosts":["example.test"],"connections":{"conn":{"host":"example.test","kind":"bearer","header":"","secret":"hive://secret/key"}}`,
		`"extensions":["Case/Set.status"],"ai_agents":["agent"],"ai_max_budget_usd":0.01,"ai_max_steps":1,"private_actions":["isolate"]`,
		`"monitor":{"failures":false,"slow_seconds":1},"require_tests":false,"max_starts_per_hour":10000`,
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
		`"inspect_fields":["input.headers"],"inspect_seconds":60`, `"inspect_fields":["input.00"],"inspect_seconds":60`,
		`"shared_connections":{"a":"A"}`, `"tables":{"foo":"admin"}`, `"dr_rules":["*"]`, `"http_hosts":["a.0xff"]`,
		`"extensions":["bad"]`, `"extensions":["a/b","a/b"]`, `"private_actions":[]`, `"ai_agents":["a"]`, `"max_starts_per_hour":10001`,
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
	table := WorkflowTable{Columns: map[string]string{"n": "number", "summary": "string", "id": "run"}, TTLSeconds: 60}
	row := map[string]any{"n": json.Number("0.5"), "summary": "ordinary", "id": oldArtifact}
	require.NoError(t, ValidateWorkflowTableRow(table, row))
	delete(row, "id")
	require.Error(t, ValidateWorkflowTableRow(table, row))
	row["id"] = "xyz"
	require.Error(t, ValidateWorkflowTableRow(table, row))
	row["id"] = oldArtifact
	for _, v := range []any{math.Inf(1), uint64(1) << 53, json.Number("1e-999"), true} {
		row["n"] = v
		require.Error(t, ValidateWorkflowTableRow(table, row))
	}
	row["n"] = 1
	for _, v := range []string{"foo\n", "a://x", "password", strings.Repeat("x", 2049)} {
		row["summary"] = v
		require.Error(t, ValidateWorkflowTableRow(table, row))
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
		r := testRelease(testOID, newArtifact)
		r.State = state("approve")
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

func TestWorkflowHiveAckAndNoOp(t *testing.T) {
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
		_, err := org.workflowVersionedCAS(t.Context(), WorkflowHive, "triage", WorkflowCandidate{Version: 2, CandidateArtifactSHA256: oldArtifact, Profiles: map[string]WorkflowProfile{}}, etag, version, UsrMtd{})
		if fault == "valid" {
			require.NoError(t, err)
		} else {
			require.True(t, IsWorkflowOutcomeUnknown(err))
		}
	}
	f, stores, a := fleetFixture(t, 2)
	s := stores[workflowTestOID(1)]
	meta := UsrMtd{Enabled: true}
	err := f.orgs[s.oid].WorkflowPinPolicy(t.Context(), "triage", s.after.Policy, a[s.oid], &meta)
	require.NoError(t, err)
	require.NotNil(t, s.policy.UsrMtd.Tags)
	approval := a[s.oid]
	approval.PolicyETag = s.policy.SysMtd.Etag
	approval.ExpectedVersion = s.policy.SysMtd.WriteVersion
	err = f.orgs[s.oid].WorkflowPinPolicy(t.Context(), "triage", s.after.Policy, approval, &meta)
	require.NoError(t, err)
	require.Equal(t, 1, s.writes)
	require.Equal(t, 2, s.prepares)
}

func TestWorkflowVersionedCreateConflict(t *testing.T) {
	for _, code := range []string{"ETAG_MISMATCH", "WRITE_VERSION_MISMATCH"} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) {
			return workflowResponse(409, Dict{"error": code})
		})
		for _, creating := range []bool{true, false} {
			etag, version, want := "e1", "v1", ErrWorkflowRecordChanged
			if creating {
				etag, version, want = "", "", ErrWorkflowRecordExists
			}
			_, err := org.workflowVersionedCAS(t.Context(), WorkflowHive, "triage", Dict{}, etag, version, UsrMtd{})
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
	t.Setenv("WORKFLOWS_UPLOAD_ORIGIN", "https://storage.example.test")
	t.Setenv("WORKFLOWS_UPLOAD_BUCKET", "approved")
	t.Setenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN", "http://storage-emulator:8080")
	_, ok := workflowObjectURL("http://storage-emulator:8080/slot")
	require.True(t, ok)
	for _, url := range []string{"http://storage-emulator:8081/slot", "http://other:8080/slot", "https://storage.example.test/approved/object"} {
		_, ok := workflowObjectURL(url)
		require.False(t, ok)
	}
	t.Setenv("WORKFLOWS_LOCAL_UPLOAD_ORIGIN", "")
	_, ok = workflowObjectURL("https://storage.example.test/approved/object")
	require.True(t, ok)
	for _, url := range []string{"http://storage.example.test/approved/object", "https://storage.example.test/approved-other/object", "http://storage-emulator:8080/slot"} {
		_, ok := workflowObjectURL(url)
		require.False(t, ok)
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

func TestWorkflowBoundTestAndProposedPolicy(t *testing.T) {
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
	_, e := org.WorkflowPrepareRelease(t.Context(), wf.PrepareReleaseRequest{Workflow: "triage", ArtifactSHA256: oldArtifact, IdempotencyKey: "prepare", Profile: "default", PolicyEtag: "0", ProposedPolicy: wf.ProposedPolicy{Operations: []string{"invalid*"}}})
	require.ErrorIs(t, e, ErrWorkflowRequest)
	require.Equal(t, len(cases), calls)
}
