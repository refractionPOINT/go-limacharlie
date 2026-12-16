package limacharlie

// LCQL queries through the Search API.
//
// Organization.Query and Organization.QueryAll run an LCQL query whose first
// segment is its time range ("-1h | * | * | ..."). They are a convenience over
// the Search API in search.go: the time range is resolved from the query text
// (lcql_time_range.go), the search is submitted to the search host, and its
// pages are returned in the QueryResponse shape this SDK has always used.
//
// Contract, and how it maps onto the Search API:
//
//   - An empty Cursor runs the whole search and returns every result in one
//     QueryResponse. Pages are fetched one after another under the hood, so
//     this holds all results in memory at once; use QueryAll for a large
//     result set.
//   - A Cursor of "-" returns the first page and, when there are more, a
//     Cursor that fetches the next one. QueryAll iterates the same pages.
//   - A Cursor this SDK returned fetches the page it names. It is opaque: it
//     identifies a search on the server and a position in it, and it stops
//     working when the server expires that search.
//   - Results holds the matched rows. Each row carries the event under "data",
//     as before, plus the event's identity under "mtd".
//   - Stats holds the Search API's statistics for the page (see SearchStats for
//     the fields and their JSON names). A whole-search Query reports the last
//     page's.
//   - Partial is set when the results are known to be non-exhaustive.
//   - Stream "detect" is sent as "detection", the Search API's name for it.
//
// Searches are billed by the Search API's rules.
//
// A query fails before anything is sent when its time range cannot be read.
// A query the Search API cannot parse fails with the parser's error, its
// positions ("<line>:<column> (<byte offset>)") counted in the query the
// caller passed, time range included, although the Search API is sent the
// query without it. The error still wraps what the call returned, so
// errors.As finds a RESTError and its StatusCode as before. A page fetched
// from a Cursor alone has no query to count in, so its positions are the
// Search API's.
// A search left unfinished (an abandoned cursor, an iterator not drained) runs
// on server-side until it completes or expires; QueryIterator.Close cancels it.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// QueryRequest contains parameters for an LCQL query.
type QueryRequest struct {
	// Query is the LCQL query, starting with its time range
	// (e.g. "-1h | * | NEW_PROCESS | event/FILE_PATH ends with '.exe'").
	Query string
	// Stream selects the stream to query: "event" (the default), "detect" or
	// "audit".
	Stream string
	// Deprecated: LimitEvent is ignored. The Search API has no limit on events
	// processed; bound the results with LIMIT in the query instead.
	LimitEvent int
	// Deprecated: LimitEval is ignored, for the same reason as LimitEvent.
	LimitEval int
	// Cursor selects what Query returns: "" for every result, "-" for the first
	// page, or a Cursor from a previous QueryResponse for the page it names.
	Cursor string
}

// QueryResponse contains the results of an LCQL query.
type QueryResponse struct {
	// Results are the matched rows: the event under "data" and its identity
	// under "mtd".
	Results []Dict `json:"results"`
	// Cursor fetches the next page, or is empty when there is none.
	Cursor string `json:"cursor"`
	// Stats are the Search API statistics for the page, keyed by the JSON
	// names of SearchStats.
	Stats Dict `json:"stats,omitempty"`
	// Partial is set only when the results are known to be non-exhaustive.
	// A caller that renders results must not drop it silently.
	Partial *SearchPartialInfo `json:"partial,omitempty"`
}

// QueryIterator iterates the pages of an LCQL query. Get one from QueryAll.
type QueryIterator struct {
	org     *Organization
	ctx     context.Context
	search  SearchRequest
	queryID string
	token   string
	hasMore bool
	// query and tr are the caller's query and its parsed time range, when the
	// iterator was started from a query rather than a Cursor; they move the
	// positions in a parse error into query (relocateLCQLSearchError).
	query string
	tr    *lcqlTimeRange
	// restUnread is true once NextLimited stopped inside a page, so where the
	// next one starts is not known.
	restUnread bool
}

// queryCursorPrefix marks a cursor this SDK issued. The rest is the base64url
// encoding of a queryCursor.
const queryCursorPrefix = "lcq1."

