package limacharlie

// Reading one page of search results in bounded memory.
//
// FetchSearchPage, Query and QueryIterator.Next hold a whole page: its body as
// received, then every row decoded. The Search API bounds a page by rows, not
// bytes, and does not page an aggregation at all, so a page can run to
// hundreds of megabytes, and decoded it takes 6 to 18 times that.
//
// QueryIterator.NextLimited reads the page as a stream instead. It keeps rows,
// as the JSON received, up to the limits it is given. It never holds facets,
// timelines or statistics. Rows past the limits are read and dropped, because
// what follows them says whether the page is partial and where the next page
// starts. That reading stops too, maxUnkeptPageBytes past the last row kept.
// What comes before the first row (facets, for one) is read to its end, in
// time that depends on its size but in no more memory.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

const (
	// maxUnkeptPageBytes is how much of a page is read past the last row kept.
	// It is enough to reach the end of any ordinary page, and stops a huge one
	// from costing the time and processor to read all of it.
	maxUnkeptPageBytes = 64 << 20

	// maxSearchFieldBytes bounds each field of a page other than its rows that
	// is kept: the query id, the error, the partial block, a token.
	maxSearchFieldBytes = 1 << 20
)

// PageLimits bounds what QueryIterator.NextLimited keeps of one page. A limit
// that is not positive does not apply.
type PageLimits struct {
	// MaxRows is the most rows kept.
	MaxRows int
	// MaxBytes is the most bytes of rows kept, counted as received. The first
	// row that would pass it is left out with every row after it, even when it
	// is the page's first row.
	MaxBytes int
}

// LimitedPage is one page of an LCQL query, read by QueryIterator.NextLimited.
type LimitedPage struct {
	// Rows are the page's first rows, each the JSON received. Decode one into a
	// Dict for what QueryResponse.Results holds.
	Rows []json.RawMessage
	// RowsOmitted is true when the page has rows past Rows, left out for the
	// limits.
	RowsOmitted bool
	// RestUnread is true when so much followed the rows kept that the end of
	// the page was not read. Partial and Cursor are then unknown, and the
	// iterator cannot go past this page. It implies RowsOmitted, although what
	// was not read may hold no rows.
	RestUnread bool
	// Cursor fetches the next page, or is empty when there is none. Rows this
	// page left out are not on the next one.
	Cursor string
	// Partial is set only when the results are known to be non-exhaustive.
	// A caller that renders results must not drop it silently.
	Partial *SearchPartialInfo
}

// NextLimited fetches the next page like Next, keeping no more of it than
// limits allow, whatever the page's size. Use it where memory matters more than
// having every row. It returns nil, nil once there are no more pages.
//
// A page with RowsOmitted is cut short: calling NextLimited again goes on with
// the page after it, not with the rows left out. After a page with RestUnread
// there is nothing to go on from, and the next call returns an error. Close
// still cancels the search.
func (qi *QueryIterator) NextLimited(limits PageLimits) (*LimitedPage, error) {
	if !qi.hasMore {
		return nil, nil
	}
	if err := qi.start(); err != nil {
		return nil, err
	}
	page, next, err := qi.org.fetchLimitedPage(qi.ctx, qi.queryID, qi.token, limits)
	if err != nil {
		return nil, qi.relocate(err)
	}
	if page.RestUnread {
		qi.restUnread = true
		return page, nil
	}
	if next == "" {
		qi.hasMore = false
	}
	qi.token = next
	return page, nil
}

// fetchLimitedPage is fetchQueryPage within limits.
func (org *Organization) fetchLimitedPage(ctx context.Context, queryID, token string, limits PageLimits) (*LimitedPage, string, error) {
	var last limitedPoll
	_, err := org.pollUntilComplete(ctx, queryID, SearchExecuteOptions{}, func() (*SearchPoll, error) {
		path, restReq, err := org.searchPollRequest(queryID, token)
		if err != nil {
			return nil, err
		}
		restReq.decodeBody = func(body io.Reader) error {
			// A retried request starts over.
			last = limitedPoll{}
			return last.read(body, limits, maxUnkeptPageBytes)
		}
		if err := org.client.reliableRequest(ctx, http.MethodGet, path, restReq); err != nil {
			return nil, fmt.Errorf("failed to poll search %s: %w", queryID, err)
		}
		return &last.poll, nil
	})
	if err != nil {
		return nil, "", err
	}
	page := &last.page
	page.Partial = last.poll.Partial
	if page.RestUnread || last.nextToken == "" {
		return page, "", nil
	}
	if page.Cursor, err = nextQueryCursor(queryID, token, last.nextToken); err != nil {
		return nil, "", err
	}
	return page, last.nextToken, nil
}

