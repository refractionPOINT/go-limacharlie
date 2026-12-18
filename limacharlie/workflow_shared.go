package limacharlie

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

// Shared workflow records (experimental). Three hives hold what several
// workflows share. Like the workflow hives they are served only where
// Workflows are enabled, their record names are slugs, and they reuse the
// existing permissions (no new permission name):
//
//   - workflow_connection: a named connection (host, secret reference, kind)
//     a policy grants through SharedConnections. It takes the
//     workflow_policy.* permissions, plus read access to every secret it
//     names. It never holds secret material: rotate by replacing the
//     secret's value.
//   - workflow_library: test cases, templates and canvas layouts. It takes
//     the workflow.* permissions. Its content is data, never run.
//   - workflow_table: the schema of a shared typed table a policy grants
//     through Tables. It takes the workflow_policy.* permissions. Rows are
//     read and changed with WorkflowSearchRecords and WorkflowChangeRecord.
const (
	// WorkflowConnectionHive holds shared connections.
	WorkflowConnectionHive = "workflow_connection"
	// WorkflowLibraryHive holds test cases, templates and canvas layouts.
	WorkflowLibraryHive = "workflow_library"
	// WorkflowTableHive holds shared table schemas.
	WorkflowTableHive = "workflow_table"
)

// The kinds of workflow_library record.
const (
	// WorkflowLibraryTests holds a workflow's test cases. Its record is named
	// after the workflow (Workflow).
	WorkflowLibraryTests = "tests"
	// WorkflowLibraryTemplate is a reusable source fragment, under a name
	// the author chooses. Shared only by being stored; nothing uses it
	// implicitly.
	WorkflowLibraryTemplate = "template"
	// WorkflowLibraryCanvas is the editor layout of a workflow (Workflow).
	WorkflowLibraryCanvas = "canvas"
)

// The column types of a workflow_table. A detection, case or run column
// holds the item's id as a string; a timestamp is an RFC 3339 string.
const (
	WorkflowColumnString    = "string"
	WorkflowColumnNumber    = "number"
	WorkflowColumnBoolean   = "boolean"
	WorkflowColumnTimestamp = "timestamp"
	WorkflowColumnDetection = "detection"
	WorkflowColumnCase      = "case"
	WorkflowColumnRun       = "run"
)

const (
	// WorkflowMaxLibraryBytes bounds a workflow_library record's content.
	WorkflowMaxLibraryBytes = 256 * 1024

	// WorkflowMaxTableColumns bounds a workflow_table's columns.
	WorkflowMaxTableColumns = 32
	// WorkflowMinTableTTL and WorkflowMaxTableTTL bound a table's
	// ttl_seconds, the longest a row may be kept.
	WorkflowMinTableTTL = 60
	WorkflowMaxTableTTL = 2592000
)

// WorkflowSharedConnection is a workflow_connection record: a connection as
// a policy declares it inline (WorkflowConnection) plus an optional
// TestSecret, a separate credential used only by WorkflowPreviewRead in the
// test environment. The hive checks that the writer may read every secret
// named.
type WorkflowSharedConnection struct {
	WorkflowConnection
	// TestSecret is hive://secret/<name>, of the same kind as Secret.
	// Optional.
	TestSecret string `json:"test_secret,omitempty"`
}

// WorkflowLibraryItem is a workflow_library record.
type WorkflowLibraryItem struct {
	// Kind is one of the WorkflowLibrary* kinds.
	Kind string `json:"kind"`
	// Content is a JSON object, as text: test cases (see WorkflowTests), a
	// template or a canvas. It never holds a credential or a secret
	// reference, and is never run.
	Content string `json:"content"`
	// Workflow is the workflow the record is for. Required for tests and
	// canvas.
	Workflow string `json:"workflow,omitempty"`
}

// WorkflowTests references a suite in an immutable package.
type WorkflowTests struct {
	Version        int    `json:"version"`
	ArtifactSHA256 string `json:"artifact_sha256"`
	SuiteSHA256    string `json:"suite_sha256"`
}

// WorkflowTable is a workflow_table record: a shared typed table's schema.
type WorkflowTable struct {
	// Columns maps a column slug to one of the WorkflowColumn* types (1 to
	// WorkflowMaxTableColumns).
	Columns map[string]string `json:"columns"`
	// TTLSeconds is how long a row may be kept (60 to 2592000). A put asks
	// for at most this.
	TTLSeconds int `json:"ttl_seconds"`
}

