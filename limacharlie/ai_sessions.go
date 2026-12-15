package limacharlie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// This file ports the AI sessions / usage surface of the Python SDK
// (limacharlie/sdk/ai.py and limacharlie/sdk/ai_session.py) to Go so the
// MCP server can drive AI sessions through the Go SDK.
//
// The ai-sessions service is a SEPARATE micro-service host, resolved per-org
// from the "ai" entry of the organization's URL map (see
// Organization.getServiceRoot). It is NOT served from api.limacharlie.io.
// StartSession is the exception: it asks the LimaCharlie API to start a saved
// agent, and the org's own datacenter reads the agent and its credentials and
// creates the session.
//
// SCOPE: only the REST endpoints are implemented here. The WebSocket
// attach/chat streaming protocol (the SessionAttachment class in
// ai_session.py and the owner-interactive / org read-only /v1/ws/* routes)
// is intentionally OUT OF SCOPE: it is not REST and is not needed for the
// MCP REST parity work.

// hiveAIAgentPrefix is the URI form of an ai_agent hive reference. StartSession
// accepts both a bare record key and this prefixed form.
const hiveAIAgentPrefix = "hive://ai_agent/"

// startSessionTimeout bounds one StartSession call. The API gives the
// datacenter up to 60 seconds to read the agent and create the session.
const startSessionTimeout = 90 * time.Second

// ErrStartSessionOptionRemoved is returned (wrapped) by StartSession when a
// deprecated credential or environment option is set. Nothing is sent.
var ErrStartSessionOptionRemoved = errors.New("option no longer supported by StartSession")

// The codes an AI agent start can be refused with (AISessionStartError.Code).
const (
	AISessionStartInvalidRequest         = "invalid_request"
	AISessionStartUnauthorized           = "unauthorized"
	AISessionStartOverrideNotPermitted   = "override_not_permitted"
	AISessionStartAgentNotFound          = "agent_not_found"
	AISessionStartAgentDisabled          = "agent_disabled"
	AISessionStartAgentACLRestricted     = "agent_acl_restricted"
	AISessionStartAgentSegmentRestricted = "agent_segment_restricted"
	AISessionStartAgentLookupFailed      = "agent_lookup_failed"
	AISessionStartSecretUnavailable      = "secret_unavailable"
	AISessionStartNoCredentials          = "no_credentials"
	AISessionStartNoLCAPIKey             = "no_lc_api_key"
	AISessionStartInvalidAgent           = "invalid_agent"
	AISessionStartRejected               = "rejected"
	AISessionStartConflict               = "conflict"
	AISessionStartRateLimited            = "rate_limited"
	AISessionStartCapacity               = "capacity"
	AISessionStartUnavailable            = "unavailable"
	AISessionStartNotConfigured          = "not_configured"
)

// AISessionStartError is a start the API refused, or one whose outcome the
// SDK could not read. Code is one of the AISessionStart* codes when the API
// named one, and "" when the answer carried none (an error from in front of
// the API, for example) or there was no answer at all (HTTPStatus 0).
//
// When OutcomeUnknown is true the session may have started: call StartSession
// again with IdempotentKey (StartSessionOptions.IdempotentKey) to get that
// session (was_existing true) instead of starting a second one.
type AISessionStartError struct {
	// HTTPStatus is the status the API answered with, or 0 when no answer
	// could be read (the connection failed or timed out).
	HTTPStatus int
	// Code is the refusal's code, e.g. "override_not_permitted".
	Code string
	// Message is the API's text for the refusal: a fixed text that never
	// holds a credential or the AI provider's own answer. For an answer that
	// is not the API's own (a proxy's error page), it is the start of that
	// answer.
	Message string
	// UpstreamCode is the AI Sessions service's own code for a "rejected"
	// start, when the API passed one on.
	UpstreamCode string
	// IdempotentKey is the key this start was sent with: the caller's, or
	// the one the SDK made when the caller gave none. Retry with it.
	IdempotentKey string

	// outcomeUnknown is the API's "outcome_unknown" field.
	outcomeUnknown bool
	err            error
}

