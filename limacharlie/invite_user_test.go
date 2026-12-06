package limacharlie

import (
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inviteUserHandler answers POST /invite/user with a fixed status and body.
func inviteUserHandler(status int, body string, seen *url.Values) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/invite/user" {
			http.Error(w, "unexpected request", http.StatusTeapot)
			return
		}
		raw := readBody(r)
		if seen != nil {
			*seen = parseFormFromBody(raw)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestInviteUserResponseShapes(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		exists      bool
		sso         bool
		wantCreated bool
	}{
		{name: "account created", body: `{}`, wantCreated: true},
		{name: "account exists", body: `{"exists":true}`, exists: true},
		{name: "sso required", body: `{"sso_required":true}`, sso: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ms := NewMockServer(testOID)
			defer ms.Close()
			var form url.Values
			ms.CustomHandlers["/v1/invite/user"] = inviteUserHandler(http.StatusOK, tc.body, &form)
			c, err := ms.NewClient()
			require.NoError(t, err)

			resp, err := c.InviteUser("new.person@example.com")
			require.NoError(t, err)
			assert.Equal(t, tc.exists, resp.Exists)
			assert.Equal(t, tc.sso, resp.SSORequired)
			assert.Equal(t, tc.wantCreated, resp.AccountCreated())

			assert.Equal(t, "new.person@example.com", form.Get("user_email"))
		})
	}
}

func TestInviteUserRefusedForNonUserCredentials(t *testing.T) {
	ms := NewMockServer(testOID)
	defer ms.Close()
	ms.CustomHandlers["/v1/invite/user"] = inviteUserHandler(http.StatusUnauthorized,
		`{"error":"unauthorized: only users can invite users to limacharlie.io"}`, nil)
	c, err := ms.NewClient()
	require.NoError(t, err)

	resp, err := c.InviteUser("someone@example.com")
	require.Error(t, err)
	assert.Nil(t, resp)
	var restErr RESTError
	require.ErrorAs(t, err, &restErr)
	assert.Equal(t, http.StatusUnauthorized, restErr.StatusCode())
}

func TestOrganizationInviteUserUsesTheUserLevelEndpoint(t *testing.T) {
	ms := NewMockServer(testOID)
	defer ms.Close()
	org, err := ms.NewOrganization()
	require.NoError(t, err)

	resp, err := org.InviteUser("someone@example.com")
	require.NoError(t, err)
	assert.True(t, resp.AccountCreated())
	require.Len(t, ms.Calls(), 1)
	assert.Equal(t, "/v1/invite/user", ms.Calls()[0].Path)
}

func TestInviteUserRejectsAResponseThatIsNotAnObject(t *testing.T) {
	for name, body := range map[string]string{"empty": ``, "null": `null`, "array": `[]`, "string": `"ok"`} {
		t.Run(name, func(t *testing.T) {
			ms := NewMockServer(testOID)
			defer ms.Close()
			ms.CustomHandlers["/v1/invite/user"] = inviteUserHandler(http.StatusOK, body, nil)
			c, err := ms.NewClient()
			require.NoError(t, err)

			resp, err := c.InviteUser("a@example.com")
			require.Error(t, err)
			assert.Nil(t, resp)
		})
	}
}

// A lost answer must not be replayed: the replay would say "exists" for an
// account the first attempt created.
func TestInviteUserDoesNotReplayAfterAnAmbiguousFailure(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ms := NewMockServer(testOID)
			defer ms.Close()
			var calls atomic.Int32
			ms.CustomHandlers["/v1/invite/user"] = func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					http.Error(w, "lost", status)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"exists":true}`))
			}
			c, err := ms.NewClient()
			require.NoError(t, err)

			resp, err := c.InviteUser("a@example.com")
			require.Error(t, err)
			assert.Nil(t, resp)
			assert.EqualValues(t, 1, calls.Load(), "exactly one attempt")
		})
	}
}

// A 200 whose body cannot be parsed may follow a committed creation too.
func TestInviteUserDoesNotReplayAnUnparseableAnswer(t *testing.T) {
	ms := NewMockServer(testOID)
	defer ms.Close()
	var calls atomic.Int32
	ms.CustomHandlers["/v1/invite/user"] = func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"exis`))
			return
		}
		_, _ = w.Write([]byte(`{"exists":true}`))
	}
	c, err := ms.NewClient()
	require.NoError(t, err)

	_, err = c.InviteUser("a@example.com")
	require.Error(t, err)
	assert.EqualValues(t, 1, calls.Load(), "exactly one attempt")
}

