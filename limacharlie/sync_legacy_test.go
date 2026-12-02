package limacharlie

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestSyncPushRejectsLegacyServiceConfig(t *testing.T) {
	tests := []struct {
		name string
		conf string
		want []string
	}{
		{"replicant resources", "version: 3\nresources:\n  replicant:\n    - responder\n", []string{"resources: replicant"}},
		{"service resources", "version: 3\nresources:\n  service:\n    - responder\n", []string{"resources: service"}},
		{"empty replicant list is still rejected", "version: 3\nresources:\n  replicant: []\n", []string{"resources: replicant"}},
		{"integrity section", "version: 3\nintegrity:\n  r1:\n    patterns: [/etc/passwd]\n", []string{"integrity"}},
		{"exfil section", "version: 3\nexfil:\n  events:\n    e1:\n      events: [NEW_PROCESS]\n", []string{"exfil"}},
		{"artifact section", "version: 3\nartifact:\n  a1:\n    patterns: [/var/log/x]\n", []string{"artifact"}},
		{"yara section", "version: 3\nyara:\n  rules:\n    y1:\n      sources: [s1]\n", []string{"yara"}},
		{"several", "version: 3\nresources:\n  replicant: [x]\nyara:\n  sources:\n    s: {}\n", []string{"resources: replicant", "yara"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ms, org := setupMock(t)
			conf := OrgConfig{}
			require.NoError(t, yaml.Unmarshal([]byte(tc.conf), &conf))

			for _, dryRun := range []bool{true, false} {
				opts := SyncAll()
				opts.IsDryRun = dryRun
				_, err := org.SyncPush(conf, opts)
				var legacyErr *LegacyServicesRetiredError
				require.True(t, errors.As(err, &legacyErr), "dryRun=%v err=%v", dryRun, err)
				assert.Equal(t, tc.want, legacyErr.What)
				assert.Contains(t, err.Error(), "use extensions instead")
			}
			// Rejected before any write: only reads (if anything) reached the API.
			for _, call := range ms.Calls() {
				assert.Equal(t, "GET", call.Method, "unexpected write %s %s", call.Method, call.Path)
			}
			res, err := org.Resources()
			require.NoError(t, err)
			assert.Empty(t, res[ResourceCategories.Replicant])
			assert.Empty(t, res[ResourceCategories.Service])
		})
	}
}

func TestSyncFetchRejectsLegacyServiceOptions(t *testing.T) {
	_, org := setupMock(t)
	for _, set := range []func(*SyncOptions){
		func(o *SyncOptions) { o.SyncIntegrity = true },
		func(o *SyncOptions) { o.SyncExfil = true },
		func(o *SyncOptions) { o.SyncArtifacts = true },
		func(o *SyncOptions) { o.SyncYara = true },
	} {
		opts := SyncOptions{}
		set(&opts)
		_, err := org.SyncFetch(opts)
		var legacyErr *LegacyServicesRetiredError
		require.True(t, errors.As(err, &legacyErr), "err=%v", err)
	}
}

func TestSyncAllNoLongerTouchesLegacyServices(t *testing.T) {
	_, org := setupMock(t)
	all := SyncAll()
	assert.False(t, all.SyncIntegrity || all.SyncExfil || all.SyncArtifacts || all.SyncYara)
	conf, err := org.SyncFetch(all)
	require.NoError(t, err)
	assert.Empty(t, conf.Integrity)
	assert.Empty(t, conf.Exfil)
	assert.Empty(t, conf.Artifacts)
	assert.Empty(t, conf.Yara)
}

func TestMergeKeepsLegacySectionsSoPushStillRejects(t *testing.T) {
	a := OrgConfig{Version: 3}
	b := OrgConfig{Version: 3}
	require.NoError(t, yaml.Unmarshal([]byte("version: 3\nintegrity:\n  r1: {patterns: [/x]}\n"), &b))
	merged := a.Merge(b)
	assert.Equal(t, []string{"integrity"}, legacyServiceConfig(merged))
}

// A config fetched from an org that still holds a legacy subscription must be
// pushable again: the fetch leaves the legacy categories out.
func TestSyncFetchOmitsLegacyResourcesSoRoundTripPushes(t *testing.T) {
	_, org := setupMock(t)
	require.NoError(t, org.ResourceSubscribe("responder", ResourceCategories.Replicant))
	require.NoError(t, org.ResourceSubscribe("vt", ResourceCategories.API))
	// An org that only unsubscribed keeps an empty category.
	require.NoError(t, org.ResourceSubscribe("tmp", ResourceCategories.Replicant))
	require.NoError(t, org.ResourceUnsubscribe("tmp", ResourceCategories.Replicant))

	conf, err := org.SyncFetch(SyncAll())
	require.NoError(t, err)
	assert.NotContains(t, conf.Resources, ResourceCategories.Replicant)
	assert.NotContains(t, conf.Resources, ResourceCategories.Service)
	assert.Contains(t, conf.Resources, ResourceCategories.API)

	opts := SyncAll()
	opts.IsDryRun = true
	_, err = org.SyncPush(conf, opts)
	assert.NoError(t, err)
}
