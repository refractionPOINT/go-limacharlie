package limacharlie

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// A push with SyncOptions.ContinuePastRefusedRecords set goes on past a hive
// record the API refuses, instead of stopping there, and reports every record
// it did not write in a SyncPushReport.
//
// "Refused" means the API judged that one record: a 400 (or 422) carrying one
// of the API's verdict codes (INVALID, INVALID_RECORD, INVALID_EXPIRY_TIME) or
// the hive's validation envelope, that it does not mark as worth retrying. Anything else (a 5xx, a rate limit,
// missing permissions, a concurrent writer, an answer that is not the API's
// JSON, a failure reading the hive) still stops the push and is returned as
// its error, as without the option: a later attempt could get past it, and
// going on would apply the rest of a config to an org the push cannot see
// clearly. In a forced push, a record that is already gone when it is
// removed (RECORD_NOT_FOUND) counts as removed.
//
// A record that depends on a record refused or skipped earlier in the push is
// not written either, and is reported as skipped. The dependencies sync knows
// are:
//   - a workflow_policy record names records by plain slug (see
//     workflowPolicyReferences);
//   - any hive record names another one with a `hive://<hive>/<key>` string.
//
// Hives are applied in KnownHives order, which puts the records that others
// use first, so the record used is usually reached before the one using it;
// a reference to a record applied later (of a later hive, or later by name in
// the same hive) is not caught, and the hive judges it. The
// secret, yara and lookup records are the exception: the sections before the
// hives (extensions, D&R rules, outputs and so on) use them too, and sync
// cannot tell which, so a refused write of one of those still stops the push,
// as without the option (a refused removal of one leaves it in place, which
// breaks nothing, and is reported). In a forced push every removal waits until
// every hive is written; they run in the reverse of the hive order, except
// that a stale record is removed before the stale records it uses, so a record
// is not removed while a record that stays in the org (refused or skipped, in
// a write or its own removal) still uses it through its stored version. The
// exception is records that use each other (a cycle): they are removed in
// hive order, so when one's removal is refused, the ones before it are gone.

// Values of SyncRefusedRecord.Operation and SyncSkippedRecord.Operation.
const (
	SyncRecordAdd    = "add"
	SyncRecordUpdate = "update"
	SyncRecordRemove = "remove"
)

// SyncRefusedRecord is a hive record the API refused to write or remove.
type SyncRefusedRecord struct {
	Hive string `json:"hive"`
	Key  string `json:"key"`
	// Operation is SyncRecordAdd, SyncRecordUpdate or SyncRecordRemove.
	Operation string `json:"operation"`
	// Code is the most specific code the API gave: the hive's own code when
	// the message starts with one (`[some_reason] ...`) or the
	// validation envelope names one (`policy_enum`), else the API error code
	// (`INVALID`).
	Code string `json:"code"`
	// Error is the API's message.
	Error string `json:"error"`
}

// SyncSkippedRecord is a hive record the push did not write or remove because
// a record it depends on was refused or skipped.
type SyncSkippedRecord struct {
	Hive      string `json:"hive"`
	Key       string `json:"key"`
	Operation string `json:"operation"`
	// DependsOn names, as <hive>/<key>, the refused or skipped records that
	// held this one back.
	DependsOn []string `json:"depends_on"`
}

// SyncPushReport lists the hive records a push did not apply. Both lists are
// empty (never nil) when every record was applied, and always empty without
// SyncOptions.ContinuePastRefusedRecords. Records are listed in the order the
// push reached them.
type SyncPushReport struct {
	Refused []SyncRefusedRecord `json:"refused"`
	Skipped []SyncSkippedRecord `json:"skipped"`
}

// IsPartial reports whether some record of the config was not applied.
func (r SyncPushReport) IsPartial() bool {
	return len(r.Refused) != 0 || len(r.Skipped) != 0
}

// ErrSyncRecordsNotApplied is what SyncPush returns, wrapped in a
// *SyncRecordsNotAppliedError, when ContinuePastRefusedRecords is set and some
// records were not applied. SyncPushWithReport returns no error then: the
// report says it.
var ErrSyncRecordsNotApplied = errors.New("some records were not applied")

// SyncRecordsNotAppliedError carries the report of a partial push to callers
// of SyncPush, which has no report to return it in, so that a partial push is
// never mistaken for a complete one.
type SyncRecordsNotAppliedError struct {
	Report SyncPushReport
}

