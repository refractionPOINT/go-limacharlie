package limacharlie

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)

var (
	workflowOpName    = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)*(@[1-9][0-9]*)?$`)
	workflowExtension = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	workflowIndex     = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})$`)

	// workflowCaptureProtected matches the fields that no run records: credentials, headers and bodies.
	workflowCaptureProtected = regexp.MustCompile(`(?i)(auth|password|passwd|secret|token|cookie|credential|api[_-]?key|private[_-]?key|headers?|body|signature|session[_-]?id)`)
	// workflowCaptureRefused are whole member names, in any case, that a policy may not capture either.
	workflowCaptureRefused = []string{"response", "passphrase", "jwt"}
)

// workflowAgentName is the contract's rule for the name of an AI agent record.
func workflowAgentName(s string) bool {
	return s != "" && len(s) <= 256 && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '/' })
}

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

// workflowCaptureField accepts a step ID, "input" or "config", then a dot and the field. The members are names from
// the data itself, such as create.json.webUrl, so any name goes unless it is a protected one.
func workflowCaptureField(field string) bool {
	step, members, _ := strings.Cut(field, ".")
	if !ValidWorkflowName(step) || members == "" || workflowCaptureProtected.MatchString(field) {
		return false
	}
	for _, name := range strings.Split(members, ".") {
		if slices.ContainsFunc(workflowCaptureRefused, func(refused string) bool { return strings.EqualFold(name, refused) }) {
			return false
		}
	}
	return true
}

// workflowSelector accepts a path of inspect_fields. It is narrower than workflowCaptureField: every part is a plain
// name or an index.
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
	if obj["owner"] != nil && (!literal(p.Owner) || len(p.Owner) > 128) || !workflowRange(obj, "max_active", 1, 50000) || !workflowRange(obj, "max_starts_per_hour", 1, 1000000) {
		return false
	}
	if m := p.Monitor; m != nil {
		fields := obj["monitor"].(wf.Object)
		if !m.Failures && !m.Approvals && len(m.Questions) == 0 && m.SilenceSeconds == 0 && m.SlowSeconds == 0 && m.VolumePerHour == 0 &&
			m.BacklogRuns == 0 && m.QueueDepth == 0 && m.LagSeconds == 0 ||
			!workflowRange(fields, "silence_seconds", 300, 2592000) || !workflowRange(fields, "slow_seconds", 1, 86400) ||
			!workflowRange(fields, "volume_per_hour", 1, 1000000) || !workflowRange(fields, "backlog_runs", 1, 1000000) ||
			!workflowRange(fields, "queue_depth", 1, 1000000) || !workflowRange(fields, "lag_seconds", 10, 86400) ||
			!slices.IsSorted(m.ApprovalRemindersSeconds) ||
			fields["channel"] != nil && !ValidWorkflowName(m.Channel) {
			return false
		}
	}
	// Questions to an AI need a limit of tokens. An older service wants a budget and a number of steps instead.
	budget := obj["ai_max_steps"] != nil || obj["ai_max_budget_usd"] != nil
	if budget && (p.AIMaxBudgetUsd <= 0 || p.AIMaxBudgetUsd > 100 || p.AIMaxSteps < 1 || p.AIMaxSteps > 16) {
		return false
	}
	if obj["ai_agents"] != nil || budget {
		limits, _ := obj["limits"].(wf.Object)
		if len(p.AIAgents) == 0 || !workflowListValid(p.AIAgents, 16, workflowAgentName) || !budget && limits["ai_tokens"] == nil {
			return false
		}
	}
	if p.PrivateActions != nil && (len(p.PrivateActions) == 0 || !workflowListValid(p.PrivateActions, 16, ValidWorkflowName)) {
		return false
	}
	if !workflowRange(obj, "max_start_delay_seconds", 0, 21600) {
		return false
	}
	if p.InspectSeconds != 0 && (p.InspectSeconds < 60 || p.InspectSeconds > 604800 || p.InspectFields == nil && !p.InspectStepValues) {
		return false
	}
	if p.InspectFields != nil && (p.InspectSeconds == 0 || len(p.InspectFields) == 0 || !workflowListValid(p.InspectFields, 64, workflowSelector)) {
		return false
	}
	return p.Capture == nil || len(p.Capture.Fields) > 0 && workflowListValid(p.Capture.Fields, 256, workflowCaptureField) && p.Capture.RetentionSeconds >= 60 && p.Capture.RetentionSeconds <= 2592000
}

