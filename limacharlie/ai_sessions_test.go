package limacharlie

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// assertOrgIdentityHeaders checks the headers the org-scoped ai-sessions
// endpoints require. The mock client is created with an API key (and no UID),
// so the api-key Authorization override must be present and X-LC-OID set.
func assertOrgIdentityHeaders(t *testing.T, r *http.Request) {
	t.Helper()
	require.Equal(t, testOID, r.Header.Get("X-LC-OID"))
	require.True(t, len(r.Header.Get("Authorization")) > len("Bearer "),
		"expected an Authorization bearer header")
}

func TestAISessions_ListSessions(t *testing.T) {
	ms, org := setupMock(t)

	var gotMethod, gotPath, gotStatus string
	ms.CustomHandlers["/v1/org/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotStatus = r.URL.Query().Get("status")
		assertOrgIdentityHeaders(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sessions":[{"id":"sess-1"}],"next_cursor":"abc"}`))
	}

	resp, err := org.AI().ListSessions(context.Background(), &ListSessionsOptions{
		Status: "running",
		Limit:  10,
	})
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, "/v1/org/sessions", gotPath)
	require.Equal(t, "running", gotStatus)
	require.Equal(t, "abc", resp["next_cursor"])
	sessions, ok := resp["sessions"].([]interface{})
	require.True(t, ok)
	require.Len(t, sessions, 1)
}

func TestAISessions_GetSession(t *testing.T) {
	ms, org := setupMock(t)

	sessionID := "sess-42"
	var gotMethod, gotPath string
	ms.CustomHandlers["/v1/org/sessions/"+sessionID] = func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		assertOrgIdentityHeaders(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session":{"id":"sess-42","status":"running"}}`))
	}

	resp, err := org.AI().GetSession(context.Background(), sessionID)
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, "/v1/org/sessions/"+sessionID, gotPath)
	session, ok := resp["session"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "sess-42", session["id"])
}

func TestAISessions_GetSessionHistory(t *testing.T) {
	ms, org := setupMock(t)

	sessionID := "sess-7"
	var gotMethod, gotPath string
	ms.CustomHandlers["/v1/org/sessions/"+sessionID+"/history"] = func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		assertOrgIdentityHeaders(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"messages":[{"type":"user"},{"type":"assistant"}]}`))
	}

	resp, err := org.AI().GetSessionHistory(context.Background(), sessionID)
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, "/v1/org/sessions/"+sessionID+"/history", gotPath)
	messages, ok := resp["messages"].([]interface{})
	require.True(t, ok)
	require.Len(t, messages, 2)
}

func TestAISessions_TerminateSession(t *testing.T) {
	ms, org := setupMock(t)

	sessionID := "sess-kill"
	var gotMethod, gotPath string
	ms.CustomHandlers["/v1/org/sessions/"+sessionID] = func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		assertOrgIdentityHeaders(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"terminated":true}`))
	}

	resp, err := org.AI().TerminateSession(context.Background(), sessionID)
	require.NoError(t, err)
	require.Equal(t, http.MethodDelete, gotMethod)
	require.Equal(t, "/v1/org/sessions/"+sessionID, gotPath)
	require.Equal(t, true, resp["terminated"])
}

func TestAISessions_ListUsageIdentities(t *testing.T) {
	ms, org := setupMock(t)

	var gotMethod, gotPath string
	ms.CustomHandlers["/v1/org/usage/identities"] = func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		assertOrgIdentityHeaders(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identities":["key-a","key-b"]}`))
	}

	resp, err := org.AI().ListUsageIdentities(context.Background())
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, "/v1/org/usage/identities", gotPath)
	identities, ok := resp["identities"].([]interface{})
	require.True(t, ok)
	require.Len(t, identities, 2)
}

func TestAISessions_GetUsage(t *testing.T) {
	ms, org := setupMock(t)

	identity := "my-api-key"
	var gotMethod, gotPath string
	ms.CustomHandlers["/v1/org/usage/identities/"+identity] = func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		assertOrgIdentityHeaders(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identity":"my-api-key","usage":[{"tokens":100}]}`))
	}

	resp, err := org.AI().GetUsage(context.Background(), identity)
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, "/v1/org/usage/identities/"+identity, gotPath)
	require.Equal(t, "my-api-key", resp["identity"])
}

func TestAISessions_ListUserSessions(t *testing.T) {
	ms, org := setupMock(t)

	var gotMethod, gotPath, gotStatus string
	ms.CustomHandlers["/v1/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		// Guard against also matching /v1/sessions/{id}/... prefix routes.
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotStatus = r.URL.Query().Get("status")
		// User-scoped routes carry the JWT only; X-LC-OID is not sent.
		require.Empty(t, r.Header.Get("X-LC-OID"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sessions":[{"id":"chat-1"}],"next_cursor":""}`))
	}

	resp, err := org.AI().ListUserSessions(context.Background(), &ListSessionsOptions{Status: "ended"})
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, "/v1/sessions", gotPath)
	require.Equal(t, "ended", gotStatus)
	sessions, ok := resp["sessions"].([]interface{})
	require.True(t, ok)
	require.Len(t, sessions, 1)
}

func TestAISessions_GetUserSession(t *testing.T) {
	ms, org := setupMock(t)

	sessionID := "chat-42"
	var gotMethod, gotPath string
	ms.CustomHandlers["/v1/sessions/"+sessionID] = func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		require.Empty(t, r.Header.Get("X-LC-OID"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session":{"id":"chat-42"}}`))
	}

	resp, err := org.AI().GetUserSession(context.Background(), sessionID)
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, "/v1/sessions/"+sessionID, gotPath)
	session, ok := resp["session"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "chat-42", session["id"])
}

func TestAISessions_GetUserSessionHistory(t *testing.T) {
	ms, org := setupMock(t)

	sessionID := "chat-7"
	var gotMethod, gotPath string
	ms.CustomHandlers["/v1/sessions/"+sessionID+"/history"] = func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		require.Empty(t, r.Header.Get("X-LC-OID"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"messages":[{"type":"assistant"}]}`))
	}

	resp, err := org.AI().GetUserSessionHistory(context.Background(), sessionID)
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, "/v1/sessions/"+sessionID+"/history", gotPath)
	messages, ok := resp["messages"].([]interface{})
	require.True(t, ok)
	require.Len(t, messages, 1)
}

// TestAISessions_UIDHeader verifies that when a UID is configured on the client
// the X-LC-UID identity header is forwarded on org-scoped requests (mirroring
// ai.py's _org_auth_headers).
func TestAISessions_UIDHeader(t *testing.T) {
	ms, org := setupMock(t)
	org.client.options.UID = "user-123"

	var gotUID string
	ms.CustomHandlers["/v1/org/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		gotUID = r.Header.Get("X-LC-UID")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sessions":[]}`))
	}

	_, err := org.AI().ListSessions(context.Background(), nil)
	require.NoError(t, err)
	require.Equal(t, "user-123", gotUID)
}

