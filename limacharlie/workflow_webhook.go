package limacharlie

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

const (
	// WorkflowWebhookMaxBodyBytes bounds a webhook body (the run's inputs).
	WorkflowWebhookMaxBodyBytes = 64 * 1024
	// WorkflowWebhookMaxSkew is how far the timestamp may be from the
	// service's clock.
	WorkflowWebhookMaxSkew = 300 * time.Second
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
func WorkflowSendWebhook(ctx context.Context, in WorkflowWebhookRequest) (*wf.Receipt, error) {
	if len(in.Secret) < 32 {
		return nil, ErrWorkflowRequest
	}
	if in.BaseURL != "" {
		u, err := url.Parse(in.BaseURL)
		if err != nil || u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
			return nil, ErrWorkflowRequest
		}
	}
	ts := in.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	org := &Organization{client: &Client{baseURL: in.BaseURL, httpClient: in.HTTPClient, options: ClientOptions{OID: in.OID}}}
	return org.WorkflowStartWebhookRun(ctx, wf.StartWebhookRunRequest{Workflow: in.Workflow, ID: in.ID, Timestamp: strconv.FormatInt(ts.Unix(), 10), Body: string(in.Body), Signature: WorkflowWebhookSignature(in.Secret, ts.Unix(), in.OID, in.Workflow, in.ID, in.Body)})
}

var workflowTimeRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})$`)

func (WorkflowWebhookRequest) Format(s fmt.State, _ rune) {
	fmt.Fprint(s, "WorkflowWebhookRequest(redacted)")
}
