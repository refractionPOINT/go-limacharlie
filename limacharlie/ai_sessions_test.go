package limacharlie

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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

func TestAISessions_StartSession(t *testing.T) {
	ms, org := setupMock(t)

	// Seed the ai_agent definition and the referenced secret in the hive store
	// so start_session can read the template and resolve the secret reference.
	ms.HiveStore["ai_agent/"+testOID] = map[string]HiveData{
		"my-agent": {
			Data: map[string]interface{}{
				"prompt":           "investigate",
				"name":             "tmpl-name",
				"model":            "claude-sonnet-4-6",
				"max_turns":        float64(5),
				"anthropic_secret": "hive://secret/anthropic",
				"environment": map[string]interface{}{
					"FOO": "bar",
				},
			},
		},
	}
	ms.HiveStore["secret/"+testOID] = map[string]HiveData{
		"anthropic": {
			Data: map[string]interface{}{
				"secret": "sk-resolved-key",
			},
		},
	}

	var gotMethod, gotPath string
	var gotBody Dict
	ms.CustomHandlers["/v1/api/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		assertOrgIdentityHeaders(t, r)
		require.Equal(t, "application/json", r.Header.Get("Content-Type"))
		raw, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(raw, &gotBody))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session_id":"new-sess","status":"starting"}`))
	}

	overridePrompt := "investigate this alert"
	resp, err := org.AI().StartSession(context.Background(), "hive://ai_agent/my-agent", &StartSessionOptions{
		Prompt: &overridePrompt,
		Data:   Dict{"alert_id": "abc"},
	})
	require.NoError(t, err)
	require.Equal(t, http.MethodPost, gotMethod)
	require.Equal(t, "/v1/api/sessions", gotPath)
	require.Equal(t, "starting", resp["status"])

	// Body assertions: prompt override applied + yaml data appended, secret
	// resolved, trigger_source set, profile carried over from the template.
	prompt, _ := gotBody["prompt"].(string)
	require.Contains(t, prompt, "investigate this alert")
	require.Contains(t, prompt, "Event data:")
	require.Contains(t, prompt, "alert_id: abc")
	require.Equal(t, "sk-resolved-key", gotBody["anthropic_key"])
	require.Equal(t, "cli", gotBody["trigger_source"])
	require.Equal(t, "tmpl-name", gotBody["name"])

	profile, ok := gotBody["profile"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "claude-sonnet-4-6", profile["model"])
	env, ok := profile["environment"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "bar", env["FOO"])
}

func TestAISessions_StartSession_Effort(t *testing.T) {
	ms, org := setupMock(t)

	ms.HiveStore["ai_agent/"+testOID] = map[string]HiveData{
		"with-effort": {
			Data: map[string]interface{}{
				"prompt": "investigate",
				"model":  "claude-sonnet-4-6",
				"effort": "medium",
			},
		},
		"no-effort": {
			Data: map[string]interface{}{
				"prompt": "investigate",
				"model":  "claude-sonnet-4-6",
			},
		},
	}

	var gotProfile map[string]interface{}
	ms.CustomHandlers["/v1/api/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body Dict
		require.NoError(t, json.Unmarshal(raw, &body))
		gotProfile, _ = body["profile"].(map[string]interface{})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session_id":"new-sess","status":"starting"}`))
	}

	start := func(definition string, opts *StartSessionOptions) map[string]interface{} {
		t.Helper()
		gotProfile = nil
		_, err := org.AI().StartSession(context.Background(), definition, opts)
		require.NoError(t, err)
		require.NotNil(t, gotProfile)
		return gotProfile
	}

	// The template's effort is carried into the inline profile.
	profile := start("with-effort", nil)
	require.Equal(t, "medium", profile["effort"])

	// An override replaces the template's effort.
	high := "high"
	profile = start("with-effort", &StartSessionOptions{Effort: &high})
	require.Equal(t, "high", profile["effort"])

	// An override applies when the template has none.
	maxEffort := "max"
	profile = start("no-effort", &StartSessionOptions{Effort: &maxEffort})
	require.Equal(t, "max", profile["effort"])

	// Unset everywhere: no effort key is sent, so the model's default applies.
	profile = start("no-effort", &StartSessionOptions{})
	_, present := profile["effort"]
	require.False(t, present, "effort must not be sent when unset")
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

func TestAISessions_StartSession_SystemPromptSuffix(t *testing.T) {
	ms, org := setupMock(t)

	const suffix = "## Triage rules\n\nFields look like {{ .event.HOST }}.\n"
	ms.HiveStore["ai_agent/"+testOID] = map[string]HiveData{
		"with-suffix": {
			Data: map[string]interface{}{
				"prompt":               "investigate",
				"model":                "claude-sonnet-4-6",
				"system_prompt_suffix": suffix,
			},
		},
		"no-suffix": {
			Data: map[string]interface{}{
				"prompt": "investigate",
				"model":  "claude-sonnet-4-6",
			},
		},
	}

	var gotBody Dict
	ms.CustomHandlers["/v1/api/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		gotBody = nil
		require.NoError(t, json.Unmarshal(raw, &gotBody))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session_id":"new-sess","status":"starting"}`))
	}

	start := func(definition string, opts *StartSessionOptions) (Dict, map[string]interface{}) {
		t.Helper()
		_, err := org.AI().StartSession(context.Background(), definition, opts)
		require.NoError(t, err)
		profile, _ := gotBody["profile"].(map[string]interface{})
		require.NotNil(t, profile)
		return gotBody, profile
	}

	// The template's suffix reaches the profile byte for byte and stays out of
	// the prompt, even with event data, and off the top-level request.
	body, profile := start("with-suffix", &StartSessionOptions{Data: Dict{"host": "web-1"}})
	require.Equal(t, suffix, profile["system_prompt_suffix"])
	require.NotContains(t, body, "system_prompt_suffix")
	require.NotContains(t, body["prompt"], "Triage rules")

	// An override replaces it, and applies to a template without one.
	other := "Other rules."
	_, profile = start("with-suffix", &StartSessionOptions{SystemPromptSuffix: &other})
	require.Equal(t, "Other rules.", profile["system_prompt_suffix"])
	_, profile = start("no-suffix", &StartSessionOptions{SystemPromptSuffix: &other})
	require.Equal(t, "Other rules.", profile["system_prompt_suffix"])

	// No template value and no override sends nothing; an empty override
	// clears the template's value.
	_, profile = start("no-suffix", nil)
	require.NotContains(t, profile, "system_prompt_suffix")
	empty := ""
	_, profile = start("with-suffix", &StartSessionOptions{SystemPromptSuffix: &empty})
	require.NotContains(t, profile, "system_prompt_suffix")
	require.Equal(t, "claude-sonnet-4-6", profile["model"])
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
