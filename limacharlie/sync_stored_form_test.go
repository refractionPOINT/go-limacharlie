package limacharlie

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// A workflow and its policy as somebody writes them by hand: rules by their
// short name, and values in the other spellings that YAML allows.
const handWrittenWorkflow = `version: 3
hives:
  workflow:
    triage:
      data:
        version: 3
        package_sha256: aa
        profiles:
          default: {tables: {}, config: {ratio: 1.0, big: 1e3, hex: 0x10, text: "1.0", list: [b, a], nested: {on: true}}}
      usr_mtd: {enabled: true}
  workflow_policy:
    triage:
      data:
        version: 3
        package_sha256: aa
        profile: default
        profile_sha256: bb
        dr_rules: [start, general.other, managed.third, service.fourth, my.rule]
        http_hosts: []
        extensions: [ext-b, ext-a]
        limits: {run_seconds: 60, cost_micros: "1000"}
        paused: false
      usr_mtd: {enabled: true}
`

func TestSyncWorkflowsWritesNothingWhenNothingChanged(t *testing.T) {
	ms, org := setupMock(t)
	opts := SyncOptions{SyncHives: map[string]bool{WorkflowHive: true, WorkflowPolicyHive: true}, IncludeLoader: LocalFileIncludeLoader}
	push := func(config string) []OrgSyncOperation {
		t.Helper()
		ms.ResetCalls()
		path := filepath.Join(t.TempDir(), "org.yaml")
		require.NoError(t, os.WriteFile(path, []byte(config), 0600))
		ops, err := org.SyncPushFromFiles(path, opts)
		require.NoError(t, err)
		return ops
	}
	storedPolicy := func() HiveData { return ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["triage"] }
	allRules := []interface{}{"general.start", "general.other", "managed.third", "service.fourth", "general.my.rule"}

	push(handWrittenWorkflow)
	require.Len(t, hiveWrites(ms), 2)
	require.Equal(t, allRules, storedPolicy().Data["dr_rules"], "the mock stores rules like the API")

	unchanged := func(what string, ops []OrgSyncOperation) {
		t.Helper()
		require.Empty(t, hiveWrites(ms), what)
		require.Len(t, ops, 2, what)
		for _, op := range ops {
			require.False(t, op.IsAdded, "%s: %s reported as changed", what, op.ElementName)
		}
	}
	unchanged("the same file again", push(handWrittenWorkflow))
	unchanged("the rule by its full name", push(strings.Replace(handWrittenWorkflow, "[start,", "[general.start,", 1)))

	// What the API returned after the write.
	fetched, err := org.SyncFetch(opts)
	require.NoError(t, err)
	ms.ResetCalls()
	ops, err := org.SyncPushFromFiles(writeConfig(t, fetched), opts)
	require.NoError(t, err)
	unchanged("an export", ops)

	// A policy stored before the API completed the names.
	old := storedPolicy()
	old.Data = Dict{}
	for k, v := range storedPolicy().Data {
		old.Data[k] = v
	}
	old.Data["dr_rules"] = []interface{}{"start", "other", "managed.third", "service.fourth", "my.rule"}
	ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["triage"] = old
	unchanged("a policy stored with short names", push(handWrittenWorkflow))

	for what, config := range map[string]string{
		"another rule":                       strings.Replace(handWrittenWorkflow, "[start,", "[begin,", 1),
		"the same rule in another namespace": strings.Replace(handWrittenWorkflow, "[start,", "[managed.start,", 1),
		"one rule less":                      strings.Replace(handWrittenWorkflow, "[start,", "[", 1),
		"no rules":                           strings.Replace(handWrittenWorkflow, "[start, general.other, managed.third, service.fourth, my.rule]", "[]", 1),
	} {
		push(config)
		require.Len(t, hiveWrites(ms), 1, what)
		push(handWrittenWorkflow)
		require.Equal(t, allRules, storedPolicy().Data["dr_rules"], what)
	}
}

// A tool that pins an older version of this SDK must not lose what a later one
// can set. new_field stands for any field that this version does not know.
const laterPolicy = `version: 3
hives:
  workflow_policy:
    triage:
      data:
        version: 3
        package_sha256: aa
        profile: default
        profile_sha256: bb
        dr_rules: [general.start]
        approvers: [ana@provider.example]
        max_start_delay_seconds: 0
        monitor:
          approvals: true
          approval_channel: decisions
          approval_reminders_seconds: [600, 3600]
          approval_escalation: {after_seconds: 7200, approvers: [lead@provider.example]}
          questions: [reply]
          new_field: {on: false, list: [2, 1], none: null}
        ai_agents: [triage]
        limits: {ai_tokens: 1000, new_field: 0}
        new_field: {on: false, text: "", list: [], nested: {ratio: 0.5}}
      usr_mtd: {enabled: true}
`

