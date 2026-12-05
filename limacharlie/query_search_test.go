package limacharlie

// Organization.Query, QueryAll and the LCQL validation calls, run against the
// package's MockServer through the search router from search_test.go.
//
// Every test points the organization's replay host at a tripwire server, so a
// request that still goes to the replay service fails the test instead of
// going unnoticed.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// lcqlTestOrg is a search test org whose replay host fails the test on use,
// and which records the User-Agent of every Search API request.
type lcqlTestOrg struct {
	org *Organization
	sr  *searchRouter

	mu         sync.Mutex
	userAgents []string
}

func newLCQLTestOrg(t *testing.T) *lcqlTestOrg {
	t.Helper()
	ms := NewMockServer(searchTestOID)
	t.Cleanup(ms.Close)

	replay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("an LCQL call reached the replay service: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(replay.Close)
	ms.URLs.Replay = strings.TrimPrefix(replay.URL, "http://")

	sr := newSearchRouter()
	sr.install(ms)
	lo := &lcqlTestOrg{sr: sr}
	inner := ms.CustomHandlers["/v1/search"]
	ms.CustomHandlers["/v1/search"] = func(w http.ResponseWriter, r *http.Request) {
		lo.mu.Lock()
		lo.userAgents = append(lo.userAgents, r.Header.Get("User-Agent"))
		lo.mu.Unlock()
		inner(w, r)
	}

	org, err := ms.NewOrganization()
	require.NoError(t, err)
	lo.org = org
	return lo
}

// submitted decodes the body of the n-th POST.
func (lo *lcqlTestOrg) submitted(t *testing.T, n int) map[string]interface{} {
	t.Helper()
	posts := lo.sr.callsFor(http.MethodPost)
	require.Greater(t, len(posts), n, "expected at least %d submissions", n+1)
	body := map[string]interface{}{}
	require.NoError(t, json.Unmarshal(posts[n].body, &body))
	return body
}

// requireWindow checks a submitted startTime/endTime against an expected window
// measured around the call, allowing for the time the call took.
func requireWindow(t *testing.T, body map[string]interface{}, before, after time.Time, length time.Duration) {
	t.Helper()
	start, err := strconv.ParseInt(body["startTime"].(string), 10, 64)
	require.NoError(t, err)
	end, err := strconv.ParseInt(body["endTime"].(string), 10, 64)
	require.NoError(t, err)
	require.GreaterOrEqual(t, end, before.Unix(), "end is now")
	require.LessOrEqual(t, end, after.Unix()+1, "end is now, rounded up")
	require.GreaterOrEqual(t, start, before.Add(-length).Unix())
	require.LessOrEqual(t, start, after.Add(-length).Unix())
}

func TestQueryRunsWholeSearchThroughSearchAPI(t *testing.T) {
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
	lo.sr.on(http.MethodGet, "/v1/search/q-1",
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[{"data":{"n":1},"mtd":{"id":"e1"}}],"nextToken":"t-2",
			"stats":{"eventsScanned":10}}],"partial":{"reasons":["batch_fetch_error"],"batchFetchErrors":1}}`),
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[{"data":{"n":2}},{"data":{"n":3}}],
			"stats":{"eventsScanned":20,"billedEvents":5}}],"partial":{"reasons":["batch_fetch_error","event_too_large"],"batchFetchErrors":2,"eventsSkippedTooLarge":1}}`),
	)

	before := time.Now()
	resp, err := lo.org.Query(QueryRequest{
		Query:      "-1h | plat == windows | NEW_PROCESS | event/FILE_PATH ends with '.exe' || event/X == 1",
		Stream:     "detect",
		LimitEvent: 100,
	})
	after := time.Now()
	require.NoError(t, err)

	t.Run("every page's rows, in order, with data and mtd", func(t *testing.T) {
		require.Len(t, resp.Results, 3)
		for i, row := range resp.Results {
			require.Equal(t, uint64(i+1), row["data"].(map[string]interface{})["n"])
		}
		require.Equal(t, "e1", resp.Results[0]["mtd"].(map[string]interface{})["id"])
		require.Empty(t, resp.Cursor, "a whole search has no next page")
	})
	t.Run("stats are the last page's, keyed by Search API names", func(t *testing.T) {
		require.Equal(t, uint64(20), resp.Stats["eventsScanned"])
		require.Equal(t, uint64(5), resp.Stats["billedEvents"])
	})
	t.Run("partial merges every page's reasons and counts", func(t *testing.T) {
		require.NotNil(t, resp.Partial)
		require.Equal(t, []string{"batch_fetch_error", "event_too_large"}, resp.Partial.Reasons)
		require.Equal(t, uint64(3), resp.Partial.BatchFetchErrors)
		require.Equal(t, uint64(1), resp.Partial.EventsSkippedTooLarge)
	})
	t.Run("submission carries the query without its range, the range, and the search stream name", func(t *testing.T) {
		body := lo.submitted(t, 0)
		require.Equal(t, "plat == windows | NEW_PROCESS | event/FILE_PATH ends with '.exe' || event/X == 1", body["query"])
		require.Equal(t, "detection", body["stream"])
		require.Equal(t, true, body["paginated"])
		require.Equal(t, "batch", body["mode"])
		require.NotContains(t, body, "limit_event", "the replay-only limits are not sent")
		requireWindow(t, body, before, after, time.Hour)
	})
	t.Run("the SDK's versioned User-Agent", func(t *testing.T) {
		lo.mu.Lock()
		defer lo.mu.Unlock()
		require.NotEmpty(t, lo.userAgents)
		for _, ua := range lo.userAgents {
			require.Equal(t, sdkUserAgent(), ua)
			require.True(t, strings.HasPrefix(ua, "limacharlie-sdk-go/"), ua)
		}
	})
}