func (e *SyncRecordsNotAppliedError) Error() string {
	return e.Report.Summary()
}

func (e *SyncRecordsNotAppliedError) Unwrap() error { return ErrSyncRecordsNotApplied }

// maxSummaryRecords bounds how many records Summary names; the report holds
// them all.
const maxSummaryRecords = 20

// maxSummaryMessageLen bounds each message Summary quotes, and
// maxSummaryDependsOn the records it names for one skipped record.
const (
	maxSummaryMessageLen = 256
	maxSummaryDependsOn  = 5
)

// Summary is a one-line description of the records not applied, naming the
// first maxSummaryRecords.
func (r SyncPushReport) Summary() string {
	parts := make([]string, 0, maxSummaryRecords+1)
	total := len(r.Refused) + len(r.Skipped)
	for _, rr := range r.Refused {
		if len(parts) == maxSummaryRecords {
			break
		}
		msg := rr.Error
		if len(msg) > maxSummaryMessageLen {
			msg = strings.ToValidUTF8(msg[:maxSummaryMessageLen], "") + "..."
		}
		parts = append(parts, fmt.Sprintf("%s/%s refused (%s): %s", rr.Hive, rr.Key, rr.Code, msg))
	}
	for _, s := range r.Skipped {
		if len(parts) == maxSummaryRecords {
			break
		}
		deps := s.DependsOn
		if len(deps) > maxSummaryDependsOn {
			deps = append(append([]string{}, deps[:maxSummaryDependsOn]...), fmt.Sprintf("+%d more", len(s.DependsOn)-maxSummaryDependsOn))
		}
		parts = append(parts, fmt.Sprintf("%s/%s skipped (depends on %s)", s.Hive, s.Key, strings.Join(deps, ", ")))
	}
	if more := total - len(parts); more > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", more))
	}
	return fmt.Sprintf("%d record(s) refused and %d skipped: %s", len(r.Refused), len(r.Skipped), strings.Join(parts, "; "))
}

// syncPushState is what a push that continues past refusals tracks across
// hives: the report, and the records that stay as they are in the org (held)
// with what their stored version calls or uses.
type syncPushState struct {
	report SyncPushReport
	// held: "<hive>/<key>" of every record refused or skipped in this push.
	held map[string]bool
	// heldRefs: for each held record, the records its stored version (the one
	// that stays in the org) calls or uses, as "<hive>/<key>".
	heldRefs map[string][]string
}

func newSyncPushState() *syncPushState {
	return &syncPushState{
		report:   SyncPushReport{Refused: []SyncRefusedRecord{}, Skipped: []SyncSkippedRecord{}},
		held:     map[string]bool{},
		heldRefs: map[string][]string{},
	}
}

func (s *syncPushState) hold(hive, key string, stored *SyncHiveData) {
	id := hive + "/" + key
	s.held[id] = true
	if stored != nil {
		s.heldRefs[id] = recordReferences(hive, key, stored.Data)
	}
}

func (s *syncPushState) refuse(hive, key, operation, code, msg string, stored *SyncHiveData) {
	id := hive + "/" + key
	if s.held[id] {
		return // a record is reported once
	}
	s.hold(hive, key, stored)
	s.report.Refused = append(s.report.Refused, SyncRefusedRecord{Hive: hive, Key: key, Operation: operation, Code: code, Error: msg})
}

func (s *syncPushState) skip(hive, key, operation string, dependsOn []string, stored *SyncHiveData) {
	id := hive + "/" + key
	if s.held[id] {
		return
	}
	s.hold(hive, key, stored)
	s.report.Skipped = append(s.report.Skipped, SyncSkippedRecord{Hive: hive, Key: key, Operation: operation, DependsOn: dependsOn})
}

// heldWriteDeps returns the held records that the desired version of a record
// calls or uses: a write of the record must wait for them.
func (s *syncPushState) heldWriteDeps(hive, key string, data map[string]interface{}) []string {
	var out []string
	for _, ref := range recordReferences(hive, key, data) {
		if s.held[ref] {
			out = append(out, ref)
		}
	}
	return out
}

