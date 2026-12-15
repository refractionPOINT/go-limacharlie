package limacharlie

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const startRouteJWT = "header.payload.signature"

var startRoutePath = "/v1/orgs/" + testOID + "/ui_actions/execute"

// startRouteRequest is one request the fake API received.
type startRouteRequest struct {
	method string
	path   string
	auth   string
	ctype  string
	body   []byte
}

// startRouteServer stands in for the LimaCharlie API. It records every request
// it receives, on any path, and answers the start route with answer. Any
// other path is an error: StartSession must not read the hive (or anything
// else) itself.
type startRouteServer struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	seen   []startRouteRequest
	answer func(w http.ResponseWriter, n int)
	// jwtAnswer, when set, answers the JWT exchange (startRouteJWTPath),
	// which is then not counted in seen.
	jwtAnswer func(w http.ResponseWriter)
	jwtCalls  int
}

const startRouteJWTPath = "/jwt"

func newStartRouteServer(t *testing.T) *startRouteServer {
	t.Helper()
	s := &startRouteServer{t: t}
	s.answer = func(w http.ResponseWriter, _ int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session_id":"sess-1","was_existing":false,"was_debounced":false}`))
	}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		if r.URL.Path == startRouteJWTPath && s.jwtAnswer != nil {
			s.jwtCalls++
			jwtAnswer := s.jwtAnswer
			s.mu.Unlock()
			jwtAnswer(w)
			return
		}
		s.seen = append(s.seen, startRouteRequest{
			method: r.Method,
			path:   r.URL.Path,
			auth:   r.Header.Get("Authorization"),
			ctype:  r.Header.Get("Content-Type"),
			body:   body,
		})
		n := len(s.seen)
		answer := s.answer
		s.mu.Unlock()
		if r.URL.Path != startRoutePath {
			// Errorf, not require: this runs on the server's goroutine.
			s.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		answer(w, n)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *startRouteServer) jwtCallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jwtCalls
}

func (s *startRouteServer) requests() []startRouteRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]startRouteRequest(nil), s.seen...)
}

// org builds an Organization pointed at the fake API with a JWT (and an
// optional API key), through the public constructor.
func (s *startRouteServer) org(t *testing.T, apiKey string) *Organization {
	t.Helper()
	return s.orgWithJWT(t, apiKey, startRouteJWT)
}

// orgWithJWT is org with the given starting JWT ("" makes the client get one
// from the JWT exchange first).
func (s *startRouteServer) orgWithJWT(t *testing.T, apiKey, jwt string) *Organization {
	t.Helper()
	org, err := NewOrganizationFromClientOptions(ClientOptions{
		OID:    testOID,
		JWT:    jwt,
		APIKey: apiKey,
		URL:    s.srv.URL,
		JWTURL: s.srv.URL + startRouteJWTPath,
	}, nil)
	require.NoError(t, err)
	return org
}

func sentKey(t *testing.T, r startRouteRequest) string {
	t.Helper()
	var key string
	require.NoError(t, json.Unmarshal(decodeStartBody(t, r.body)["idempotent_key"], &key))
	return key
}

// onlyStart returns the single request the fake API received, which must be
// the start route.
func (s *startRouteServer) onlyStart(t *testing.T) startRouteRequest {
	t.Helper()
	reqs := s.requests()
	require.Len(t, reqs, 1, "StartSession must send exactly one request, to the start route")
	require.Equal(t, http.MethodPost, reqs[0].method)
	require.Equal(t, startRoutePath, reqs[0].path)
	require.Equal(t, "application/json", reqs[0].ctype)
	return reqs[0]
}

