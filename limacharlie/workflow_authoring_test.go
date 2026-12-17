package limacharlie

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkflowAuthoringFieldClassification(t *testing.T) {
	accepted := []string{
		`{"max_tokens":1024}`, `{"maxOutputTokens":4096}`, `{"token_limit":8000}`, `{"tokens":0}`,
		`{"oauth_enabled":false}`, `{"require_auth_token":true}`, `{"cookie_consent":true}`,
		`{"session_timeout":30}`, `{"secret_rotation":{"enabled":true}}`,
		`{"token_count":12}`, `{"token_ttl":30}`, `{"token_length":16}`, `{"token_expires_in":60}`,
		`{"password":""}`, `{"tokens":[]}`, `{"client_secret":{}}`,
		`{"author":"synthetic"}`, `{"monkey":"label"}`, `{"sessionTimeout":30}`, `{"APIKeyCount":2}`,
	}
	refused := []string{
		`{"access_token":42}`, `{"client_secret":42}`, `{"db_password":42}`, `{"x-api-key":42}`,
		`{"password":false}`, `{"password":{"value":42}}`, `{"passwords":[42]}`, `{"tokens":[42]}`,
		`{"PassWord":"synthetic"}`, `{"client_SeCrEt":42}`, `{"ACCESS_TOKEN":42}`, `{"accessToken":42}`, `{"clientSecret":42}`, `{"APIKey":42}`, `{"privateKey":42}`,
		`{"token_count":"synthetic"}`, `{"oauth_enabled":"synthetic"}`, `{"max_tokens":"synthetic"}`,
		`{"secret_rotation":{"value":"synthetic"}}`, `{"client_secret":[{"value":"synthetic"}]}`,
		`{"safe":"hive://secret/fixture"}`, `{"safe":"https://example.invalid/?sig=synthetic"}`,
	}
	for _, batch := range []struct {
		values []string
		deny   bool
	}{{accepted, false}, {refused, true}} {
		for _, raw := range batch.values {
			t.Run(raw, func(t *testing.T) {

				candidate := fmt.Sprintf(`{"version":2,"candidate_artifact_sha256":%q,"profiles":{"default":{"config":%s}}}`, newArtifact, raw)
				_, configErr := ParseWorkflowCandidate([]byte(candidate), testOID)
				libraryErr := ValidateWorkflowLibraryItem("example", WorkflowLibraryItem{Kind: WorkflowLibraryTemplate, Content: raw})
				for _, err := range []error{configErr, libraryErr} {
					if batch.deny {
						require.Error(t, err)
					} else {
						require.NoError(t, err)
					}
				}
			})
		}
	}
}
