package limacharlie

import (
	"net/http"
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
