package limacharlie

// Match the Hive authoring classifier at ec202377160259bddac282aa7d68bbb59b55e5f0.
// These checks are for shared library content and candidate config only.
// A policy or a connection has a different schema and can bind secret references.
import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

var (
	workflowSensitiveNameParts = []string{
		"authorization", "password", "passwd", "passphrase", "secret", "token", "api_key", "apikey", "api-key",
		"cookie", "credential", "private_key", "privatekey",
	}
	// Reject authorization values without mistaking ordinary test names for credentials.
	workflowAuthorizationRe = regexp.MustCompile(`(?i)^(bearer|basic)\s+([a-z0-9._~+/=-]+)$`)
	// Short words in prose occur anywhere, including suite lists and mocks.
	// Credential-named fields are always refused by the enclosing walker.
	workflowProseWordRe = regexp.MustCompile(`^[A-Z]?[a-z]+(-[A-Z]?[a-z]+)*$`)
	// workflowURLUserinfoRe matches a URL that carries a user or password.
	workflowURLUserinfoRe = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^/\s@]+@`)
)

func workflowNameIsSensitive(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "jwt", "auth", "oauth", "session", "signature", "private-key":
		return true
	}
	for _, part := range workflowSensitiveNameParts {
		if strings.Contains(lower, part) {
			return true
		}
	}
	return false
}

// Authoring keys describe either credential values or settings about them.
// Words identify scalar metadata exceptions. They must never weaken the
// conservative substring check for credential-bearing strings.
func workflowCredentialNoun(word string) bool {
	switch word {
	case "password", "passwords", "passwd", "passphrase", "secret", "secrets", "token", "tokens", "credential", "credentials", "cookie", "cookies", "session", "jwt", "authorization", "auth", "oauth", "signature", "apikey", "privatekey":
		return true
	}
	return false
}

func workflowAuthoringWords(name string) []string {
	var words []string
	segments := strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for _, segment := range segments {
		lower := strings.ToLower(segment)
		// Preserve case-insensitive nouns before splitting camelCase, so PassWord
		// and client_SeCrEt cannot disguise an ordinary credential slot.
		if workflowCredentialNoun(lower) {
			words = append(words, lower)
			continue
		}
		runes := []rune(segment)
		start := 0
		for i, r := range runes {
			if i > start && unicode.IsUpper(r) && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]) || (unicode.IsUpper(runes[i-1]) && i+1 < len(runes) && unicode.IsLower(runes[i+1]))) {
				words = append(words, strings.ToLower(string(runes[start:i])))
				start = i
			}
		}
		words = append(words, strings.ToLower(string(runes[start:])))
	}
	return words
}

// The first result protects strings throughout a sensitive subtree. The
// second refuses a nonempty value directly in a credential slot, regardless
// of its JSON type. Numeric counts and boolean requirements are metadata;
// their type does not make a credential-bearing string safe.
func workflowAuthoringField(name string, value any) (sensitive, credential bool) {
	words := workflowAuthoringWords(name)
	terminal := false
	for i, word := range words {
		noun := workflowCredentialNoun(word)
		if word == "key" || word == "keys" {
			noun = i > 0 && (words[i-1] == "api" || words[i-1] == "private")
		}
		sensitive = sensitive || noun
		if i == len(words)-1 {
			terminal = noun
		}
	}
	sensitive = sensitive || workflowNameIsSensitive(name)
	if !sensitive || !workflowNonemptyValue(value) {
		return sensitive, false
	}
	switch value.(type) {
	case string:
		return true, true
	case float64, json.Number, bool:
		return true, !workflowAuthoringScalarMetadata(words, value)
	}
	// A compact credential name has no metadata suffix to explain a container.
	// For descriptive subtrees such as secret_rotation, recursively check all
	// strings while permitting typed settings inside it.
	terminal = terminal || len(words) == 1
	return sensitive, terminal
}

// Scalar exceptions are explicit and type-specific. Failure to recognize a
// name must refuse the value, not accidentally classify it as metadata.
func workflowAuthoringScalarMetadata(words []string, value any) bool {
	if len(words) == 0 {
		return false
	}
	last := words[len(words)-1]
	switch value.(type) {
	case float64, json.Number:
		switch last {
		case "tokens", "count", "counts", "limit", "limits", "timeout", "ttl", "length":
			return true
		case "in":
			return len(words) > 1 && words[len(words)-2] == "expires"
		}
	case bool:
		if len(words) < 2 {
			return false
		}
		switch last {
		case "enabled", "disabled", "required", "consent":
			return true
		}
		switch words[0] {
		case "is", "has", "requires", "require", "use", "enable", "disable":
			return true
		}
	}
	return false
}

func workflowNonemptyValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case map[string]any:
		for _, child := range v {
			if workflowNonemptyValue(child) {
				return true
			}
		}
		return false
	case []any:
		for _, child := range v {
			if workflowNonemptyValue(child) {
				return true
			}
		}
		return false
	default:
		return true
	}
}

func workflowHasCredential(s string) bool {
	lower := strings.ToLower(s)
	auth := workflowAuthorizationRe.FindStringSubmatch(strings.TrimSpace(s))
	switch {
	case strings.Contains(lower, workflowSecretPrefix):
		return true
	case auth != nil && (len(auth[2]) >= 16 || !workflowProseWordRe.MatchString(auth[2])):
		return true
	case strings.Contains(lower, "-----begin") && strings.Contains(lower, "private key"):
		return true
	case workflowURLUserinfoRe.MatchString(s):
		return true
	}
	// Inspect URL query names after percent decoding, including a URL
	// embedded in a display label. Never echo the query value.
	for len(s) > 0 {
		i := strings.IndexAny(s, "?&;")
		if i < 0 {
			break
		}
		s = s[i+1:]
		param := s
		if j := strings.IndexAny(s, "?&;"); j >= 0 {
			param = s[:j]
		}
		k, _, ok := strings.Cut(param, "=")
		if !ok {
			continue
		}
		name, err := url.QueryUnescape(k)
		if err == nil && (workflowNameIsSensitive(name) || strings.EqualFold(name, "sig")) {
			return true
		}
	}
	return false
}

// Recognize retired documents by shape. A node called "source" and the
// source and target of a canvas edge are ordinary authoring metadata.
func retiredWorkflowDocument(m map[string]any, root bool) bool {
	var schema, steps, source, target, revisions, encodedSource bool
	for k, v := range m {
		switch strings.ToLower(k) {
		case "schema":
			if _, ok := v.(float64); ok {
				schema = true
			}
		case "steps":
			if _, ok := v.([]any); ok {
				steps = true
			}
		case "source":
			if text, ok := v.(string); ok {
				source = true
				encodedSource = encodedSource || strings.HasPrefix(strings.TrimSpace(text), "{")
			}
		case "target":
			if _, ok := v.(string); ok {
				target = true
			}
		case "revisions":
			if _, ok := v.([]any); ok {
				revisions = true
			}
		case "organization_keys":
			if _, ok := v.([]any); ok {
				return true
			}
		}
	}
	return schema && steps || encodedSource || source && (revisions || root && !target)
}

var workflowAuthValue = regexp.MustCompile(`(?i)(^|\s)(bearer|basic)\s+\S`)

func workflowReservedConfigKey(name string) bool {
	switch strings.ToLower(name) {
	case "identity", "headers", "owner", "mode", "sha256", "organization_keys", "workflow_policy", "policy",
		"package_sha256", "profile", "profile_sha256", "allow_manual", "allow_schedule", "allow_subflow", "dr_rules", "http_hosts", "extensions",
		"connections", "shared_connections", "tables", "targets", "operations", "activity_classes", "limits", "capture", "require_review",
		"inspect_seconds", "inspect_fields", "ai_agents", "ai_max_budget_usd", "ai_max_steps", "private_actions",
		"paused", "max_active", "max_starts_per_hour", "monitor", "fleet", "delegation", "source", "revisions",
		"source_orgs", "max_events_per_hour", "max_events_per_source_hour", "queue", "keep_releases", "max_start_delay_seconds", "inspect_step_values":
		return true
	}
	return false
}

// Decode at the boundary with the strict parser, which bounds nesting.
// A sensitive ancestor also protects string values under neutral keys.
// Hive treats an empty enclosing key as the library root, including through arrays.
func workflowSafeAuthoring(value any, config, sensitive, root bool) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return !(sensitive && v != "" || workflowHasCredential(v) || config && workflowAuthValue.MatchString(v))
	case map[string]any:
		if !config && retiredWorkflowDocument(v, root) {
			return false
		}
		for name, child := range v {
			childSensitive, credential := workflowAuthoringField(name, child)
			if credential || workflowHasCredential(name) || config && workflowReservedConfigKey(name) || !workflowSafeAuthoring(child, config, sensitive || childSensitive, name == "") {
				return false
			}
		}
	case []any:
		for _, child := range v {
			if !workflowSafeAuthoring(child, config, sensitive, root) {
				return false
			}
		}
	}
	return true
}
