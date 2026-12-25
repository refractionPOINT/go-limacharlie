package limacharlie

// Reading one page of historic records in bounded memory.
//
// HistoricalDetections, GetHistoricEvents and GetAuditLogs hold whole pages:
// the body as received, then every record decoded. Those pages are bounded by
// records, not bytes, and one record can be megabytes, so a page can run to
// hundreds of megabytes and takes many times that once decoded.
//
// The calls here read one page as a stream instead, and keep its records, as
// the JSON received, up to the limits they are given. They stop reading at the
// first record left out.
//
// Records the API compressed (a string: base64 of gzip of a JSON array) are read
// as a stream too.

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
	"time"
)

// limitedRecordsTimeout is how long one page may take. The API searches for up
// to 50 seconds without a match before it gives a page up, with an error that
// says so: the time is above that, for the caller to get that error, or the page.
const limitedRecordsTimeout = 60 * time.Second

// LimitedRecords is one page of historic records, read within limits.
type LimitedRecords struct {
	// Records are the page's first records, each the JSON received.
	Records []json.RawMessage
	// Omitted is true when the page has records past Records, left out for the
	// limits.
	Omitted bool
	// NextCursor fetches the next page. It is empty when there is none, and
	// when Omitted is true: the rest of the page was not read, and no cursor
	// names the records left out.
	NextCursor string
}

// HistoricalDetectionsLimited fetches one page of detections like
// HistoricalDetections, keeping no more of it than limits allow, whatever the
// page's size. Decode a record into a Detect for what HistoricalDetections
// returns.
func (org *Organization) HistoricalDetectionsLimited(ctx context.Context, req HistoricalDetectionsRequest, limits PageLimits) (*LimitedRecords, error) {
	req.Cursor = firstPageCursor(req.Cursor)
	return org.fetchLimitedRecords(ctx, fmt.Sprintf("insight/%s/detections", org.GetOID()), req, "detects", limits)
}

// HistoricEventsLimited fetches one page of a sensor's events between two
// times, keeping no more of it than limits allow, whatever the page's size.
// Unlike GetHistoricEvents it does not go on to the next page: set req.Cursor to
// the NextCursor returned for that. Decode a record into an Event for what
// GetHistoricEvents sends. req.IsCompressed is ignored, and req.OutputName is
// refused: use GetHistoricEvents to send events to an output.
func (org *Organization) HistoricEventsLimited(ctx context.Context, sensorID string, req HistoricEventsRequest, limits PageLimits) (*LimitedRecords, error) {
	if req.OutputName != "" {
		return nil, errors.New("HistoricEventsLimited cannot send events to an output")
	}
	req.Cursor = firstPageCursor(req.Cursor)
	// As GetHistoricEvents does. The API hands a compressed page over as it is,
	// and decodes any other whole.
	req.IsCompressed = true
	return org.fetchLimitedRecords(ctx, fmt.Sprintf("insight/%s/%s", org.GetOID(), sensorID), req, "events", limits)
}

// AuditLogsLimited fetches one page of audit logs, keeping no more of it than
// limits allow, whatever the page's size. Unlike GetAuditLogs it does not go on
// to the next page: set opts.Cursor to the NextCursor returned for that. Decode
// a record into a Dict for what GetAuditLogs returns.
func (org *Organization) AuditLogsLimited(ctx context.Context, opts GetAuditLogsOptions, limits PageLimits) (*LimitedRecords, error) {
	return org.fetchLimitedRecords(ctx, fmt.Sprintf("insight/%s/audit", org.GetOID()), opts.query(firstPageCursor(opts.Cursor)), "events", limits)
}

// firstPageCursor is the cursor to request for cursor, which is empty for the
// first page.
func firstPageCursor(cursor string) string {
	if cursor == "" {
		return "-"
	}
	return cursor
}

// fetchLimitedRecords gets a page whose records are the array field. A page that
// does not come in time is not requested again: the API would search the same data
// once more, for as long.
func (org *Organization) fetchLimitedRecords(ctx context.Context, path string, query any, field string, limits PageLimits) (*LimitedRecords, error) {
	var page LimitedRecords
	timeout := limitedRecordsTimeout
	if org.client.limitedRecordsTimeout > 0 {
		timeout = org.client.limitedRecordsTimeout
	}
	q := makeDefaultRequest(nil).withQueryData(query).withTimeout(timeout).withoutTimeoutRetry()
	q.decodeBody = func(body io.Reader) error {
		// A retried request starts over.
		page = LimitedRecords{}
		return page.read(body, field, limits)
	}
	if err := org.client.reliableRequest(ctx, http.MethodGet, path, q); err != nil {
		return nil, err
	}
	return &page, nil
}

