// Package workflow defines the portable Workflows wire format. It has no
// infrastructure dependencies and never opens a network connection.
package workflow

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

//go:embed schema.json
var schema []byte

//go:embed catalog.json
var catalog []byte

//go:embed routes.json
var routes []byte

func DefaultCatalog() (c Catalog)  { mustJSON(catalog, &c); return }
func Routes() (r map[string]Route) { mustJSON(routes, &r); return }
func mustJSON(b []byte, v any) {
	if err := json.Unmarshal(b, v); err != nil {
		panic(err)
	}
}
func Hash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func Digest(v any) (string, error) {
	b, e := Canonical(v)
	if e != nil {
		return "", e
	}
	return Hash(b), nil
}

// Check Go strings before encoding/json can replace invalid bytes. Byte
// slices represent exact binary blobs, except json.RawMessage.
func stringsValid(v reflect.Value, depth int) bool {
	if depth > 160 {
		return false
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			return stringsValid(v.Elem(), depth+1)
		}
	case reflect.Map:
		it := v.MapRange()
		for it.Next() {
			if !stringsValid(it.Key(), depth+1) || !stringsValid(it.Value(), depth+1) {
				return false
			}
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() && !stringsValid(v.Field(i), depth+1) {
				return false
			}
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return v.Type() != reflect.TypeFor[json.RawMessage]() || validUnicode(v.Bytes())
		}
		for i := 0; i < v.Len(); i++ {
			if !stringsValid(v.Index(i), depth+1) {
				return false
			}
		}
	case reflect.String:
		return utf8.ValidString(v.String())
	}
	return true
}

// parsed is whether v is a value as Parse returns it: then writing it as JSON and parsing
// that gives v again.
func parsed(v any, depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch t := v.(type) {
	case nil, bool:
		return true
	case string:
		return utf8.ValidString(t)
	case float64:
		return math.Abs(t) <= maxNumber // not NaN
	case []any:
		for _, x := range t {
			if !parsed(x, depth+1) {
				return false
			}
		}
		return t != nil
	case Object:
		for k, x := range t {
			if !utf8.ValidString(k) || !parsed(x, depth+1) {
				return false
			}
		}
		return t != nil
	}
	return false
}

func Canonical(v any) ([]byte, error) {
	if parsed(v, 0) {
		return appendJCS(nil, v), nil
	}
	if !stringsValid(reflect.ValueOf(v), 0) {
		return nil, Invalid
	}
	b, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}
	return CanonicalJSON(b)
}
func CanonicalJSON(b []byte) ([]byte, error) {
	v, e := Parse(b)
	if e != nil {
		return nil, e
	}
	return appendJCS(nil, v), nil
}

var Invalid = errors.New("invalid")

func validUnicode(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	// encoding/json silently replaces lone surrogates. Reject them before decoding.
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' {
			continue
		}
		i++
		if i >= len(b) || b[i] != 'u' {
			continue
		}
		if i+4 >= len(b) {
			return false
		}
		n, e := strconv.ParseUint(string(b[i+1:i+5]), 16, 16)
		if e != nil {
			return false
		}
		i += 4
		if n < 0xd800 || n > 0xdfff {
			continue
		}
		if n > 0xdbff || i+6 >= len(b) || string(b[i+1:i+3]) != "\\u" {
			return false
		}
		lo, e := strconv.ParseUint(string(b[i+3:i+7]), 16, 16)
		if e != nil || lo < 0xdc00 || lo > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

// What a value may have.
const (
	maxDepth  = 64
	maxNumber = 9007199254740991
)

