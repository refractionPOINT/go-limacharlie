package limacharlie

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func gzipBase64(t *testing.T, data string) string {
	t.Helper()
	buf := bytes.Buffer{}
	z := gzip.NewWriter(&buf)
	_, err := io.WriteString(z, data)
	require.NoError(t, err)
	require.NoError(t, z.Close())
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestMaxResponseBytes(t *testing.T) {
	// body is n bytes of JSON.
	body := func(n int) string { return `{"a":"` + strings.Repeat("x", n-len(`{"a":""}`)) + `"}` }
	path := "/v1/usage/" + testOID
	get := func(org *Organization) (Dict, error) {
		out := Dict{}
		return out, org.GenericGETRequest("usage/"+testOID, nil, &out)
	}

	for _, chunked := range []bool{false, true} {
		t.Run(fmt.Sprintf("chunked %v", chunked), func(t *testing.T) {
			ms, org := setupMock(t)
			size, calls := 0, 0
			ms.CustomHandlers[path] = func(w http.ResponseWriter, _ *http.Request) {
				calls++
				if chunked {
					w.(http.Flusher).Flush()
				}
				_, _ = io.WriteString(w, body(size))
			}

			size = 5000
			_, err := get(org)
			require.NoError(t, err, "there is no limit by default")

			org.client.options.MaxResponseBytes = 1000
			size = 1000
			out, err := get(org)
			require.NoError(t, err, "a response of exactly the limit is read")
			require.Len(t, out["a"], 1000-len(`{"a":""}`))

			size, calls = 1001, 0
			_, err = get(org)
			tooLarge := ResponseTooLargeError{}
			require.ErrorAs(t, err, &tooLarge)
			require.Equal(t, int64(1000), tooLarge.Limit)
			require.ErrorContains(t, err, "larger than the limit of 1000 bytes")
			require.Equal(t, 1, calls, "asking again would get the same response")
		})
	}

	t.Run("an error answer is cut, not refused", func(t *testing.T) {
		ms, org := setupMock(t)
		org.client.options.MaxResponseBytes = 1000
		ms.CustomHandlers[path] = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "denied"+strings.Repeat("x", 5000))
		}
		_, err := get(org)
		require.ErrorContains(t, err, "403 Forbidden: denied")
		require.Less(t, len(err.Error()), 1100)
		require.False(t, errors.As(err, &ResponseTooLargeError{}))
	})

	t.Run("a compressed list of sensors counts decompressed", func(t *testing.T) {
		ms, org := setupMock(t)
		sensors := `[{"sid":"` + limitTestSID + `","hostname":"` + strings.Repeat("h", 5000) + `"}]`
		page, err := json.Marshal(rawSensorListPage{Sensors: gzipBase64(t, sensors)})
		require.NoError(t, err)
		ms.CustomHandlers["/v1/sensors/"+testOID] = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(page) }

		got, err := org.ListSensors()
		require.NoError(t, err)
		require.Len(t, got, 1)
		org.client.options.MaxResponseBytes = int64(len(sensors))
		got, err = org.ListSensors()
		require.NoError(t, err)
		require.Len(t, got, 1)
		org.client.options.MaxResponseBytes--
		_, err = org.ListSensors()
		require.ErrorAs(t, err, &ResponseTooLargeError{})
	})

	t.Run("an answer nobody asked for is not refused", func(t *testing.T) {
		ms, org := setupMock(t)
		org.client.options.MaxResponseBytes = 1000
		ms.CustomHandlers[path] = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body(5000)) }
		require.NoError(t, org.client.reliableRequest(context.Background(), http.MethodPost, "usage/"+testOID, makeDefaultRequest(nil)))
	})

	t.Run("pages read as a stream are not limited", func(t *testing.T) {
		ms, org := setupMock(t)
		org.client.options.MaxResponseBytes = 1000
		ms.CustomHandlers["/v1/insight/"+testOID+"/audit"] = func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"events":[`+body(5000)+`]}`)
		}
		page, err := org.AuditLogsLimited(context.Background(), GetAuditLogsOptions{}, PageLimits{MaxBytes: 1 << 20})
		require.NoError(t, err)
		require.Len(t, page.Records, 1)
	})
}

func TestBeforeDecode(t *testing.T) {
	ms, org := setupMock(t)
	calls := 0
	ms.CustomHandlers["/v1/usage/"+testOID] = func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = io.WriteString(w, `{"a":1}`)
	}
	get := func() (Dict, error) {
		out := Dict{}
		return out, org.GenericGETRequest("usage/"+testOID, nil, &out)
	}

	sizes, done := []int{}, 0
	org.client.options.BeforeDecode = func(_ context.Context, n int) (func(), error) {
		sizes = append(sizes, n)
		return func() { done++ }, nil
	}
	out, err := get()
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, []int{len(`{"a":1}`)}, sizes)
	require.Equal(t, 1, done)

	org.client.options.BeforeDecode = func(context.Context, int) (func(), error) { return nil, nil }
	_, err = get()
	require.NoError(t, err, "done is optional")

	calls = 0
	full := errors.New("no room")
	org.client.options.BeforeDecode = func(context.Context, int) (func(), error) { return nil, full }
	_, err = get()
	require.ErrorIs(t, err, full)
	require.Equal(t, 1, calls, "the request is not repeated")
}

// The calls that do not go through the shared request code honor both limits too.
func TestLimitsOnOtherCalls(t *testing.T) {
	sensors, err := json.Marshal(rawSensorListPage{Sensors: gzipBase64(t, `[{"sid":"`+limitTestSID+`"}]`)})
	require.NoError(t, err)
	ms, listOrg := setupMock(t)
	ms.CustomHandlers["/v1/sensors/"+testOID] = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(sensors) }
	replayOrg, _ := newReplayCaptureOrg(t)
	rule := Dict{"detect": Dict{"op": "exists", "path": "/"}, "respond": List{}}

	for name, c := range map[string]struct {
		org  *Organization
		call func() error
		// decodes is how many times one call decodes a body.
		decodes int
	}{
		"list sensors": {listOrg, func() error { _, err := listOrg.ListSensors(); return err }, 2},
		"replay": {replayOrg, func() error {
			_, err := replayOrg.ReplayDRRule(ReplayDRRuleRequest{Rule: rule, Events: []Dict{{}}})
			return err
		}, 1},
		"validate": {replayOrg, func() error { _, err := replayOrg.ValidateDRRule(rule); return err }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			decoded, done := 0, 0
			c.org.client.options.BeforeDecode = func(context.Context, int) (func(), error) {
				decoded++
				return func() { done++ }, nil
			}
			require.NoError(t, c.call())
			require.Equal(t, c.decodes, decoded)
			require.Equal(t, c.decodes, done)

			full := errors.New("no room")
			for at := 1; at <= c.decodes; at++ {
				decoded = 0
				c.org.client.options.BeforeDecode = func(context.Context, int) (func(), error) {
					if decoded++; decoded == at {
						return nil, full
					}
					return nil, nil
				}
				require.ErrorIs(t, c.call(), full)
			}
			c.org.client.options.BeforeDecode = nil
			c.org.client.options.MaxResponseBytes = 1
			require.ErrorAs(t, c.call(), &ResponseTooLargeError{})
			c.org.client.options.MaxResponseBytes = 0
		})
	}
}

// The limits are the program's, so they hold when a loader brings the
// credentials.
func TestResponseLimitsSurviveLoader(t *testing.T) {
	called := false
	c, err := NewClientFromLoader(ClientOptions{
		MaxResponseBytes: 7,
		BeforeDecode: func(context.Context, int) (func(), error) {
			called = true
			return nil, nil
		},
	}, &LCLoggerEmpty{}, &staticLoader{ClientOptions{OID: testOID, JWT: "mock-jwt-token"}})
	require.NoError(t, err)
	require.Equal(t, int64(7), c.options.MaxResponseBytes)
	_, err = c.beforeDecode(context.Background(), 1)
	require.NoError(t, err)
	require.True(t, called)
}

type staticLoader struct{ opt ClientOptions }

func (l *staticLoader) Load(ClientOptions) (ClientOptions, error) { return l.opt, nil }

// An events page without compressed events used to end the whole program: the
// pager closed a decompressor it never had.
func TestHistoricEventsUnreadablePage(t *testing.T) {
	ms, org := setupMock(t)
	for name, events := range map[string]string{"none": "", "not compressed": base64.StdEncoding.EncodeToString([]byte("[]"))} {
		t.Run(name, func(t *testing.T) {
			ms.CustomHandlers["/v1/insight/"+testOID+"/"+limitTestSID] = func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"events":%q,"next_cursor":""}`, events)
			}
			ch, stop, err := org.GetHistoricEvents(limitTestSID, HistoricEventsRequest{Start: 1, End: 2})
			require.NoError(t, err)
			defer stop()
			got := []IteratedEvent{}
			timeout := time.After(10 * time.Second)
			for open := true; open; {
				select {
				case e, ok := <-ch:
					if open = ok; ok {
						got = append(got, e)
					}
				case <-timeout:
					t.Fatal("the events channel was not closed")
				}
			}
			require.Len(t, got, 1)
			require.Contains(t, got[0].Error, "cannot decompress the events")
		})
	}
}

func TestPayloadReader(t *testing.T) {
	ms, org := setupMock(t)
	status := http.StatusOK
	ms.CustomHandlers["/v1/payload/"+testOID+"/p"] = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"get_url":%q}`, ms.Server.URL+"/download")
	}
	ms.CustomHandlers["/download"] = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "content")
	}
	r, err := org.PayloadReader(context.Background(), "p")
	require.NoError(t, err)
	data, err := io.ReadAll(r)
	require.NoError(t, err)
	require.NoError(t, r.Close())
	require.Equal(t, "content", string(data))
	data, err = org.Payload("p")
	require.NoError(t, err)
	require.Equal(t, "content", string(data))

	status = http.StatusNotFound
	_, err = org.PayloadReader(context.Background(), "p")
	require.ErrorContains(t, err, "404")

	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	_, err = org.PayloadReader(ctx, "p")
	require.ErrorIs(t, err, context.DeadlineExceeded)
}