// heldUsers returns the held records whose stored version calls or uses
// hive/key: removing it would break them.
func (s *syncPushState) heldUsers(hive, key string) []string {
	id := hive + "/" + key
	var out []string
	for user, refs := range s.heldRefs {
		for _, ref := range refs {
			if ref == id {
				out = append(out, user)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// hiveRefRe is a reference to a hive record in a record's data:
// hive://<hive>/<key>.
var hiveRefRe = regexp.MustCompile(`hive://([A-Za-z0-9_.-]+)/([^\s"'\x60/\[\]{}(),]+)`)

// workflowPolicyReferences returns the records a workflow_policy record uses
// by plain name rather than hive://: the workflow source it approves (same
// key), its shared connections, tables and fleets, the tests record when it requires
// tests (same key), and its AI agents. Fields of the wrong shape are ignored:
// the hive refuses such a policy anyway.
func workflowPolicyReferences(key string, data map[string]interface{}) []string {
	var out []string
	if ValidWorkflowName(key) {
		out = append(out, WorkflowHive+"/"+key)
	}
	field := func(name string) (interface{}, bool) {
		v, ok := data[name]
		return v, ok && v != nil
	}
	// eachEntry calls fn for each key/value of a mapping, whatever form the
	// configuration decoded it to (JSON, YAML or Dict).
	eachEntry := func(v interface{}, fn func(k string, v interface{})) {
		switch m := v.(type) {
		case map[string]interface{}:
			for k, e := range m {
				fn(k, e)
			}
		case Dict:
			for k, e := range m {
				fn(k, e)
			}
		case map[string]string:
			for k, e := range m {
				fn(k, e)
			}
		case map[interface{}]interface{}:
			for k, e := range m {
				if s, ok := k.(string); ok {
					fn(s, e)
				}
			}
		}
	}
	slugRef := func(hive string, v interface{}) {
		if s, ok := v.(string); ok && ValidWorkflowName(s) {
			out = append(out, hive+"/"+s)
		}
	}
	if v, ok := field("shared_connections"); ok {
		eachEntry(v, func(_ string, slug interface{}) { slugRef(WorkflowConnectionHive, slug) })
	}
	if v, ok := field("tables"); ok {
		eachEntry(v, func(slug string, _ interface{}) { slugRef(WorkflowTableHive, slug) })
	}
	if v, ok := field("fleets"); ok {
		eachEntry(v, func(slug string, _ interface{}) { slugRef(WorkflowFleetHive, slug) })
	}
	if v, ok := field("require_tests"); ok {
		if b, isBool := v.(bool); isBool && b && ValidWorkflowName(key) {
			out = append(out, WorkflowLibraryHive+"/"+key)
		}
	}
	if v, ok := field("ai_agents"); ok {
		switch l := v.(type) {
		case []interface{}:
			for _, e := range l {
				slugRef("ai_agent", e)
			}
		case []string:
			for _, e := range l {
				slugRef("ai_agent", e)
			}
		}
	}
	return out
}

// recordReferences returns, as "<hive>/<key>" sorted and without duplicates,
// the records that record hive/key uses: what a workflow_policy record names
// by plain slug (workflowPolicyReferences), and every hive://<hive>/<key> its
// data names. A record never depends on itself.
func recordReferences(hive, key string, data map[string]interface{}) []string {
	seen := map[string]bool{}
	add := func(ref string) {
		if ref != hive+"/"+key {
			seen[ref] = true
		}
	}
	if hive == WorkflowPolicyHive {
		for _, ref := range workflowPolicyReferences(key, data) {
			add(ref)
		}
	}
	if hive == WorkflowDelegationHive {
		// A delegation lets other organizations start the local workflows
		// it names.
		if m, ok := data["remote_workflows"].(map[string]interface{}); ok {
			for name := range m {
				if ValidWorkflowName(name) {
					add(WorkflowHive + "/" + name)
				}
			}
		}
	}
	var walk func(v interface{})
	walk = func(v interface{}) {
		switch t := v.(type) {
		case string:
			for _, m := range hiveRefRe.FindAllStringSubmatch(t, -1) {
				add(m[1] + "/" + m[2])
			}
		case map[string]interface{}:
			for _, e := range t {
				walk(e)
			}
		case Dict:
			for _, e := range t {
				walk(e)
			}
		case map[interface{}]interface{}:
			for _, e := range t {
				walk(e)
			}
		case []interface{}:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(data)
	out := make([]string, 0, len(seen))
	for ref := range seen {
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

// lcErrorCodeRe reads the API error code at the start of an error message:
// "lc_error_code:<CODE> - <message>".
var lcErrorCodeRe = regexp.MustCompile(`^lc_error_code:([A-Za-z0-9_]+)(?:\s+-\s+)?`)

// hiveReasonCodeRe reads the hive's own code at the start of the message
// after the API code, or right after its "<hive>/<key>: " prefix:
// "cloudsec_query/x: [some_reason] ...".
var hiveReasonCodeRe = regexp.MustCompile(`^(?:[^:]*: )?\[([a-z][a-z0-9_]*)\]`)

// verdictCodes are the API error codes that judge a record's content. Every
// other code (missing permissions, a concurrent writer, a rate limit, the
// deployment) stops the push, as without the option.
var verdictCodes = map[string]bool{
	"INVALID":             true,
	"INVALID_RECORD":      true,
	"INVALID_EXPIRY_TIME": true,
}

// apiErrorCode returns the lc_error_code an API error carries, or "".
func apiErrorCode(err error) string {
	var restErr RESTError
	if !errors.As(err, &restErr) {
		return ""
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(restErr.body), &body) != nil {
		return ""
	}
	if m := lcErrorCodeRe.FindStringSubmatch(strings.TrimSpace(body.Error)); m != nil {
		return m[1]
	}
	return ""
}

// recordRefusal reports whether err is the API refusing one record, and with
// which code and message: a 400 or 422 carrying the API's error code (or the
// hive's validation envelope), not marked retriable, whose code is one of
// verdictCodes. See the top of this file.
func recordRefusal(err error) (code string, msg string, ok bool) {
	var restErr RESTError
	if !errors.As(err, &restErr) {
		return "", "", false
	}
	if status := restErr.StatusCode(); status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		// 401/403: the credentials; 404: the route; 408/429: transient.
		return "", "", false
	}
	var body struct {
		Error     *string `json:"error"`
		ErrorCode string  `json:"error_code"`
		Retry     *bool   `json:"retry"`
	}
	if json.Unmarshal([]byte(restErr.body), &body) != nil || body.Error == nil {
		return "", "", false
	}
	if body.Retry != nil && *body.Retry {
		return "", "", false
	}
	msg = strings.TrimSpace(*body.Error)
	if body.ErrorCode != "" {
		// The hive's validation envelope: {"error_code", "error", "path"}.
		return body.ErrorCode, msg, true
	}
	m := lcErrorCodeRe.FindStringSubmatch(msg)
	if m == nil || !verdictCodes[m[1]] {
		// Not the API's verdict on a record (a gateway answer such as
		// "site not found"), or one that is not about the record.
		return "", "", false
	}
	code = m[1]
	if r := hiveReasonCodeRe.FindStringSubmatch(msg[len(m[0]):]); r != nil {
		code = r[1]
	}
	return code, msg, true
}

// SyncPushWithReport is SyncPush that also returns the report of the records
// it did not apply. With SyncOptions.ContinuePastRefusedRecords set, a refused
// record does not stop the push and the error is nil when refusals are all
// that happened: check report.IsPartial(). Without it the report is always
// empty and the push stops at the first refused write, as SyncPush always did.
func (org *Organization) SyncPushWithReport(conf OrgConfig, options SyncOptions) ([]OrgSyncOperation, SyncPushReport, error) {
	var state *syncPushState
	if options.ContinuePastRefusedRecords {
		state = newSyncPushState()
	}
	ops, err := org.syncPush(conf, options, state)
	report := SyncPushReport{Refused: []SyncRefusedRecord{}, Skipped: []SyncSkippedRecord{}}
	if state != nil {
		report = state.report
	}
	return ops, report, err
}

// SyncPushFromFilesWithReport is SyncPushFromFiles with the report of
// SyncPushWithReport.
func (org *Organization) SyncPushFromFilesWithReport(rootConfigFile string, options SyncOptions) ([]OrgSyncOperation, SyncPushReport, error) {
	conf, err := loadSyncPushFiles(rootConfigFile, options)
	if err != nil {
		return nil, SyncPushReport{Refused: []SyncRefusedRecord{}, Skipped: []SyncSkippedRecord{}}, err
	}
	return org.SyncPushWithReport(conf, options)
}
