package limacharlie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

const (
	// WorkflowHive holds one record per workflow: a v3 candidate and profiles.
	// Reading needs workflow.get and workflow.get.mtd; writing needs
	// workflow.set and workflow.set.mtd; removing needs workflow.del.
	WorkflowHive = "workflow"
	// WorkflowPolicyHive holds one policy per workflow, under the same name.
	// Reading needs workflow_policy.get and workflow_policy.get.mtd; writing
	// needs workflow_policy.set and workflow_policy.set.mtd (and read access
	// to the secret a policy binds as its identity); removing needs
	// workflow_policy.del.
	WorkflowPolicyHive = "workflow_policy"
)

// OptInSyncHives are hives sync handles when a caller names them in
// SyncOptions.SyncHives, but that are deliberately not in KnownHives or
// SyncAll(): they exist only in regions where their product is enabled, and
// a "sync everything" run must not start reading them on its own. They are
// applied after every KnownHives hive, in this order: shared connections and
// tables, sources, the library and the policies that use them.
var OptInSyncHives = []string{
	WorkflowConnectionHive,
	WorkflowTableHive,
	WorkflowHive,
	WorkflowLibraryHive,
	WorkflowPolicyHive,
}

var ErrWorkflowRecordChanged = errors.New("workflow record changed (ETAG_MISMATCH)")
var ErrWorkflowRecordExists = errors.New("workflow record already exists (ETAG_MISMATCH)")

type WorkflowPolicy = wf.Policy
type WorkflowCandidate = wf.WorkflowRecord
type WorkflowProfile = wf.Profile

func workflowObject(raw []byte) bool {
	v, e := wf.Parse(raw)
	_, ok := v.(wf.Object)
	return e == nil && ok
}

func workflowEqual(a, b any) bool {
	x, e := wf.Canonical(a)
	y, f := wf.Canonical(b)
	return e == nil && f == nil && bytes.Equal(x, y)
}

// ParseWorkflowCandidate rejects ambiguous fields before converting to Go maps.
func ParseWorkflowCandidate(raw []byte, oid string) (WorkflowCandidate, error) {
	var c WorkflowCandidate
	fail := func() (WorkflowCandidate, error) { return WorkflowCandidate{}, ErrWorkflowRequest }
	if len(raw) > 3<<20 || !workflowObject(raw) || json.Unmarshal(raw, &c) != nil || wf.Validate("WorkflowRecord", raw) != nil {
		return fail()
	}
	v, _ := wf.Parse(raw)
	m := v.(wf.Object)
	profiles, ok := m["profiles"].(wf.Object)
	if !ok {
		return fail()
	}
	for name, p := range c.Profiles {
		fields, ok := profiles[name].(wf.Object)
		b, _ := wf.Canonical(fields)
		if !ok || !ValidWorkflowName(name) || len(b) > 65536 {
			return fail()
		}
		for k, value := range fields {
			obj, ok := value.(wf.Object)
			if !ok {
				return fail()
			}
			switch k {
			case "connections", "tables", "targets", "children", "agents":
			case "config":
				if !workflowSafeAuthoring(obj, true, false, true) {
					return fail()
				}
			default:
				return fail()
			}
		}
		for _, records := range []map[string]string{p.Connections, p.Tables} {
			for alias, record := range records {
				if !ValidWorkflowName(alias) || !ValidWorkflowName(record) {
					return fail()
				}
			}
		}
		// The schema checked the names of the records. An AI agent may have any name, such as "Triage 1".
		for alias := range p.Agents {
			if !ValidWorkflowName(alias) {
				return fail()
			}
		}
		for alias, target := range p.Targets {
			if !ValidWorkflowName(alias) || !ValidWorkflowOID(target) || target == oid {
				return fail()
			}
		}
		for alias, sha := range p.Children {
			if !ValidWorkflowName(alias) || !workflowSHA256Re.MatchString(sha) {
				return fail()
			}
		}
	}
	return c, nil
}

func workflowPolicyRefs(p wf.Object, oid string) bool {
	valid := func(x any) bool { s, _ := x.(string); return workflowSecretRef("secret", s) == nil }
	for _, k := range []string{"identity", "webhook_secret"} {
		if v, ok := p[k]; ok && !valid(v) {
			return false
		}
	}
	targets, _ := p["targets"].(wf.Object)
	for key, x := range targets {
		t, _ := x.(wf.Object)
		s, _ := t["oid"].(string)
		if !ValidWorkflowName(key) || !ValidWorkflowOID(s) || s == oid || !valid(t["api_key"]) {
			return false
		}
	}
	conns, _ := p["connections"].(wf.Object)
	for key, x := range conns {
		c, _ := x.(wf.Object)
		if !ValidWorkflowName(key) || !valid(c["secret"]) {
			return false
		}
	}
	return true
}

