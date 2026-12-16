# go-limacharlie
### Mission:
Go SDK and client library for the LimaCharlie security platform API. Provides programmatic access to LimaCharlie's endpoint detection and response (EDR) capabilities, including sensor management, detection rules, artifacts, organizational configurations, and data streaming through the firehose API.

### Resource Profile:
Memory and network bandwidth are most critical. The SDK makes API calls and handles data streaming from the firehose endpoint, which can consume significant network bandwidth when monitoring large deployments. CPU usage is generally minimal except during JSON parsing of large responses.

### Internal / External Dependencies: 
- External: LimaCharlie API (api.limacharlie.io, jwt.limacharlie.io)
- External: Google Cloud Storage (for artifact uploads)
- Required: Valid LimaCharlie Organization ID (OID) and API key for authentication
- Optional: JWT token for advanced authentication scenarios

### Testing Procedure
The tests run in a docker container using the `run_test.sh` script in the limacharlie directory.

Testing requires:
- Set environment variables: `LC_TEST_OID` (Organization ID) and `LC_TEST_KEY` (API Key)
- Run: `cd limacharlie && ./run_test.sh`
- For quick build verification: `go build ./...` in both limacharlie/ and firehose/ directories

### Notes
- Notable changes are recorded in [CHANGELOG.md](CHANGELOG.md). The repository publishes no tags or GitHub Releases, so consumers pin a commit and Go resolves a pseudo-version from it; the `Unreleased` section is what is on `master`
- The repository contains two Go modules: `limacharlie` (main SDK) and `firehose` (streaming data client)
- Tests require valid credentials with basic permissions (org.get)
- The SDK supports multiple authentication methods: API keys, UIDs, and JWTs
- Includes support for infrastructure-as-code workflows through sync functionality
- The firehose module provides real-time event streaming capabilities for monitoring sensor activity

### Syncing ACL scope membership

`KnownHives` and `SyncAll()` include the `acl` hive. To sync only scope membership
and the secrets it classifies, use explicit hive options:

```go
opts := limacharlie.SyncOptions{
    SyncHives: map[string]bool{"acl": true, "secret": true},
}
config, err := org.SyncFetch(opts)
// Handle err before saving config or passing it to org.SyncPush.
```

Scope membership is stored under `hives.acl`; `acl:` tags on other records remain
in `usr_mtd.tags`. Sync does not add classification tags automatically. The syncing
identity needs `acl.get` to fetch membership and `acl.set` to write membership or
add/remove `acl:` tags, in addition to the usual resource permissions. Reading
restricted content also requires the relevant scope membership; `acl.set` is not
an implicit read bypass. Do not push `acl_restricted: true` redaction markers as
replacement record data. Use the stable UID (not email) for a user member and the
key name for an API-key member. Always handle errors returned by `SyncFetch` and
`SyncPush`.

Existing Owner/Administrator assignments may need to be reapplied, or ACL
permissions granted explicitly, before an existing automation identity can sync ACLs.

### Workflows (experimental)

In a region with Workflows enabled, a definition lives in the `workflow` hive.
A separate `workflow_policy` record with the same name approves the SHA-256 of
the exact source bytes. A change as small as adding a final newline changes
the digest. Use `WorkflowCatalog` to discover the available actions.

The following example uses a local transformation. It requires no external
credentials. Review the draft and its simulation before approving it.

```go
func runExample(ctx context.Context, org *limacharlie.Organization, key string) error {
    source := `{"schema":1,"inputs":{"device":"string"},"steps":[{"id":"copy","use":"transform","with":{"id":"$input.device"}}]}`
    inputs := map[string]any{"device": "example"}
    v, err := org.WorkflowValidate(ctx, source)
    if err != nil { return err }
    sim, err := org.WorkflowSimulate(ctx, limacharlie.WorkflowSimulateRequest{
        Source: source, Inputs: inputs,
    })
    if err != nil { return err }
    if sim.State != "completed" { return fmt.Errorf("simulation ended in %s", sim.State) }

    // The empty etag requests a new record. Use the current etag for updates.
    if err := org.WorkflowPutSource("inventory", []byte(source), "", nil); err != nil {
        return err
    }
    // Approval requires separate authority. In a review process, run this
    // part as the policy writer with the independently reviewed digest.
    if err := org.WorkflowPutPolicy("inventory", limacharlie.WorkflowPolicy{
        SHA256: v.SHA256, AllowManual: true,
    }, "", nil); err != nil { return err }

    _, err = org.WorkflowStartRun(ctx, limacharlie.WorkflowStartRunRequest{
        Workflow: "inventory", Inputs: inputs, IdempotencyKey: key,
    })
    return err
}
```

