package limacharlie

import (
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

const limitTestSID = "22222222-2222-2222-2222-222222222222"

// limitedRecordCalls are the calls that read one page of historic records, with
// the path they request, the field their records are in, and whether they ask for
// them compressed.
var limitedRecordCalls = []struct {
	name, path, field string
	compressed        bool
	call              func(ctx context.Context, org *Organization, cursor string, limits PageLimits) (*LimitedRecords, error)
}{
	{"detections", "/v1/insight/" + testOID + "/detections", "detects", false,
		func(ctx context.Context, org *Organization, cursor string, limits PageLimits) (*LimitedRecords, error) {
			return org.HistoricalDetectionsLimited(ctx, HistoricalDetectionsRequest{Start: 1, End: 2, Cursor: cursor}, limits)
		}},
	{"events", "/v1/insight/" + testOID + "/" + limitTestSID, "events", true,
		func(ctx context.Context, org *Organization, cursor string, limits PageLimits) (*LimitedRecords, error) {
			return org.HistoricEventsLimited(ctx, limitTestSID, HistoricEventsRequest{Start: 1, End: 2, Cursor: cursor}, limits)
		}},
	{"audit logs", "/v1/insight/" + testOID + "/audit", "events", false,
		func(ctx context.Context, org *Organization, cursor string, limits PageLimits) (*LimitedRecords, error) {
			return org.AuditLogsLimited(ctx, GetAuditLogsOptions{Start: 1, End: 2, Cursor: cursor}, limits)
		}},
}

func TestLimitedRecords(t *testing.T) {
	for _, c := range limitedRecordCalls {
		t.Run(c.name, func(t *testing.T) {
			ms, org := setupMock(t)
			cursors, queries := []string{}, []url.Values{}
			records := func(array string) string {
				if c.compressed {
					return `"` + gzipBase64(t, array) + `"`
				}
				return array
			}
			first, second := records(`[{"n":"01"}, {"n":"02"}]`), records(`[{"n":"03"}]`)
			ms.CustomHandlers[c.path] = func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				queries = append(queries, q)
				cursors = append(cursors, q.Get("cursor"))
				if q.Get("cursor") == "-" {
					_, _ = fmt.Fprintf(w, `{"%s":%s,"next_cursor":"c-2","other":{"a":[1]}}`, c.field, first)
					return
				}
				_, _ = fmt.Fprintf(w, `{"next_cursor":"","%s":%s}`, c.field, second)
			}

			page, err := c.call(context.Background(), org, "", PageLimits{})
			require.NoError(t, err)
			require.Equal(t, []string{`{"n":"01"}`, `{"n":"02"}`}, rawRows(page.Records))
			require.False(t, page.Omitted)
			require.Equal(t, "c-2", page.NextCursor)
			page, err = c.call(context.Background(), org, page.NextCursor, PageLimits{})
			require.NoError(t, err)
			require.Equal(t, []string{`{"n":"03"}`}, rawRows(page.Records))
			require.Empty(t, page.NextCursor)
			require.Equal(t, []string{"-", "c-2"}, cursors)
			for _, q := range queries {
				require.Equal(t, "1", q.Get("start"))
				require.Equal(t, "2", q.Get("end"))
				require.Equal(t, c.compressed, q.Get("is_compressed") == "true")
			}

			for name, l := range map[string]struct {
				limits  PageLimits
				records int
				omitted bool
			}{
				"exactly the records there are": {PageLimits{MaxRows: 2, MaxBytes: 20}, 2, false},
				"records":                       {PageLimits{MaxRows: 1}, 1, true},
				"bytes between records":         {PageLimits{MaxBytes: 10}, 1, true},
				"bytes inside a record":         {PageLimits{MaxBytes: 19}, 1, true},
				"the first record is too large": {PageLimits{MaxBytes: 9}, 0, true},
			} {
				page, err := c.call(context.Background(), org, "", l.limits)
				require.NoError(t, err, name)
				require.Len(t, page.Records, l.records, name)
				require.Equal(t, l.omitted, page.Omitted, name)
				if l.omitted {
					require.Empty(t, page.NextCursor, "%s: going on from the next page would skip records", name)
				} else {
					require.Equal(t, "c-2", page.NextCursor, name)
				}
			}

			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err = c.call(ctx, org, "", PageLimits{})
			require.ErrorIs(t, err, context.Canceled)
		})
	}
}

