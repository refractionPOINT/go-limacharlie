package limacharlie

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	rootURL           = "https://api.limacharlie.io"
	currentAPIVersion = "v1"
	getJWTURL         = "https://jwt.limacharlie.io"

	restRetries          = 3
	restTimeout          = 30 * time.Second
	restCreateOrgTimeout = 35 * time.Second
)

// Client makes raw request to LC cloud
type Client struct {
	options    ClientOptions
	logger     LCLogger
	httpClient *http.Client
	baseURL    string // overrides rootURL when non-empty
	jwtURL     string // overrides getJWTURL when non-empty
	// gatewayTimeoutRetryDelay overrides the five-second default when positive.
	// Set before making requests; kept per client so tests can run in parallel.
	gatewayTimeoutRetryDelay time.Duration
	// rateLimitRetryDelay overrides the ten-second wait after a 429 when
	// positive. Set before making requests; kept per client for the same
	// reason.
	rateLimitRetryDelay time.Duration
	// limitedRecordsTimeout overrides the constant of that name when positive.
	// Set before making requests; kept per client for the same reason.
	limitedRecordsTimeout time.Duration
	// extensionSyncTimes overrides defaultExtensionSyncTimes when set. Set
	// before making requests; kept per client for the same reason.
	extensionSyncTimes *extensionSyncTimes
	// userAgentHeader is the User-Agent sent on every request; see useragent.go.
	userAgentHeader string
	// givenJWT is the JWT of a caller whose own API key, if any, is not the one
	// in options. A key that a loader found may belong to someone else, so the Workflows calls never use a
	// token of that key instead. RefreshJWT replaces options.JWT, but not this.
	givenJWT string
}

// ClientOptions holds all options for Client
type ClientOptions struct {
	OID           string
	APIKey        string
	UID           string
	JWT           string
	Environment   string
	Permissions   []string
	JWTExpiryTime time.Duration
	// URL overrides the default REST API base URL ("https://api.limacharlie.io") when non-empty.
	URL string
	// JWTURL overrides the default JWT exchange URL ("https://jwt.limacharlie.io") when non-empty.
	JWTURL string
	// UserAgent, when non-empty, names the program using the SDK. It is sent
	// in front of the SDK's own User-Agent ("my-tool/1.4.0
	// limacharlie-sdk-go/<version> (<go version>; <os>/<arch>)"), so traffic
	// from one program can be told apart from every other program built on
	// the same SDK version. Use one or more "name/version" tokens. It must be
	// a valid HTTP header value of at most 256 bytes, with no leading or
	// trailing whitespace; NewClient refuses anything else.
	UserAgent string
	// MaxResponseBytes, when positive, is the largest response read into
	// memory. A larger one fails with a ResponseTooLargeError and is not
	// requested again. A compressed list of sensors is measured both as
	// received and decompressed. It does not apply to the calls that read a
	// response as a stream (QueryIterator.NextLimited, the Limited calls for
	// historic data, ExportArtifact, PayloadReader). Zero is no limit.
	MaxResponseBytes int64
	// BeforeDecode, when set, is called with the size of a response that has
	// been read and is about to be decoded, and the function it returns is
	// called once it is. Decoding can take 60 times the size of a response, so
	// a program that makes many calls at once can use it to decode the large
	// ones in turn. An error from it ends the call with that error.
	BeforeDecode func(ctx context.Context, responseBytes int) (done func(), err error)
}

type jwtResponse struct {
	JWT string `json:"jwt"`
}

