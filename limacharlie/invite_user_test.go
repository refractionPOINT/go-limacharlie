package limacharlie

import (
	"net/http"
	"net/url"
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

func TestGroupAddWithResultReportsInviteSent(t *testing.T) {
	for _, kind := range []string{"users", "owners"} {
		t.Run(kind, func(t *testing.T) {
			ms := NewMockServer(testOID)
			defer ms.Close()
			var form url.Values
			ms.CustomHandlers["/v1/groups/g1/"+kind] = func(w http.ResponseWriter, r *http.Request) {
				form = parseFormFromBody(readBody(r))
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"invite_sent":true},"success":true}`))
			}
			c, err := ms.NewClient()
			require.NoError(t, err)
			g := c.GetGroup("g1")

			var resp *GroupAddResponse
			if kind == "users" {
				resp, err = g.AddMemberWithResult("a@example.com", true)
			} else {
				resp, err = g.AddOwnerWithResult("a@example.com", true)
			}
			require.NoError(t, err)
			assert.True(t, resp.Success)
			assert.True(t, resp.InviteSent())
			assert.Equal(t, "a@example.com", form.Get("member_email"))
			assert.Equal(t, "true", form.Get("invite_missing"))
		})
	}
}

func TestGroupAddWithResultAdded(t *testing.T) {
	ms := NewMockServer(testOID)
	defer ms.Close()
	ms.CustomHandlers["/v1/groups/g1/users"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{},"success":true}`))
	}
	c, err := ms.NewClient()
	require.NoError(t, err)

	resp, err := c.GetGroup("g1").AddMemberWithResult("a@example.com", false)
	require.NoError(t, err)
	assert.True(t, resp.Success)
	assert.False(t, resp.InviteSent())
}