func TestLimitedRecordsRead(t *testing.T) {
	read := func(body string, limits PageLimits) (*LimitedRecords, error) {
		p := &LimitedRecords{}
		return p, p.read(iotest.OneByteReader(strings.NewReader(body)), "events", limits)
	}
	whole := `{"events":[{"a":"b"},{"c":[1,2]}],"next_cursor":"t"}`
	for i := 1; i < len(whole); i++ {
		_, err := read(whole[:i], PageLimits{})
		require.Error(t, err, "a body cut at byte %d read as a complete page: %s", i, whole[:i])
	}
	for _, body := range []string{
		`<html>`, `[]`, whole + `x`, `{"events":[{"a":b}]}`, `{"events":{}}`, `{"events":"H4sI"}`,
		`{"events":[{"a":1} {"a":2}]}`, `{"events":[],"next_cursor":7}`,
	} {
		_, err := read(body, PageLimits{})
		require.Error(t, err, body)
	}
	for _, body := range []string{``, `{}`, `null`, `{"events":null,"next_cursor":null}`, `{"events":[],"next_cursor":""}`} {
		page, err := read(body, PageLimits{})
		require.NoError(t, err, body)
		require.Equal(t, &LimitedRecords{}, page, body)
	}
}

// Compressed records are read as the plain ones are, wherever the body is cut.
func TestLimitedRecordsReadCompressed(t *testing.T) {
	read := func(body string, limits PageLimits) (*LimitedRecords, error) {
		p := &LimitedRecords{}
		return p, p.read(iotest.OneByteReader(strings.NewReader(body)), "events", limits)
	}
	// The number is there to make base64 with a slash in it.
	data := ""
	for i := 0; !strings.Contains(data, "/"); i++ {
		data = gzipBase64(t, fmt.Sprintf(`[{"a":"b"}, {"c":[1,%d]}]`, i))
	}
	whole := `{"events":"` + data + `","next_cursor":"t"}`
	for _, body := range []string{whole, strings.ReplaceAll(whole, "/", `\/`)} {
		page, err := read(body, PageLimits{})
		require.NoError(t, err)
		require.Len(t, page.Records, 2)
		require.Equal(t, `{"a":"b"}`, string(page.Records[0]))
		require.Equal(t, "t", page.NextCursor)
		page, err = read(body, PageLimits{MaxRows: 1})
		require.NoError(t, err)
		require.Len(t, page.Records, 1)
		require.True(t, page.Omitted)
		require.Empty(t, page.NextCursor)
	}
	for i := 1; i < len(whole); i++ {
		_, err := read(whole[:i], PageLimits{})
		require.ErrorIs(t, err, io.ErrUnexpectedEOF, "a body cut at byte %d", i)
	}
	for name, events := range map[string]string{
		"no data": ``, "not base64": `%%%%`, "an escape": `H4\u0073I`,
		"not compressed":   base64.StdEncoding.EncodeToString([]byte(`[{"a":1}]`)),
		"not an array":     gzipBase64(t, `{"a":1}`),
		"two arrays":       gzipBase64(t, `[{"a":1}][{"a":2}]`),
		"cut":              data[:len(data)/8*4],
		"a wrong checksum": data[:len(data)-8] + "AAAAAAA=",
	} {
		_, err := read(`{"events":"`+events+`"}`, PageLimits{})
		require.Error(t, err, name)
	}
	page, err := read(`{"events":"`+gzipBase64(t, `[]`)+`","next_cursor":""}`, PageLimits{})
	require.NoError(t, err)
	require.Equal(t, &LimitedRecords{}, page)
}

// A failed attempt leaves no records behind, and one that cannot be used is
// not repeated.
func TestLimitedRecordsRetry(t *testing.T) {
	ms, org := setupMock(t)
	answers := []string{`{"events":[{"n":1},{"n":`, `{"events":[{"n":2}]}`}
	calls := 0
	ms.CustomHandlers["/v1/insight/"+testOID+"/audit"] = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, answers[calls])
		calls++
	}
	page, err := org.AuditLogsLimited(context.Background(), GetAuditLogsOptions{}, PageLimits{})
	require.NoError(t, err)
	require.Equal(t, []string{`{"n":2}`}, rawRows(page.Records))
	require.Equal(t, 2, calls)

	answers, calls = []string{`{"events":[{"n":b}]}`}, 0
	_, err = org.AuditLogsLimited(context.Background(), GetAuditLogsOptions{}, PageLimits{})
	require.ErrorContains(t, err, "not valid JSON")
	require.Equal(t, 1, calls)
}