func Parse(b []byte) (any, error) {
	if !validUnicode(b) {
		return nil, Invalid
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		if depth > maxDepth {
			return nil, Invalid
		}
		v, e := d.Token()
		if e != nil {
			return nil, Invalid
		}
		switch t := v.(type) {
		case json.Delim:
			if t == '{' {
				m := Object{}
				for d.More() {
					k, e := d.Token()
					s, ok := k.(string)
					if e != nil || !ok {
						return nil, Invalid
					}
					if _, ok = m[s]; ok {
						return nil, Invalid
					}
					if m[s], e = read(depth + 1); e != nil {
						return nil, e
					}
				}
				if t, e := d.Token(); e != nil || t != json.Delim('}') {
					return nil, Invalid
				}
				return m, nil
			}
			if t != '[' {
				return nil, Invalid
			}
			a := []any{}
			for d.More() {
				x, e := read(depth + 1)
				if e != nil {
					return nil, e
				}
				a = append(a, x)
			}
			if t, e := d.Token(); e != nil || t != json.Delim(']') {
				return nil, Invalid
			}
			return a, nil
		case json.Number:
			n, e := t.Float64()
			if e != nil || math.Abs(n) > maxNumber {
				return nil, Invalid
			}
			// ParseFloat rounds values below the subnormal range to signed
			// zero without reporting an error. Only a zero mantissa may become zero.
			if n == 0 {
				mantissa := t.String()
				if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
					mantissa = mantissa[:i]
				}
				if strings.ContainsAny(mantissa, "123456789") {
					return nil, Invalid
				}
			}
			return n, nil
		}
		return v, nil
	}
	v, e := read(0)
	if e != nil {
		return nil, e
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, Invalid
	}
	return v, nil
}

// compareUTF16 is the order of names in canonical JSON. That of their bytes is the same
// until a character that UTF-8 begins with 0xEE or more: one of two units in UTF-16, or one
// behind those.
func compareUTF16(a, b string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] >= 0xee || b[i] >= 0xee {
			return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
		}
		if a[i] != b[i] {
			return int(a[i]) - int(b[i])
		}
	}
	return len(a) - len(b)
}

func appendJCS(b []byte, v any) []byte {
	switch t := v.(type) {
	case Object:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, compareUTF16)
		b = append(b, '{')
		for i, k := range keys {
			if i != 0 {
				b = append(b, ',')
			}
			b = appendJCS(b, k)
			b = append(b, ':')
			b = appendJCS(b, t[k])
		}
		return append(b, '}')
	case []any:
		b = append(b, '[')
		for i, x := range t {
			if i != 0 {
				b = append(b, ',')
			}
			b = appendJCS(b, x)
		}
		return append(b, ']')
	case string:
		b = append(b, '"')
		for _, r := range t {
			switch r {
			case '"', '\\':
				b = append(b, '\\', byte(r))
			case '\b', '\t', '\n', '\f', '\r':
				b = append(b, '\\', map[rune]byte{'\b': 'b', '\t': 't', '\n': 'n', '\f': 'f', '\r': 'r'}[r])
			default:
				if r < 32 {
					b = fmt.Appendf(b, "\\u%04x", r)
				} else {
					b = utf8.AppendRune(b, r)
				}
			}
		}
		return append(b, '"')
	case float64:
		if t == 0 {
			return append(b, '0')
		}
	}
	x, _ := json.Marshal(v)
	return append(b, x...)
}

type shape struct {
	MaxBytes                                                   int `json:"x-maxBytes"`
	ContentEncoding                                            string
	Ref                                                        string `json:"$ref"`
	Type                                                       string
	Properties                                                 map[string]*shape
	Required                                                   []string
	Additional                                                 json.RawMessage `json:"additionalProperties"`
	PropertyNames                                              *shape
	Items                                                      *shape
	OneOf                                                      []*shape
	Enum                                                       []string
	Const                                                      any
	Pattern                                                    string
	Minimum, Maximum, MinLength, MaxLength, MinItems, MaxItems int64
	MinProperties, MaxProperties                               int64
	UniqueItems                                                bool
	pattern                                                    *regexp.Regexp
	extra                                                      *shape
	// closed is a list of closedLists: no reply may have another value there.
	closed bool
}

var definitions map[string]*shape

func init() {
	var s struct {
		Defs map[string]*shape `json:"$defs"`
	}
	mustJSON(schema, &s)
	definitions = s.Defs
	maps.Copy(definitions, answerDefinitions())
	var prepare func(*shape)
	prepare = func(d *shape) {
		if d == nil {
			return
		}
		if d.Pattern != "" {
			d.pattern = regexp.MustCompile(strings.ReplaceAll(d.Pattern, "\\u0000", "\\x00"))
		}
		if len(d.Additional) > 0 && d.Additional[0] == '{' {
			mustJSON(d.Additional, &d.extra)
			prepare(d.extra)
		}
		for _, v := range d.Properties {
			prepare(v)
		}
		for _, v := range d.OneOf {
			prepare(v)
		}
		prepare(d.Items)
		prepare(d.PropertyNames)
	}
	for _, d := range definitions {
		prepare(d)
	}
	for _, at := range closedLists {
		model, field, _ := strings.Cut(at, ".")
		definitions[model].Properties[field].closed = true
	}
}
func (d *shape) check(v any, p string) error { return d.match(v, p, false) }

