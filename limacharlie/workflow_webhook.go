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
	"unicode/utf8"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

const (
	// WorkflowWebhookMaxBodyBytes bounds a webhook body (the run's inputs).
	WorkflowWebhookMaxBodyBytes = 64 * 1024
	// WorkflowWebhookMaxSkew is how far the timestamp may be from the
	// service's clock.
	WorkflowWebhookMaxSkew = 300 * time.Second
	// WorkflowWebhookMaxDelay bounds a keyed delivery's delay.
	WorkflowWebhookMaxDelay = 604800 * time.Second
)

// workflowWebhookIDRe is a delivery id: a slug or UUID of 1 to 128 bytes.
var workflowWebhookIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// WorkflowWebhookKeyed is the optional keyed-start part of a delivery. The
// zero value is an unkeyed start.
type WorkflowWebhookKeyed struct {
	// Key groups events into one batch, such as a hostname (1 to 256 bytes,
	// no control characters). Empty starts an unkeyed run.
	Key string
	// DelaySeconds holds a new run so more events can collect (0 to
	// 604800). Zero is no delay.
	DelaySeconds uint64
	// Flush starts the key's run now, or wakes it, ignoring any delay.
	Flush bool
}

// WorkflowWebhookSignature returns the X-Workflow-Signature of a delivery
// (signature v2): the lowercase hex HMAC-SHA256, keyed with the webhook
// secret's value, of
//
//	"v2." timestamp "." oid "." workflow "." id "." key "." delay "." flush "." body
//
// where timestamp is in unix seconds, key is the X-Workflow-Key value, delay
// the decimal X-Workflow-Delay seconds when nonzero, flush "1" when set (each
// empty when absent) and body the exact bytes sent.
func WorkflowWebhookSignature(secret []byte, timestamp int64, oid, workflow, id string, keyed WorkflowWebhookKeyed, body []byte) string {
	delay, flush := "", ""
	if keyed.DelaySeconds != 0 {
		delay = strconv.FormatUint(keyed.DelaySeconds, 10)
	}
	if keyed.Flush {
		flush = "1"
	}
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "v2.%d.%s.%s.%s.%s.%s.%s.", timestamp, oid, workflow, id, keyed.Key, delay, flush)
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
	// Keyed optionally makes this a keyed start: the inputs join the run
	// that owns the key, or start it (after an optional delay).
	Keyed WorkflowWebhookKeyed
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
	if len(in.Secret) < 32 || in.Keyed.DelaySeconds > uint64(WorkflowWebhookMaxDelay/time.Second) ||
		in.Keyed.Key != "" && (!utf8.ValidString(in.Keyed.Key) || !workflowText(in.Keyed.Key, 256)) {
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
	return org.WorkflowStartWebhookRun(ctx, wf.StartWebhookRunRequest{
		Workflow: in.Workflow, ID: in.ID, Timestamp: strconv.FormatInt(ts.Unix(), 10), Body: string(in.Body),
		Key: in.Keyed.Key, DelaySeconds: in.Keyed.DelaySeconds, Flush: in.Keyed.Flush,
		Signature: WorkflowWebhookSignature(in.Secret, ts.Unix(), in.OID, in.Workflow, in.ID, in.Keyed, in.Body),
	})
}

var workflowTimeRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})$`)

func (WorkflowWebhookRequest) Format(s fmt.State, _ rune) {
	fmt.Fprint(s, "WorkflowWebhookRequest(redacted)")
}
