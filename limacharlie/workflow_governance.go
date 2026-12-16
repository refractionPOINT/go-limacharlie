package limacharlie

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Governance, inspection and launch settings (experimental). Everything here
// is optional: a policy or source without these fields behaves as before.
// The policy fields are grants or limits that only a workflow_policy writer
// sets; a source never holds them (ValidateWorkflowSource refuses them).
// Every new grant is checked again by the hive when written, and a write that
// is not authoritative (one without the permissions the grant needs) cannot
// broaden it.

const (
	// WorkflowMinInspectSeconds and WorkflowMaxInspectSeconds bound
	// WorkflowPolicy.InspectSeconds when inspection is enabled.
	WorkflowMinInspectSeconds = 60
	WorkflowMaxInspectSeconds = 604800
	// WorkflowMaxInspectFields bounds WorkflowPolicy.InspectFields.
	WorkflowMaxInspectFields = 64
	// WorkflowMaxFieldPathParts and WorkflowMaxFieldPathPart bound a field
	// path: at most 16 dot-separated parts of at most 64 bytes each.
	WorkflowMaxFieldPathParts = 16
	WorkflowMaxFieldPathPart  = 64
	// WorkflowMaxOwnerBytes bounds WorkflowPolicy.Owner.
	WorkflowMaxOwnerBytes = 128
	// WorkflowMaxActiveLimit and WorkflowMaxStartsPerHourLimit bound
	// WorkflowPolicy.MaxActive and MaxStartsPerHour.
	WorkflowMaxActiveLimit        = 1000
	WorkflowMaxStartsPerHourLimit = 10000
	// WorkflowMaxTableGrants bounds WorkflowPolicy.Tables.
	WorkflowMaxTableGrants = 16
	// WorkflowMaxAIAgents bounds WorkflowPolicy.AIAgents.
	WorkflowMaxAIAgents = 16
	// WorkflowMaxAIBudgetUSD bounds WorkflowPolicy.AIMaxBudgetUSD.
	WorkflowMaxAIBudgetUSD = 100
	// WorkflowMaxAISteps bounds WorkflowPolicy.AIMaxSteps.
	WorkflowMaxAISteps = 16
	// WorkflowMaxPrivateActions bounds WorkflowPolicy.PrivateActions.
	WorkflowMaxPrivateActions = 16
	// WorkflowMaxLaunches bounds a source's launch entries.
	WorkflowMaxLaunches = 6
)

// The access a policy grants to a shared table (WorkflowPolicy.Tables).
const (
	WorkflowTableRead  = "read"
	WorkflowTableWrite = "write"
)

// The kinds of selected item a workflow can be launched from (a source's
// launch entries).
const (
	WorkflowLaunchDetection = "detection"
	WorkflowLaunchSensor    = "sensor"
	WorkflowLaunchSensors   = "sensors"
	WorkflowLaunchCase      = "case"
	WorkflowLaunchEvent     = "event"
	WorkflowLaunchArtifact  = "artifact"
)

// WorkflowLaunchFields lists, per launch kind, the fields of the selected
// item a binding may name and their type, as a source input declares it.
// A binding's input must have exactly that type.
var WorkflowLaunchFields = map[string]map[string]string{
	WorkflowLaunchDetection: {"detect_id": "string", "cat": "string", "sid": "string", "detection": "object"},
	WorkflowLaunchSensor:    {"sid": "string", "hostname": "string", "sensor": "object"},
	WorkflowLaunchSensors:   {"sids": "array"},
	WorkflowLaunchCase:      {"case_number": "number", "case_id": "string", "case": "object"},
	WorkflowLaunchEvent:     {"event": "object", "sid": "string", "event_type": "string"},
	WorkflowLaunchArtifact:  {"artifact_id": "string", "sid": "string", "path": "string", "artifact": "object"},
}

// WorkflowLaunch is one entry of a source's optional root "launch": the
// console may offer to start the workflow from a selected item of Kind,
// pre-filling the inputs Bindings names (input name -> field of the item).
// It never starts a run by itself: the operator fills any other input and
// starts it through the manual start, which the policy must allow.
type WorkflowLaunch struct {
	Kind     string            `json:"kind"`
	Bindings map[string]string `json:"bindings"`
}

