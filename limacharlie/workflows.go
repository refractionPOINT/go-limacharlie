package limacharlie

//go:generate python3 workflow/generate.py

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

const (
	WorkflowMaxRequestBytes = 1 << 20
	// WorkflowMaxValueBytes bounds a signal's or a callback's value
	// (canonical JSON).
	WorkflowMaxValueBytes = 64 << 10
	// WorkflowMaxKeyedInputBytes bounds the inputs of a keyed start
	// (canonical JSON), so the event always fits the run's queue. An unkeyed
	// start takes up to the catalog's input_bytes.
	WorkflowMaxKeyedInputBytes = 16 << 10
)

const workflowTimeout = 40 * time.Second

var (
	ErrWorkflowRequest    = errors.New("invalid workflow request")
	ErrWorkflowIncomplete = errors.New("workflow read incomplete")
	workflowRoutes        = wf.Routes()
	workflowNameRe        = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	workflowSHA256Re      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	workflowOIDRe         = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	workflowCodeRe        = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.:-]{0,127}$`)
	workflowIDRe          = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)
	workflowMonth         = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)
)

func ValidWorkflowName(s string) bool { return workflowNameRe.MatchString(s) }

func ValidWorkflowOID(s string) bool {
	return workflowOIDRe.MatchString(s) && s != "00000000-0000-0000-0000-000000000000"
}

func workflowRequestError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrWorkflowRequest, fmt.Sprintf(format, args...))
}

// WorkflowError contains only codes and the service's sentence about a refusal.
// Never propagate any other part of a response body, a credential, a signed
// URL or an untrusted transport error.
type WorkflowError struct {
	// BuildRequest contains no signed URLs. On a lost publish reply,
	// persist it to retry the exact keyed command even after slot expiry.
	BuildRequest        *wf.CompileProjectRequest
	Operation           string
	IdempotencyKey      string
	Status              int
	Code, Reason, Field string
	// Message says why a request or a record was refused, which field or limit
	// it is about and what is allowed. It never holds a value that was sent,
	// and is empty when the service gave none. Show it to people; use Code,
	// Reason and Field in code, and expect reasons that this version does not
	// list. When Publish ends on "unavailable" or "upload_expired", it has this
	// package's own sentence, with the build ID or with how to publish again.
	//
	// WorkflowGetApproval of an approval that no longer waits is "denied" with
	// the reason APPROVAL_DECIDED, APPROVAL_EXPIRED, RUN_CANCELLED or RUN_ENDED.
	// "denied" without a reason does not say that it is closed: the caller may
	// lack a permission.
	//
	// The reason CAPACITY_BUSY says that the service had no room and did
	// nothing. Send the same request again after RetryAfterMS, with the same
	// IdempotencyKey. WorkflowStartRun gets it when the run would have to wait
	// longer than max_start_delay_seconds of the policy.
	Message      string
	Retryable    bool
	RetryAfterMS uint64
	// Record is the Hive record that WorkflowGetActivationStatus did not find: its
	// Kind ("workflow" or "workflow_policy") and its Name. It is nil when you may
	// not read the records of that kind.
	Record *wf.MissingRecord
	// DetailCode tells apart the causes of one Reason, such as
	// connection_not_granted with GRANT_EXCEEDED. Remedy is what a person has to do
	// before a refused workflow starts again, such as restore_record, and
	// CannotDecide why the caller may not decide an approval (not_listed, not_yet,
	// already_voted or unnamed). Each is empty when the service does not say it.
	DetailCode, Remedy, CannotDecide string
	// StaleReference is the record that Remedy is about, by its own Kind and Name.
	// Field may have the name that the package gives it, such as connections.crm. Of
	// a connection whose Secret cannot be used it is the Secret. Nil when the
	// service does not say it.
	StaleReference *wf.StaleReference
	// VersionBecause says why the saved version of the workflow cannot be used:
	// turned_off, or expired at VersionExpiredAtMS.
	VersionBecause     string
	VersionExpiredAtMS uint64
	Unknown            bool
	// UnknownFields are the paths of the fields in the refusal that this
	// version does not know, such as "retry_hint". Never their values.
	UnknownFields []string
	// cause is a fixed error (of the context, or io.ErrUnexpectedEOF), never the
	// transport's own: that can hold addresses and a proxy's password.
	cause error
}

func (e *WorkflowError) Error() string {
	text := "workflow: " + e.Code
	if e.Reason != "" && !strings.Contains(e.Message, e.Reason) {
		text += " " + e.Reason
	}
	text += fmt.Sprintf(" (HTTP %d)", e.Status)
	switch {
	case e.Message != "":
		text += ": " + e.Message
	case e.Field != "":
		text += ": field " + e.Field
	}
	return text
}

var (
	workflowFieldRe      = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	workflowReasonRe     = regexp.MustCompile(`^[A-Za-z][A-Za-z_]{0,63}$`)
	workflowPermissionRe = regexp.MustCompile(`^unauthorized: missing permission ([a-z][a-z0-9_.]{0,63})$`)
	workflowOldVerdictRe = regexp.MustCompile(`: workflow(?:_[a-z]+)?: `)
)

// workflowVerdictWords removes what a refusal may quote or refer to: the
// characters of a name, the word "input", and the form of a reference.
var workflowVerdictWords = strings.NewReplacer(`"_" or "-"`, "", `"input"`, "", "hive://secret/<name>", "")

// maxWorkflowMessage bounds WorkflowError.Message, in bytes.
const maxWorkflowMessage = 1024

// workflowMessage bounds the sentence of a refusal and keeps it on one line.
func workflowMessage(text string) string {
	text = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(text, ""), func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r)
	}), " ")
	if len(text) > maxWorkflowMessage {
		text = strings.ToValidUTF8(text[:maxWorkflowMessage], "") + "..."
	}
	return text
}

// workflowHiveVerdict returns the text of the Hive's own refusal of a record,
// such as "lc_error_code:INVALID - workflow_policy/triage: owner must be ...",
// without the code. ok is false for any other answer. An earlier record store
// named the kind of record twice and showed values of the record, which can be
// a credential in the wrong field: the text of such a refusal is dropped.
func workflowHiveVerdict(text string) (string, bool) {
	if hivePastExpiryRe.MatchString(text) {
		return hivePastExpiry, true
	}
	m := lcErrorCodeRe.FindStringSubmatch(text)
	if m == nil || !verdictCodes[m[1]] {
		return "", false
	}
	text = strings.TrimLeft(text[len(m[0]):], " -:")
	rest := workflowVerdictWords.Replace(text)
	if workflowOldVerdictRe.MatchString(text) || strings.Contains(rest, `"`) || strings.Contains(rest, "hive://") {
		return "", true
	}
	return workflowMessage(text), true
}