// match is check, or for a reply what check is with values that an engine with
// a later contract may have in its lists (see Project).
func (d *shape) match(v any, p string, reply bool) error {
	bad := func() error { return fmt.Errorf("%w at %s", Invalid, p) }
	if d == nil {
		return bad()
	}
	reply = reply && !d.closed
	if d.Ref != "" {
		name := strings.TrimPrefix(d.Ref, "#/$defs/")
		if e := definitions[name].match(v, p, reply && !unprojected[name]); e != nil {
			return e
		}
		// The only keywords that the schema puts next to a $ref
		// (TestRefSiblings) bound the length of a string.
		if s, ok := v.(string); ok && (int64(utf8.RuneCountInString(s)) < d.MinLength || d.MaxLength > 0 && int64(utf8.RuneCountInString(s)) > d.MaxLength) {
			return bad()
		}
		return nil
	}
	if d.Const != nil && d.Const != v {
		return bad()
	}
	if d.Enum != nil {
		s, ok := v.(string)
		if !ok || !slices.Contains(d.Enum, s) && !(reply && laterValue.MatchString(s)) {
			return bad()
		}
	}
	// A list inside an alternative can be what tells it from the others.
	if d.OneOf != nil {
		count := 0
		for _, a := range d.OneOf {
			if a.check(v, p) == nil {
				count++
			}
		}
		if count != 1 {
			return bad()
		}
	}
	switch d.Type {
	case "object":
		m, ok := v.(Object)
		if !ok || int64(len(m)) < d.MinProperties || d.MaxProperties > 0 && int64(len(m)) > d.MaxProperties {
			return bad()
		}
		for _, k := range d.Required {
			if _, ok := m[k]; !ok {
				return fmt.Errorf("%w at %s/%s", Invalid, p, k)
			}
		}
		for k, x := range m {
			if d.PropertyNames != nil && d.PropertyNames.match(k, p, reply) != nil {
				return bad()
			}
			sub := d.Properties[k]
			path := p + "/" + k
			if sub == nil {
				if len(d.Additional) == 0 {
					continue
				}
				sub = d.extra
				path = p + "/*"
			}
			if e := sub.match(x, path, reply); e != nil {
				return e
			}
		}
	case "array":
		a, ok := v.([]any)
		if !ok || int64(len(a)) < d.MinItems || d.MaxItems > 0 && int64(len(a)) > d.MaxItems {
			return bad()
		}
		seen := map[string]bool{}
		for i, x := range a {
			if e := d.Items.match(x, p+"/"+strconv.Itoa(i), reply); e != nil {
				return e
			}
			if d.UniqueItems {
				k := string(appendJCS(nil, x))
				if seen[k] {
					return bad()
				}
				seen[k] = true
			}
		}
	case "string":
		s, ok := v.(string)
		if !ok || d.pattern != nil && !d.pattern.MatchString(s) || int64(utf8.RuneCountInString(s)) < d.MinLength || d.MaxLength > 0 && int64(utf8.RuneCountInString(s)) > d.MaxLength || d.MaxBytes > 0 && len(s) > d.MaxBytes {
			return bad()
		}
		if d.ContentEncoding == "base64" {
			b, e := base64.StdEncoding.Strict().DecodeString(s)
			if e != nil || base64.StdEncoding.EncodeToString(b) != s {
				return bad()
			}
		}
	case "number":
		if _, ok := v.(float64); !ok {
			return bad()
		}
	case "integer":
		n, ok := v.(float64)
		if !ok || n != math.Trunc(n) || n < float64(d.Minimum) || n > float64(d.Maximum) {
			return bad()
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return bad()
		}
	}
	return nil
}

// Full resolver results have relationships between fields that the scalar
// schema cannot express. Recorded projections are validated separately.
func validateModel(name string, v any) error { return validateAs(name, v, false) }

