package limacharlie

import (
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// syncHivePageSize is the page size used when reading hives for a sync. The
// server still bounds the byte size of each page.
const syncHivePageSize = 500

// serverManagedTagPrefixes are tags Hive writes onto a record itself. Sync
// leaves them out of what it reads, exports and compares, and never sends
// them: Hive stamps them again on every write. Without this, a record written
// without the tag (the normal way to write one) would never compare equal to
// what Hive stores, and every sync would rewrite it.
//
// mailsec_provider: Hive tags each connection "mailsec:provider:<provider>"
// from its provider field, for routing and the one-enabled-connection-per-
// provider check.
var serverManagedTagPrefixes = map[string][]string{
	"mailsec_provider": {"mailsec:provider:"},
}

// withoutServerManagedTags returns tags minus the ones Hive manages for hive.
// It never modifies tags in place.
func withoutServerManagedTags(hive string, tags []string) []string {
	prefixes := serverManagedTagPrefixes[hive]
	if len(prefixes) == 0 || len(tags) == 0 {
		return tags
	}
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		managed := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(tag, prefix) {
				managed = true
				break
			}
		}
		if !managed {
			out = append(out, tag)
		}
	}
	return out
}

// orderedSyncHiveNames returns the hives of a configuration in the order
// syncHive applies them: KnownHives order first (which puts a product's
// provider records before the records that use them), then OptInSyncHives
// (a workflow's source before its policy), then any other hive by name. Map order would make which hive fails first, and what was already
// applied when it does, differ from one run to the next.
func orderedSyncHiveNames(hives orgSyncHives) []string {
	names := make([]string, 0, len(hives))
	seen := make(map[string]struct{}, len(hives))
	for _, hive := range append(append([]string{}, KnownHives...), OptInSyncHives...) {
		if _, ok := hives[hive]; ok {
			names = append(names, hive)
			seen[hive] = struct{}{}
		}
	}
	var rest []string
	for hive := range hives {
		if _, ok := seen[hive]; !ok {
			rest = append(rest, hive)
		}
	}
	sort.Strings(rest)
	return append(names, rest...)
}

type SyncHiveConfigData map[string]SyncHiveData
type SyncHiveData struct {
	// Apply-time version only; never serialized into Git.
	writeVersion string
	etag         string
	Data         map[string]interface{} `json:"data" yaml:"data,omitempty"`
	UsrMtd       UsrMtd                 `json:"usr_mtd" yaml:"usr_mtd"`
}

// syncFetchHive reads every hive enabled in syncHiveOpts, concurrently.
//
// With skipUnauthorized false, the first failure (in hive name order) fails
// the fetch. With it true, a hive the credentials may not read (the API's
// UNAUTHORIZED error) is left out of the result entirely and reported in the
// returned list, sorted by hive name; any other failure is still fatal.
//
// A hive the API does not know (UNKNOWN_HIVE: the deployment has it disabled)
// holds nothing to back up, so it is always skipped, whatever skipUnauthorized
// says, and reported with reason SyncSkipReasonUnknownHive.
//
// Every fetch is waited for before returning, so no goroutine outlives the
// call and the outcome does not depend on which request failed first.
func (org *Organization) syncFetchHive(syncHiveOpts map[string]bool, skipUnauthorized bool) (orgSyncHives, []SyncSkippedHive, error) {
	orgInfo, err := org.GetInfo()
	if err != nil {
		return nil, nil, err
	}

	names := make([]string, 0, len(syncHiveOpts))
	for hiveName, enabled := range syncHiveOpts {
		if enabled {
			names = append(names, hiveName)
		}
	}
	sort.Strings(names)

	type fetchResult struct {
		data SyncHiveConfigData
		err  error
	}
	// One slot per hive, each written by exactly one goroutine, and read only
	// after wg.Wait().
	results := make([]fetchResult, len(names))
	var wg sync.WaitGroup
	for i, hiveName := range names {
		wg.Add(1)
		go func(i int, hive string) {
			defer wg.Done()
			data, err := org.fetchHiveConfigData(HiveArgs{HiveName: hive, PartitionKey: orgInfo.OID})
			results[i] = fetchResult{data: data, err: err}
		}(i, hiveName)
	}
	wg.Wait()

	hiveSync := orgSyncHives{}
	skipped := []SyncSkippedHive{}
	for i, hiveName := range names {
		res := results[i]
		if res.err != nil {
			if unknownHiveAPIError(res.err) {
				skipped = append(skipped, SyncSkippedHive{
					Hive:   hiveName,
					Reason: SyncSkipReasonUnknownHive,
					Error:  res.err.Error(),
				})
				continue
			}
			if skipUnauthorized {
				if permission, ok := unauthorizedAPIError(res.err); ok {
					skipped = append(skipped, SyncSkippedHive{
						Hive:       hiveName,
						Reason:     SyncSkipReasonUnauthorized,
						Permission: permission,
						Error:      res.err.Error(),
					})
					continue
				}
			}
			return nil, nil, res.err
		}
		hiveSync[hiveName] = res.data
	}
	return hiveSync, skipped, nil
}

