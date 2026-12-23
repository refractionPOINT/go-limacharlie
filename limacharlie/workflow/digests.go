package workflow

import (
	"slices"
	"strconv"
	"strings"
)

// Portable digests that SDKs, the CLI and the console compute offline. Each
// is SHA-256 over RFC 8785 bytes of a domain-separated array. vectors.json
// carries independent conformance vectors for every function here.

const SourceFormat = "limacharlie.workflow-source"

// LiveControls are policy fields checked live at admission. They never change
// the frozen release, so they are outside the intent digest.
// Hive's sameWorkflowIntent uses the same list.
var LiveControls = []string{"paused", "max_active", "max_starts_per_hour", "max_events_per_hour",
	"max_events_per_source_hour", "queue", "source_orgs", "keep_releases", "max_start_delay_seconds", "owner", "monitor", "approvers"}

// PackageID returns P, the portable source package ID: SHA-256 of
// ["wf.source.v1", SourceFormat, entries] with entries sorted by role, path and
// sha256 (bytewise). Every manifest source file is a "source" entry with its
// project-relative path. project, lock, pylock and suite appear exactly once
// with an empty path, and each locked wheel is one "wheel" entry with an empty
// path. A file that plays two roles appears once per role.
func PackageID(entries []SourceEntry) (string, error) {
	sorted, err := SortSourceEntries(entries)
	if err != nil {
		return "", err
	}
	return Digest([]any{"wf.source.v1", SourceFormat, sorted})
}

// SortSourceEntries validates and sorts the entries without hashing them.
func SortSourceEntries(entries []SourceEntry) ([]SourceEntry, error) {
	if len(entries) == 0 || len(entries) > 2184 {
		return nil, Invalid
	}
	counts := map[string]int{}
	for _, e := range entries {
		if !hexDigest(e.SHA256) {
			return nil, Invalid
		}
		switch e.Role {
		case "source":
			if !validSourcePath(e.Path) {
				return nil, Invalid
			}
		case "project", "lock", "pylock", "suite", "wheel":
			if e.Path != "" {
				return nil, Invalid
			}
		default:
			return nil, Invalid
		}
		counts[e.Role]++
	}
	for _, role := range []string{"project", "lock", "pylock", "suite"} {
		if counts[role] != 1 {
			return nil, Invalid
		}
	}
	if counts["source"] < 1 || counts["source"] > 2048 || counts["wheel"] > 128 {
		return nil, Invalid
	}
	out := slices.Clone(entries)
	slices.SortFunc(out, func(a, b SourceEntry) int {
		if c := strings.Compare(a.Role, b.Role); c != 0 {
			return c
		}
		if c := strings.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return strings.Compare(a.SHA256, b.SHA256)
	})
	for i := 1; i < len(out); i++ {
		a, b := out[i-1], out[i]
		// A source path names one file; a wheel digest names one wheel.
		if a.Role == b.Role && (a.Role == "source" && a.Path == b.Path || a.Role == "wheel" && a.SHA256 == b.SHA256) {
			return nil, Invalid
		}
	}
	return out, nil
}

func hexDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !(s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'f') {
			return false
		}
	}
	return true
}