// workflowApprover is an entry of approvers as the service compares it: the
// case of the letters a-z in an address does not count.
func workflowApprover(entry string) string {
	if strings.HasPrefix(entry, "key:") {
		return entry
	}
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, entry)
}

func workflowOnce(field string, entries []string, key func(string) string) error {
	seen := map[string]int{}
	for i, entry := range entries {
		if first, repeated := seen[key(entry)]; repeated {
			return workflowRequestError("%s[%d] repeats %s[%d]", field, i, field, first)
		}
		seen[key(entry)] = i
	}
	return nil
}

// workflowEffectiveSettings refuses the settings of a policy to write that
// could never have an effect, as the service does, and says what they need. The
// policy fits its schema. tests/workflow/policy_settings.json has the cases.
func workflowEffectiveSettings(p wf.Policy) error {
	const later = "monitor.approval_escalation.approvers"
	if m := p.Monitor; m != nil {
		if !m.Failures && !m.Approvals && len(m.Questions) == 0 && m.SilenceSeconds == 0 && m.SlowSeconds == 0 && m.VolumePerHour == 0 &&
			m.BacklogRuns == 0 && m.QueueDepth == 0 && m.LagSeconds == 0 {
			return workflowRequestError("monitor must turn on at least one of failures, approvals, questions, silence_seconds, slow_seconds, volume_per_hour, backlog_runs, queue_depth or lag_seconds (omit monitor for none)")
		}
		if m.ApprovalChannel != "" && !m.Approvals && len(m.Questions) == 0 {
			return workflowRequestError("monitor.approval_channel needs monitor.approvals or monitor.questions, whose messages it takes")
		}
		if len(m.ApprovalRemindersSeconds) > 0 && !m.Approvals {
			return workflowRequestError("monitor.approval_reminders_seconds needs monitor.approvals: true, the message that it repeats")
		}
		for i := 1; i < len(m.ApprovalRemindersSeconds); i++ {
			if m.ApprovalRemindersSeconds[i] <= m.ApprovalRemindersSeconds[i-1] {
				return workflowRequestError("monitor.approval_reminders_seconds[%d] must be more than the entry before it: each counts from when the approval was asked for", i)
			}
		}
		if e := m.ApprovalEscalation; e != nil {
			if !m.Approvals {
				return workflowRequestError("monitor.approval_escalation needs monitor.approvals: true")
			}
			if err := workflowOnce(later, e.Approvers, workflowApprover); err != nil {
				return err
			}
			if len(e.Approvers) > 0 && len(p.Approvers) == 0 {
				return workflowRequestError("%s needs approvers: without that list everybody who holds workflow.approve may decide from the start", later)
			}
		}
	}
	if err := workflowOnce("approvers", p.Approvers, workflowApprover); err != nil {
		return err
	}
	if p.AIMaxBudgetUsd != 0 {
		return workflowRequestError("ai_max_budget_usd is not supported: most AI providers do not report a price; bound the AI agents of a workflow with limits.ai_tokens")
	}
	if p.AIMaxSteps != 0 {
		return workflowRequestError("ai_max_steps is not supported: bound the AI agents of a workflow with limits.ai_tokens")
	}
	if p.AIAgents == nil {
		return nil
	}
	if len(p.AIAgents) == 0 {
		return workflowRequestError("ai_agents must hold from 1 to 16 entries (omit it for none)")
	}
	if len(p.AIAgents) > 16 {
		return workflowRequestError("ai_agents must hold at most 16 entries")
	}
	for i, name := range p.AIAgents {
		if !workflowAgentName(name) {
			return workflowRequestError("ai_agents[%d] must be the name of an ai_agent record: 1 to 256 bytes without a slash or a control character", i)
		}
	}
	if err := workflowOnce("ai_agents", p.AIAgents, strings.Clone); err != nil {
		return err
	}
	if p.Limits == nil || p.Limits.AITokens == 0 {
		return workflowRequestError("limits.ai_tokens is required with ai_agents: how many tokens one run may use")
	}
	return nil
}