// strictSyncHives are the hives whose refused write stops a push even when it
// continues past refused records: the sections before the hives use their
// records, and sync cannot tell which (see sync_push_report.go).
var strictSyncHives = map[string]bool{"secret": true, "yara": true, "lookup": true}

// syncHive applies the hives of hiveConfigData that opts selects. With state
// nil it stops at the first failed write. With a state (the push continues
// past refused records) a write or removal the API refuses is recorded there
// and the push goes on; a record that depends on a held one is skipped (see
// sync_push_report.go).
func (org *Organization) syncHive(hiveConfigData orgSyncHives, opts SyncOptions, state *syncPushState) ([]OrgSyncOperation, error) {
	orgInfo, err := org.GetInfo()
	if err != nil {
		return nil, err
	}

	var orgOps []OrgSyncOperation
	var deferredRemovals []func() error
	// With a state, every hive's stale records are collected here, in the
	// reverse of the apply order, and removed after all writes (see
	// removeStaleInOrder).
	var staleByHive [][]staleRecord
	for _, hiveName := range orderedSyncHiveNames(hiveConfigData) {
		newConfigData := hiveConfigData[hiveName]

		// Only sync hives that are specified.
		if opts.SyncHives == nil || !opts.SyncHives[hiveName] {
			continue
		}

		// grab current config data as to determine if update or add needs to be processed
		currentConfigData, err := org.fetchHiveConfigData(HiveArgs{
			HiveName:     hiveName,
			PartitionKey: orgInfo.OID,
		})
		if err != nil {
			return orgOps, err
		}

		// now check if we need to update or add new data for this particular hive
		for _, hiveKey := range orderedSyncKeys(newConfigData) {
			ncd := newConfigData[hiveKey]
			var stored *SyncHiveData
			if cur, ok := currentConfigData[hiveKey]; ok {
				stored = &cur
			}
			// A dry run must reject the same stale approval as a write.
			if hiveName == WorkflowPolicyHive {
				expected := "0"
				if stored != nil {
					expected = stored.etag
				}
				if expected == "" || opts.WorkflowApprovals[hiveKey].PolicyETag != expected {
					return orgOps, ErrWorkflowRecordChanged
				}
			}
			// writeFailed reports whether the push goes on past a failed
			// write of this record: it does when the API refused the record
			// and the push continues past refusals.
			writeFailed := func(operation string, err error) bool {
				if state == nil || strictSyncHives[hiveName] {
					return false
				}
				code, msg, refused := recordRefusal(err)
				if !refused {
					return false
				}
				state.refuse(hiveName, hiveKey, operation, code, msg, stored)
				return true
			}
			// heldBack reports whether the record waits on a record of this
			// push that was refused or skipped, and if so skips it.
			heldBack := func(operation string) bool {
				if state == nil || opts.IsDryRun {
					return false
				}
				deps := state.heldWriteDeps(hiveName, hiveKey, ncd.Data)
				if len(deps) == 0 {
					return false
				}
				state.skip(hiveName, hiveKey, operation, deps, stored)
				return true
			}
			// A tag Hive manages is never sent, so a configuration exported
			// before sync dropped it still compares equal.
			ncd.UsrMtd.Tags = withoutServerManagedTags(hiveName, ncd.UsrMtd.Tags)
			// if key does not exist in current config data
			// new data needs to be added
			if _, ok := currentConfigData[hiveKey]; !ok {
				op := OrgSyncOperation{
					ElementType:                   OrgSyncOperationElementType.Hives,
					ElementName:                   hiveName + "/" + hiveKey,
					WorkflowPreparationUnverified: opts.IsDryRun && hiveName == WorkflowPolicyHive,
					IsAdded:                       true,
					IsRemoved:                     false,
				}
				if opts.IsDryRun {
					orgOps = append(orgOps, op)
					continue
				}
				if heldBack(SyncRecordAdd) {
					continue
				}
				ha := HiveArgs{Key: hiveKey, HiveName: hiveName, PartitionKey: orgInfo.OID}
				if isCASSyncHive(hiveName) {
					err = org.workflowSyncWrite(opts, ha, ncd, "")
				} else {
					err = org.addHiveConfigData(ha, ncd)
				}
				if err != nil {
					if writeFailed(SyncRecordAdd, err) {
						continue
					}
					return orgOps, err
				}
				orgOps = append(orgOps, op)
			} else {
				// if new config data exists in current config
				// check to see if data is equal if not update
				curData := currentConfigData[hiveKey]
				var equals bool
				if isWorkflowHive(hiveName) {
					equals = workflowEqual(ncd.Data, curData.Data) && workflowMetadataEqual(ncd.UsrMtd, curData.UsrMtd)
				} else {
					equals, err = ncd.Equals(curData)
				}
				if err != nil {
					return orgOps, err
				}
				op := OrgSyncOperation{
					ElementType:                   OrgSyncOperationElementType.Hives,
					ElementName:                   hiveName + "/" + hiveKey,
					WorkflowPreparationUnverified: opts.IsDryRun && hiveName == WorkflowPolicyHive,
					IsAdded:                       false,
					IsRemoved:                     false,
				}
				ncd.writeVersion = curData.writeVersion
				if equals {
					if hiveName == WorkflowPolicyHive && !opts.IsDryRun {
						ha := HiveArgs{Key: hiveKey, HiveName: hiveName, PartitionKey: orgInfo.OID}
						if err := org.workflowSyncWrite(opts, ha, ncd, curData.etag); err != nil {
							return orgOps, err
						}
					}
					orgOps = append(orgOps, op)
				} else { // not equal run hive update
					if opts.IsDryRun {
						op.IsAdded = true
						orgOps = append(orgOps, op)
						continue
					}
					if heldBack(SyncRecordUpdate) {
						continue
					}
					ha := HiveArgs{Key: hiveKey, HiveName: hiveName, PartitionKey: orgInfo.OID}
					if isCASSyncHive(hiveName) {
						if curData.etag == "" {
							return orgOps, fmt.Errorf("%s/%s: missing native etag; reload before applying", hiveName, hiveKey)
						}
						err = org.workflowSyncWrite(opts, ha, ncd, curData.etag)
					} else {
						err = org.updateHiveConfigData(ha, ncd)
					}
					if err != nil {
						if writeFailed(SyncRecordUpdate, err) {
							continue
						}
						return orgOps, err
					}
					op.IsAdded = true
					orgOps = append(orgOps, op)
				}
			}
		}

		// only remove values from org if IsForce is set
		if !opts.IsForce {
			continue
		}

		// now that keys have been added or updated for this hive
		// identify what keys should be removed
		if state != nil {
			// A push that continues past refused records removes nothing
			// until every hive is written: a record refused in a later hive
			// may still use a record of an earlier one, which then must stay.
			staleByHive = append(staleByHive, staleRecordsOf(hiveName, currentConfigData, newConfigData, opts))
			continue
		}
		removeStale := func() error {
			var err error
			orgOps, err = org.removeStaleHiveRecords(orgInfo.OID, hiveName, currentConfigData, newConfigData, opts, orgOps)
			return err
		}
		if deferSyncRemovals(hiveName, opts) {
			// A workflow policy may use its source, shared connections,
			// tables, tests and agents, so what the other hives wrote is
			// settled before anything is removed, and removals run in the
			// reverse of the apply order (see KnownHives and OptInSyncHives).
			// A failed write stops the push before any of these removals.
			deferredRemovals = append(deferredRemovals, removeStale)
			continue
		}
		if err := removeStale(); err != nil {
			return orgOps, err
		}
	}
	for i := len(deferredRemovals) - 1; i >= 0; i-- {
		if err := deferredRemovals[i](); err != nil {
			return orgOps, err
		}
	}
	if state != nil {
		var stale []staleRecord
		for i := len(staleByHive) - 1; i >= 0; i-- {
			stale = append(stale, staleByHive[i]...)
		}
		return org.removeStaleInOrder(orgInfo.OID, usersFirst(stale), opts, orgOps, state)
	}
	return orgOps, nil
}

