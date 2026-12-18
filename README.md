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

### Workflows v2 (experimental)

Use the SDK module with the generated types in its `workflow` subpackage.

```go
import (
    lc "github.com/refractionPOINT/go-limacharlie/limacharlie"
    wf "github.com/refractionPOINT/go-limacharlie/limacharlie/workflow"
)
```

[Generated methods](limacharlie/workflow_routes.go) list all 55 public routes
and its permissions. The [portable contract](limacharlie/workflow/README.md)
is pinned locally. Use `wf.Decode[T]` on untrusted wire JSON. The SDK checks
the named schema, identifier echoes and HTTP status on the way back. Treat
all records, package bytes, evidence, commands and responses as sensitive.

```go
func readRuns(ctx context.Context, org *lc.Organization, release string) error {
    return org.WorkflowListRunsPages(ctx, wf.ListRunsRequest{
        Workflow: "triage", ReleaseSHA256: release, Limit: 100,
    }, 20, func(page *wf.RunPage) error {
        for _, run := range page.Items {
            fmt.Println(run.RunID, run.State)
        }
        return nil
    })
}
```

The page helpers follow opaque cursors through short or empty pages. They
return an error on cycles, incomplete results or exhaustion of the caller's
page budget. Each request has a deadline and one attempt, including 401,
429 and 5xx responses. API-key clients keep a separate Workflows token
cache. A 401 invalidates the matching token for the next explicit call.
JWT-only clients must supply a fresh credential when it expires.
Use `errors.As` with `*lc.WorkflowError` for status and retry information.
When `lc.IsWorkflowOutcomeUnknown(err)` is true, read the actual state before
deciding whether to resubmit with the **same** idempotency key and payload.
A 202 receipt means accepted. Check the job or transfer before using it.

For replay, call `WorkflowCreateReplay` once. While the state is `evaluating`,
poll `WorkflowGetReplay` using the returned replay ID. Keep revisions as
decimal strings. A result of `matched`, `different`, `incomplete` or
`nondeterministic` includes a comparison with the same state. Execution
failures (`failed` and `timed_out`) and pending evaluations have no comparison.
An inconsistent create response leaves the outcome unknown.

#### Publish, install and approve

1. Build and test with the pinned portable workflow tool. Decode its package
   with `wf.Decode[wf.Bundle]`. Use `org.WorkflowPublishPackage(ctx, bundle,
   wheelsByDigest, key)` to send the exact source, lock, tree, plan, map,
   suite and locked wheels. Configure the storage service explicitly using
   `WORKFLOWS_UPLOAD_ORIGIN=https://host` and `WORKFLOWS_UPLOAD_BUCKET=bucket`.
   For a trusted local emulator only, set `WORKFLOWS_LOCAL_UPLOAD_ORIGIN`
   to its exact origin including port. This overrides both cloud settings,
   bypasses the bucket check and permits HTTP on that origin, including
   container DNS names. Use it only on a trusted emulator network. Keep it
   unset in managed environments. Object PUTs never use API credentials,
   cookies or redirects. Avoid logging signed URLs. Persist the original
   publication key and inputs. Retry an interrupted publication with those
   exact values while the slots remain valid. Only this helper can continue
   past a create-only PUT returning 412. The build service must seal each
   immutable object and verify ownership, expiry, generation, size and hash
   before queueing. The lower-level `UploadWorkflowBlobs` returns
   `WorkflowErrorCode(err) == "slot_exists"` on 412. The stored bytes remain
   unverified. Request a fresh upload or use `WorkflowPublishPackage` for
   publication with server verification. On an ambiguous build response, persist
   `WorkflowError.BuildRequest` for an explicit `WorkflowCreateBuild` retry.
   Check `WorkflowGetBuild`
   and compare the completed artifact with `wf.Digest(bundle.Manifest)`.
2. To distribute, call `destination.WorkflowInstallPackage(ctx, source,
   artifact, key)` with separately authorized organizations. Check
   `destination.WorkflowGetTransfer` for completion and identity. Download
   compiler bundles with `WorkflowDownloadPackage`. Wheels remain separate
   publisher inputs. Evidence exports have separate authorization and an
   explicit byte budget in `WorkflowDownloadEvidence`.
