package limacharlie

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// everythingButHives selects every section that sync reads with a list call.
func everythingButHives() SyncOptions {
	return SyncOptions{
		SyncOutputs: true, SyncResources: true, SyncExtensions: true, SyncFPRules: true,
		SyncDRRules: true, SyncOrgValues: true, SyncInstallationKeys: true,
	}
}

func syslogOutput(name string) OrgConfig {
	return OrgConfig{Version: OrgConfigLatestVersion, Outputs: orgSyncOutputs{
		name: {Module: OutputTypes.Syslog, Type: OutputType.Detect},
	}}
}

func TestSyncPushAddsTheFirstOutput(t *testing.T) {
	ms := NewMockServer("00000000-0000-0000-0000-0000000000e1")
	defer ms.Close()
	org, err := ms.NewOrganization()
	require.NoError(t, err)
	config := syslogOutput("first")
	added := []OrgSyncOperation{{ElementType: OrgSyncOperationElementType.Output, ElementName: "first", IsAdded: true}}

	ops, err := org.SyncPush(config, SyncOptions{SyncOutputs: true, IsDryRun: true})
	require.NoError(t, err)
	require.Equal(t, added, ops)
	require.Empty(t, ms.OutputStore)

	ops, err = org.SyncPush(config, SyncOptions{SyncOutputs: true})
	require.NoError(t, err)
	require.Equal(t, added, ops)
	require.Contains(t, ms.OutputStore, "first")

	ops, err = org.SyncPush(config, SyncOptions{SyncOutputs: true})
	require.NoError(t, err)
	require.Len(t, ops, 1)
	require.False(t, ops[0].IsAdded)

	// The last output goes, and pushing "no outputs" again changes nothing.
	none := OrgConfig{Version: OrgConfigLatestVersion}
	ops, err = org.SyncPush(none, SyncOptions{SyncOutputs: true, IsForce: true})
	require.NoError(t, err)
	require.Len(t, ops, 1)
	require.True(t, ops[0].IsRemoved)
	ops, err = org.SyncPush(none, SyncOptions{SyncOutputs: true, IsForce: true})
	require.NoError(t, err)
	require.Empty(t, ops)
}

func TestSyncFetchOfAnEmptyOrganization(t *testing.T) {
	ms := NewMockServer("00000000-0000-0000-0000-0000000000e2")
	defer ms.Close()
	org, err := ms.NewOrganization()
	require.NoError(t, err)

	config, err := org.SyncFetch(everythingButHives())
	require.NoError(t, err)
	require.Empty(t, config.Outputs)
	require.Empty(t, config.InstallationKeys)
	require.Empty(t, config.FPRules)
	require.Empty(t, config.Extensions)
}

// Only the answer "no outputs" reads as none: every other one still fails the
// push, before anything is written.
func TestSyncPushFailsWhenOutputsCannotBeListed(t *testing.T) {
	const oid = "00000000-0000-0000-0000-0000000000e3"
	for name, tc := range map[string]struct {
		status     int
		body, want string
	}{
		"no permission":     {http.StatusUnauthorized, `{"error":"missing output.list"}`, "missing output.list"},
		"unknown org":       {http.StatusBadRequest, `{"error":"unknown org"}`, "unknown org"},
		"not found":         {http.StatusNotFound, `{"error":"not found"}`, "not found"},
		"another org":       {http.StatusOK, `{"00000000-0000-0000-0000-0000000000ff":{}}`, ErrorResourceNotFound.Error()},
		"not a list at all": {http.StatusOK, `{"error":"later"}`, "cannot unmarshal"},
	} {
		t.Run(name, func(t *testing.T) {
			ms := NewMockServer(oid)
			defer ms.Close()
			writes := 0
			next := ms.Server.Config.Handler
			ms.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, "/v1/outputs/") {
					next.ServeHTTP(w, r)
					return
				}
				if r.Method != http.MethodGet {
					writes++
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			org, err := ms.NewOrganization()
			require.NoError(t, err)

			_, err = org.SyncPush(syslogOutput("first"), SyncOptions{SyncOutputs: true})
			require.ErrorContains(t, err, tc.want)
			require.Zero(t, writes)
			_, err = org.SyncFetch(SyncOptions{SyncOutputs: true})
			require.ErrorContains(t, err, tc.want)
		})
	}
}
