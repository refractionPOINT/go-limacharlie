package limacharlie

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// orderWriteLog wraps the mock hive endpoint: it records every write and delete
// in arrival order.
type orderWriteLog struct {
	mu     sync.Mutex
	events []string
}

func (l *orderWriteLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

func (l *orderWriteLog) install(ms *MockServer, hive string) {
	ms.CustomHandlers["/v1/hive/"+hive+"/"] = func(w http.ResponseWriter, req *http.Request) {
		parts := strings.Split(strings.Trim(strings.TrimPrefix(req.URL.Path, "/v1/hive/"+hive+"/"), "/"), "/")
		if (req.Method == http.MethodPost || req.Method == http.MethodDelete) && len(parts) >= 2 {
			l.mu.Lock()
			l.events = append(l.events, req.Method+" "+parts[1])
			l.mu.Unlock()
		}
		ms.handleHive(w, req)
	}
}

func opNames(ops []OrgSyncOperation) []string {
	out := make([]string, 0, len(ops))
	for _, op := range ops {
		out = append(out, fmt.Sprintf("%s add=%v rm=%v", op.ElementName, op.IsAdded, op.IsRemoved))
	}
	return out
}

func opElements(ops []OrgSyncOperation) []string {
	out := make([]string, 0, len(ops))
	for _, op := range ops {
		out = append(out, op.ElementName)
	}
	return out
}

// A hive's records are written, and in a forced push removed, by name, whatever
// the map order of the config.
func TestSyncHiveWritesRecordsByName(t *testing.T) {
	var names []string
	for i := 0; i < 40; i++ {
		names = append(names, fmt.Sprintf("rec-%02d", (i*17)%40))
	}
	want := slices.Clone(names)
	sort.Strings(want)
	cfg := OrgConfig{Version: 3, Hives: orgSyncHives{"cloudsec_query": SyncHiveConfigData{}}}
	for _, n := range names {
		cfg.Hives["cloudsec_query"][n] = SyncHiveData{Data: Dict{"n": n}, UsrMtd: UsrMtd{Enabled: true}}
	}
	var firstOps []string
	for run := 0; run < 25; run++ {
		ms, org := setupMock(t)
		log := &orderWriteLog{}
		log.install(ms, "cloudsec_query")
		dry, err := org.SyncPush(cfg, SyncOptions{SyncHives: map[string]bool{"cloudsec_query": true}, IsDryRun: true})
		require.NoError(t, err)
		require.Empty(t, log.list(), "a dry run writes nothing")
		ops, err := org.SyncPush(cfg, SyncOptions{SyncHives: map[string]bool{"cloudsec_query": true}})
		require.NoError(t, err)
		var written []string
		for _, e := range log.list() {
			written = append(written, strings.TrimPrefix(e, "POST "))
		}
		require.Equal(t, want, written)
		require.Equal(t, opElements(dry), opElements(ops), "a dry run lists the operations in the order a real push applies them")
		if run == 0 {
			firstOps = opNames(ops)
		}
		require.Equal(t, firstOps, opNames(ops), "two runs of the same push give the same operation list")

		empty := OrgConfig{Version: 3, Hives: orgSyncHives{"cloudsec_query": {}}}
		_, err = org.SyncPush(empty, SyncOptions{SyncHives: map[string]bool{"cloudsec_query": true}, IsForce: true})
		require.NoError(t, err)
		var removed []string
		for _, e := range log.list()[len(want):] {
			removed = append(removed, strings.TrimPrefix(e, "DELETE "))
		}
		require.Equal(t, want, removed)
	}
}
