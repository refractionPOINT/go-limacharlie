package limacharlie

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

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

	// A dry run lists the same operations and subscribes nothing.
	ops, err := org.SyncPush(conf, SyncOptions{SyncExtensions: true, IsDryRun: true})
	require.NoError(t, err)
	require.Equal(t, expectedOps, ops)
	require.Empty(t, subscribeCalls(ms))

	ops, err = org.SyncPush(conf, SyncOptions{SyncExtensions: true})
	require.NoError(t, err)
	require.Equal(t, expectedOps, ops)
	require.Equal(t, added, subscribeCalls(ms))
}

// testSubscribe makes the mock answer a request to subscribe ext with answer,
// which gets the number of the request, from 1. The extension is subscribed
// when answer returns 200.
func testSubscribe(ms *MockServer, ext string, answer func(n int, r *http.Request) int) {
	n := 0
	ms.CustomHandlers["/v1/orgs/"+ms.OID+"/subscription/extension/"+ext] = func(w http.ResponseWriter, r *http.Request) {
		ms.recordCall(r, readBody(r))
		ms.mu.Lock()
		n++
		current := n
		ms.mu.Unlock()
		status := answer(current, r)
		ms.mu.Lock()
		defer ms.mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"error": "%s says %d"}`, ext, status)
			return
		}
		ms.ExtensionStore[ext] = true
		ms.writeJSON(w, Dict{"success": true})
	}
}

func isSubscribed(ms *MockServer, names ...string) bool {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	for _, name := range names {
		if !ms.ExtensionStore[name] {
			return false
		}
	}
	return true
}

// needs answers with status until every one of names is subscribed.
func needs(ms *MockServer, status int, names ...string) func(int, *http.Request) int {
	return func(int, *http.Request) int {
		if isSubscribed(ms, names...) {
			return http.StatusOK
		}
		return status
	}
}

// noAnswer waits until the client gives up.
func noAnswer(_ int, r *http.Request) int {
	<-r.Context().Done()
	return http.StatusBadRequest
}

func subscribeCalls(ms *MockServer) []string {
	names := []string{}
	for _, c := range ms.Calls() {
		if _, name, ok := strings.Cut(c.Path, "/subscription/extension/"); ok && c.Method == http.MethodPost {
			names = append(names, name)
		}
	}
	return names
}

func newExtensionSyncTest(t *testing.T) (*MockServer, func(options SyncOptions, names ...string) ([]string, error)) {
	ms := NewMockServer("00000000-0000-0000-0000-000000000001")
	t.Cleanup(ms.Close)
	org, err := ms.NewOrganization()
	require.NoError(t, err)
	org.client.extensionSyncTimes = &extensionSyncTimes{
		try:    300 * time.Millisecond,
		window: 20 * time.Second,
		minTry: 10 * time.Millisecond,
		check:  5 * time.Second,
	}
	return ms, func(options SyncOptions, names ...string) ([]string, error) {
		options.SyncExtensions = true
		ops, err := org.SyncPush(OrgConfig{Extensions: names}, options)
		added := []string{}
		for _, op := range ops {
			require.True(t, op.IsAdded && !op.IsRemoved, "%+v", op)
			added = append(added, op.ElementName)
		}
		// Whatever the push says it subscribed is subscribed, and nothing else.
		subscribed := []string{}
		ms.mu.Lock()
		for name := range ms.ExtensionStore {
			if name != "ext-old" {
				subscribed = append(subscribed, name)
			}
		}
		ms.mu.Unlock()
		require.ElementsMatch(t, subscribed, added)
		return added, err
	}
}

// Refused, or in progress for an earlier request: tried again after the
// others, as long as each pass subscribes at least one more.
func TestSyncExtensionsTriesRefusedAgain(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusConflict} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ms, push := newExtensionSyncTest(t)
			testSubscribe(ms, "ext-epp", needs(ms, status, "ext-artifact", "ext-exfil"))
			testSubscribe(ms, "ext-needs-epp", needs(ms, status, "ext-epp"))

			added, err := push(SyncOptions{}, "ext-needs-epp", "ext-artifact", "ext-epp", "ext-exfil")
			require.NoError(t, err)
			require.Equal(t, []string{"ext-artifact", "ext-exfil", "ext-epp", "ext-needs-epp"}, added)
			require.Equal(t, []string{"ext-needs-epp", "ext-artifact", "ext-epp", "ext-exfil", "ext-needs-epp", "ext-epp", "ext-needs-epp"}, subscribeCalls(ms))
		})
	}
}

// What stays refused or in progress is not reported as subscribed, the error
// names all of it, and a forced push then removes nothing.
func TestSyncExtensionsReportsLastingRefusals(t *testing.T) {
	ms, push := newExtensionSyncTest(t)
	ms.ExtensionStore["ext-old"] = true
	testSubscribe(ms, "ext-bad", needs(ms, http.StatusBadRequest, "never"))
	testSubscribe(ms, "ext-busy", needs(ms, http.StatusConflict, "never"))

	added, err := push(SyncOptions{IsForce: true}, "ext-bad", "ext-exfil", "ext-busy")
	require.ErrorContains(t, err, "ext-bad says 400")
	require.ErrorContains(t, err, "ext-busy says 409")
	require.Equal(t, []string{"ext-exfil"}, added)
	require.Equal(t, []string{"ext-bad", "ext-exfil", "ext-busy", "ext-bad", "ext-busy"}, subscribeCalls(ms))
	require.True(t, isSubscribed(ms, "ext-old"))
}

// The case seen in practice: no answer while the others are missing, then "in
// progress" for the request that is still at work, then done.
func TestSyncExtensionsRepeatsTimeoutAfterOthers(t *testing.T) {
	ms, push := newExtensionSyncTest(t)
	testSubscribe(ms, "ext-epp", func(n int, r *http.Request) int {
		switch n {
		case 1:
			return noAnswer(n, r)
		case 2:
			return http.StatusConflict
		}
		return needs(ms, http.StatusBadRequest, "ext-artifact", "ext-exfil")(n, r)
	})

	added, err := push(SyncOptions{}, "ext-artifact", "ext-epp", "ext-exfil")
	require.NoError(t, err)
	require.Equal(t, []string{"ext-artifact", "ext-exfil", "ext-epp"}, added)
	require.Equal(t, []string{"ext-artifact", "ext-epp", "ext-exfil", "ext-epp", "ext-epp"}, subscribeCalls(ms))
}

// Alone, an extension that never answers gets its one repeat and no more.
func TestSyncExtensionsGivesUpOnTimeouts(t *testing.T) {
	ms, push := newExtensionSyncTest(t)
	testSubscribe(ms, "ext-epp", noAnswer)
	added, err := push(SyncOptions{}, "ext-epp")
	require.ErrorContains(t, err, "subscribing to ext-epp: no answer within")
	require.Empty(t, added)
	require.Len(t, subscribeCalls(ms), 2)
}

// An extension whose request finished after the client gave up on it is
// subscribed, and is reported as such.
func TestSyncExtensionsFindsLateSubscription(t *testing.T) {
	ms, push := newExtensionSyncTest(t)
	testSubscribe(ms, "ext-epp", func(n int, r *http.Request) int {
		if n == 1 {
			return http.StatusConflict
		}
		ms.mu.Lock()
		defer ms.mu.Unlock()
		ms.ExtensionStore["ext-epp"] = true
		return http.StatusConflict
	})
	testSubscribe(ms, "ext-bad", needs(ms, http.StatusBadRequest, "never"))

	added, err := push(SyncOptions{}, "ext-epp", "ext-exfil", "ext-bad")
	require.ErrorContains(t, err, "subscribing to ext-bad")
	require.NotContains(t, err.Error(), "ext-epp")
	require.Equal(t, []string{"ext-exfil", "ext-epp"}, added)
}

// Failures that the next extension would get too stop the push, and the error
// still names what was put aside before and what was not tried.
func TestSyncExtensionsStopsOnOtherFailures(t *testing.T) {
	for name, answer := range map[string]func(int, *http.Request) int{
		"missing permission": func(int, *http.Request) int { return http.StatusForbidden },
		"failing API":        func(int, *http.Request) int { return http.StatusServiceUnavailable },
		"no connection":      func(int, *http.Request) int { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			ms, push := newExtensionSyncTest(t)
			testSubscribe(ms, "ext-bad", needs(ms, http.StatusBadRequest, "never"))
			testSubscribe(ms, "ext-epp", answer)

			added, err := push(SyncOptions{}, "ext-artifact", "ext-bad", "ext-epp", "ext-exfil", "ext-yara")
			require.ErrorContains(t, err, "subscribing to ext-bad")
			require.ErrorContains(t, err, "subscribing to ext-epp")
			require.ErrorContains(t, err, "not tried: ext-exfil, ext-yara")
			require.Equal(t, []string{"ext-artifact"}, added)
			require.NotContains(t, subscribeCalls(ms), "ext-exfil")
		})
	}
}

// Once something failed, the push ends within its window, whatever is left.
func TestSyncExtensionsKeepsToItsWindow(t *testing.T) {
	ms := NewMockServer("00000000-0000-0000-0000-000000000001")
	defer ms.Close()
	names := []string{}
	for i := range 20 {
		name := fmt.Sprintf("ext-slow-%02d", i)
		names = append(names, name)
		testSubscribe(ms, name, noAnswer)
	}
	org, err := ms.NewOrganization()
	require.NoError(t, err)
	org.client.extensionSyncTimes = &extensionSyncTimes{try: 300 * time.Millisecond, window: time.Second, minTry: 100 * time.Millisecond, check: time.Second}
	started := time.Now()
	ops, err := org.SyncPush(OrgConfig{Extensions: names}, SyncOptions{SyncExtensions: true})
	require.Less(t, time.Since(started), 2*time.Second)
	require.ErrorContains(t, err, "subscribing to ext-slow-00")
	require.ErrorContains(t, err, "not tried: ")
	require.Empty(t, ops)

	// All of them would take 12 seconds: two tries of 300 ms each.
	require.Less(t, len(subscribeCalls(ms)), 6)
}
