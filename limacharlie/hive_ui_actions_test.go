package limacharlie

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

var storedUIActions = []UIAction{{Label: "Investigate", Location: "within_a_sensor"}, {Label: "Explain", Location: "within_a_detection"}}

func seedUIActionRecord(ms *MockServer, hive string) {
	ms.HiveStore[hive+"/"+testOID] = map[string]HiveData{"rec": {
		Data:   Dict{"value": "stored"},
		UsrMtd: UsrMtd{Enabled: true, Comment: "c", Tags: []string{"t"}, UIActions: storedUIActions},
		SysMtd: SysMtd{Etag: "e1", GUID: "g1"},
	}}
}

// A push writes the whole usr_mtd, so ui_actions the configuration does not
// mention must not count as a difference, nor be lost by a write made for
// another reason.
func TestSyncPushKeepsUnmentionedUIActions(t *testing.T) {
	for _, hive := range []string{"ai_agent", "ai_skill", "playbook"} {
		for name, tc := range map[string]struct {
			data, usrMtd string
			writes       int
			want         []UIAction
		}{
			"same_record":     {"{value: stored}", "{enabled: true, comment: c, tags: [t]}", 0, storedUIActions},
			"null":            {"{value: stored}", "{enabled: true, comment: c, tags: [t], ui_actions: null}", 0, storedUIActions},
			"other_data":      {"{value: new}", "{enabled: true, comment: c, tags: [t]}", 1, storedUIActions},
			"other_metadata":  {"{value: stored}", "{enabled: false, comment: c, tags: [t]}", 1, storedUIActions},
			"empty_clears":    {"{value: stored}", "{enabled: true, comment: c, tags: [t], ui_actions: []}", 1, nil},
			"replaced_by_one": {"{value: stored}", "{enabled: true, comment: c, tags: [t], ui_actions: [{label: New, location: within_a_case}]}", 1, []UIAction{{Label: "New", Location: "within_a_case"}}},
		} {
			t.Run(hive+"/"+name, func(t *testing.T) {
				ms, org := setupMock(t)
				seedUIActionRecord(ms, hive)
				writes := 0
				ms.CustomHandlers["/v1/hive/"] = func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						writes++
					}
					ms.handleHive(w, r)
				}
				var cfg OrgConfig
				require.NoError(t, yaml.Unmarshal([]byte("version: 3\nhives: {"+hive+": {rec: {data: "+tc.data+", usr_mtd: "+tc.usrMtd+"}}}"), &cfg))
				opts := SyncOptions{SyncHives: map[string]bool{hive: true}, IsDryRun: true}
				ops, err := org.SyncPush(cfg, opts)
				require.NoError(t, err)
				require.Len(t, ops, 1)
				require.Equal(t, tc.writes > 0, ops[0].IsAdded, "the dry run says what the push does")
				opts.IsDryRun = false
				_, err = org.SyncPush(cfg, opts)
				require.NoError(t, err)
				require.Equal(t, tc.writes, writes)
				require.Equal(t, tc.want, ms.HiveStore[hive+"/"+testOID]["rec"].UsrMtd.UIActions)
			})
		}
	}
}

func TestHiveUpdateKeepsUIActions(t *testing.T) {
	enabled := true
	other := []UIAction{{Label: "New", Location: "within_a_case"}}
	for name, tc := range map[string]struct {
		write func(*HiveClient, HiveArgs) error
		want  []UIAction
	}{
		"data": {func(h *HiveClient, a HiveArgs) error {
			a.Data = Dict{"value": "new"}
			_, err := h.Update(a)
			return err
		}, storedUIActions},
		"metadata": {func(h *HiveClient, a HiveArgs) error {
			_, err := h.Update(a)
			return err
		}, storedUIActions},
		"replaced": {func(h *HiveClient, a HiveArgs) error {
			a.UIActions = other
			_, err := h.Update(a)
			return err
		}, other},
		"cleared": {func(h *HiveClient, a HiveArgs) error {
			a.UIActions = []UIAction{}
			_, err := h.Update(a)
			return err
		}, nil},
		"tx": {func(h *HiveClient, a HiveArgs) error {
			_, err := h.UpdateTx(a, func(rec *HiveData) (*HiveData, error) {
				rec.Data["value"] = "new"
				return rec, nil
			})
			return err
		}, storedUIActions},
		"tx_cleared": {func(h *HiveClient, a HiveArgs) error {
			_, err := h.UpdateTx(a, func(rec *HiveData) (*HiveData, error) {
				rec.UsrMtd.UIActions = nil
				return rec, nil
			})
			return err
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			ms, org := setupMock(t)
			seedUIActionRecord(ms, "ai_agent")
			require.NoError(t, tc.write(NewHiveClient(org), HiveArgs{HiveName: "ai_agent", PartitionKey: testOID, Key: "rec", Enabled: &enabled}))
			require.Equal(t, tc.want, ms.HiveStore["ai_agent/"+testOID]["rec"].UsrMtd.UIActions)
		})
	}
}