// queryCursor is what a cursor carries: the search and the continuation token
// of the page it names.
type queryCursor struct {
	QueryID string `json:"q"`
	Token   string `json:"t"`
}

// encodeQueryCursor packs a search id and a continuation token into a cursor.
func encodeQueryCursor(queryID, token string) (string, error) {
	b, err := json.Marshal(queryCursor{QueryID: queryID, Token: token})
	if err != nil {
		return "", err
	}
	return queryCursorPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// decodeQueryCursor unpacks a cursor from encodeQueryCursor. A cursor from any
// other source, including one the replay service issued to an earlier version
// of this SDK, is refused with an error that says so.
func decodeQueryCursor(cursor string) (queryCursor, error) {
	encoded, ok := strings.CutPrefix(cursor, queryCursorPrefix)
	if !ok {
		return queryCursor{}, fmt.Errorf("invalid query cursor: not one this SDK issued (cursors from before LCQL " +
			"queries moved to the Search API cannot be resumed; start the query again with Cursor \"-\")")
	}
	b, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return queryCursor{}, fmt.Errorf("invalid query cursor: %v", err)
	}
	var c queryCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return queryCursor{}, fmt.Errorf("invalid query cursor: %v", err)
	}
	if c.QueryID == "" || c.Token == "" {
		return queryCursor{}, fmt.Errorf("invalid query cursor: it names no search page")
	}
	return c, nil
}

// lcqlSearchStream maps a stream name to the Search API's. "detect" is what
// outputs, Spout and Replay call the detection stream, and what this call
// accepted before it used the Search API; the Search API calls it
// "detection". Any other value goes to the server as given, so a stream added
// there works without an SDK release.
func lcqlSearchStream(stream string) string {
	if strings.EqualFold(strings.TrimSpace(stream), "detect") {
		return "detection"
	}
	return stream
}

// lcqlSearchRequest builds the Search API request for an LCQL query whose
// first segment is its time range. It also returns that range as parsed, which
// says where the query sent starts in the caller's query.
func lcqlSearchRequest(query, stream string, now time.Time) (SearchRequest, lcqlTimeRange, error) {
	tr, err := parseLCQLTimeRange(query, now)
	if err != nil {
		return SearchRequest{}, lcqlTimeRange{}, err
	}
	req := SearchRequest{
		Query:     tr.rest,
		StartTime: tr.start,
		EndTime:   tr.end,
		Stream:    lcqlSearchStream(stream),
	}
	// A range LCQL can read may still be one the Search API cannot take (a
	// date before 1970, a year far in the future). Refusing it here keeps it
	// an invalid query, reported without a request, on every path.
	if err := req.validate(); err != nil {
		return SearchRequest{}, lcqlTimeRange{}, err
	}
	return req, tr, nil
}

// queryResponseFromPage converts one Search API page into a QueryResponse,
// without its Cursor. Rows are taken from every result item, since only the
// items that carry rows contribute any. Stats come from the "events" item, or
// from the first item when there is none.
func queryResponseFromPage(page *SearchPoll) (*QueryResponse, error) {
	resp := &QueryResponse{Results: []Dict{}, Partial: page.Partial}
	var stats *SearchStats
	for i := range page.Results {
		item := &page.Results[i]
		resp.Results = append(resp.Results, item.Rows...)
		if stats == nil || item.Type == "events" {
			stats = &item.Stats
		}
	}
	if stats != nil {
		d, err := searchStatsDict(*stats)
		if err != nil {
			return nil, err
		}
		resp.Stats = d
	}
	return resp, nil
}

// searchStatsDict returns stats as a Dict keyed by their JSON names.
func searchStatsDict(stats SearchStats) (Dict, error) {
	b, err := json.Marshal(stats)
	if err != nil {
		return nil, fmt.Errorf("failed to encode search stats: %v", err)
	}
	d := Dict{}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("failed to decode search stats: %v", err)
	}
	return d, nil
}

