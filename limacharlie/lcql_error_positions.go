package limacharlie

// Reporting LCQL parse error positions in the caller's query.
//
// ValidateLCQLQuery and the calls built on it send the Search API only what
// follows the query's time range (see lcqlTimeRange), so the positions in a
// parse error the Search API returns count from there. For "-24h | * | ..." a
// mistake at column 38 of what was sent is at column 45 of the caller's query.
// relocateLCQLParseError moves those positions back into the caller's query.

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// lcqlParseErrorPrefix starts every Search API validation error that comes
// from the LCQL parser. The parser's own text follows it.
const lcqlParseErrorPrefix = "failed to transcode query: "

// lcqlParseErrorPosition matches the position the LCQL parser starts each of
// its error lines with: "<line>:<column> (<byte offset>)". The parser joins
// several errors with newlines, each starting with its own position.
var lcqlParseErrorPosition = regexp.MustCompile(`(?m)^(\d+):(\d+) \((\d+)\)`)

// relocateLCQLParseError rewrites the positions in a Search API validation
// error for the query sent in tr.rest so they refer to the caller's query.
//
// Only an LCQL parser error (one starting with lcqlParseErrorPrefix) carries
// positions, and only its positions change: the line and column are worked out
// again from the byte offset, in the caller's query, the way the parser counts
// them. Any other error comes back as it is. A position whose offset is past
// the end of what was sent cannot be from that text and is left as it is.
//
// Parameters:
//   - msg: the error the Search API returned for tr.rest.
//   - query: the query as the caller passed it.
//   - tr: the time range parsed from query, with the rest that was sent.
//
// Returns: msg, with its parser positions moved into query.
func relocateLCQLParseError(msg, query string, tr lcqlTimeRange) string {
	parserText, ok := strings.CutPrefix(msg, lcqlParseErrorPrefix)
	if !ok {
		return msg
	}
	parserText = lcqlParseErrorPosition.ReplaceAllStringFunc(parserText, func(m string) string {
		sub := lcqlParseErrorPosition.FindStringSubmatch(m)
		offset, err := strconv.Atoi(sub[3])
		if err != nil || offset > len(tr.rest) {
			return m
		}
		o := tr.restOffset + offset
		if offset == len(tr.rest) {
			// The end of what was sent is the end of the caller's query: the
			// SDK dropped the caller's trailing whitespace, and parsing the
			// query as given would run out of input after it.
			o = len(query)
		}
		line, col := lcqlPositionAt(query, o)
		return fmt.Sprintf("%d:%d (%d)", line, col, o)
	})
	return lcqlParseErrorPrefix + parserText
}

// lcqlPositionAt returns the line and column the LCQL parser reports for a byte
// offset in s: lines from 1, columns in runes from 1, and a newline itself at
// column 0 of the line it starts. An offset at the end of s is the column after
// the last rune, where the parser reports an unexpected end of input.
func lcqlPositionAt(s string, offset int) (line, col int) {
	line = 1
	i := 0
	for {
		r, w := utf8.DecodeRuneInString(s[i:])
		col++
		if r == '\n' {
			line++
			col = 0
		}
		if i >= offset || w == 0 {
			return line, col
		}
		i += w
	}
}
