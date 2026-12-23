package workflow

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// WebhookSignedString is the webhook signature v2 input:
//
//	v2.<ts>.<oid>.<len(workflow)>:<workflow>.<len(id)>:<id>.<len(key)>:<key>.<delay>.<flush>.<body>
//
// len is the byte length in decimal (0 for an absent key). delay is decimal
// seconds (0 when absent) and flush is 0 or 1. Every variable field before
// the body is either length-prefixed or a fixed form without periods (ts is
// canonical decimal Unix seconds, oid a lowercase UUID), so two different
// requests never sign the same text.
func WebhookSignedString(oid string, h StartWebhookRunRequest) string {
	flush := "0"
	if h.Flush {
		flush = "1"
	}
	field := func(s string) string { return strconv.Itoa(len(s)) + ":" + s }
	return strings.Join([]string{"v2", h.Timestamp, oid, field(h.Workflow), field(h.ID), field(h.Key),
		strconv.FormatUint(h.DelaySeconds, 10), flush, h.Body}, ".")
}

// WebhookSignature is the lowercase hex HMAC-SHA256 of WebhookSignedString.
func WebhookSignature(secret []byte, oid string, h StartWebhookRunRequest) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(WebhookSignedString(oid, h)))
	return hex.EncodeToString(mac.Sum(nil))
}

// AnswerSignedString is the input of an answer's signature (answer_webhook):
//
//	a1.<ts>.<oid>.<len(workflow)>:<workflow>.<len(id)>:<id>.<len(kind)>:<kind>.<len(reference)>:<reference>.<len(name)>:<name>.<body>
//
// The prefix a1 differs from the start's v2, so a signed start can never be
// replayed as an answer, nor an answer as a start.
func AnswerSignedString(oid string, h AnswerWebhookRequest) string {
	field := func(s string) string { return strconv.Itoa(len(s)) + ":" + s }
	return strings.Join([]string{"a1", h.Timestamp, oid, field(h.Workflow), field(h.ID), field(h.Kind), field(h.Reference), field(h.Name), h.Body}, ".")
}

// AnswerSignature is the lowercase hex HMAC-SHA256 of AnswerSignedString.
func AnswerSignature(secret []byte, oid string, h AnswerWebhookRequest) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(AnswerSignedString(oid, h)))
	return hex.EncodeToString(mac.Sum(nil))
}