// WorkflowSharedRecord is a shared record as read, with its version.
type WorkflowSharedRecord[T any] struct {
	Name   string
	Data   T
	UsrMtd UsrMtd
	// ETag is the record's version: pass it back to update it.
	ETag string
	// WriteVersion is the opaque committed version for workflow and workflow_policy.
	WriteVersion string
	GUID         string
}

// encoding/json also accepts case-folded aliases, including Unicode ones.
func workflowExactJSON(v any, typ reflect.Type) bool {
	if v == nil {
		return false
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch x := v.(type) {
	case wf.Object:
		if typ.Kind() == reflect.Map {
			for _, item := range x {
				if !workflowExactJSON(item, typ.Elem()) {
					return false
				}
			}
			return true
		}
		if typ.Kind() != reflect.Struct {
			return false
		}
		fields := reflect.VisibleFields(typ)
		for k, item := range x {
			found := false
			for _, f := range fields {
				if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == k && name != "" && name != "-" {
					found = workflowExactJSON(item, f.Type)
					break
				}
			}
			if !found {
				return false
			}
		}
	case []any:
		if typ.Kind() != reflect.Slice {
			return false
		}
		for _, item := range x {
			if !workflowExactJSON(item, typ.Elem()) {
				return false
			}
		}
	}
	return true
}

// workflowStrictDecode decodes one JSON object into out, refusing unknown
// fields, duplicate keys and trailing data.
func workflowStrictDecode(raw []byte, out any) error {
	parsed, err := wf.Parse(raw)
	if _, ok := parsed.(wf.Object); err != nil || !ok || !workflowExactJSON(parsed, reflect.TypeOf(out)) {
		return errors.New("must be a JSON object with exact field names and no nulls")
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return errors.New("holds a field that is unknown or of the wrong type")
	}
	if dec.More() {
		return errors.New("must hold one JSON object")
	}
	return nil
}

func workflowDataJSON(d Dict) ([]byte, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, errors.New("cannot be encoded as JSON")
	}
	return raw, nil
}

// ValidateWorkflowSharedConnection checks a workflow_connection record
// locally: the same host, kind, header and token URL rules as a policy
// connection, secret references only, and no other field. A policy that
// uses it must also list its host (and token URL host) in http_hosts.
func ValidateWorkflowSharedConnection(c WorkflowSharedConnection) error {
	if err := c.WorkflowConnection.validate("connection", nil); err != nil {
		return err
	}
	if c.TestSecret != "" {
		if c.TestSecret == c.Secret {
			return ErrWorkflowRequest
		}
		if err := workflowSecretRef("connection.test_secret", c.TestSecret); err != nil {
			return err
		}
	}
	return nil
}

// ValidateWorkflowTable checks a workflow_table record locally.
func ValidateWorkflowTable(t WorkflowTable) error {
	if len(t.Columns) == 0 || len(t.Columns) > WorkflowMaxTableColumns {
		return fmt.Errorf("columns must hold 1 to %d columns", WorkflowMaxTableColumns)
	}
	for name, typ := range t.Columns {
		if !workflowNameRe.MatchString(name) {
			return fmt.Errorf("a column name must match %s", workflowNameRe.String())
		}
		switch typ {
		case WorkflowColumnString, WorkflowColumnNumber, WorkflowColumnBoolean, WorkflowColumnTimestamp,
			WorkflowColumnDetection, WorkflowColumnCase, WorkflowColumnRun:
		default:
			return fmt.Errorf("columns.%s must be string, number, boolean, timestamp, detection, case or run", name)
		}
	}
	if t.TTLSeconds < WorkflowMinTableTTL || t.TTLSeconds > WorkflowMaxTableTTL {
		return fmt.Errorf("ttl_seconds must be %d to %d", WorkflowMinTableTTL, WorkflowMaxTableTTL)
	}
	return nil
}