func (e *AISessionStartError) Error() string {
	var b strings.Builder
	if e.HTTPStatus == 0 {
		b.WriteString("AI session start not confirmed (no answer)")
	} else {
		b.WriteString("AI session start refused (HTTP ")
		b.WriteString(strconv.Itoa(e.HTTPStatus))
		if e.Code != "" {
			b.WriteString(", ")
			b.WriteString(e.Code)
		}
		if e.UpstreamCode != "" {
			b.WriteString(", upstream ")
			b.WriteString(e.UpstreamCode)
		}
		b.WriteString(")")
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	if e.HTTPStatus == 0 && e.err != nil {
		b.WriteString(": ")
		b.WriteString(e.err.Error())
	}
	return b.String()
}

// Unwrap returns the underlying error: the RESTError of the API's answer, or
// the transport error when there was none.
func (e *AISessionStartError) Unwrap() error {
	return e.err
}

// Retryable reports whether the same start may succeed if sent again later,
// with the same IdempotentKey. It is true whenever OutcomeUnknown is.
func (e *AISessionStartError) Retryable() bool {
	switch e.Code {
	case AISessionStartAgentLookupFailed, AISessionStartCapacity, AISessionStartRateLimited,
		AISessionStartConflict, AISessionStartUnavailable:
		return true
	}
	return e.OutcomeUnknown()
}

// OutcomeUnknown reports whether the session may have started anyway. That is
// the case when the API says so ("outcome_unknown": true, after it sent the
// start on and got no clear answer back), and when the request may have
// reached the API but no answer of the API's own came back: no answer at all,
// or a server-side error from in front of the API (a proxy's error page or a
// gateway timeout, with no code). Call StartSession again with the same
// IdempotentKey: it returns the session if it started (was_existing true),
// and starts it otherwise.
func (e *AISessionStartError) OutcomeUnknown() bool {
	if e.outcomeUnknown {
		return true
	}
	return e.Code == "" && (e.HTTPStatus == 0 || e.HTTPStatus >= 500)
}

// maxStartErrorMessage caps the text kept from an answer that is not the
// API's own JSON (a proxy's HTML page, for example).
const maxStartErrorMessage = 512

// newAISessionStartError reads a refusal from the API's answer:
// {"error": "<message>", "code": "<code>", "upstream_code"?: "<code>",
// "outcome_unknown"?: true}. sentKey is the idempotent key the request
// carried (the API's answer echoes the same key).
func newAISessionStartError(restErr RESTError, sentKey string) *AISessionStartError {
	e := &AISessionStartError{HTTPStatus: restErr.StatusCode(), IdempotentKey: sentKey, err: restErr}
	var body struct {
		Error          string `json:"error"`
		Code           string `json:"code"`
		UpstreamCode   string `json:"upstream_code"`
		OutcomeUnknown bool   `json:"outcome_unknown"`
	}
	if err := json.Unmarshal([]byte(restErr.body), &body); err == nil {
		e.Code = body.Code
		e.Message = body.Error
		e.UpstreamCode = body.UpstreamCode
		e.outcomeUnknown = body.OutcomeUnknown
		if e.Message != "" {
			return e
		}
	}
	msg := strings.TrimSpace(restErr.body)
	if len(msg) > maxStartErrorMessage {
		msg = msg[:maxStartErrorMessage] + "..."
	}
	e.Message = msg
	return e
}

// AISessions is the accessor for the org's AI sessions / usage REST endpoints.
// It mirrors the Python SDK's AI class (limacharlie/sdk/ai.py), restricted to
// the AI session management and usage surface. Obtain one via Organization.AI.
type AISessions struct {
	org *Organization
}

// AI returns an accessor for the organization's AI sessions and usage
// endpoints. Mirrors instantiating the Python SDK's AI class.
func (org *Organization) AI() *AISessions {
	return &AISessions{org: org}
}

// serviceRoot resolves the scheme-prefixed ai-sessions base host for this org,
// with no trailing slash. Mirrors ai.py's _get_ai_url (sans the hardcoded
// production fallback: the Go SDK relies on the org's URL map carrying "ai").
func (a *AISessions) serviceRoot() (string, error) {
	root, err := a.org.getServiceRoot("ai")
	if err != nil {
		return "", fmt.Errorf("failed to resolve ai-sessions URL: %w", err)
	}
	return root, nil
}

// orgAuthHeaders builds the identity headers for the org-scoped ai-sessions
// endpoints. Mirrors ai.py's _org_auth_headers plus the api-key path used by
// _org_request:
//   - X-LC-OID is always set.
//   - X-LC-UID is set only when a UID is configured.
//   - Authorization: Bearer <APIKey> is set (overriding the default JWT) when
//     an API key is configured; the foundation applies extraHeaders last so
//     this wins over the default JWT Authorization header.
func (a *AISessions) orgAuthHeaders() map[string]string {
	opts := a.org.client.options
	headers := map[string]string{
		"X-LC-OID": a.org.GetOID(),
	}
	if opts.UID != "" {
		headers["X-LC-UID"] = opts.UID
	}
	if opts.APIKey != "" {
		headers["Authorization"] = fmt.Sprintf("Bearer %s", opts.APIKey)
	}
	return headers
}

// userAuthHeaders builds the headers for the user-scoped ai-sessions endpoints.
// Mirrors ai.py's _user_request: user-scoped routes identify the caller via
// their JWT's UID alone, so no X-LC-OID and no raw-API-key Authorization
// override are sent; the foundation's default JWT Authorization header is used.
func (a *AISessions) userAuthHeaders() map[string]string {
	return map[string]string{}
}

// orgRequest performs an authenticated request against an org-scoped
// ai-sessions endpoint. Mirrors ai.py's _org_request. path must be
// service-root-relative and begin with "/" (e.g. "/v1/org/sessions").
func (a *AISessions) orgRequest(ctx context.Context, verb string, path string, query Dict, response interface{}) error {
	root, err := a.serviceRoot()
	if err != nil {
		return err
	}
	req := makeDefaultRequest(response).
		withURLRoot(root).
		withExtraHeaders(a.orgAuthHeaders())
	if len(query) != 0 {
		req = req.withQueryData(query)
	}
	if err := a.org.client.reliableRequest(ctx, verb, path, req); err != nil {
		return fmt.Errorf("ai-sessions request %s %s failed: %w", verb, path, err)
	}
	return nil
}

// userRequest performs a request against a user-scoped ai-sessions endpoint.
// Mirrors ai.py's _user_request. path must begin with "/".
func (a *AISessions) userRequest(ctx context.Context, verb string, path string, query Dict, response interface{}) error {
	root, err := a.serviceRoot()
	if err != nil {
		return err
	}
	req := makeDefaultRequest(response).
		withURLRoot(root).
		withExtraHeaders(a.userAuthHeaders())
	if len(query) != 0 {
		req = req.withQueryData(query)
	}
	if err := a.org.client.reliableRequest(ctx, verb, path, req); err != nil {
		return fmt.Errorf("ai-sessions request %s %s failed: %w", verb, path, err)
	}
	return nil
}

// StartSessionOptions carries the optional overrides for StartSession. A nil
// pointer or a nil slice keeps the agent's saved value.
//
// Anyone allowed to run the agent (the ai_agent.exec permission) may add to
// its prompt, pass data, name the session and tighten its limits: a lower
// MaxBudgetUSD, TTLSeconds or MaxTurns than the agent's, or OneShot true.
//
// Every other override needs permission to edit the agent (ai_agent.set) as
// well: Model, Effort, TaskBudgetTokens, PermissionMode, AllowedTools,
// DeniedTools, Plugins, SystemPromptSuffix, and any limit looser than the
// agent's own (a higher MaxBudgetUSD, TTLSeconds or MaxTurns, or OneShot false
// on an agent saved with one_shot). Without it the start is refused with the
// code "override_not_permitted"; a looser limit is never quietly capped to
// the agent's own. An agent with no budget cap or no turn limit takes any
// value as a tightening; one with no TTL counts as 3600 seconds.
//
// The agent's credentials are always its own: nothing here can supply or
// replace an AI provider key, a LimaCharlie key or an environment value.
type StartSessionOptions struct {
	// Prompt is appended to the agent's saved prompt. At most 64 KiB.
	Prompt *string
	// Name is the session's display name (default: the agent's name). At most
	// 256 bytes.
	Name *string
	// IdempotentKey deduplicates starts: a start with the key of a session
	// already started returns that session with was_existing true. Letters,
	// digits and "_.:-", at most 256 characters. When nil or empty, the SDK
	// makes one per call, so a replay of the same call never starts a second
	// session.
	IdempotentKey *string
	// Data is given to the session as its untrusted data block, rendered by
	// the server the same way as a D&R detection's data. At most 128 KiB as
	// compact JSON.
	Data Dict

	// Model replaces the agent's model (e.g. "claude-sonnet-4-6"). Needs
	// ai_agent.set.
	Model *string
	// Effort replaces the reasoning effort: "low", "medium", "high", "xhigh"
	// or "max". Needs ai_agent.set. The server validates the value.
	Effort *string
	// MaxTurns sets the maximum number of agent turns (1 to 10000). More turns
	// than the agent allows needs ai_agent.set.
	MaxTurns *int
	// MaxBudgetUSD sets the hard USD cost cap (above 0, at most 1000). A cap
	// above the agent's needs ai_agent.set.
	MaxBudgetUSD *float64
	// TaskBudgetTokens replaces the per-task token budget. Needs ai_agent.set.
	TaskBudgetTokens *int
	// TTLSeconds sets the session time-to-live in seconds (1 to 86400). A TTL
	// above the agent's needs ai_agent.set.
	TTLSeconds *int
	// OneShot, when set, forces one_shot on or off. Turning it off on an agent
	// saved with one_shot needs ai_agent.set.
	OneShot *bool
	// PermissionMode replaces the permission mode ("acceptEdits", "plan",
	// "bypassPermissions"). Needs ai_agent.set.
	PermissionMode *string
	// AllowedTools replaces the allowed tools list. Needs ai_agent.set.
	AllowedTools []string
	// DeniedTools replaces the denied tools list. Needs ai_agent.set.
	DeniedTools []string
	// Plugins replaces the enabled plugins list. Needs ai_agent.set.
	Plugins []string
	// SystemPromptSuffix replaces the text appended to the end of the
	// session's system prompt. Use it for fixed instructions: unlike Prompt
	// it is the same in every session of the agent, so the AI provider's
	// prompt cache can reuse it. An empty string clears the agent's value.
	// Needs ai_agent.set. The server caps it at 65536 bytes.
	SystemPromptSuffix *string

	// Deprecated: the agent's saved environment is used as is. Setting this
	// makes StartSession return ErrStartSessionOptionRemoved.
	Environment map[string]string
	// Deprecated: the agent's own credentials are used. Setting this makes
	// StartSession return ErrStartSessionOptionRemoved.
	AnthropicKey *string
	// Deprecated: the agent's own LimaCharlie API key is used. Setting this
	// makes StartSession return ErrStartSessionOptionRemoved.
	LCAPIKey *string
	// Deprecated: the agent's own LimaCharlie user is used. Setting this
	// makes StartSession return ErrStartSessionOptionRemoved.
	LCUID *string
}

// removedOptions names the deprecated options that are set, in a fixed order.
func (o *StartSessionOptions) removedOptions() []string {
	var set []string
	if o.Environment != nil {
		set = append(set, "Environment")
	}
	if o.AnthropicKey != nil {
		set = append(set, "AnthropicKey")
	}
	if o.LCAPIKey != nil {
		set = append(set, "LCAPIKey")
	}
	if o.LCUID != nil {
		set = append(set, "LCUID")
	}
	return set
}

// overrides builds the request's "overrides" object, or nil when there are
// none.
func (o *StartSessionOptions) overrides() Dict {
	ov := Dict{}
	if o.Prompt != nil {
		ov["prompt"] = *o.Prompt
	}
	if o.Name != nil {
		ov["name"] = *o.Name
	}
	if len(o.Data) != 0 {
		ov["data"] = o.Data
	}
	if o.Model != nil {
		ov["model"] = *o.Model
	}
	if o.Effort != nil {
		ov["effort"] = *o.Effort
	}
	if o.MaxTurns != nil {
		ov["max_turns"] = *o.MaxTurns
	}
	if o.MaxBudgetUSD != nil {
		ov["max_budget_usd"] = *o.MaxBudgetUSD
	}
	if o.TaskBudgetTokens != nil {
		ov["task_budget_tokens"] = *o.TaskBudgetTokens
	}
	if o.TTLSeconds != nil {
		ov["ttl_seconds"] = *o.TTLSeconds
	}
	if o.OneShot != nil {
		ov["one_shot"] = *o.OneShot
	}
	if o.PermissionMode != nil {
		ov["permission_mode"] = *o.PermissionMode
	}
	if o.AllowedTools != nil {
		ov["allowed_tools"] = o.AllowedTools
	}
	if o.DeniedTools != nil {
		ov["denied_tools"] = o.DeniedTools
	}
	if o.Plugins != nil {
		ov["plugins"] = o.Plugins
	}
	if o.SystemPromptSuffix != nil {
		ov["system_prompt_suffix"] = *o.SystemPromptSuffix
	}
	if len(ov) == 0 {
		return nil
	}
	return ov
}

// StartSession starts an AI session from a saved ai_agent definition.
//
// definitionName accepts either a bare ai_agent record key ("my-agent") or the
// "hive://ai_agent/<name>" URI form used by the D&R "start ai agent" action.
//
// The SDK reads nothing itself: it asks the LimaCharlie API
// (POST /v1/orgs/{oid}/ui_actions/execute, source_hive "ai_agent",
// trigger_source "api") to start the agent, and the org's own datacenter reads
// the agent and its credentials, applies opts (see StartSessionOptions for
// what each needs) and creates the session, as a D&R rule does. The caller
// needs the ai_agent.exec permission, and ai_agent.set for some overrides.
//
// The returned Dict carries "session_id", "was_existing" (an earlier start
// with the same IdempotentKey is returned), "was_debounced" (the agent's
// debounce key queued the start behind a running session; session_id is
// then empty) and "idempotent_key" (the key the start was sent with).
//
// Once the start was sent, every failure is an *AISessionStartError carrying
// the API's code (if any) and the IdempotentKey. The start is sent once, plus
// a resend after a 429 or after a 401 the client cures by refreshing its
// JWT, always with the same idempotent key. Any other failure is returned,
// not resent. When its OutcomeUnknown() is true the session may have started:
// call StartSession again with StartSessionOptions.IdempotentKey set to the
// error's IdempotentKey to get that session instead of starting a new one.
// A 401 to a token the call itself just fetched is not resent: it is a refusal.
func (a *AISessions) StartSession(ctx context.Context, definitionName string, opts *StartSessionOptions) (Dict, error) {
	if opts == nil {
		opts = &StartSessionOptions{}
	}
	if removed := opts.removedOptions(); len(removed) != 0 {
		return nil, fmt.Errorf("StartSessionOptions.%s: %w; the agent's own saved credentials and environment are used",
			strings.Join(removed, ", StartSessionOptions."), ErrStartSessionOptionRemoved)
	}

	definitionName = strings.TrimPrefix(definitionName, hiveAIAgentPrefix)
	if definitionName == "" {
		return nil, errors.New("StartSession: an ai_agent definition name is required")
	}

	idempotentKey := ""
	if opts.IdempotentKey != nil {
		idempotentKey = *opts.IdempotentKey
	}
	if idempotentKey == "" {
		idempotentKey = uuid.NewString()
	}

	requestBody := Dict{
		"source_hive":    "ai_agent",
		"record_name":    definitionName,
		"idempotent_key": idempotentKey,
		"trigger_source": "api",
	}
	if ov := opts.overrides(); ov != nil {
		requestBody["overrides"] = ov
	}
	bodyBytes, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal start_session body: %w", err)
	}

	// Get the client's first token here rather than inside the request, so a
	// failed exchange is reported as nothing sent, not as a start whose
	// outcome is unknown.
	client := a.org.client
	fetchedToken := false
	if client.options.JWT == "" && client.options.APIKey != "" {
		if _, err := client.RefreshJWT(client.options.JWTExpiryTime); err != nil {
			return nil, fmt.Errorf("ai session start not sent: could not get a token: %w", err)
		}
		fetchedToken = true
	}

	var resp Dict
	req := makeDefaultRequest(&resp).
		withRawBody(bodyBytes, "application/json").
		withTimeout(startSessionTimeout).
		withoutAmbiguousRetry()
	if fetchedToken {
		// A 401 to a token fetched a moment ago is a refusal: a second fetch
		// would only add a round trip. A cached token that has expired still
		// gets one refresh and a resend.
		req = req.withFreshToken()
	}
	path := fmt.Sprintf("orgs/%s/ui_actions/execute", a.org.GetOID())
	if err := client.reliableRequest(ctx, http.MethodPost, path, req); err != nil {
		var restErr RESTError
		if errors.As(err, &restErr) && restErr.StatusCode() != 0 {
			return nil, newAISessionStartError(restErr, idempotentKey)
		}
		// No answer could be read: the start may have reached the API.
		return nil, &AISessionStartError{
			IdempotentKey: idempotentKey,
			Message:       "the start was not confirmed: it may have started; retry with the same idempotent key to get that session instead of a new one",
			err:           err,
		}
	}
	if resp == nil {
		resp = Dict{}
	}
	if key, _ := resp["idempotent_key"].(string); key == "" {
		resp["idempotent_key"] = idempotentKey
	}
	return resp, nil
}