// ParseWorkflowPolicy checks a complete policy to write, with the constraints
// of the service. A setting that could never have an effect is refused too, and
// the error says what it needs. One that is stored already can be older than
// that rule: WorkflowGetPolicy reads it.
func ParseWorkflowPolicy(raw []byte, oid string) (wf.Policy, error) {
	if len(raw) <= 1<<20 {
		if p, e := wf.Decode[wf.Policy](raw); e == nil {
			if e := workflowEffectiveSettings(p); e != nil {
				return wf.Policy{}, e
			}
		}
	}
	return parseStoredWorkflowPolicy(raw, oid)
}

func parseStoredWorkflowPolicy(raw []byte, oid string) (wf.Policy, error) {
	if len(raw) > 1<<20 {
		return wf.Policy{}, ErrWorkflowRequest
	}
	p, e := wf.Decode[wf.Policy](raw)
	type plain wf.Policy
	var check plain
	if e != nil || json.Unmarshal(raw, &check) != nil {
		return wf.Policy{}, ErrWorkflowRequest
	}
	m, _ := wf.Parse(raw)
	obj := m.(wf.Object)
	if !workflowEqual(p, obj) || !workflowValidGrants(p, obj, oid) {
		return wf.Policy{}, ErrWorkflowRequest
	}
	return p, nil
}

// Validate a complete policy using the Hive constraints.
func workflowValidGrants(p wf.Policy, obj wf.Object, oid string) bool {
	if !workflowPolicyRefs(obj, oid) {
		return false
	}
	hosts := map[string]bool{}
	for _, host := range p.HttpHosts {
		if !workflowPublicHost(host) {
			return false
		}
		hosts[host] = true
	}
	for _, c := range p.Connections {
		if (WorkflowConnection{Host: c.Host, Kind: c.Kind, Secret: c.Secret, Header: c.Header, TokenURL: c.TokenURL}).validate("connection", hosts) != nil {
			return false
		}
	}
	if limits, ok := obj["limits"].(wf.Object); ok {
		cap := map[string]float64{"run_seconds": 2592000, "max_logical_operations": 4096, "max_parallel_jobs": 16, "max_activity_attempts": 4, "ai_tokens": 2147483647, "provider_calls": 2147483647}
		for k, v := range limits {
			switch n := v.(type) {
			case float64:
				if n <= 0 || n > cap[k] {
					return false
				}
			case string:
				i, e := strconv.ParseUint(n, 10, 63)
				if e != nil || i == 0 || strconv.FormatUint(i, 10) != n {
					return false
				}
			}
		}
	}
	return workflowSettings(p, obj)
}

func workflowPolicy(data Dict, oid string) (wf.Policy, error) {
	raw, e := json.Marshal(data)
	if e != nil {
		return wf.Policy{}, ErrWorkflowRequest
	}
	return parseStoredWorkflowPolicy(raw, oid)
}

func workflowHivePath(org *Organization, hive, name string) string {
	return "hive/" + hive + "/" + org.GetOID() + "/" + name + "/data"
}

func (org *Organization) workflowRead(ctx context.Context, hive, name string) (*HiveData, error) {
	hd, _, e := org.workflowReadStored(ctx, hive, name)
	return hd, e
}

// workflowStoredMetadata is the usr_mtd of a record as the service sent it,
// also with what UsrMtd does not have.
type workflowStoredMetadata map[string]any

func (org *Organization) workflowReadStored(ctx context.Context, hive, name string) (*HiveData, workflowStoredMetadata, error) {
	if !ValidWorkflowName(name) || !isWorkflowHive(hive) {
		return nil, nil, ErrWorkflowRequest
	}
	b, e := org.workflowHTTP(ctx, "hive", "GET", workflowHivePath(org, hive, name), nil, nil, 5<<20, false, 200)
	if e != nil {
		return nil, nil, e
	}
	var hd HiveData
	if !workflowObject(b) || json.Unmarshal(b, &hd) != nil || hd.Data == nil || hd.SysMtd.Etag == "" || hd.SysMtd.Etag == "0" {
		return nil, nil, ErrWorkflowIncomplete
	}
	var stored struct {
		Data   json.RawMessage        `json:"data"`
		UsrMtd workflowStoredMetadata `json:"usr_mtd"`
	}
	if json.Unmarshal(b, &stored) != nil {
		return nil, nil, ErrWorkflowIncomplete
	}
	switch hive {
	case WorkflowHive:
		if e := workflowLaterFields(ErrWorkflowIncomplete, "workflow", hd.Data, reflect.TypeFor[WorkflowCandidate]()); e != nil {
			return nil, nil, e
		}
		_, e = ParseWorkflowCandidate(stored.Data, org.GetOID())
	case WorkflowPolicyHive:
		if e := workflowLaterFields(ErrWorkflowIncomplete, "policy", hd.Data, reflect.TypeFor[wf.Policy]()); e != nil {
			return nil, nil, e
		}
		_, e = parseStoredWorkflowPolicy(stored.Data, org.GetOID())
	}
	if e != nil {
		return nil, nil, ErrWorkflowIncomplete
	}
	return &hd, stored.UsrMtd, nil
}

