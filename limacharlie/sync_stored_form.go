package limacharlie

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// storedForms gives, per hive whose records the API changes when it stores
// them, a common form for a record as it was written and as it is stored. Sync
// compares records in that form. Without this, a record written in another
// accepted form would never compare equal to what is stored, and every sync
// would write it again. serverManagedTagPrefixes does the same for tags.
//
// current is the data that the record would replace, nil when there is none.
// A function here returns its result and leaves its arguments alone. What it
// does not know it keeps: a record that is written once too often is harmless,
// a change that sync does not see is not.
var storedForms = map[string]func(data, current map[string]interface{}) map[string]interface{}{
	WorkflowPolicyHive: storedWorkflowPolicy,
	"lookup":           storedLookup,
	"dr-general":       storedDRRule,
	"dr-managed":       storedDRRule,
	"dr-service":       storedDRRule,
	aiMemoryHive:       storedAIMemory,
	"cloud_sensor":     storedCloudSensor,
}

// inStoredForm returns hsd with its data in the form in which records of the
// hive are compared, as if it were written over current.
func (hsd SyncHiveData) inStoredForm(hive string, current map[string]interface{}) SyncHiveData {
	if form, ok := storedForms[hive]; ok {
		hsd.Data = form(hsd.Data, current)
	}
	return hsd
}

// jsonCopy returns a deep copy of data with plain JSON types. It reports false
// for data that is not JSON.
func jsonCopy(data map[string]interface{}) (map[string]interface{}, bool) {
	b, err := json.Marshal(data)
	if err != nil {
		return nil, false
	}
	// Numbers keep their text: a float64 would make large ones equal.
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out map[string]interface{}
	if err := dec.Decode(&out); err != nil {
		return nil, false
	}
	return out, true
}

// isEmptyJSON reports whether a value of jsonCopy is null, "" or an empty
// object or list.
func isEmptyJSON(value interface{}) bool {
	switch t := value.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case map[string]interface{}:
		return len(t) == 0
	case []interface{}:
		return len(t) == 0
	}
	return false
}

// storedLookup gives a lookup's entries as lookup_data. The API turns
// newline_content (one entry per line) and yaml_content into lookup_data, and
// adds an empty optimized_lookup_data to a lookup that was written without one.
func storedLookup(data, _ map[string]interface{}) map[string]interface{} {
	out, ok := jsonCopy(data)
	if !ok {
		return data
	}
	if text, _ := out["newline_content"].(string); text != "" {
		entries := map[string]interface{}{}
		for _, line := range strings.Split(text, "\n") {
			if line = strings.TrimRight(line, "\r"); line != "" {
				entries[line] = map[string]interface{}{}
			}
		}
		out["lookup_data"] = entries
		delete(out, "newline_content")
	}
	if text, _ := out["yaml_content"].(string); text != "" {
		var entries map[string]map[string]interface{}
		if err := yaml.Unmarshal([]byte(text), &entries); err != nil {
			return data // refused by the API
		}
		out["lookup_data"] = entries
		delete(out, "yaml_content")
		if out, ok = jsonCopy(out); !ok {
			return data
		}
	}
	if optimized, ok := out["optimized_lookup_data"].(map[string]interface{}); ok {
		maps.DeleteFunc(optimized, func(_ string, v interface{}) bool { return isEmptyJSON(v) })
	}
	for _, field := range []string{"lookup_data", "optimized_lookup_data", "newline_content", "yaml_content"} {
		if isEmptyJSON(out[field]) {
			delete(out, field)
		}
	}
	return out
}

// storedDRRule gives a D&R rule without the pivot_stamp, which only the API
// writes (it ignores the one it is sent), and with acl_scopes as the API stores
// them: trimmed, in lower case and without duplicates.
//
// acl_scopes_author is compared on purpose. It names the API key that "*" in
// acl_scopes stands for, and only a write by another key replaces it. So a rule
// with "*" whose configuration does not name that key is written on every sync:
// that is what keeps such a rule working after its key is replaced.
func storedDRRule(data, _ map[string]interface{}) map[string]interface{} {
	out := maps.Clone(data)
	delete(out, "pivot_stamp")

	var scopes []string
	switch t := out["acl_scopes"].(type) {
	case []string:
		scopes = t
	case []interface{}:
		for _, scope := range t {
			name, ok := scope.(string)
			if !ok {
				return out // refused by the API
			}
			scopes = append(scopes, name)
		}
	default:
		return out
	}
	stored := []interface{}{}
	for _, name := range scopes {
		name = strings.ToLower(strings.TrimSpace(name))
		if !slices.Contains(stored, interface{}(name)) {
			stored = append(stored, name)
		}
	}
	out["acl_scopes"] = stored
	return out
}

