package limacharlie

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ValidationResponse contains the result of a validation request.
type ValidationResponse struct {
	// Error contains the validation error message if validation failed
	Error string `json:"error,omitempty"`
	// Success indicates if the validation succeeded
	Success bool `json:"success,omitempty"`
	// NumEvals contains the number of evaluation operations (for D&R validation)
	NumEvals int `json:"num_evals,omitempty"`
	// NumEvents contains the number of events evaluated (for D&R validation)
	NumEvents int `json:"num_events,omitempty"`
	// EvalTime contains the evaluation time in seconds (for D&R validation)
	EvalTime float64 `json:"eval_time,omitempty"`
}

// BillingEstimate contains estimated billing information for a query.
type BillingEstimate struct {
	// BilledEvents is the estimated number of events that would be billed
	BilledEvents uint64 `json:"billed_events"`
	// FreeEvents is the estimated number of events that would be free (not billed)
	FreeEvents uint64 `json:"free_events"`
	// EstimatedPrice is the calculated cost estimate based on BilledEvents
	EstimatedPrice EstimatedPrice `json:"estimated_price,omitempty"`
}

// QueryValidationResult contains both validation result and billing estimate for a query.
// This is returned by ValidateAndEstimateLCQLQuery which runs both operations concurrently.
type QueryValidationResult struct {
	// Validation contains the syntax validation result
	Validation *ValidationResponse `json:"validation"`
	// BillingEstimate contains the billing estimate (may be nil if validation failed or billing request failed)
	BillingEstimate *BillingEstimate `json:"billing_estimate,omitempty"`
}

// USPMappingValidationRequest contains the parameters for validating USP adapter mappings.
type USPMappingValidationRequest struct {
	// Platform is the parser platform type (e.g., 'text', 'json', 'cef', 'gcp', 'aws')
	Platform string `json:"platform"`
	// Hostname is the default hostname for sensors (optional, defaults to 'validation-test')
	Hostname string `json:"hostname,omitempty"`
	// Mapping is a single mapping descriptor (optional)
	Mapping Dict `json:"mapping,omitempty"`
	// Mappings is a list of mapping descriptors for multi-mapping selection (optional)
	Mappings []Dict `json:"mappings,omitempty"`
	// Indexing is a list of indexing rules (optional)
	Indexing []Dict `json:"indexing,omitempty"`
	// TextInput is newline-separated text input (mutually exclusive with JSONInput)
	TextInput string `json:"text_input,omitempty"`
	// JSONInput is pre-parsed JSON input array (mutually exclusive with TextInput)
	JSONInput []Dict `json:"json_input,omitempty"`
}

// USPMappingValidationResponse contains the result of a USP mapping validation.
type USPMappingValidationResponse struct {
	// Results contains the list of successfully parsed events
	Results []Dict `json:"results,omitempty"`
	// Errors contains the list of errors encountered during validation
	Errors []string `json:"errors,omitempty"`
}

// ValidateLCQLQuery checks an LCQL query without running it, through the
// Search API's validation endpoint (POST /v1/search/validate).
//
// The query must start with its time range ("-24h | ..." or
// "2025-01-01 to 2025-01-15 | ..."). A query the Search API rejects, or whose
// time range cannot be read, comes back as a ValidationResponse with Error set
// and a nil error. The error return is for a call that could not be made,
// including a request the Search API refuses outright (an HTTP 4xx such as an
// unknown stream or missing permission) rather than answering with a verdict.
//
// The same call also estimates what running the query would cost:
// ValidateAndEstimateLCQLQuery returns both from one request.
//
// Parameters:
//   - query: The LCQL query string to validate.
//
// Returns:
//   - *ValidationResponse: Contains validation result (success/error).
//   - error: An error if the validation request fails.
//
// Example:
//
//	result, err := org.ValidateLCQLQuery("2025-01-01 to 2025-01-15 | * | * | event/FILE_PATH ends with '.exe'")
//	if err != nil {
//	    return err
//	}
//	if result.Error != "" {
//	    fmt.Printf("Query validation failed: %s\n", result.Error)
//	}
func (org *Organization) ValidateLCQLQuery(query string) (*ValidationResponse, error) {
	return org.ValidateLCQLQueryWithContext(context.Background(), query)
}