func validSourcePath(p string) bool {
	if p == "" || len(p) > 256 || strings.ContainsAny(p, "\\\x00") || !validUnicode([]byte(p)) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// ProfileDigest returns profile_sha256 for one profile object of a v3
// workflow record: SHA-256 of ["wf.profile.v1", profile] where top-level
// members whose value is an empty object are removed. config is hashed
// exactly (its false, zero and empty values are significant).
func ProfileDigest(raw []byte) (string, error) {
	if err := Validate("Profile", raw); err != nil {
		return "", Invalid
	}
	v, err := Parse(raw)
	if err != nil {
		return "", Invalid
	}
	obj, ok := v.(Object)
	if !ok {
		return "", Invalid
	}
	for k, x := range obj {
		if m, ok := x.(Object); ok && len(m) == 0 {
			delete(obj, k)
		}
	}
	return Digest([]any{"wf.profile.v1", obj})
}

// PolicyIntent returns the intent digest of a v3 workflow_policy record:
// SHA-256 of ["wf.policy.intent.v1", N(policy)]. N removes the LiveControls
// members, then recursively removes object members whose value is false, 0,
// "", [] or an object that is empty after normalization. Array elements are
// kept in order. Equal intent selects the same frozen release.
func PolicyIntent(raw []byte) (string, error) {
	if err := Validate("Policy", raw); err != nil {
		return "", Invalid
	}
	v, err := Parse(raw)
	if err != nil {
		return "", Invalid
	}
	obj, ok := v.(Object)
	if !ok {
		return "", Invalid
	}
	for _, k := range LiveControls {
		delete(obj, k)
	}
	return Digest([]any{"wf.policy.intent.v1", normalizeIntent(obj)})
}

// comparisonOwn are the policy fields that a fleet view compares on their own.
var comparisonOwn = []string{"package_sha256", "profile", "profile_sha256"}

// limitDefaults is what an omitted field of limits stands for: the platform's
// own cap. A policy can only lower it, so a higher value is the default too.
// run_seconds is the exception: its default is a day and 30 days are allowed.
// ai_tokens has no cap of the platform, so every value of it is its own.
var limitDefaults = map[string]uint64{"max_logical_operations": 4096, "max_parallel_jobs": 16, "max_activity_attempts": 4,
	"cpu_ms": 3600000, "memory_mib_ms": 4096 * 3600000, "provider_calls": 4096, "storage_bytes": 1 << 30,
	"egress_bytes": 1 << 30}

// DefaultRunSeconds is the longest that a run takes without limits.run_seconds.
const DefaultRunSeconds = 86400

// PolicyComparison returns policy_sha256 of a fleet activation: SHA-256 of
// ["wf.policy.compare.v1", C(policy)]. C removes the LiveControls members and
// package_sha256, profile and profile_sha256, then the limits that equal the
// platform's default, then what PolicyIntent removes, and sorts every list
// without its duplicates, since no list of a policy has an order. So two
// policies that grant and limit the same have the same digest in any org.
//
// It is for comparison only. It selects nothing, and a difference never means
// that a policy has to be written.
func PolicyComparison(raw []byte) (string, error) {
	obj, err := ComparablePolicy(raw)
	if err != nil {
		return "", err
	}
	return Digest([]any{"wf.policy.compare.v1", obj})
}

// ComparablePolicy returns C(policy) of PolicyComparison.
func ComparablePolicy(raw []byte) (Object, error) {
	if err := Validate("Policy", raw); err != nil {
		return nil, Invalid
	}
	v, err := Parse(raw)
	if err != nil {
		return nil, Invalid
	}
	obj, ok := v.(Object)
	if !ok {
		return nil, Invalid
	}
	for _, k := range slices.Concat(LiveControls, comparisonOwn) {
		delete(obj, k)
	}
	if limits, ok := obj["limits"].(Object); ok {
		for k, v := range limits {
			n, ok := limitValue(v)
			if ok && (k == "run_seconds" && n == DefaultRunSeconds || limitDefaults[k] != 0 && n >= limitDefaults[k]) {
				delete(limits, k)
			}
		}
	}
	return sortLists(normalizeIntent(obj)).(Object), nil
}

// limitValue reads a limit: a number, or a decimal string for the large ones.
func limitValue(v any) (uint64, bool) {
	switch v := v.(type) {
	case float64:
		return uint64(v), v >= 0
	case string:
		n, err := strconv.ParseUint(v, 10, 64)
		return n, err == nil
	}
	return 0, false
}

// sortLists sorts the lists of strings in v and drops their duplicates.
func sortLists(v any) any {
	switch t := v.(type) {
	case Object:
		for k, x := range t {
			t[k] = sortLists(x)
		}
	case []any:
		names := make([]string, len(t))
		for i, x := range t {
			s, ok := x.(string)
			if !ok {
				return v
			}
			names[i] = s
		}
		slices.Sort(names)
		names = slices.Compact(names)
		out := make([]any, len(names))
		for i, s := range names {
			out[i] = s
		}
		return out
	}
	return v
}

func normalizeIntent(v any) any {
	switch t := v.(type) {
	case Object:
		out := Object{}
		for k, x := range t {
			x = normalizeIntent(x)
			if !emptyIntent(x) {
				out[k] = x
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = normalizeIntent(x)
		}
		return out
	}
	return v
}

func emptyIntent(v any) bool {
	switch t := v.(type) {
	case bool:
		return !t
	case float64:
		return t == 0
	case string:
		return t == ""
	case []any:
		return len(t) == 0
	case Object:
		return len(t) == 0
	}
	return v == nil
}

// TableRequestDigest identifies a table step's request in recorded evidence:
// SHA-256 of ["lc.observation.table.v1", op, request], where op is
// table_read or table_write and request is the step's evaluated `keys` or
// `ops` argument. A replayed step uses the recorded result only when its
// own request has the same digest.
func TableRequestDigest(op string, request any) string {
	d, e := Digest([]any{"lc.observation.table.v1", op, request})
	if e != nil {
		return ""
	}
	return d
}

// SubflowRequestDigest identifies the call of a child in recorded evidence:
// SHA-256 of ["lc.observation.subflow.v1", artifact, config, inputs], where
// artifact is the digest of the child's package, config its config and inputs
// what the step passed. A replayed step takes the recorded timeout only when
// it makes the same call.
func SubflowRequestDigest(artifact string, config, inputs any) string {
	d, e := Digest([]any{"lc.observation.subflow.v1", artifact, config, inputs})
	if e != nil {
		return ""
	}
	return d
}