type restRequest struct {
	nRetries      int
	timeout       time.Duration
	queryData     interface{}
	formData      interface{}
	urlValues     url.Values
	response      interface{}
	urlRoot       string
	idempotentKey string
	// noGatewayTimeoutRetry makes a 504 final instead of retried, for heavy
	// requests that must not be replayed against the backend.
	noGatewayTimeoutRetry bool
	// noTimeoutRetry makes an attempt that ran out of timeout final instead of
	// retried, for a read that would take as long again. Every other failure,
	// a connection that could not be made in time included, is retried as usual.
	noTimeoutRetry bool
	// noAmbiguousRetry makes every failure except a 401 and a 429 final
	// instead of retried (transport errors, any 5xx, a 4xx refusal, a 200 that
	// cannot be read or parsed), for requests whose replay would change what
	// the answer means (a replayed account creation answers "exists"). An
	// expired-token 401 still refreshes the JWT and retries, and a 429 still
	// waits and retries.
	noAmbiguousRetry bool
	// ambiguousRetry, when set, is set to true when reliableRequest sends
	// the request again after an attempt whose outcome is unknown (any
	// failure but a 401 or a 429, including a 200 that was cut off or was not
	// JSON): the server may have acted on the earlier attempt, so the answer
	// to a later one can describe that effect.
	ambiguousRetry *bool
	// tokenFresh tells reliableRequest the client's JWT was fetched for this
	// very call (by the caller, before it), so a 401 is a refusal and fetching
	// another token cannot cure it.
	tokenFresh bool
	// rawBody, when non-nil, is sent verbatim as the request body instead of
	// form-encoding formData/urlValues. Used for services that expect a JSON
	// body (e.g. the cases and ai-sessions micro-services).
	rawBody []byte
	// contentType is the Content-Type header to use with rawBody. Defaults to
	// "application/json" when rawBody is set and contentType is empty.
	contentType string
	// extraHeaders are additional headers set on the request after the default
	// ones, so they can override defaults (e.g. Authorization for ai-sessions).
	extraHeaders map[string]string
	// decodeBody, when set, reads the body of a successful response as it
	// arrives, in place of response. It is called again when the request is
	// retried, so it must start over each time.
	decodeBody func(body io.Reader) error
}

func makeDefaultRequest(response interface{}) restRequest {
	return restRequest{
		nRetries: restRetries,
		timeout:  restTimeout,
		response: response,
		urlRoot:  fmt.Sprintf("/%s/", currentAPIVersion),
	}
}

func (r restRequest) withTimeout(timeout time.Duration) restRequest {
	r.timeout = timeout
	return r
}

func (r restRequest) withFormData(formData interface{}) restRequest {
	r.formData = formData
	return r
}

func (r restRequest) withQueryData(queryData interface{}) restRequest {
	r.queryData = queryData
	return r
}

func (r restRequest) withURLValues(urlValues url.Values) restRequest {
	r.urlValues = urlValues
	return r
}

// withURLRoot overrides the URL root. When root starts with http:// or
// https:// it is treated as a full base host (e.g. "https://cases.limacharlie.io")
// and the request path is appended directly to it, bypassing the default API base.
func (r restRequest) withURLRoot(root string) restRequest {
	r.urlRoot = root
	return r
}

// withRawBody sends body verbatim with the given Content-Type (defaults to
// application/json when contentType is empty), instead of form-encoding.
func (r restRequest) withRawBody(body []byte, contentType string) restRequest {
	r.rawBody = body
	r.contentType = contentType
	return r
}

// withExtraHeaders sets additional headers applied after the defaults, allowing
// them to override default headers such as Authorization.
func (r restRequest) withExtraHeaders(headers map[string]string) restRequest {
	r.extraHeaders = headers
	return r
}

// withoutGatewayTimeoutRetry reports a 504 to the caller instead of retrying.
func (r restRequest) withoutGatewayTimeoutRetry() restRequest {
	r.noGatewayTimeoutRetry = true
	return r
}

// withoutTimeoutRetry reports an attempt that ran out of time to the caller
// instead of repeating it, see noTimeoutRetry.
func (r restRequest) withoutTimeoutRetry() restRequest {
	r.noTimeoutRetry = true
	return r
}

// withoutAmbiguousRetry reports every failure but a 401 or 429 to the caller
// instead of replaying the request, see noAmbiguousRetry.
func (r restRequest) withoutAmbiguousRetry() restRequest {
	r.noAmbiguousRetry = true
	return r
}

// withFreshToken marks the client's JWT as fetched for this call, so a 401 is
// reported instead of answered with a second token fetch, see tokenFresh.
func (r restRequest) withFreshToken() restRequest {
	r.tokenFresh = true
	return r
}

func (r restRequest) withIdempotentKey(idempotentKey string) restRequest {
	r.idempotentKey = idempotentKey
	return r
}

func isEmpty(s string) bool {
	return len(strings.TrimSpace(s)) == 0
}

