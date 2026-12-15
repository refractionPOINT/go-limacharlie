package limacharlie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRelocateLCQLParseError(t *testing.T) {
	relocate := func(t *testing.T, query, msg string) string {
		t.Helper()
		tr, err := parseLCQLTimeRange(query, lcqlTestNow)
		require.NoError(t, err)
		return relocateLCQLParseError(msg, query, tr)
	}

	cases := []struct {
		name  string
		query string
		// sent is the error as the Search API reports it for the query the SDK
		// sends; want is the same error in the caller's query.
		sent string
		want string
	}{
		{
			name:  "relative range",
			query: `-24h | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`,
			sent:  lcqlParseErrorPrefix + `1:38 (37): no match found, expected: "!=", "<", "=="`,
			want:  lcqlParseErrorPrefix + `1:45 (44): no match found, expected: "!=", "<", "=="`,
		},
		{
			name:  "absolute range",
			query: `2025-01-01 to 2025-01-15 | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`,
			sent:  lcqlParseErrorPrefix + `1:38 (37): no match found`,
			want:  lcqlParseErrorPrefix + `1:65 (64): no match found`,
		},
		{
			name: "multi-line query",
			// The sent text starts after the newline and spaces that follow
			// the range, on the caller's line 2.
			query: "-24h |\n  * | NEW_PROCESS\n| event/COMMAND_LINE contians \"x\"",
			sent:  lcqlParseErrorPrefix + "2:22 (37): no match found",
			want:  lcqlParseErrorPrefix + "3:22 (46): no match found",
		},
		{
			name: "multi-byte text before the error",
			// Columns count runes, offsets count bytes: the two characters
			// before the error are six bytes.
			query: "-1h | * | * | event/X == \"日本\" contians",
			sent:  lcqlParseErrorPrefix + "1:25 (28): no match found",
			want:  lcqlParseErrorPrefix + "1:31 (34): no match found",
		},
		{
			name: "byte order mark and leading whitespace",
			// The mark is three bytes and one column, as the parser counts it.
			query: byteOrderMark + `  -24h | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`,
			sent:  lcqlParseErrorPrefix + "1:38 (37): no match found",
			want:  lcqlParseErrorPrefix + "1:48 (49): no match found",
		},
		{
			name:  "every error of several",
			query: `-24h | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`,
			sent:  lcqlParseErrorPrefix + "1:38 (37): no match found\n1:47 (46): rule Filter: no match found",
			want:  lcqlParseErrorPrefix + "1:45 (44): no match found\n1:54 (53): rule Filter: no match found",
		},
		{
			name: "end of input is the end of the caller's query",
			// The SDK sends the query without its trailing whitespace; parsed
			// as given, the input would run out after it, on line 2.
			query: "-1h | * | * | event/X ==  \n",
			sent:  lcqlParseErrorPrefix + "1:19 (18): no match found",
			want:  lcqlParseErrorPrefix + "2:1 (27): no match found",
		},
		{
			name:  "start of the sent text",
			query: "-1h |   ) | * | *",
			sent:  lcqlParseErrorPrefix + "1:1 (0): no match found",
			want:  lcqlParseErrorPrefix + "1:9 (8): no match found",
		},
		{
			name:  "an offset past the sent text is left as it is",
			query: "-1h | * | * | x",
			sent:  lcqlParseErrorPrefix + "1:83 (82): no match found",
			want:  lcqlParseErrorPrefix + "1:83 (82): no match found",
		},
		{
			name:  "a position inside the parser's text is not a position",
			query: `-24h | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`,
			sent:  lcqlParseErrorPrefix + `1:38 (37): expected "1:2 (3)"`,
			want:  lcqlParseErrorPrefix + `1:45 (44): expected "1:2 (3)"`,
		},
		{
			name:  "an error that is not the parser's is left as it is",
			query: "-24h | * | * | *",
			sent:  "1:2 (3) is not a parser error",
			want:  "1:2 (3) is not a parser error",
		},
		{
			name:  "a parser error with no position is left as it is",
			query: "-24h | * | * | *",
			sent:  lcqlParseErrorPrefix + "query is empty",
			want:  lcqlParseErrorPrefix + "query is empty",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, relocate(t, c.query, c.sent))
		})
	}
}

func TestValidateLCQLQueryReportsPositionsInCallersQuery(t *testing.T) {
	const query = `-24h | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`
	const sentErr = lcqlParseErrorPrefix + `1:38 (37): no match found`
	const wantErr = lcqlParseErrorPrefix + `1:45 (44): no match found`

	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search/validate", jsonOK(`{"error":"failed to transcode query: 1:38 (37): no match found"}`))

	result, err := lo.org.ValidateAndEstimateLCQLQuery(query)
	require.NoError(t, err)
	require.False(t, result.Validation.Success)
	require.Equal(t, wantErr, result.Validation.Error)
	require.Equal(t, `* | NEW_PROCESS | event/COMMAND_LINE contians "x"`, lo.submitted(t, 0)["query"],
		"the Search API is sent the query without its time range, so it reports positions in that")

	v, err := lo.org.ValidateLCQLQuery(query)
	require.NoError(t, err)
	require.Equal(t, wantErr, v.Error)

	_, err = lo.org.EstimateLCQLQueryBilling(query)
	require.Error(t, err)
	require.Contains(t, err.Error(), wantErr)
	require.NotContains(t, err.Error(), sentErr)
}