func TestInviteUserStillRefreshesAnExpiredJWT(t *testing.T) {
	ms := NewMockServer(testOID)
	defer ms.Close()
	var calls atomic.Int32
	ms.CustomHandlers["/v1/invite/user"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"token expired"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}
	c, err := ms.NewClient()
	require.NoError(t, err)

	resp, err := c.InviteUser("a@example.com")
	require.NoError(t, err)
	assert.True(t, resp.AccountCreated())
	assert.EqualValues(t, 2, calls.Load())
}

// The typed refusal survives a JWT exchange that fails after the 401.
func TestInviteUserRefusalStaysTypedWhenTheJWTRefreshFails(t *testing.T) {
	ms := NewMockServer(testOID)
	defer ms.Close()
	ms.CustomHandlers["/v1/invite/user"] = inviteUserHandler(http.StatusUnauthorized,
		`{"error":"unauthorized: only users can invite users to limacharlie.io"}`, nil)
	ms.CustomHandlers["/jwt"] = func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	}
	c, err := ms.NewClient()
	require.NoError(t, err)

	_, err = c.InviteUser("a@example.com")
	require.Error(t, err)
	var restErr RESTError
	require.ErrorAs(t, err, &restErr)
	assert.Equal(t, http.StatusUnauthorized, restErr.StatusCode())
	assert.Contains(t, err.Error(), "only users can invite users")
}

func TestMockInviteUserNeedsAPostWithAnEmail(t *testing.T) {
	ms := NewMockServer(testOID)
	defer ms.Close()
	c, err := ms.NewClient()
	require.NoError(t, err)

	resp, err := c.InviteUser("a@example.com")
	require.NoError(t, err)
	assert.True(t, resp.AccountCreated())

	_, err = c.InviteUser("")
	require.Error(t, err)
}

func groupAddHandler(seen *http.Request, form *url.Values, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		*seen = *r
		*form = parseFormFromBody(readBody(r))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func TestGroupAddWithResult(t *testing.T) {
	for _, kind := range []string{"users", "owners"} {
		for _, tc := range []struct {
			name          string
			inviteMissing bool
			body          string
			inviteSent    bool
		}{
			{"invite sent", true, `{"data":{"invite_sent":true},"success":true}`, true},
			{"added", true, `{"data":{},"success":true}`, false},
			{"added without invite_missing", false, `{"data":{"success":true},"success":true}`, false},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				ms := NewMockServer(testOID)
				defer ms.Close()
				var seen http.Request
				var form url.Values
				ms.CustomHandlers["/v1/groups/g1/"+kind] = groupAddHandler(&seen, &form, tc.body)
				c, err := ms.NewClient()
				require.NoError(t, err)
				g := c.GetGroup("g1")

				var resp *GroupAddResponse
				if kind == "users" {
					resp, err = g.AddMemberWithResult("a@example.com", tc.inviteMissing)
				} else {
					resp, err = g.AddOwnerWithResult("a@example.com", tc.inviteMissing)
				}
				require.NoError(t, err)
				assert.True(t, resp.Success)
				assert.Equal(t, tc.inviteSent, resp.InviteSent())

				assert.Equal(t, http.MethodPost, seen.Method)
				assert.Contains(t, seen.Header.Get("Content-Type"), "application/x-www-form-urlencoded")
				assert.Equal(t, "a@example.com", form.Get("member_email"))
				if tc.inviteMissing {
					assert.Equal(t, "true", form.Get("invite_missing"))
				} else {
					assert.False(t, form.Has("invite_missing"))
				}
			})
		}
	}
}

// AddMember and AddOwner never read the answer: a 200 whose body is not JSON
// is still a success, and must not be replayed.
func TestGroupAddIgnoresTheBody(t *testing.T) {
	for _, kind := range []string{"users", "owners"} {
		t.Run(kind, func(t *testing.T) {
			ms := NewMockServer(testOID)
			defer ms.Close()
			var calls atomic.Int32
			ms.CustomHandlers["/v1/groups/g1/"+kind] = func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = w.Write([]byte("not json"))
			}
			c, err := ms.NewClient()
			require.NoError(t, err)
			g := c.GetGroup("g1")

			if kind == "users" {
				err = g.AddMember("a@example.com", true)
			} else {
				err = g.AddOwner("a@example.com", true)
			}
			require.NoError(t, err)
			assert.EqualValues(t, 1, calls.Load())
		})
	}
}