// staleRecord is a record a forced push removes: in the org, not in the config.
type staleRecord struct {
	hive   string
	key    string
	stored SyncHiveData
}

// staleRecordsOf returns the records of a hive that the new configuration does
// not name and whose tags match the tag filter, in the hive's removal order.
func staleRecordsOf(hive string, current, desired SyncHiveConfigData, opts SyncOptions) []staleRecord {
	var out []staleRecord
	for _, k := range orderedStaleKeys(current, desired) {
		if len(opts.Tags) != 0 && !slicesContainSameItems(current[k].UsrMtd.Tags, opts.Tags) {
			continue
		}
		out = append(out, staleRecord{hive: hive, key: k, stored: current[k]})
	}
	return out
}

// usersFirst orders stale records so that a record comes before every stale
// record it uses (recordReferences of its stored version): a removal refused
// or skipped then holds what it uses before that comes up. Records that use
// each other (a cycle, found as a strongly connected component; which of them
// will be refused cannot be known in advance) go together,
// in the given order, once nothing outside them still uses them. Among the
// records (or cycles) that are ready, the one first in the given order goes
// first.
func usersFirst(stale []staleRecord) []staleRecord {
	n := len(stale)
	index := make(map[string]int, n)
	for i, r := range stale {
		index[r.hive+"/"+r.key] = i
	}
	uses := make([][]int, n)
	for i, r := range stale {
		for _, ref := range recordReferences(r.hive, r.key, r.stored.Data) {
			if j, ok := index[ref]; ok {
				uses[i] = append(uses[i], j)
			}
		}
	}
	comp, members := stronglyConnected(uses)
	// waiting[c]: uses of a record of c by records of other components not
	// removed yet.
	waiting := make([]int, len(members))
	for i := range uses {
		for _, j := range uses[i] {
			if comp[i] != comp[j] {
				waiting[comp[j]]++
			}
		}
	}
	// ready holds the components nothing left uses, earliest first (members
	// are sorted, so members[c][0] is a component's place in the given order).
	ready := &readyComponents{first: func(c int) int { return members[c][0] }}
	for c := range members {
		if waiting[c] == 0 {
			heap.Push(ready, c)
		}
	}
	out := make([]staleRecord, 0, n)
	for ready.Len() > 0 {
		next := heap.Pop(ready).(int)
		for _, i := range members[next] {
			out = append(out, stale[i])
			for _, j := range uses[i] {
				if comp[j] != next {
					if waiting[comp[j]]--; waiting[comp[j]] == 0 {
						heap.Push(ready, comp[j])
					}
				}
			}
		}
	}
	return out
}