// NewClientFromLoader initialize a client from options loaders.
// Will return a valid client as soon as one loader returns valid requirements
func NewClientFromLoader(inOpt ClientOptions, logger LCLogger, optsLoaders ...ClientOptionLoader) (*Client, error) {
	// The User-Agent belongs to the calling program, not to the credentials,
	// so it is checked and kept from the inline options whichever loader ends
	// up supplying the rest.
	if err := validateCallerUserAgent(inOpt.UserAgent); err != nil {
		return nil, err
	}
	userAgent := buildClientUserAgent(inOpt.UserAgent)

	given := ""
	if isEmpty(inOpt.APIKey) {
		given = inOpt.JWT
	}

	errMin := inOpt.validateMinimumRequirements()
	errVal := inOpt.validate()
	if errMin == nil && errVal == nil {
		return &Client{givenJWT: given, options: inOpt, logger: logger, httpClient: getHTTPClient(), baseURL: resolveBaseURL(inOpt.URL), jwtURL: resolveJWTURL(inOpt.JWTURL), userAgentHeader: userAgent}, nil
	}

	loaderCount := len(optsLoaders)
	if loaderCount == 0 {
		// No loaders to fall back on, so surface the actual reason the inline
		// options were rejected instead of a generic "no loader" error.
		if errMin != nil {
			return nil, errMin
		}
		return nil, errVal
	}

	var opt ClientOptions
	var err error
	for _, loader := range optsLoaders {
		if opt, err = loader.Load(inOpt); err != nil {
			return nil, err
		}
		if err = opt.validateMinimumRequirements(); err == nil {
			break
		}
	}

	if err = opt.validateMinimumRequirements(); err != nil {
		return nil, err
	}
	if err = opt.validate(); err != nil {
		return nil, err
	}
	// A credentials file knows only the OID, the UID and the key. What else the
	// caller asked for holds with them too, first of all the limit of Permissions.
	opt.UserAgent = inOpt.UserAgent
	opt.MaxResponseBytes = inOpt.MaxResponseBytes
	opt.BeforeDecode = inOpt.BeforeDecode
	if len(inOpt.Permissions) != 0 {
		opt.Permissions = inOpt.Permissions
	}
	opt.JWTExpiryTime = cmp.Or(inOpt.JWTExpiryTime, opt.JWTExpiryTime)
	opt.URL = cmp.Or(inOpt.URL, opt.URL)
	opt.JWTURL = cmp.Or(inOpt.JWTURL, opt.JWTURL)
	if opt.APIKey != inOpt.APIKey {
		// The key that renews the JWT is not the caller's, also when they gave one.
		given = inOpt.JWT
	}

	return &Client{
		givenJWT:        given,
		options:         opt,
		logger:          logger,
		httpClient:      getHTTPClient(),
		baseURL:         resolveBaseURL(opt.URL),
		jwtURL:          resolveJWTURL(opt.JWTURL),
		userAgentHeader: userAgent,
	}, nil
}

// resolveBaseURL returns the override when non-empty, otherwise the default rootURL.
func resolveBaseURL(override string) string {
	if override != "" {
		return override
	}
	return rootURL
}

// resolveJWTURL returns the override when non-empty, otherwise the default getJWTURL.
func resolveJWTURL(override string) string {
	if override != "" {
		return override
	}
	return getJWTURL
}

// NewClient loads client options from
// first, environment varibles;
// then from a file specified by the environment variable LC_CREDS_FILE;
// then from .limacharlie in home directory
func NewClient(opt ClientOptions, logger LCLogger) (*Client, error) {
	if logger == nil {
		logger = &LCLoggerEmpty{}
	}
	return NewClientFromLoader(opt,
		logger,
		&EnvironmentClientOptionLoader{},
		NewFileClientOptionLoader(os.Getenv("LC_CREDS_FILE")),
		NewFileClientOptionLoader("~/.limacharlie"),
	)
}

func validateUUID(s string) error {
	if s == "" {
		return nil
	}
	if _, err := uuid.Parse(s); err != nil {
		return NewInvalidClientOptionsError(err.Error())
	}
	return nil
}

func (c *Client) RefreshJWT(expiry time.Duration) (string, error) {
	token, err := c.exchangeJWT(context.Background(), expiry, c.httpClient)
	if err == nil {
		c.options.JWT = token
	}
	return token, err
}

// exchangeJWT only reads immutable configuration. The caller owns caching.
func (c *Client) exchangeJWT(parent context.Context, expiry time.Duration, client *http.Client) (string, error) {
	return c.exchangeJWTFor(parent, c.options.OID, expiry, client)
}