func TestRelocateLCQLErrorToCallerQuery(t *testing.T) {
	const added = "-720h | "
	cases := []struct {
		name  string
		query string
		sent  string
		msg   string
		want  string
	}{
		{
			name:  "default range added",
			query: `* | NEW_PROCESS | event/COMMAND_LINE contians "x"`,
			sent:  added + `* | NEW_PROCESS | event/COMMAND_LINE contians "x"`,
			msg:   lcqlParseErrorPrefix + "1:46 (45): no match found",
			want:  lcqlParseErrorPrefix + "1:38 (37): no match found",
		},
		{
			name:  "later line keeps its column",
			query: "* | NEW_PROCESS\n| event/COMMAND_LINE contians \"x\"",
			sent:  added + "* | NEW_PROCESS\n| event/COMMAND_LINE contians \"x\"",
			msg:   lcqlParseErrorPrefix + "2:22 (45): no match found",
			want:  lcqlParseErrorPrefix + "2:22 (37): no match found",
		},
		{
			name:  "multi-byte text and every error line",
			query: "* | * | event/X == \"日本\" contians",
			sent:  added + "* | * | event/X == \"日本\" contians",
			msg:   lcqlParseErrorPrefix + "1:33 (36): no match found\n1:41 (44): rule Filter: no match found",
			want:  lcqlParseErrorPrefix + "1:25 (28): no match found\n1:33 (36): rule Filter: no match found",
		},
		{
			name:  "end of input",
			query: "* | * | event/X ==  ",
			sent:  added + "* | * | event/X ==  ",
			msg:   lcqlParseErrorPrefix + "1:29 (28): no match found",
			want:  lcqlParseErrorPrefix + "1:21 (20): no match found",
		},
		{
			name:  "the caller's own range: nothing added, nothing moved",
			query: `-24h | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`,
			sent:  `-24h | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`,
			msg:   lcqlParseErrorPrefix + "1:45 (44): no match found",
			want:  lcqlParseErrorPrefix + "1:45 (44): no match found",
		},
		{
			name:  "sent is not the query with text in front",
			query: "* | * | x",
			sent:  added + "* | * | y",
			msg:   lcqlParseErrorPrefix + "1:17 (16): no match found",
			want:  lcqlParseErrorPrefix + "1:17 (16): no match found",
		},
		{
			name:  "an error that is not the parser's",
			query: "* | * | *",
			sent:  added + "* | * | *",
			msg:   "validation error: 1:46 (45) is not a parser error",
			want:  "validation error: 1:46 (45) is not a parser error",
		},
		{
			name:  "a position in the added range is left as it is",
			query: "* | * | *",
			sent:  added + "* | * | *",
			msg:   lcqlParseErrorPrefix + "1:3 (2): no match found",
			want:  lcqlParseErrorPrefix + "1:3 (2): no match found",
		},
		{
			name:  "a position past the sent text is left as it is",
			query: "* | * | *",
			sent:  added + "* | * | *",
			msg:   lcqlParseErrorPrefix + "1:90 (89): no match found",
			want:  lcqlParseErrorPrefix + "1:90 (89): no match found",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, RelocateLCQLErrorToCallerQuery(c.msg, c.query, c.sent))
		})
	}
}

// searchAPIErrorBody is the body the Search API answers a refused request
// with: {"error": msg} written by Go's JSON encoder, HTML escaping and
// trailing newline included.
func searchAPIErrorBody(t *testing.T, msg string) string {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, json.NewEncoder(&b).Encode(map[string]string{"error": msg}))
	return b.String()
}

