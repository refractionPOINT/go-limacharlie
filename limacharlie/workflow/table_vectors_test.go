package workflow

import (
	"encoding/json"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

type tableVectorRecord struct {
	Value       Object `json:"value"`
	Etag        string `json:"etag"`
	ExpiresAtMS uint64 `json:"expires_at_ms"`
}

type tableVectorResult struct {
	Table  string `json:"table"`
	Key    string `json:"key"`
	Action string `json:"action"`
	Value  Object `json:"value"`
	Etag   string `json:"etag"`
	As     string `json:"etag_as"`
}

type tableVectorStep struct {
	NowMS  uint64            `json:"now_ms"`
	Ops    []json.RawMessage `json:"ops"`
	Error  string            `json:"error"`
	Expect *struct {
		OK        bool                `json:"ok"`
		Results   []tableVectorResult `json:"results"`
		Conflicts []RecordConflict    `json:"conflicts"`
	} `json:"expect"`
}

type tableVectorFile struct {
	Format  string                     `json:"format"`
	Version int                        `json:"version"`
	Tables  map[string]json.RawMessage `json:"tables"`
	Columns struct {
		Accept []string `json:"accept"`
		Refuse []string `json:"refuse"`
	} `json:"columns"`
	Cases []struct {
		ID          string                                  `json:"id"`
		Description string                                  `json:"description"`
		Initial     map[string]map[string]tableVectorRecord `json:"initial"`
		Steps       []tableVectorStep                       `json:"steps"`
		Final       struct {
			AtMS    uint64                                  `json:"at_ms"`
			Records map[string]map[string]tableVectorRecord `json:"records"`
		} `json:"final"`
	} `json:"cases"`
}

// placeholder stands in for symbolic etags when validating wire shapes.
var placeholder = strings.Repeat("0", 64)

// TestTableVectors checks the shape of table_vectors.json against the wire
// models and replays every case through a small independent reference model,
// so the hand-written expectations are self-consistent.
func TestTableVectors(t *testing.T) {
	raw := TableVectorsJSON()
	if _, e := Parse(raw); e != nil {
		t.Fatal(e)
	}
	var v tableVectorFile
	mustJSON(raw, &v)
	if v.Format != "limacharlie.workflow-table-vectors" || v.Version != 1 || len(v.Cases) < 10 {
		t.Fatal("header", v.Format, v.Version, len(v.Cases))
	}
	schemas := map[string]WorkflowTable{}
	for alias, b := range v.Tables {
		table, e := Decode[WorkflowTable](b)
		if e != nil {
			t.Fatal(alias, e)
		}
		schemas[alias] = table
	}
	if len(v.Columns.Accept) == 0 || len(v.Columns.Refuse) == 0 {
		t.Fatal("column names")
	}
	for i, name := range append(append([]string{}, v.Columns.Accept...), v.Columns.Refuse...) {
		want := i < len(v.Columns.Accept)
		b, _ := json.Marshal(Object{"columns": Object{name: "string"}})
		if got := Validate("WorkflowTable", b) == nil; got != want || refColumn.MatchString(name) && !refSecret.MatchString(name) != want {
			t.Fatal("column", name, got)
		}
	}
	covered := map[string]bool{}
	ids := map[string]bool{}
	for _, tc := range v.Cases {
		if ids[tc.ID] || tc.Description == "" || len(tc.Steps) == 0 {
			t.Fatal("case", tc.ID)
		}
		ids[tc.ID] = true
		m := refTables{schemas: schemas, rows: map[string]map[string]tableVectorRecord{}, etags: map[string]bool{}}
		for alias, rows := range tc.Initial {
			for key, r := range rows {
				if _, ok := schemas[alias]; !ok || !hexDigest(r.Etag) || m.etags[r.Etag] || !m.accepts(alias, r.Value) {
					t.Fatal(tc.ID, "initial", alias, key)
				}
				m.etags[r.Etag] = true
				m.put(alias, key, r)
			}
		}
		named := map[string]string{}
		for i, step := range tc.Steps {
			where := tc.ID + "/" + strconv.Itoa(i)
			if (step.Expect == nil) == (step.Error == "") || step.Error != "" && step.Error != "invalid" || step.NowMS == 0 {
				t.Fatal(where, "expect xor error")
			}
			// Ops are valid wire ops once symbolic etags are bound.
			wire := make([]json.RawMessage, len(step.Ops))
			ops := make([]RecordOp, len(step.Ops))
			for j, b := range step.Ops {
				var o Object
				mustJSON(b, &o)
				if s, ok := o["if_etag"].(string); ok && strings.HasPrefix(s, "$") {
					if named[s[1:]] == "" {
						t.Fatal(where, "unknown etag name", s)
					}
					o["if_etag"] = named[s[1:]]
				}
				wire[j], _ = json.Marshal(o)
			}
			batch, _ := json.Marshal(Object{"ops": wire, "idempotency_key": "vector"})
			req, e := Decode[ChangeRecordsRequest](batch)
			if e != nil {
				// Only a key the wire refuses may stop an op here.
				bad := false
				for _, b := range wire {
					var o struct{ Key string }
					mustJSON(b, &o)
					bad = bad || !refKey(o.Key)
				}
				if step.Error == "" || !bad {
					t.Fatal(where, e)
				}
				continue
			}
			for _, op := range req.Ops {
				if !refKey(op.Key) {
					t.Fatal(where, "the wire accepts key", op.Key)
				}
			}
			copy(ops, req.Ops)
			got, err := m.apply(step.NowMS, ops)
			if step.Error != "" {
				if err == nil {
					t.Fatal(where, "expected error")
				}
				continue
			}
			if err != nil {
				t.Fatal(where, err)
			}
			want := step.Expect
			wireExpect := Object{"ok": want.OK, "results": []any{}, "conflicts": want.Conflicts}
			for _, r := range want.Results {
				x := Object{"table": r.Table, "key": r.Key, "action": r.Action}
				if r.Value != nil {
					x["value"] = r.Value
				}
				if r.Etag != "" {
					if r.Etag != "new" {
						t.Fatal(where, "result etag must be new")
					}
					x["etag"] = placeholder
				}
				wireExpect["results"] = append(wireExpect["results"].([]any), x)
			}
			if b, _ := json.Marshal(wireExpect); Validate("RecordChanges", b) != nil {
				t.Fatal(where, "expect shape", string(b))
			}
			if got.OK != want.OK || len(got.Results) != len(want.Results) || !equalJSON(got.Conflicts, want.Conflicts) {
				t.Fatal(where, got, want)
			}
			for j, r := range want.Results {
				g := got.Results[j]
				if g.Table != r.Table || g.Key != r.Key || g.Action != r.Action || !equalJSON(g.Value, r.Value) || (g.Etag != "") != (r.Etag == "new") {
					t.Fatal(where, j, g, r)
				}
				if r.As != "" {
					named[r.As] = g.Etag
				}
			}
			for _, r := range got.Results {
				covered[r.Action] = true
			}
			for _, c := range got.Conflicts {
				covered[c.Reason] = true
			}
		}
		live := m.live(tc.Final.AtMS)
		if !equalJSON(live, tc.Final.Records) {
			gb, _ := json.Marshal(live)
			t.Fatal(tc.ID, "final", string(gb))
		}
	}
	for _, k := range []string{"put", "merge", "incr", "delete", "noop", "exists", "absent", "etag_mismatch", "table_full"} {
		if !covered[k] {
			t.Fatal("vectors do not cover", k)
		}
	}
	for _, alias := range []string{"items", "events", "counters", "flags", "hosts"} {
		if _, ok := schemas[alias]; !ok {
			t.Fatal("missing table", alias)
		}
	}
}

func equalJSON(a, b any) bool {
	x, e1 := json.Marshal(a)
	y, e2 := json.Marshal(b)
	if e1 != nil || e2 != nil {
		return false
	}
	cx, e1 := CanonicalJSON(x)
	cy, e2 := CanonicalJSON(y)
	return e1 == nil && e2 == nil && string(cx) == string(cy)
}

// The text rules of table_vectors.py, written as an SDK would copy them.
var (
	refColumn    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	refSecret    = regexp.MustCompile(`(^|[_-])(passwords?|passwd|secrets?|tokens?|cookies?|credentials?|api[_-]?keys?|private[_-]?keys?|session[_-]?ids?)([_-]|$)`)
	refReference = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	refControl   = regexp.MustCompile(`[\x00-\x1f\x7f]`)
)

func refKey(k string) bool { return len(k) >= 1 && len(k) <= 256 && !refControl.MatchString(k) }

// refTables is the reference model of the rules documented in table_vectors.py.
type refTables struct {
	schemas map[string]WorkflowTable
	rows    map[string]map[string]tableVectorRecord
	etags   map[string]bool
	seq     int
}

func (m *refTables) put(alias, key string, r tableVectorRecord) {
	if m.rows[alias] == nil {
		m.rows[alias] = map[string]tableVectorRecord{}
	}
	m.rows[alias][key] = r
}

func (m *refTables) ttl(alias string) uint64 {
	if s := m.schemas[alias]; s.TtlSeconds != nil {
		return *s.TtlSeconds
	}
	return TableDefaultTTLSeconds
}

func (m *refTables) get(alias, key string, now uint64) (tableVectorRecord, bool) {
	r, ok := m.rows[alias][key]
	if !ok || r.ExpiresAtMS != 0 && now >= r.ExpiresAtMS {
		return tableVectorRecord{}, false
	}
	return r, true
}

func (m *refTables) accepts(alias string, v Object) bool {
	cols := m.schemas[alias].Columns
	for k, x := range v {
		ok := false
		switch cols[k] {
		case "number":
			_, ok = x.(float64)
		case "boolean":
			_, ok = x.(bool)
		case "string":
			_, ok = x.(string)
		case "timestamp":
			s, _ := x.(string)
			_, e := time.Parse(time.RFC3339Nano, s)
			ok = e == nil
		case "run":
			s, _ := x.(string)
			ok = hexDigest(s)
		case "detection", "case":
			s, _ := x.(string)
			ok = refReference.MatchString(s)
		}
		if !ok {
			return false
		}
	}
	b, e := Canonical(v)
	return e == nil && len(b) <= 8192
}

func (m *refTables) live(now uint64) map[string]map[string]tableVectorRecord {
	out := map[string]map[string]tableVectorRecord{}
	for alias, rows := range m.rows {
		for key := range rows {
			if r, ok := m.get(alias, key, now); ok {
				if out[alias] == nil {
					out[alias] = map[string]tableVectorRecord{}
				}
				out[alias][key] = tableVectorRecord{Value: r.Value, ExpiresAtMS: r.ExpiresAtMS}
			}
		}
	}
	return out
}

func (m *refTables) apply(now uint64, ops []RecordOp) (RecordChanges, error) {
	out := RecordChanges{Results: []RecordResult{}, Conflicts: []RecordConflict{}}
	// Pass 1: schema, type and bound errors refuse the request.
	for _, op := range ops {
		s, ok := m.schemas[op.Table]
		if !ok {
			return out, Invalid
		}
		if op.TtlSeconds != 0 && (m.ttl(op.Table) == 0 || op.TtlSeconds > m.ttl(op.Table)) {
			return out, Invalid
		}
		if op.Op == "incr" && s.Columns[op.Column] != "number" || (op.Op == "put" || op.Op == "merge") && !m.accepts(op.Table, op.Value) {
			return out, Invalid
		}
	}
	// Pass 2: preconditions and counts against a scratch copy.
	scratch := map[string]map[string]tableVectorRecord{}
	for alias, rows := range m.rows {
		scratch[alias] = maps.Clone(rows)
	}
	next := &refTables{schemas: m.schemas, rows: scratch, etags: maps.Clone(m.etags), seq: m.seq}
	counts := map[string]int{}
	for alias := range m.schemas {
		counts[alias] = len(m.live(now)[alias])
	}
	for _, op := range ops {
		before, exists := next.get(op.Table, op.Key, now)
		switch {
		case op.IfAbsent && exists:
			out.Conflicts = append(out.Conflicts, RecordConflict{Table: op.Table, Key: op.Key, Reason: "exists"})
			continue
		case op.IfEtag != "" && !exists:
			out.Conflicts = append(out.Conflicts, RecordConflict{Table: op.Table, Key: op.Key, Reason: "absent"})
			continue
		case op.IfEtag != "" && op.IfEtag != before.Etag:
			out.Conflicts = append(out.Conflicts, RecordConflict{Table: op.Table, Key: op.Key, Reason: "etag_mismatch"})
			continue
		}
		if op.Op == "delete" {
			if exists {
				delete(next.rows[op.Table], op.Key)
				counts[op.Table]--
				out.Results = append(out.Results, RecordResult{Table: op.Table, Key: op.Key, Action: "delete"})
			} else {
				out.Results = append(out.Results, RecordResult{Table: op.Table, Key: op.Key, Action: "noop"})
			}
			continue
		}
		if s := m.schemas[op.Table]; !exists && s.MaxRecords != 0 {
			if counts[op.Table] >= int(s.MaxRecords) {
				out.Conflicts = append(out.Conflicts, RecordConflict{Table: op.Table, Key: op.Key, Reason: "table_full"})
				continue
			}
			counts[op.Table]++
		}
		value := Object{}
		if exists && op.Op != "put" {
			value = maps.Clone(before.Value)
		}
		switch op.Op {
		case "put":
			value = op.Value
		case "merge":
			maps.Copy(value, op.Value)
		case "incr":
			n, _ := value[op.Column].(float64)
			value[op.Column] = n + *op.By
		}
		if !next.accepts(op.Table, value) {
			return RecordChanges{}, Invalid
		}
		ttl := next.ttl(op.Table)
		if op.TtlSeconds != 0 {
			ttl = op.TtlSeconds
		}
		expires := uint64(0)
		if ttl != 0 {
			expires = now + uint64(time.Duration(ttl)*time.Second/time.Millisecond)
		}
		if exists && m.schemas[op.Table].TtlFrom == "create" {
			expires = before.ExpiresAtMS
		}
		next.seq++
		etag := Hash([]byte("etag" + strconv.Itoa(next.seq)))
		if next.etags[etag] {
			return RecordChanges{}, Invalid
		}
		next.etags[etag] = true
		next.put(op.Table, op.Key, tableVectorRecord{Value: value, Etag: etag, ExpiresAtMS: expires})
		out.Results = append(out.Results, RecordResult{Table: op.Table, Key: op.Key, Etag: etag, Value: value, Action: op.Op})
	}
	if len(out.Conflicts) > 0 {
		return RecordChanges{Results: []RecordResult{}, Conflicts: out.Conflicts}, nil
	}
	out.OK = true
	m.rows, m.etags, m.seq = next.rows, next.etags, next.seq
	return out, nil
}