// exchangeJWTFor is exchangeJWT for the org scope oid: an org, "-" for a user
// token that names no org, or empty for every org the user can access.
func (c *Client) exchangeJWTFor(parent context.Context, oid string, expiry time.Duration, client *http.Client) (string, error) {
	if c.options.APIKey == "" {
		return "", ErrorNoAPIKeyConfigured
	}
	authData := url.Values{}
	authData.Set("secret", c.options.APIKey)
	if c.options.UID != "" {
		authData.Set("uid", c.options.UID)
	}
	if oid != "" {
		authData.Set("oid", oid)
	}
	if expiry != 0 {
		authData.Set("expiry", fmt.Sprintf("%d", int64(expiry.Seconds())))
	}
	if len(c.options.Permissions) != 0 {
		authData.Set("perms", strings.Join(c.options.Permissions, ","))
	}

	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()

	jwtEndpoint := c.jwtURL
	if jwtEndpoint == "" {
		jwtEndpoint = getJWTURL
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, jwtEndpoint, strings.NewReader(authData.Encode()))
	if err != nil {
		return "", err
	}

	r.Header.Set("User-Agent", c.userAgent())
	r.Header.Add("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(r)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != 200 {
		// Without a reason phrase the text is the bare code: it always starts with it.
		return "", NewRESTError(cmp.Or(resp.Status, strconv.Itoa(resp.StatusCode)))
	}

	respData := bytes.Buffer{}
	if _, err := io.Copy(&respData, resp.Body); err != nil {
		return "", err
	}

	// We should have a valid JWT.
	jwtData := jwtResponse{}
	if err := json.Unmarshal(respData.Bytes(), &jwtData); err != nil {
		return "", err
	}

	return jwtData.JWT, nil
}

func getHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			// Honour HTTPS_PROXY / HTTP_PROXY / NO_PROXY, as Go's default
			// transport does, so the SDK works behind a corporate proxy.
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout: 10 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
}

func (c *Client) reliableRequest(ctx context.Context, verb string, path string, request restRequest) (err error) {
	// Tracks whether the JWT was already refreshed for this call. A second
	// Unauthorized after a fresh token is a genuine refusal by the API, not
	// an expired token, so there is nothing to gain from refreshing again.
	jwtRefreshed := request.tokenFresh

	// If no JWT is ready and we have an API key, prime it (similar to Python SDK behavior).
	// This prevents sending empty JWT on first request which causes billing server to complain.
	if c.options.JWT == "" && c.options.APIKey != "" {
		if _, err = c.RefreshJWT(c.options.JWTExpiryTime); err != nil {
			return err
		}
		// The token the first attempt is about to use was just minted, so an
		// Unauthorized answer to it is a refusal, not an expiry.
		jwtRefreshed = true
	}

	request.nRetries++
	lastAmbiguous := false
	for request.nRetries > 0 {
		if lastAmbiguous && request.ambiguousRetry != nil {
			*request.ambiguousRetry = true
		}
		var statusCode int
		started := time.Now()
		statusCode, err = c.request(ctx, verb, path, request)
		// Every failed attempt may have been applied except an
		// Unauthorized or Too Many Requests answer, which the API gives
		// before acting. That includes a 200 whose body was cut off or
		// was not JSON.
		lastAmbiguous = err != nil && statusCode != http.StatusUnauthorized && statusCode != http.StatusTooManyRequests
		if err == nil && isSuccessStatus(statusCode) {
			break
		}
		request.nRetries--

		// The response itself is the problem, and would be again.
		if errors.As(err, new(*unusableResponseError)) {
			return err
		}

		if request.noTimeoutRetry && errors.Is(err, context.DeadlineExceeded) && time.Since(started) >= request.timeout {
			return err
		}

		// Only what is known to have had no effect may be replayed: an
		// expired-token 401 (refreshed below) and a 429. Every other failure,
		// including an unreadable or unparseable 200, may have come after the
		// server acted.
		if request.noAmbiguousRetry && err != nil &&
			statusCode != http.StatusUnauthorized && statusCode != http.StatusTooManyRequests {
			return err
		}

		if statusCode == http.StatusUnauthorized {
			// Unauthorized, the JWT may have expired, refresh
			// it and retry.
			// A refresh cannot change the outcome when there is no API
			// Key to exchange, when the token was already refreshed for
			// this call, or when the request carries its own Authorization
			// header (it overrides the client JWT, so a new JWT would not
			// even be sent). The API is really refusing the request:
			// report that error to the caller.
			if c.options.APIKey == "" || jwtRefreshed || request.extraHeaders["Authorization"] != "" {
				return err
			}
			// Note: the refresh error is deliberately kept in its own
			// variable. Assigning it to err would overwrite the error of
			// the request above and, on a successful refresh, silently
			// turn an Unauthorized into a nil error for the caller.
			if _, refreshErr := c.RefreshJWT(c.options.JWTExpiryTime); refreshErr != nil {
				// If we cannot get a new JWT there is no point in
				// retrying with bad creds. Both errors are reported: the
				// message the API returned carries the details callers
				// match on, and must not be lost.
				return fmt.Errorf("%w (JWT refresh also failed: %v)", err, refreshErr)
			}
			jwtRefreshed = true
		} else if statusCode == http.StatusTooManyRequests {
			// Out of quota, wait a bit and retry.
			delay := c.rateLimitRetryDelay
			if delay <= 0 {
				delay = 10 * time.Second
			}
			if err := waitForRetry(ctx, delay); err != nil {
				return err
			}
		} else if statusCode == http.StatusGatewayTimeout && request.noGatewayTimeoutRetry {
			return err
		} else if statusCode == http.StatusGatewayTimeout {
			// Looks like the API might be under load.
			delay := c.gatewayTimeoutRetryDelay
			if delay <= 0 {
				delay = 5 * time.Second
			}
			if err := waitForRetry(ctx, delay); err != nil {
				return err
			}
		} else if statusCode >= 400 && statusCode < 500 {
			// Any other client-side error (bad request, forbidden, not
			// found, ...) is definitive: retrying the exact same request
			// cannot change the outcome.
			return err
		} else if err == nil {
			// If no errors, any other status code other than those
			// above will not be retried.
			break
		}
	}
	return err
}