func TestQueryFirstPageAndCursor(t *testing.T) {
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
	lo.sr.on(http.MethodGet, "/v1/search/q-1",
		jsonOK(`{"completed":false,"nextPollInMs":1}`),
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[{"data":{"n":1}}],"nextToken":"t-2"}]}`),
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[{"data":{"n":2}}]}]}`),
	)

	first, err := lo.org.Query(QueryRequest{Query: "-10m | * | * | *", Cursor: "-"})
	require.NoError(t, err)
	require.Len(t, first.Results, 1)
	require.True(t, strings.HasPrefix(first.Cursor, queryCursorPrefix), first.Cursor)

	second, err := lo.org.Query(QueryRequest{Cursor: first.Cursor})
	require.NoError(t, err)
	require.Len(t, second.Results, 1)
	require.Empty(t, second.Cursor, "the last page has no cursor")

	require.Len(t, lo.sr.callsFor(http.MethodPost), 1, "a cursor continues the search; it does not submit a new one")
	gets := lo.sr.callsFor(http.MethodGet)
	require.Equal(t, []string{"", "", "t-2"}, []string{gets[0].query.Get("token"), gets[1].query.Get("token"), gets[2].query.Get("token")})
}

func TestQueryRefusesBeforeSending(t *testing.T) {
	t.Run("a query with no readable time range", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		_, err := lo.org.Query(QueryRequest{Query: "plat == windows | NEW_PROCESS | / exists"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid query")
		require.Empty(t, lo.sr.Calls())
	})
	t.Run("a cursor the replay service issued", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		_, err := lo.org.Query(QueryRequest{Cursor: "n1:gs://bucket/2026/12/04/08/53/batch_25.bt.enc"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "cannot be resumed")
		require.Empty(t, lo.sr.Calls())
	})
	t.Run("a cursor that names no page", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		empty, err := encodeQueryCursor("q-1", "")
		require.NoError(t, err)
		for _, cursor := range []string{queryCursorPrefix + "!!!", queryCursorPrefix + "bm90IGpzb24", empty} {
			_, err := lo.org.Query(QueryRequest{Cursor: cursor})
			require.Error(t, err, cursor)
		}
		require.Empty(t, lo.sr.Calls())
	})
}