// ValidateLCQLQueryWithContext validates an LCQL query with a context for cancellation.
// See ValidateLCQLQuery for full documentation.
func (org *Organization) ValidateLCQLQueryWithContext(ctx context.Context, query string) (*ValidationResponse, error) {
	result, err := org.ValidateAndEstimateLCQLQueryWithContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return result.Validation, nil
}

// EstimateLCQLQueryBilling returns what running an LCQL query is estimated to
// cost, without running it: the events that would be billed, those inside the
// free window, and the price of the billed ones. It uses the Search API's
// validation endpoint (POST /v1/search/validate), so the estimate is at the
// Search API's rates.
//
// A query the Search API rejects is an error here, since there is no estimate
// to return; use ValidateAndEstimateLCQLQuery to tell the two apart.
//
// Parameters:
//   - query: The LCQL query string to estimate billing for.
//
// Returns:
//   - *BillingEstimate: Contains estimated billed and free event counts.
//   - error: An error if the estimation request fails.
//
// Example:
//
//	estimate, err := org.EstimateLCQLQueryBilling("2025-01-01 to 2025-06-01 | * | * | *")
//	if err != nil {
//	    return err
//	}
//	fmt.Printf("Estimated billed events: %d, free events: %d\n",
//	    estimate.BilledEvents, estimate.FreeEvents)
func (org *Organization) EstimateLCQLQueryBilling(query string) (*BillingEstimate, error) {
	return org.EstimateLCQLQueryBillingWithContext(context.Background(), query)
}

// EstimateLCQLQueryBillingWithContext returns billing estimate with a context for cancellation.
// See EstimateLCQLQueryBilling for full documentation.
func (org *Organization) EstimateLCQLQueryBillingWithContext(ctx context.Context, query string) (*BillingEstimate, error) {
	result, err := org.ValidateAndEstimateLCQLQueryWithContext(ctx, query)
	if err != nil {
		return nil, err
	}
	if result.Validation.Error != "" {
		return nil, fmt.Errorf("billing estimate failed: %s", result.Validation.Error)
	}
	return result.BillingEstimate, nil
}

// ValidateAndEstimateLCQLQuery validates an LCQL query and estimates what
// running it would cost, in one call to the Search API's validation endpoint
// (POST /v1/search/validate), which answers both.
//
// A query that fails validation has Validation.Error set and a nil
// BillingEstimate. A query that passes always has a BillingEstimate.
//
// Parameters:
//   - query: The LCQL query string to validate and estimate.
//
// Returns:
//   - *QueryValidationResult: Contains both validation result and billing estimate.
//   - error: An error if the request fails (network error, etc.).
//
// Example:
//
//	result, err := org.ValidateAndEstimateLCQLQuery("2025-01-01 to 2025-06-01 | * | * | *")
//	if err != nil {
//	    return err
//	}
//	if !result.Validation.Success {
//	    fmt.Printf("Query validation failed: %s\n", result.Validation.Error)
//	} else {
//	    fmt.Printf("Estimated billed events: %d, price: %.4f %s\n",
//	        result.BillingEstimate.BilledEvents,
//	        result.BillingEstimate.EstimatedPrice.Price,
//	        result.BillingEstimate.EstimatedPrice.Currency)
//	}
func (org *Organization) ValidateAndEstimateLCQLQuery(query string) (*QueryValidationResult, error) {
	return org.ValidateAndEstimateLCQLQueryWithContext(context.Background(), query)
}

// ValidateAndEstimateLCQLQueryWithContext validates and estimates billing with a context for cancellation.
// See ValidateAndEstimateLCQLQuery for full documentation.
func (org *Organization) ValidateAndEstimateLCQLQueryWithContext(ctx context.Context, query string) (*QueryValidationResult, error) {
	search, tr, err := lcqlSearchRequest(query, "", time.Now())
	if err != nil {
		return &QueryValidationResult{Validation: &ValidationResponse{Error: err.Error()}}, nil
	}
	v, err := org.ValidateSearchWithContext(ctx, search)
	if err != nil {
		return nil, err
	}
	if v.Error != "" {
		// The Search API was sent the query without its time range, so the
		// positions in a parse error count from there; report them in the
		// query the caller passed.
		return &QueryValidationResult{Validation: &ValidationResponse{Error: relocateLCQLParseError(v.Error, query, tr)}}, nil
	}
	estimate, err := billingEstimateFromValidation(v)
	if err != nil {
		return nil, err
	}
	return &QueryValidationResult{
		Validation:      &ValidationResponse{Success: true},
		BillingEstimate: estimate,
	}, nil
}