// isSuccessStatus reports whether an HTTP status means the request succeeded:
// any 2xx. Services answer a create with 201 Created (the ai-sessions manager
// does for a new session); reading that as a failure reports an error for work
// that was done, and the retry loop then repeats it.
func isSuccessStatus(statusCode int) bool {
	return statusCode >= 200 && statusCode < 300
}

func waitForRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) extensionRequest(responseData interface{}, extensionName string, action string, serviceData Dict, isImpersonate bool) error {
	bytes, err := json.Marshal(serviceData)
	if err != nil {
		return err
	}
	reqData := Dict{
		"oid":    c.options.OID,
		"data":   string(bytes),
		"action": action,
	}
	if isImpersonate {
		reqData["impersonator_jwt"] = c.options.JWT
	}

	req := makeDefaultRequest(responseData).withFormData(reqData).withTimeout(10 * time.Minute)
	return c.reliableRequest(context.Background(), http.MethodPost, fmt.Sprintf("extension/request/%s", extensionName), req)
}

func getStringKV(d interface{}) (*url.Values, error) {
	b, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	o := map[string]interface{}{}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	if err := decoder.Decode(&o); err != nil {
		return nil, err
	}
	m := &url.Values{}
	for k, v := range o {
		if _, ok := v.(Dict); ok {
			// If the value is a dict, assume
			// we want to ship its JSON string value.
			s, err := json.Marshal(v)
			if err != nil {
				return nil, err
			}
			m.Set(k, string(s))
		} else if _, ok := v.(map[string]interface{}); ok {
			// If the value is a dict, assume
			// we want to ship its JSON string value.
			s, err := json.Marshal(v)
			if err != nil {
				return nil, err
			}
			m.Set(k, string(s))
		} else if l, ok := v.([]string); ok {
			for _, e := range l {
				m.Add(k, e)
			}
		} else if l, ok := v.([]interface{}); ok {
			for _, e := range l {
				m.Add(k, fmt.Sprintf("%v", e))
			}
		} else {
			// Just the normal value itself.
			m.Set(k, fmt.Sprintf("%v", v))
		}
	}
	if len(o) == 0 {
		return nil, nil
	}
	return m, nil
}