func TestQueryCursorRoundTrip(t *testing.T) {
	for _, c := range []queryCursor{
		{QueryID: "q-1", Token: "t-2"},
		{QueryID: "6f1c8a2e-0000-4000-8000-000000000000", Token: "lc2:" + strings.Repeat("A/+=", 64)},
		{QueryID: "id with spaces/and?specials", Token: "tok\"en"},
	} {
		encoded, err := encodeQueryCursor(c.QueryID, c.Token)
		require.NoError(t, err)
		require.NotContains(t, encoded, "/", "a cursor is URL and path safe")
		decoded, err := decodeQueryCursor(encoded)
		require.NoError(t, err)
		require.Equal(t, c, decoded)
	}
}

func TestQueryStopsOnRepeatedToken(t *testing.T) {
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
	lo.sr.on(http.MethodGet, "/v1/search/q-1",
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[],"nextToken":"t-2"}]}`),
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[],"nextToken":"t-2"}]}`),
	)
	it, err := lo.org.QueryAll(QueryRequest{Query: "-1h | * | * | *"})
	require.NoError(t, err)
	_, err = it.Next()
	require.NoError(t, err)
	_, err = it.Next()
	require.Error(t, err, "a page that hands back its own token would be fetched forever")
}

func TestQueryAllIterates(t *testing.T) {
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
	lo.sr.on(http.MethodGet, "/v1/search/q-1",
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[{"data":{"n":1}}],"nextToken":"t-2"}]}`),
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[],"nextToken":"t-3"}]}`),
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[{"data":{"n":2}}]}]}`),
	)

	it, err := lo.org.QueryAll(QueryRequest{Query: "-6h | * | * | / exists", Stream: "audit"})
	require.NoError(t, err)
	require.Empty(t, lo.sr.Calls(), "nothing is sent before the first Next")

	rows := 0
	pages := 0
	for it.HasMore() {
		resp, err := it.Next()
		require.NoError(t, err)
		pages++
		rows += len(resp.Results)
	}
	require.Equal(t, 3, pages, "an empty page is not the end of the search")
	require.Equal(t, 2, rows)
	resp, err := it.Next()
	require.NoError(t, err)
	require.Nil(t, resp)
	require.Equal(t, "audit", lo.submitted(t, 0)["stream"])

	require.NoError(t, it.Close())
	require.Empty(t, lo.sr.callsFor(http.MethodDelete), "an exhausted search is not cancelled")
}

func TestQueryAllCloseCancelsUnfinishedSearch(t *testing.T) {
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
	lo.sr.on(http.MethodGet, "/v1/search/q-1",
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[{"data":{}}],"nextToken":"t-2"}]}`))
	lo.sr.on(http.MethodDelete, "/v1/search/q-1", jsonOK(`{}`))

	it, err := lo.org.QueryAll(QueryRequest{Query: "-1h | * | * | *"})
	require.NoError(t, err)
	_, err = it.Next()
	require.NoError(t, err)
	require.NoError(t, it.Close())
	require.NoError(t, it.Close(), "Close is idempotent")
	require.Len(t, lo.sr.callsFor(http.MethodDelete), 1)
	require.False(t, it.HasMore())
}

func TestQueryAllResumesFromCursor(t *testing.T) {
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodGet, "/v1/search/q-9",
		jsonOK(`{"completed":true,"results":[{"type":"events","rows":[{"data":{}}]}]}`))
	cursor, err := encodeQueryCursor("q-9", "t-5")
	require.NoError(t, err)

	it, err := lo.org.QueryAllWithContext(context.Background(), QueryRequest{Cursor: cursor})
	require.NoError(t, err)
	resp, err := it.Next()
	require.NoError(t, err)
	require.Len(t, resp.Results, 1)
	require.False(t, it.HasMore())
	require.Empty(t, lo.sr.callsFor(http.MethodPost), "resuming submits nothing")
	require.Equal(t, "t-5", lo.sr.callsFor(http.MethodGet)[0].query.Get("token"))
}

