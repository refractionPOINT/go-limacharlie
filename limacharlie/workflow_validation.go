package limacharlie

import (
	"regexp"
	"strings"
	"unicode"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

var (
	workflowOpName    = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)*(@[1-9][0-9]*)?$`)
	workflowExtension = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	workflowIndex     = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})$`)
	workflowProtected = regexp.MustCompile(`(?i)(auth|password|passwd|secret|token|cookie|credential|api[_-]?key|private[_-]?key|headers?|body|signature|session[_-]?id)`)
)

func workflowListValid(list []string, limit int, valid func(string) bool) bool {
	if len(list) > limit {
		return false
	}
	seen := map[string]bool{}
	for _, s := range list {
		if seen[s] || !valid(s) {
			return false
		}
		seen[s] = true
	}
	return true
}

func workflowSelector(path string) bool {
	parts := strings.Split(path, ".")
	if len(parts) < 2 || len(parts) > 16 {
		return false
	}
	for i, s := range parts {
		if i > 0 {
			if workflowIndex.MatchString(s) {
				continue
			}
			switch s {
			case "body", "raw", "raw_body", "headers", "response", "request":
				return false
			}
		}
		if !ValidWorkflowName(s) || workflowNameIsSensitive(s) {
			return false
		}
	}
	return true
}

func workflowRange(obj wf.Object, key string, lo, hi float64) bool {
	v, ok := obj[key]
	if !ok {
		return true
	}
	n, ok := v.(float64)
	return ok && lo <= n && n <= hi
}

// Hive checks presence as well as value. Keep the original object for
// optional scalar fields whose Go zero value also represents omission.
func workflowSettings(p wf.Policy, obj wf.Object) bool {
	literal := func(s string) bool {
		return s != "" && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
	}
	if !workflowListValid(p.DrRules, 256, func(s string) bool { return len(s) <= 256 && literal(s) && !strings.ContainsAny(s, "*?[]") }) ||
		!workflowListValid(p.HttpHosts, 64, workflowPublicHost) || !workflowListValid(p.Extensions, 64, workflowExtension.MatchString) ||
		!workflowListValid(p.Operations, 512, func(s string) bool { return len(s) <= 128 && workflowOpName.MatchString(s) }) ||
		!workflowListValid(p.ActivityClasses, 512, ValidWorkflowName) || len(p.Targets) > 2000 || len(p.Connections)+len(p.SharedConnections) > WorkflowMaxConnections || len(p.Tables) > 16 {
		return false
	}
	for alias, name := range p.SharedConnections {
		if _, clash := p.Connections[alias]; clash || !ValidWorkflowName(alias) || !ValidWorkflowName(name) {
			return false
		}
	}
	for name, access := range p.Tables {
		if !ValidWorkflowName(name) || access != "read" && access != "write" {
			return false
		}
	}
	if obj["owner"] != nil && (!literal(p.Owner) || len(p.Owner) > 128) || !workflowRange(obj, "max_active", 1, 1000) || !workflowRange(obj, "max_starts_per_hour", 1, 10000) {
		return false
	}
	if m := p.Monitor; m != nil {
		fields := obj["monitor"].(wf.Object)
		if !m.Failures && m.SilenceSeconds == 0 && m.SlowSeconds == 0 && m.VolumePerHour == 0 ||
			!workflowRange(fields, "silence_seconds", 300, 2592000) || !workflowRange(fields, "slow_seconds", 1, 86400) ||
			!workflowRange(fields, "volume_per_hour", 1, 10000) || fields["channel"] != nil && !ValidWorkflowName(m.Channel) {
			return false
		}
	}
	if obj["ai_agents"] != nil || obj["ai_max_steps"] != nil || obj["ai_max_budget_usd"] != nil {
		if len(p.AIAgents) == 0 || !workflowListValid(p.AIAgents, 16, ValidWorkflowName) || p.AIMaxBudgetUsd <= 0 || p.AIMaxBudgetUsd > 100 || p.AIMaxSteps < 1 || p.AIMaxSteps > 16 {
			return false
		}
	}
	if p.PrivateActions != nil && (len(p.PrivateActions) == 0 || !workflowListValid(p.PrivateActions, 16, ValidWorkflowName)) {
		return false
	}
	if p.InspectSeconds == 0 {
		if p.InspectFields != nil {
			return false
		}
	} else if p.InspectSeconds < 60 || p.InspectSeconds > 604800 || len(p.InspectFields) == 0 || !workflowListValid(p.InspectFields, 64, workflowSelector) {
		return false
	}
	return p.Capture == nil || len(p.Capture.Fields) > 0 && workflowListValid(p.Capture.Fields, 256, workflowSelector) && p.Capture.RetentionSeconds >= 60 && p.Capture.RetentionSeconds <= 2592000
}
