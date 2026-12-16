package limacharlie

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// errJSONStreamStopped is returned once a jsonStream has read its budget past
// the point where its caller stopped keeping values.
var errJSONStreamStopped = errors.New("stopped reading JSON")

// jsonStreamBuffer is how much of the input a jsonStream holds at a time.
const jsonStreamBuffer = 64 << 10

// jsonStream walks a JSON document as it arrives, so a caller can keep some of
// its values and drop the rest without ever holding the whole document.
// encoding/json's Decoder cannot: it buffers each value whole before it can be
// dropped, and one value here can be most of a document.
//
// A value that is kept is returned as received, and the caller decodes it. A
// value that is dropped is only followed to its end: strings and nesting are
// tracked, and nothing else in it is checked.
type jsonStream struct {
	r *bufio.Reader
	// read counts the bytes consumed.
	read int64
	// budget is how many bytes may be read after a value was too large to keep
	// or stopAfterBudget was called, and stopAt is where that ends (0: not
	// started, or lifted by noStop).
	budget, stopAt int64
	// buf holds the value being kept, reused from one value to the next.
	buf []byte
}

func newJSONStream(r io.Reader, budget int64) *jsonStream {
	return &jsonStream{r: bufio.NewReaderSize(r, jsonStreamBuffer), budget: budget}
}

// stopAfterBudget lets the stream read budget more bytes, then fail with
// errJSONStreamStopped. Only the first call since noStop counts.
func (s *jsonStream) stopAfterBudget() {
	if s.stopAt == 0 {
		s.stopAt = s.read + s.budget
	}
}

// noStop undoes stopAfterBudget, for a caller that goes on to keep another
// value.
func (s *jsonStream) noStop() { s.stopAt = 0 }

// stopped is true once the budget is spent.
func (s *jsonStream) stopped() bool { return s.stopAt > 0 && s.read >= s.stopAt }

// next returns the next byte that is not white space, without consuming it. It
// returns io.EOF at the end of the input.
func (s *jsonStream) next() (byte, error) {
	for {
		b, err := s.r.Peek(1)
		if err != nil {
			return 0, err
		}
		if !isJSONSpace(b[0]) {
			return b[0], nil
		}
		if s.stopped() {
			return 0, errJSONStreamStopped
		}
		s.discard(1)
	}
}

// take consumes and returns the next byte that is not white space.
func (s *jsonStream) take() (byte, error) {
	c, err := s.next()
	if err != nil {
		return 0, unexpectedEOF(err)
	}
	s.discard(1)
	return c, nil
}

// discard consumes n bytes that are already buffered.
func (s *jsonStream) discard(n int) {
	_, _ = s.r.Discard(n) // buffered, so it cannot fail
	s.read += int64(n)
}

// end checks that nothing but white space is left.
func (s *jsonStream) end() error {
	c, err := s.next()
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return err
	}
	return s.syntaxError(c, "after the end of the document")
}

// object reads an object, calling field with each key. field must read that
// key's value. A null reads as an object with no fields.
func (s *jsonStream) object(field func(key string) error) error {
	return s.container('{', '}', func() error {
		c, err := s.next()
		if err != nil {
			return unexpectedEOF(err)
		}
		if c != '"' {
			return s.syntaxError(c, "where an object key starts")
		}
		key := ""
		if err := s.decode(&key, maxSearchFieldBytes); err != nil {
			return err
		}
		if c, err = s.take(); err != nil {
			return err
		}
		if c != ':' {
			return s.syntaxError(c, "after an object key")
		}
		return field(key)
	})
}

// array reads an array, calling element for each element. element must read it.
// A null reads as an array with no elements.
func (s *jsonStream) array(element func() error) error {
	return s.container('[', ']', element)
}