func (e *WorkflowError) Unwrap() error { return e.cause }

func WorkflowErrorCode(err error) string {
	var e *WorkflowError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func IsWorkflowOutcomeUnknown(err error) bool {
	var e *WorkflowError
	return errors.As(err, &e) && e.Unknown
}

func workflowFailure(op string, status int, body []byte, write bool) error {
	e := &WorkflowError{Status: status, Code: "invalid_response", Unknown: write && (status < 400 || status >= 500 || status == 408)}
	switch status {
	case 401, 403:
		e.Code = "denied"
	case 404:
		e.Code = "not_found"
	case 409:
		e.Code = "conflict"
	case 429:
		e.Code = "rate_limited"
		if op != "hive" {
			// For an earlier gateway, whose own text is all there is.
			e.Message = "the limit for requests of this kind is reached. Try again later"
		}
	}
	if status == http.StatusUnauthorized {
		var m struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &m) == nil {
			if missing := workflowPermissionRe.FindStringSubmatch(m.Error); missing != nil {
				e.Message = "the caller needs the permission " + missing[1]
			}
		}
	}
	if op == "inspect_run" && status == 403 {
		v, _ := wf.Parse(body)
		m, _ := v.(wf.Object)
		if m["error"] == "forbidden" {
			switch m["reason_code"] {
			case "inspection_expired", "inspection_disabled", "inspection_no_time", "authorization_revoked":
				e.Reason = m["reason_code"].(string)
				return e
			}
		}
	}
	if x, unknown, message, refused, err := workflowErrorBody(op, status, body); err == nil {
		if x.ReasonCode == "REQUEST_INVALID" && x.Field != "" && !strings.ContainsAny(x.Field, ".[") && strings.HasPrefix(message, x.Field+" is not a known field") {
			// The fields of every request are checked against the contract of this version before it
			// is sent, so this one came after the service. A name inside a field can be a typo.
			message = "this region does not support " + x.Field + " yet"
		}
		want := map[string]int{"invalid": 400, "unprocessable": 422, "denied": 403, "not_found": 404, "conflict": 409, "incomplete": 409, "outcome_unknown": 409, "budget_exceeded": 429, "unavailable": 503}
		if want[x.ErrorCode] == status || (status == 502 || status == 504) && (x.ErrorCode == "outcome_unknown" || x.ErrorCode == "unavailable") ||
			(status == http.StatusRequestEntityTooLarge || status == http.StatusUnsupportedMediaType) && x.ErrorCode == "invalid" {
			e.Code, e.Reason, e.Field, e.Message = x.ErrorCode, x.ReasonCode, x.Field, message
			e.UnknownFields = unknown
			e.Retryable = x.Retryable
			e.RetryAfterMS = x.RetryAfterMS
			e.Record = x.Record
			e.DetailCode, e.Remedy, e.CannotDecide, e.StaleReference = x.DetailCode, x.Remedy, x.CannotDecide, x.StaleReference
			e.VersionBecause, e.VersionExpiredAtMS = x.VersionBecause, x.VersionExpiredAtMS
			e.Unknown = !refused && (e.Unknown || write && (x.ErrorCode == "outcome_unknown" || x.ErrorCode == "incomplete"))
		} else if want[x.ErrorCode] == 0 && status >= 400 && status < 500 {
			// A code of a later service: the status says what it means here.
			switch status {
			case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType:
				e.Code = "invalid"
			case http.StatusUnprocessableEntity:
				e.Code = "unprocessable"
			}
			e.Reason, e.Field, e.Message, e.UnknownFields = x.ReasonCode, x.Field, message, unknown
			e.DetailCode, e.Remedy, e.CannotDecide, e.StaleReference = x.DetailCode, x.Remedy, x.CannotDecide, x.StaleReference
			e.VersionBecause, e.VersionExpiredAtMS = x.VersionBecause, x.VersionExpiredAtMS
			e.Retryable, e.RetryAfterMS = x.Retryable, x.RetryAfterMS
		}
	}
	return e
}

// workflowErrorBody decodes the service's error. The reason may be one that the
// contract of this version does not list. A refusal of a Hive write also
// repeats the status and has its sentence in error: it is decided before
// anything is written, so refused is true.
func workflowErrorBody(op string, status int, body []byte) (x wf.Error, unknown []string, message string, refused bool, err error) {
	v, err := wf.Parse(body)
	if err != nil {
		return x, nil, "", false, err
	}
	m, ok := v.(wf.Object)
	if !ok {
		return x, nil, "", false, errors.New("not an error of the service")
	}
	message, _ = m["message"].(string)
	if op == "hive" && m["http_status"] == float64(status) {
		message, _ = m["error"].(string)
		delete(m, "http_status")
		delete(m, "error")
		refused = true
	} else if op == "hive" && m["http_status"] != nil {
		return x, nil, "", false, errors.New("the error of another answer")
	} else if status == http.StatusTooManyRequests {
		// The gateway counts requests before the service sees them, and adds its own text.
		delete(m, "error")
	}
	reason, given := m["reason_code"].(string)
	if _, present := m["reason_code"]; present != given || given && !workflowReasonRe.MatchString(reason) {
		return x, nil, "", false, errors.New("not a reason")
	}
	delete(m, "message")
	delete(m, "reason_code")
	if body, err = wf.Canonical(m); err != nil {
		return x, nil, "", false, err
	}
	x, unknown, err = wf.DecodeAnswer[wf.Error](body)
	for i := range unknown {
		unknown[i] = unknown[i][1:]
	}
	x.ReasonCode = reason
	if message == x.ErrorCode || message == reason {
		message = "" // a service that sends no sentence repeats the code
	}
	return x, unknown, workflowMessage(message), refused, err
}