// readyComponents is a min-heap of component ids by their first record.
type readyComponents struct {
	ids   []int
	first func(int) int
}

func (r *readyComponents) Len() int           { return len(r.ids) }
func (r *readyComponents) Less(a, b int) bool { return r.first(r.ids[a]) < r.first(r.ids[b]) }
func (r *readyComponents) Swap(a, b int)      { r.ids[a], r.ids[b] = r.ids[b], r.ids[a] }
func (r *readyComponents) Push(x any)         { r.ids = append(r.ids, x.(int)) }
func (r *readyComponents) Pop() any {
	x := r.ids[len(r.ids)-1]
	r.ids = r.ids[:len(r.ids)-1]
	return x
}

// stronglyConnected returns the strongly connected component of every node of
// the graph (Tarjan), and each component's nodes in ascending order. The
// condensation is acyclic, so usersFirst releases every component.
func stronglyConnected(edges [][]int) (comp []int, members [][]int) {
	n := len(edges)
	comp = make([]int, n)
	order := make([]int, n)
	low := make([]int, n)
	onStack := make([]bool, n)
	for i := range order {
		order[i] = -1
	}
	var stack []int
	counter := 0
	var visit func(v int)
	visit = func(v int) {
		order[v], low[v] = counter, counter
		counter++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range edges[v] {
			if order[w] == -1 {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], order[w])
			}
		}
		if low[v] == order[v] {
			c := len(members)
			var group []int
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp[w] = c
				group = append(group, w)
				if w == v {
					break
				}
			}
			sort.Ints(group)
			members = append(members, group)
		}
	}
	for v := 0; v < n; v++ {
		if order[v] == -1 {
			visit(v)
		}
	}
	return comp, members
}

