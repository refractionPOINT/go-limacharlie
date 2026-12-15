package limacharlie

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

// The ai-sessions manager answers a new session with 201 Created. StartSession
// must report that session, and send the create once: every attempt the
// manager accepts starts a session on the caller's AI budget.
func TestAISessions_StartSession_CreatedIsSuccessAndSentOnce(t *testing.T) {
	ms, org := setupMock(t)
	ms.HiveStore["ai_agent/"+testOID] = map[string]HiveData{
		"agent": {Data: map[string]interface{}{"prompt": "investigate", "anthropic_secret": "sk-direct"}},
	}

	var posts atomic.Int32
	ms.CustomHandlers["/v1/api/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"session_id":"sess-1","status":"starting","created_at":"2026-12-15T08:09:05Z"}`))
	}

	resp, err := org.AI().StartSession(context.Background(), "agent", nil)
	require.NoError(t, err)
	require.Equal(t, "sess-1", resp["session_id"])
	require.Equal(t, "starting", resp["status"])
	require.Equal(t, int32(1), posts.Load(), "a session create must be sent exactly once")
}

// A failure that may have come after the manager acted (a 5xx, a dropped
// connection) is reported, not replayed: a replay could start a second
// session.
func TestAISessions_StartSession_ServerErrorIsNotReplayed(t *testing.T) {
	ms, org := setupMock(t)
	ms.HiveStore["ai_agent/"+testOID] = map[string]HiveData{
		"agent": {Data: map[string]interface{}{"prompt": "investigate", "anthropic_secret": "sk-direct"}},
	}

	var posts atomic.Int32
	ms.CustomHandlers["/v1/api/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal_error","message":"Internal server error"}`))
	}

	_, err := org.AI().StartSession(context.Background(), "agent", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "500")
	require.Equal(t, int32(1), posts.Load(), "a failed session create must not be replayed")
}

// StartSession picks the provider credentials the way the Python SDK and the
// D&R "start ai agent" action do, so agents set up for Bedrock, Vertex or a
// non-Anthropic provider start instead of failing with "anthropic_key is
// required".
func TestAISessions_StartSession_CredentialSources(t *testing.T) {
	ms, org := setupMock(t)

	ms.HiveStore["secret/"+testOID] = map[string]HiveData{
		"anthropic":   {Data: map[string]interface{}{"secret": "sk-ant"}},
		"openai":      {Data: map[string]interface{}{"secret": "sk-openai"}},
		"aws-id":      {Data: map[string]interface{}{"secret": "AKIDEXAMPLE"}},
		"aws-key":     {Data: map[string]interface{}{"secret": "aws-secret"}},
		"vertex-json": {Data: map[string]interface{}{"secret": "{\"type\":\"service_account\"}"}},
	}
	ms.HiveStore["ai_agent/"+testOID] = map[string]HiveData{
		"envelope": {Data: map[string]interface{}{
			"prompt":      "investigate",
			"provider":    "openai",
			"credentials": map[string]interface{}{"api_key": "hive://secret/openai"},
		}},
		"anthropic": {Data: map[string]interface{}{
			"prompt":           "investigate",
			"anthropic_secret": "hive://secret/anthropic",
		}},
		"bedrock": {Data: map[string]interface{}{
			"prompt": "investigate",
			"bedrock": map[string]interface{}{
				"region":                   "us-east-1",
				"access_key_id_secret":     "hive://secret/aws-id",
				"secret_access_key_secret": "hive://secret/aws-key",
			},
		}},
		"vertex": {Data: map[string]interface{}{
			"prompt": "investigate",
			"vertex": map[string]interface{}{
				"project_id":                  "proj-1",
				"region":                      "us-east5",
				"service_account_json_secret": "hive://secret/vertex-json",
			},
		}},
		// Older records could hold anthropic_secret beside a bedrock block;
		// they have always run on the Anthropic key.
		"combo": {Data: map[string]interface{}{
			"prompt":           "investigate",
			"anthropic_secret": "hive://secret/anthropic",
			"bedrock":          map[string]interface{}{"region": "us-east-1", "bearer_token_secret": "hive://secret/aws-key"},
		}},
		"none": {Data: map[string]interface{}{"prompt": "investigate"}},
	}

	var gotBody Dict
	ms.CustomHandlers["/v1/api/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		gotBody = nil
		require.NoError(t, json.Unmarshal(raw, &gotBody))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"session_id":"sess","status":"starting"}`))
	}
	start := func(definition string, opts *StartSessionOptions) Dict {
		t.Helper()
		_, err := org.AI().StartSession(context.Background(), definition, opts)
		require.NoError(t, err)
		return gotBody
	}
	str := func(s string) *string { return &s }

	cases := []struct {
		name         string
		definition   string
		opts         *StartSessionOptions
		wantProvider interface{} // nil: not sent
		wantCreds    map[string]interface{}
		wantKey      interface{} // nil: anthropic_key not sent
	}{
		{
			name: "record envelope", definition: "envelope",
			wantProvider: "openai",
			wantCreds:    map[string]interface{}{"api_key": "sk-openai"},
		},
		{
			name: "record anthropic_secret", definition: "anthropic",
			wantKey: "sk-ant",
		},
		{
			name: "record bedrock block", definition: "bedrock",
			wantProvider: "anthropic",
			wantCreds: map[string]interface{}{
				"auth": "bedrock", "region": "us-east-1",
				"access_key_id": "AKIDEXAMPLE", "secret_access_key": "aws-secret",
			},
		},
		{
			name: "record vertex block", definition: "vertex",
			wantProvider: "anthropic",
			wantCreds: map[string]interface{}{
				"auth": "vertex", "project_id": "proj-1", "region": "us-east5",
				"service_account_json": "{\"type\":\"service_account\"}",
			},
		},
		{
			name: "anthropic_secret wins over a bedrock block", definition: "combo",
			wantKey: "sk-ant",
		},
		{
			name: "no credential source", definition: "none",
			wantKey: "",
		},
		{
			name: "credentials override wins over the record", definition: "anthropic",
			opts:         &StartSessionOptions{Provider: str("openrouter"), Credentials: map[string]string{"api_key": "hive://secret/openai"}},
			wantProvider: "openrouter",
			wantCreds:    map[string]interface{}{"api_key": "sk-openai"},
		},
		{
			name: "anthropic_key override wins over the record envelope", definition: "envelope",
			opts:         &StartSessionOptions{AnthropicKey: str("hive://secret/anthropic"), Provider: str("anthropic")},
			wantProvider: "anthropic",
			wantKey:      "sk-ant",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := start(tc.definition, tc.opts)
			if tc.wantProvider == nil {
				require.NotContains(t, body, "provider")
			} else {
				require.Equal(t, tc.wantProvider, body["provider"])
			}
			if tc.wantCreds == nil {
				require.NotContains(t, body, "credentials")
			} else {
				require.Equal(t, tc.wantCreds, body["credentials"])
			}
			if tc.wantKey == nil {
				require.NotContains(t, body, "anthropic_key", "the envelope and anthropic_key are exclusive on the server")
			} else {
				require.Equal(t, tc.wantKey, body["anthropic_key"])
			}
		})
	}
}
