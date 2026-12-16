package limacharlie

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

// Revisions. A workflow record may keep, next to its source, up to
// WorkflowMaxRevisions earlier sources, byte for byte, under "revisions".
// The runtime runs exactly the source whose digest the policy approves,
// found in the source or in the revisions. So an edited source is a draft
// while the approved revision keeps running, and rolling back is restoring a
// revision as the source. A record without "revisions" behaves as before: an
// edited source stops new runs until its digest is approved. Nothing here
// ever writes a policy: approving a digest stays a separate, deliberate
// write by a policy writer.

const (
	// WorkflowMaxRevisions bounds the earlier sources a record keeps.
	WorkflowMaxRevisions = 10
	// WorkflowMaxRecordSourceBytes bounds the bytes of a record's source and
	// all its revisions together.
	WorkflowMaxRecordSourceBytes = 512 * 1024
	// WorkflowMaxConnections bounds a policy's connections.
	WorkflowMaxConnections = 16
)

// The kinds of credential a policy connection holds, and what its secret's
// value must be.
const (
	// WorkflowConnectionBearer: the secret is a raw token.
	WorkflowConnectionBearer = "bearer"
	// WorkflowConnectionBasic: the secret is user:password.
	WorkflowConnectionBasic = "basic"
	// WorkflowConnectionAPIKey: the secret is a raw key, sent in Header.
	WorkflowConnectionAPIKey = "api_key"
	// WorkflowConnectionOAuth2: the secret is JSON
	// {"client_id", "client_secret", "refresh_token"}, exchanged at TokenURL.
	WorkflowConnectionOAuth2 = "oauth2"
)

// errWorkflowApprovedRevision guards the history trimming: the approved
// source is never dropped. Within today's bounds (a 128 KiB source, 10
// revisions, 512 KiB in all) there is always another revision to drop, so
// this is only reached if the bounds change.
var errWorkflowApprovedRevision = errors.New("the workflow's history is full and only the approved source could make room; approve a newer source first, or prune revisions explicitly")

// ErrWorkflowRevisionNotFound is returned by WorkflowRollbackSource when the
// record has no revision with the digest asked for.
var ErrWorkflowRevisionNotFound = errors.New("the workflow record has no revision with that digest")

const workflowSecretPrefix = "hive://secret/"

var (
	// workflowSecretNameRe is the name part of hive://secret/<name>: one
	// path segment without spaces or control characters. Hive checks the
	// name itself and that the secret is readable.
	workflowSecretNameRe = regexp.MustCompile(`^[^/\s\p{Cc}\p{Cf}]{1,256}$`)
	// workflowHeaderRe is an HTTP header name (an RFC 9110 token).
	workflowHeaderRe = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,64}$")
	// workflowFQDNLabelRe is one label of a public host name.
	workflowFQDNLabelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// workflowPolicySourceKeys are policy fields: a source never holds them, so
// what a workflow may reach is only ever granted by a policy writer.
var workflowPolicySourceKeys = []string{
	"sha256", "allow_manual", "dr_rules", "identity", "http_hosts", "extensions",
	"connections", "webhook_secret", "allow_schedule", "allow_subflow", "revisions",
	"inspect_seconds", "inspect_fields", "shared_connections", "require_review", "require_tests",
	"owner", "max_active", "max_starts_per_hour", "paused", "monitor", "tables", "ai_agents",
	"ai_max_budget_usd", "ai_max_steps", "private_actions",
	// Multi-organization grants: a policy's fleets, and the fields of a
	// target's workflow_delegation record.
	"organization_keys", "fleets", "source_oid", "workflows", "actions", "remote_workflows",
}

// WorkflowConnection is a named credential a policy lets the workflow use
// for one host. Its secret's value never appears in the source.
type WorkflowConnection struct {
	// Host is the public host name the connection is for. The policy's
	// http_hosts must list it.
	Host string `json:"host"`
	// Secret is hive://secret/<name>. Granting it requires read access to
	// that secret.
	Secret string `json:"secret"`
	// Kind is one of the WorkflowConnection* constants.
	Kind string `json:"kind"`
	// Header is the header an api_key connection sends its key in. Required
	// for api_key and refused for any other kind.
	Header string `json:"header,omitempty"`
	// TokenURL is where an oauth2 connection exchanges its refresh token:
	// an absolute https URL whose host http_hosts lists. Required for
	// oauth2 and refused for any other kind.
	TokenURL string `json:"token_url,omitempty"`
}

func workflowSecretRef(field, ref string) error {
	name, ok := strings.CutPrefix(ref, workflowSecretPrefix)
	if !ok || !workflowSecretNameRe.MatchString(name) {
		return fmt.Errorf("%s must be hive://secret/<name>", field)
	}
	return nil
}