// workflowKeepMetadata returns the metadata for a write that replaces a
// record. A write replaces all of the metadata, so UI actions that the caller
// does not mention are sent back, and a stored field that this version does not
// know refuses the write. Without metadata from the caller the service keeps
// what it has.
func workflowKeepMetadata(what string, mtd *UsrMtd, record *HiveData, stored workflowStoredMetadata) (*UsrMtd, error) {
	if mtd == nil {
		return nil, nil
	}
	type metadata struct {
		UsrMtd UsrMtd `json:"usr_mtd"`
	}
	if e := workflowLaterFields(ErrWorkflowRequest, what, map[string]any{"usr_mtd": map[string]any(stored)}, reflect.TypeFor[metadata]()); e != nil {
		return nil, e
	}
	kept := *mtd
	kept.UIActions = keptUIActions(mtd.UIActions, record.UsrMtd.UIActions)
	return &kept, nil
}

func (org *Organization) workflowGet(hive, name string) (*HiveData, error) {
	return org.workflowRead(context.Background(), hive, name)
}

func (org *Organization) WorkflowGetCandidate(ctx context.Context, name string) (*WorkflowSharedRecord[WorkflowCandidate], error) {
	h, e := org.workflowRead(ctx, WorkflowHive, name)
	if e != nil {
		return nil, e
	}
	b, _ := json.Marshal(h.Data)
	c, e := ParseWorkflowCandidate(b, org.GetOID())
	if e != nil {
		return nil, e
	}
	return &WorkflowSharedRecord[WorkflowCandidate]{Name: name, Data: c, ETag: h.SysMtd.Etag, WriteVersion: h.SysMtd.WriteVersion, GUID: h.SysMtd.GUID, UsrMtd: h.UsrMtd}, nil
}

func (org *Organization) WorkflowGetPolicy(name string) (*WorkflowSharedRecord[wf.Policy], error) {
	h, e := org.workflowGet(WorkflowPolicyHive, name)
	if e != nil {
		return nil, e
	}
	p, e := workflowPolicy(h.Data, org.GetOID())
	if e != nil {
		return nil, e
	}
	return &WorkflowSharedRecord[wf.Policy]{Name: name, Data: p, ETag: h.SysMtd.Etag, WriteVersion: h.SysMtd.WriteVersion, GUID: h.SysMtd.GUID, UsrMtd: h.UsrMtd}, nil
}

func workflowMetadata(m UsrMtd) UsrMtd {
	if len(m.Tags) == 0 {
		m.Tags = []string{}
	}
	return m
}

// workflowSendMetadata adds the metadata to a write. Without it the service
// keeps all that the record has, also what this version does not know.
func workflowSendMetadata(form url.Values, mtd *UsrMtd) error {
	if mtd == nil {
		return nil
	}
	m, err := wf.Canonical(workflowMetadata(*mtd))
	if err != nil {
		return ErrWorkflowRequest
	}
	form.Set("usr_mtd", string(m))
	return nil
}

// WorkflowLaterFieldsError refuses a write, or the read before it, because the
// stored record has fields that this version of the SDK does not know: the
// write would remove them. Nothing was written. It wraps ErrWorkflowRequest or
// ErrWorkflowIncomplete.
type WorkflowLaterFieldsError struct {
	// Record says what was read: "policy", "workflow" or another "record".
	Record string
	// Fields are the paths of the unknown fields, such as "monitor.new_field",
	// in alphabetical order. Never their values.
	Fields  []string
	refusal error
}

func (e *WorkflowLaterFieldsError) Error() string {
	return fmt.Sprintf("%v: the stored %s has fields that this version of the SDK does not know: %s. Update go-limacharlie: a write from this version would remove them", e.refusal, e.Record, strings.Join(e.Fields, ", "))
}