func decodeStartBody(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &body))
	return body
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// With no options StartSession sends the route's fixed fields and nothing
// else: no overrides, no credential, and no hive read beforehand.
func TestAISessions_StartSession_CallsRouteOnly(t *testing.T) {
	s := newStartRouteServer(t)
	org := s.org(t, "00000000-0000-4000-8000-0000000000aa")

	resp, err := org.AI().StartSession(context.Background(), "hive://ai_agent/my-agent", nil)
	require.NoError(t, err)
	require.Equal(t, "sess-1", resp["session_id"])
	require.Equal(t, false, resp["was_existing"])
	require.Equal(t, false, resp["was_debounced"])

	req := s.onlyStart(t)
	// The route takes the caller's JWT, never the raw API key.
	require.Equal(t, "Bearer "+startRouteJWT, req.auth)

	body := decodeStartBody(t, req.body)
	require.ElementsMatch(t, []string{"source_hive", "record_name", "idempotent_key", "trigger_source"}, keysOf(body))
	require.JSONEq(t, `"ai_agent"`, string(body["source_hive"]))
	require.JSONEq(t, `"my-agent"`, string(body["record_name"]))
	require.JSONEq(t, `"api"`, string(body["trigger_source"]))
	var key string
	require.NoError(t, json.Unmarshal(body["idempotent_key"], &key))
	require.Regexp(t, uuidRe, key, "the SDK makes an idempotent key when the caller gives none")
	require.Equal(t, key, resp["idempotent_key"], "the answer carries the key the start was sent with")
}

// The API's answer names the idempotent key; the SDK passes it on.
func TestAISessions_StartSession_AnswerCarriesKey(t *testing.T) {
	s := newStartRouteServer(t)
	s.answer = func(w http.ResponseWriter, _ int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session_id":"sess-1","was_existing":true,"was_debounced":false,"idempotent_key":"alert:1"}`))
	}
	key := "alert:1"
	resp, err := s.org(t, "").AI().StartSession(context.Background(), "my-agent", &StartSessionOptions{IdempotentKey: &key})
	require.NoError(t, err)
	require.Equal(t, "alert:1", resp["idempotent_key"])
	require.Equal(t, "alert:1", sentKey(t, s.onlyStart(t)))
}

func keysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Each option lands under its own key in "overrides", with nothing else. Data
// goes as an object, not rendered into the prompt; Prompt is sent alone, to be
// appended by the server.
func TestAISessions_StartSession_OverrideMapping(t *testing.T) {
	str := func(s string) *string { return &s }
	num := func(n int) *int { return &n }
	flt := func(f float64) *float64 { return &f }
	yes := func(b bool) *bool { return &b }

	for _, tc := range []struct {
		name string
		opts StartSessionOptions
		want string
	}{
		{"prompt", StartSessionOptions{Prompt: str("look at host web-1")}, `{"prompt":"look at host web-1"}`},
		{"name", StartSessionOptions{Name: str("triage web-1")}, `{"name":"triage web-1"}`},
		{"data", StartSessionOptions{Data: Dict{"host": "web-1", "ports": []int{22, 443}, "nested": Dict{"a": true}}},
			`{"data":{"host":"web-1","ports":[22,443],"nested":{"a":true}}}`},
		{"empty data is not sent", StartSessionOptions{Data: Dict{}}, ``},
		{"max_budget_usd", StartSessionOptions{MaxBudgetUSD: flt(2.5)}, `{"max_budget_usd":2.5}`},
		{"ttl_seconds", StartSessionOptions{TTLSeconds: num(600)}, `{"ttl_seconds":600}`},
		{"max_turns", StartSessionOptions{MaxTurns: num(7)}, `{"max_turns":7}`},
		{"one_shot", StartSessionOptions{OneShot: yes(false)}, `{"one_shot":false}`},
		{"model", StartSessionOptions{Model: str("claude-sonnet-4-6")}, `{"model":"claude-sonnet-4-6"}`},
		{"effort", StartSessionOptions{Effort: str("high")}, `{"effort":"high"}`},
		{"task_budget_tokens", StartSessionOptions{TaskBudgetTokens: num(50000)}, `{"task_budget_tokens":50000}`},
		{"permission_mode", StartSessionOptions{PermissionMode: str("plan")}, `{"permission_mode":"plan"}`},
		{"allowed_tools", StartSessionOptions{AllowedTools: []string{"Read", "Bash"}}, `{"allowed_tools":["Read","Bash"]}`},
		{"empty allowed_tools replaces", StartSessionOptions{AllowedTools: []string{}}, `{"allowed_tools":[]}`},
		{"denied_tools", StartSessionOptions{DeniedTools: []string{"Write"}}, `{"denied_tools":["Write"]}`},
		{"plugins", StartSessionOptions{Plugins: []string{"lc-essentials"}}, `{"plugins":["lc-essentials"]}`},
		{"system_prompt_suffix", StartSessionOptions{SystemPromptSuffix: str("## Rules\n")}, `{"system_prompt_suffix":"## Rules\n"}`},
		{"empty system_prompt_suffix clears", StartSessionOptions{SystemPromptSuffix: str("")}, `{"system_prompt_suffix":""}`},
		{"all together", StartSessionOptions{
			Prompt: str("p"), Name: str("n"), Data: Dict{"k": "v"},
			MaxBudgetUSD: flt(1), TTLSeconds: num(60), MaxTurns: num(3), OneShot: yes(true),
			Model: str("m"), Effort: str("low"), TaskBudgetTokens: num(10), PermissionMode: str("acceptEdits"),
			AllowedTools: []string{"a"}, DeniedTools: []string{"d"}, Plugins: []string{"x"}, SystemPromptSuffix: str("s"),
		}, `{"prompt":"p","name":"n","data":{"k":"v"},"max_budget_usd":1,"ttl_seconds":60,"max_turns":3,"one_shot":true,
			"model":"m","effort":"low","task_budget_tokens":10,"permission_mode":"acceptEdits",
			"allowed_tools":["a"],"denied_tools":["d"],"plugins":["x"],"system_prompt_suffix":"s"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartRouteServer(t)
			opts := tc.opts
			_, err := s.org(t, "").AI().StartSession(context.Background(), "my-agent", &opts)
			require.NoError(t, err)

			body := decodeStartBody(t, s.onlyStart(t).body)
			if tc.want == "" {
				require.NotContains(t, body, "overrides")
				return
			}
			require.JSONEq(t, tc.want, string(body["overrides"]))
			require.JSONEq(t, `"api"`, string(body["trigger_source"]))
		})
	}
}

// The caller's idempotent key is sent as given; without one, every call gets
// its own.
func TestAISessions_StartSession_IdempotentKey(t *testing.T) {
	s := newStartRouteServer(t)
	ai := s.org(t, "").AI()

	key := "alert:1234.v2"
	_, err := ai.StartSession(context.Background(), "my-agent", &StartSessionOptions{IdempotentKey: &key})
	require.NoError(t, err)
	empty := ""
	_, err = ai.StartSession(context.Background(), "my-agent", &StartSessionOptions{IdempotentKey: &empty})
	require.NoError(t, err)
	_, err = ai.StartSession(context.Background(), "my-agent", nil)
	require.NoError(t, err)

	reqs := s.requests()
	require.Len(t, reqs, 3)
	keys := make([]string, 3)
	for i, r := range reqs {
		require.NoError(t, json.Unmarshal(decodeStartBody(t, r.body)["idempotent_key"], &keys[i]))
	}
	require.Equal(t, key, keys[0])
	require.Regexp(t, uuidRe, keys[1])
	require.Regexp(t, uuidRe, keys[2])
	require.NotEqual(t, keys[1], keys[2])
}

// A debounced start comes back as the route answers it.
func TestAISessions_StartSession_Debounced(t *testing.T) {
	s := newStartRouteServer(t)
	s.answer = func(w http.ResponseWriter, _ int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session_id":"","was_existing":false,"was_debounced":true}`))
	}
	resp, err := s.org(t, "").AI().StartSession(context.Background(), "my-agent", nil)
	require.NoError(t, err)
	require.Equal(t, "", resp["session_id"])
	require.Equal(t, true, resp["was_debounced"])
	s.onlyStart(t)
}