func workflowRowNumber(v any) bool {
	// encoding/json silently writes an empty json.Number as 0.
	if n, ok := v.(json.Number); ok {
		if n == "" {
			return false
		}
	} else {
		switch reflect.TypeOf(v).Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		default:
			return false
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	n, err := wf.Parse(b)
	_, ok := n.(float64)
	return err == nil && ok
}

// ValidateWorkflowTableRow checks a row's value against a table's schema:
// all columns are required. Timestamps use RFC 3339, run IDs are SHA-256
// digests, and detection and case references use the engine ID alphabet.
// Errors name the column, never the value.
func ValidateWorkflowTableRow(t WorkflowTable, value map[string]any) error {
	if b, e := wf.Canonical(value); e != nil || len(b) > 8192 || len(value) != len(t.Columns) || ValidateWorkflowTable(t) != nil {
		return ErrWorkflowRequest
	}
	for col, v := range value {
		typ, ok := t.Columns[col]
		if !ok {
			return fmt.Errorf("value.%s is not a column of the table", col)
		}
		if v == nil || workflowProtected.MatchString(col) {
			return ErrWorkflowRequest
		}
		bad := false
		switch typ {
		case WorkflowColumnNumber:
			bad = !workflowRowNumber(v)
		case WorkflowColumnBoolean:
			_, isBool := v.(bool)
			bad = !isBool
		default:
			s, ok := v.(string)
			bad = !ok || !utf8.ValidString(s) || len(s) > 2048 || strings.Contains(s, "://") || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) || workflowProtected.MatchString(s)
			switch typ {
			case WorkflowColumnTimestamp:
				_, err := time.Parse(time.RFC3339Nano, s)
				bad = bad || err != nil
			case WorkflowColumnRun:
				bad = bad || !workflowSHA256Re.MatchString(s)
			case WorkflowColumnDetection, WorkflowColumnCase:
				bad = bad || !workflowIDRe.MatchString(s)
			}
		}
		if bad {
			return fmt.Errorf("value.%s must be a %s", col, typ)
		}
	}
	return nil
}

// ValidateWorkflowLibraryItem checks a workflow_library record named name
// locally: a known kind, content a JSON object of at most
// WorkflowMaxLibraryBytes with no repeated key, no Hive secret reference
// and no credentials or retired workflow fields; tests and canvas name their workflow, and
// a tests record is named after it and holds valid WorkflowTests. Errors
// never quote the content.
func ValidateWorkflowLibraryItem(name string, it WorkflowLibraryItem) error {
	if !ValidWorkflowName(name) {
		return fmt.Errorf("the record name must match %s", workflowNameRe.String())
	}
	switch it.Kind {
	case WorkflowLibraryTests, WorkflowLibraryCanvas:
		if !ValidWorkflowName(it.Workflow) {
			return fmt.Errorf("workflow is required for %s and must be a workflow name", it.Kind)
		}
	case WorkflowLibraryTemplate:
		if it.Workflow != "" && !ValidWorkflowName(it.Workflow) {
			return fmt.Errorf("workflow must be a workflow name")
		}
	default:
		return fmt.Errorf("kind must be tests, template or canvas")
	}
	if (it.Kind == WorkflowLibraryTests || it.Kind == WorkflowLibraryCanvas) && name != it.Workflow {
		return fmt.Errorf("a tests or canvas record must be named after its workflow")
	}
	if len(it.Content) == 0 || len(it.Content) > WorkflowMaxLibraryBytes || !utf8.ValidString(it.Content) {
		return fmt.Errorf("content must be a JSON object of 1 to %d bytes", WorkflowMaxLibraryBytes)
	}
	raw := []byte(it.Content)
	if !workflowObject(raw) {
		return fmt.Errorf("content must be a JSON object")
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return fmt.Errorf("content must be a JSON object")
	}

	if !workflowSafeAuthoring(decoded, false, false, true) {
		return fmt.Errorf("content contains credentials or retired workflow fields")
	}
	if it.Kind == WorkflowLibraryTests {
		var tests WorkflowTests
		if err := workflowStrictDecode(raw, &tests); err != nil {
			return fmt.Errorf("content %v", err)
		}
		return tests.validate()
	}
	return nil
}

func (t WorkflowTests) validate() error {
	if t.Version != 2 || !workflowSHA256Re.MatchString(t.ArtifactSHA256) || !workflowSHA256Re.MatchString(t.SuiteSHA256) {
		return ErrWorkflowRequest
	}
	return nil
}