// limitedPoll is one Search API response read within limits.
type limitedPoll struct {
	// poll is the response without its Results.
	poll SearchPoll
	// page holds the rows kept and what was left out.
	page LimitedPage
	// nextToken is what SearchPoll.NextToken would return.
	nextToken string

	limits    PageLimits
	rowBytes  int
	completed bool // "completed" was read
}

// read decodes a response body. It reads at most maxUnkept bytes past the last
// row kept. An empty body leaves the zero value, as it does for every other
// call.
func (p *limitedPoll) read(body io.Reader, limits PageLimits, maxUnkept int64) error {
	p.limits = limits
	s := newJSONStream(body, maxUnkept)
	if _, err := s.next(); err == io.EOF {
		return nil
	}
	err := s.object(func(key string) error { return p.field(s, key) })
	if err == nil {
		err = s.end()
	}
	if err == errJSONStreamStopped {
		if !p.page.RowsOmitted && len(p.page.Rows) == 0 {
			return fmt.Errorf("a field other than the rows is too large to read")
		}
		if !p.completed {
			return fmt.Errorf("the page is too large to read and does not start by saying whether it is complete")
		}
		p.page.RowsOmitted = true
		p.page.RestUnread = true
		return nil
	}
	return err
}

// field reads one field of the response.
func (p *limitedPoll) field(s *jsonStream, key string) error {
	switch key {
	case "queryId":
		return s.decode(&p.poll.QueryID, maxSearchFieldBytes)
	case "completed":
		p.completed = true
		return s.decode(&p.poll.Completed, maxSearchFieldBytes)
	case "nextPollInMs":
		return s.decode(&p.poll.NextPollInMs, maxSearchFieldBytes)
	case "error":
		return s.decode(&p.poll.Error, maxSearchFieldBytes)
	case "partial":
		return s.decode(&p.poll.Partial, maxSearchFieldBytes)
	case "results":
		return s.array(func() error {
			return s.object(func(key string) error { return p.itemField(s, key) })
		})
	}
	return s.skip()
}

// itemField reads one field of a result item. Facets, timelines and statistics
// are skipped.
func (p *limitedPoll) itemField(s *jsonStream, key string) error {
	switch key {
	case "rows":
		return s.array(func() error { return p.row(s) })
	case "nextToken":
		token := ""
		if err := s.decode(&token, maxSearchFieldBytes); err != nil {
			return err
		}
		if token != "" {
			p.nextToken = token
		}
		return nil
	}
	return s.skip()
}

// row keeps one row, or leaves it out with every row after it once a limit is
// reached.
func (p *limitedPoll) row(s *jsonStream) error {
	if p.page.RowsOmitted {
		return s.skip()
	}
	if (p.limits.MaxRows > 0 && len(p.page.Rows) >= p.limits.MaxRows) ||
		(p.limits.MaxBytes > 0 && p.rowBytes >= p.limits.MaxBytes) {
		p.page.RowsOmitted = true
		s.stopAfterBudget()
		return s.skip()
	}
	keep := -1
	if p.limits.MaxBytes > 0 {
		keep = p.limits.MaxBytes - p.rowBytes
	}
	s.noStop()
	raw, whole, err := s.value(keep)
	if err != nil {
		if err == errJSONStreamStopped {
			p.page.RowsOmitted = true
		}
		return err
	}
	if !whole {
		p.page.RowsOmitted = true
		s.stopAfterBudget()
		return nil
	}
	if !json.Valid(raw) {
		return fmt.Errorf("a result row is not valid JSON")
	}
	p.page.Rows = append(p.page.Rows, append(json.RawMessage(nil), raw...))
	p.rowBytes += len(raw)
	if p.limits.MaxRows > 0 || p.limits.MaxBytes > 0 {
		s.stopAfterBudget()
	}
	return nil
}
