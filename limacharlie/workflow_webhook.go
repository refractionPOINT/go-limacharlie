package limacharlie

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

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
	// no control characters, no leading or trailing space or tab). Empty
	// starts an unkeyed run.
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
//	v2.<ts>.<oid>.<len(workflow)>:<workflow>.<len(id)>:<id>.<len(key)>:<key>.<delay>.<flush>.<body>
//
// where ts is unix seconds, len the byte length in decimal (an absent key is
// "0:"), delay the X-Workflow-Delay seconds (0 when absent), flush 1 or 0 and
// body the exact bytes sent (wf.WebhookSignedString).
func WorkflowWebhookSignature(secret []byte, timestamp int64, oid, workflow, id string, keyed WorkflowWebhookKeyed, body []byte) string {
	return wf.WebhookSignature(secret, oid, wf.StartWebhookRunRequest{
		Timestamp: strconv.FormatInt(timestamp, 10), Workflow: workflow, ID: id, Body: string(body),
		Key: keyed.Key, DelaySeconds: keyed.DelaySeconds, Flush: keyed.Flush,
	})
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
	// WorkflowWebhookMaxBodyBytes (WorkflowMaxKeyedInputBytes in canonical form
	// for a keyed start), sent and signed byte for byte.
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
		in.Keyed.Key != "" && !workflowWebhookKey(in.Keyed.Key) {
		return nil, ErrWorkflowRequest
	}
	org, ts, err := workflowSender(in.BaseURL, in.OID, in.Timestamp, in.HTTPClient)
	if err != nil {
		return nil, err
	}
	return org.WorkflowStartWebhookRun(ctx, wf.StartWebhookRunRequest{
		Workflow: in.Workflow, ID: in.ID, Timestamp: strconv.FormatInt(ts.Unix(), 10), Body: string(in.Body),
		Key: in.Keyed.Key, DelaySeconds: in.Keyed.DelaySeconds, Flush: in.Keyed.Flush,
		Signature: WorkflowWebhookSignature(in.Secret, ts.Unix(), in.OID, in.Workflow, in.ID, in.Keyed, in.Body),
	})
}

// workflowSender is an organization without a credential, for a signed call,
// and the time at which it is signed.
func workflowSender(baseURL, oid string, ts time.Time, h *http.Client) (*Organization, time.Time, error) {
	if baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil || u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
			return nil, ts, ErrWorkflowRequest
		}
	}
	if ts.IsZero() {
		ts = time.Now()
	}
	return &Organization{client: &Client{baseURL: baseURL, httpClient: h, options: ClientOptions{OID: oid}}}, ts, nil
}

// WorkflowSignedAnswer is an answer to a waiting run, signed with the policy's
// webhook secret: for a service that has no LimaCharlie key. With a key, use
// Organization.WorkflowAnswer.
type WorkflowSignedAnswer struct {
	// BaseURL is the API's root; empty uses https://api.limacharlie.io.
	BaseURL string
	OID     string
	// Workflow is the workflow's name.
	Workflow string
	// ID names this answer (a slug or UUID, 1-128 bytes). The same ID with the
	// same answer is taken once.
	ID string
	// Kind and Reference are what the flow bound with w.reference, such as
	// "ticket" and "SEC-42". Reference has 1 to 256 bytes, no control
	// character and no leading or trailing space or tab.
	Kind, Reference string
	// Name is the signal that the flow waits for.
	Name string
	// Secret is the value of the secret the policy's webhook_secret names.
	// Use at least 32 bytes. It is never sent.
	Secret []byte
	// Body is the answer: one JSON value of any type, at most
	// WorkflowMaxValueBytes, sent and signed byte for byte.
	Body []byte
	// Timestamp is the signing time; zero uses now.
	Timestamp time.Time
	// HTTPClient sends the request; nil uses a client with a 40 second
	// timeout.
	HTTPClient *http.Client
}

func (WorkflowSignedAnswer) Format(s fmt.State, _ rune) {
	fmt.Fprint(s, "WorkflowSignedAnswer(redacted)")
}

// WorkflowSendAnswer signs and sends one answer to a waiting run. Kept in the
// receipt says that no step waits for it yet and that the run keeps it. The
// reason NO_SUCH_WAIT refuses it when no live run holds the reference or waits
// for the name. It is sent once: when the outcome is unknown
// (IsWorkflowOutcomeUnknown), send it again with the same ID and a fresh
// timestamp. An answer never decides an approval.
func WorkflowSendAnswer(ctx context.Context, in WorkflowSignedAnswer) (*wf.Receipt, error) {
	if len(in.Secret) < 32 {
		return nil, ErrWorkflowRequest
	}
	org, ts, err := workflowSender(in.BaseURL, in.OID, in.Timestamp, in.HTTPClient)
	if err != nil {
		return nil, err
	}
	answer := wf.AnswerWebhookRequest{
		Workflow: in.Workflow, ID: in.ID, Timestamp: strconv.FormatInt(ts.Unix(), 10), Kind: in.Kind, Reference: in.Reference,
		Name: in.Name, Body: string(in.Body), IdempotencyKey: in.ID,
	}
	answer.Signature = wf.AnswerSignature(in.Secret, in.OID, answer)
	return org.WorkflowAnswerWebhook(ctx, answer)
}

// workflowWebhookKey reports whether a key can travel in a header: a padded
// one is trimmed on the way, so its signature would no longer match.
func workflowWebhookKey(s string) bool {
	return wf.ValidRecordKey(s) && strings.Trim(s, " \t") == s
}

var workflowTimeRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,11})$`)

func (WorkflowWebhookRequest) Format(s fmt.State, _ rune) {
	fmt.Fprint(s, "WorkflowWebhookRequest(redacted)")
}
