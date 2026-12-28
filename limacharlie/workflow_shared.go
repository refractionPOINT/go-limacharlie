package limacharlie

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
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
//     read with WorkflowSearchRecords and changed atomically with
//     WorkflowChangeRecords.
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
	// ttl_seconds, the longest a record is kept after its last write (or
	// its creation). WorkflowDefaultTableTTL applies when it is absent.
	WorkflowMinTableTTL     = wf.TableMinTTLSeconds
	WorkflowMaxTableTTL     = wf.TableMaxTTLSeconds
	WorkflowDefaultTableTTL = wf.TableDefaultTTLSeconds
	// WorkflowMaxTableRecords bounds max_records, which a never-expiring
	// table (ttl_seconds 0) requires.
	WorkflowMaxTableRecords = wf.TableMaxRecords
)

// WorkflowSharedConnection is a workflow_connection record: a connection as
// a policy declares it inline (WorkflowConnection) plus an optional
// TestSecret, a separate credential used only by WorkflowPreviewRead in the
// test environment, an optional IdempotencyHeader, and what the token service
// of an oauth2 connection is asked for. The hive checks that the writer may
// read every secret named.
type WorkflowSharedConnection struct {
	WorkflowConnection
	// TestSecret is hive://secret/<name>, of the same kind as Secret.
	// Optional.
	TestSecret string `json:"test_secret,omitempty"`
	// IdempotencyHeader is the request header in which the service takes an
	// idempotency key, such as Idempotency-Key. Set it only when the service
	// applies one request per value of it: an http.send@1 whose answer was
	// lost is then sent again under the same value, instead of waiting for a
	// person. Optional.
	IdempotencyHeader string `json:"idempotency_header,omitempty"`
	// Scope is the scope that an oauth2 connection asks its token service for,
	// such as https://graph.microsoft.com/.default. Optional.
	Scope string `json:"scope,omitempty"`
	// TokenParams has further form fields that the token service of an oauth2
	// connection needs, such as audience or resource: 1 to 8, and never a
	// credential, because this record is readable. Optional.
	TokenParams map[string]string `json:"token_params,omitempty"`
	// ClientAuth says where an oauth2 connection sends the client's ID and
	// secret: WorkflowClientAuthBody, the default, or WorkflowClientAuthBasic.
	ClientAuth string `json:"client_auth,omitempty"`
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

// WorkflowTable is a workflow_table record: a shared typed table's schema
// and retention, the contract's type. Columns maps a column slug to one of
// the WorkflowColumn* types (1 to WorkflowMaxTableColumns); a record may
// leave any column out, and present columns are typed. TtlSeconds is how long
// a record is kept: nil for the default (WorkflowDefaultTableTTL, 7 days), 0
// to never expire (then MaxRecords, 1 to WorkflowMaxTableRecords, is
// required) or WorkflowMinTableTTL to WorkflowMaxTableTTL; a write may ask
// for less, never more. TtlFrom is "write" (the default: each write restarts
// the TTL) or "create".
type WorkflowTable = wf.WorkflowTable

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

// workflowReplyDecode decodes one JSON object that the service answered. It
// leaves out the fields that out does not have, so an answer with a field of a
// later version still reads. The rest is checked as workflowStrictDecode does.
func workflowReplyDecode(raw []byte, out any) error {
	_, err := workflowReplyDecodeUnknown(raw, out)
	return err
}

// workflowReplyDecodeUnknown is workflowReplyDecode that also returns the paths
// of the fields it left out, in the form of wf.Project.
func workflowReplyDecodeUnknown(raw []byte, out any) ([]string, error) {
	parsed, err := wf.Parse(raw)
	if err != nil {
		return nil, errors.New("must be a JSON object")
	}
	unknown := map[string]bool{}
	known, err := wf.Canonical(workflowKnownFields(parsed, reflect.TypeOf(out), "", unknown))
	if err != nil {
		return nil, errors.New("must be a JSON object")
	}
	return slices.Sorted(maps.Keys(unknown)), workflowStrictDecode(known, out)
}

// workflowKnownFields returns v without the object fields that typ lacks, and
// adds their paths to unknown. A name that differs in case only is another
// field.
func workflowKnownFields(v any, typ reflect.Type, path string, unknown map[string]bool) any {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch x := v.(type) {
	case wf.Object:
		out := make(wf.Object, len(x))
		switch typ.Kind() {
		case reflect.Map:
			for k, item := range x {
				out[k] = workflowKnownFields(item, typ.Elem(), path+"/*", unknown)
			}
		case reflect.Struct:
			for _, f := range reflect.VisibleFields(typ) {
				name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if item, ok := x[name]; ok && name != "" && name != "-" {
					out[name] = workflowKnownFields(item, f.Type, path+"/"+name, unknown)
				}
			}
			for k := range x {
				if _, ok := out[k]; !ok {
					if !workflowFieldRe.MatchString(k) {
						k = "?" // a path is safe to log
					}
					unknown[path+"/"+k] = true
				}
			}
		default:
			return v
		}
		return out
	case []any:
		if typ.Kind() != reflect.Slice {
			return v
		}
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = workflowKnownFields(item, typ.Elem(), path+"/*", unknown)
		}
		return out
	}
	return v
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
// connection, secret references only, and what an oauth2 connection asks its
// token service for. A policy that uses it must also list its host (and token
// URL host) in http_hosts.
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
	if h := c.IdempotencyHeader; h != "" {
		credential := c.Header
		if credential == "" {
			credential = "Authorization"
		}
		if !workflowHeaderRe.MatchString(h) || workflowReservedHeader(h) || strings.EqualFold(h, credential) {
			return errors.New("connection.idempotency_header must be a header name that neither the client nor the credential uses")
		}
	}
	return c.validateTokenRequest()
}