// removeStaleInOrder removes stale records in the given order, for a push that
// continues past refused records: a record that a held record (refused or
// skipped, in a write or a removal before it) still uses stays and is reported
// as skipped, a refused removal is reported and the others go on, and a record
// already gone counts as removed.
func (org *Organization) removeStaleInOrder(oid string, stale []staleRecord, opts SyncOptions, orgOps []OrgSyncOperation, state *syncPushState) ([]OrgSyncOperation, error) {
	for _, r := range stale {
		op := OrgSyncOperation{
			ElementType: OrgSyncOperationElementType.Hives,
			ElementName: r.hive + "/" + r.key,
			IsAdded:     false,
			IsRemoved:   true,
		}
		if opts.IsDryRun {
			orgOps = append(orgOps, op)
			continue
		}
		stored := r.stored
		if users := state.heldUsers(r.hive, r.key); len(users) != 0 {
			state.skip(r.hive, r.key, SyncRecordRemove, users, &stored)
			continue
		}
		if err := org.removeHiveConfigData(HiveArgs{Key: r.key, PartitionKey: oid, HiveName: r.hive}); err != nil {
			if apiErrorCode(err) == "RECORD_NOT_FOUND" {
				// Already gone: what the removal was for.
				orgOps = append(orgOps, op)
				continue
			}
			if code, msg, refused := recordRefusal(err); refused {
				state.refuse(r.hive, r.key, SyncRecordRemove, code, msg, &stored)
				continue
			}
			return orgOps, err
		}
		orgOps = append(orgOps, op)
	}
	return orgOps, nil
}

