package limacharlie

import (
	"encoding/json"
	"net/http"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

// later returns v as a later service would answer it: with one more field in
// each of the objects at paths ("" is the answer itself).
func later(t *testing.T, v any, paths ...string) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	for _, p := range paths {
		switch p {
		case "":
			out["new_field"] = map[string]any{"error_code": nil}
		case "items":
			for _, item := range out["items"].([]any) {
				item.(map[string]any)["new_field"] = "x"
			}
		default:
			out[p].(map[string]any)["new_field"] = "x"
		}
	}
	raw, err = json.Marshal(out)
	require.NoError(t, err)
	return string(raw)
}

// An answer with a field of a later service reads as the same answer without
// it. A released SDK must not break when the service adds one.
func TestWorkflowLaterServiceAnswers(t *testing.T) {
	answer := func(body string) *Organization {
		return workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, body) })
	}
	page := wf.RevocationPage{Items: []wf.Revocation{{RevocationID: oldArtifact, Selector: "workflow", Value: "triage", Generation: "3", Actor: "user:u", Reason: "r", ChangedMS: 1}}}
	got, err := answer(later(t, page, "", "items")).WorkflowListRevocations(t.Context(), wf.ListRevocationsRequest{})
	require.NoError(t, err)
	require.Equal(t, page, *got)

	// The rest of the answer is still checked.
	page.Items[0].Selector = "other"
	_, err = answer(later(t, page, "", "items")).WorkflowListRevocations(t.Context(), wf.ListRevocationsRequest{})
	require.Equal(t, "invalid_response", WorkflowErrorCode(err))

	// The fleet and write answers are types of this package.
	item := testFleetItem(workflowTestOID(2), "a", "blocked")
	item.Profile, item.ProfileSHA256, item.PolicySHA256, item.BlockingChild = "default", oldArtifact, newArtifact, "child"
	fleet := WorkflowFleetPage{Items: []WorkflowFleetActivation{item}, Cursor: "c2"}
	gotFleet, err := answer(later(t, fleet, "", "items")).WorkflowFleetActivations(t.Context(), WorkflowFleetRequest{})
	require.NoError(t, err)
	require.Equal(t, fleet, *gotFleet)

	receipt := WorkflowWriteReceipt{RecordID: RecordID{GUID: GlobalID(workflowTestOID(1)), Hive: HiveID{Name: WorkflowPolicyHive, Partition: PartitionID(testOID)}, Name: "triage"}, ETag: "etag-2", WriteVersion: "wv-2"}
	raw, err := json.Marshal(receipt)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(raw, &fields))
	for name, v := range fields {
		if _, nested := v.(map[string]any); nested {
			var back WorkflowWriteReceipt
			require.NoError(t, workflowReplyDecode([]byte(later(t, receipt, "", name)), &back))
			require.Equal(t, receipt, back)
			require.Error(t, workflowStrictDecode([]byte(later(t, receipt, name)), &back))
		}
	}
	var back WorkflowWriteReceipt
	require.Error(t, workflowReplyDecode([]byte(`{"new":1,"new":2}`), &back))
	require.Error(t, workflowReplyDecode([]byte(`[]`), &back))
}

// Who reviews a release decides from its policy. One with a field that this
// version does not know is refused, not shown without it.
func TestWorkflowLaterPolicyIsRefused(t *testing.T) {
	raw := []byte(`{"version":3,"package_sha256":"` + oldArtifact + `","profile":"default","profile_sha256":"` + newArtifact + `","allow_manual":true}`)
	policy, err := wf.Decode[wf.Policy](raw)
	require.NoError(t, err)
	intent, err := wf.PolicyIntent(raw)
	require.NoError(t, err)
	release := wf.Release{Policy: policy, PolicyEtag: "e", ProofSHA256: oldArtifact, Workflow: "triage", PackageSHA256: oldArtifact, ArtifactSHA256: newArtifact,
		IntentSHA256: intent, BindingsSHA256: newArtifact, ReleaseSHA256: newArtifact, Profile: "default", Revision: "1", State: "ready", Author: "user:u", Blockers: []string{}}
	for body, code := range map[string]string{
		later(t, release):           "",
		later(t, release, ""):       "",
		later(t, release, "policy"): "invalid_response",
	} {
		org := workflowTestOrg(testOID, func(*http.Request) (*http.Response, error) { return workflowResponse(200, body) })
		_, err := org.WorkflowGetRelease(t.Context(), wf.GetReleaseRequest{ReleaseSHA256: newArtifact})
		require.Equal(t, code, WorkflowErrorCode(err))
	}
}