const (
	workflowMaxTokenParams     = 8
	workflowMaxTokenFieldBytes = 1024
)

var (
	workflowTokenParamRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	// The service sets these fields itself, or they belong to another grant.
	workflowTokenFields = []string{"grant_type", "scope", "client_id", "username", "code", "code_verifier", "redirect_uri", "response_type"}
	// A name with one of these is that of a credential, which belongs into the secret.
	workflowCredentialFieldParts = []string{"secret", "password", "passwd", "passcode", "token", "assertion", "credential", "apikey", "privatekey", "signature"}
)

// validateTokenRequest checks what the token service of an oauth2 connection is asked for.
func (c WorkflowSharedConnection) validateTokenRequest() error {
	if c.Kind != WorkflowConnectionOAuth2 {
		if c.Scope != "" || len(c.TokenParams) != 0 || c.ClientAuth != "" {
			return errors.New("connection.scope, token_params and client_auth are only for oauth2 connections")
		}
		return nil
	}
	if c.Scope != "" && !workflowTokenText(c.Scope) {
		return fmt.Errorf("connection.scope must have at most %d bytes and no control character", workflowMaxTokenFieldBytes)
	}
	if c.ClientAuth != "" && c.ClientAuth != WorkflowClientAuthBody && c.ClientAuth != WorkflowClientAuthBasic {
		return errors.New("connection.client_auth must be body or basic")
	}
	if len(c.TokenParams) > workflowMaxTokenParams {
		return fmt.Errorf("connection.token_params must hold at most %d fields", workflowMaxTokenParams)
	}
	for _, name := range slices.Sorted(maps.Keys(c.TokenParams)) {
		lower := strings.ToLower(name)
		plain := strings.NewReplacer("_", "", "-", "", ".", "").Replace(lower)
		switch {
		case !workflowTokenParamRe.MatchString(name):
			return errors.New("connection.token_params: a name must start with a letter and hold at most 64 letters, digits, dots, hyphens and underscores")
		case slices.Contains(workflowTokenFields, strings.ReplaceAll(lower, "-", "_")):
			return fmt.Errorf("connection.token_params.%s must not be set here: the service sets the fields of the request itself", name)
		case slices.ContainsFunc(workflowCredentialFieldParts, func(part string) bool { return strings.Contains(plain, part) }):
			return fmt.Errorf("connection.token_params.%s must not be set here: its name is that of a credential, which belongs into the secret", name)
		case !workflowTokenText(c.TokenParams[name]):
			return fmt.Errorf("connection.token_params.%s must have 1 to %d bytes and no control character", name, workflowMaxTokenFieldBytes)
		}
	}
	return nil
}

func workflowTokenText(text string) bool {
	return text != "" && len(text) <= workflowMaxTokenFieldBytes && utf8.ValidString(text) &&
		!strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 || r == 0x7f })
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
		if wf.SecretName(name) {
			return fmt.Errorf("columns.%s names a secret: a table must not hold one", name)
		}
		switch typ {
		case WorkflowColumnString, WorkflowColumnNumber, WorkflowColumnBoolean, WorkflowColumnTimestamp,
			WorkflowColumnDetection, WorkflowColumnCase, WorkflowColumnRun:
		default:
			return fmt.Errorf("columns.%s must be string, number, boolean, timestamp, detection, case or run", name)
		}
	}
	if t.TtlSeconds != nil && *t.TtlSeconds != 0 && (*t.TtlSeconds < WorkflowMinTableTTL || *t.TtlSeconds > WorkflowMaxTableTTL) {
		return fmt.Errorf("ttl_seconds must be 0 or %d to %d", WorkflowMinTableTTL, WorkflowMaxTableTTL)
	}
	never := t.TtlSeconds != nil && *t.TtlSeconds == 0
	if never != (t.MaxRecords != 0) {
		return fmt.Errorf("max_records is required when ttl_seconds is 0 and refused otherwise")
	}
	if t.MaxRecords > WorkflowMaxTableRecords {
		return fmt.Errorf("max_records must be 1 to %d", WorkflowMaxTableRecords)
	}
	if t.TtlFrom != "" && t.TtlFrom != "write" && t.TtlFrom != "create" {
		return fmt.Errorf("ttl_from must be write or create")
	}
	// The contract checks the same record, so the SDK and the service agree.
	if raw, err := wf.Canonical(t); err != nil || wf.Validate("WorkflowTable", raw) != nil {
		return fmt.Errorf("invalid workflow_table record")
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
// any column may be absent (even all of them), and every present column has
// its type. A string is any UTF-8 text. Timestamps use RFC 3339, run IDs are
// SHA-256 digests, and detection and case references use the engine ID
// alphabet. Errors name the column, never the value.
func ValidateWorkflowTableRow(t WorkflowTable, value map[string]any) error {
	if b, e := wf.Canonical(value); e != nil || value == nil || len(b) > 8192 || len(value) > len(t.Columns) || ValidateWorkflowTable(t) != nil {
		return ErrWorkflowRequest
	}
	for col, v := range value {
		typ, ok := t.Columns[col]
		if !ok {
			return fmt.Errorf("value.%s is not a column of the table", col)
		}
		if v == nil {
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
			bad = !ok || !utf8.ValidString(s)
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
	return org.workflowPut(hive, name, d, reflect.TypeOf(v), etag, usrMtd)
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
