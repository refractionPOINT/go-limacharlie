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

// StartSession forwards only an Anthropic API key. A definition that reaches
// its provider another way is refused before anything is sent, with an error
// that says why, instead of the server's "one of anthropic_key, federation,
// bedrock, or vertex is required". No secret is read for it.
func TestAISessions_StartSession_UnsupportedCredentialSources(t *testing.T) {
	ms, org := setupMock(t)

	// Only the Anthropic key exists in the secret hive: resolving any other
	// reference would fail with a different error.
	ms.HiveStore["secret/"+testOID] = map[string]HiveData{
		"anthropic": {Data: map[string]interface{}{"secret": "sk-ant"}},
	}
	ms.HiveStore["ai_agent/"+testOID] = map[string]HiveData{
		"envelope": {Data: map[string]interface{}{
			"prompt":      "investigate",
			"provider":    "openai",
			"credentials": map[string]interface{}{"api_key": "hive://secret/openai"},
		}},
		"provider-only": {Data: map[string]interface{}{
			"prompt":   "investigate",
			"provider": "openrouter",
		}},
		"bedrock": {Data: map[string]interface{}{
			"prompt":  "investigate",
			"bedrock": map[string]interface{}{"region": "us-east-1", "bearer_token_secret": "hive://secret/aws"},
		}},
		"vertex": {Data: map[string]interface{}{
			"prompt": "investigate",
			"vertex": map[string]interface{}{"project_id": "p", "region": "us-east5", "service_account_json_secret": "hive://secret/sa"},
		}},
		// Older records could hold anthropic_secret beside another source; they
		// have always run on the Anthropic key and still do.
		"combo": {Data: map[string]interface{}{
			"prompt":           "investigate",
			"anthropic_secret": "hive://secret/anthropic",
			"bedrock":          map[string]interface{}{"region": "us-east-1", "bearer_token_secret": "hive://secret/aws"},
		}},
	}

	var posts atomic.Int32
	var gotBody Dict
	ms.CustomHandlers["/v1/api/sessions"] = func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		raw, _ := io.ReadAll(r.Body)
		gotBody = nil
		// Errorf, not require: this runs on the server's goroutine.
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("create body is not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"session_id":"sess","status":"starting"}`))
	}

	for _, tc := range []struct{ definition, want string }{
		{"envelope", `the "openai" provider with a credentials map`},
		{"provider-only", `the "openrouter" provider`},
		{"bedrock", "Amazon Bedrock credentials"},
		{"vertex", "Google Vertex AI credentials"},
	} {
		t.Run(tc.definition, func(t *testing.T) {
			_, err := org.AI().StartSession(context.Background(), tc.definition, nil)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
			require.Contains(t, err.Error(), "cannot be started this way; start it from a D&R rule or the LimaCharlie CLI")
			require.Equal(t, int32(0), posts.Load(), "nothing may be sent for an unsupported definition")
		})
	}

	t.Run("anthropic_secret beside another source", func(t *testing.T) {
		_, err := org.AI().StartSession(context.Background(), "combo", nil)
		require.NoError(t, err)
		require.Equal(t, "sk-ant", gotBody["anthropic_key"])
	})

	t.Run("an AnthropicKey override starts any definition", func(t *testing.T) {
		key := "hive://secret/anthropic"
		_, err := org.AI().StartSession(context.Background(), "envelope", &StartSessionOptions{AnthropicKey: &key})
		require.NoError(t, err)
		require.Equal(t, "sk-ant", gotBody["anthropic_key"])
	})
}