// validateAs is validateModel, with a match for a reply.
func validateAs(name string, v any, reply bool) error {
	if err := (&shape{Ref: "#/$defs/" + name}).match(v, "", reply); err != nil {
		return err
	}
	switch strings.TrimPrefix(name, answerPrefix) {
	case "StartRunRequest", "StartDrRunRequest":
		obj := v.(Object)
		if obj["delay_seconds"] != nil && obj["start_at_ms"] != nil {
			return fmt.Errorf("%w at /start_at_ms", Invalid)
		}
		return nil
	case "ChangeRecordsRequest":
		return validRecordOps(v.(Object)["ops"].([]any))
	case "WorkflowTable":
		return validTable(v.(Object))
	case "WorkflowLibrary":
		return validLibrary(v.(Object))
	case "EntityResolved", "EntityCard", "EntityActivity":
		return validEntityAnswer(v.(Object))
	}
	return nil
}

// validEntityAnswer checks that an answer names a person or machine only, and always, with
// the outcome that says that there is exactly one. Of an outcome that this version does
// not know it says nothing: only a reply can still have one here.
func validEntityAnswer(v Object) error {
	outcome, needs := v["outcome"], []string{"entity_id"}
	if !slices.Contains([]any{"matched", "ambiguous", "possible", "found", "none", "not_ready"}, outcome) {
		return nil
	}
	if v["candidates"] != nil {
		confirmed, possible := v["confirmed_count"].(float64), v["possible_count"].(float64)
		fits := map[any]bool{
			"matched": confirmed == 1, "ambiguous": confirmed > 1, "possible": confirmed == 0 && possible > 0,
			"none": confirmed+possible == 0, "not_ready": confirmed+possible == 0,
		}[outcome]
		if !fits {
			return fmt.Errorf("%w at /outcome", Invalid)
		}
		needs = []string{"entity_id", "kind", "confidence", "approximate"}
	}
	for _, name := range needs {
		if (v[name] != nil) != (outcome == "matched" || outcome == "found") {
			return fmt.Errorf("%w at /%s", Invalid, name)
		}
	}
	return nil
}

// secretName matches a name that contains, as whole words, a secret.
var secretName = regexp.MustCompile(`(?:^|_)(?:passwords?|passwd|secrets?|tokens?|cookies?|credentials?|api_?keys?|private_?keys?|session_?ids?)(?:_|$)`)
var nameHump = regexp.MustCompile(`([a-z0-9])([A-Z])`)
var nameBreak = regexp.MustCompile(`[^a-z0-9]+`)

// SecretName reports whether a table column or log field name is, as whole
// words, a secret: password, passwd, secret, token, cookie, credential,
// api_key, private_key or session_id (and plurals). Words end at any
// character that is not a letter or digit and at a camelCase hump. Names such
// as author, auth_type, body, headers and signature are ordinary.
func SecretName(name string) bool {
	name = strings.ToLower(nameHump.ReplaceAllString(name, "${1}_${2}"))
	return secretName.MatchString(nameBreak.ReplaceAllString(name, "_"))
}

// MaxRecordKeyBytes bounds a table record key.
const MaxRecordKeyBytes = 256