func TestSyncKeepsPolicyFieldsOfALaterService(t *testing.T) {
	ms, org := setupMock(t)
	opts := SyncOptions{SyncHives: map[string]bool{WorkflowPolicyHive: true}, IncludeLoader: LocalFileIncludeLoader}
	var written OrgConfig
	require.NoError(t, yaml.Unmarshal([]byte(laterPolicy), &written))
	want, err := json.Marshal(written.Hives[WorkflowPolicyHive]["triage"].Data)
	require.NoError(t, err)

	push := func(config OrgConfig) {
		t.Helper()
		ms.ResetCalls()
		_, err := org.SyncPushFromFiles(writeConfig(t, config), opts)
		require.NoError(t, err)
		stored, err := json.Marshal(ms.HiveStore[WorkflowPolicyHive+"/"+testOID]["triage"].Data)
		require.NoError(t, err)
		require.JSONEq(t, string(want), string(stored))
	}
	push(written)
	require.Len(t, hiveWrites(ms), 1)

	exported, err := org.SyncFetch(opts)
	require.NoError(t, err)
	got, err := json.Marshal(exported.Hives[WorkflowPolicyHive]["triage"].Data)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(got))
	push(exported)
	require.Empty(t, hiveWrites(ms), "an unchanged export writes nothing")

	// A change of such a field alone is a change.
	written.Hives[WorkflowPolicyHive]["triage"].Data["new_field"] = Dict{"on": true}
	want, err = json.Marshal(written.Hives[WorkflowPolicyHive]["triage"].Data)
	require.NoError(t, err)
	push(written)
	require.Len(t, hiveWrites(ms), 1)
}

// Sync never changes the configuration it was given, and leaves a value of
// another type for the API to refuse.
func TestStoredFormLeavesTheRecordAlone(t *testing.T) {
	names := []string{"start"}
	record := SyncHiveData{Data: Dict{"dr_rules": names}}
	require.Equal(t, []interface{}{"general.start"}, record.inStoredForm(WorkflowPolicyHive, nil).Data["dr_rules"])
	require.Equal(t, []string{"start"}, names)
	require.Equal(t, names, record.Data["dr_rules"])
	require.Equal(t, record, record.inStoredForm(WorkflowHive, nil))

	for _, value := range []interface{}{nil, "start", 5, []interface{}{5, ""}} {
		record := SyncHiveData{Data: Dict{"dr_rules": value}}
		require.Equal(t, record, record.inStoredForm(WorkflowPolicyHive, nil))
	}
	require.Nil(t, SyncHiveData{}.inStoredForm(WorkflowPolicyHive, nil).Data)
}