// storedAIMemory gives the memories of an ai_memory record after the write. The
// API merges a write into the stored record: a memory that the write does not
// name stays, and one whose value is null is removed.
func storedAIMemory(data, current map[string]interface{}) map[string]interface{} {
	out, ok := jsonCopy(data)
	if !ok {
		return data
	}
	written, ok := out["memories"].(map[string]interface{})
	if !ok && out["memories"] != nil {
		return data // refused by the API
	}
	memories := map[string]interface{}{}
	if stored, ok := jsonCopy(current); ok {
		if m, ok := stored["memories"].(map[string]interface{}); ok {
			memories = m
		}
	}
	maps.Copy(memories, written)
	maps.DeleteFunc(memories, func(_ string, v interface{}) bool { return v == nil })
	if out == nil {
		out = map[string]interface{}{}
	}
	out["memories"] = memories
	if len(memories) == 0 {
		delete(out, "memories")
	}
	return out
}

// cloudSensorFreeForm are the fields of a cloud sensor whose content is not a
// fixed set of settings. The API stores that content as it was written.
var cloudSensorFreeForm = map[string]bool{
	"parameters": true, "variables": true, "transform": true, "parsing_grok": true, "json": true, "headers": true,
}

// cloudSensorOptional are the settings of a cloud sensor for which false or ""
// is not the same as leaving the setting out.
var cloudSensorOptional = map[string]bool{
	"collect_approval_requests": true, "collect_unified_audit": true, "collect_system_audit": true, "equals": true,
}

// storedCloudSensor gives a cloud sensor without the settings that have no
// value. The API stores every setting of the sensor type, with "", 0, false or
// null for most of those that were left out, and leaves some out that were
// written with such a value. It also sets the organization in the identity to
// the record's own, and trims the credentials of the Google Cloud types.
func storedCloudSensor(data, _ map[string]interface{}) map[string]interface{} {
	out, ok := jsonCopy(data)
	if !ok {
		return data
	}
	sensorType, _ := out["sensor_type"].(string)
	if sensor, ok := out[sensorType].(map[string]interface{}); ok {
		if options, ok := sensor["client_options"].(map[string]interface{}); ok {
			if identity, ok := options["identity"].(map[string]interface{}); ok {
				delete(identity, "oid")
			}
		}
		if creds, ok := sensor["service_account_creds"].(string); ok && (sensorType == "pubsub" || sensorType == "gcs") {
			sensor["service_account_creds"] = strings.TrimSpace(creds)
		}
	}
	dropUnsetSettings(out)
	return out
}

// dropUnsetSettings removes the settings without a value from value, a cloud
// sensor or a part of one. The items of a list all stay.
func dropUnsetSettings(value interface{}) {
	switch t := value.(type) {
	case []interface{}:
		for _, item := range t {
			dropUnsetSettings(item)
		}
	case map[string]interface{}:
		for name, setting := range t {
			if !cloudSensorFreeForm[name] {
				dropUnsetSettings(setting)
			}
			unset := isEmptyJSON(setting) || setting == false || setting == json.Number("0")
			if unset && (setting == nil || !cloudSensorOptional[name]) {
				delete(t, name)
			}
		}
	}
}

// drRuleNamespaces are the prefixes of a D&R rule's full name.
var drRuleNamespaces = []string{"general.", "managed.", "service."}

// storedWorkflowPolicy names each rule of dr_rules in full: a name without a
// namespace is a rule of the general namespace. It is the only value of a
// workflow or workflow_policy record that the API changes.
func storedWorkflowPolicy(data, _ map[string]interface{}) map[string]interface{} {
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