// Compressed records that end too early are requested again only when it is the
// body that was cut.
func TestLimitedRecordsRetryCompressed(t *testing.T) {
	data := gzipBase64(t, `[{"n":1},{"n":2}]`)
	whole := fmt.Sprintf(`{"events":%q,"next_cursor":""}`, data)
	for name, tc := range map[string]struct {
		first string
		calls int
	}{
		"the body is cut in the data":         {whole[:len(whole)/2], 2},
		"the body is cut after the data":      {whole[:len(whole)-3], 2},
		"the data is cut":                     {fmt.Sprintf(`{"events":%q}`, data[:len(data)/8*4]), 1},
		"the data is cut before its checksum": {fmt.Sprintf(`{"events":%q}`, data[:len(data)-12]), 1},
		"the data is cut inside a group of 4": {fmt.Sprintf(`{"events":%q}`, data[:len(data)/8*4+2]), 1},
		"the records are cut":                 {fmt.Sprintf(`{"events":%q}`, gzipBase64(t, `[{"n":1},{"n":`)), 1},
	} {
		t.Run(name, func(t *testing.T) {
			ms, org := setupMock(t)
			calls := 0
			ms.CustomHandlers["/v1/insight/"+testOID+"/"+limitTestSID] = func(w http.ResponseWriter, _ *http.Request) {
				body := whole
				if calls == 0 {
					body = tc.first
				}
				calls++
				_, _ = io.WriteString(w, body)
			}
			page, err := org.HistoricEventsLimited(context.Background(), limitTestSID, HistoricEventsRequest{Start: 1, End: 2}, PageLimits{})
			require.Equal(t, tc.calls, calls)
			if tc.calls == 1 {
				require.ErrorContains(t, err, "the compressed records are cut short")
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{`{"n":1}`, `{"n":2}`}, rawRows(page.Records))
		})
	}
}

// A page that does not come in time is requested once: the API would search the
// same data again.
func TestLimitedRecordsTimeout(t *testing.T) {
	require.Greater(t, limitedRecordsTimeout, 50*time.Second, "the API gives up after 50 seconds, and says so")
	for _, c := range limitedRecordCalls {
		cutShort := `{"` + c.field + `":[{"n":1},`
		if c.compressed {
			data := gzipBase64(t, `[{"n":1},{"n":2}]`)
			cutShort = `{"` + c.field + `":"` + data[:len(data)/2]
		}
		for name, begin := range map[string]string{"no answer": "", "an answer that stops halfway": cutShort} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				ms, org := setupMock(t)
				org.client.limitedRecordsTimeout = 200 * time.Millisecond
				var calls atomic.Int32
				ms.CustomHandlers[c.path] = func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if begin != "" {
						_, _ = io.WriteString(w, begin)
						w.(http.Flusher).Flush()
					}
					<-r.Context().Done()
				}
				_, err := c.call(context.Background(), org, "", PageLimits{})
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.Equal(t, int32(1), calls.Load())
			})
		}
	}
}

// A caller that gives a page less time, or leaves, is not kept waiting.
func TestLimitedRecordsCallerStopsFirst(t *testing.T) {
	for _, c := range limitedRecordCalls {
		for name, want := range map[string]error{"a shorter deadline": context.DeadlineExceeded, "a cancelled context": context.Canceled} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				ms, org := setupMock(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var calls atomic.Int32
				ms.CustomHandlers[c.path] = func(_ http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if want == context.Canceled {
						cancel()
					}
					<-r.Context().Done()
				}
				if want == context.DeadlineExceeded {
					var stop context.CancelFunc
					ctx, stop = context.WithTimeout(ctx, 200*time.Millisecond)
					defer stop()
				}
				started := time.Now()
				_, err := c.call(ctx, org, "", PageLimits{})
				require.ErrorIs(t, err, want)
				require.Less(t, time.Since(started), limitedRecordsTimeout/4)
				require.Equal(t, int32(1), calls.Load())
			})
		}
	}
}

// What fails before the time is up is still requested again, also when it is
// another time-out.
func TestLimitedRecordsRetryOtherFailures(t *testing.T) {
	ms, org := setupMock(t)
	org.client.gatewayTimeoutRetryDelay = time.Millisecond
	var dials atomic.Int32
	dialer := &net.Dialer{}
	org.client.httpClient = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, &net.OpError{Op: "dial", Net: network, Err: context.DeadlineExceeded}
		}
		return dialer.DialContext(ctx, network, address)
	}}}
	var calls atomic.Int32
	ms.CustomHandlers["/v1/insight/"+testOID+"/audit"] = func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
		case 2:
			w.WriteHeader(http.StatusGatewayTimeout)
		default:
			_, _ = io.WriteString(w, `{"events":[{"n":1}]}`)
		}
	}
	page, err := org.AuditLogsLimited(context.Background(), GetAuditLogsOptions{}, PageLimits{})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
	require.Equal(t, int32(3), calls.Load())
	require.Greater(t, dials.Load(), int32(1), "the connection that failed was made again")
}

func TestHistoricEventsLimitedRefusesAnOutput(t *testing.T) {
	_, org := setupMock(t)
	_, err := org.HistoricEventsLimited(context.Background(), limitTestSID, HistoricEventsRequest{OutputName: "o"}, PageLimits{})
	require.ErrorContains(t, err, "output")
}

