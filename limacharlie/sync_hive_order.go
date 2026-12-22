package limacharlie

import "sort"

// The records of one hive are applied by record name (and workflow policies
// after those of their children), never in Go map order.
// With map order, which records were applied before a refused write differed
// from one run to the next, and a push that changed a hive's records together
// with records that depend on them could be refused or accepted by chance.

// orderedSyncKeys returns the keys of data in the order syncHive writes them.
func orderedSyncKeys(data SyncHiveConfigData) []string {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// orderedHiveKeys returns the keys of one hive of the configuration in the
// order syncHive writes them: by name, except that the policy of a workflow
// comes after the policies of the workflows it starts as children. Writing an
// enabled policy activates its workflow, which the API refuses with
// CHILD_NOT_READY while a child is not active. The children are those of the
// profile the policy names, read from the workflow records of the same
// configuration; without that record the order is by name.
func orderedHiveKeys(hives orgSyncHives, hive string) []string {
	names := orderedSyncKeys(hives[hive])
	if hive != WorkflowPolicyHive {
		return names
	}
	out := make([]string, 0, len(names))
	// seen is set before a policy's children are visited, so workflows that
	// name each other (which the API refuses anyway) end here too.
	seen := make(map[string]bool, len(names))
	var visit func(string)
	visit = func(name string) {
		policy, ok := hives[hive][name]
		if !ok || seen[name] {
			return
		}
		seen[name] = true
		for _, child := range policyChildren(hives[WorkflowHive][name], policy) {
			visit(child)
		}
		out = append(out, name)
	}
	for _, name := range names {
		visit(name)
	}
	return out
}

// policyChildren returns, by name, the workflows that a workflow record pins
// as children in the profile that its policy selects.
func policyChildren(workflow, policy SyncHiveData) []string {
	profile, _ := policy.Data["profile"].(string)
	children := member(member(member(workflow.Data, "profiles"), profile), "children")
	var names []string
	switch t := children.(type) {
	case map[string]interface{}:
		for name := range t {
			names = append(names, name)
		}
	case Dict:
		for name := range t {
			names = append(names, name)
		}
	case map[interface{}]interface{}:
		for name := range t {
			if s, ok := name.(string); ok {
				names = append(names, s)
			}
		}
	}
	sort.Strings(names)
	return names
}

// member returns the value of key in any of the map types that a record's
// data can hold (from JSON, from YAML or built by a caller), or nil.
func member(v interface{}, key string) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		return t[key]
	case Dict:
		return t[key]
	case map[interface{}]interface{}:
		return t[key]
	}
	return nil
}

// orderedStaleKeys returns the keys of current that desired does not hold, in
// the order they are removed: by name.
func orderedStaleKeys(current, desired SyncHiveConfigData) []string {
	stale := SyncHiveConfigData{}
	for k, v := range current {
		if _, ok := desired[k]; !ok {
			stale[k] = v
		}
	}
	return orderedSyncKeys(stale)
}