3. Stage a candidate with `WorkflowPutCandidate`. Use an empty etag and expected write version for
   create-only, or the exact current etag and `WriteVersion` from the same
   authoritative read for an update. Both arguments are required. A candidate has
   version 2, a package digest and named non-secret profiles. Candidate
   config reserves policy fields such as `owner`. Library content can include
   canvas edges with `source` and `target`. Both reject credentials and allow
   typed settings such as numeric `token_limit` and boolean `oauth_enabled`.
   A library tests record references a version 2 artifact and suite by digest.
4. Use `WorkflowPrepareRelease` with the exact proposed grants, profile,
   artifact and current policy etag. Only an explicitly absent policy uses
   `"0"`. When required, a separate reviewer uses `WorkflowAddReview` with
   the proof, release and expected revision. `WorkflowGetRelease` provides
   the reviewed revision and historical policy. An approved, inactive
   release can report `blocked` with only `not_active` before activation.
   Check current selection with
   `org.WorkflowGetCurrentRelease(ctx, wf.GetCurrentReleaseRequest{Workflow: "triage"})`.
   It returns the live policy and etag even for a blocked selection.
   Missing preparation returns `not_found`, and a moving selection can
   return `conflict`. Treat all release and binding hashes as opaque.
   Hosted tests accept `wf.TestPackageRequest.Config` and `Children`.
   Supply non-secret configuration and direct child aliases mapped to
   approved release digests. Rerun tests with a new key if inputs change.
5. Supply a trusted `lc.WorkflowApproval` with Profile, ReleaseSHA256,
   ProofSHA256, Revision, the reviewed PolicyETag and ExpectedVersion.
   ExpectedVersion is empty only for explicitly absent policy creation. `WorkflowPinPolicy`
   prepares again with the current binding and checks the exact approved
   policy before compare-and-swap. An exact no-op skips the Hive write.
   Both paths reconcile schedules and verify the current release again.
   If a prepare reply is lost, use `WorkflowError.IdempotencyKey` as
   `PrepareKey` for that exact request. For an uncertain reconciliation,
   reread the current policy, retry `WorkflowReconcileRelease` with the
   same key and committed etag, then verify the current selection.
   Use fresh keys for intentional new validations.

#### Infrastructure as code

The five Workflows hives stay out of `KnownHives` and `SyncAll()`.
`lc.WithWorkflowSync(opts, true, false)` explicitly selects candidate-only
sync and clears policy selection even when inherited. Shared records use
`WithWorkflowSharedSync`. Apply order is connections, tables, candidates,
library and policies. Preserve `SyncFetchWithReport` skipped hives.
`CheckWorkflowSyncConfigFor` checks the selected configuration offline.
Policy pushes require an explicit `SyncOptions.WorkflowApprovals` entry by
workflow name. Policy-only jobs verify staged dependencies. Dry runs mark
policy operations with `WorkflowPreparationUnverified`. They cannot
resolve a fresh binding. An equal-data execute still requires the approved
current etag and committed write version, then reconciles the selected release.
Unknown workflow or policy writes remain unknown even if readback has equal data. Keep approvals
in authenticated storage separate from backups. Force pruning, inaccessible
hive skips and continuing after refusals are refused for workflow pushes.
Use a single owner for each policy. A scheduled candidate job must never
supply policy approvals.

#### Staged release

```yaml
version: 2
workflow: triage
artifact_sha256: "<64 lowercase hex digits>"
concurrency: 4
page_size: 100
stages:
  - name: pilot
    orgs: ["00000000-0000-4000-8000-000000000001"]
    profile: default
    previous_artifact_sha256: "<previous digest>"
    health: {window: 1h, min_runs: 1, max_bad_runs: 0, max_unknown: 0}
  - name: production
    targets: {file: fleet.jsonl, sha256: "<exact file digest>"}
```

- Parse a pinned file with `ParseWorkflowRollout`. The file callback must
  confine reads to that checkout. Each target file is sorted JSONL containing
  oid, profile and previous_artifact_sha256. Optional pins are
  previous_release_sha256, expected_bindings_sha256 and
  expected_grant_ceiling_sha256. Use `NewWorkflowFleet` with exactly the
  listed organizations. Bootstrap existing candidates and policies
  separately. Missing, paused, unsupported or unauthorized targets block.
- `Plan` reads current selection and requested pins. Check `Incomplete`,
  `Error` and per-row blockers before using a report. Execution permissions
  are separate from read access. `PinsVerified` records the historical
  identity check at freeze. Fresh profile resolution stays unverified
  until execution. Only `Freeze` seals the complete target set.