With Hive version checks enabled, creates cannot overwrite a competing
record. Matching data and metadata count as success if a concurrent write
already applied the desired change. Updates check the stored etag, but a
concurrent deletion can cause Hive to recreate the record.
If `IsWorkflowOutcomeUnknown(err)` returns true, retry only the start with
the **same** key and inputs, or read the run after a decision or cancellation.
The SDK can retry an expired-token refusal or rate limit. It never automatically
replays a run mutation after an ambiguous failure.

`WorkflowGetUsage` reports the runs counted in a UTC month and the current
monthly limits (follow `Next` for every workflow). `WorkflowSetRunBudget` sets
one limit, given the `Version` you read. A start over a limit fails with the
code `WorkflowErrRunBudgetExceeded`; no run is created.

Use `WorkflowSimulate` with step IDs as mock keys for external calls and
approvals. `WithoutOutputs()` removes step outputs from a copy of the trace.
Treat source, inputs, mocks and outputs as sensitive. `WorkflowImportStory`
returns a draft only when the story is compatible.

`WorkflowPreflight` reads the definition and policy. Its `RecordsReady` flag
checks structure, enablement, trigger selection and digest agreement. Compile
the draft separately with `WorkflowValidate`. An execution can still be refused
by runtime authorization. To check drift across an explicit fleet with up to
eight concurrent reads, use the following call.

```go
results := limacharlie.WorkflowFleetPreflight(ctx, orgs, "inventory", expectedSHA256, 8)
```

Existing sync-all operations stay unchanged. Select definitions and policies
independently with `WithWorkflowSync(opts, true, false)` for drafts or
`WithWorkflowSync(opts, true, true)` for both. Run `CheckWorkflowSyncConfig`
before a push to catch mismatched approvals when both hives are included.

#### Governance, shared records and inspection

Every field and call below is optional and experimental; check the catalog
capability first (`contextual_launch`, `governance`, `monitoring`,
`shared_connections`, `team_library`, `records`, `inspection`,
`preview_read`).

- A source may declare a root `launch`: up to six entries, one per kind
  (`detection`, `sensor`, `sensors`, `case`, `event`, `artifact`), each
  binding declared inputs to fields of the selected item of the same type
  (`WorkflowLaunchFields`). Launching never starts a run by itself: the
  operator fills the other inputs and starts it through the manual start, so
  the policy needs `allow_manual`.
- `WorkflowPolicy` gains inspection (`InspectSeconds` and `InspectFields`),
  `SharedConnections`, `RequireReview`, `RequireTests`, `Owner`, `MaxActive`,
  `MaxStartsPerHour`, `Paused`, `Monitor`, `Tables`, the AI grants
  (`AIAgents`, `AIMaxBudgetUSD`, `AIMaxSteps`: all or none) and
  `PrivateActions`. `WorkflowPutPolicy` checks them locally; a source that
  holds any of them is refused. Reading a policy and writing it back keeps
  every stored field, including ones this SDK version does not know.
- Three shared hives reuse the existing permissions: `workflow_connection`
  (`WorkflowPutSharedConnection`; `workflow_policy.*`, plus read access to its
  secrets), `workflow_table` (`WorkflowPutTable`; `workflow_policy.*`) and
  `workflow_library` (`WorkflowPutLibraryItem`; `workflow.*`) for test cases,
  templates and canvases. Sync them with
  `WithWorkflowSharedSync(opts, library, connections, tables)`; they never join
  `SyncAll()`. A push applies connections and tables, then sources and the
  library, then policies.