// billingEstimateFromValidation reads the billing estimate out of a Search API
// validation answer. The price is decoded from the response's estimatedPrice,
// which has the same {"value", "currency"} shape as EstimatedPrice.
func billingEstimateFromValidation(v *SearchValidation) (*BillingEstimate, error) {
	estimate := &BillingEstimate{
		BilledEvents: v.Stats.BilledEvents,
		FreeEvents:   v.Stats.FreeEvents,
	}
	price := v.EstimatedPrice
	if len(price) == 0 {
		price = v.Stats.EstimatedPrice
	}
	if len(price) == 0 {
		return estimate, nil
	}
	b, err := json.Marshal(price)
	if err != nil {
		return nil, fmt.Errorf("failed to read the estimated price: %v", err)
	}
	if err := json.Unmarshal(b, &estimate.EstimatedPrice); err != nil {
		return nil, fmt.Errorf("failed to read the estimated price: %v", err)
	}
	return estimate, nil
}

// ValidateDRRule validates a Detection & Response rule without executing it.
// This method sends the rule to the replay service with a minimal dummy event to validate the rule structure.
//
// The rule parameter should be a Dict containing "detect" and/or "respond" keys.
//
// This is a structural validation: the replay service has no access to the
// organization's lookups, so every lookup the rule references (a "resource"
// value of the form "hive://lookup/<name>", at any depth of the rule) is sent
// to the service as an empty mock lookup. The existence of the lookup in the
// organization is NOT checked, only that the rule compiles. To validate
// against specific lookup content, use ValidateDRRuleWithLookups. Resources of
// other kinds (such as "lcr://...") are left untouched.
//
// Example:
//
//	rule := lc.Dict{
//	    "detect": lc.Dict{
//	        "event": "NEW_PROCESS",
//	        "op": "is",
//	        "path": "event/FILE_PATH",
//	        "value": "*/cmd.exe",
//	    },
//	    "respond": lc.List{
//	        lc.Dict{"action": "report", "name": "suspicious_process"},
//	    },
//	}
//	result, err := org.ValidateDRRule(rule)
//	if err != nil {
//	    return err
//	}
//	if result.Error != "" {
//	    fmt.Printf("Rule validation failed: %s\n", result.Error)
//	}
func (org *Organization) ValidateDRRule(rule Dict) (*ValidationResponse, error) {
	return org.ValidateDRRuleWithContext(context.Background(), rule)
}

// ValidateDRRuleWithContext validates a D&R rule with a context for cancellation.
// See ValidateDRRule for full documentation, including how lookups referenced
// by the rule are handled.
func (org *Organization) ValidateDRRuleWithContext(ctx context.Context, rule Dict) (*ValidationResponse, error) {
	return org.ValidateDRRuleWithLookups(ctx, rule, nil)
}