// strictBearerAIServer stands in for the AI Sessions service, which accepts
// only the exact, case-sensitive "Bearer " scheme prefix and answers 401 to
// anything else before looking at the token. It also serves the org URL lookup
// so the client resolves the "ai" host to itself. Each AI route records the
// status it answered and the Authorization value it saw.
type strictBearerAIServer struct {
	srv *httptest.Server

	mu       sync.Mutex
	statuses map[string]int
	auth     map[string]string
}

func newStrictBearerAIServer(t *testing.T, oid string) *strictBearerAIServer {
	t.Helper()
	s := &strictBearerAIServer{statuses: map[string]int{}, auth: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/v1/orgs/%s/url", oid), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"url":{"ai":%q}}`, s.srv.URL)
	})
	route := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			authz := r.Header.Get("Authorization")
			status := http.StatusOK
			if !strings.HasPrefix(authz, "Bearer ") {
				status = http.StatusUnauthorized
			}
			s.mu.Lock()
			s.statuses[path] = status
			s.auth[path] = authz
			s.mu.Unlock()
			if status != http.StatusOK {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
	}
	route("/v1/org/sessions", `{"sessions":[]}`)
	route("/v1/org/usage/identities", `{"identities":[]}`)
	route("/v1/sessions", `{"sessions":[]}`)
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func (s *strictBearerAIServer) result(path string) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statuses[path], s.auth[path]
}

// newStrictBearerOrg builds an Organization through the public constructor,
// pointed at the fake service, with the given credentials.
func newStrictBearerOrg(t *testing.T, s *strictBearerAIServer, jwt, apiKey string) *Organization {
	t.Helper()
	org, err := NewOrganizationFromClientOptions(ClientOptions{
		OID:    testOID,
		JWT:    jwt,
		APIKey: apiKey,
		URL:    s.srv.URL,
		// No exchange should happen; point it at the fake so a stray
		// refresh can never leave the test process.
		JWTURL: s.srv.URL + "/jwt",
	}, nil)
	require.NoError(t, err)
	return org
}

// A client holding only a JWT (no API key) must be accepted by the AI Sessions
// service on both its org-scoped and user-scoped routes. The SDK used to send
// "bearer <JWT>", which the service rejects with 401.
func TestAISessions_JWTModeSendsStandardBearerScheme(t *testing.T) {
	const jwt = "header.payload.signature"
	s := newStrictBearerAIServer(t, testOID)
	ai := newStrictBearerOrg(t, s, jwt, "").AI()
	ctx := context.Background()

	_, err := ai.ListSessions(ctx, nil)
	require.NoError(t, err, "org sessions list in JWT mode")
	_, err = ai.ListUsageIdentities(ctx)
	require.NoError(t, err, "org usage identities in JWT mode")
	_, err = ai.ListUserSessions(ctx, nil)
	require.NoError(t, err, "user sessions list in JWT mode")

	for _, path := range []string{"/v1/org/sessions", "/v1/org/usage/identities", "/v1/sessions"} {
		status, authz := s.result(path)
		require.Equal(t, http.StatusOK, status, path)
		require.Equal(t, "Bearer "+jwt, authz, path)
	}
}

// With an API key configured, org-scoped routes keep sending the key itself
// (not the JWT) under the same standard scheme, and user-scoped routes keep
// sending the JWT.
func TestAISessions_APIKeyModeSendsBearerKeyOnOrgRoutes(t *testing.T) {
	const jwt = "header.payload.signature"
	const apiKey = "00000000-0000-4000-8000-0000000000aa"
	s := newStrictBearerAIServer(t, testOID)
	ai := newStrictBearerOrg(t, s, jwt, apiKey).AI()
	ctx := context.Background()

	_, err := ai.ListSessions(ctx, nil)
	require.NoError(t, err)
	_, err = ai.ListUsageIdentities(ctx)
	require.NoError(t, err)
	_, err = ai.ListUserSessions(ctx, nil)
	require.NoError(t, err)

	for _, path := range []string{"/v1/org/sessions", "/v1/org/usage/identities"} {
		status, authz := s.result(path)
		require.Equal(t, http.StatusOK, status, path)
		require.Equal(t, "Bearer "+apiKey, authz, path)
	}
	status, authz := s.result("/v1/sessions")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "Bearer "+jwt, authz)
}