func (e *WorkflowLaterFieldsError) Unwrap() error { return e.refusal }

// workflowLaterFields refuses the stored data of a record that has fields which
// this version does not know: a write from the types of this version would
// remove them. The error is a WorkflowLaterFieldsError that wraps refusal.
func workflowLaterFields(refusal error, what string, data map[string]any, typ reflect.Type) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return ErrWorkflowIncomplete
	}
	parsed, err := wf.Parse(raw)
	if err != nil {
		return ErrWorkflowIncomplete
	}
	unknown := map[string]bool{}
	workflowKnownFields(parsed, typ, "", unknown)
	if len(unknown) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(unknown))
	for i, name := range names {
		names[i] = strings.ReplaceAll(strings.TrimPrefix(name, "/"), "/", ".")
	}
	return &WorkflowLaterFieldsError{Record: what, Fields: names, refusal: refusal}
}

// The direct Hive endpoint accepts a form with JSON data and metadata. The
// etag always comes from the planned read, never from a retry.
func (org *Organization) workflowCAS(ctx context.Context, hive, name string, data any, etag string, mtd *UsrMtd) error {
	if !isWorkflowHive(hive) || hive == WorkflowHive || hive == WorkflowPolicyHive || !ValidWorkflowName(name) || etag == "0" {
		return ErrWorkflowRequest
	}
	create := etag == ""
	if create {
		etag = "create-only: the record must not exist"
	}
	b, e := wf.Canonical(data)
	if e != nil {
		return ErrWorkflowRequest
	}
	form := url.Values{"data": {string(b)}, "etag": {etag}}
	if e := workflowSendMetadata(form, mtd); e != nil {
		return e
	}
	raw, e := org.workflowHTTP(ctx, "hive", "POST", workflowHivePath(org, hive, name), []byte(form.Encode()), http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, 64<<10, true, 200)
	if e != nil {
		if create && errors.Is(e, ErrWorkflowRecordChanged) {
			return ErrWorkflowRecordExists
		}
		return e
	}
	var ack RecordID
	if workflowReplyDecode(raw, &ack) != nil || ack.Hive.Name != hive || string(ack.Hive.Partition) != org.GetOID() || string(ack.Name) != name || !ValidWorkflowOID(string(ack.GUID)) {
		return &WorkflowError{Code: "invalid_response", Status: http.StatusOK, Unknown: true}
	}
	return nil
}

func (org *Organization) workflowSave(ctx context.Context, hive, name string, data any, typ reflect.Type, etag string, mtd *UsrMtd) error {
	if etag == "" && mtd == nil {
		mtd = &UsrMtd{Enabled: true}
	}
	if etag != "" {
		h, stored, e := org.workflowReadStored(ctx, hive, name)
		if e != nil {
			return e
		}
		if h.SysMtd.Etag != etag {
			return ErrWorkflowRecordChanged
		}
		if e := workflowLaterFields(ErrWorkflowRequest, "record", h.Data, typ); e != nil {
			return e
		}
		if mtd, e = workflowKeepMetadata("record", mtd, h, stored); e != nil {
			return e
		}
	}
	return org.workflowCAS(ctx, hive, name, data, etag, mtd)
}

func (org *Organization) workflowPut(hive, name string, data Dict, typ reflect.Type, etag string, mtd *UsrMtd) error {
	if hive == WorkflowPolicyHive || hive == WorkflowHive {
		return ErrWorkflowRequest
	}
	return org.workflowSave(context.Background(), hive, name, data, typ, etag, mtd)
}

func (org *Organization) WorkflowPutCandidate(ctx context.Context, name string, c WorkflowCandidate, etag, expectedVersion string, mtd *UsrMtd) error {
	b, e := wf.Canonical(c)
	if e != nil {
		return ErrWorkflowRequest
	}
	if _, e := ParseWorkflowCandidate(b, org.GetOID()); e != nil {
		return e
	}
	if etag == "" && mtd == nil {
		mtd = &UsrMtd{Enabled: true}
	}
	if etag != "" {
		h, stored, err := org.workflowReadStored(ctx, WorkflowHive, name)
		if err != nil {
			return err
		}
		if h.SysMtd.Etag != etag || h.SysMtd.WriteVersion != expectedVersion {
			return ErrWorkflowRecordChanged
		}
		if mtd, err = workflowKeepMetadata("workflow", mtd, h, stored); err != nil {
			return err
		}
	}
	_, e = org.workflowVersionedCAS(ctx, WorkflowHive, name, c, etag, expectedVersion, mtd)
	return e
}
