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

	for i, row := range rows {
		// Use only the row number in failure diagnostics.
		candidate := fmt.Sprintf(`{"version":3,"package_sha256":%q,"profiles":{"default":{"config":%s}}}`, newArtifact, row.Config)
		_, err := ParseWorkflowCandidate([]byte(candidate), testOID)
		require.Equal(t, row.Candidate, err == nil, "candidate row %d", i+1)
		err = ValidateWorkflowLibraryItem("example", WorkflowLibraryItem{Kind: WorkflowLibraryTemplate, Content: string(row.Config)})
		require.Equal(t, row.Library, err == nil, "library row %d", i+1)

	}
}

// A profile's config may not look like a policy: it uses none of the names of the policy's own fields.
func TestWorkflowConfigReservedNames(t *testing.T) {
	for name, ok := range map[string]bool{
		"package_sha256": false, "profile": false, "source_orgs": false, "queue": false, "Keep_Releases": false,
		"max_start_delay_seconds": false, "inspect_step_values": false, "require_tests": true, "queue_name": true,
	} {
		_, err := ParseWorkflowCandidate([]byte(fmt.Sprintf(`{"version":3,"package_sha256":%q,"profiles":{"default":{"config":{%q:1}}}}`, newArtifact, name)), testOID)
		require.Equal(t, ok, err == nil, name)
	}
}

func TestWorkflowLibraryEmptyEnclosingKey(t *testing.T) {
	for _, raw := range []string{`{"":{"source":"step"}}`, `{"":[{"source":"step"}]}`} {
		require.Error(t, ValidateWorkflowLibraryItem("example", WorkflowLibraryItem{Kind: WorkflowLibraryTemplate, Content: raw}))
	}
}
