package limacharlie

import (
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/stretchr/testify/require"
)

// lcqlTestNow is a fixed "now" with a sub-second part, so relative bounds and
// the rounding of the end are both exercised.
var lcqlTestNow = time.Date(2026, 12, 4, 12, 0, 0, 500_000_000, time.UTC)

func TestParseLCQLTimeRange(t *testing.T) {
	nowSec := lcqlTestNow.Unix()

	ok := func(t *testing.T, query string, wantStart, wantEnd int64, wantRest string) {
		t.Helper()
		tr, err := parseLCQLTimeRange(query, lcqlTestNow)
		require.NoError(t, err)
		require.Equal(t, wantStart, tr.start, "start")
		require.Equal(t, wantEnd, tr.end, "end")
		require.Equal(t, wantRest, tr.rest, "rest")
		// rest is the query's own text from restOffset on, less trailing
		// whitespace, so offsets into it map back by adding restOffset.
		require.Equal(t, wantRest, strings.TrimRightFunc(query[tr.restOffset:], unicode.IsSpace), "rest at restOffset")
	}

	t.Run("relative range ends now, rounded up", func(t *testing.T) {
		ok(t, "-1h | * | * | / exists", nowSec-3600, nowSec+1, "* | * | / exists")
	})
	t.Run("compound relative duration", func(t *testing.T) {
		ok(t, "-1h30m | plat == windows | NEW_PROCESS | / exists", nowSec-5400, nowSec+1, "plat == windows | NEW_PROCESS | / exists")
	})
	t.Run("relative range with an end", func(t *testing.T) {
		// Both bounds are relative to now; the start, an exact second
		// before the half second, rounds down.
		ok(t, "-2h to -1h | * | * | *", nowSec-7200, nowSec-3600+1, "* | * | *")
	})
	t.Run("absolute date and time range", func(t *testing.T) {
		start := time.Date(2025, 12, 1, 10, 0, 0, 0, time.UTC).Unix()
		end := time.Date(2025, 12, 2, 11, 30, 0, 0, time.UTC).Unix()
		ok(t, "2025-12-01 10:00:00 to 2025-12-02 11:30:00 | * | * | *", start, end, "* | * | *")
	})
	t.Run("date-only range, which the service would not strip itself", func(t *testing.T) {
		start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
		end := time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC).Unix()
		ok(t, "2025-01-01 to 2025-01-15 | * | * | event/FILE_PATH ends with '.exe'", start, end, "* | * | event/FILE_PATH ends with '.exe'")
	})
	t.Run("a date with no zone is UTC whatever the local zone", func(t *testing.T) {
		tr, err := parseLCQLTimeRange("2025-06-01 00:00:00 to 2025-06-02 00:00:00 | * | * | *", lcqlTestNow)
		require.NoError(t, err)
		require.Equal(t, time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC).Unix(), tr.start)
	})
	t.Run("a date with an explicit offset keeps it", func(t *testing.T) {
		tr, err := parseLCQLTimeRange("2025-06-01 00:00:00 +0200 to 2025-06-02 00:00:00 +0200 | * | * | *", lcqlTestNow)
		require.NoError(t, err)
		require.Equal(t, time.Date(2025, 5, 31, 22, 0, 0, 0, time.UTC).Unix(), tr.start)
	})
	t.Run("absolute start with no end ends now", func(t *testing.T) {
		ok(t, "2026-12-01 00:00:00 | * | * | *", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix(), nowSec+1, "* | * | *")
	})
	t.Run("a logical OR in the first segment is not the separator", func(t *testing.T) {
		// "||" can only appear in a filter, never in a time range, so a
		// query whose first single bar comes after one still splits there.
		_, err := parseLCQLTimeRange("-1h || x | * | *", lcqlTestNow)
		require.Error(t, err, "the segment before the first single bar is not a time range")
	})
	t.Run("a logical OR later in the query is kept", func(t *testing.T) {
		ok(t, "-1h | * | * | a == 1 || b == 2", nowSec-3600, nowSec+1, "* | * | a == 1 || b == 2")
	})
	t.Run("leading byte order mark and whitespace", func(t *testing.T) {
		ok(t, byteOrderMark+"  -1h | * | * | *", nowSec-3600, nowSec+1, "* | * | *")
	})
	t.Run("whitespace and newlines around the separator", func(t *testing.T) {
		ok(t, "-1h \t|\n\t * | * |\n *  \n", nowSec-3600, nowSec+1, "* | * |\n *")
	})
	t.Run("an end exactly on a second is not rounded", func(t *testing.T) {
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		tr, err := parseLCQLTimeRange("-1m | * | * | *", now)
		require.NoError(t, err)
		require.Equal(t, now.Unix(), tr.end)
	})

	refused := func(t *testing.T, query, wantInError string) {
		t.Helper()
		_, err := parseLCQLTimeRange(query, lcqlTestNow)
		require.Error(t, err)
		require.Contains(t, err.Error(), wantInError)
	}
	t.Run("no separator at all", func(t *testing.T) {
		refused(t, "-1h", "no time range")
	})
	t.Run("a query that starts with its sensor selector", func(t *testing.T) {
		refused(t, "plat == windows | NEW_PROCESS | / exists", "not allowed")
	})
	t.Run("an empty first segment", func(t *testing.T) {
		refused(t, "  | * | * | *", "empty time range")
	})
	t.Run("no space after to", func(t *testing.T) {
		refused(t, "-2h to-1h | * | * | *", "must be followed by a space")
	})
	t.Run("an empty start bound", func(t *testing.T) {
		refused(t, "to -1h | * | * | *", "bound is empty")
	})
	t.Run("a character outside the time grammar", func(t *testing.T) {
		refused(t, "-1h_ | * | * | *", "not allowed")
	})
	t.Run("a day unit, which Go durations and LCQL lack", func(t *testing.T) {
		refused(t, "-7d | * | * | *", "neither a duration")
	})
	t.Run("an end before the start", func(t *testing.T) {
		refused(t, "-1h to -2h | * | * | *", "ends before it starts")
	})
	t.Run("nothing after the range", func(t *testing.T) {
		refused(t, "-1h |   ", "nothing after")
	})
	t.Run("a word containing to splits where the grammar splits", func(t *testing.T) {
		// TimeDef stops at the first "to", so "October" reads as "Oc" to
		// "ber", which is no time. The SDK refuses it as LCQL would rather
		// than reading the date some other way.
		refused(t, "October 1 2025 | * | * | *", "")
	})
}

