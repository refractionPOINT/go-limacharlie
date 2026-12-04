package limacharlie

// Live tests of Organization.Query and QueryAll against a real organization.
//
// They start real, billed searches, so they are opt-in exactly like the Search
// API end-to-end tests in search_e2e_test.go: set LC_SEARCH_E2E=1 plus _OID and
// _KEY. Every query carries a LIMIT and runs under a deadline, so a run stays
// small whatever the organization's volume. The request shapes, cursors and
// error paths are covered without a live organization in
// query_search_test.go.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// liveQueryTimeout bounds each live query, inside the CI test timeout.
const liveQueryTimeout = 5 * time.Minute

// liveQueryOrg returns the live test organization, or skips the test when the
// Search API end-to-end gate is not set.
func liveQueryOrg(t *testing.T) (*Organization, context.Context) {
	t.Helper()
	if os.Getenv(searchE2EGateEnv) == "" {
		t.Skipf("skipping live LCQL query test: it starts billed searches; set %s=1 plus _OID and _KEY to run it", searchE2EGateEnv)
	}
	org := getTestOrgFromEnv(assert.New(t))
	t.Cleanup(org.Close)
	ctx, cancel := context.WithTimeout(context.Background(), liveQueryTimeout)
	t.Cleanup(cancel)
	return org, ctx
}

func TestQuery_Live(t *testing.T) {
	org, ctx := liveQueryOrg(t)

	now := time.Now().UTC()
	for _, tc := range []struct {
		name   string
		query  string
		stream string
	}{
		{"default stream", "-1h | * | * | / exists | LIMIT 20", ""},
		{"event stream, event types", "-1h | * | NEW_PROCESS DNS_REQUEST | / exists | LIMIT 20", "event"},
		{"detect stream alias", "-24h | * | * | / exists | LIMIT 20", "detect"},
		{"audit stream", "-24h | * | * | / exists | LIMIT 20", "audit"},
		{"absolute range", now.Add(-2*time.Hour).Format("2006-01-02 15:04:05") + " to " +
			now.Add(-time.Hour).Format("2006-01-02 15:04:05") + " | * | * | / exists | LIMIT 20", "event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := org.QueryWithContext(ctx, QueryRequest{Query: tc.query, Stream: tc.stream})
			require.NoError(t, err)
			require.NotNil(t, resp)
			require.LessOrEqual(t, len(resp.Results), 20, "LIMIT is honoured")
			require.Empty(t, resp.Cursor, "a whole search has no next page")
			require.NotNil(t, resp.Stats)
			for _, row := range resp.Results {
				require.Contains(t, row, "data")
			}
			t.Logf("%d results, stats %v", len(resp.Results), resp.Stats)
		})
	}
}

func TestQuery_LiveFilterMatches(t *testing.T) {
	org, ctx := liveQueryOrg(t)

	resp, err := org.QueryWithContext(ctx, QueryRequest{
		Query: "-1h | * | NEW_PROCESS | event/PROCESS_ID exists | LIMIT 20",
	})
	require.NoError(t, err)
	for _, row := range resp.Results {
		data, ok := row["data"].(map[string]interface{})
		require.True(t, ok, "row data is an object")
		event, ok := data["event"].(map[string]interface{})
		require.True(t, ok, "row has an event")
		require.Contains(t, event, "PROCESS_ID")
	}
}

func TestQuery_LiveCursorPages(t *testing.T) {
	org, ctx := liveQueryOrg(t)

	resp, err := org.QueryWithContext(ctx, QueryRequest{Query: "-6h | * | * | / exists | LIMIT 50", Cursor: "-"})
	require.NoError(t, err)
	pages := 1
	for resp.Cursor != "" && pages < 3 {
		resp, err = org.QueryWithContext(ctx, QueryRequest{Cursor: resp.Cursor})
		require.NoError(t, err)
		pages++
	}
	t.Logf("fetched %d pages by cursor", pages)
}

func TestQueryAll_Live(t *testing.T) {
	org, ctx := liveQueryOrg(t)

	iter, err := org.QueryAllWithContext(ctx, QueryRequest{Query: "-6h | * | * | / exists | LIMIT 50"})
	require.NoError(t, err)
	defer func() { _ = iter.Close() }()

	total, pages := 0, 0
	for iter.HasMore() && pages < 3 {
		resp, err := iter.Next()
		require.NoError(t, err)
		require.NotNil(t, resp)
		pages++
		total += len(resp.Results)
	}
	require.Greater(t, pages, 0)
	require.LessOrEqual(t, total, 50)
	t.Logf("%d results over %d pages", total, pages)
}

func TestQuery_LiveRejectsUnreadableQuery(t *testing.T) {
	org, ctx := liveQueryOrg(t)

	_, err := org.QueryWithContext(ctx, QueryRequest{Query: "-1h | * | * | this is ( not LCQL"})
	require.Error(t, err, "the Search API rejects a query it cannot parse")

	_, err = org.QueryWithContext(ctx, QueryRequest{Query: "invalid query syntax | | |"})
	require.Error(t, err, "a query with no time range is refused before it is sent")
}