// One page of 200 MB is read in a few MB, whether its size is in records or in
// one record.
func TestLimitedRecordsMemoryIsBounded(t *testing.T) {
	const pageBytes = 200 << 20
	record := `{"detect":{"event":{"FILE_PATH":"C:\\x\\y.exe","n":{"a":1}}},"routing":{"sid":"s","event_time":1}}`
	for _, c := range limitedRecordCalls {
		for name, body := range map[string]struct {
			before, fill, after string
			records             int
		}{
			"small records": {record, `,` + record, ``, (4 << 20) / len(record)},
			"one record":    {`{"data":"`, `0123456789abcdef`, `"}`, 0},
		} {
			t.Run(c.name+", "+name, func(t *testing.T) {
				_, org := setupMock(t)
				fill := []byte(strings.Repeat(body.fill, (1<<20)/len(body.fill)))
				served := atomic.Int64{}
				org.client.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					pr, pw := io.Pipe()
					go func() {
						_, err := io.WriteString(pw, `{"`+c.field+`":`)
						out, done := io.Writer(pw), func() error { return nil }
						if c.compressed {
							_, _ = io.WriteString(pw, `"`)
							b64 := base64.NewEncoder(base64.StdEncoding, pw)
							// Not compressed further, so that the page is as large here.
							z, _ := gzip.NewWriterLevel(b64, gzip.NoCompression)
							out, done = z, func() error {
								if err := errors.Join(z.Close(), b64.Close()); err != nil {
									return err
								}
								_, err := io.WriteString(pw, `"`)
								return err
							}
						}
						if err == nil {
							_, err = io.WriteString(out, `[`+body.before)
						}
						for n := 0; n < pageBytes && err == nil; n += len(fill) {
							_, err = out.Write(fill)
							served.Add(int64(len(fill)))
						}
						if err == nil {
							_, err = io.WriteString(out, body.after+`]`)
						}
						if err == nil {
							err = done()
						}
						if err == nil {
							_, err = io.WriteString(pw, `,"next_cursor":"c-2"}`)
						}
						_ = pw.CloseWithError(err)
					}()
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr, Request: r}, nil
				})}

				var page *LimitedRecords
				var err error
				peak := peakHeapGrowth(func() { page, err = c.call(context.Background(), org, "", PageLimits{MaxBytes: 4 << 20}) })
				require.NoError(t, err)
				require.InDelta(t, body.records, len(page.Records), 1)
				require.True(t, page.Omitted)
				require.Empty(t, page.NextCursor)
				t.Logf("peak heap growth %d MB for a %d MB page", peak>>20, pageBytes>>20)
				require.Less(t, peak, uint64(64<<20))
				require.Less(t, served.Load(), int64(16<<20), "reading stops soon after the limit")
			})
		}
	}
}

// What the limited calls return decodes into what the calls that hold a whole
// page return.
func TestLimitedRecordsMatchWholePages(t *testing.T) {
	ms, org := setupMock(t)
	detect := `{"author":"a","cat":"c","detect":{"event":{"N":18446744073709551615,"F":1.5,"S":"<&>"}},"detect_id":"d","routing":{"sid":"s","event_time":1700000000000,"tags":["x"]},"ts":7,"extra":1}`
	ms.CustomHandlers["/v1/insight/"+testOID+"/detections"] = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"detects":[`+detect+`],"next_cursor":""}`)
	}
	ms.CustomHandlers["/v1/insight/"+testOID+"/audit"] = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"events":[`+detect+`],"next_cursor":""}`)
	}
	ms.CustomHandlers["/v1/insight/"+testOID+"/"+limitTestSID] = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"events":"`+gzipBase64(t, `[`+detect+`]`)+`","next_cursor":""}`)
	}

	whole, err := org.HistoricalDetections(HistoricalDetectionsRequest{})
	require.NoError(t, err)
	page, err := org.HistoricalDetectionsLimited(context.Background(), HistoricalDetectionsRequest{}, PageLimits{})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
	got := Detect{}
	require.NoError(t, json.Unmarshal(page.Records[0], &got))
	require.Equal(t, whole.Detects, []Detect{got})

	logs, err := org.GetAuditLogs(GetAuditLogsOptions{})
	require.NoError(t, err)
	page, err = org.AuditLogsLimited(context.Background(), GetAuditLogsOptions{}, PageLimits{})
	require.NoError(t, err)
	log := Dict{}
	require.NoError(t, json.Unmarshal(page.Records[0], &log))
	require.Equal(t, logs, []Dict{log})

	events, stop, err := org.GetHistoricEvents(limitTestSID, HistoricEventsRequest{})
	require.NoError(t, err)
	defer stop()
	page, err = org.HistoricEventsLimited(context.Background(), limitTestSID, HistoricEventsRequest{}, PageLimits{})
	require.NoError(t, err)
	event := Event{}
	require.NoError(t, json.Unmarshal(page.Records[0], &event))
	require.Equal(t, (<-events).Data, event)
}