// FuzzParseLCQLTimeRange checks the invariants of every range that parses: it
// does not end before it starts, it leaves a non-empty rest, and that rest is
// the query after its first segment, so the time range text never reaches the
// Search API.
func FuzzParseLCQLTimeRange(f *testing.F) {
	for _, seed := range []string{
		"-1h | * | * | *",
		"-2h to -1h | * | * | *",
		"2025-01-01 to 2025-01-15 | * | * | x || y",
		"2025-12-01 10:00:00 to 2025-12-02 11:30:00 | * | NEW_PROCESS | / exists",
		byteOrderMark + "-1m|*|*|*",
		"||",
		"to to | a",
		"-9999999999h | * | * | *",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, query string) {
		tr, err := parseLCQLTimeRange(query, lcqlTestNow)
		if err != nil {
			return
		}
		if tr.end < tr.start {
			t.Fatalf("range ends before it starts: %+v for %q", tr, query)
		}
		if tr.rest == "" || tr.rest != strings.TrimSpace(tr.rest) {
			t.Fatalf("rest %q is empty or untrimmed for %q", tr.rest, query)
		}
		if !strings.HasSuffix(strings.TrimSpace(query), tr.rest) {
			t.Fatalf("rest %q is not the tail of %q", tr.rest, query)
		}
	})
}
