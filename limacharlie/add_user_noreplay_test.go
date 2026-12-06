package limacharlie

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// adds returns one runner per add call, each taking the path it serves. A
// replay of an add that the first attempt already made answers "already a
// member" with no role, or sends the legacy invite email twice, so none of
// these calls may be replayed after an ambiguous failure.
func addCalls(c *Client, org *Organization) map[string]struct {
	path string
	call func() error
} {
	type entry = struct {
		path string
		call func() error
	}
	g := c.GetGroup("g1")
	return map[string]entry{
		"org AddUser": {"/v1/orgs/" + testOID + "/users", func() error {
			_, err := org.AddUser("a@example.com", true, UserRoleOperator)
			return err
		}},
		"group AddMember": {"/v1/groups/g1/users", func() error {
			return g.AddMember("a@example.com", true)
		}},
		"group AddMemberWithResult": {"/v1/groups/g1/users", func() error {
			_, err := g.AddMemberWithResult("a@example.com", true)
			return err
		}},
		"group AddOwner": {"/v1/groups/g1/owners", func() error {
			return g.AddOwner("a@example.com", true)
		}},
		"group AddOwnerWithResult": {"/v1/groups/g1/owners", func() error {
			_, err := g.AddOwnerWithResult("a@example.com", true)
			return err
		}},
	}
}

func newAddFixture(t *testing.T) (*MockServer, *Client, *Organization) {
	t.Helper()
	ms := NewMockServer(testOID)
	t.Cleanup(ms.Close)
	c, err := ms.NewClient()
	require.NoError(t, err)
	org, err := ms.NewOrganization()
	require.NoError(t, err)
	return ms, c, org
}

func TestAddCallsDoNotReplayAfterAnAmbiguousFailure(t *testing.T) {
	// The names are fixed, the handlers need the paths: build once to list them.
	_, c0, org0 := newAddFixture(t)
	for name := range addCalls(c0, org0) {
		for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout} {
			t.Run(name+"/"+http.StatusText(status), func(t *testing.T) {
				ms, c, org := newAddFixture(t)
				entry := addCalls(c, org)[name]
				var calls atomic.Int32
				ms.CustomHandlers[entry.path] = func(w http.ResponseWriter, r *http.Request) {
					if calls.Add(1) == 1 {
						http.Error(w, "lost", status)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"success":true}`))
				}

				require.Error(t, entry.call())
				assert.EqualValues(t, 1, calls.Load(), "exactly one attempt")
			})
		}
	}
}

// The server takes the add and drops the connection before answering.
func TestAddCallsDoNotReplayATransportError(t *testing.T) {
	_, c0, org0 := newAddFixture(t)
	for name := range addCalls(c0, org0) {
		t.Run(name, func(t *testing.T) {
			ms, c, org := newAddFixture(t)
			entry := addCalls(c, org)[name]
			var calls atomic.Int32
			ms.CustomHandlers[entry.path] = func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						_ = conn.Close()
					}
					return
				}
				_, _ = w.Write([]byte(`{"success":true}`))
			}

			require.Error(t, entry.call())
			assert.EqualValues(t, 1, calls.Load(), "exactly one attempt")
		})
	}
}

// A 200 whose body cannot be parsed may follow a committed add too.
func TestAddCallsThatReadTheAnswerDoNotReplayAnUnparseableOne(t *testing.T) {
	for _, name := range []string{"org AddUser", "group AddMemberWithResult", "group AddOwnerWithResult"} {
		t.Run(name, func(t *testing.T) {
			ms, c, org := newAddFixture(t)
			entry := addCalls(c, org)[name]
			var calls atomic.Int32
			ms.CustomHandlers[entry.path] = func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					_, _ = w.Write([]byte(`{"succ`))
					return
				}
				_, _ = w.Write([]byte(`{"success":true}`))
			}

			require.Error(t, entry.call())
			assert.EqualValues(t, 1, calls.Load(), "exactly one attempt")
		})
	}
}

// An expired token is known to have had no effect: it is still refreshed and
// the add goes through.
func TestAddCallsStillRefreshAnExpiredJWT(t *testing.T) {
	_, c0, org0 := newAddFixture(t)
	for name := range addCalls(c0, org0) {
		t.Run(name, func(t *testing.T) {
			ms, c, org := newAddFixture(t)
			entry := addCalls(c, org)[name]
			var calls atomic.Int32
			var tokens []string
			ms.CustomHandlers[entry.path] = func(w http.ResponseWriter, r *http.Request) {
				tokens = append(tokens, r.Header.Get("Authorization"))
				w.Header().Set("Content-Type", "application/json")
				if calls.Add(1) == 1 {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":"token expired"}`))
					return
				}
				_, _ = w.Write([]byte(`{"success":true}`))
			}

			require.NoError(t, entry.call())
			assert.EqualValues(t, 2, calls.Load())
			require.Len(t, tokens, 2)
			assert.NotEqual(t, tokens[0], tokens[1], "the retry carries the refreshed token")
		})
	}
}
