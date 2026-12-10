package limacharlie

// Resolving the time range an LCQL query names in its first segment.
//
// An LCQL query opens with its time range: "-1h | ...", "-2h to -1h | ...",
// "2025-01-01 00:00:00 to 2025-01-02 00:00:00 | ...". The Search API takes the
// range separately, as Unix seconds, and replaces whatever range the query
// text carries with it. Organization.Query, ValidateLCQLQuery and
// EstimateLCQLQueryBilling accept a query in the first form and send it to the
// Search API, so they resolve that segment here first.
//
// The rule is the one the LCQL parser applies, and it is deliberately not a
// looser or stricter one, so a query means the same window either way:
//
//	TimeRange <- start:TimeDef ( _? "to" _ TimeDef )?
//	TimeDef   <- ( !"to" [0-9a-z +-/:,]i )+
//
// Each bound is first tried as a Go duration relative to now (time.Parse
// Duration: "-1h", "-90m", "-1h30m"; LCQL has no day unit, use "-720h"), then
// as a date (github.com/araddon/dateparse, the parser LCQL itself uses). A
// date with no zone is read as UTC, which is how the service reads it. A range
// with no "to" ends now.
//
// Two differences from resolving it server-side remain, both small: a relative
// bound is measured from this machine's clock rather than the server's, and
// the range is rounded to whole seconds (the start down, the end up), the
// resolution the Search API takes.

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/araddon/dateparse"
)

// lcqlTimeRange is a query's time range in Unix seconds, and the query with
// that range removed.
//
// The rest of the query is what goes to the Search API, not the original text.
// The service strips a range only in the two shapes it recognises (a relative
// duration, or "YYYY-MM-DD HH:MM:SS to YYYY-MM-DD HH:MM:SS") and otherwise
// puts its own range in front of the query, so a range LCQL accepts in any
// other shape, such as "2025-01-01 to 2025-01-15", would be left in place as a
// stray segment.
type lcqlTimeRange struct {
	start int64
	end   int64
	rest  string
	// restOffset is the byte offset in the original query where rest starts:
	// past a leading byte order mark, the time range, its "|" and the
	// whitespace after it. rest is the original's bytes from there on, less
	// trailing whitespace, so a byte offset into rest (the query the Search API
	// is sent) is restOffset more in the original.
	restOffset int
}

// parseLCQLTimeRange resolves the time range in the first segment of an LCQL
// query, measuring relative bounds from now.
//
// It returns an error, never a guess, for a query with no first segment, a
// segment the LCQL grammar would not read as a time range, a range that ends
// before it starts, or nothing after the range.
func parseLCQLTimeRange(query string, now time.Time) (lcqlTimeRange, error) {
	segment, rest, ok := lcqlFirstSegment(query)
	if !ok {
		return lcqlTimeRange{}, fmt.Errorf("query has no time range: an LCQL query starts with one, e.g. \"-1h | * | * | ...\"")
	}
	// Where rest starts in query once trimmed: lcqlFirstSegment skipped a
	// byte order mark, then the segment and its "|" come before it.
	restOffset := len(query) - len(strings.TrimPrefix(query, byteOrderMark)) + len(segment) + len("|")
	restOffset += len(rest) - len(strings.TrimLeftFunc(rest, unicode.IsSpace))
	segment = strings.TrimSpace(segment)
	if segment == "" {
		return lcqlTimeRange{}, fmt.Errorf("query has an empty time range segment")
	}

	startText, endText := segment, ""
	hasEnd := false
	if i := strings.Index(segment, "to"); i >= 0 {
		startText, endText, hasEnd = segment[:i], segment[i+len("to"):], true
		// The grammar needs whitespace between "to" and the end bound, so
		// "-2hto-1h" or a date written "2025-10-01to..." is not a range.
		if endText == "" || !isLCQLSpace(endText[0]) {
			return lcqlTimeRange{}, fmt.Errorf("invalid time range %q: \"to\" must be followed by a space", segment)
		}
	}

	start, err := parseLCQLTimeBound(startText, now)
	if err != nil {
		return lcqlTimeRange{}, err
	}
	end := now
	if hasEnd {
		if end, err = parseLCQLTimeBound(endText, now); err != nil {
			return lcqlTimeRange{}, err
		}
	}
	if end.Before(start) {
		return lcqlTimeRange{}, fmt.Errorf("invalid time range %q: it ends before it starts", segment)
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return lcqlTimeRange{}, fmt.Errorf("query has nothing after its time range")
	}
	return lcqlTimeRange{
		start:      start.Unix(),
		end:        ceilUnixSeconds(end),
		rest:       rest,
		restOffset: restOffset,
	}, nil
}

// ceilUnixSeconds returns t in Unix seconds, rounded up, so a range ending
// part-way through a second still covers that second.
func ceilUnixSeconds(t time.Time) int64 {
	sec := t.Unix()
	if t.Nanosecond() > 0 {
		sec++
	}
	return sec
}

// parseLCQLTimeBound reads one bound of a time range the way LCQL's TimeDef
// rule does: a duration relative to now, else a date, read as UTC when it
// names no zone.
func parseLCQLTimeBound(text string, now time.Time) (time.Time, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return time.Time{}, fmt.Errorf("invalid time range: a bound is empty")
	}
	for i := 0; i < len(text); i++ {
		if !isLCQLTimeChar(text[i]) {
			return time.Time{}, fmt.Errorf("invalid time %q: %q is not allowed in an LCQL time", text, text[i])
		}
	}
	if d, err := time.ParseDuration(text); err == nil {
		return now.Add(d), nil
	}
	t, err := dateparse.ParseIn(text, time.UTC)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid time %q: neither a duration (\"-1h\") nor a date (\"2025-01-01 00:00:00\")", text)
	}
	return t, nil
}

// isLCQLTimeChar reports whether c is in TimeDef's character class,
// [0-9a-z +-/:,] case-insensitively. "+-/" there is the range from '+' to
// '/', which is "+,-./".
func isLCQLTimeChar(c byte) bool {
	switch {
	case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		return true
	case c >= '+' && c <= '/', c == ' ', c == ':':
		return true
	}
	return false
}

// isLCQLSpace reports whether c is whitespace in the LCQL grammar's sense.
func isLCQLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// lcqlFirstSegment splits an LCQL query at its first segment separator, a
// single "|", skipping a leading byte order mark. "||" is the logical OR of a
// filter, not a separator, and is stepped over.
func lcqlFirstSegment(query string) (segment string, rest string, ok bool) {
	query = strings.TrimPrefix(query, byteOrderMark)
	for i := 0; i < len(query); i++ {
		if query[i] != '|' {
			continue
		}
		if i+1 < len(query) && query[i+1] == '|' {
			i++
			continue
		}
		return query[:i], query[i+1:], true
	}
	return "", "", false
}

// byteOrderMark is the UTF-8 byte order mark some editors put at the start of
// a file a query is read from.
const byteOrderMark = "\xEF\xBB\xBF"
