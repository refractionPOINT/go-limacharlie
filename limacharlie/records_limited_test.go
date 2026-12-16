package limacharlie

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
)

const limitTestSID = "22222222-2222-2222-2222-222222222222"

// limitedRecordCalls are the calls that read one page of historic records, with
// the path they request and the field their records are in.
var limitedRecordCalls = []struct {
	name, path, field string
	call              func(ctx context.Context, org *Organization, cursor string, limits PageLimits) (*LimitedRecords, error)
}{
	{"detections", "/v1/insight/" + testOID + "/detections", "detects",
		func(ctx context.Context, org *Organization, cursor string, limits PageLimits) (*LimitedRecords, error) {
			return org.HistoricalDetectionsLimited(ctx, HistoricalDetectionsRequest{Start: 1, End: 2, Cursor: cursor}, limits)
		}},
	{"events", "/v1/insight/" + testOID + "/" + limitTestSID, "events",
		func(ctx context.Context, org *Organization, cursor string, limits PageLimits) (*LimitedRecords, error) {
			return org.HistoricEventsLimited(ctx, limitTestSID, HistoricEventsRequest{Start: 1, End: 2, Cursor: cursor, IsCompressed: true}, limits)
		}},
	{"audit logs", "/v1/insight/" + testOID + "/audit", "events",
		func(ctx context.Context, org *Organization, cursor string, limits PageLimits) (*LimitedRecords, error) {
			return org.AuditLogsLimited(ctx, GetAuditLogsOptions{Start: 1, End: 2, Cursor: cursor}, limits)
		}},
}

func TestLimitedRecords(t *testing.T) {
	for _, c := range limitedRecordCalls {
		t.Run(c.name, func(t *testing.T) {
			ms, org := setupMock(t)
			cursors := []string{}
			ms.CustomHandlers[c.path] = func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				require.Equal(t, "1", q.Get("start"))
				require.Equal(t, "2", q.Get("end"))
				require.NotEqual(t, "true", q.Get("is_compressed"))
				cursors = append(cursors, q.Get("cursor"))
				if q.Get("cursor") == "-" {
					_, _ = fmt.Fprintf(w, `{"%s":[{"n":"01"}, {"n":"02"}],"next_cursor":"c-2","other":{"a":[1]}}`, c.field)
					return
				}
				_, _ = fmt.Fprintf(w, `{"next_cursor":"","%s":[{"n":"03"}]}`, c.field)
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
				org.client.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					pr, pw := io.Pipe()
					go func() {
						_, err := io.WriteString(pw, `{"`+c.field+`":[`+body.before)
						for n := 0; n < pageBytes && err == nil; n += len(fill) {
							_, err = pw.Write(fill)
						}
						if err == nil {
							_, err = io.WriteString(pw, body.after+`],"next_cursor":"c-2"}`)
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
}
