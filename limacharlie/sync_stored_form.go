package limacharlie

import (
	"maps"
	"strings"
)

// storedForms gives, per hive, the form in which the API stores a record's
// data when it is not the form the record was written in. Sync compares records
// in that form. Without this, a record written in another accepted form would
// never compare equal to what is stored, and every sync would rewrite it.
// serverManagedTagPrefixes does the same for tags.
//
// A function here returns its result and leaves its argument alone.
var storedForms = map[string]func(map[string]interface{}) map[string]interface{}{
	WorkflowPolicyHive: storedWorkflowPolicy,
}

// inStoredForm returns hsd with its data in the stored form of the hive.
func (hsd SyncHiveData) inStoredForm(hive string) SyncHiveData {
	if form, ok := storedForms[hive]; ok {
		hsd.Data = form(hsd.Data)
	}
	return hsd
}

// drRuleNamespaces are the prefixes of a D&R rule's full name.
var drRuleNamespaces = []string{"general.", "managed.", "service."}

// storedWorkflowPolicy names each rule of dr_rules in full: a name without a
// namespace is a rule of the general namespace. It is the only value of a
// workflow or workflow_policy record that the API changes.
func storedWorkflowPolicy(data map[string]interface{}) map[string]interface{} {
	var rules []interface{}
	switch t := data["dr_rules"].(type) {
	case []interface{}:
		rules = append([]interface{}{}, t...)
	case []string:
		rules = make([]interface{}, len(t))
		for i, name := range t {
			rules[i] = name
		}
	default:
		return data
	}
	for i, rule := range rules {
		if name, ok := rule.(string); ok {
			rules[i] = fullDRRuleName(name)
		}
	}
	out := maps.Clone(data)
	out["dr_rules"] = rules
	return out
}

func fullDRRuleName(name string) string {
	if name == "" {
		return name // refused by the API
	}
	for _, namespace := range drRuleNamespaces {
		if strings.HasPrefix(name, namespace) {
			return name
		}
	}
	return "general." + name
}
