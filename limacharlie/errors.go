package limacharlie

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type lcErrorCode = string

const (
	lcErrClientMissingRequirements = "CLIENT_MISSING_REQUIREMENTS"
)

type lcError struct {
	code lcErrorCode
}

func newLCError(code lcErrorCode) *lcError {
	return &lcError{
		code: code,
	}
}

func (e *lcError) Error() string {
	return fmt.Sprintf("limacharlie client: %s", e.code)
}

// InvalidClientOptionsError is the error type returned by Client
type InvalidClientOptionsError struct {
	s string
}

// NewInvalidClientOptionsError makes a new error
func NewInvalidClientOptionsError(err string) InvalidClientOptionsError {
	return InvalidClientOptionsError{s: err}
}

func (e InvalidClientOptionsError) Error() string {
	return fmt.Sprintf("invalid client options: %s", e.s)
}

// ErrorNoAPIKeyConfigured is returned when no api key is given to a client
var ErrorNoAPIKeyConfigured = errors.New("no api key configured")

// APIErrorDetails contains structured gateway diagnostics when present.
type APIErrorDetails struct {
	ErrorCode  string `json:"error_code,omitempty"`
	ReasonCode string `json:"reason_code,omitempty"`
	Field      string `json:"field,omitempty"`
	Retryable  bool   `json:"retryable,omitempty"`
}

// RESTError is a generic rest error
type RESTError struct {
	APIErrorDetails
	s string
	// status is the HTTP status code of the response, or 0 when the error was
	// not built from an HTTP response.
	status int
	// body is the raw response body of the failed HTTP response, when the
	// error was built from one.
	body string
}

// StatusCode returns the HTTP status code that produced the error, or 0 when
// it is unknown.
func (e RESTError) StatusCode() int {
	return e.status
}

// unauthorizedErrorCode is the error code the API gateway puts at the start of
// the "error" field when the credentials in use lack a permission.
const unauthorizedErrorCode = "lc_error_code:UNAUTHORIZED"

// unauthorizedPermissionRe extracts the missing permission from an
// "access to <oid> requires <permission>" message.
var unauthorizedPermissionRe = regexp.MustCompile(`\brequires\s+([A-Za-z0-9_.\-]+)`)

// unauthorizedAPIError reports whether err is the API refusing a call because
// the credentials lack a permission, as opposed to any other failure. It
// relies on the structured error code of the API response ({"error":
// "lc_error_code:UNAUTHORIZED - access to <oid> requires <perm>"}), never on
// loose text matching, and returns the missing permission when the message
// names one.
func unauthorizedAPIError(err error) (permission string, ok bool) {
	var restErr RESTError
	if !errors.As(err, &restErr) {
		return "", false
	}
	if restErr.status < 400 || restErr.status >= 500 {
		return "", false
	}
	var body struct {
		Error string `json:"error"`
	}
	if jerr := json.Unmarshal([]byte(restErr.body), &body); jerr != nil {
		return "", false
	}
	msg := strings.TrimSpace(body.Error)
	if !strings.HasPrefix(msg, unauthorizedErrorCode) {
		return "", false
	}
	if m := unauthorizedPermissionRe.FindStringSubmatch(msg); m != nil {
		permission = m[1]
	}
	return permission, true
}

// unknownHiveErrorCode is the error code the Hive service puts at the start of
// the "error" field when a hive name is not one it serves (a hive that only
// some deployments have enabled).
const unknownHiveErrorCode = "lc_error_code:UNKNOWN_HIVE"

// unknownHiveAPIError reports whether err is the API saying it does not know
// the hive that was asked for. Like unauthorizedAPIError it relies on the
// structured error code of the response body, never on loose text matching.
func unknownHiveAPIError(err error) bool {
	var restErr RESTError
	if !errors.As(err, &restErr) {
		return false
	}
	if restErr.status < 400 || restErr.status >= 500 {
		return false
	}
	var body struct {
		Error string `json:"error"`
	}
	if jerr := json.Unmarshal([]byte(restErr.body), &body); jerr != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(body.Error), unknownHiveErrorCode)
}

// NewRESTError makes a new RESTError
func NewRESTError(err string) RESTError {
	return RESTError{s: err}
}

func (e RESTError) Error() string {
	return fmt.Sprintf("api error: %s", e.s)
}

// ResponseTooLargeError is returned when a response is larger than
// ClientOptions.MaxResponseBytes. The request was carried out: only its answer
// was not read.
type ResponseTooLargeError struct {
	// Limit is the MaxResponseBytes the response passed.
	Limit int64
}

func (e ResponseTooLargeError) Error() string {
	return fmt.Sprintf("the response is larger than the limit of %d bytes", e.Limit)
}

// unusableResponseError marks a failure that comes from the response itself, so
// that requesting it again can only fail the same way.
type unusableResponseError struct{ error }

func (e *unusableResponseError) Unwrap() error { return e.error }

// ErrorResourceNotFound is returned when querying for a resource that does not exist or that the client does not have the permission to see
var ErrorResourceNotFound = errors.New("resource not found")

// Returned for a feature that is not yet implemented to parity with the Python SDK.
var ErrorNotImplemented = errors.New("not implemented")

func IsServiceNotRegisteredError(err error) bool {
	return strings.Contains(err.Error(), "org not registered to service")
}