// ValidateDRRuleWithLookups validates a D&R rule like ValidateDRRuleWithContext,
// but lets the caller supply the content of the lookups the rule references.
//
// The lookups map is keyed by lookup name (the part after "hive://lookup/");
// each value is the lookup data of that lookup, i.e. a map of indicator to
// metadata, exactly as stored in the "lookup_data" field of a lookup hive
// record. An empty Dict is a valid lookup with no entries. The map is sent to
// the replay service as the "lookups" field of the request and is never
// modified.
//
// Every lookup referenced by the rule that is not present in lookups is
// automatically stubbed with an empty lookup (see ValidateDRRule). A lookup
// supplied here always wins over the stub.
//
// Example:
//
//	rule := lc.Dict{
//	    "detect": lc.Dict{
//	        "event": "DNS_REQUEST",
//	        "op": "lookup",
//	        "path": "event/DOMAIN_NAME",
//	        "resource": "hive://lookup/bad-domains",
//	    },
//	    "respond": lc.List{lc.Dict{"action": "report", "name": "bad-domain"}},
//	}
//	result, err := org.ValidateDRRuleWithLookups(ctx, rule, map[string]lc.Dict{
//	    "bad-domains": {"evil.example.com": lc.Dict{}},
//	})
func (org *Organization) ValidateDRRuleWithLookups(ctx context.Context, rule Dict, lookups map[string]Dict) (*ValidationResponse, error) {
	// Get replay URL from organization
	urls, err := org.GetURLs()
	if err != nil {
		return nil, fmt.Errorf("failed to get organization URLs: %v", err)
	}

	replayURL, ok := urls["replay"]
	if !ok {
		return nil, fmt.Errorf("replay URL not found in organization URLs")
	}

	// Build the request body for D&R validation
	// Use a minimal dummy event to validate the rule structure
	requestBody := map[string]interface{}{
		"oid": org.GetOID(),
		"rule_source": map[string]interface{}{
			"rule_name": "",
			"namespace": "",
			"rule":      rule,
		},
		"event_source": map[string]interface{}{
			"stream": "event",
			"sensor_events": map[string]interface{}{
				"sid":        "",
				"start_time": 0,
				"end_time":   0,
			},
			"events": []interface{}{
				map[string]interface{}{
					"event":   map[string]interface{}{},
					"routing": map[string]interface{}{},
				},
			},
		},
		"trace":       false,
		"limit_event": 0,
		"limit_eval":  0,
		"is_dry_run":  false,
	}

	// The replay service cannot see the organization's lookups, so mock them.
	mocks, err := mockLookupsForRule(rule, lookups)
	if err != nil {
		return nil, err
	}
	if len(mocks) != 0 {
		requestBody["lookups"] = mocks
	}

	// Marshal the request body
	bodyBytes, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request body: %v", err)
	}

	// Build the URL (scheme-aware; see replayQueryURL in query.go).
	url := replayQueryURL(replayURL)

	// Create the HTTP request
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %v", err)
	}

	// Set headers
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("User-Agent", org.client.userAgent())

	// Add authentication
	jwt := org.GetCurrentJWT()
	if jwt != "" {
		httpReq.Header.Set("Authorization", fmt.Sprintf("Bearer %s", jwt))
	}

	// Execute the request
	client := &http.Client{
		Timeout: 30 * time.Second,
	}
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to execute validation request: %v", err)
	}
	defer func() { _ = httpResp.Body.Close() }()

	// Read the response body
	respData, err := org.client.readResponse(httpResp)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	respBody := respData.Bytes()
	decoded, err := org.client.beforeDecode(httpReq.Context(), len(respBody))
	if err != nil {
		return nil, err
	}
	defer decoded()

	// Parse the response
	var response ValidationResponse
	if err := json.Unmarshal(respBody, &response); err != nil {
		// If we can't parse the response, check if it's an HTTP error
		if httpResp.StatusCode != http.StatusOK {
			return &ValidationResponse{
				Error: fmt.Sprintf("validation request failed with status %d: %s", httpResp.StatusCode, string(respBody)),
			}, nil
		}
		return nil, fmt.Errorf("failed to parse validation response: %v", err)
	}

	// Check for errors in the response
	if response.Error != "" {
		return &response, nil
	}

	// Success
	response.Success = true
	return &response, nil
}

// lookupResourcePrefix is the resource scheme a D&R "lookup" operator uses to
// reference a lookup stored in the lookup hive.
const lookupResourcePrefix = "hive://lookup/"