// workflowPublicHost checks that host is a lowercase public DNS name: no IP
// literal, no port, no single-label or local name.
func workflowPublicHost(host string) bool {
	if host == "" || len(host) > 253 || net.ParseIP(strings.Trim(host, "[]")) != nil {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !workflowFQDNLabelRe.MatchString(l) {
			return false
		}
	}
	tld := labels[len(labels)-1]
	if strings.Trim(tld, "0123456789") == "" {
		return false
	}
	switch tld {
	case "local", "localhost", "internal", "localdomain", "home", "lan", "corp", "intranet", "arpa", "invalid", "test", "example":
		return false
	}
	return true
}

func (p WorkflowPolicy) validateConnections() error {
	if len(p.Connections) > WorkflowMaxConnections {
		return fmt.Errorf("connections holds %d entries, over the %d maximum", len(p.Connections), WorkflowMaxConnections)
	}
	hosts := make(map[string]bool, len(p.HTTPHosts))
	for _, h := range p.HTTPHosts {
		hosts[h] = true
	}
	for slug, c := range p.Connections {
		if !workflowNameRe.MatchString(slug) {
			return fmt.Errorf("a connection name must match %s", workflowNameRe.String())
		}
		if err := c.validate("connections."+slug, hosts); err != nil {
			return err
		}
	}
	return nil
}

// validate checks one connection. hosts, when not nil, are the policy's
// http_hosts, which must list the connection's host and token URL host.
func (c WorkflowConnection) validate(path string, hosts map[string]bool) error {
	if !workflowPublicHost(c.Host) {
		return fmt.Errorf("%s.host must be a public host name (lowercase, no IP, no port)", path)
	}
	if hosts != nil && !hosts[c.Host] {
		return fmt.Errorf("%s.host must also be listed in http_hosts", path)
	}
	if err := workflowSecretRef(path+".secret", c.Secret); err != nil {
		return err
	}
	switch c.Kind {
	case WorkflowConnectionBearer, WorkflowConnectionBasic, WorkflowConnectionAPIKey, WorkflowConnectionOAuth2:
	default:
		return fmt.Errorf("%s.kind must be bearer, basic, api_key or oauth2", path)
	}
	if c.Kind == WorkflowConnectionAPIKey {
		if !workflowHeaderRe.MatchString(c.Header) {
			return fmt.Errorf("%s.header is required for api_key and must be a header name", path)
		}
	} else if c.Header != "" {
		return fmt.Errorf("%s.header is only for api_key connections", path)
	}
	if c.Kind == WorkflowConnectionOAuth2 {
		host, ok := workflowTokenURLHost(c.TokenURL)
		if !ok {
			return fmt.Errorf("%s.token_url is required for oauth2 and must be an absolute https URL on a public host", path)
		}
		if hosts != nil && !hosts[host] {
			return fmt.Errorf("%s.token_url's host must also be listed in http_hosts", path)
		}
	} else if c.TokenURL != "" {
		return fmt.Errorf("%s.token_url is only for oauth2 connections", path)
	}
	return nil
}

// workflowTokenURLHost returns the host of an oauth2 token URL, and whether
// the URL is an absolute https URL on a public host.
func workflowTokenURLHost(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" || !workflowPublicHost(u.Host) {
		return "", false
	}
	return u.Host, true
}

// ValidateWorkflowRevisions checks, locally, a record's source and its
// revisions together: at most WorkflowMaxRevisions revisions, each one a
// source ValidateWorkflowSource accepts, no two of them (or one and the
// source) with the same digest, and at most WorkflowMaxRecordSourceBytes in
// all. Errors never quote a source.
func ValidateWorkflowRevisions(source []byte, revisions []string) error {
	if len(revisions) > WorkflowMaxRevisions {
		return fmt.Errorf("revisions holds %d sources, over the %d maximum", len(revisions), WorkflowMaxRevisions)
	}
	total := len(source)
	seen := map[string]bool{WorkflowSourceSHA256(source): true}
	for i, rev := range revisions {
		if err := ValidateWorkflowSource([]byte(rev)); err != nil {
			return fmt.Errorf("revisions[%d]: %v", i, err)
		}
		d := WorkflowSourceSHA256([]byte(rev))
		if seen[d] {
			return fmt.Errorf("revisions[%d] repeats a source the record already holds (digest %s)", i, d)
		}
		seen[d] = true
		total += len(rev)
	}
	if total > WorkflowMaxRecordSourceBytes {
		return fmt.Errorf("the source and its revisions are %d bytes, over the %d maximum", total, WorkflowMaxRecordSourceBytes)
	}
	return nil
}