func workflowSharedRead[T any](org *Organization, hive, name string, check func(T) error) (*WorkflowSharedRecord[T], error) {
	hd, err := org.workflowGet(hive, name)
	if err != nil {
		return nil, err
	}
	raw, err := workflowDataJSON(hd.Data)
	if err != nil {
		return nil, fmt.Errorf("%s/%s: the stored record %v", hive, name, err)
	}
	var out T
	if err := workflowStrictDecode(raw, &out); err != nil {
		return nil, fmt.Errorf("%s/%s: the stored record %v", hive, name, err)
	}
	if err := check(out); err != nil {
		return nil, fmt.Errorf("%s/%s: the stored record is invalid: %v", hive, name, err)
	}
	return &WorkflowSharedRecord[T]{Name: name, Data: out, UsrMtd: hd.UsrMtd, ETag: hd.SysMtd.Etag}, nil
}

func workflowSharedPut(org *Organization, hive, name string, v any, etag string, usrMtd *UsrMtd) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return workflowRequestError("the record cannot be encoded")
	}
	d := Dict{}
	if err := json.Unmarshal(raw, &d); err != nil {
		return workflowRequestError("the record cannot be encoded")
	}
	return org.workflowPut(hive, name, d, etag, usrMtd)
}

// WorkflowGetSharedConnection reads a workflow_connection record. Requires
// workflow_policy.get and workflow_policy.get.mtd.
func (org *Organization) WorkflowGetSharedConnection(name string) (*WorkflowSharedRecord[WorkflowSharedConnection], error) {
	return workflowSharedRead(org, WorkflowConnectionHive, name, ValidateWorkflowSharedConnection)
}

// WorkflowPutSharedConnection creates (etag "") or updates (at etag) a
// workflow_connection record, checked locally first. usrMtd nil keeps the
// stored metadata (a new record is enabled). Disabling or changing it fails
// closed the steps of every policy that uses it, from their next execution.
// Requires workflow_policy.set, workflow_policy.set.mtd and
// workflow_policy.get, plus read access to Secret and TestSecret.
func (org *Organization) WorkflowPutSharedConnection(name string, c WorkflowSharedConnection, etag string, usrMtd *UsrMtd) error {
	if err := ValidateWorkflowSharedConnection(c); err != nil {
		return workflowRequestError("%v", err)
	}
	return workflowSharedPut(org, WorkflowConnectionHive, name, c, etag, usrMtd)
}

// WorkflowGetLibraryItem reads a workflow_library record. Requires
// workflow.get and workflow.get.mtd.
func (org *Organization) WorkflowGetLibraryItem(name string) (*WorkflowSharedRecord[WorkflowLibraryItem], error) {
	return workflowSharedRead(org, WorkflowLibraryHive, name, func(it WorkflowLibraryItem) error {
		return ValidateWorkflowLibraryItem(name, it)
	})
}

// WorkflowPutLibraryItem creates (etag "") or updates (at etag) a
// workflow_library record, checked locally first
// (ValidateWorkflowLibraryItem). A tests record is named after its
// workflow. Requires workflow.set, workflow.set.mtd and workflow.get.
func (org *Organization) WorkflowPutLibraryItem(name string, it WorkflowLibraryItem, etag string, usrMtd *UsrMtd) error {
	if err := ValidateWorkflowLibraryItem(name, it); err != nil {
		return workflowRequestError("%v", err)
	}
	return workflowSharedPut(org, WorkflowLibraryHive, name, it, etag, usrMtd)
}

// WorkflowGetTable reads a workflow_table record. Requires
// workflow_policy.get and workflow_policy.get.mtd.
func (org *Organization) WorkflowGetTable(name string) (*WorkflowSharedRecord[WorkflowTable], error) {
	return workflowSharedRead(org, WorkflowTableHive, name, ValidateWorkflowTable)
}

// WorkflowPutTable creates (etag "") or updates (at etag) a workflow_table
// record, checked locally first. Requires workflow_policy.set,
// workflow_policy.set.mtd and workflow_policy.get.
func (org *Organization) WorkflowPutTable(name string, t WorkflowTable, etag string, usrMtd *UsrMtd) error {
	if err := ValidateWorkflowTable(t); err != nil {
		return workflowRequestError("%v", err)
	}
	return workflowSharedPut(org, WorkflowTableHive, name, t, etag, usrMtd)
}

// isWorkflowHive reports whether hive is one of the Workflows hives.
func isWorkflowHive(hive string) bool {
	switch hive {
	case WorkflowHive, WorkflowPolicyHive, WorkflowConnectionHive, WorkflowLibraryHive, WorkflowTableHive:
		return true
	}
	return false
}