- All execute calls require a stable `OperationID` and a serialized
  `Checkpoint` callback. Durably replace the authenticated row for that
  OID before returning success. Persist intermediate intents too. Supply
  the latest durable rows as `Prior` when restarting. Keep dry-run reports
  separate. A failed checkpoint stops new dispatch. In-flight requests
  may still commit, so resume from storage even if the call returned rows.
- `Stage` optionally accepts a package source, preserves existing profiles
  and prepares with current grants. Supply `StageBaseline` from discovery to
  bind the initial versions, metadata and dependency references across every
  transfer, source write, preparation and resume. Only a missing destination
  package may be a discovery blocker. It records offers separately from
  accepted imports. Resume with the same operation and source. Valid
  uncertain imports use a destination lookup and the same request key.
  An expired, unused offer needs fresh source authorization. Accepted imports
  keep their transfer ID through expiry. If the service retires a transfer,
  staging checks for the exact installed package and otherwise stops. A
  confirmed `failed` transfer can restart with an authorized source. An
  expired unacknowledged import can also restart when authoritative transfer
  and package reads both return `not_found`; denied or accepted receipts
  never use this recovery path.
  No test, grant or approval is inferred. Review releases separately.
- `Freeze(ctx, approvals)` reads all targets and seals the expected etags,
  previous and desired pins, proof revisions and rollout configuration.
  Store the plan and independently approved SHA256. Use fresh Prior storage
  for promotion. Plans cover up to 10,000 targets, 100 stages, 32 concurrent
  organizations and 500 rows or 1 MiB per page. Keep the default concurrency
  of four unless the caller can accommodate the additional reads.
- Call `Promote(ctx, stage, opts)` with Plan, PlanSHA256, OperationID,
  Prior and a serialized Checkpoint callback. Use `WorkflowFleetDryRun`
  for reads only or `WorkflowFleetExecute` to apply. Persist each result
  in authenticated job storage. On restart, supply receipts for earlier
  stages and the current one. Inspect partial results even on error.
  Keep the same operation ID for promotion, health and rollback.
  `ReconcileOnly` recovers previously attempted promotions without issuing
  preparations or Hive writes and without waiting for predecessor health.
  It omits untouched targets and preserves unresolved intents on denied reads.
  `DispatchDeadline` stops a new policy send if health expires while its
  durable intent is being stored; it also bounds the send context. If the
  deadline interrupts an in-flight write, retain its unknown outcome and
  use `ReconcileOnly` before another promotion.
  The whole stage must pass preparation and gate checks before the first
  policy write. Each target is checked again before its CAS. Independent
  organizations can still change during delivery, leaving partial results.
  A lost acknowledgement requires explicit execute recovery. A verified
  selection after recovery may be `Unattributed` and cannot authorize
  rollback. Drift outside the expected transition requires a new plan.
- `CheckHealth` asks the server to freeze the exact requested interval and
  one snapshot across every page. It never derives request timestamps from
  the client clock. The policy must predate the start of that server interval.
  It verifies the actual release after a full soak window
  (5s, 10s, 30s, 1m, 5m, 15m, 30m, 1h, 24h, 7d or 30d). Short windows
  suit fast control workflows and local qualification; choose a window that
  covers the expected workload and keep `min_runs` explicit. It uses `observe_runs` pages bounded by workflow,
  release and a fixed creation window, up to `max_pages` (default 100) per
  organization. All pages must carry one database snapshot; only the final
  page certifies `CoveredThroughMS`. Missing coverage, changed snapshots,
  repeated runs and out-of-window admissions block advancement. Total counts
  top-level admissions, including pending work; child outcomes contribute
  through their parent. Pending deadlines use the same server snapshot.
  The rollout file must specify `min_runs` for each configured gate. Zero
  permits quiet targets without masking failures. Without a soak, advancing
  still requires a reconciled execution receipt and a ready selection.
- `Rollback(ctx, oids, opts)` accepts only explicitly named, changed targets
  with matching committed Hive receipts. An independently replaced policy,
  even with identical content, cannot be rolled back by this job. It restages the previous candidate, rechecks the
  saved proof and current authority, then restores only the earlier pair
  of pins. A failed preparation can leave the candidate staged. Active runs
  retain their original release. Rollback cannot undo external actions.
