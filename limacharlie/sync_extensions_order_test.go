package limacharlie

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// An extension can write to the config of another one while it is subscribed
// (Endpoint Protection does so for Artifact and Exfil), so a push subscribes
// extensions in the order the config lists them.
func TestSyncExtensionsKeepsConfigOrder(t *testing.T) {
	ms := NewMockServer("00000000-0000-0000-0000-000000000001")
	defer ms.Close()
	org, err := ms.NewOrganization()
	require.NoError(t, err)

	// One extension is there already, as when a push that stopped part way
	// is run again.
	ms.ExtensionStore["ext-yara"] = true

	// Not in alphabetical order, and with a duplicate.
	conf := OrgConfig{}
	require.NoError(t, yaml.Unmarshal([]byte(`version: 3
extensions:
  - ext-yara
  - ext-infrastructure
  - ext-integrity
  - ext-exfil
  - ext-artifact
  - ext-reliable-tasking
  - ext-epp
  - ext-artifact
  - binlib
  - ext-sigma
  - ext-atomic-red-team
`), &conf))

	added := []string{
		"ext-infrastructure", "ext-integrity", "ext-exfil", "ext-artifact",
		"ext-reliable-tasking", "ext-epp", "binlib", "ext-sigma", "ext-atomic-red-team",
	}
	expectedOps := []OrgSyncOperation{{ElementType: OrgSyncOperationElementType.Extension, ElementName: "ext-yara"}}
	for _, ext := range added {
		expectedOps = append(expectedOps, OrgSyncOperation{ElementType: OrgSyncOperationElementType.Extension, ElementName: ext, IsAdded: true})
	}
	subscribed := func() []string {
		names := []string{}
		for _, c := range ms.Calls() {
			if _, name, ok := strings.Cut(c.Path, "/subscription/extension/"); ok && c.Method == http.MethodPost {
				name, err := url.PathUnescape(name)
				require.NoError(t, err)
				names = append(names, name)
			}
		}
		return names
	}

	// A dry run lists the same operations and subscribes nothing.
	ops, err := org.SyncPush(conf, SyncOptions{SyncExtensions: true, IsDryRun: true})
	require.NoError(t, err)
	require.Equal(t, expectedOps, ops)
	require.Empty(t, subscribed())

	ops, err = org.SyncPush(conf, SyncOptions{SyncExtensions: true})
	require.NoError(t, err)
	require.Equal(t, expectedOps, ops)
	require.Equal(t, added, subscribed())
}
