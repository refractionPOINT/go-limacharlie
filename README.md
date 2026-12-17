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

[Generated methods](limacharlie/workflow_routes.go) list every public route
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
429 and 5xx responses. Refresh an expired credential before a new request.
Use `errors.As` with `*lc.WorkflowError` for status and retry information.
When `lc.IsWorkflowOutcomeUnknown(err)` is true, read the actual state before
deciding whether to resubmit with the **same** idempotency key and payload.
A 202 receipt means accepted. Check the job or transfer before using it.

#### Publish, install and approve

1. Build and test with the pinned portable workflow tool. Decode its package
   with `wf.Decode[wf.Bundle]`. Use `org.WorkflowPublishPackage(ctx, bundle,
   wheelsByDigest, key)` to send the exact source, lock, tree, plan, map,
   suite and locked wheels. Configure the storage service explicitly using
   `WORKFLOWS_UPLOAD_ORIGIN=https://host` and `WORKFLOWS_UPLOAD_BUCKET=bucket`.
   For a trusted local emulator only, set `WORKFLOWS_LOCAL_UPLOAD_ORIGIN`
   to its exact origin including port. Object PUTs never use API credentials,
   cookies or redirects. Avoid logging signed URLs. Check `WorkflowGetBuild`
   and compare the completed artifact with `wf.Digest(bundle.Manifest)`.
2. To distribute, call `destination.WorkflowInstallPackage(ctx, source,
   artifact, key)` with separately authorized organizations. Check
   `destination.WorkflowGetTransfer` for completion and identity. Download
   compiler bundles with `WorkflowDownloadPackage`. Wheels remain separate
   publisher inputs. Evidence exports have separate authorization and an
   explicit byte budget in `WorkflowDownloadEvidence`.
3. Stage a candidate with `WorkflowPutCandidate`. Use an empty etag for
   create-only or the exact current etag for an update. A candidate has
   version 2, a package digest and named non-secret profiles. A library
   tests record references a version 2 artifact and suite by digest.
4. Use `WorkflowPrepareRelease` with the exact proposed grants, profile,
   artifact and current policy etag. Only an explicitly absent policy uses
   `"0"`. When required, a separate reviewer uses `WorkflowAddReview` with
   the proof, release and expected revision. Obtain the ready revision with
   `WorkflowGetRelease`. Its historical policy etag is unsuitable for writes.
5. Supply a trusted `lc.WorkflowApproval` with Profile, ReleaseSHA256,
   ProofSHA256, Revision and the reviewed PolicyETag. `WorkflowPinPolicy`
   prepares again with the current binding and checks the exact approved
   policy before compare-and-swap. It reconciles schedules after the
   write. If reconciliation fails, re-read Hive and use
   `WorkflowReconcileRelease` for the committed version.

#### Infrastructure as code

The five Workflows hives stay out of `KnownHives` and `SyncAll()`.
`lc.WithWorkflowSync(opts, true, false)` explicitly selects candidate-only
sync and clears policy selection even when inherited. Shared records use
`WithWorkflowSharedSync`. Apply order is connections, tables, candidates,
library and policies. Preserve `SyncFetchWithReport` skipped hives.
`CheckWorkflowSyncConfigFor` checks the selected configuration offline.
Policy pushes require an explicit `SyncOptions.WorkflowApprovals` entry by
workflow name. Policy-only jobs verify staged dependencies. Keep approvals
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
- `Plan` reads drift. `Stage` optionally accepts a package source, preserves
  existing profiles and prepares with current grants. Persist its result
  per OID and resume pending transfers with the same OperationID and Prior.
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
  A stopped job may have writes in flight. Resume only after reconciling
  their outcomes. A changed etag or target set requires a new plan.
- `CheckHealth` verifies the actual release after a full soak window
  (1h, 24h, 7d or 30d). It uses release-filtered run pages, up to
  `max_pages` (default 100) per organization. Incomplete reads block.
  Zero minimum runs explicitly allows a quiet target. ObservedAt is the
  SDK observation time. The current route has no server freshness watermark.
- `Rollback(ctx, oids, opts)` accepts only explicitly named, changed targets
  with matching receipts. It restages the previous candidate, rechecks the
  saved proof and current authority, then restores only the earlier pair
  of pins. A failed preparation can leave the candidate staged. Active runs
  retain their original release. Rollback cannot undo external actions.
