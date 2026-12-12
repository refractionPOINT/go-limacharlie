package limacharlie

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Webhook starts. A workflow whose approved source declares
// "triggers": {"webhook": true}, and whose policy names a webhook_secret,
// can be started by a signed POST to
// /v1/workflows/{oid}/hooks/{workflow}. The request carries no JWT: the
// signature, made with the secret's value, is the only credential, and the
// run gets no trusted identity from it.

const (
	// WorkflowWebhookMaxBodyBytes bounds a webhook body (the run's inputs).
	WorkflowWebhookMaxBodyBytes = 64 * 1024
	// WorkflowWebhookMaxSkew is how far the timestamp may be from the
	// service's clock.
	WorkflowWebhookMaxSkew = 300 * time.Second

	workflowWebhookTimestampHeader = "X-Workflow-Timestamp"
	workflowWebhookIDHeader        = "X-Workflow-Id"
	workflowWebhookSignatureHeader = "X-Workflow-Signature"
)

// workflowWebhookIDRe is a delivery id: a slug or UUID of 1 to 128 bytes.
var workflowWebhookIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// WorkflowWebhookSignature returns the X-Workflow-Signature of a delivery:
// the lowercase hex HMAC-SHA256, keyed with the webhook secret's value, of
// timestamp "." oid "." workflow "." id "." body, where timestamp is in unix
// seconds and body is the exact bytes sent.
func WorkflowWebhookSignature(secret []byte, timestamp int64, oid, workflow, id string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "%d.%s.%s.%s.", timestamp, oid, workflow, id)
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// WorkflowWebhookRequest is one signed webhook delivery.
type WorkflowWebhookRequest struct {
	// BaseURL is the API's root; empty uses https://api.limacharlie.io.
	BaseURL string
	OID     string
	// Workflow is the workflow's name.
	Workflow string
	// ID names this delivery (a slug or UUID, 1-128 bytes). Sending the same
	// ID again returns the first delivery's receipt instead of a second run.
	ID string
	// Secret is the value of the secret the policy's webhook_secret names.
	// Use at least 32 bytes. It is never sent.
	Secret []byte
	// Body is the run's inputs: one JSON object, at most
	// WorkflowWebhookMaxBodyBytes, sent and signed byte for byte.
	Body []byte
	// Timestamp is the signing time; zero uses now.
	Timestamp time.Time
	// HTTPClient sends the request; nil uses a client with a 40 second
	// timeout.
	HTTPClient *http.Client
}

// WorkflowSendWebhook signs and sends one webhook delivery and returns the
// run's receipt. It is sent once: the SDK never retries it. When the outcome
// is unknown (IsWorkflowOutcomeUnknown), send it again with the same ID and
// a fresh timestamp. Errors carry only the HTTP status and the API's error
// code, never the body or the secret.
func WorkflowSendWebhook(ctx context.Context, in WorkflowWebhookRequest) (*WorkflowRunReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if in.OID == "" || validateUUID(in.OID) != nil {
		return nil, workflowRequestError("oid must be an organization id")
	}
	if !ValidWorkflowName(in.Workflow) {
		return nil, workflowRequestError("workflow must be a workflow name matching %s", workflowNameRe.String())
	}
	if !workflowWebhookIDRe.MatchString(in.ID) {
		return nil, workflowRequestError("id must be a slug or UUID of 1 to 128 characters")
	}
	if len(in.Secret) == 0 {
		return nil, workflowRequestError("secret is required")
	}
	if len(in.Body) > WorkflowWebhookMaxBodyBytes {
		return nil, workflowRequestError("body is %d bytes, over the %d maximum", len(in.Body), WorkflowWebhookMaxBodyBytes)
	}
	if workflowJSONKind(in.Body) != '{' || !json.Valid(in.Body) {
		return nil, workflowRequestError("body must be one JSON object: the run's inputs")
	}
	base := strings.TrimSuffix(in.BaseURL, "/")
	if base == "" {
		base = rootURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return nil, workflowRequestError("base URL must be an absolute HTTPS URL or a local test endpoint")
	}
	ts := in.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	unix := ts.Unix()
	endpoint := fmt.Sprintf("%s/%s/workflows/%s/hooks/%s", base, currentAPIVersion, url.PathEscape(in.OID), url.PathEscape(in.Workflow))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(in.Body))
	if err != nil {
		return nil, workflowRequestError("the request cannot be built")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", sdkUserAgent())
	req.Header.Set(workflowWebhookTimestampHeader, strconv.FormatInt(unix, 10))
	req.Header.Set(workflowWebhookIDHeader, in.ID)
	req.Header.Set(workflowWebhookSignatureHeader, WorkflowWebhookSignature(in.Secret, unix, in.OID, in.Workflow, in.ID, in.Body))
	hc := in.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: workflowTimeout}
	}
	// Never forward a signed delivery to a redirect target.
	client := *hc
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("workflow webhook failed without a valid response")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		rest := RESTError{status: resp.StatusCode, s: fmt.Sprintf("workflow webhook failed (HTTP %d)", resp.StatusCode)}
		rest.body = string(raw)
		if code := WorkflowErrorCode(rest); code != "" {
			rest.s += ": " + code
			rest.body = `{"error":"` + code + `"}`
		} else {
			rest.body = ""
		}
		return nil, rest
	}
	var out WorkflowRunReceipt
	if json.Unmarshal(raw, &out) != nil || !workflowRunIDRe.MatchString(out.RunID) || out.RunID == "." || out.RunID == ".." || out.State == "" || !workflowSHA256Re.MatchString(out.SHA256) {
		return nil, RESTError{status: resp.StatusCode, s: "missing or invalid workflow run receipt"}
	}
	return &out, nil
}