func (c *Client) request(ctx context.Context, verb string, path string, request restRequest) (int, error) {
	headers := map[string]string{}
	var body io.Reader
	rawQuery := ""

	var err error
	if request.rawBody != nil {
		// Send the raw body verbatim (e.g. JSON for the cases/ai services).
		body = bytes.NewReader(request.rawBody)
		if request.contentType != "" {
			headers["Content-Type"] = request.contentType
		} else {
			headers["Content-Type"] = "application/json"
		}
	} else {
		var fData *url.Values
		if request.urlValues != nil {
			fData = &request.urlValues
		} else {
			fData, err = getStringKV(request.formData)
			if err != nil {
				return 0, err
			}
		}

		if fData != nil {
			body = strings.NewReader(fData.Encode())
			headers["Content-Type"] = "application/x-www-form-urlencoded"
		}
	}

	qData, err := getStringKV(request.queryData)
	if err != nil {
		return 0, err
	}
	if qData != nil {
		rawQuery = qData.Encode()
	}

	reqCtx, cancel := context.WithTimeout(ctx, request.timeout)
	defer cancel()

	// Build the URL - if urlRoot is a full URL (starts with http), use it as base, otherwise concatenate
	var fullURL string
	if strings.HasPrefix(request.urlRoot, "http://") || strings.HasPrefix(request.urlRoot, "https://") {
		fullURL = fmt.Sprintf("%s%s", request.urlRoot, path)
	} else {
		base := c.baseURL
		if base == "" {
			base = rootURL
		}
		fullURL = fmt.Sprintf("%s%s%s", base, request.urlRoot, path)
	}

	r, err := http.NewRequestWithContext(reqCtx, verb, fullURL, body)
	if err != nil {
		return 0, err
	}

	r.Header.Set("User-Agent", c.userAgent())
	r.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.options.JWT))
	if request.idempotentKey != "" {
		r.Header.Set("x-idempotent-key", request.idempotentKey)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	// extraHeaders are applied last so callers can override defaults such as
	// Authorization (used by the ai-sessions service).
	for k, v := range request.extraHeaders {
		r.Header.Set(k, v)
	}

	if rawQuery != "" {
		r.URL.RawQuery = rawQuery
	}

	if request.noAmbiguousRetry {
		// A 307/308 must not cause net/http to replay a mutation.
		r.GetBody = nil
	}
	resp, err := c.httpClient.Do(r)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	if !isSuccessStatus(resp.StatusCode) {
		// The API gateway returns error details in the body.
		errorStr := ""
		errorBody := io.Reader(resp.Body)
		if c.options.MaxResponseBytes > 0 {
			errorBody = io.LimitReader(errorBody, c.options.MaxResponseBytes)
		}
		if errorDetails, err := io.ReadAll(errorBody); err == nil {
			errorStr = string(errorDetails)
		}
		restErr := NewRESTError(fmt.Sprintf("%s: %s", resp.Status, errorStr))
		restErr.status = resp.StatusCode
		restErr.body = errorStr
		_ = json.Unmarshal([]byte(errorStr), &restErr.APIErrorDetails)
		return resp.StatusCode, restErr
	}

	// Prior to enforcement of rate limits, we return the headers
	// in the response. If the request is over quota and the headers
	// are present, display a warning in stderr.
	rateLimitQuota := resp.Header.Get("X-RateLimit-Quota")
	rateLimitPeriod := resp.Header.Get("X-RateLimit-Period")
	if rateLimitQuota != "" && rateLimitPeriod != "" {
		_, _ = fmt.Fprintf(os.Stderr, "Warning: Rate limit hit, quota limit: %s, quota period: %s seconds, see https://docs.limacharlie.io/v2/docs/en/api-keys?highlight=bulk\n", rateLimitQuota, rateLimitPeriod)
	}

	if request.decodeBody != nil {
		body := &readErrorRecorder{r: resp.Body}
		if err := request.decodeBody(body); err != nil {
			err = fmt.Errorf("error reading response: %w", err)
			if body.err == nil && !errors.Is(err, io.ErrUnexpectedEOF) {
				// It arrived whole and cannot be used.
				err = &unusableResponseError{err}
			}
			return resp.StatusCode, err
		}
		return resp.StatusCode, nil
	}

	// If no response target is provided, the answer is not kept, whatever its size
	if request.response == nil {
		_, err := io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, err
	}

	respData, err := c.readResponse(resp)
	if err != nil {
		return resp.StatusCode, err
	}

	// If response body is empty, don't try to unmarshal
	if respData.Len() == 0 {
		return resp.StatusCode, nil
	}

	decoded, err := c.beforeDecode(ctx, respData.Len())
	if err != nil {
		return resp.StatusCode, &unusableResponseError{err}
	}
	defer decoded()

	// If the response is not a well structured
	// datatype (and is a map[]interface{} instead)
	// we will perform a CleanUnmarshal to better
	// interpret large integers to int64 whenever
	// possible instead of the json's default float64.
	if originalResponse, ok := request.response.(*map[string]interface{}); ok {
		tmpResp, err := UnmarshalCleanJSON(respData.String())
		if err != nil {
			return resp.StatusCode, fmt.Errorf("error parsing response: %v", err)
		}
		for k, v := range tmpResp {
			(*originalResponse)[k] = v
		}
		return resp.StatusCode, nil
	}

	// Looks like it is not a map[string]interface{}, let json do its thing.
	if err := json.Unmarshal(respData.Bytes(), request.response); err != nil {
		return resp.StatusCode, fmt.Errorf("error parsing response: %v", err)
	}
	return resp.StatusCode, nil
}