// storedFormCases are records as somebody writes them and as the API returns
// them after the write.
var storedFormCases = map[string]struct {
	hive, written, stored string
	// changes are records that differ from the stored one.
	changes []string
}{
	"lookup": {
		hive:    "lookup",
		written: `{lookup_data: {a.com: {risk: 1}, b.com: {}, c.com: null}}`,
		stored: `{"lookup_data": {"a.com": {"risk": 1}, "b.com": {}, "c.com": null},
			"optimized_lookup_data": {"_LC_INDICATORS": null, "_LC_METADATA": null}}`,
		changes: []string{
			`{lookup_data: {a.com: {risk: 2}, b.com: {}, c.com: null}}`,
			`{lookup_data: {a.com: {risk: 1}, b.com: {}}}`,
			`{lookup_data: {a.com: {risk: 1}, b.com: {}, c.com: null}, optimized_lookup_data: {_LC_INDICATORS: {d.com: 0}, _LC_METADATA: [{risk: 1}]}}`,
			`{lookup_data: {a.com: {risk: 1}, b.com: {}, c.com: null}, later_field: 1}`,
			`{newline_content: "a.com\nb.com\nc.com"}`,
			`{yaml_content: "a.com: ["}`,
		},
	},
	"lookup, one entry per line": {
		hive:    "lookup",
		written: `{newline_content: "a.com\r\n\nb.com\n"}`,
		stored:  `{"lookup_data": {"a.com": {}, "b.com": {}}, "optimized_lookup_data": {"_LC_INDICATORS": null, "_LC_METADATA": null}}`,
		changes: []string{`{newline_content: "a.com\n"}`, `{newline_content: "a.com\nb.com\nc.com"}`},
	},
	"lookup, YAML text": {
		hive:    "lookup",
		written: `{yaml_content: "a.com: {risk: 1.5, seen: false}\n1234: {note: ''}\n"}`,
		stored: `{"lookup_data": {"a.com": {"risk": 1.5, "seen": false}, "1234": {"note": ""}},
			"optimized_lookup_data": {"_LC_INDICATORS": null, "_LC_METADATA": null}}`,
		changes: []string{`{yaml_content: "a.com: {risk: 1.5}\n1234: {note: ''}\n"}`},
	},
	"lookup, optimized": {
		hive:    "lookup",
		written: `{optimized_lookup_data: {_LC_INDICATORS: {a.com: 0}, _LC_METADATA: [{risk: 1}]}}`,
		stored:  `{"lookup_data": null, "optimized_lookup_data": {"_LC_INDICATORS": {"a.com": 0}, "_LC_METADATA": [{"risk": 1}]}}`,
		changes: []string{`{optimized_lookup_data: {_LC_INDICATORS: {a.com: 0}, _LC_METADATA: [{risk: 2}]}}`},
	},
	"D&R rule": {
		hive:    "dr-general",
		written: `{detect: {op: exists, path: a}, respond: [], acl_scopes: [" MailSec ", mailsec, soc]}`,
		stored:  `{"detect": {"op": "exists", "path": "a"}, "respond": [], "acl_scopes": ["mailsec", "soc"], "pivot_stamp": "v1:aa"}`,
		changes: []string{
			`{detect: {op: exists, path: a}, respond: [], acl_scopes: [mailsec]}`,
			`{detect: {op: exists, path: a}, respond: []}`,
			`{detect: {op: exists, path: b}, respond: [], acl_scopes: [mailsec, soc]}`,
			`{detect: {op: exists, path: a}, respond: [], acl_scopes: [mailsec, soc, 5]}`,
			// Another key may have to become the one that "*" stands for.
			`{detect: {op: exists, path: a}, respond: [], acl_scopes: [mailsec, soc], acl_scopes_author: key}`,
		},
	},
	"AI memory, a part of it": {
		hive:    "ai_memory",
		written: `{memories: {a.md: text, gone.md: null}}`,
		stored:  `{"memories": {"a.md": "text", "kept.md": "more"}}`,
		changes: []string{`{memories: {a.md: other}}`, `{memories: {new.md: text}}`, `{memories: {kept.md: null}}`, `{memories: [a.md]}`},
	},
	"cloud sensor": {
		hive: "cloud_sensor",
		written: `{sensor_type: pubsub, pubsub: {sub_name: s, service_account_creds: "{}\n", max_ps_buffer: 0,
			client_options: {identity: {oid: 11111111-0000-4000-8000-000000000001, installation_key: k}, platform: json, is_compressed: false}}}`,
		stored: `{"sensor_type": "pubsub", "pubsub": {"sub_name": "s", "project_name": "", "service_account_creds": "{}",
			"client_options": {"identity": {"oid": "00000000-0000-4000-8000-000000000001", "installation_key": "k"}, "platform": "json",
				"sensor_seed_key": "", "mapping": {}, "buffer_options": {}, "proxy": {}}}}`,
		changes: []string{
			`{sensor_type: pubsub, pubsub: {sub_name: s, service_account_creds: "{}", client_options: {identity: {installation_key: other}, platform: json}}}`,
			`{sensor_type: pubsub, pubsub: {sub_name: s, service_account_creds: "{}", client_options: {identity: {installation_key: k}, platform: json, is_compressed: true}}}`,
			`{sensor_type: pubsub, pubsub: {service_account_creds: "{}", client_options: {identity: {installation_key: k}, platform: json}}}`,
		},
	},
	"cloud sensor, settings where false counts": {
		hive: "cloud_sensor",
		written: `{sensor_type: threatlocker, threatlocker: {collect_system_audit: false, feeds: [{endpoint: e, parameters: {all: false}}],
			client_options: {platform: json}}}`,
		stored: `{"sensor_type": "threatlocker", "threatlocker": {"api_key": "", "collect_system_audit": false, "collect_unified_audit": null,
			"feeds": [{"endpoint": "e", "parameters": {"all": false}, "id_field": ""}],
			"client_options": {"identity": {"oid": "00000000-0000-4000-8000-000000000001", "installation_key": ""}, "platform": "json"}}}`,
		changes: []string{
			`{sensor_type: threatlocker, threatlocker: {feeds: [{endpoint: e, parameters: {all: false}}], client_options: {platform: json}}}`,
			`{sensor_type: threatlocker, threatlocker: {collect_system_audit: false, collect_unified_audit: false, feeds: [{endpoint: e, parameters: {all: false}}], client_options: {platform: json}}}`,
			`{sensor_type: threatlocker, threatlocker: {collect_system_audit: false, feeds: [{endpoint: e, parameters: {}}], client_options: {platform: json}}}`,
			`{sensor_type: threatlocker, threatlocker: {collect_system_audit: false, feeds: [{endpoint: e, parameters: {all: false}}, {}], client_options: {platform: json}}}`,
		},
	},
}