- `WorkflowPreflight` reports `Paused`, `Launch`, `RequireReview` and
  `RequireTests`, and checks the shared connections, tables and tests record a
  policy relies on. `CheckWorkflowSyncConfig` checks the same references
  offline. A fleet promotion copies every grant and limit as stored and changes
  only the digest.

| Call | Does | Permissions | Re-sent on ambiguous failure |
| --- | --- | --- | --- |
| `WorkflowInspectRun` | The scalar output fields the run's policy names in `inspect_fields`, until the inspection window closes; the only way to read run values | `workflow.run.get`, `workflow.get`, `workflow_policy.get`, `workflow_policy.set` | yes |
| `WorkflowPreviewRead` | Runs one approved read step once and returns its declared fields; no run is stored | `workflow.get`, `workflow.set`, `workflow_policy.get`, `workflow_policy.set`, `workflow.exec`, `secret.get` | no (costly) |
| `WorkflowSearchRecords` | A page of at most 50 rows of a shared table | `workflow.run.get`, `workflow_policy.get`, `workflow_policy.set` | yes |
| `WorkflowChangeRecord` | Creates, replaces (with `ETag`) or deletes (with `ETag`) one row | the same plus `workflow.exec` | no |
| `WorkflowReconcileRun` | Records whether an unknown write was applied; the run keeps its state | `workflow.run.get`, `workflow.exec`, `workflow.approve` | no |
| `WorkflowListMonitors` | Up to 100 recent monitoring alerts, codes only | `workflow.run.get` | yes |

Inspection and record values are sensitive. `WorkflowFields` and
`WorkflowRecordValue` never print a value when formatted (`%v`, `%+v`, `%#v`),
and the SDK's errors never quote one. A field may be missing from an answer.

#### Studio operations

Check `WorkflowCatalog(ctx).HasCapability(...)` before using one; a service
that predates it answers `not_found`. None of them returns inputs, mocks, step
arguments, outputs or credentials.

| Call | Does | Permissions | Re-sent on ambiguous failure |
| --- | --- | --- | --- |
| `WorkflowRecoverRun` | Resumes a run at a failed read or transform step; `ExpectedSeq` is `WorkflowRun.Seq` | `workflow.run.get`, `workflow.exec`, `workflow.approve` | no |
| `WorkflowSignalRun` | Delivers data to a run waiting on a signal step (`WorkflowRun.SignalID`) | `workflow.run.get`, `workflow.exec` | no |
| `WorkflowImpact` | Simulates a draft against 1 to 32 sample inputs; counts only | `workflow.set` | no (costly) |
| `WorkflowOperations` | Run counts by workflow and state over 1h/24h/7d/30d (`Partial` past 5,000 runs) | `workflow.run.get` | yes |
| `WorkflowListReviews` | A revision's review discussion | `workflow.get` | yes |
| `WorkflowAddReview` | Requests, comments, resolves or withdraws | `workflow.get`, `workflow.set` | no |
| `WorkflowDecideReview` | Approves or asks for changes; never writes a policy | `workflow.get`, `workflow_policy.set` | no |
| `WorkflowCheckConnection` | The provider's fixed read-only check through a granted connection | `workflow_policy.get`, `workflow_policy.set`, `secret.get` | no (costly) |

`WorkflowImpact` keys the samples by their index: map a result back with
`Results[i].SampleIndex()`. Build samples locally, for example from detections
you listed with your own permissions; the service fetches nothing. After an
error where `IsWorkflowOutcomeUnknown(err)` is true, read the run (recover,
signal) or list the reviews (review writes) before trying again.

#### Staged promotion across orgs

`WorkflowFleet` promotes one workflow over an explicit list of orgs, stage by
stage. Every org holds the same source record; each org's policy pins the
digest that runs there. A rollout file declares it:

```yaml
workflow: triage
source: workflows/triage.json   # read by your callback, digest computed locally
previous_sha256: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08
concurrency: 4                  # orgs at once; each org's writes are sequential
stages:
  - name: canary
    orgs: [11111111-1111-4111-8111-111111111111]
    health: {window: 1h, min_runs: 1, max_bad_runs: 0}
  - name: wave-1
    orgs: [22222222-2222-4222-8222-222222222222, 33333333-3333-4333-8333-333333333333]
```