// ListSessionsOptions filters and paginates a single page of org-scoped
// sessions. All fields are optional.
type ListSessionsOptions struct {
	// Status filters by session status ("running", "starting", "ended").
	Status string
	// Limit caps the results per page (1-200; server default when 0).
	Limit int
	// Cursor resumes pagination from a previous response's NextCursor.
	Cursor string
}

func (o *ListSessionsOptions) query() Dict {
	q := Dict{}
	if o == nil {
		return q
	}
	if o.Status != "" {
		q["status"] = o.Status
	}
	if o.Limit != 0 {
		q["limit"] = strconv.Itoa(o.Limit)
	}
	if o.Cursor != "" {
		q["cursor"] = o.Cursor
	}
	return q
}

// ListSessions fetches a single page of AI sessions for the organization.
// Mirrors ai.py's list_sessions_page (ai.py:402-427). The returned Dict carries
// a "sessions" list and a "next_cursor" string. GET v1/org/sessions.
func (a *AISessions) ListSessions(ctx context.Context, opts *ListSessionsOptions) (Dict, error) {
	var resp Dict
	if err := a.orgRequest(ctx, http.MethodGet, "/v1/org/sessions", opts.query(), &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetSession gets details of a specific AI session. Mirrors ai.py's get_session
// (ai.py:458-467). The returned Dict carries a "session" object.
// GET v1/org/sessions/{id}.
func (a *AISessions) GetSession(ctx context.Context, sessionID string) (Dict, error) {
	var resp Dict
	path := fmt.Sprintf("/v1/org/sessions/%s", sessionID)
	if err := a.orgRequest(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetSessionHistory gets the conversation history of an AI session. Mirrors
// ai.py's get_session_history (ai.py:480-489). The returned Dict carries a
// "messages" list. GET v1/org/sessions/{id}/history.
func (a *AISessions) GetSessionHistory(ctx context.Context, sessionID string) (Dict, error) {
	var resp Dict
	path := fmt.Sprintf("/v1/org/sessions/%s/history", sessionID)
	if err := a.orgRequest(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// TerminateSession terminates a running AI session. Mirrors ai.py's
// terminate_session (ai.py:469-478). The returned Dict carries
// "terminated: true". DELETE v1/org/sessions/{id}.
func (a *AISessions) TerminateSession(ctx context.Context, sessionID string) (Dict, error) {
	var resp Dict
	path := fmt.Sprintf("/v1/org/sessions/%s", sessionID)
	if err := a.orgRequest(ctx, http.MethodDelete, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// ListUsageIdentities lists all API key identities with AI session usage data.
// Mirrors ai.py's list_usage_identities (ai.py:514-520). The returned Dict
// carries an "identities" list of strings. GET v1/org/usage/identities.
func (a *AISessions) ListUsageIdentities(ctx context.Context) (Dict, error) {
	var resp Dict
	if err := a.orgRequest(ctx, http.MethodGet, "/v1/org/usage/identities", nil, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetUsage gets hourly token and cost usage for a specific API key identity.
// Mirrors ai.py's get_usage (ai.py:522-531). The returned Dict carries an
// "identity" string and a "usage" list of data points.
// GET v1/org/usage/identities/{identity}.
func (a *AISessions) GetUsage(ctx context.Context, identity string) (Dict, error) {
	var resp Dict
	path := fmt.Sprintf("/v1/org/usage/identities/%s", identity)
	if err := a.orgRequest(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// ListUserSessions fetches a single page of user-owned (chat) sessions. Mirrors
// ai.py's list_user_sessions_page (ai.py:650-675). Unlike ListSessions, this
// hits the user-scoped route and sees sessions created via the "ai chat" flow
// rather than org-scoped sessions. GET v1/sessions.
func (a *AISessions) ListUserSessions(ctx context.Context, opts *ListSessionsOptions) (Dict, error) {
	var resp Dict
	if err := a.userRequest(ctx, http.MethodGet, "/v1/sessions", opts.query(), &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetUserSession gets details of a user-owned (chat) session. Mirrors ai.py's
// get_user_session (ai.py:711-720). The returned Dict carries a "session"
// object. GET v1/sessions/{id}.
func (a *AISessions) GetUserSession(ctx context.Context, sessionID string) (Dict, error) {
	var resp Dict
	path := fmt.Sprintf("/v1/sessions/%s", sessionID)
	if err := a.userRequest(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// GetUserSessionHistory gets the conversation history of a user-owned (chat)
// session. Mirrors ai.py's get_user_session_history (ai.py:733-742). The
// returned Dict carries a "messages" list. GET v1/sessions/{id}/history.
func (a *AISessions) GetUserSessionHistory(ctx context.Context, sessionID string) (Dict, error) {
	var resp Dict
	path := fmt.Sprintf("/v1/sessions/%s/history", sessionID)
	if err := a.userRequest(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}