// read decodes a response body, up to the first record left out. An empty body
// leaves the zero value, as it does for every other call.
func (p *LimitedRecords) read(body io.Reader, field string, limits PageLimits) error {
	// No budget: nothing is read past a record that is too large.
	s := newJSONStream(body, 0)
	if _, err := s.next(); err == io.EOF {
		return nil
	}
	recordBytes := 0
	err := s.object(func(key string) error {
		switch key {
		case field:
			if c, err := s.next(); err == nil && c == '"' {
				return s.compressed(func(s *jsonStream) error { return p.records(s, limits, &recordBytes) })
			}
			return p.records(s, limits, &recordBytes)
		case "next_cursor":
			return s.decode(&p.NextCursor, maxSearchFieldBytes)
		}
		return s.skip()
	})
	if err == nil {
		err = s.end()
	}
	if p.Omitted && err == errJSONStreamStopped {
		p.NextCursor = ""
		return nil
	}
	return err
}

// records reads the array of records.
func (p *LimitedRecords) records(s *jsonStream, limits PageLimits, recordBytes *int) error {
	return s.array(func() error { return p.record(s, limits, recordBytes) })
}

// compressed reads a string that holds a compressed JSON document. document must
// read that document from the stream it is given.
func (s *jsonStream) compressed(document func(*jsonStream) error) error {
	s.discard(1) // the opening quote
	text := &jsonStringReader{s: s}
	err := s.decompress(text, document)
	if text.err == io.EOF && errors.Is(err, io.ErrUnexpectedEOF) {
		// The string is whole, so what ends too early is the data in it. The
		// error must not read as that of a body cut on its way, which is
		// requested again.
		return fmt.Errorf("the compressed records are cut short: %v", err)
	}
	return err
}

// decompress is compressed for the text of the string.
func (s *jsonStream) decompress(text *jsonStringReader, document func(*jsonStream) error) error {
	z, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, text))
	if err != nil {
		if text.err != nil && text.err != io.EOF {
			return text.err // the body is cut short, or is not base64
		}
		return fmt.Errorf("cannot decompress the records: %v", err)
	}
	inner := newJSONStream(z, s.budget)
	if err := document(inner); err != nil {
		return err
	}
	// This reads to the end of the compressed data, and so checks its sum.
	if err := inner.end(); err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, text)
	return err
}

// jsonStringReader reads the rest of a JSON string, through its closing quote.
// The only escape it takes is that of a slash: base64 needs no other.
type jsonStringReader struct {
	s   *jsonStream
	err error
}

func (r *jsonStringReader) Read(out []byte) (int, error) {
	if r.err != nil || len(out) == 0 {
		return 0, r.err
	}
	if _, err := r.s.r.Peek(1); err != nil {
		r.err = unexpectedEOF(err)
		return 0, r.err
	}
	chunk, _ := r.s.r.Peek(min(len(out), r.s.r.Buffered())) // buffered, so it cannot fail
	n := bytes.IndexAny(chunk, `"\`)
	if n < 0 {
		n = len(chunk)
	}
	if n > 0 {
		copy(out, chunk[:n])
		r.s.discard(n)
		return n, nil
	}
	if chunk[0] == '"' {
		r.s.discard(1)
		r.err = io.EOF
		return 0, r.err
	}
	escape, err := r.s.r.Peek(2)
	if err != nil {
		r.err = unexpectedEOF(err)
		return 0, r.err
	}
	if escape[1] != '/' {
		r.err = r.s.syntaxError(escape[1], "after a \\ in compressed records")
		return 0, r.err
	}
	r.s.discard(2)
	out[0] = '/'
	return 1, nil
}

// record keeps one record, or stops at it once a limit is reached.
func (p *LimitedRecords) record(s *jsonStream, limits PageLimits, recordBytes *int) error {
	if (limits.MaxRows > 0 && len(p.Records) >= limits.MaxRows) ||
		(limits.MaxBytes > 0 && *recordBytes >= limits.MaxBytes) {
		p.Omitted = true
		return errJSONStreamStopped
	}
	keep := -1
	if limits.MaxBytes > 0 {
		keep = limits.MaxBytes - *recordBytes
	}
	raw, whole, err := s.value(keep)
	if err == errJSONStreamStopped || (err == nil && !whole) {
		p.Omitted = true
		return errJSONStreamStopped
	}
	if err != nil {
		return err
	}
	if !json.Valid(raw) {
		return errors.New("a record is not valid JSON")
	}
	p.Records = append(p.Records, append(json.RawMessage(nil), raw...))
	*recordBytes += len(raw)
	return nil
}