// Each refusal reaches the caller as an *AISessionStartError with the route's
// code and status, after exactly one request.
func TestAISessions_StartSession_Refusals(t *testing.T) {
	for _, tc := range []struct {
		status         int
		body           string
		code           string
		upstream       string
		retryable      bool
		outcomeUnknown bool
	}{
		{400, `{"error":"invalid request","code":"invalid_request"}`, AISessionStartInvalidRequest, "", false, false},
		{403, `{"error":"you need permission to edit this agent to change model","code":"override_not_permitted"}`, AISessionStartOverrideNotPermitted, "", false, false},
		{403, `{"error":"not authorized","code":"unauthorized"}`, AISessionStartUnauthorized, "", false, false},
		{403, `{"error":"restricted","code":"agent_acl_restricted"}`, AISessionStartAgentACLRestricted, "", false, false},
		{404, `{"error":"agent not found","code":"agent_not_found"}`, AISessionStartAgentNotFound, "", false, false},
		{400, `{"error":"the agent has no AI credentials","code":"no_credentials"}`, AISessionStartNoCredentials, "", false, false},
		{400, `{"error":"rejected by AI Sessions","code":"rejected","upstream_code":"invalid_request"}`, AISessionStartRejected, "invalid_request", false, false},
		{409, `{"error":"conflict","code":"conflict"}`, AISessionStartConflict, "", true, false},
		{503, `{"error":"too many starts in flight","code":"capacity"}`, AISessionStartCapacity, "", true, false},
		{503, `{"error":"lookup failed","code":"agent_lookup_failed"}`, AISessionStartAgentLookupFailed, "", true, false},
		{503, `{"error":"not available yet in this datacenter","code":"unavailable"}`, AISessionStartUnavailable, "", true, false},
		// The API says the session may already exist: the code alone does
		// not tell.
		{503, `{"error":"the start was not confirmed: it may have started; retry with the same idempotent_key to get that session instead of a new one","code":"unavailable","outcome_unknown":true}`,
			AISessionStartUnavailable, "", true, true},
		{400, `{"error":"rejected by AI Sessions","code":"rejected","upstream_code":"internal","outcome_unknown":true}`, AISessionStartRejected, "internal", true, true},
		// Not the API's own answer: something in front of it failed after
		// the start may have reached it.
		{503, `{"error":"not available yet in this datacenter"}`, "", "", true, true},
		{502, `<html>bad gateway</html>`, "", "", true, true},
		{504, `{"detail":"upstream timed out"}`, "", "", true, true},
	} {
		t.Run(tc.body, func(t *testing.T) {
			s := newStartRouteServer(t)
			s.answer = func(w http.ResponseWriter, _ int) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}
			_, err := s.org(t, "").AI().StartSession(context.Background(), "my-agent", nil)
			require.Error(t, err)
			var startErr *AISessionStartError
			require.True(t, errors.As(err, &startErr), "want *AISessionStartError, got %T: %v", err, err)
			require.Equal(t, tc.status, startErr.HTTPStatus)
			require.Equal(t, tc.code, startErr.Code)
			require.Equal(t, tc.upstream, startErr.UpstreamCode)
			require.Equal(t, tc.retryable, startErr.Retryable())
			require.Equal(t, tc.outcomeUnknown, startErr.OutcomeUnknown())
			require.NotEmpty(t, startErr.Message)
			if tc.code != "" {
				require.Contains(t, err.Error(), tc.code)
			}
			var restErr RESTError
			require.True(t, errors.As(err, &restErr), "the RESTError stays reachable")
			key := sentKey(t, s.onlyStart(t))
			require.Regexp(t, uuidRe, key)
			require.Equal(t, key, startErr.IdempotentKey, "the error names the key to retry with")
		})
	}
}