func TestValidateAndEstimateLCQLQueryThroughSearchAPI(t *testing.T) {
	t.Run("a valid query returns validation and estimate from one call", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		lo.sr.on(http.MethodPost, "/v1/search/validate", jsonOK(`{
			"query":"* | * | *","startTime":1735689600,"endTime":1736899200,
			"stats":{"billedEvents":8000,"freeEvents":2000,"estimatedPrice":{"value":0.08,"currency":"USD cents"}},
			"estimatedPrice":{"value":0.08,"currency":"USD cents"}}`))

		result, err := lo.org.ValidateAndEstimateLCQLQuery("2025-01-01 to 2025-01-15 | * | * | *")
		require.NoError(t, err)
		require.True(t, result.Validation.Success)
		require.Empty(t, result.Validation.Error)
		require.Equal(t, &BillingEstimate{
			BilledEvents:   8000,
			FreeEvents:     2000,
			EstimatedPrice: EstimatedPrice{Price: 0.08, Currency: "USD cents"},
		}, result.BillingEstimate)

		calls := lo.sr.Calls()
		require.Len(t, calls, 1)
		body := map[string]interface{}{}
		require.NoError(t, json.Unmarshal(calls[0].body, &body))
		require.Equal(t, "* | * | *", body["query"], "a date-only range is stripped by the SDK")
		require.Equal(t, "1735689600", body["startTime"])
		require.Equal(t, "1736899200", body["endTime"])
		require.Equal(t, []string{sdkUserAgent()}, lo.userAgents, "the validate call sends the SDK's User-Agent")
	})

	t.Run("a rejected query is a validation error, not a call error", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		lo.sr.on(http.MethodPost, "/v1/search/validate", jsonOK(`{"error":"unexpected token at offset 4"}`))

		result, err := lo.org.ValidateAndEstimateLCQLQuery("-1h | * | ? | *")
		require.NoError(t, err)
		require.False(t, result.Validation.Success)
		require.Equal(t, "unexpected token at offset 4", result.Validation.Error)
		require.Nil(t, result.BillingEstimate)

		v, err := lo.org.ValidateLCQLQuery("-1h | * | ? | *")
		require.NoError(t, err)
		require.Equal(t, "unexpected token at offset 4", v.Error)

		_, err = lo.org.EstimateLCQLQueryBilling("-1h | * | ? | *")
		require.Error(t, err)
		require.Contains(t, err.Error(), "unexpected token at offset 4")
	})

	t.Run("an unreadable time range is reported without a call", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		v, err := lo.org.ValidateLCQLQuery("this is not valid LCQL syntax !!@#$%")
		require.NoError(t, err)
		require.False(t, v.Success)
		require.NotEmpty(t, v.Error)
		require.Empty(t, lo.sr.Calls())
	})

	t.Run("a failed call is an error", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		// Nothing is registered for the validate path: the router answers 404.
		_, err := lo.org.ValidateLCQLQuery("-1h | * | * | *")
		require.Error(t, err)
	})

	t.Run("a valid query with no price still has an estimate", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		lo.sr.on(http.MethodPost, "/v1/search/validate", jsonOK(`{"stats":{"freeEvents":12}}`))
		estimate, err := lo.org.EstimateLCQLQueryBilling("-1h | * | * | *")
		require.NoError(t, err)
		require.Equal(t, &BillingEstimate{FreeEvents: 12}, estimate)
	})
}

func TestQueryFirstPageFailureCancelsSearch(t *testing.T) {
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
	lo.sr.on(http.MethodGet, "/v1/search/q-1", jsonStatus(http.StatusBadRequest, `{"error":"bad page"}`))
	lo.sr.on(http.MethodDelete, "/v1/search/q-1", jsonOK(`{}`))

	_, err := lo.org.Query(QueryRequest{Query: "-1h | * | * | *", Cursor: "-"})
	require.Error(t, err)
	require.Len(t, lo.sr.callsFor(http.MethodDelete), 1, "the caller has no id to cancel the search with, so Query does")
}

func TestQueryRefusesWindowTheSearchAPICannotTake(t *testing.T) {
	const query = "1960-01-01 to 1960-02-01 | * | * | *"

	t.Run("query", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		_, err := lo.org.Query(QueryRequest{Query: query})
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid query")
		require.Empty(t, lo.sr.Calls())
	})
	t.Run("validation reports it as a validation error", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		v, err := lo.org.ValidateLCQLQuery(query)
		require.NoError(t, err)
		require.False(t, v.Success)
		require.Contains(t, v.Error, "negative")
		require.Empty(t, lo.sr.Calls())
	})
}