func TestSyncComparesRecordsAsTheAPIStoresThem(t *testing.T) {
	for name, tc := range storedFormCases {
		t.Run(name, func(t *testing.T) {
			ms, org := setupMock(t)
			var stored map[string]interface{}
			require.NoError(t, json.Unmarshal([]byte(tc.stored), &stored))
			push := func(data string) []OrgSyncOperation {
				t.Helper()
				ms.HiveStore[tc.hive+"/"+testOID] = map[string]HiveData{"rec": {Data: stored, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e1"}}}
				ms.ResetCalls()
				path := filepath.Join(t.TempDir(), "org.yaml")
				config := "version: 3\nhives:\n  " + tc.hive + ":\n    rec:\n      usr_mtd: {enabled: true}\n      data: " + data + "\n"
				require.NoError(t, os.WriteFile(path, []byte(config), 0600))
				ops, err := org.SyncPushFromFiles(path, SyncOptions{SyncHives: map[string]bool{tc.hive: true}, IncludeLoader: LocalFileIncludeLoader})
				require.NoError(t, err)
				require.NotEmpty(t, ops)
				return ops
			}
			for what, data := range map[string]string{"as written": tc.written, "as exported": tc.stored} {
				for _, op := range push(data) {
					require.False(t, op.IsAdded, "%s: reported as changed", what)
				}
				require.Empty(t, hiveWrites(ms), what)
			}
			for _, data := range tc.changes {
				require.True(t, push(data)[0].IsAdded, "not reported as changed: %s", data)
				require.NotEmpty(t, hiveWrites(ms), data)
			}
		})
	}
}

// What sync sends is what the configuration says, not the form it compares.
func TestSyncSendsTheRecordAsWritten(t *testing.T) {
	ms, org := setupMock(t)
	written := Dict{"newline_content": "a.com\n"}
	ms.HiveStore["lookup/"+testOID] = map[string]HiveData{"rec": {Data: Dict{"lookup_data": Dict{}}, UsrMtd: UsrMtd{Enabled: true}, SysMtd: SysMtd{Etag: "e1"}}}
	_, err := org.SyncPush(OrgConfig{Hives: orgSyncHives{"lookup": {"rec": {Data: written, UsrMtd: UsrMtd{Enabled: true}}}}}, SyncOptions{SyncHives: map[string]bool{"lookup": true}})
	require.NoError(t, err)
	require.Equal(t, Dict{"newline_content": "a.com\n"}, written)
	require.Equal(t, map[string]interface{}(written), ms.HiveStore["lookup/"+testOID]["rec"].Data)
}

func TestStoredFormsLeaveTheirArgumentsAlone(t *testing.T) {
	for name, tc := range storedFormCases {
		parse := func(text string) map[string]interface{} {
			var data map[string]interface{}
			require.NoError(t, yaml.Unmarshal([]byte(text), &data), name)
			return data
		}
		data, current := parse(tc.written), parse(tc.stored)
		SyncHiveData{Data: data}.inStoredForm(tc.hive, current)
		require.Equal(t, parse(tc.written), data, name)
		require.Equal(t, parse(tc.stored), current, name)
		require.Empty(t, SyncHiveData{}.inStoredForm(tc.hive, nil).Data, name)

		// Data that is not JSON stays for Equals to handle.
		odd := map[string]interface{}{"detect": math.Inf(1)}
		require.Equal(t, odd, SyncHiveData{Data: odd}.inStoredForm(tc.hive, nil).Data, name)
	}
}