// mergePartial folds one page's Partial into the whole search's: a search is
// partial when any of its pages is, for every reason any page gave, and the
// counts add up. It never modifies page.
func mergePartial(into, page *SearchPartialInfo) *SearchPartialInfo {
	if page == nil {
		return into
	}
	if into == nil {
		merged := *page
		merged.Reasons = append([]string(nil), page.Reasons...)
		return &merged
	}
	for _, r := range page.Reasons {
		found := false
		for _, have := range into.Reasons {
			if have == r {
				found = true
				break
			}
		}
		if !found {
			into.Reasons = append(into.Reasons, r)
		}
	}
	into.BatchFetchErrors += page.BatchFetchErrors
	into.EventsSkippedTooLarge += page.EventsSkippedTooLarge
	into.BatchesAbandonedTooSlow += page.BatchesAbandonedTooSlow
	return into
}

// Query runs an LCQL query through the Search API. See QueryRequest.Cursor for
// what it returns, and the file comment of query.go for the full contract.
//
// Query has no deadline of its own. Use QueryWithContext to bound it.
//
// Example:
//
//	resp, err := org.Query(QueryRequest{
//	    Query:  "-1h | * | * | event/FILE_PATH ends with '.exe'",
//	    Stream: "event",
//	})
func (org *Organization) Query(req QueryRequest) (*QueryResponse, error) {
	return org.QueryWithContext(context.Background(), req)
}

// QueryWithContext is Query with a context for cancellation and deadlines.
func (org *Organization) QueryWithContext(ctx context.Context, req QueryRequest) (*QueryResponse, error) {
	if req.Cursor != "" && req.Cursor != "-" {
		c, err := decodeQueryCursor(req.Cursor)
		if err != nil {
			return nil, err
		}
		resp, _, err := org.fetchQueryPage(ctx, c.QueryID, c.Token)
		return resp, err
	}

	search, tr, err := lcqlSearchRequest(req.Query, req.Stream, time.Now())
	if err != nil {
		return nil, fmt.Errorf("invalid query: %w", err)
	}

	if req.Cursor == "-" {
		queryID, err := org.InitiateSearchWithContext(ctx, search)
		if err != nil {
			return nil, relocateLCQLSearchError(err, req.Query, tr)
		}
		resp, _, err := org.fetchQueryPage(ctx, queryID, "")
		if err != nil {
			// The caller never learns this search's id, so nothing else can
			// cancel it.
			org.cancelSearchBestEffort(ctx, queryID)
			return nil, relocateLCQLSearchError(err, req.Query, tr)
		}
		return resp, nil
	}

	all := &QueryResponse{Results: []Dict{}}
	err = org.ExecuteSearch(ctx, search, SearchExecuteOptions{}, func(page *SearchPoll) (bool, error) {
		resp, err := queryResponseFromPage(page)
		if err != nil {
			return false, err
		}
		all.Results = append(all.Results, resp.Results...)
		if resp.Stats != nil {
			all.Stats = resp.Stats
		}
		all.Partial = mergePartial(all.Partial, resp.Partial)
		return true, nil
	})
	if err != nil {
		return nil, relocateLCQLSearchError(err, req.Query, tr)
	}
	return all, nil
}

// fetchQueryPage fetches one page of a search as a QueryResponse whose Cursor
// names the page after it, and returns that page's continuation token too
// ("" on the last page).
func (org *Organization) fetchQueryPage(ctx context.Context, queryID, token string) (*QueryResponse, string, error) {
	page, err := org.FetchSearchPage(ctx, queryID, token, SearchExecuteOptions{})
	if err != nil {
		return nil, "", err
	}
	resp, err := queryResponseFromPage(page)
	if err != nil {
		return nil, "", err
	}
	next := page.NextToken()
	if next == "" {
		return resp, "", nil
	}
	if resp.Cursor, err = nextQueryCursor(queryID, token, next); err != nil {
		return nil, "", err
	}
	return resp, next, nil
}

// nextQueryCursor returns the cursor for the page next names, after the page
// fetched with token.
func nextQueryCursor(queryID, token, next string) (string, error) {
	if next == token {
		return "", fmt.Errorf("search %s answered with the continuation token it was fetched with; "+
			"stopping rather than fetching the same page again", queryID)
	}
	cursor, err := encodeQueryCursor(queryID, next)
	if err != nil {
		return "", fmt.Errorf("failed to encode query cursor: %v", err)
	}
	return cursor, nil
}

