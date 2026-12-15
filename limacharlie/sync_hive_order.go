package limacharlie

import "sort"

// The records of one hive are applied by record name, never in Go map order.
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