// WorkflowMonitor is a policy's optional monitoring. Failure and threshold
// events appear in the operations view (WorkflowListMonitors) and, when
// Channel names one, are also sent there.
type WorkflowMonitor struct {
	// Failures raises an alert for each failed run.
	Failures bool `json:"failures,omitempty"`
	// SilenceSeconds raises an alert when no run started for that long
	// (300 to 2592000; 0 is off).
	SilenceSeconds int `json:"silence_seconds,omitempty"`
	// SlowSeconds raises an alert for a run that takes longer (1 to 86400;
	// 0 is off).
	SlowSeconds int `json:"slow_seconds,omitempty"`
	// VolumePerHour raises an alert when more runs start in an hour (1 to
	// 10000; 0 is off).
	VolumePerHour int `json:"volume_per_hour,omitempty"`
	// Channel is the slug of a notification channel. Optional.
	Channel string `json:"channel,omitempty"`
}

// workflowPolicyKnownKeys are the fields this SDK reads and writes in a
// workflow_policy record. Any other field read from a stored record is kept
// as is when the record is written back (see WorkflowPolicy.extra).
var workflowPolicyKnownKeys = map[string]bool{
	"sha256": true, "allow_manual": true, "dr_rules": true, "identity": true, "http_hosts": true,
	"extensions": true, "connections": true, "webhook_secret": true, "allow_schedule": true,
	"allow_subflow": true, "inspect_seconds": true, "inspect_fields": true, "shared_connections": true,
	"require_review": true, "require_tests": true, "owner": true, "max_active": true,
	"max_starts_per_hour": true, "paused": true, "monitor": true, "tables": true, "ai_agents": true,
	"ai_max_budget_usd": true, "ai_max_steps": true, "private_actions": true, "organization_keys": true,
}