// readResponse reads the body of a response whole, within MaxResponseBytes.
func (c *Client) readResponse(resp *http.Response) (*bytes.Buffer, error) {
	if limit := c.options.MaxResponseBytes; limit > 0 && resp.ContentLength > limit {
		return nil, &unusableResponseError{ResponseTooLargeError{Limit: limit}}
	}
	return c.readWithinLimit(resp.Body)
}

func (c *Client) readWithinLimit(r io.Reader) (*bytes.Buffer, error) {
	limit := c.options.MaxResponseBytes
	if limit > 0 {
		r = io.LimitReader(r, limit+1)
	}
	data := &bytes.Buffer{}
	if _, err := io.Copy(data, r); err != nil {
		return nil, err
	}
	if limit > 0 && int64(data.Len()) > limit {
		return nil, &unusableResponseError{ResponseTooLargeError{Limit: limit}}
	}
	return data, nil
}

// beforeDecode calls ClientOptions.BeforeDecode. The function it returns is
// never nil when err is.
func (c *Client) beforeDecode(ctx context.Context, responseBytes int) (func(), error) {
	if c.options.BeforeDecode == nil {
		return func() {}, nil
	}
	done, err := c.options.BeforeDecode(ctx, responseBytes)
	if err != nil {
		return nil, err
	}
	if done == nil {
		done = func() {}
	}
	return done, nil
}

// readErrorRecorder keeps the error that ended reading r, other than its end.
type readErrorRecorder struct {
	r   io.Reader
	err error
}

func (r *readErrorRecorder) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

type WhoAmIJsonResponse struct {
	UserPermissions *map[string][]string `json:"user_perms,omitempty"`
	Organizations   *[]string            `json:"orgs"`
	Permissions     *[]string            `json:"perms"`
	Identity        *string              `json:"ident"`
}

// GenericJSON is the default format for json data
type GenericJSON = map[string]interface{}

func (c *Client) WhoAmI() (WhoAmIJsonResponse, error) {
	return c.whoAmI(context.Background())
}

func (c *Client) whoAmI(ctx context.Context) (WhoAmIJsonResponse, error) {
	who := WhoAmIJsonResponse{}
	if err := c.reliableRequest(ctx, http.MethodGet, "who", makeDefaultRequest(&who)); err != nil {
		return WhoAmIJsonResponse{}, err
	}
	return who, nil
}

// GetCurrentJWT returns the JWT from the client options
func (c *Client) GetCurrentJWT() string {
	return c.options.JWT
}

func (w WhoAmIJsonResponse) HasPermissionForOrg(oid string, permName string) bool {
	if w.UserPermissions != nil {
		if p, ok := (*w.UserPermissions)[oid]; ok {
			for _, v := range p {
				if permName == v {
					return true
				}
			}
		}
	}
	if w.Organizations == nil || w.Permissions == nil {
		return false
	}
	isOrgFound := false
	for _, o := range *w.Organizations {
		if o == oid {
			isOrgFound = true
			break
		}
	}
	if !isOrgFound {
		return false
	}
	for _, p := range *w.Permissions {
		if p == permName {
			return true
		}
	}
	return false
}

func (w WhoAmIJsonResponse) HasAccessToOrg(oid string) bool {
	if w.UserPermissions != nil {
		if _, ok := (*w.UserPermissions)[oid]; ok {
			return true
		}
	}
	if w.Organizations == nil || w.Permissions == nil {
		return false
	}
	isOrgFound := false
	for _, o := range *w.Organizations {
		if o == oid {
			isOrgFound = true
			break
		}
	}
	return isOrgFound
}