func (s *jsonStream) container(open, end byte, member func() error) error {
	c, err := s.next()
	if err != nil {
		return unexpectedEOF(err)
	}
	if c == 'n' {
		var null any
		return s.decode(&null, len("null"))
	}
	if c != open {
		return s.syntaxError(c, fmt.Sprintf("where %q was expected", open))
	}
	s.discard(1)
	if c, err = s.next(); err != nil {
		return unexpectedEOF(err)
	}
	if c == end {
		s.discard(1)
		return nil
	}
	for {
		if err := member(); err != nil {
			return err
		}
		if c, err = s.take(); err != nil {
			return err
		}
		if c == end {
			return nil
		}
		if c != ',' {
			return s.syntaxError(c, "between two values")
		}
	}
}

// decode reads one value of at most maxBytes into out.
func (s *jsonStream) decode(out any, maxBytes int) error {
	raw, whole, err := s.value(maxBytes)
	if err != nil {
		return err
	}
	if !whole {
		return fmt.Errorf("a value is larger than %d bytes at offset %d", maxBytes, s.read)
	}
	return json.Unmarshal(raw, out)
}

// skip reads one value and drops it.
func (s *jsonStream) skip() error {
	_, _, err := s.value(0)
	return err
}

// value reads one value. It returns the value as received, valid until the next
// call, when it is at most keep bytes long (any length when keep is negative).
// Otherwise it returns false and has read past the value, holding at most keep
// bytes of it on the way.
func (s *jsonStream) value(keep int) ([]byte, bool, error) {
	if s.stopped() {
		return nil, false, errJSONStreamStopped
	}
	c, err := s.next()
	if err != nil {
		return nil, false, unexpectedEOF(err)
	}
	if c == ',' || c == ':' || c == ']' || c == '}' {
		return nil, false, s.syntaxError(c, "where a value starts")
	}
	s.buf = s.buf[:0]
	keeping := keep != 0
	scan := jsonValueScanner{scalar: c != '"' && c != '{' && c != '['}
	for {
		if _, err := s.r.Peek(1); err != nil {
			if err == io.EOF && scan.scalar {
				return s.buf, keeping, nil
			}
			return nil, false, unexpectedEOF(err)
		}
		chunk, _ := s.r.Peek(s.r.Buffered()) // buffered, so it cannot fail
		n, done := scan.scan(chunk)
		if keeping {
			if keep > 0 && len(s.buf)+n > keep {
				// Too large to keep: from here it is only read past.
				keeping = false
				s.buf = nil
				s.stopAfterBudget()
			} else {
				s.buf = append(s.buf, chunk[:n]...)
			}
		}
		s.discard(n)
		if done {
			return s.buf, keeping, nil
		}
		if s.stopped() {
			return nil, false, errJSONStreamStopped
		}
	}
}

func (s *jsonStream) syntaxError(c byte, where string) error {
	return fmt.Errorf("invalid character %q %s at offset %d", c, where, s.read)
}

// jsonValueScanner finds where a JSON value ends, across chunks of input.
type jsonValueScanner struct {
	// scalar is true for a number, true, false or null, which end at the next
	// delimiter rather than at a closing character.
	scalar   bool
	depth    int
	inString bool
	escaped  bool
}

// scan reads b, which continues the value, and returns how many of its bytes
// belong to the value and whether the value ended.
func (v *jsonValueScanner) scan(b []byte) (int, bool) {
	if v.scalar {
		for i, c := range b {
			if c == ',' || c == ']' || c == '}' || isJSONSpace(c) {
				return i, true
			}
		}
		return len(b), false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if v.inString {
			switch {
			case v.escaped:
				v.escaped = false
			case c == '\\':
				v.escaped = true
			case c == '"':
				v.inString = false
				if v.depth == 0 {
					return i + 1, true
				}
			}
			continue
		}
		switch c {
		case '"':
			v.inString = true
		case '{', '[':
			v.depth++
		case '}', ']':
			v.depth--
			if v.depth == 0 {
				return i + 1, true
			}
		}
	}
	return len(b), false
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\t' || c == '\r'
}

// unexpectedEOF reports input that ends inside a document as the truncation it
// is, rather than as a clean end.
func unexpectedEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