// workflowFieldIndexRe is a canonical zero-based array index.
var workflowFieldIndexRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})$`)

// ValidWorkflowFieldPath reports whether path names one output leaf as
// inspection and field maps do: dot-separated parts, the first a step id or
// "input", each later one a slug or a canonical zero-based array index, at
// most WorkflowMaxFieldPathParts parts of at most WorkflowMaxFieldPathPart
// bytes each.
func ValidWorkflowFieldPath(path string) bool {
	parts := strings.Split(path, ".")
	if len(parts) < 2 || len(parts) > WorkflowMaxFieldPathParts {
		return false
	}
	for i, p := range parts {
		if len(p) == 0 || len(p) > WorkflowMaxFieldPathPart {
			return false
		}
		if workflowNameRe.MatchString(p) {
			continue
		}
		if i > 0 && workflowFieldIndexRe.MatchString(p) {
			continue
		}
		return false
	}
	return true
}

func workflowSlugList(field string, list []string, max int) error {
	if len(list) == 0 || len(list) > max {
		return fmt.Errorf("%s must hold 1 to %d entries", field, max)
	}
	seen := make(map[string]bool, len(list))
	for _, s := range list {
		if !workflowNameRe.MatchString(s) {
			return fmt.Errorf("%s entries must match %s", field, workflowNameRe.String())
		}
		if seen[s] {
			return fmt.Errorf("%s must not repeat an entry", field)
		}
		seen[s] = true
	}
	return nil
}

func workflowDisplayString(field, v string, max int) error {
	if strings.TrimSpace(v) == "" || len(v) > max || !utf8.ValidString(v) {
		return fmt.Errorf("%s must be a non-empty string of at most %d bytes", field, max)
	}
	for _, r := range v {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return fmt.Errorf("%s must not contain control or format characters", field)
		}
	}
	return nil
}

// validateGovernance checks the optional inspection, sharing, governance,
// monitoring, table, AI and private-action fields. Errors name the field,
// never a value.
func (p WorkflowPolicy) validateGovernance() error {
	if _, old := p.extra["fleets"]; old {
		return fmt.Errorf("fleets is no longer supported; replace it with organization_keys")
	}
	switch {
	case p.InspectSeconds < 0:
		return fmt.Errorf("inspect_seconds must be %d to %d (0 or absent turns inspection off)", WorkflowMinInspectSeconds, WorkflowMaxInspectSeconds)
	case p.InspectSeconds == 0 && len(p.InspectFields) > 0:
		return fmt.Errorf("inspect_fields needs inspect_seconds: set both to enable inspection")
	case p.InspectSeconds > 0:
		if p.InspectSeconds < WorkflowMinInspectSeconds || p.InspectSeconds > WorkflowMaxInspectSeconds {
			return fmt.Errorf("inspect_seconds must be %d to %d", WorkflowMinInspectSeconds, WorkflowMaxInspectSeconds)
		}
		if len(p.InspectFields) == 0 || len(p.InspectFields) > WorkflowMaxInspectFields {
			return fmt.Errorf("inspect_fields must hold 1 to %d field paths when inspect_seconds is set", WorkflowMaxInspectFields)
		}
		seen := map[string]bool{}
		for i, f := range p.InspectFields {
			if !ValidWorkflowFieldPath(f) {
				return fmt.Errorf("inspect_fields[%d] must be a dotted output leaf path starting with a step id or input", i)
			}
			if seen[f] {
				return fmt.Errorf("inspect_fields[%d] repeats a path", i)
			}
			seen[f] = true
		}
	}

	if len(p.Connections)+len(p.SharedConnections) > WorkflowMaxConnections {
		return fmt.Errorf("connections and shared_connections hold %d entries together, over the %d maximum", len(p.Connections)+len(p.SharedConnections), WorkflowMaxConnections)
	}
	for alias, slug := range p.SharedConnections {
		if !workflowNameRe.MatchString(alias) {
			return fmt.Errorf("a shared_connections alias must match %s", workflowNameRe.String())
		}
		if !workflowNameRe.MatchString(slug) {
			return fmt.Errorf("shared_connections.%s must name a workflow_connection record (%s)", alias, workflowNameRe.String())
		}
		if _, dup := p.Connections[alias]; dup {
			return fmt.Errorf("shared_connections.%s is also a connections name: an alias names one connection only", alias)
		}
	}

	if p.Owner != "" {
		if err := workflowDisplayString("owner", p.Owner, WorkflowMaxOwnerBytes); err != nil {
			return err
		}
	}
	if p.MaxActive < 0 || p.MaxActive > WorkflowMaxActiveLimit {
		return fmt.Errorf("max_active must be 1 to %d (absent for no limit)", WorkflowMaxActiveLimit)
	}
	if p.MaxStartsPerHour < 0 || p.MaxStartsPerHour > WorkflowMaxStartsPerHourLimit {
		return fmt.Errorf("max_starts_per_hour must be 1 to %d (absent for no limit)", WorkflowMaxStartsPerHourLimit)
	}
	if p.Monitor != nil {
		if err := p.Monitor.validate(); err != nil {
			return err
		}
	}

	if len(p.Tables) > WorkflowMaxTableGrants {
		return fmt.Errorf("tables holds %d grants, over the %d maximum", len(p.Tables), WorkflowMaxTableGrants)
	}
	for slug, access := range p.Tables {
		if !workflowNameRe.MatchString(slug) {
			return fmt.Errorf("a tables key must name a workflow_table record (%s)", workflowNameRe.String())
		}
		if access != WorkflowTableRead && access != WorkflowTableWrite {
			return fmt.Errorf("tables.%s must be read or write", slug)
		}
	}

	ai := 0
	if p.AIAgents != nil {
		ai++
	}
	if p.AIMaxBudgetUSD != 0 {
		ai++
	}
	if p.AIMaxSteps != 0 {
		ai++
	}
	if ai != 0 && ai != 3 {
		return fmt.Errorf("ai_agents, ai_max_budget_usd and ai_max_steps must be set together, or none of them")
	}
	if ai == 3 {
		if err := workflowSlugList("ai_agents", p.AIAgents, WorkflowMaxAIAgents); err != nil {
			return err
		}
		if math.IsNaN(p.AIMaxBudgetUSD) || p.AIMaxBudgetUSD <= 0 || p.AIMaxBudgetUSD > WorkflowMaxAIBudgetUSD {
			return fmt.Errorf("ai_max_budget_usd must be more than 0 and at most %d", WorkflowMaxAIBudgetUSD)
		}
		if p.AIMaxSteps < 1 || p.AIMaxSteps > WorkflowMaxAISteps {
			return fmt.Errorf("ai_max_steps must be 1 to %d", WorkflowMaxAISteps)
		}
	}
	if p.PrivateActions != nil {
		if err := workflowSlugList("private_actions", p.PrivateActions, WorkflowMaxPrivateActions); err != nil {
			return err
		}
	}
	return validateOrganizationKeys(p.OrganizationKeys)
}

func (m WorkflowMonitor) validate() error {
	if !m.Failures && m.SilenceSeconds == 0 && m.SlowSeconds == 0 && m.VolumePerHour == 0 {
		return fmt.Errorf("monitor must watch something: failures, silence_seconds, slow_seconds or volume_per_hour")
	}
	if m.SilenceSeconds != 0 && (m.SilenceSeconds < 300 || m.SilenceSeconds > 2592000) {
		return fmt.Errorf("monitor.silence_seconds must be 300 to 2592000")
	}
	if m.SlowSeconds != 0 && (m.SlowSeconds < 1 || m.SlowSeconds > 86400) {
		return fmt.Errorf("monitor.slow_seconds must be 1 to 86400")
	}
	if m.VolumePerHour != 0 && (m.VolumePerHour < 1 || m.VolumePerHour > 10000) {
		return fmt.Errorf("monitor.volume_per_hour must be 1 to 10000")
	}
	if m.Channel != "" && !workflowNameRe.MatchString(m.Channel) {
		return fmt.Errorf("monitor.channel must match %s", workflowNameRe.String())
	}
	return nil
}

// validateWorkflowLaunch checks a source's root "launch" against its
// declared inputs.
func validateWorkflowLaunch(raw json.RawMessage, inputsRaw json.RawMessage) error {
	if workflowJSONKind(raw) != '[' {
		return fmt.Errorf("source.launch must be an array of launch entries")
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return fmt.Errorf("source.launch must be an array of launch entries")
	}
	if len(entries) == 0 || len(entries) > WorkflowMaxLaunches {
		return fmt.Errorf("source.launch must hold 1 to %d entries", WorkflowMaxLaunches)
	}
	// Input types as declared: {"name": "string" | "number" | ...}.
	var inputs map[string]json.RawMessage
	_ = json.Unmarshal(inputsRaw, &inputs)
	inputType := func(name string) string {
		var t string
		if json.Unmarshal(inputs[name], &t) != nil {
			return ""
		}
		return t
	}
	kinds := map[string]bool{}
	for i, e := range entries {
		path := fmt.Sprintf("source.launch[%d]", i)
		if workflowJSONKind(e) != '{' {
			return fmt.Errorf("%s must be an object {kind, bindings}", path)
		}
		dec := json.NewDecoder(bytes.NewReader(e))
		dec.DisallowUnknownFields()
		var l WorkflowLaunch
		if err := dec.Decode(&l); err != nil {
			return fmt.Errorf("%s must be an object holding only kind (a string) and bindings (an object of strings)", path)
		}
		if workflowDuplicateTopKey(e) != "" {
			return fmt.Errorf("%s has a duplicate key", path)
		}
		fields, ok := WorkflowLaunchFields[l.Kind]
		if !ok {
			return fmt.Errorf("%s.kind must be detection, sensor, sensors, case, event or artifact", path)
		}
		if kinds[l.Kind] {
			return fmt.Errorf("%s repeats the kind of an earlier entry", path)
		}
		kinds[l.Kind] = true
		if workflowJSONKind(workflowRawField(e, "bindings")) != '{' {
			return fmt.Errorf("%s.bindings must be an object (input name -> item field)", path)
		}
		if workflowDuplicateTopKey(workflowRawField(e, "bindings")) != "" {
			return fmt.Errorf("%s.bindings has a duplicate key", path)
		}
		for input, field := range l.Bindings {
			if !workflowNameRe.MatchString(input) {
				return fmt.Errorf("%s.bindings keys must be input names", path)
			}
			want, ok := fields[field]
			if !ok {
				return fmt.Errorf("%s.bindings.%s must name a field of a %s", path, input, l.Kind)
			}
			got := inputType(input)
			if got == "" {
				return fmt.Errorf("%s.bindings.%s must name an input the source declares", path, input)
			}
			if got != want {
				return fmt.Errorf("%s.bindings.%s binds a %s field to a %s input: the types must match", path, input, want, got)
			}
		}
	}
	return nil
}

// workflowRawField returns one member of a JSON object, or nil.
func workflowRawField(obj json.RawMessage, name string) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(obj, &m) != nil {
		return nil
	}
	return m[name]
}

// WorkflowSourceLaunches returns the launch entries of a source, nil when it
// declares none. It assumes a source that ValidateWorkflowSource accepts.
func WorkflowSourceLaunches(source string) []WorkflowLaunch {
	var top struct {
		Launch []WorkflowLaunch `json:"launch"`
	}
	if json.Unmarshal([]byte(source), &top) != nil {
		return nil
	}
	return top.Launch
}
