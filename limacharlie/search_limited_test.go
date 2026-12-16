package limacharlie

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

// readLimited reads body within limits, one byte at a time so that every value
// crosses a read boundary.
func readLimited(body string, limits PageLimits, maxUnkept int64) (*limitedPoll, error) {
	p := &limitedPoll{}
	err := p.read(iotest.OneByteReader(strings.NewReader(body)), limits, maxUnkept)
	return p, err
}

func rawRows(rows []json.RawMessage) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, string(r))
	}
	return out
}

// A page read without limits says what SearchPoll says about the same body.
func TestLimitedPollMatchesSearchPoll(t *testing.T) {
	bodies := map[string]string{
		"not complete": `{"queryId":"q","completed":false,"nextPollInMs":250,"results":null}`,
		"error":        `{"queryId":"q","error":"it \"failed\" é","completed":true,"nextPollInMs":0,"results":[]}`,
		"rows among other items and fields": `{"queryId":"q","completed":true,"nextPollInMs":0,"results":[
			{"type":"facets","facets":[{"name":"a]}","count":1},{"name":"\"","count":2}],"timeseries":null,"rows":null,"stats":{"x":[1,{"y":"}"}]}},
			{"type":"timeline","facets":null,"timeseries":[{"ts":1,"count":null}],"rows":[]},
			{"type":"events","rows":[{"data":{"s":"a\\\"b{[","n":18446744073709551615,"f":-1.5e-07,"l":[[],{},null,true]}}, {"data":{}}
			,{"mtd":{"id":"e"}}],"nextToken":"t-2"}, {"type":"x","nextToken":""}],
			"partial":{"reasons":["batch_fetch_error","new"],"batchFetchErrors":3},"unknown":[{"a":1}]}`,
		"two items with rows": `{"completed":true,"results":[{"rows":[{"a":1}],"nextToken":"t-1"},{"rows":[{"a":2}],"nextToken":"t-2"}]}`,
		"empty object":        `{}`,
		"trailing space":      " {\"completed\" : true } \n\t",
		"null":                `null`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			want := SearchPoll{}
			require.NoError(t, json.Unmarshal([]byte(body), &want))
			got, err := readLimited(body, PageLimits{}, 1)
			require.NoError(t, err)

			rows := []Dict{}
			for _, raw := range got.page.Rows {
				d := Dict{}
				require.NoError(t, json.Unmarshal(raw, &d))
				rows = append(rows, d)
			}
			wantRows := []Dict{}
			for _, item := range want.Results {
				wantRows = append(wantRows, item.Rows...)
			}
			require.Equal(t, wantRows, rows)
			require.Equal(t, want.NextToken(), got.nextToken)
			require.False(t, got.page.RowsOmitted)
			require.False(t, got.page.RestUnread)
			want.Results = nil
			require.Equal(t, want, got.poll)
		})
	}

	t.Run("an empty body is the zero value", func(t *testing.T) {
		got, err := readLimited("", PageLimits{}, 1)
		require.NoError(t, err)
		require.Equal(t, SearchPoll{}, got.poll)
	})
}

func TestLimitedPollRefusesBrokenBodies(t *testing.T) {
	whole := `{"completed":true,"results":[{"rows":[{"a":"b"},{"c":[1,2]}],"nextToken":"t"}]}`
	for i := 1; i < len(whole); i++ {
		_, err := readLimited(whole[:i], PageLimits{}, 1<<20)
		require.Error(t, err, "a body cut at byte %d read as a complete page: %s", i, whole[:i])
	}
	for _, body := range []string{
		`<html>`, `[]`, `"x"`, whole + `x`, whole + whole,
		`{"completed":true,"results":[{"rows":[{"a":b}]}]}`,
		`{"completed":true,"results":[{"rows":[{"a":1} {"a":2}]}]}`,
		`{"completed":true,"results":[{"rows":[,]}]}`,
		`{"completed":true,"results":[{"rows":{}}]}`,
		`{"completed":true,"results":[{"rows":nil}]}`,
		`{"completed" true}`, `{completed:true}`, `{"completed":"yes"}`,
	} {
		_, err := readLimited(body, PageLimits{}, 1<<20)
		require.Error(t, err, body)
	}
}