func (org *Organization) fetchHiveConfigData(args HiveArgs) (SyncHiveConfigData, error) {
	hiveClient := NewHiveClient(org)

	// Walk the hive page by page: a big hive is never requested in one
	// response (which the server may refuse), and only the fields the sync
	// compares are kept from each page.
	currentHiveDataConfig := map[string]SyncHiveData{}
	err := hiveClient.ListPages(args, ListPageOptions{Limit: syncHivePageSize}, func(page HiveConfigData) error {
		for k, v := range page {
			currentHiveDataConfig[k] = SyncHiveData{
				Data: v.Data,
				UsrMtd: UsrMtd{
					Enabled: v.UsrMtd.Enabled,
					Expiry:  v.UsrMtd.Expiry,
					Tags:    withoutServerManagedTags(args.HiveName, v.UsrMtd.Tags),
					Comment: v.UsrMtd.Comment,
				},
			}
			if isCASSyncHive(args.HiveName) {
				rec := currentHiveDataConfig[k]
				rec.etag = v.SysMtd.Etag
				rec.writeVersion = v.SysMtd.WriteVersion
				rec.UsrMtd.UIActions = v.UsrMtd.UIActions
				currentHiveDataConfig[k] = rec
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return currentHiveDataConfig, nil
}

func (org *Organization) updateHiveConfigData(ha HiveArgs, hd SyncHiveData) error {
	hiveClient := NewHiveClient(org)

	err := encodeDecodeHiveData(&hd.Data)
	if err != nil {
		return err
	}

	enabled := hd.UsrMtd.Enabled
	expiry := hd.UsrMtd.Expiry
	tags := hd.UsrMtd.Tags
	comment := hd.UsrMtd.Comment
	args := HiveArgs{
		Key:          ha.Key,
		PartitionKey: ha.PartitionKey,
		HiveName:     ha.HiveName,
		Data:         hd.Data,
		Enabled:      &enabled,
		Expiry:       &expiry,
		Tags:         tags,
		Comment:      &comment,
	}

	_, err = hiveClient.Update(args) // run actual update call
	if err != nil {
		return err
	}
	return nil
}

func (org *Organization) addHiveConfigData(ha HiveArgs, hd SyncHiveData) error {
	hiveClient := NewHiveClient(org)

	err := encodeDecodeHiveData(&hd.Data)
	if err != nil {
		return err
	}

	enabled := hd.UsrMtd.Enabled
	expiry := hd.UsrMtd.Expiry
	tags := hd.UsrMtd.Tags
	comment := hd.UsrMtd.Comment
	args := HiveArgs{
		Key:          ha.Key,
		PartitionKey: ha.PartitionKey,
		HiveName:     ha.HiveName,
		Data:         hd.Data,
		Enabled:      &enabled,
		Expiry:       &expiry,
		Tags:         tags,
		Comment:      &comment,
	}

	_, err = hiveClient.Add(args)
	if err != nil {
		return err
	}
	return nil
}

func (org *Organization) removeHiveConfigData(args HiveArgs) error {
	hiveClient := NewHiveClient(org)

	_, err := hiveClient.Remove(args)
	if err != nil {
		return err
	}

	return nil
}

// encodeDecodeHiveData ensures that any passed hiveData is properly
// encoded using YamlV3 to handle json type of map[interface {}]interface{}
func encodeDecodeHiveData(hd *map[string]interface{}) error {
	out, err := yaml.Marshal(hd)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(out, &hd)
}

func (hsd *SyncHiveData) Equals(cData SyncHiveData) (bool, error) {
	err := encodeDecodeHiveData(&hsd.Data)
	if err != nil {
		return false, err
	}

	newData, err := json.Marshal(hsd.Data)
	if err != nil {
		return false, err
	}
	if string(newData) == "{}" || string(newData) == "null" {
		newData = nil
	}

	currentData, err := json.Marshal(cData.Data)
	if err != nil {
		return false, err
	}
	if string(currentData) == "{}" || string(currentData) == "null" {
		currentData = nil
	}
	if string(currentData) != string(newData) {
		return false, nil
	}

	if len(hsd.UsrMtd.Tags) == 0 {
		hsd.UsrMtd.Tags = nil
	}
	newUsrMTd, err := json.Marshal(hsd.UsrMtd)
	if err != nil {
		return false, err
	}

	if len(cData.UsrMtd.Tags) == 0 {
		cData.UsrMtd.Tags = nil
	}
	curUsrMtd, err := json.Marshal(cData.UsrMtd)
	if err != nil {
		return false, err
	}

	if string(curUsrMtd) != string(newUsrMTd) {
		return false, nil
	}

	return true, nil
}

func (hcd HiveConfigData) AsSyncConfigData() SyncHiveConfigData {
	out := SyncHiveConfigData{}
	for k, v := range hcd {
		out[k] = v.AsSyncData()
	}
	return out
}

func (hd HiveData) AsSyncData() SyncHiveData {
	return SyncHiveData{
		Data:   hd.Data,
		UsrMtd: hd.UsrMtd,
	}
}

// deferSyncRemovals reports whether a push that stops at the first failure
// removes a hive's stale records only after every hive is written: the
// workflow hives, and, when the push writes workflow policies, the hives a
// policy uses outside them (its identity and
// connection secrets, its AI agents). Removing one of those before the
// policy that stops using it is written would leave the stored policy
// granting a record that is gone if that write then fails.
func deferSyncRemovals(hive string, opts SyncOptions) bool {
	if isWorkflowHive(hive) {
		return true
	}
	if !opts.SyncHives[WorkflowPolicyHive] && !opts.SyncHives[WorkflowConnectionHive] {
		return false
	}
	return hive == "secret" || hive == "ai_agent"
}

// isCASSyncHive reports whether sync writes a hive's records as a
// compare-and-swap on the version read with the listing used for the diff,
// so a push never overwrites a concurrent change: the workflow hives
// (sources a policy approves byte for byte, policies, and the shared records
// policies use).
func isCASSyncHive(hive string) bool {
	return isWorkflowHive(hive)
}

// writeCASHive uses the diff baseline once, without retrying a mutation.
func (org *Organization) writeCASHive(ha HiveArgs, hd SyncHiveData, etag string) error {
	if ha.PartitionKey != org.GetOID() {
		return ErrWorkflowRequest
	}
	if ha.HiveName == WorkflowHive || ha.HiveName == WorkflowPolicyHive {
		_, err := org.workflowVersionedCAS(context.Background(), ha.HiveName, ha.Key, hd.Data, etag, hd.writeVersion, hd.UsrMtd)
		return err
	}
	err := org.workflowCAS(context.Background(), ha.HiveName, ha.Key, hd.Data, etag, hd.UsrMtd)
	if failure, ok := err.(*WorkflowError); ok && failure.Status == http.StatusOK && failure.Code == "invalid_response" {
		// A malformed success can identify a different record. Matching
		// content at the intended path cannot authenticate that response.
		return err
	}
	if IsWorkflowOutcomeUnknown(err) {
		stored, readErr := org.workflowRead(context.Background(), ha.HiveName, ha.Key)
		if readErr == nil && stored.SysMtd.Etag != etag && workflowEqual(stored.Data, hd.Data) && workflowMetadataEqual(stored.UsrMtd, hd.UsrMtd) {
			return nil
		}
	}
	return err
}

// removeStaleHiveRecords removes the records of a hive that the new
// configuration does not name, honoring the tag filter and dry run. It returns
// orgOps extended with what it did (or would do). It stops at the first failed
// removal; a push that continues past refused records uses removeStaleInOrder.
func (org *Organization) removeStaleHiveRecords(oid string, hiveName string, current, desired SyncHiveConfigData, opts SyncOptions, orgOps []OrgSyncOperation) ([]OrgSyncOperation, error) {
	for _, k := range orderedStaleKeys(current, desired) {
		op := OrgSyncOperation{
			ElementType: OrgSyncOperationElementType.Hives,
			ElementName: hiveName + "/" + k,
			IsAdded:     false,
			IsRemoved:   true,
		}
		// If tags are passed ensure all tags match before removing
		if len(opts.Tags) != 0 {
			if !slicesContainSameItems(current[k].UsrMtd.Tags, opts.Tags) {
				continue // tags do not match do not remove
			}
		}

		if opts.IsDryRun {
			orgOps = append(orgOps, op)
			continue
		}

		if err := org.removeHiveConfigData(HiveArgs{Key: k, PartitionKey: oid, HiveName: hiveName}); err != nil {
			return orgOps, err
		}
		orgOps = append(orgOps, op)
	}
	return orgOps, nil
}