// ValidRecordKey is the record_key rule: 1-256 bytes of valid UTF-8 without
// control characters (U+0000-U+001F and U+007F), the same as a run key, so a
// run can always use its own key in a table. Any other text is a valid key.
func ValidRecordKey(key string) bool {
	return key != "" && len(key) <= MaxRecordKeyBytes && utf8.ValidString(key) && !strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// ValidPrincipal is the principal rule: user:<uid> or apikey:<id>, at most 1024 bytes of
// valid UTF-8 without control characters.
func ValidPrincipal(who string) bool {
	id, user := strings.CutPrefix(who, "user:")
	if !user {
		var key bool
		if id, key = strings.CutPrefix(who, "apikey:"); !key {
			return false
		}
	}
	return id != "" && len(who) <= 1024 && utf8.ValidString(who) && !strings.ContainsFunc(who, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// MaxRecordTables bounds the distinct tables of one atomic record batch.
const MaxRecordTables = 4

// validRecordOps applies the cross-field rules of an atomic record batch:
// put and merge carry value; incr carries column and by; delete carries
// neither and no TTL; if_etag and if_absent exclude each other; at most
// MaxRecordTables tables; each (table, key) at most once.
func validRecordOps(ops []any) error {
	switch i := badRecordOp(ops); i {
	case -1:
		return nil
	case len(ops):
		return fmt.Errorf("%w at /ops", Invalid)
	default:
		return fmt.Errorf("%w at /ops/%d", Invalid, i)
	}
}

// badRecordOp is the index of the first entry that breaks a rule, len(ops)
// when the batch has too many tables, or -1.
func badRecordOp(ops []any) int {
	tables := map[any]bool{}
	keys := map[[2]any]bool{}
	for i, x := range ops {
		op := x.(Object)
		_, value := op["value"]
		_, column := op["column"]
		_, by := op["by"]
		_, ttl := op["ttl_seconds"]
		switch op["op"] {
		case "put", "merge":
			if !value || column || by {
				return i
			}
		case "incr":
			if value || !column || !by {
				return i
			}
		case "delete":
			if value || column || by || ttl {
				return i
			}
		}
		if _, etag := op["if_etag"]; etag && op["if_absent"] != nil {
			return i
		}
		k := [2]any{op["table"], op["key"]}
		if keys[k] {
			return i
		}
		keys[k], tables[op["table"]] = true, true
	}
	if len(tables) > MaxRecordTables {
		return len(ops)
	}
	return -1
}

// Table TTL bounds shared by Hive and the engine (contract/README.md).
const (
	TableDefaultTTLSeconds = 604800
	TableMinTTLSeconds     = 60
	TableMaxTTLSeconds     = 31536000
	TableMaxRecords        = 10000
)

// validTable: ttl_seconds is 0 or 60..31536000 (absent means the default);
// 0 (never expires) requires max_records, which is refused otherwise.
func validTable(t Object) error {
	ttl, set := t["ttl_seconds"].(float64)
	_, bounded := t["max_records"]
	if set && ttl > 0 && ttl < TableMinTTLSeconds || (set && ttl == 0) != bounded {
		return fmt.Errorf("%w at /ttl_seconds", Invalid)
	}
	columns, _ := t["columns"].(Object)
	for name := range columns {
		if SecretName(name) {
			return fmt.Errorf("%w at /columns", Invalid)
		}
	}
	return nil
}

// Validate checks the named $defs entry, rejecting duplicate and unknown keys,
// malformed Unicode, non-interoperable numbers and case-folded field names.
func Validate(name string, b []byte) error {
	v, e := Parse(b)
	if e != nil {
		return e
	}
	return validateModel(name, v)
}

// Decode validates a wire model before decoding it into a fresh value.
func Decode[T any](b []byte) (T, error) {
	var out T
	v, e := Parse(b)
	if e != nil {
		return out, e
	}
	if e := validateModel(reflect.TypeFor[T]().Name(), v); e != nil {
		return out, e
	}
	if e := json.Unmarshal(appendJCS(nil, v), &out); e != nil {
		return out, Invalid
	}
	return out, nil
}

// A proposed Hive CAS must preserve explicit false, zero and empty settings.
// Keep presence, never a second copy of the field's value.
func decodeFields(b []byte, out any, present *map[string]bool) error {
	var raw map[string]json.RawMessage
	if e := json.Unmarshal(b, &raw); e != nil {
		return e
	}
	*present = map[string]bool{}
	for k, v := range raw {
		if string(v) == "null" {
			return Invalid
		}
		(*present)[k] = true
	}
	return json.Unmarshal(b, out)
}
func encodeFields(v any, present map[string]bool) ([]byte, error) {
	b, e := json.Marshal(v)
	if e != nil || len(present) == 0 {
		return b, e
	}
	var raw map[string]json.RawMessage
	if e = json.Unmarshal(b, &raw); e != nil {
		return nil, e
	}
	t := reflect.TypeOf(v)
	for i := 0; i < t.NumField(); i++ {
		k, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if k != "" && present[k] && raw[k] == nil {
			raw[k], e = json.Marshal(reflect.ValueOf(v).Field(i).Interface())
			if e != nil {
				return nil, e
			}
		}
	}
	return json.Marshal(raw)
}

//go:embed testdata/vectors.json
var vectors []byte

//go:embed testdata/table_vectors.json
var tableVectors []byte

func SchemaJSON() []byte  { return bytes.Clone(schema) }
func VectorsJSON() []byte { return bytes.Clone(vectors) }

// TableVectorsJSON returns the shared table conformance vectors (see
// table_vectors.py for the format and the rules they pin).
func TableVectorsJSON() []byte { return bytes.Clone(tableVectors) }

var internalRoutes = Routes()

// DecodeSuccess authenticates the routing echoes and validates the closed
// operation-specific projection before the gateway unwraps it.
func DecodeSuccess(b []byte, oid, operation string) (json.RawMessage, error) {
	x, e := Decode[Success](b)
	if e != nil || x.OID != oid || x.Operation != operation {
		return nil, Invalid
	}
	route, ok := internalRoutes[operation]
	if !ok || Validate(route.Response, x.Response) != nil {
		return nil, Invalid
	}
	return x.Response, nil
}

// ResultMember reports whether parts name a member that the schema declares,
// through objects only: a single value, or a whole list or object. A read's
// projection takes such a member whole; the schema bounds its size.
func ResultMember(name string, parts []string) bool {
	d := definitions[name]
	for d != nil {
		if d.Ref != "" {
			d = definitions[strings.TrimPrefix(d.Ref, "#/$defs/")]
			continue
		}
		if len(parts) == 0 {
			return true
		}
		if d.Type != "object" {
			return false
		}
		d = d.Properties[parts[0]]
		parts = parts[1:]
	}
	return false
}

// BoundedMember reports whether parts name a declared member whose size
// the schema bounds: a list with a maximum of items, an object with fixed or
// a bounded number of members, and text with a maximum length, at every
// depth. A capture field may take such a member whole.
func BoundedMember(name string, parts []string) bool {
	if !ResultMember(name, parts) {
		return false
	}
	d := definitions[name]
	for _, part := range parts {
		d = resolved(d).Properties[part]
	}
	return bounded(d, 0)
}

func resolved(d *shape) *shape {
	for d != nil && d.Ref != "" {
		d = definitions[strings.TrimPrefix(d.Ref, "#/$defs/")]
	}
	return d
}

func bounded(d *shape, depth int) bool {
	if d = resolved(d); d == nil || depth > 16 {
		return false
	}
	if len(d.Enum) > 0 || d.Const != nil {
		return true
	}
	if d.OneOf != nil {
		for _, o := range d.OneOf {
			if !bounded(o, depth+1) {
				return false
			}
		}
		return true
	}
	switch d.Type {
	case "number", "integer", "boolean", "null":
		return true
	case "string":
		return d.MaxLength > 0 || d.MaxBytes > 0
	case "array":
		return d.MaxItems > 0 && bounded(d.Items, depth+1)
	case "object":
		for _, p := range d.Properties {
			if !bounded(p, depth+1) {
				return false
			}
		}
		if d.extra != nil {
			return d.MaxProperties > 0 && bounded(d.extra, depth+1) && (d.PropertyNames == nil || bounded(d.PropertyNames, depth+1))
		}
		return string(d.Additional) == "false"
	}
	return false
}

// OptionalMember reports whether parts name a declared member that a
// result may leave out: it, or an object on the way to it, is not
// required. A projection leaves such a member out when the answer has none.
// A part can be the index of an item of a list. That the list may be shorter is
// not what this tells.
func OptionalMember(name string, parts []string) bool {
	d, optional := definitions[name], false
	for d != nil {
		if d.Ref != "" {
			d = definitions[strings.TrimPrefix(d.Ref, "#/$defs/")]
			continue
		}
		if len(parts) == 0 {
			return optional
		}
		if d.Type == "array" && d.Items != nil && parts[0] != "" && strings.Trim(parts[0], "0123456789") == "" {
			d, parts = d.Items, parts[1:]
			continue
		}
		if d.Type != "object" || d.Properties[parts[0]] == nil {
			return false
		}
		optional = optional || !slices.Contains(d.Required, parts[0])
		d = d.Properties[parts[0]]
		parts = parts[1:]
	}
	return false
}

// ScalarLeaf checks a projection against the same closed schema as Validate.
func ScalarLeaf(name string, parts []string) bool {
	d := definitions[name]
	for d != nil {
		if d.Ref != "" {
			d = definitions[strings.TrimPrefix(d.Ref, "#/$defs/")]
			continue
		}
		if len(parts) == 0 {
			if d.Type == "" && d.OneOf == nil {
				// An enum (of strings) or a const without a type is one
				// value too, when the const is one.
				switch d.Const.(type) {
				case string, float64, bool:
					return d.Enum == nil
				}
				return d.Const == nil && len(d.Enum) > 0
			}
			return d.Type == "string" || d.Type == "number" || d.Type == "integer" || d.Type == "boolean" || d.Type == "null"
		}
		if d.Type != "object" {
			return false
		}
		d = d.Properties[parts[0]]
		parts = parts[1:]
	}
	return false
}