```go
rollout, err := limacharlie.ParseWorkflowRollout(spec, readFile)
fleet, err := limacharlie.NewWorkflowFleet(*rollout, orgsByOID) // one *Organization per declared org
plan := fleet.Plan(ctx)                                         // read-only: state and drift per org
res, err := fleet.Promote(ctx, "canary", limacharlie.WorkflowFleetOptions{Mode: limacharlie.WorkflowFleetDryRun})
res, err = fleet.Promote(ctx, "canary", limacharlie.WorkflowFleetOptions{Mode: limacharlie.WorkflowFleetExecute})
// ... at least one health window later:
res, err = fleet.Promote(ctx, "wave-1", limacharlie.WorkflowFleetOptions{Mode: limacharlie.WorkflowFleetExecute})
// If something is wrong, explicitly:
oids, _ := fleet.StageOrgs("canary")
_, err = fleet.Rollback(ctx, oids, limacharlie.WorkflowFleetOptions{Mode: limacharlie.WorkflowFleetExecute})
```

What it guarantees:

- **Explicit orgs only.** Only the orgs the rollout lists are read or written.
  Resolve an org group to ids yourself and put the ids in the file, so the list
  you review is the list that is written.
- **No implicit grants.** Promotion changes the policy's `sha256` from the
  previous digest to the new one and nothing else; every other field is copied
  as stored. It never creates a source or a policy record: a missing one
  blocks the org.
- **Drift by digest.** `Plan` reports, per org, the digests the source and the
  policy hold and the codes `unexpected_source`, `unexpected_policy`,
  `previous_missing_from_revisions`, `digest_mismatch`, `revisions_full`,
  `source_missing`, `policy_missing`, `source_disabled`, `policy_disabled` and
  `unauthorized`. An org in a region without Workflows is `unsupported`:
  reported and skipped, never a failure.
- **Preflight before any write.** `Promote` refuses with
  `ErrWorkflowStageBlocked`, writing nothing in any org, unless every earlier
  stage is fully promoted, the previous stage's health gate passes, and every
  org of the stage is on the previous or new digest, keeps the previous digest
  in its history and has the needed permissions (from `WhoAmI`).
- **Compare-and-swap writes.** In each org: the new source (keeping the
  previous one as a revision), then the policy, each at the etag `Plan` read. A
  policy that changed meanwhile is not overwritten: the org is reported
  `source_staged` and still runs the previous digest; promote again to finish.
  The Hive client can retry a write under the same etag and checks the stored
  record after an etag conflict. If the outcome is still `Unknown`, run `Plan`
  again before acting.
- **Cancellation.** The context covers preflight and health reads. Promotion
  and rollback check it before each record update. An update already underway
  uses the Hive client's timeouts and retries. If cancellation leaves the new
  source staged, the previous policy remains in effect.
- **Explicit dry run.** `Promote` and `Rollback` refuse the zero `Mode`.
- **Health between stages.** `CheckHealth` uses `WorkflowOperations` for the
  workflow in each org of the stage. It passes once every org's policy was
  promoted at least one window ago and the window's runs meet `min_runs` and
  `max_bad_runs` (bad states default to `failed`, `unknown`, `expired`), and
  the counts are not partial unless `allow_partial` is set. A different window
  in the response blocks the next stage. See the org's `Error` for a failed
  read, permission refusal or window mismatch.
- **Explicit rollback.** `Rollback` writes the policy's `sha256` back to the
  previous digest in the orgs named, never the source; runs already in flight
  keep their definition. It refuses an org whose history lost the previous
  digest.

Promotion needs, in each org, `workflow.get(.mtd)`, `workflow.set(.mtd)`,
`workflow_policy.get(.mtd)` and `workflow_policy.set(.mtd)`, plus `secret.get`
when the policy binds a secret (identity, connections, webhook secret), and
`workflow.run.get` for a stage with a health gate. Rollback does not need
`workflow.set(.mtd)`.

Limitations:

- The health gate counts runs per workflow, not per digest: the soak wait (one
  window after the policy last changed) is what keeps runs of the previous
  version out of the count. Any later policy edit restarts it.
- The permission preflight reads `WhoAmI`. Hive still enforces the real check,
  including read access to the specific secrets a policy binds, which `WhoAmI`
  cannot show; a refusal then fails that org's write (`source_staged` or
  `failed`), never a half-written policy.
- The fleet keeps no state between runs. Each step re-reads the orgs, so a
  promotion interrupted at any point is resumed by running it again.
- An org group is not resolved for you, and each org needs its own
  `*Organization` (credentials). Partner or delegated sign-in is out of scope.
- Running more than one promotion of the same workflow at once is safe (every
  write checks its etag) but one of them will report conflicts.

#### Workflows across organizations

Experimental: check `HasCapability(limacharlie.WorkflowCapabilityMultiOrg)`
first. A workflow in one organization (the controller) can act in other
organizations of the same region, only where each of them granted it, and
never with credentials held centrally. Without the fields below a workflow
behaves exactly as before.

- **Fleets, in the controller.** `WorkflowPutOrgFleet` stores a named, explicit
  list of other organizations (`workflow_fleet`; 1 to 2,000 OIDs, never the
  controller). Being a member grants nothing. `WorkflowOrgFleetFromGroup`
  takes a one-time snapshot of an Organization Group: later group changes
  never change the fleet.
- **Delegations, in each target.** `WorkflowPutDelegation` stores, under a
  role slug (`workflow_delegation`), which source organization and workflows
  may act there: exact `Actions` (`lc.<action>`, `sensor.get`,
  `sensor.verify`, `sensor.isolate`, `extension:<extension>/<action>`) run
  under a local `Identity` secret, and/or `RemoteWorkflows`, local workflows
  the source may start at an exact digest. The secret stays in the target.
  Changing the identity, actions or workflows revokes what was already
  handed out.
- **Policies.** `WorkflowPolicy.Fleets` maps a fleet to the roles the
  workflow may use through it. Nothing is enabled implicitly.
- **Steps.** A top-level `lc`, `sensor.*` or `extension` step may carry
  `"organization": {"fleet", "role", "oid"}`; `remote_workflow` starts one
  target-local workflow and returns `{oid, run_id, state, reason}`;
  `for_each_org` runs one approved workflow per selected organization and
  returns counts and states only (`ParseWorkflowForEachOrgOutput`). Every
  targeted write needs an unconditional approval right before it.
  `CheckWorkflowMultiOrgSource` reports locally what the source alone breaks;
  the service checks everything again.
- **Runs.** `WorkflowGetRun` may return `OrganizationScope` (what a pending
  approval covers), `OrganizationRuns` (each target's state and run id) and,
  in a target, `DelegatedFrom`.
- **Dry run.** `WorkflowPlanOrgDispatch` resolves a targeted step from the
  caller's own reads: the exact OIDs, role, fleet, digest, concurrency, failure
  stop, and the maximum usage against the current monthly limits. An ordinary
  controller run counts once. A `for_each_org` run counts once per target started.
  With `Target`, the plan also checks each target's grant. What it cannot read is
  `unknown`, never assumed; the service checks authority again at dispatch.

```go
plan, err := ctl.WorkflowPlanOrgDispatch(ctx, limacharlie.WorkflowOrgDispatchRequest{
	Workflow: "fleet-hunt", Step: "scan",
	Inputs:   map[string]any{"value": "evil.example.com"},
	Target:   func(ctx context.Context, oid string) (*limacharlie.Organization, error) { return orgs[oid], nil },
})
```

Both hives use the `workflow_policy.*` permissions (plus `secret.get` on a
delegation's identity). Remote grants also require access to the enabled target policies and their secrets, including shared connections. Write the policies before their grants. Sync them with
`WithWorkflowOrgSync(opts, fleets, delegations)`; they never join
`SyncAll()`. `CheckWorkflowSyncConfigFor(oid, conf)` also checks them
offline, and `WorkflowPreflight` reports a policy's missing, disabled or
expired fleets.