// WithWorkflowSharedSync returns a copy of opts that also syncs, each
// independently, workflow_library records (library: workflow.get and
// workflow.get.mtd to fetch), workflow_connection records and workflow_table
// records (connections, tables: workflow_policy.get and
// workflow_policy.get.mtd to fetch). As with WithWorkflowSync, none of them
// joins KnownHives or SyncAll(). A push applies connections and tables
// before sources, and sources and the library before policies, so a policy
// that uses them is written last.
func WithWorkflowSharedSync(opts SyncOptions, library, connections, tables bool) SyncOptions {
	hives := make(map[string]bool, len(opts.SyncHives)+3)
	for k, v := range opts.SyncHives {
		hives[k] = v
	}
	if library {
		hives[WorkflowLibraryHive] = true
	}
	if connections {
		hives[WorkflowConnectionHive] = true
	}
	if tables {
		hives[WorkflowTableHive] = true
	}
	opts.SyncHives = hives
	return opts
}

// checkWorkflowSharedSyncConfig checks the shared hives of a sync
// configuration, and the references policies make to them.
func checkWorkflowSharedSyncConfig(conf OrgConfig, add func(path, code, msg string)) {
	decode := func(path string, d Dict, out any) bool {
		raw, err := workflowDataJSON(d)
		if err == nil {
			err = workflowStrictDecode(raw, out)
		}
		if err != nil {
			add(path+".data", "record_invalid", "the record "+err.Error())
			return false
		}
		return true
	}
	connections := map[string]WorkflowSharedConnection{}
	for name, rec := range conf.Hives[WorkflowConnectionHive] {
		path := "hives." + WorkflowConnectionHive + "." + name
		if !ValidWorkflowName(name) {
			add(path, "invalid_name", "the record name must match "+workflowNameRe.String())
		}
		var c WorkflowSharedConnection
		if !decode(path, rec.Data, &c) {
			continue
		}
		if err := ValidateWorkflowSharedConnection(c); err != nil {
			add(path+".data", "connection_invalid", err.Error())
			continue
		}
		connections[name] = c
	}
	tables := map[string]bool{}
	for name, rec := range conf.Hives[WorkflowTableHive] {
		path := "hives." + WorkflowTableHive + "." + name
		if !ValidWorkflowName(name) {
			add(path, "invalid_name", "the record name must match "+workflowNameRe.String())
		}
		var t WorkflowTable
		if !decode(path, rec.Data, &t) {
			continue
		}
		if err := ValidateWorkflowTable(t); err != nil {
			add(path+".data", "table_invalid", err.Error())
			continue
		}
		tables[name] = true
	}

	for name, rec := range conf.Hives[WorkflowLibraryHive] {
		path := "hives." + WorkflowLibraryHive + "." + name
		var it WorkflowLibraryItem
		if !decode(path, rec.Data, &it) {
			continue
		}
		if err := ValidateWorkflowLibraryItem(name, it); err != nil {
			add(path+".data", "library_invalid", err.Error())
			continue
		}

		if it.Workflow != "" {
			if _, inConfig := conf.Hives[WorkflowHive]; inConfig {
				if _, ok := conf.Hives[WorkflowHive][it.Workflow]; !ok {
					add(path, "source_not_in_config", "the configuration has no source for the workflow this record is for")
				}
			}
		}
	}
	_, haveConnections := conf.Hives[WorkflowConnectionHive]
	_, haveTables := conf.Hives[WorkflowTableHive]

	for name, rec := range conf.Hives[WorkflowPolicyHive] {
		path := "hives." + WorkflowPolicyHive + "." + name
		p, err := workflowPolicy(rec.Data, "")
		if err != nil {
			continue
		}
		hosts := map[string]bool{}
		for _, h := range p.HttpHosts {
			hosts[h] = true
		}
		for alias, slug := range p.SharedConnections {
			c, ok := connections[slug]
			if !ok {
				if haveConnections {
					add(path+".data.shared_connections."+alias, "connection_not_in_config", "the configuration has no valid workflow_connection record of that name")
				}
				continue
			}
			if err := c.WorkflowConnection.validate("shared_connections."+alias, hosts); err != nil {
				add(path+".data.shared_connections."+alias, "connection_host_not_allowed", err.Error())
			}
		}
		for slug := range p.Tables {
			if haveTables && !tables[slug] {
				add(path+".data.tables."+slug, "table_not_in_config", "the configuration has no valid workflow_table record of that name")
			}
		}
	}
}