func TestLimitedPollLimits(t *testing.T) {
	// Each row is 10 bytes.
	body := `{"completed":true,"results":[{"type":"events","rows":[{"n":"01"}, {"n":"02"},{"n":"03"}],"nextToken":"t-2"}],
		"partial":{"reasons":["batch_fetch_error"]}}`
	cases := []struct {
		name    string
		limits  PageLimits
		rows    int
		omitted bool
	}{
		{"no limits", PageLimits{}, 3, false},
		{"negative limits do not apply", PageLimits{MaxRows: -1, MaxBytes: -1}, 3, false},
		{"rows", PageLimits{MaxRows: 2}, 2, true},
		{"exactly the rows there are", PageLimits{MaxRows: 3}, 3, false},
		{"bytes between rows", PageLimits{MaxBytes: 20}, 2, true},
		{"bytes inside a row", PageLimits{MaxBytes: 29}, 2, true},
		{"exactly the bytes there are", PageLimits{MaxBytes: 30}, 3, false},
		{"the first row is too large", PageLimits{MaxBytes: 9}, 0, true},
		{"the tighter of the two", PageLimits{MaxRows: 2, MaxBytes: 15}, 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := readLimited(body, c.limits, 1<<20)
			require.NoError(t, err)
			require.Equal(t, []string{`{"n":"01"}`, `{"n":"02"}`, `{"n":"03"}`}[:c.rows], rawRows(got.page.Rows))
			require.Equal(t, c.omitted, got.page.RowsOmitted)
			require.False(t, got.page.RestUnread)
			require.Equal(t, "t-2", got.nextToken, "what follows the rows left out is still read")
			require.Equal(t, []string{"batch_fetch_error"}, got.poll.Partial.Reasons)
		})
	}

	t.Run("a small row after one too large is left out too", func(t *testing.T) {
		got, err := readLimited(`{"completed":true,"results":[{"rows":[{"n":1},{"n":"0123456789"},{"n":2}]},{"rows":[{"n":3}]}]}`,
			PageLimits{MaxBytes: 16}, 1<<20)
		require.NoError(t, err)
		require.Equal(t, []string{`{"n":1}`}, rawRows(got.page.Rows), "rows are the page's first ones, with no gap")
		require.True(t, got.page.RowsOmitted)
	})
}

