package limacharlie

// Reporting LCQL parse error positions in the caller's query.
//
// ValidateLCQLQuery, Query, QueryAll and the calls built on them send the
// Search API only what follows the query's time range (see lcqlTimeRange), so
// the positions in a parse error the Search API returns count from there. For
// "-24h | * | ..." a mistake at column 38 of what was sent is at column 45 of
// the caller's query. relocateLCQLParseError moves those positions back into
// the caller's query, and relocateLCQLSearchError does the same for an error
// returned by a search call.
//
// A caller that adds text in front of a query before handing it to the SDK
// (a default time range, say) has the opposite problem: the positions count
// from the start of its own text. RelocateLCQLErrorToCallerQuery moves them
// back into the query it was given.

import (
	"bytes"
	"encoding/json"
	"errors"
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

// RelocateLCQLErrorToCallerQuery moves the positions in an LCQL parse error
// reported for sent back into query, when sent is query with text added in
// front of it (for example a default time range, "-720h | ", put in front of a
// query that has none). The SDK reports positions in the query it was given,
// so without this every position would be past the caller's text by the added
// length.
//
// Only an LCQL parser error ("failed to transcode query: ..." followed by the
// parser's own text) carries positions, and only its positions change: the
// line and column are worked out again from the byte offset, in query, the way
// the parser counts them. Any other message, a sent that does not end with
// query or adds nothing in front of it, and a position that does not fall in
// the caller's text come back as they are.
//
// Parameters:
//   - msg: the parse error reported for sent, for example
//     ValidationResponse.Error.
//   - query: the query as the caller wrote it.
//   - sent: the query that was validated or run: query with text in front.
//
// Returns: msg, with its parser positions moved into query.
func RelocateLCQLErrorToCallerQuery(msg, query, sent string) string {
	added, ok := strings.CutSuffix(sent, query)
	if !ok || added == "" {
		return msg
	}
	return relocateLCQLPositions(msg, query, func(offset int) (int, bool) {
		if offset < len(added) || offset > len(sent) {
			return 0, false
		}
		return offset - len(added), true
	})
}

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
	return relocateLCQLPositions(msg, query, func(offset int) (int, bool) {
		if offset > len(tr.rest) {
			return 0, false
		}
		if offset == len(tr.rest) {
			// The end of what was sent is the end of the caller's query: the
			// SDK dropped the caller's trailing whitespace, and parsing the
			// query as given would run out of input after it.
			return len(query), true
		}
		return tr.restOffset + offset, true
	})
}

// relocateLCQLPositions rewrites every parser position in an LCQL parser
// error. toCaller maps a byte offset in the text the parser read to the byte
// offset in query; a position it refuses is left as it is. Line and column are
// recomputed in query from the new offset. A message that is not a parser
// error is returned unchanged.
func relocateLCQLPositions(msg, query string, toCaller func(offset int) (int, bool)) string {
	parserText, ok := strings.CutPrefix(msg, lcqlParseErrorPrefix)
	if !ok {
		return msg
	}
	parserText = lcqlParseErrorPosition.ReplaceAllStringFunc(parserText, func(m string) string {
		sub := lcqlParseErrorPosition.FindStringSubmatch(m)
		offset, err := strconv.Atoi(sub[3])
		if err != nil {
			return m
		}
		o, ok := toCaller(offset)
		if !ok || o < 0 || o > len(query) {
			return m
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

// lcqlRelocatedError is an error from a search call whose text has had its
// LCQL parser positions moved into the caller's query. Error is that text;
// Unwrap returns the original error, so errors.As and errors.Is see exactly
// what they saw before (a RESTError keeps its StatusCode).
type lcqlRelocatedError struct {
	msg string
	err error
}

func (e *lcqlRelocatedError) Error() string { return e.msg }

func (e *lcqlRelocatedError) Unwrap() error { return e.err }

// relocateLCQLSearchError moves the parser positions in an error from a
// search started for query, whose text without its time range (tr.rest) is
// what the Search API was sent and counts positions in.
//
// The Search API reports a query it cannot parse in two shapes, and both are
// handled:
//   - an HTTP 400 whose JSON body's "error" is the parser error (POST
//     /v1/search refuses the query at submit, and a poll of a search that was
//     stored before that check answers the same way). The client returns it as
//     a RESTError whose text holds the body as it was sent.
//   - an error field in the body of a 200 (searchReportedError).
//
// The returned error's text is err's with only the positions changed, in the
// body's own JSON encoding where they came from a body. It wraps err, so its
// type and status stay reachable. Any other error, or one whose text could not
// be rewritten in place, is returned as it is.
func relocateLCQLSearchError(err error, query string, tr lcqlTimeRange) error {
	if err == nil {
		return nil
	}
	full := err.Error()

	var reported *searchReportedError
	if errors.As(err, &reported) {
		relocated := relocateLCQLParseError(reported.msg, query, tr)
		if relocated != reported.msg && strings.Count(full, reported.msg) == 1 {
			return &lcqlRelocatedError{msg: strings.Replace(full, reported.msg, relocated, 1), err: err}
		}
		return err
	}

	var restErr RESTError
	if !errors.As(err, &restErr) {
		return err
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(restErr.body), &body) != nil {
		return err
	}
	relocated := relocateLCQLParseError(body.Error, query, tr)
	if relocated == body.Error {
		return err
	}
	// The body is in the error's text as the server encoded it, so the
	// message is replaced in that encoding. Go's encoder escapes HTML
	// characters by default; try both forms.
	for _, escapeHTML := range []bool{true, false} {
		oldEnc, newEnc := jsonString(body.Error, escapeHTML), jsonString(relocated, escapeHTML)
		if strings.Count(full, oldEnc) == 1 {
			return &lcqlRelocatedError{msg: strings.Replace(full, oldEnc, newEnc, 1), err: err}
		}
	}
	return err
}

// jsonString returns s as a JSON string literal, quotes included.
func jsonString(s string, escapeHTML bool) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(escapeHTML)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}