// A refusal names the caller's own idempotent key, to retry with.
func TestAISessions_StartSession_RefusalCarriesCallersKey(t *testing.T) {
	s := newStartRouteServer(t)
	s.answer = func(w http.ResponseWriter, _ int) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"not confirmed","code":"unavailable","outcome_unknown":true,"idempotent_key":"alert:7"}`))
	}
	key := "alert:7"
	_, err := s.org(t, "").AI().StartSession(context.Background(), "my-agent", &StartSessionOptions{IdempotentKey: &key})
	var startErr *AISessionStartError
	require.True(t, errors.As(err, &startErr), "want *AISessionStartError, got %T: %v", err, err)
	require.True(t, startErr.OutcomeUnknown())
	require.Equal(t, "alert:7", startErr.IdempotentKey)
	s.onlyStart(t)
}

// A lost answer is reported, not replayed: the session may have started.
func TestAISessions_StartSession_LostAnswerIsNotReplayed(t *testing.T) {
	s := newStartRouteServer(t)
	s.answer = func(w http.ResponseWriter, _ int) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("response writer cannot be hijacked")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}
	_, err := s.org(t, "").AI().StartSession(context.Background(), "my-agent", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "may have started")
	var startErr *AISessionStartError
	require.True(t, errors.As(err, &startErr), "want *AISessionStartError, got %T: %v", err, err)
	require.Equal(t, 0, startErr.HTTPStatus)
	require.Empty(t, startErr.Code)
	require.True(t, startErr.OutcomeUnknown())
	require.True(t, startErr.Retryable())
	require.Equal(t, sentKey(t, s.onlyStart(t)), startErr.IdempotentKey)
}

// A 200 whose body cannot be read is a start that may have happened.
func TestAISessions_StartSession_UnreadableSuccessIsOutcomeUnknown(t *testing.T) {
	s := newStartRouteServer(t)
	s.answer = func(w http.ResponseWriter, _ int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session_id":`))
	}
	_, err := s.org(t, "").AI().StartSession(context.Background(), "my-agent", nil)
	var startErr *AISessionStartError
	require.True(t, errors.As(err, &startErr), "want *AISessionStartError, got %T: %v", err, err)
	require.True(t, startErr.OutcomeUnknown())
	require.Equal(t, sentKey(t, s.onlyStart(t)), startErr.IdempotentKey)
}

// When the client must get its first token and cannot, nothing is sent, and
// the error does not say the session may have started.
func TestAISessions_StartSession_TokenFailureIsNotSent(t *testing.T) {
	s := newStartRouteServer(t)
	s.jwtAnswer = func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusInternalServerError)
	}
	_, err := s.orgWithJWT(t, "00000000-0000-4000-8000-0000000000aa", "").AI().StartSession(context.Background(), "my-agent", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not sent")
	var startErr *AISessionStartError
	require.False(t, errors.As(err, &startErr), "nothing was sent, so there is no start outcome: %v", err)
	require.Empty(t, s.requests())
	require.Equal(t, 1, s.jwtCallCount())
}