// The Search API refuses a query it cannot parse at submit with a 400 whose
// error counts positions in the query it was sent: the caller's query without
// its time range. Query and QueryAll report them in the caller's query, keep
// the rest of the error's text, and still return the RESTError and its status.
func TestQueryReportsSubmitParseErrorInCallersQuery(t *testing.T) {
	const query = `-24h | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`
	// Two errors, the parser's quoting and characters Go's encoder escapes
	// (<, >), as the parser reports them for the text sent.
	const sentErr = lcqlParseErrorPrefix + `1:38 (37): no match found, expected: "<", "<=", ">" or [ \t]` + "\n" +
		`1:47 (46): rule Filter: no match found`
	const wantErr = lcqlParseErrorPrefix + `1:45 (44): no match found, expected: "<", "<=", ">" or [ \t]` + "\n" +
		`1:54 (53): rule Filter: no match found`
	wantText := "failed to initiate search: api error: 400 Bad Request: " + searchAPIErrorBody(t, wantErr)

	check := func(t *testing.T, lo *lcqlTestOrg, err error) {
		t.Helper()
		require.Error(t, err)
		require.Equal(t, wantText, err.Error())
		var restErr RESTError
		require.True(t, errors.As(err, &restErr), "the REST error stays reachable")
		require.Equal(t, http.StatusBadRequest, restErr.StatusCode())
		require.Contains(t, restErr.Error(), "1:38 (37)", "the REST error itself is what the server said")
		require.Equal(t, `* | NEW_PROCESS | event/COMMAND_LINE contians "x"`, lo.submitted(t, 0)["query"],
			"the Search API is sent the query without its time range, so it reports positions in that")
		require.Len(t, lo.sr.callsFor(http.MethodPost), 1, "a refused submit is not sent again")
	}
	refusing := func(t *testing.T) *lcqlTestOrg {
		lo := newLCQLTestOrg(t)
		lo.sr.on(http.MethodPost, "/v1/search", jsonStatus(http.StatusBadRequest, searchAPIErrorBody(t, sentErr)))
		return lo
	}

	t.Run("whole search", func(t *testing.T) {
		lo := refusing(t)
		_, err := lo.org.Query(QueryRequest{Query: query})
		check(t, lo, err)
	})
	t.Run("first page", func(t *testing.T) {
		lo := refusing(t)
		_, err := lo.org.QueryWithContext(context.Background(), QueryRequest{Query: query, Cursor: "-"})
		check(t, lo, err)
	})
	t.Run("iterator", func(t *testing.T) {
		lo := refusing(t)
		it, err := lo.org.QueryAll(QueryRequest{Query: query})
		require.NoError(t, err)
		_, err = it.Next()
		check(t, lo, err)
	})
}

// A submit failure reported in the body of a 200 is moved the same way, and
// its text keeps its shape.
func TestQueryReportsSubmitBodyParseErrorInCallersQuery(t *testing.T) {
	const query = `-24h | * | NEW_PROCESS | event/COMMAND_LINE contians "x"`
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search", jsonOK(searchAPIErrorBody(t, lcqlParseErrorPrefix+"1:38 (37): no match found")))

	_, err := lo.org.Query(QueryRequest{Query: query})
	require.EqualError(t, err, "failed to initiate search: "+lcqlParseErrorPrefix+"1:45 (44): no match found")
}

// A search stored before the Search API checked queries at submit fails when
// it is polled, with a 400 counted the same way.
func TestQueryReportsPollParseErrorInCallersQuery(t *testing.T) {
	const query = "-1h |\n  * | NEW_PROCESS | event/X contians \"x\""
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
	lo.sr.on(http.MethodGet, "/v1/search/q-1", jsonStatus(http.StatusBadRequest, searchAPIErrorBody(t, lcqlParseErrorPrefix+"1:30 (29): no match found")))
	lo.sr.on(http.MethodDelete, "/v1/search/q-1", jsonOK(`{}`))

	_, err := lo.org.Query(QueryRequest{Query: query, Cursor: "-"})
	require.Error(t, err)
	require.Contains(t, err.Error(), `failed to transcode query: 2:32 (37): no match found`)
	require.NotContains(t, err.Error(), "1:30 (29)")
}

// Errors that are not the parser's come back exactly as before, and so does a
// page fetched from a cursor alone, which has no query to count in.
func TestQueryLeavesOtherSearchErrorsAsTheyAre(t *testing.T) {
	const query = "-24h | * | * | *"
	t.Run("a refusal that is not a parse error", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		body := searchAPIErrorBody(t, "query over a year not possible: 1:2 (3)")
		lo.sr.on(http.MethodPost, "/v1/search", jsonStatus(http.StatusBadRequest, body))
		_, err := lo.org.Query(QueryRequest{Query: query})
		require.EqualError(t, err, "failed to initiate search: api error: 400 Bad Request: "+body)
		var restErr RESTError
		require.True(t, errors.As(err, &restErr))
		require.Equal(t, http.StatusBadRequest, restErr.StatusCode())
	})
	t.Run("a page fetched from a cursor", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		cursor, err := encodeQueryCursor("q-1", "t-2")
		require.NoError(t, err)
		body := searchAPIErrorBody(t, lcqlParseErrorPrefix+"1:30 (29): no match found")
		lo.sr.on(http.MethodGet, "/v1/search/q-1", jsonStatus(http.StatusBadRequest, body))
		it, err := lo.org.QueryAll(QueryRequest{Cursor: cursor})
		require.NoError(t, err)
		_, err = it.Next()
		require.Error(t, err)
		require.True(t, strings.HasSuffix(err.Error(), body), err.Error())
	})
}