// mockLookupsForRule returns the "lookups" mock to send to the replay service
// for rule: every caller-supplied lookup, plus an empty lookup for each
// "hive://lookup/<name>" resource the rule references that the caller did not
// supply. The result is nil when there is nothing to send. The caller's map is
// not modified.
func mockLookupsForRule(rule Dict, supplied map[string]Dict) (map[string]Dict, error) {
	// Round-trip through JSON so the walk only has to handle the generic JSON
	// types, whatever concrete map/slice types (Dict, List, []Dict, ...) the
	// caller built the rule from. A decoded JSON value cannot be cyclic.
	raw, err := json.Marshal(rule)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal rule: %v", err)
	}
	var generic interface{}
	if err := json.Unmarshal(raw, &generic); err != nil {
		return nil, fmt.Errorf("failed to decode rule: %v", err)
	}

	mocks := make(map[string]Dict, len(supplied))
	for name, data := range supplied {
		if data == nil {
			// A nil Dict would marshal as null instead of an empty lookup.
			data = Dict{}
		}
		mocks[name] = data
	}
	for _, name := range referencedLookups(generic) {
		if _, ok := mocks[name]; !ok {
			mocks[name] = Dict{}
		}
	}
	if len(mocks) == 0 {
		return nil, nil
	}
	return mocks, nil
}

// referencedLookups returns the names of all lookups referenced, at any depth,
// by a "resource" key holding a "hive://lookup/<name>" string in v, which must
// be a value decoded from JSON.
func referencedLookups(v interface{}) []string {
	var names []string
	switch t := v.(type) {
	case map[string]interface{}:
		for k, child := range t {
			if k == "resource" {
				if s, ok := child.(string); ok && strings.HasPrefix(s, lookupResourcePrefix) {
					if name := strings.TrimPrefix(s, lookupResourcePrefix); name != "" {
						names = append(names, name)
					}
					continue
				}
			}
			names = append(names, referencedLookups(child)...)
		}
	case []interface{}:
		for _, child := range t {
			names = append(names, referencedLookups(child)...)
		}
	}
	return names
}

// ValidateUSPMapping validates a USP adapter mapping configuration.
// This method sends the mapping to the API to validate that it can correctly parse input data.
//
// Example:
//
//	req := lc.USPMappingValidationRequest{
//	    Platform: "text",
//	    Mapping: lc.Dict{
//	        "parsing": lc.Dict{
//	            "fmt": "regex",
//	            "re": "(?P<timestamp>\\S+)\\s+(?P<message>.*)",
//	        },
//	    },
//	    TextInput: "2024-01-01T12:00:00Z test message",
//	}
//	result, err := org.ValidateUSPMapping(req)
//	if err != nil {
//	    return err
//	}
//	if len(result.Errors) > 0 {
//	    fmt.Printf("Mapping validation failed: %v\n", result.Errors)
//	}
func (org *Organization) ValidateUSPMapping(req USPMappingValidationRequest) (*USPMappingValidationResponse, error) {
	return org.ValidateUSPMappingWithContext(context.Background(), req)
}

// ValidateUSPMappingWithContext validates a USP adapter mapping with a context for cancellation.
func (org *Organization) ValidateUSPMappingWithContext(ctx context.Context, req USPMappingValidationRequest) (*USPMappingValidationResponse, error) {
	// Marshal the request body
	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request body: %v", err)
	}

	// Build the URL
	url := fmt.Sprintf("%s/%s/usp/validate/%s", rootURL, currentAPIVersion, org.GetOID())

	// Create the HTTP request
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %v", err)
	}

	// Set headers
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("User-Agent", org.client.userAgent())

	// Add authentication
	jwt := org.GetCurrentJWT()
	if jwt != "" {
		httpReq.Header.Set("Authorization", fmt.Sprintf("Bearer %s", jwt))
	}

	// Execute the request
	client := &http.Client{
		Timeout: 30 * time.Second,
	}
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to execute validation request: %v", err)
	}
	defer func() { _ = httpResp.Body.Close() }()

	// Read the response body
	respData, err := org.client.readResponse(httpResp)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	respBody := respData.Bytes()
	decoded, err := org.client.beforeDecode(httpReq.Context(), len(respBody))
	if err != nil {
		return nil, err
	}
	defer decoded()

	// Parse the response
	var response USPMappingValidationResponse
	if err := json.Unmarshal(respBody, &response); err != nil {
		// If we can't parse the response, check if it's an HTTP error
		if httpResp.StatusCode != http.StatusOK {
			return &USPMappingValidationResponse{
				Errors: []string{fmt.Sprintf("validation request failed with status %d: %s", httpResp.StatusCode, string(respBody))},
			}, nil
		}
		return nil, fmt.Errorf("failed to parse validation response: %v", err)
	}

	return &response, nil
}