// QueryAll returns an iterator over the pages of an LCQL query. Each Next
// fetches one page. The query's time range is resolved here, so a relative
// range is measured from this call rather than from the first Next.
//
// Example:
//
//	iter, err := org.QueryAll(QueryRequest{
//	    Query: "-1h | * | * | event/FILE_PATH ends with '.exe'",
//	})
//	if err != nil {
//	    return err
//	}
//	defer iter.Close()
//	for iter.HasMore() {
//	    resp, err := iter.Next()
//	    if err != nil {
//	        return err
//	    }
//	    // Process resp.Results...
//	}
func (org *Organization) QueryAll(req QueryRequest) (*QueryIterator, error) {
	return org.QueryAllWithContext(context.Background(), req)
}

// QueryAllWithContext is QueryAll with a context, used for every request the
// iterator makes.
//
// A Cursor from a previous QueryResponse resumes the query at the page it
// names; "" and "-" both start from the first page.
func (org *Organization) QueryAllWithContext(ctx context.Context, req QueryRequest) (*QueryIterator, error) {
	it := &QueryIterator{org: org, ctx: ctx, hasMore: true}
	if req.Cursor != "" && req.Cursor != "-" {
		c, err := decodeQueryCursor(req.Cursor)
		if err != nil {
			return nil, err
		}
		it.queryID, it.token = c.QueryID, c.Token
		return it, nil
	}
	search, tr, err := lcqlSearchRequest(req.Query, req.Stream, time.Now())
	if err != nil {
		return nil, fmt.Errorf("invalid query: %w", err)
	}
	it.search = search
	it.query, it.tr = req.Query, &tr
	return it, nil
}

// Next fetches the next page. It returns nil, nil once there are no more.
// The returned page's Cursor resumes the query after it, through QueryAll or
// Query, even from another process.
func (qi *QueryIterator) Next() (*QueryResponse, error) {
	if !qi.hasMore {
		return nil, nil
	}
	if err := qi.start(); err != nil {
		return nil, err
	}
	resp, next, err := qi.org.fetchQueryPage(qi.ctx, qi.queryID, qi.token)
	if err != nil {
		return nil, qi.relocate(err)
	}
	if next == "" {
		qi.hasMore = false
	}
	qi.token = next
	return resp, nil
}

// start submits the search, the first time it is called.
func (qi *QueryIterator) start() error {
	if qi.restUnread {
		return fmt.Errorf("search %s cannot go on: the last page was too large to read to its end", qi.queryID)
	}
	if qi.queryID != "" {
		return nil
	}
	queryID, err := qi.org.InitiateSearchWithContext(qi.ctx, qi.search)
	if err != nil {
		return qi.relocate(err)
	}
	qi.queryID = queryID
	return nil
}

// relocate moves the parser positions in err into the caller's query, when
// the iterator was started from one.
func (qi *QueryIterator) relocate(err error) error {
	if qi.tr == nil {
		return err
	}
	return relocateLCQLSearchError(err, qi.query, *qi.tr)
}

// HasMore returns true if there are more pages of results to fetch.
func (qi *QueryIterator) HasMore() bool {
	return qi.hasMore
}

// Close stops an iterator that has not reached its last page and cancels its
// search server-side, best effort, so the search stops holding a concurrency
// slot. It is a no-op on an exhausted iterator and safe to call more than
// once. It always returns nil; the error is there to satisfy io.Closer.
func (qi *QueryIterator) Close() error {
	if qi.hasMore && qi.queryID != "" {
		qi.org.cancelSearchBestEffort(qi.ctx, qi.queryID)
	}
	qi.hasMore = false
	return nil
}

// replayQueryURL builds the endpoint URL from a replay host. A bare host is
// resolved to https; a host that already carries an explicit scheme (e.g.
// "http://...") is used as-is, which lets the SDK target an endpoint served
// over a non-default scheme (for example a plain-HTTP endpoint in development
// or testing).
func replayQueryURL(replayURL string) string {
	if strings.Contains(replayURL, "://") {
		return strings.TrimRight(replayURL, "/") + "/"
	}
	return "https://" + replayURL + "/"
}