// SourceFor returns the source, or the revision, whose digest is sha256:
// the text the runtime runs when the policy approves that digest.
func (r *WorkflowSourceRecord) SourceFor(sha256 string) (string, bool) {
	if r == nil {
		return "", false
	}
	return workflowResolve(r.Source, r.Revisions, sha256)
}

func workflowResolve(source string, revisions []string, digest string) (string, bool) {
	if WorkflowSourceSHA256([]byte(source)) == digest {
		return source, true
	}
	for _, rev := range revisions {
		if WorkflowSourceSHA256([]byte(rev)) == digest {
			return rev, true
		}
	}
	return "", false
}

// workflowRecordRevisions reads a stored record's revisions: nil when the
// record has none, an error when they are not an array of strings.
func workflowRecordRevisions(data Dict) ([]string, error) {
	raw, ok := data["revisions"]
	if !ok || raw == nil {
		return nil, nil
	}
	list, ok := raw.([]interface{})
	if !ok {
		if strs, isStrs := raw.([]string); isStrs {
			return append([]string{}, strs...), nil
		}
		return nil, errors.New("revisions must be an array of source strings")
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		s, ok := v.(string)
		if !ok {
			return nil, errors.New("revisions must be an array of source strings")
		}
		out = append(out, s)
	}
	return out, nil
}

// workflowSourceData builds a workflow record's data. nil revisions leave
// the field out (no history); an empty list stores an empty history.
func workflowSourceData(source []byte, revisions []string) Dict {
	d := Dict{"source": string(source)}
	if revisions != nil {
		list := make([]interface{}, len(revisions))
		for i, r := range revisions {
			list[i] = r
		}
		d["revisions"] = list
	}
	return d
}

// workflowNextRevisions returns the history a record keeps when next
// replaces prev as its source: prev first, then the earlier revisions
// (newest first), without next or any repeat, trimmed from the oldest to the
// record's bounds. approved is called, at most once, only when something
// must be dropped; it returns the digest the policy approves ("" when there
// is no policy). The approved source is never dropped: when it is the only
// way to make room, errWorkflowApprovedRevision.
func workflowNextRevisions(next []byte, prev string, prevRevisions []string, approved func() (string, error)) ([]string, error) {
	nextDigest := WorkflowSourceSHA256(next)
	seen := map[string]bool{nextDigest: true}
	out := []string{}
	for _, s := range append([]string{prev}, prevRevisions...) {
		d := WorkflowSourceSHA256([]byte(s))
		if seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, s)
	}
	size := func() int {
		n := len(next)
		for _, s := range out {
			n += len(s)
		}
		return n
	}
	keep := ""
	asked := false
	for len(out) > WorkflowMaxRevisions || size() > WorkflowMaxRecordSourceBytes {
		if !asked {
			d, err := approved()
			if err != nil {
				return nil, err
			}
			keep, asked = d, true
		}
		drop := -1
		for i := len(out) - 1; i >= 0; i-- {
			if WorkflowSourceSHA256([]byte(out[i])) != keep {
				drop = i
				break
			}
		}
		if drop < 0 {
			return nil, errWorkflowApprovedRevision
		}
		out = append(out[:drop], out[drop+1:]...)
	}
	return out, nil
}

// workflowSourceTriggers reads the root "triggers" of a source: whether it
// asks for webhook starts and declares a schedule.
func workflowSourceTriggers(source string) (webhook, schedule bool) {
	var top struct {
		Triggers struct {
			Webhook  bool            `json:"webhook"`
			Schedule json.RawMessage `json:"schedule"`
		} `json:"triggers"`
	}
	if json.Unmarshal([]byte(source), &top) != nil {
		return false, false
	}
	return top.Triggers.Webhook, workflowJSONKind(top.Triggers.Schedule) == '{'
}

// workflowTriggerIssues reports what an approved source asks for that its
// policy does not allow, and whether anything can start it at all.
func workflowTriggerIssues(approvedSource string, p WorkflowPolicy, add func(code, msg string)) (startable bool) {
	webhook, schedule := workflowSourceTriggers(approvedSource)
	if webhook && p.WebhookSecret == nil {
		add("webhook_secret_missing", "the source accepts webhook starts but the policy names no webhook_secret: webhook deliveries are refused")
	}
	if schedule && !p.AllowSchedule {
		add("schedule_not_allowed", "the source declares a schedule but the policy does not set allow_schedule: scheduled starts are refused")
	}
	if len(WorkflowSourceLaunches(approvedSource)) > 0 && !p.AllowManual {
		add("launch_not_allowed", "the source declares launch entries but the policy does not set allow_manual: launching from a selected item is refused")
	}
	return p.AllowManual || len(p.DRRules) > 0 || p.AllowSubflow ||
		(webhook && p.WebhookSecret != nil) || (schedule && p.AllowSchedule)
}