func workflowPages(budget int, cursor string, next func(string) (string, error)) error {
	if budget < 1 || budget > 10000 {
		return ErrWorkflowRequest
	}
	seen := map[string]bool{}
	for range budget {
		if seen[cursor] {
			break
		}
		seen[cursor] = true
		var err error
		cursor, err = next(cursor)
		if err != nil || cursor == "" {
			return err
		}
	}
	return ErrWorkflowIncomplete
}

func workflowTransport(h *http.Client) *http.Client {
	if h == nil {
		h = http.DefaultClient
	}
	copy := *h
	copy.Jar = nil
	copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &copy
}

func workflowEndpoint(u *url.URL) bool {
	return u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && (u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

// workflowTokenCache holds the token of one scope.
type workflowTokenCache struct {
	sync.Mutex
	jwt        string
	expiry     time.Time
	refreshing chan struct{}
}

// drop forgets jwt, unless a newer token replaced it.
func (a *workflowTokenCache) drop(jwt string) {
	a.Lock()
	defer a.Unlock()
	if a.jwt == jwt {
		a.jwt = ""
	}
}

// workflowFleetPermissions is what the answer of each fleet operation takes in
// an org. WorkflowFleetRequest.Health takes workflow.run.get too.
var workflowFleetPermissions = map[string][]string{
	"workflows_fleet":              {"workflow_policy.get"},
	"workflows_fleet_attention":    {"workflow.run.get"},
	"workflows_fleet_stops":        {"workflow.revoke"},
	"workflows_fleet_stop_status":  {"workflow_policy.get"},
	"workflows_fleet_stop_changes": {"workflow.run.get", "workflow.approve"}, // the second for the targets
	"workflows_fleet_held_actions": {"workflow.run.get", "workflow.approve"}, // the second for the targets
	"workflows_fleet_decide_held":  {"workflow.run.get", "workflow.approve"},
	workflowTargets:                {"workflow.set"},
}

// workflowTargets is the scope of the calls that give a package to other orgs.
// They need workflow.set in each of them, and the token of the client's org has
// permissions in that org only.
const workflowTargets = "package_targets"

// workflowHTTPFor is workflowHTTP with the token that the call in needs. An upload
// says whom it is for. A build does not: the service knows, refuses a token of
// one org before it builds anything, and then the call is sent once more.
func (org *Organization) workflowHTTPFor(ctx context.Context, in any, op, method, path string, body []byte, headers http.Header, limit int64, write bool, want int) ([]byte, error) {
	send := func(scope string) ([]byte, error) {
		return org.workflowHTTPAs(ctx, scope, op, method, path, body, headers, limit, write, want)
	}
	if upload, ok := in.(wf.CreateUploadRequest); ok && slices.ContainsFunc(upload.Targets, func(oid string) bool { return oid != org.GetOID() }) {
		return send(workflowTargets)
	}
	build, _ := in.(wf.CompileProjectRequest)
	if wider := org.workflowWiderUpload.Load(); wider != nil && build.UploadID == *wider {
		return send(workflowTargets) // a repeat while the service has no room
	}
	raw, err := send(op)
	var refused *WorkflowError
	if op != "compile_project" || !errors.As(err, &refused) || refused.Unknown || refused.Status != http.StatusForbidden ||
		refused.Code != "denied" || refused.Reason != "NOT_ALLOWED" || refused.Field != "targets" {
		return raw, err
	}
	// Without a user API key of the caller's own there is no other token to get.
	c := org.client
	if c.options.UID == "" || c.options.APIKey == "" || c.givenJWT != "" || org.workflowFleetLimit("workflow.get", "workflow.set") != nil {
		return raw, err
	}
	org.workflowWiderUpload.Store(&build.UploadID)
	return send(workflowTargets)
}

// workflowFleetLimit refuses a fleet call whose answer takes a permission that
// the client is limited not to have. An empty list is no limit, as in the token
// exchange of every other call.
func (org *Organization) workflowFleetLimit(needed ...string) error {
	c := org.client
	if c.options.UID == "" || len(c.options.Permissions) == 0 {
		return nil
	}
	for _, permission := range needed {
		if !slices.Contains(c.options.Permissions, permission) {
			return &WorkflowError{Code: "denied", Status: http.StatusForbidden, Message: "the Permissions of this client do not have " + permission + ", which this call needs"}
		}
	}
	return nil
}

// workflowScope returns the token cache and the org scope of an operation. A
// fleet call spans the user's orgs, so with a user API key its token names no
// org and the service looks up the user's orgs. The permissions the client is
// limited to are checked here too, so a call that lacks one says which.
//
// Only single options are read: the generic client may replace its JWT at any
// time, so copying them all would race with it.
func (org *Organization) workflowScope(op string) (*workflowTokenCache, string, error) {
	c := org.client
	needed, fleet := workflowFleetPermissions[op]
	if !fleet || c.options.UID == "" {
		return &org.workflowAuth, c.options.OID, nil
	}
	if err := org.workflowFleetLimit(needed...); err != nil {
		return nil, "", err
	}
	return &org.workflowFleetAuth, "-", nil
}

// API key clients never read the generic client's mutable JWT. A cancelled
// waiter can leave without disrupting an exchange for another caller.
func (org *Organization) workflowToken(ctx context.Context, auth *workflowTokenCache, scope string) (string, error) {
	c := org.client
	if c.givenJWT != "" {
		return c.givenJWT, nil
	}
	if c.options.APIKey == "" {
		if c.options.JWT == "" {
			return "", &WorkflowError{Code: "authentication_failed"}
		}
		return c.options.JWT, nil
	}
	u, err := url.Parse(resolveJWTURL(c.jwtURL))
	if err != nil || !workflowEndpoint(u) {
		return "", ErrWorkflowRequest
	}
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		auth.Lock()
		if auth.jwt != "" && time.Now().Before(auth.expiry) {
			token := auth.jwt
			auth.Unlock()
			return token, nil
		}
		if done := auth.refreshing; done != nil {
			auth.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		auth.refreshing = make(chan struct{})
		auth.Unlock()
		start := time.Now()
		token, err := c.exchangeJWTFor(ctx, scope, c.options.JWTExpiryTime, workflowTransport(c.httpClient))
		auth.Lock()
		close(auth.refreshing)
		auth.refreshing = nil
		defer auth.Unlock()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil || token == "" {
			var refused RESTError
			if err != nil && (!errors.As(err, &refused) || strings.HasPrefix(refused.s, "5") || strings.HasPrefix(refused.s, "408") || strings.HasPrefix(refused.s, "429")) {
				// No answer about the credentials, and the request was not sent.
				return "", &WorkflowError{Code: "unavailable", Retryable: true}
			}
			return "", &WorkflowError{Code: "authentication_failed"}
		}
		// exp is a scheduling hint only. The service authenticates the token.
		lifetime := c.options.JWTExpiryTime
		if lifetime <= 0 {
			lifetime = 5 * time.Minute
		}
		if parts := strings.Split(token, "."); len(parts) == 3 {
			b, _ := base64.RawURLEncoding.DecodeString(parts[1])
			var claims struct {
				Exp int64 `json:"exp"`
			}
			if json.Unmarshal(b, &claims) == nil && claims.Exp > 0 {
				lifetime = min(lifetime, time.Unix(claims.Exp, 0).Sub(start))
			}
		}
		auth.jwt = token
		auth.expiry = start.Add(lifetime - min(30*time.Second, lifetime/10))
		return token, nil
	}
}

func workflowLimit(response string) int64 {
	switch response {
	case "AuthoringCatalog", "BuildReport", "ReleaseDetails":
		return 512 << 10
	case "Upload":
		return 8 << 20
	case "PackageChunk", "ExportChunk":
		return 384 << 10
	case "Inspection", "ApprovalDetail", "Sample":
		// The service's 1 MiB of result, plus its envelope.
		return 1<<20 + 4<<10
	case "PlanView":
		// A plan view is one JSON of at most 4 MiB.
		return 4 << 20
	case "Receipt", "Delivery", "Budget", "Fence", "Probe", "Export", "Capture", "ScheduleStatus", "ReadSession", "Operations", "HeldDecision":
		return 16 << 10
	case "Hive":
		return 5 << 20
	}
	return 2 << 20
}

func (org *Organization) workflowHTTP(ctx context.Context, op, method, path string, body []byte, headers http.Header, limit int64, write bool, want int) ([]byte, error) {
	return org.workflowHTTPAs(ctx, op, op, method, path, body, headers, limit, write, want)
}

// Each invocation performs one HTTP attempt. Suppress the default rewind
// callback as well as redirects, cookies and the general client's retries. as is
// the operation whose token the call takes: op, or workflowTargets.
func (org *Organization) workflowHTTPAs(ctx context.Context, as, op, method, path string, body []byte, headers http.Header, limit int64, write bool, want int) ([]byte, error) {
	if ctx == nil || org == nil || org.client == nil || !ValidWorkflowOID(org.GetOID()) {
		return nil, ErrWorkflowRequest
	}
	ctx, cancel := context.WithTimeout(ctx, workflowTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c := org.client
	base := strings.TrimRight(c.baseURL, "/")
	if base == "" {
		base = rootURL
	}
	u, err := url.Parse(base)
	if err != nil || !workflowEndpoint(u) {
		return nil, ErrWorkflowRequest
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/"+currentAPIVersion+"/"+path, bytes.NewReader(body))
	if err != nil {
		return nil, ErrWorkflowRequest
	}
	req.GetBody = nil
	req.Header.Set("User-Agent", c.userAgent())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header[k] = v
	}
	auth, scope, err := org.workflowScope(as)
	if err != nil {
		return nil, err
	}
	token := ""
	if !workflowSignedOp(op) {
		if token, err = org.workflowToken(ctx, auth, scope); err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := workflowTransport(c.httpClient).Do(req)
	if err != nil {
		return nil, &WorkflowError{Code: "transport", Unknown: write, cause: ctx.Err()}
	}
	defer resp.Body.Close()
	// Refresh only on the next caller-initiated request. A failed mutation
	// must never be submitted a second time by the transport.
	if resp.StatusCode == http.StatusUnauthorized {
		auth.drop(token)
	}
	if c.options.MaxResponseBytes > 0 {
		limit = min(limit, c.options.MaxResponseBytes)
	}
	if !isSuccessStatus(resp.StatusCode) {
		limit = min(limit, 64<<10)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		if !write && !isSuccessStatus(resp.StatusCode) {
			return nil, workflowFailure(op, resp.StatusCode, nil, write) // the status is the answer
		}
		cause := ctx.Err()
		if cause == nil && err != nil {
			cause = io.ErrUnexpectedEOF
		}
		return nil, &WorkflowError{Code: "invalid_response", Status: resp.StatusCode, Unknown: write, cause: cause}
	}
	if resp.StatusCode != want {
		if op == "hive" {
			var m struct {
				Error string `json:"error"`
				Code  string `json:"error_code"`
				Retry any    `json:"retry"`
			}
			if json.Unmarshal(raw, &m) == nil {
				switch {
				case m.Code == "WRITE_OUTCOME_UNKNOWN":
					return nil, &WorkflowError{Code: "outcome_unknown", Status: resp.StatusCode, Unknown: true}
				case m.Code == "WRITE_VERSION_MISMATCH":
					return nil, ErrWorkflowRecordChanged
				case m.Code == "WRITE_VERSION_UNSUPPORTED":
					return nil, &WorkflowError{Code: "write_version_unsupported", Status: resp.StatusCode}
				case strings.Contains(m.Error, "ETAG_MISMATCH"):
					return nil, ErrWorkflowRecordChanged
				case strings.Contains(m.Error, "UNKNOWN_HIVE"):
					return nil, &WorkflowError{Code: "unsupported", Status: resp.StatusCode}
				case strings.Contains(m.Error, "RECORD_NOT_FOUND"):
					return nil, &WorkflowError{Code: "not_found", Status: resp.StatusCode}
				case write && resp.StatusCode == http.StatusBadRequest && m.Retry != nil && !strings.HasPrefix(m.Error, "lc_error_code:"):
					// A write without a version relays any failure as a 400,
					// also one that came after the record was stored.
					return nil, &WorkflowError{Code: "outcome_unknown", Status: resp.StatusCode, Unknown: true}
				}
				if message, refused := workflowHiveVerdict(m.Error); refused && resp.StatusCode == http.StatusBadRequest {
					// An expiry in the past stays in the past.
					again := m.Retry == true && message != hivePastExpiry
					return nil, &WorkflowError{Code: "invalid", Status: resp.StatusCode, Message: message, Retryable: again}
				}
			}
		}
		return nil, workflowFailure(op, resp.StatusCode, raw, write)
	}
	return raw, nil
}

func workflowText(s string, limit int) bool {
	return s != "" && len(s) <= limit && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
}

func workflowID(s string) bool { return s != "." && s != ".." && workflowIDRe.MatchString(s) }

// workflowRevocationReasonBytes is the service's bound on the reason of revoke and clear_revocation.
const workflowRevocationReasonBytes = 256

func workflowRequestOK(oid string, m wf.Object, in any) bool {
	for _, k := range []string{"workflow", "period", "idempotency_key", "delivery_id", "correlation", "build_id", "upload_id", "runtime_id", "policy_etag", "operation", "state"} {
		if s, ok := m[k].(string); ok && !workflowText(s, 512) {
			return false
		}
	}
	if s, ok := m["reason"].(string); ok && !workflowText(s, workflowRevocationReasonBytes) {
		return false
	}
	if s, ok := m["workflow"].(string); ok && !ValidWorkflowName(s) {
		return false
	}
	if s, ok := m["period"].(string); ok && !workflowMonth.MatchString(s) {
		// Usage is also counted by day. A budget and a split by source are for a month.
		usage, day := in.(wf.RunUsageRequest)
		if _, err := time.Parse(time.DateOnly, s); !day || usage.By != "" || err != nil {
			return false
		}
	}
	if s, ok := m["cursor"].(string); ok && !workflowText(s, 4096) {
		return false
	}
	if b, ok := m["consent"]; ok && b != true {
		return false
	}
	if !workflowFits(m["inputs"], workflowLimits["input_bytes"]) || !workflowFits(m["value"], WorkflowMaxValueBytes) {
		return false
	}
	// Run keys and record keys follow one rule.
	if key, ok := m["key"].(string); ok && !wf.ValidRecordKey(key) {
		return false
	}
	switch v := in.(type) {
	case wf.TestPackageRequest:
		// The service validates the test configuration as a single Hive
		// profile. The profile limit includes the enclosing config field.
		if config, ok := m["config"]; ok {
			profile, err := wf.Canonical(wf.Object{"config": config})
			if err != nil || len(profile) > 64<<10 || !workflowSafeAuthoring(config, true, false, true) {
				return false
			}
		}
		for alias, digest := range v.Children {
			if !ValidWorkflowName(alias) || !workflowSHA256Re.MatchString(digest) {
				return false
			}
		}
	case wf.CreateUploadRequest:
		for _, id := range v.Targets {
			if !ValidWorkflowOID(id) {
				return false
			}
		}
		_, err := workflowInventory(v.Files)
		return err == nil
	case wf.ChangeRecordsRequest:
		// The contract checks the batch's cross-field rules. A value holds
		// named, non-null scalar columns (or none), as a stored record does.
		ops, _ := m["ops"].([]any)
		for _, x := range ops {
			op, _ := x.(wf.Object)
			if value, ok := op["value"]; ok && !workflowScalars(value, true) {
				return false
			}
		}
	case wf.RunUsageRequest:
		return v.By == "source" || v.Cursor == "" && v.Limit == 0
	case wf.StartWebhookRunRequest:
		if v.Key == "" {
			return true
		}
		inputs, err := wf.Parse([]byte(v.Body))
		return err == nil && workflowWebhookKey(v.Key) && workflowFits(inputs, WorkflowMaxKeyedInputBytes)
	case wf.AnswerRequest:
		return wf.ValidRecordKey(v.Reference)
	case wf.AnswerWebhookRequest:
		// The signature covers only the ID, so it is also the idempotency key.
		return workflowWebhookKey(v.Reference) && v.IdempotencyKey == v.ID
	case wf.SignalRunRequest:
		// Which job, or none of the three: then the run's next wait for the name.
		return (v.JobID != "") == (v.At != nil) && (v.JobID != "") == (v.ExpectedRevision != "")
	case wf.StartRunRequest:
		return v.Key == "" || workflowFits(m["inputs"], WorkflowMaxKeyedInputBytes)
	}
	return true
}

// workflowSignedOp reports whether op is authorized by a signature with the
// policy's webhook secret, not by a token.
func workflowSignedOp(op string) bool { return op == "start_webhook_run" || op == "answer_webhook" }

// workflowFits reports whether v's canonical JSON is at most limit bytes.
func workflowFits(v any, limit uint64) bool {
	b, err := wf.Canonical(v)
	return err == nil && uint64(len(b)) <= limit
}

func workflowCall[T any](ctx context.Context, org *Organization, op string, in any) (*T, error) {
	r := workflowRoutes[op]
	if r.Path == "" || org == nil || org.client == nil || !ValidWorkflowOID(org.GetOID()) {
		return nil, ErrWorkflowRequest
	}
	if usage, ok := in.(wf.RunUsageRequest); ok && usage.By == "source" && usage.Limit == 0 {
		usage.Limit = workflowUsageSources
		in = usage
	}
	raw, err := wf.Canonical(in)
	if err != nil || len(raw) > WorkflowMaxRequestBytes || wf.Validate(r.Request, raw) != nil {
		return nil, ErrWorkflowRequest
	}
	var m wf.Object
	if json.Unmarshal(raw, &m) != nil || !workflowRequestOK(org.GetOID(), m, in) {
		return nil, ErrWorkflowRequest
	}
	body := maps.Clone(m)
	parts := strings.Split(r.Path, "/")
	for i, v := range parts {
		if strings.HasPrefix(v, "{") {
			k := strings.Trim(v, "{}")
			s, _ := body[k].(string)
			if !workflowID(s) {
				return nil, ErrWorkflowRequest
			}
			parts[i] = s
			delete(body, k)
		}
	}
	path := "workflows/" + org.GetOID() + strings.Join(parts, "/")
	var headers http.Header
	switch {
	case op == "start_webhook_run":
		h := in.(wf.StartWebhookRunRequest)
		raw = []byte(h.Body)
		obj, e := wf.Parse(raw)
		_, ok := obj.(wf.Object)
		if !ok || e != nil || len(raw) > 65536 || !workflowWebhookIDRe.MatchString(h.ID) || !workflowTimeRe.MatchString(h.Timestamp) {
			return nil, ErrWorkflowRequest
		}
		headers = http.Header{}
		headers.Set("X-Workflow-Timestamp", h.Timestamp)
		headers.Set("X-Workflow-Id", h.ID)
		headers.Set("X-Workflow-Signature", h.Signature)
		if h.Key != "" {
			headers.Set("X-Workflow-Key", h.Key)
		}
		if h.DelaySeconds != 0 {
			headers.Set("X-Workflow-Delay", strconv.FormatUint(h.DelaySeconds, 10))
		}
		if h.Flush {
			headers.Set("X-Workflow-Flush", "1")
		}
	case op == "answer_webhook":
		// The body is the answer itself, any JSON value.
		h := in.(wf.AnswerWebhookRequest)
		raw = []byte(h.Body)
		if _, e := wf.Parse(raw); e != nil || len(raw) > WorkflowMaxValueBytes || !workflowWebhookIDRe.MatchString(h.ID) || !workflowTimeRe.MatchString(h.Timestamp) {
			return nil, ErrWorkflowRequest
		}
		headers = http.Header{}
		headers.Set("X-Workflow-Timestamp", h.Timestamp)
		headers.Set("X-Workflow-Id", h.ID)
		headers.Set("X-Workflow-Signature", h.Signature)
		headers.Set("X-Workflow-Slug", h.Workflow)
		headers.Set("X-Workflow-Kind", h.Kind)
		headers.Set("X-Workflow-Reference", h.Reference)
		headers.Set("X-Workflow-Signal", h.Name)
	case r.Method == http.MethodGet:
		raw = nil
		if len(body) > 0 {
			q := url.Values{}
			for k, v := range body {
				q.Set(k, v.(string))
			}
			path += "?" + q.Encode()
		}
	default:
		raw, err = wf.Canonical(body)
		if err != nil {
			return nil, ErrWorkflowRequest
		}
	}
	raw, err = org.workflowHTTPFor(ctx, in, op, r.Method, path, raw, headers, workflowLimit(r.Response), r.Mutation, int(r.SuccessStatus))
	if err != nil {
		return nil, err
	}
	if before := org.client.options.BeforeDecode; before != nil {
		done, e := before(ctx, len(raw))
		if e != nil {
			return nil, &WorkflowError{Code: "decode_refused", Unknown: r.Mutation}
		}
		if done != nil {
			defer done()
		}
	}
	raw, err = workflowLiveRows(op, raw)
	if err != nil {
		return nil, &WorkflowError{Code: "invalid_response", Unknown: r.Mutation, Status: int(r.SuccessStatus)}
	}
	// The service may send fields that this version does not know. They are
	// left out, and the checks below see the answer without them. A value of a
	// list that this version does not know stays, as text.
	sent := raw
	raw, unknown, err := wf.ProjectAnswer(r.Response, raw)
	if err != nil {
		return nil, &WorkflowError{Code: "invalid_response", Unknown: r.Mutation, Status: int(r.SuccessStatus)}
	}
	out, _, err := wf.DecodeAnswer[T](raw)
	var fields wf.Object
	if err != nil || json.Unmarshal(raw, &fields) != nil || !workflowProjection(org.GetOID(), op, m, fields, in, &out) {
		return nil, &WorkflowError{Code: "invalid_response", Unknown: r.Mutation, Status: int(r.SuccessStatus)}
	}
	workflowAnswered(ctx, op, sent, unknown)
	return &out, nil
}

// workflowExpiringRows says whether the rows of op's pages end one by one.
func workflowExpiringRows(op string) bool { return op == "search_records" || op == "list_replays" }

// workflowLiveRows drops the rows of such a page that expired on their way here:
// they are absent, and must not cost the caller the rest of the page.
func workflowLiveRows(op string, raw []byte) ([]byte, error) {
	if !workflowExpiringRows(op) {
		return raw, nil
	}
	v, err := wf.Parse(raw)
	page, _ := v.(wf.Object)
	rows, ok := page["items"].([]any)
	if err != nil || !ok {
		return nil, ErrWorkflowIncomplete
	}
	now := time.Now().UnixMilli()
	page["items"] = slices.DeleteFunc(rows, func(row any) bool {
		item, _ := row.(wf.Object)
		expires, ok := item["expires_at_ms"].(float64)
		return ok && expires > 0 && int64(expires) <= now
	})
	return wf.Canonical(page)
}

func workflowScalars(x any, table bool) bool {
	m, ok := x.(wf.Object)
	if !ok || len(m) > 64 || table && len(m) > 32 {
		return false
	}
	for k, v := range m {
		if !workflowText(k, 1024) || table && !ValidWorkflowName(k) {
			return false
		}
		switch v.(type) {
		case string, bool, float64:
		case nil:
			if table {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func workflowEcho(m, out wf.Object) bool {
	for _, k := range []string{"artifact_sha256", "bindings_sha256", "release_sha256", "proof_sha256", "sha256", "offset", "approval_id", "job_id", "step_id", "run_id", "evidence_id", "export_id", "replay_id", "revocation_id", "build_id", "session_id", "workflow", "period", "policy_etag", "table", "key", "action", "connection", "delivery_id", "at", "from_ms", "until_ms", "parent_run_id"} {
		want, has := m[k]
		got, ok := out[k]
		if has && ok && !reflect.DeepEqual(want, got) {
			return false
		}
	}
	for _, k := range []string{"run_id", "evidence_id", "export_id", "revocation_id", "replay_id"} {
		if s, ok := out[k].(string); ok && !workflowSHA256Re.MatchString(s) {
			return false
		}
	}
	for _, k := range []string{"state", "reason", "disposition"} {
		if s, ok := out[k].(string); ok && !workflowCodeRe.MatchString(s) {
			return false
		}
	}
	if s, ok := out["workflow"].(string); ok && !ValidWorkflowName(s) {
		return false
	}
	if s, ok := out["cursor"].(string); ok && (!workflowText(s, 4096) || m["cursor"] == s) {
		return false
	}
	return true
}

// The review inbox defaults to releases awaiting review.
func workflowReviewState(m wf.Object) any {
	if state, ok := m["state"]; ok {
		return state
	}
	return "awaiting_review"
}

func workflowSuccessor(v any, next string) bool {
	s, _ := v.(string)
	n, err := strconv.ParseUint(s, 10, 63)
	return err == nil && strconv.FormatUint(n+1, 10) == next
}

// A denial and a revocation take effect whatever revision the caller names, so that something
// can be stopped at the first press. Their answer has the revision that they made. It says nothing
// about the named one: it can even be lower, when the caller read a revision that the service no
// longer has. What lets something happen needs the current revision, and makes the next one.
func workflowStopRevision(stop bool, v any, next string) bool {
	if !stop {
		return workflowSuccessor(v, next)
	}
	made, err := strconv.ParseUint(next, 10, 63)
	return err == nil && made > 0 && strconv.FormatUint(made, 10) == next
}

// workflowOutlives says whether an answer holds after its expires_at_ms: that is when the policy
// ends, which can be while the answer is on its way, or a little earlier on this computer's clock.
func workflowOutlives(result any) bool {
	switch result.(type) {
	case *wf.ActivationStatus, *wf.ActivationStatusPage, *wf.Health, *wf.HealthPage, *wf.Release, *wf.ReviewTarget:
		return true
	}
	return false
}

func workflowProjection(oid, op string, m, out wf.Object, in, result any) bool {
	if !workflowEcho(m, out) {
		return false
	}
	outlives := workflowOutlives(result)
	if expires, ok := out["expires_at_ms"].(float64); ok && !outlives && op != "delete_evidence" && op != "close_read_session" && int64(expires) <= time.Now().UnixMilli() {
		return false
	}
	if rows, ok := out["items"].([]any); ok {
		limit, _ := m["limit"].(float64)
		// A run graph page holds up to one plan's nodes (512); other pages 100.
		maxRows := 100
		if _, graph := result.(*wf.RunGraph); graph {
			maxRows = 512
		}
		if len(rows) > maxRows || limit > 0 && len(rows) > int(limit) {
			return false
		}
		for _, row := range rows {
			item, ok := row.(wf.Object)
			if !ok {
				return false
			}
			if op == "list_revocations" {
				// The reason is what a person wrote with the revocation, not a code. The service
				// checks only its length, so refusing its characters here would hide every other
				// revocation on the page. Escape it before printing it to a terminal.
				if reason, _ := item["reason"].(string); reason == "" || len(reason) > workflowRevocationReasonBytes {
					return false
				}
				item = maps.Clone(item)
				delete(item, "reason")
				for _, k := range []string{"selector", "value"} {
					if want, ok := m[k]; ok && item[k] != want {
						return false
					}
				}
			}
			asked := m
			if op == "list_run_changes" {
				// A change of a run that this one started names that run.
				asked = maps.Clone(m)
				delete(asked, "run_id")
			}
			if !workflowEcho(asked, item) {
				return false
			}
			// The runs of these two filters are in states of their own.
			filter := m["state"] == "failed_any" || m["state"] == "needs_person"
			if (op == "list_runs" || op == "list_jobs") && m["state"] != nil && !filter && m["state"] != item["state"] {
				return false
			}
			if op == "list_releases" && item["review"] != workflowReviewState(m) {
				return false
			}
			if op == "list_activation_status" && m["expired"] == true && item["disabled_because"] != "expired" {
				return false
			}
			if op == "search_records" && !workflowScalars(item["value"], true) {
				return false
			}
			// workflowLiveRows already left out the expired rows of these pages.
			if expires, ok := item["expires_at_ms"].(float64); ok && !outlives && !workflowExpiringRows(op) && int64(expires) <= time.Now().UnixMilli() {
				return false
			}
		}
	}
	switch v := result.(type) {
	case *wf.RevocationPreview:
		for _, item := range v.Items {
			if item.ViaChild != "" && !ValidWorkflowName(item.ViaChild) {
				return false
			}
		}
		return v.Selector == m["selector"] && v.Value == m["value"] && v.Generation != ""
	case *wf.RecordUses:
		for _, item := range v.Items {
			// Only a change of a connection makes a release unusable.
			if item.ViaChild != "" && !ValidWorkflowName(item.ViaChild) || v.Selector == "table" && item.UnusableBecause != "" {
				return false
			}
		}
		// Only a connection is checked, and only a table has records.
		return v.Selector == m["selector"] && v.Value == m["value"] && (v.Selector == "connection" || v.LastCheck == nil) &&
			(v.Selector == "table" || v.Records == nil) && (!v.RecordsAtLeast || v.Records != nil)
	case *wf.ItemLabels:
		// A job that is not one of the run is not in the answer.
		asked, _ := m["job_ids"].([]any)
		seen := map[string]bool{}
		for _, item := range v.Items {
			if !v.Available || seen[item.JobID] || !slices.Contains(asked, any(item.JobID)) {
				return false
			}
			seen[item.JobID] = true
		}
		return true
	case *wf.RunHealthPage:
		return workflowHealthPage(v, m)
	case *wf.Usage:
		return workflowUsagePage(v, m)
	case *wf.AuthoringCatalog:
		asked, _ := m["generation"].(string)
		return workflowServedGeneration(asked, v) && workflowAuthoringCatalog(v)
	case *wf.StarterProject:
		name, _ := m["name"].(string)
		asked, _ := m["generation"].(string)
		return workflowStarterProject(name, asked, v)
	case *wf.BuildReport:
		for _, item := range v.Items {
			if item.Passed && len(item.Issues) != 0 {
				return false
			}
		}
	case *wf.ReleaseDetails:
		return workflowReleaseDetails(m, v)
	case *wf.Release:
		return v.PackageSHA256 == v.Policy.PackageSHA256 && v.Profile == v.Policy.Profile && workflowValidGrants(v.Policy, out["policy"].(wf.Object), oid)
	case *wf.ReviewTarget:
		if op == "add_review" {
			verdict := map[string]string{"approve": "approved", "deny": "denied", "revoke": "revoked"}
			return v.Review == verdict[m["decision"].(string)] && workflowStopRevision(m["decision"] != "approve", m["expected_revision"], v.Revision)
		}
	case *wf.HeldDecision:
		// With another outcome nobody knows what became of the action.
		return slices.Contains([]string{"sends", "asks_approval", "dropped"}, v.Outcome) &&
			(v.Outcome == "dropped") == (m["decision"] == WorkflowHeldDrop) && (v.ApprovalID != "") == (v.Outcome == "asks_approval")
	case *wf.Budget:
		if m["workflow"] != out["workflow"] {
			return false
		}
		if op == "set_run_budget" {
			return workflowSuccessor(m["expected_revision"], v.Revision) && m["limit"] == v.Limit
		}
		return v.Revision != "0" || v.Limit == "0"
	case *wf.Fence:
		return v.Denied == (op == "revoke") && workflowStopRevision(op == "revoke", m["expected_generation"], v.Generation)
	case *wf.Artifact:
		d, e := wf.Digest(out["manifest"])
		return e == nil && d == v.ArtifactSHA256
	case *wf.Build:
		return workflowID(v.BuildID)
	case *wf.Upload:
		req := in.(wf.CreateUploadRequest)
		// The engine canonicalizes the recipient order. Both arrays have
		// already passed the uniqueItems check. Preserve the caller's slice.
		want := slices.Sorted(slices.Values(req.Targets))
		got := slices.Sorted(slices.Values(v.Targets))
		return slices.Equal(want, got) && workflowSlots(req.Files, *v) == nil
	case *wf.PackageChunk:
		return workflowChunk(v.Offset, v.Size, v.Data, v.Eof, v.SHA256)
	case *wf.ExportChunk:
		return workflowChunk(v.Offset, v.Size, v.Data, v.Eof, v.SHA256)
	case *wf.Replay:
		// Both creation and polling can return a terminal result. Revisions
		// are opaque decimal strings, independent of the comparison state.
		switch v.State {
		case "evaluating", "failed", "timed_out":
			return v.Comparison == nil
		case "matched", "different", "incomplete", "nondeterministic":
			return v.Comparison != nil && v.Comparison.State == v.State
		default: // a later state
			return v.Comparison == nil || v.Comparison.State == v.State
		}
	case *wf.Capture:
		return op != "delete_evidence" || v.State == "deleted" && workflowSuccessor(m["expected_revision"], v.Revision)
	case *wf.ReadSession:
		return op == "get_read_session" || op == "close_read_session" && v.State == "closed" && workflowSuccessor(m["expected_revision"], v.Revision) || op == "create_read_session" && v.State == "open"
	case *wf.Sample:
		return wf.ValidSample(*v)
	case *wf.StepIO:
		if v.Available && m["step_id"] != nil && v.StepID == "" {
			return false // nothing says whose values these are
		}
		// Values travel only when the engine says they are available.
		if !v.Available {
			return len(v.Input) == 0 && len(v.Output) == 0 && len(v.Response) == 0 && !v.InputTruncated && !v.OutputTruncated && !v.ResponseTruncated
		}
		// A step returned something, or it was refused. A value that is too large
		// to show leaves only its flag.
		return len(v.Output) == 0 && !v.OutputTruncated || len(v.Response) == 0 && !v.ResponseTruncated
	case *wf.ReleaseHistoryPage:
		for i, item := range v.Items {
			raw, _ := out["items"].([]any)[i].(wf.Object)
			policy, _ := raw["policy"].(wf.Object)
			if item.Policy["package_sha256"] != item.PackageSHA256 || item.Policy["profile"] != item.Profile || !workflowPolicyRefs(policy, oid) {
				return false
			}
		}
	case *wf.Inspection:
		// An inspection shows single values only. An approval is not checked here:
		// it may show lists and objects, such as the tags of a sensor.
		return workflowScalars(out["fields"], false)
	}
	return true
}
