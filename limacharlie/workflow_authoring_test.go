package limacharlie

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"testing"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
	"github.com/stretchr/testify/require"
)

// Synthetic inputs with independent results from Hive ec202377's
// ParseWorkflowConfig and ValidateWorkflowLibraryContent.
//
//go:embed tests/workflow/authoring.json
var workflowAuthoringFixture []byte

func TestWorkflowAuthoringFieldClassification(t *testing.T) {
	require.Equal(t, "feb915fc2d6e0368ae0d992ea1997af869ba7719aac29fe2c1fbc04627685690", wf.Hash(workflowAuthoringFixture))
	var rows []struct {
		Config             json.RawMessage
		Candidate, Library bool
	}
	require.NoError(t, json.Unmarshal(workflowAuthoringFixture, &rows))
	require.Len(t, rows, 140)
	org := workflowTestOrg(testOID, nil)
	for i, row := range rows {
		// Use only the row number in failure diagnostics.
		candidate := fmt.Sprintf(`{"version":2,"candidate_artifact_sha256":%q,"profiles":{"default":{"config":%s}}}`, newArtifact, row.Config)
		_, err := ParseWorkflowCandidate([]byte(candidate), testOID)
		require.Equal(t, row.Candidate, err == nil, "candidate row %d", i+1)
		err = ValidateWorkflowLibraryItem("example", WorkflowLibraryItem{Kind: WorkflowLibraryTemplate, Content: string(row.Config)})
		require.Equal(t, row.Library, err == nil, "library row %d", i+1)

		var data Dict
		require.NoError(t, json.Unmarshal([]byte(candidate), &data))
		conf := OrgConfig{Hives: orgSyncHives{
			WorkflowHive:        {"example": {Data: data}},
			WorkflowLibraryHive: {"example": {Data: Dict{"kind": WorkflowLibraryTemplate, "content": string(row.Config)}}},
		}}
		for hive, want := range map[string]bool{WorkflowHive: row.Candidate, WorkflowLibraryHive: row.Library} {
			err := org.workflowCheckPush(conf, SyncOptions{SyncHives: map[string]bool{hive: true}})
			require.Equal(t, want, err == nil, "%s sync row %d", hive, i+1)
		}
	}
}

func TestWorkflowLibraryEmptyEnclosingKey(t *testing.T) {
	for _, raw := range []string{`{"":{"source":"step"}}`, `{"":[{"source":"step"}]}`} {
		require.Error(t, ValidateWorkflowLibraryItem("example", WorkflowLibraryItem{Kind: WorkflowLibraryTemplate, Content: raw}))
	}
}