// Past the rows kept, only so much of a page is read.
func TestLimitedPollStopsReading(t *testing.T) {
	head := `{"completed":true,"results":[{"rows":[{"n":1},`
	small := strings.Repeat(`{"n":2},`, 1000) + `{"n":3}`
	large := `{"n":"` + strings.Repeat("x", 8000) + `"}`
	tail := `],"nextToken":"t-2"}],"partial":{"reasons":["r"]}}`

	for name, rest := range map[string]string{"many small rows": small, "one large row": large} {
		for limit, limits := range map[string]PageLimits{"rows": {MaxRows: 1}, "bytes": {MaxBytes: 10}} {
			t.Run(name+", limited by "+limit, func(t *testing.T) {
				r := strings.NewReader(head + rest + tail + strings.Repeat(" ", 1<<20))
				got := &limitedPoll{}
				require.NoError(t, got.read(iotest.OneByteReader(r), limits, 4000))
				require.Equal(t, []string{`{"n":1}`}, rawRows(got.page.Rows))
				require.True(t, got.page.RowsOmitted)
				require.True(t, got.page.RestUnread)
				require.Empty(t, got.nextToken)
				require.Nil(t, got.poll.Partial)
				read := int(r.Size()) - r.Len()
				require.Less(t, read, len(head)+4100)

				whole, err := readLimited(head+rest+tail, limits, 1<<20)
				require.NoError(t, err)
				require.False(t, whole.page.RestUnread)
				require.Equal(t, "t-2", whole.nextToken)
			})
		}
	}

	// The same holds after a page whose rows were all kept, for whatever
	// follows them.
	kept := `{"completed":true,"results":[{"rows":[{"n":1},{"n":2}],"nextToken":"t-2"}`
	for name, rest := range map[string]string{
		"facets after the rows":         `,{"facets":[` + small + `]}]}`,
		"one large field":               `],"unknown":` + large + `}`,
		"white space inside the page":   `,` + strings.Repeat(" ", 8000) + `{}]}`,
		"white space after the page":    `]}` + strings.Repeat("\n", 8000),
		"white space before the tokens": strings.Repeat("\t", 8000) + `]}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := strings.NewReader(kept + rest + strings.Repeat(" ", 1<<20))
			got := &limitedPoll{}
			require.NoError(t, got.read(iotest.OneByteReader(r), PageLimits{MaxBytes: 1 << 10}, 4000))
			require.Equal(t, []string{`{"n":1}`, `{"n":2}`}, rawRows(got.page.Rows))
			require.True(t, got.page.RestUnread)
			require.True(t, got.page.RowsOmitted)
			require.Less(t, int(r.Size())-r.Len(), len(kept)+4100)

			whole, err := readLimited(kept+rest, PageLimits{MaxBytes: 1 << 10}, 1<<20)
			require.NoError(t, err)
			require.False(t, whole.page.RestUnread)
			require.False(t, whole.page.RowsOmitted)
			require.Equal(t, "t-2", whole.nextToken)
		})
	}
	t.Run("a row that is kept never counts", func(t *testing.T) {
		got, err := readLimited(`{"completed":true,"results":[{"rows":[{"n":1},`+large+`,`+large+`]}]}`, PageLimits{MaxBytes: 1 << 20}, 100)
		require.NoError(t, err)
		require.Len(t, got.page.Rows, 3)
		require.False(t, got.page.RestUnread)
	})

	t.Run("not knowing whether the page is complete is an error", func(t *testing.T) {
		_, err := readLimited(`{"results":[{"rows":[{"n":1},`+small+`]}],"completed":false}`, PageLimits{MaxRows: 1}, 100)
		require.ErrorContains(t, err, "complete")
	})
	t.Run("a field other than the rows that is too large is an error", func(t *testing.T) {
		long := strings.Repeat("x", maxSearchFieldBytes+1)
		_, err := readLimited(`{"completed":true,"error":"`+long+`","results":[]}`, PageLimits{MaxRows: 1}, 1<<20)
		require.ErrorContains(t, err, "larger than")
		_, err = readLimited(`{"completed":true,"error":"`+long+`","results":[]}`, PageLimits{MaxRows: 1}, 0)
		require.ErrorContains(t, err, "too large")
	})
}

// FuzzLimitedPollRows checks that any row comes back byte for byte, wherever
// the reads fall, and that the rows around it are found.
func FuzzLimitedPollRows(f *testing.F) {
	f.Add(`{"a":"\\\"}]","b":[{},[]]}`)
	f.Add(`"\u0000\\"`)
	f.Add(`-1.5e+10`)
	f.Add(`null`)
	f.Add(`0`)
	f.Add(`[ "]" , {"}":"{"} ]`)
	f.Fuzz(func(t *testing.T, row string) {
		row = strings.Trim(row, " \t\r\n")
		if !json.Valid([]byte(row)) {
			return
		}
		body := `{"results":[{"facets":[` + row + `],"rows":[` + row + ",\n" + row + `],"nextToken":"t"}],"completed":true}`
		for _, r := range []io.Reader{strings.NewReader(body), iotest.OneByteReader(strings.NewReader(body)), iotest.HalfReader(strings.NewReader(body))} {
			p := &limitedPoll{}
			require.NoError(t, p.read(r, PageLimits{}, 0))
			require.Equal(t, []string{row, row}, rawRows(p.page.Rows))
			require.Equal(t, "t", p.nextToken)
			require.True(t, p.poll.Completed)
		}
		one, err := readLimited(body, PageLimits{MaxBytes: len(row)}, math.MaxInt32)
		require.NoError(t, err)
		require.Equal(t, []string{row}, rawRows(one.page.Rows))
		require.Equal(t, "t", one.nextToken)
	})
}

func TestNextLimitedIterates(t *testing.T) {
	lo := newLCQLTestOrg(t)
	lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
	lo.sr.on(http.MethodGet, "/v1/search/q-1",
		jsonOK(`{"completed":false,"nextPollInMs":1}`),
		jsonOK(`{"completed":true,"results":[{"rows":[{"n":1},{"n":2},{"n":3}],"nextToken":"t-2"}]}`),
		jsonStatus(http.StatusServiceUnavailable, `{"error":"try again"}`),
		jsonOK(`{"completed":true,"results":[{"rows":[{"n":4},{"n":`),
		jsonOK(`{"completed":true,"results":[{"rows":[{"n":4},{"n":5}]}],"partial":{"reasons":["r"]}}`),
	)
	it, err := lo.org.QueryAll(QueryRequest{Query: "-1h | * | * | *"})
	require.NoError(t, err)

	page, err := it.NextLimited(PageLimits{MaxRows: 2})
	require.NoError(t, err)
	require.Equal(t, []string{`{"n":1}`, `{"n":2}`}, rawRows(page.Rows))
	require.True(t, page.RowsOmitted)
	cursor, err := decodeQueryCursor(page.Cursor)
	require.NoError(t, err)
	require.Equal(t, queryCursor{QueryID: "q-1", Token: "t-2"}, cursor)
	require.True(t, it.HasMore())

	page, err = it.NextLimited(PageLimits{MaxRows: 2})
	require.NoError(t, err)
	require.Equal(t, []string{`{"n":4}`, `{"n":5}`}, rawRows(page.Rows), "a failed attempt leaves no rows behind")
	require.False(t, page.RowsOmitted)
	require.Empty(t, page.Cursor)
	require.Equal(t, []string{"r"}, page.Partial.Reasons)
	require.False(t, it.HasMore())
	gets := lo.sr.callsFor(http.MethodGet)
	require.Equal(t, "t-2", gets[len(gets)-1].query.Get("token"))

	page, err = it.NextLimited(PageLimits{})
	require.NoError(t, err)
	require.Nil(t, page)
}

func TestNextLimitedErrors(t *testing.T) {
	// One that cannot be read would be no different the second time, and may
	// have taken a long time to read.
	for name, body := range map[string]string{
		"not JSON":         `<html>`,
		"a broken row":     `{"completed":true,"results":[{"rows":[{"a":b}]}]}`,
		"a huge field":     `{"completed":true,"error":"` + strings.Repeat("x", maxSearchFieldBytes+1) + `"}`,
		"the wrong fields": `{"completed":"yes"}`,
	} {
		t.Run("an unusable page is requested once: "+name, func(t *testing.T) {
			lo := newLCQLTestOrg(t)
			lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
			lo.sr.on(http.MethodGet, "/v1/search/q-1", jsonOK(body))
			it, err := lo.org.QueryAll(QueryRequest{Query: "-1h | * | * | *"})
			require.NoError(t, err)
			_, err = it.NextLimited(PageLimits{})
			require.ErrorContains(t, err, "error reading response")
			require.Len(t, lo.sr.callsFor(http.MethodGet), 1)
		})
	}
	t.Run("a search that failed", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
		lo.sr.on(http.MethodGet, "/v1/search/q-1", jsonOK(`{"completed":true,"error":"boom","results":[]}`))
		it, err := lo.org.QueryAll(QueryRequest{Query: "-1h | * | * | *"})
		require.NoError(t, err)
		_, err = it.NextLimited(PageLimits{})
		require.ErrorContains(t, err, "boom")
	})
	t.Run("the token the page was fetched with", func(t *testing.T) {
		lo := newLCQLTestOrg(t)
		lo.sr.on(http.MethodGet, "/v1/search/q-9", jsonOK(`{"completed":true,"results":[{"rows":[],"nextToken":"t-5"}]}`))
		cursor, err := encodeQueryCursor("q-9", "t-5")
		require.NoError(t, err)
		it, err := lo.org.QueryAll(QueryRequest{Cursor: cursor})
		require.NoError(t, err)
		_, err = it.NextLimited(PageLimits{})
		require.ErrorContains(t, err, "same page again")
	})
}

// One page of 200 MB is read in a few MB, whether its size is in rows, in one
// row or in facets.
func TestNextLimitedMemoryIsBounded(t *testing.T) {
	const pageBytes = 200 << 20
	row := `{"mtd":{"id":"","ts":0,"stream":"event","projection":true},"data":{"count":1,"host":"host-1","u":{"a":1}}}`
	facet := `{"type":"string","name":"event/FILE_PATH","value":"C:\\x\\y.exe","count":12}`
	cases := []struct {
		name               string
		before, fill, tail string
		rows               int
		restUnread         bool
	}{
		{"small rows", `"rows":[` + row, `,` + row, `]`, (4 << 20) / len(row), true},
		{"one row", `"rows":[{"data":"`, `0123456789abcdef`, `"}]`, 0, true},
		{"facets", `"facets":[` + facet, `,` + facet, `],"rows":[` + row + `]`, 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lo := newLCQLTestOrg(t)
			lo.sr.on(http.MethodPost, "/v1/search", jsonOK(`{"queryId":"q-1"}`))
			lo.sr.on(http.MethodDelete, "/v1/search/q-1", jsonOK(`{}`))
			fill := []byte(strings.Repeat(c.fill, (1<<20)/len(c.fill)))
			inner := lo.org.client.httpClient.Transport
			lo.org.client.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/search/q-1") {
					return inner.RoundTrip(r)
				}
				pr, pw := io.Pipe()
				go func() {
					_, err := io.WriteString(pw, `{"queryId":"q-1","completed":true,"results":[{"type":"events",`+c.before)
					for n := 0; n < pageBytes && err == nil; n += len(fill) {
						_, err = pw.Write(fill)
					}
					if err == nil {
						_, err = fmt.Fprint(pw, c.tail+`,"stats":{}}]}`)
					}
					_ = pw.CloseWithError(err)
				}()
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr, Request: r}, nil
			})

			it, err := lo.org.QueryAll(QueryRequest{Query: "-1h | * | * | *"})
			require.NoError(t, err)
			var page *LimitedPage
			peak := peakHeapGrowth(func() { page, err = it.NextLimited(PageLimits{MaxBytes: 4 << 20}) })
			require.NoError(t, err)
			require.InDelta(t, c.rows, len(page.Rows), 1)
			require.Equal(t, c.restUnread, page.RestUnread)
			require.Equal(t, c.restUnread, page.RowsOmitted)
			t.Logf("peak heap growth %d MB for a %d MB page", peak>>20, pageBytes>>20)
			require.Less(t, peak, uint64(128<<20))

			if c.restUnread {
				_, err = it.NextLimited(PageLimits{})
				require.ErrorContains(t, err, "too large")
				_, err = it.Next()
				require.ErrorContains(t, err, "too large")
				require.NoError(t, it.Close())
				require.Len(t, lo.sr.callsFor(http.MethodDelete), 1, "the search is still cancelled")
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// peakHeapGrowth runs f and returns how far the heap, garbage included, rose
// above where it started.
func peakHeapGrowth(f func()) uint64 {
	runtime.GC()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	start := sample[0].Value.Uint64()
	peak := start
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			metrics.Read(sample)
			peak = max(peak, sample[0].Value.Uint64())
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	f()
	close(stop)
	<-done
	return peak - start
}