// An expired token's 401 is cured by one refresh and resent with the new
// token and the same idempotent key.
func TestAISessions_StartSession_UnauthorizedRefreshResendKeepsKey(t *testing.T) {
	s := newStartRouteServer(t)
	s.jwtAnswer = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jwt":"fresh.jwt.signature"}`))
	}
	s.answer = func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"token expired"}`))
			return
		}
		_, _ = w.Write([]byte(`{"session_id":"sess-1","was_existing":false,"was_debounced":false}`))
	}
	resp, err := s.org(t, "00000000-0000-4000-8000-0000000000aa").AI().StartSession(context.Background(), "my-agent", nil)
	require.NoError(t, err)
	require.Equal(t, "sess-1", resp["session_id"])

	reqs := s.requests()
	require.Len(t, reqs, 2)
	require.Equal(t, 1, s.jwtCallCount())
	require.Equal(t, "Bearer "+startRouteJWT, reqs[0].auth)
	require.Equal(t, "Bearer fresh.jwt.signature", reqs[1].auth)
	require.Equal(t, sentKey(t, reqs[0]), sentKey(t, reqs[1]))
	require.Equal(t, sentKey(t, reqs[0]), resp["idempotent_key"])
}

// A 401 to a token the call fetched itself (the client had none) is a refusal:
// no second token is fetched and nothing is resent.
func TestAISessions_StartSession_UnauthorizedAfterFreshTokenIsNotResent(t *testing.T) {
	s := newStartRouteServer(t)
	s.jwtAnswer = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jwt":"fresh.jwt.signature"}`))
	}
	s.answer = func(w http.ResponseWriter, _ int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"not authorized","code":"unauthorized"}`))
	}
	_, err := s.orgWithJWT(t, "00000000-0000-4000-8000-0000000000aa", "").AI().StartSession(context.Background(), "my-agent", nil)
	require.Error(t, err)
	var startErr *AISessionStartError
	require.True(t, errors.As(err, &startErr), "%v", err)
	require.Equal(t, http.StatusUnauthorized, startErr.HTTPStatus)

	req := s.onlyStart(t)
	require.Equal(t, "Bearer fresh.jwt.signature", req.auth)
	require.Equal(t, 1, s.jwtCallCount(), "a token fetched for this call must not be fetched again after a 401")
}

// A cached token that is refused is refreshed once and resent, and if the new
// token is refused too, that 401 is returned without a third attempt.
func TestAISessions_StartSession_UnauthorizedAfterRefreshOfCachedTokenStops(t *testing.T) {
	s := newStartRouteServer(t)
	s.jwtAnswer = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jwt":"fresh.jwt.signature"}`))
	}
	s.answer = func(w http.ResponseWriter, _ int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"not authorized","code":"unauthorized"}`))
	}
	_, err := s.org(t, "00000000-0000-4000-8000-0000000000aa").AI().StartSession(context.Background(), "my-agent", nil)
	var startErr *AISessionStartError
	require.True(t, errors.As(err, &startErr), "%v", err)
	require.Equal(t, http.StatusUnauthorized, startErr.HTTPStatus)

	reqs := s.requests()
	require.Len(t, reqs, 2)
	require.Equal(t, 1, s.jwtCallCount())
	require.Equal(t, sentKey(t, reqs[0]), sentKey(t, reqs[1]))
}

// A 429 is resent with the same idempotent key, so the resend can never start
// a second session.
func TestAISessions_StartSession_RateLimitResendKeepsKey(t *testing.T) {
	s := newStartRouteServer(t)
	s.answer = func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limited","code":"rate_limited"}`))
			return
		}
		_, _ = w.Write([]byte(`{"session_id":"sess-1","was_existing":true,"was_debounced":false}`))
	}
	org := s.org(t, "")
	org.client.rateLimitRetryDelay = time.Millisecond
	start := time.Now()
	resp, err := org.AI().StartSession(context.Background(), "my-agent", nil)
	require.NoError(t, err)
	require.Equal(t, true, resp["was_existing"])
	require.Less(t, time.Since(start), 5*time.Second, "the test must not wait out the real 429 delay")

	reqs := s.requests()
	require.Len(t, reqs, 2)
	require.Equal(t, string(decodeStartBody(t, reqs[0].body)["idempotent_key"]),
		string(decodeStartBody(t, reqs[1].body)["idempotent_key"]))
}

// The credential and environment options are gone: setting one is refused
// before anything is sent, so a caller cannot believe its key was used.
func TestAISessions_StartSession_RemovedOptionsRefused(t *testing.T) {
	key := "sk-test-not-a-real-key"
	for _, tc := range []struct {
		name string
		opts StartSessionOptions
	}{
		{"AnthropicKey", StartSessionOptions{AnthropicKey: &key}},
		{"LCAPIKey", StartSessionOptions{LCAPIKey: &key}},
		{"LCUID", StartSessionOptions{LCUID: &key}},
		{"Environment", StartSessionOptions{Environment: map[string]string{"FOO": "bar"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStartRouteServer(t)
			opts := tc.opts
			_, err := s.org(t, "").AI().StartSession(context.Background(), "my-agent", &opts)
			require.ErrorIs(t, err, ErrStartSessionOptionRemoved)
			require.Contains(t, err.Error(), "StartSessionOptions."+tc.name)
			require.NotContains(t, err.Error(), key)
			require.Empty(t, s.requests(), "nothing may be sent")
		})
	}
}

// An empty definition name is refused before anything is sent.
func TestAISessions_StartSession_EmptyDefinitionRefused(t *testing.T) {
	s := newStartRouteServer(t)
	for _, name := range []string{"", "hive://ai_agent/"} {
		_, err := s.org(t, "").AI().StartSession(context.Background(), name, nil)
		require.Error(t, err)
	}
	require.Empty(t, s.requests())
}
